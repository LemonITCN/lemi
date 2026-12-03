package mongodb

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// 结构（docs/drivers/mongodb.md §8）：CollectionInfo（抽样字段、索引、校验规则、集合选项、统计）与编辑器补全。

const sampleSize = 1000

// fieldAcc 是一个字段路径的统计。
type fieldAcc struct {
	name   string
	order  int
	count  int64
	types  map[string]int64
	sample any
}

// sampleFields 抽样统计字段（点号路径，深入子文档与数组里的子文档，最多 4 层）。
func sampleFields(docs []bson.Raw) []driver.FieldStat {
	acc := map[string]*fieldAcc{}
	var walk func(prefix string, d bson.Raw, depth int, seen map[string]map[string]bool)
	walk = func(prefix string, d bson.Raw, depth int, seen map[string]map[string]bool) {
		elems, _ := d.Elements()
		for _, e := range elems {
			name := e.Key()
			if prefix != "" {
				name = prefix + "." + name
			}
			v := e.Value()
			a := acc[name]
			if a == nil {
				a = &fieldAcc{name: name, order: len(acc), types: map[string]int64{}}
				acc[name] = a
			}
			t := typeName(v.Type)
			if seen[name] == nil {
				seen[name] = map[string]bool{}
				a.count++
			}
			if !seen[name][t] {
				seen[name][t] = true
				a.types[t]++
			}
			if a.sample == nil && v.Type != bson.TypeNull {
				a.sample = encodeCell(v, 200)
			}
			if depth >= 4 {
				continue
			}
			switch v.Type {
			case bson.TypeEmbeddedDocument:
				walk(name, bson.Raw(v.Value), depth+1, seen)
			case bson.TypeArray:
				vals, _ := bson.Raw(v.Value).Values()
				for _, x := range vals {
					if x.Type == bson.TypeEmbeddedDocument {
						walk(name, bson.Raw(x.Value), depth+1, seen)
					}
				}
			}
		}
	}
	for _, d := range docs {
		walk("", d, 1, map[string]map[string]bool{})
	}
	list := make([]*fieldAcc, 0, len(acc))
	for _, a := range acc {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool {
		// _id 在前，其余按首次出现的顺序
		if list[i].name == "_id" || list[j].name == "_id" {
			return list[i].name == "_id"
		}
		return list[i].order < list[j].order
	})
	n := float64(len(docs))
	out := make([]driver.FieldStat, 0, len(list))
	for _, a := range list {
		fs := driver.FieldStat{Name: a.name, Count: a.count, Types: map[string]float64{}, Sample: a.sample}
		for t, c := range a.types {
			if n > 0 {
				fs.Types[t] = float64(c) / n
			}
		}
		out = append(out, fs)
	}
	return out
}

// sample 抽样文档（集合用 $sample，视图与其他情况用 find().limit）。
func (c *Conn) sample(ctx context.Context, db, coll string, view bool, n int) ([]bson.Raw, error) {
	var docs []bson.Raw
	if !view {
		cur, err := c.db(db).Collection(coll).Aggregate(ctx, bson.A{bson.D{{Key: "$sample", Value: bson.D{{Key: "size", Value: n}}}}},
			options.Aggregate().SetAllowDiskUse(true))
		if err == nil {
			defer cur.Close(ctx)
			for cur.Next(ctx) {
				docs = append(docs, append(bson.Raw(nil), cur.Current...))
			}
			if cur.Err() == nil {
				return docs, nil
			}
			docs = nil
		}
	}
	cur, err := c.db(db).Collection(coll).Find(ctx, bson.D{}, options.Find().SetLimit(int64(n)))
	if err != nil {
		return nil, c.clean(err)
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		docs = append(docs, append(bson.Raw(nil), cur.Current...))
	}
	return docs, c.clean(cur.Err())
}

// indexesOf 集合的索引。
func (c *Conn) indexesOf(ctx context.Context, db, coll string) ([]driver.CollectionIndex, error) {
	cur, err := c.db(db).Collection(coll).Indexes().List(ctx)
	if err != nil {
		return nil, c.clean(err)
	}
	defer cur.Close(ctx)
	var out []driver.CollectionIndex
	for cur.Next(ctx) {
		d := cur.Current
		ix := driver.CollectionIndex{}
		ix.Name, _ = d.Lookup("name").StringValueOK()
		if k, err := d.LookupErr("key"); err == nil {
			elems, _ := bson.Raw(k.Value).Elements()
			for _, e := range elems {
				ix.Keys = append(ix.Keys, driver.IndexKey{Field: e.Key(), Order: keyOrder(e.Value())})
			}
		}
		ix.Unique, _ = d.Lookup("unique").BooleanOK()
		ix.Sparse, _ = d.Lookup("sparse").BooleanOK()
		if v, err := d.LookupErr("expireAfterSeconds"); err == nil {
			if n, ok := v.AsInt64OK(); ok {
				ix.TTL = &n
			}
		}
		if v, err := d.LookupErr("partialFilterExpression"); err == nil {
			ix.Partial = json.RawMessage(rawJSON(v, modeExact))
		}
		opts := bson.D{}
		elems, _ := d.Elements()
		for _, e := range elems {
			switch e.Key() {
			case "v", "key", "name", "unique", "sparse", "expireAfterSeconds", "partialFilterExpression", "ns":
				continue
			}
			opts = append(opts, bson.E{Key: e.Key(), Value: e.Value()})
		}
		if len(opts) > 0 {
			ix.Options = json.RawMessage(docJSON(rawOf(opts), modeExact))
		}
		out = append(out, ix)
	}
	return out, c.clean(cur.Err())
}

// keyOrder 索引键的方向或类型（1、-1、"text"、"2dsphere"、"hashed"…）。
func keyOrder(v bson.RawValue) any {
	switch v.Type {
	case bson.TypeInt32:
		return int64(v.Int32())
	case bson.TypeInt64:
		return v.Int64()
	case bson.TypeDouble:
		f := v.Double()
		if f == float64(int64(f)) {
			return int64(f)
		}
		return f
	case bson.TypeString:
		return v.StringValue()
	case bson.TypeDecimal128:
		return v.Decimal128().String()
	}
	return json.RawMessage(rawJSON(v, modeExact))
}

// Collection 实现 driver.StructureReader。
func (c *Conn) Collection(ctx context.Context, catalog, db, name string) (*driver.CollectionInfo, error) {
	list, err := c.listColls(ctx, db, bson.D{{Key: "name", Value: name}})
	if err != nil {
		return nil, err
	}
	if len(list) == 0 {
		// GridFS 桶
		files, err2 := c.listColls(ctx, db, bson.D{{Key: "name", Value: name + ".files"}})
		if err2 == nil && len(files) == 1 {
			ci, err := c.Collection(ctx, catalog, db, name+".files")
			if err != nil {
				return nil, err
			}
			ci.Kind, ci.Name, ci.Key = driver.NavGridFS, name, nil
			if ci.Extra == nil {
				ci.Extra = map[string]any{}
			}
			ci.Extra["files"], ci.Extra["chunks"] = name+".files", name+".chunks"
			return ci, nil
		}
		return nil, driver.ErrNotFound
	}
	e := list[0]
	ci := &driver.CollectionInfo{Kind: e.typ, Name: name, DB: db, Extra: map[string]any{"type": e.typ}}
	if e.typ == "collection" || e.typ == "timeseries" {
		ci.Key = []string{"_id"}
		if e.typ == "timeseries" {
			ci.Key = nil
		}
	}
	if ro, ok := e.info.Lookup("readOnly").BooleanOK(); ok {
		ci.Extra["read_only"] = ro
	}
	if u, err := e.info.LookupErr("uuid"); err == nil {
		if st, data, ok := u.BinaryOK(); ok && st == bson.TypeBinaryUUID {
			ci.Extra["uuid"] = formatUUID(data)
		}
	}
	settings := bson.D{}
	if e.options != nil {
		elems, _ := e.options.Elements()
		for _, el := range elems {
			switch el.Key() {
			case "validator":
				ci.Validator = json.RawMessage(rawJSON(el.Value(), modeExact))
			default:
				settings = append(settings, bson.E{Key: el.Key(), Value: el.Value()})
			}
		}
	}
	if len(settings) > 0 {
		ci.Settings = json.RawMessage(docJSON(rawOf(settings), modeExact))
	}
	sctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if e.typ != "view" {
		idx, err := c.indexesOf(sctx, db, name)
		if err == nil {
			ci.Indexes = idx
		}
		if st := c.statsOf(sctx, db, name); st != nil {
			ci.Stats = st
		}
	}
	docs, err := c.sample(sctx, db, name, e.typ == "view", sampleSize)
	if err == nil {
		ci.Sampled = len(docs)
		ci.Fields = sampleFields(docs)
	}
	if ci.Fields == nil {
		ci.Fields = []driver.FieldStat{}
	}
	if ci.Indexes == nil {
		ci.Indexes = []driver.CollectionIndex{}
	}
	return ci, nil
}

// statsOf 集合统计：$collStats.storageStats（分片集合把各分片相加），取不到时退回 collStats 命令。
func (c *Conn) statsOf(ctx context.Context, db, coll string) *driver.Stats {
	cur, err := c.db(db).Collection(coll).Aggregate(ctx, bson.A{bson.D{{Key: "$collStats", Value: bson.D{{Key: "storageStats", Value: bson.D{}}}}}})
	if err == nil {
		defer cur.Close(ctx)
		st := &driver.Stats{}
		ok := false
		for cur.Next(ctx) {
			ss, err := cur.Current.LookupErr("storageStats")
			if err != nil {
				continue
			}
			d := bson.Raw(ss.Value)
			n, _ := d.Lookup("count").AsInt64OK()
			sz, _ := d.Lookup("size").AsInt64OK()
			ssz, _ := d.Lookup("storageSize").AsInt64OK()
			isz, _ := d.Lookup("totalIndexSize").AsInt64OK()
			st.Count += n
			st.Size += sz
			st.StorageSize += ssz
			st.IndexSize += isz
			ok = true
		}
		if ok {
			return st
		}
	}
	raw, err := c.runCmd(ctx, db, bson.D{{Key: "collStats", Value: coll}})
	if err != nil {
		return nil
	}
	n, _ := raw.Lookup("count").AsInt64OK()
	sz, _ := raw.Lookup("size").AsInt64OK()
	ssz, _ := raw.Lookup("storageSize").AsInt64OK()
	isz, _ := raw.Lookup("totalIndexSize").AsInt64OK()
	return &driver.Stats{Count: n, Size: sz, StorageSize: ssz, IndexSize: isz}
}

// Completion 实现 driver.Completer：集合 → 字段（抽样 100 篇，最多 50 个集合，5 分钟缓存）。
func (c *Conn) Completion(ctx context.Context, catalog, db string) (map[string][]string, error) {
	c.mu.Lock()
	if e, ok := c.comp[db]; ok && time.Since(e.at) < 5*time.Minute {
		c.mu.Unlock()
		return e.fields, nil
	}
	c.mu.Unlock()
	list, err := c.listColls(ctx, db, nil)
	if err != nil {
		return nil, err
	}
	out := map[string][]string{}
	sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	sampled := 0
	names := make([]string, 0, len(list))
	types := map[string]string{}
	for _, e := range list {
		names = append(names, e.name)
		types[e.name] = e.typ
	}
	sortStrings(names)
	for _, n := range names {
		out[n] = []string{}
		if sampled >= 50 || strings.HasPrefix(n, "system.") || sctx.Err() != nil {
			continue
		}
		sampled++
		docs, err := c.sample(sctx, db, n, types[n] == "view", 100)
		if err != nil {
			continue
		}
		for _, f := range sampleFields(docs) {
			out[n] = append(out[n], f.Name)
		}
	}
	c.mu.Lock()
	c.comp[db] = compEntry{at: time.Now(), fields: out}
	c.mu.Unlock()
	return out, nil
}

func formatUUID(b []byte) string {
	const hex = "0123456789abcdef"
	if len(b) != 16 {
		return ""
	}
	out := make([]byte, 0, 36)
	for i, x := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out = append(out, '-')
		}
		out = append(out, hex[x>>4], hex[x&15])
	}
	return string(out)
}

var (
	_ driver.StructureReader = (*Conn)(nil)
	_ driver.Completer       = (*Conn)(nil)
)
