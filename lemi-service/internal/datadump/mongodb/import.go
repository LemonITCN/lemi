package mongodb

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// ImportOptions 是导入选项。
type ImportOptions struct {
	// Mapping 包里的库名 → 目标库名（没有的按原名）。
	Mapping map[string]string
	// Only 只导入这些库（包里的库名，空 = 全部）。
	Only []string
	// Drop 目标集合已存在时先删除（还原前预检要求用户确认）。
	Drop bool
	// Progress 开始导入一个集合；AddDocs 已导入的文档数增量。
	Progress func(db, coll string)
	AddDocs  func(n int64)
	// BatchDocs / BatchBytes 每批插入的上限（默认 1000 篇 / 16 MB）。
	BatchDocs  int
	BatchBytes int
}

// ImportResult 是导入结果。
type ImportResult struct {
	Databases   []string `json:"databases"`
	Collections int      `json:"collections"`
	Views       int      `json:"views"`
	Documents   int64    `json:"documents"`
	Indexes     int      `json:"indexes"`
	Warnings    []string `json:"warnings,omitempty"`
}

func (o *ImportOptions) target(db string) string {
	if t, ok := o.Mapping[db]; ok && t != "" {
		return t
	}
	return db
}

func (o *ImportOptions) wanted(db string) bool {
	if len(o.Only) == 0 {
		return true
	}
	for _, x := range o.Only {
		if x == db {
			return true
		}
	}
	return false
}

// maxLine 一行（一篇文档）的上限：canonical Extended JSON 比 BSON 大，留足余量。
const maxLine = 128 << 20

// readLine 读一行（不含换行），超过上限报错。
func readLine(br *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		chunk, err := br.ReadSlice('\n')
		out = append(out, chunk...)
		if len(out) > maxLine {
			return nil, errors.New("一行超过 128 MB，文件可能已损坏")
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			if err == io.EOF && len(out) > 0 {
				return bytes.TrimRight(out, "\r\n"), nil
			}
			return nil, err
		}
		return bytes.TrimRight(out, "\r\n"), nil
	}
}

// inserter 按批插入（保持顺序，跳过校验规则：还原的数据以备份为准）。
type inserter struct {
	ctx      context.Context
	coll     *mongo.Collection
	maxDocs  int
	maxBytes int
	batch    []any
	size     int
	n        int64
	add      func(int64)
	// bypass 跳过校验规则（集合有校验规则时；需要 bypassDocumentValidation 权限，所以没有校验规则时不设）
	bypass bool
}

func (in *inserter) put(doc bson.Raw) error {
	if len(in.batch) > 0 && (len(in.batch) >= in.maxDocs || in.size+len(doc) > in.maxBytes) {
		if err := in.flush(); err != nil {
			return err
		}
	}
	in.batch = append(in.batch, doc)
	in.size += len(doc)
	return nil
}

func (in *inserter) flush() error {
	if len(in.batch) == 0 {
		return nil
	}
	o := options.InsertMany().SetOrdered(true)
	if in.bypass {
		o.SetBypassDocumentValidation(true)
	}
	_, err := in.coll.InsertMany(in.ctx, in.batch, o)
	if err != nil {
		return err
	}
	in.n += int64(len(in.batch))
	if in.add != nil {
		in.add(int64(len(in.batch)))
	}
	in.batch, in.size = in.batch[:0], 0
	return nil
}

func newInserter(ctx context.Context, coll *mongo.Collection, o *ImportOptions) *inserter {
	maxDocs, maxBytes := o.BatchDocs, o.BatchBytes
	if maxDocs <= 0 {
		maxDocs = 1000
	}
	if maxBytes <= 0 {
		maxBytes = 16 << 20
	}
	return &inserter{ctx: ctx, coll: coll, maxDocs: maxDocs, maxBytes: maxBytes, add: o.AddDocs}
}

// pendingColl 是正在导入的集合（meta 已读、等数据与索引）。
type pendingColl struct {
	srcDB, name, typ string
	target           *mongo.Database
	options          bson.Raw
	indexes          []bson.Raw
	in               *inserter
	prefix           string
}

// dropIfExists 删除目标集合（不存在不算错）。
func dropIfExists(ctx context.Context, db *mongo.Database, name string) error {
	err := db.Collection(name).Drop(ctx)
	var ce mongo.CommandError
	if err != nil && errors.As(err, &ce) && ce.Code == 26 {
		return nil
	}
	return err
}

// createColl 按选项建集合（视图、时序、固定、聚簇集合都走 create 命令）。
func createColl(ctx context.Context, db *mongo.Database, name string, opts bson.Raw) error {
	cmd := bson.D{{Key: "create", Value: name}}
	if opts != nil {
		elems, _ := opts.Elements()
		for _, e := range elems {
			switch e.Key() {
			case "uuid", "encryptedFields":
				continue
			}
			cmd = append(cmd, bson.E{Key: e.Key(), Value: e.Value()})
		}
	}
	return db.RunCommand(ctx, cmd).Err()
}

// createIndexes 按清单建索引（_id_ 与聚簇索引由集合自带）。
func createIndexes(ctx context.Context, db *mongo.Database, coll string, indexes []bson.Raw) (int, error) {
	var specs bson.A
	for _, ix := range indexes {
		if n, _ := ix.Lookup("name").StringValueOK(); n == "_id_" {
			continue
		}
		if c, ok := ix.Lookup("clustered").BooleanOK(); ok && c {
			continue
		}
		spec := bson.D{}
		elems, _ := ix.Elements()
		for _, e := range elems {
			switch e.Key() {
			case "v", "ns", "background":
				continue
			}
			spec = append(spec, bson.E{Key: e.Key(), Value: e.Value()})
		}
		specs = append(specs, spec)
	}
	if len(specs) == 0 {
		return 0, nil
	}
	err := db.RunCommand(ctx, bson.D{{Key: "createIndexes", Value: coll}, {Key: "indexes", Value: specs}}).Err()
	return len(specs), err
}

// Import 导入 .lemimongo 包（tar 流）。
func Import(ctx context.Context, client *mongo.Client, r io.Reader, opt ImportOptions) (*ImportResult, error) {
	tr := tar.NewReader(r)
	res := &ImportResult{Databases: []string{}}
	seenDB := map[string]bool{}
	var cur *pendingColl
	var views []*pendingColl
	finish := func() error {
		if cur == nil {
			return nil
		}
		p := cur
		cur = nil
		if p.in != nil {
			if err := p.in.flush(); err != nil {
				return fmt.Errorf("导入 %s.%s 失败：%w", p.srcDB, p.name, err)
			}
			res.Documents += p.in.n
		}
		if p.typ != "view" {
			n, err := createIndexes(ctx, p.target, p.name, p.indexes)
			if err != nil {
				return fmt.Errorf("给 %s.%s 建索引失败：%w", p.srcDB, p.name, err)
			}
			res.Indexes += n
		}
		return nil
	}
	sawManifest := false
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取包失败：%w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		name := hdr.Name
		switch {
		case name == ManifestName:
			if err := finish(); err != nil {
				return nil, err
			}
			var m Manifest
			if err := json.NewDecoder(io.LimitReader(tr, 64<<20)).Decode(&m); err != nil {
				return nil, fmt.Errorf("包清单损坏：%w", err)
			}
			if m.Format != FormatVersion {
				return nil, fmt.Errorf("不认识的包格式 %q", m.Format)
			}
			sawManifest = true
		case strings.HasSuffix(name, "/meta.json"):
			if err := finish(); err != nil {
				return nil, err
			}
			b, err := io.ReadAll(io.LimitReader(tr, 64<<20))
			if err != nil {
				return nil, err
			}
			var meta bson.Raw
			if err := bson.UnmarshalExtJSON(b, true, &meta); err != nil {
				return nil, fmt.Errorf("%s 损坏：%w", name, err)
			}
			if f, _ := meta.Lookup("format").StringValueOK(); f != FormatVersion {
				return nil, fmt.Errorf("不认识的包格式 %q", f)
			}
			p := &pendingColl{prefix: strings.TrimSuffix(name, "meta.json")}
			p.srcDB, _ = meta.Lookup("db").StringValueOK()
			p.name, _ = meta.Lookup("name").StringValueOK()
			p.typ, _ = meta.Lookup("type").StringValueOK()
			if p.srcDB == "" || p.name == "" {
				return nil, fmt.Errorf("%s 缺少库名或集合名", name)
			}
			if !opt.wanted(p.srcDB) {
				continue
			}
			if v, err := meta.LookupErr("options"); err == nil {
				p.options, _ = v.DocumentOK()
			}
			if v, err := meta.LookupErr("indexes"); err == nil {
				vals, _ := bson.Raw(v.Value).Values()
				for _, x := range vals {
					if d, ok := x.DocumentOK(); ok {
						p.indexes = append(p.indexes, d)
					}
				}
			}
			tdb := opt.target(p.srcDB)
			p.target = client.Database(tdb)
			if !seenDB[tdb] {
				seenDB[tdb] = true
				res.Databases = append(res.Databases, tdb)
			}
			if opt.Progress != nil {
				opt.Progress(tdb, p.name)
			}
			if opt.Drop {
				if err := dropIfExists(ctx, p.target, p.name); err != nil {
					return nil, fmt.Errorf("删除 %s.%s 失败：%w", tdb, p.name, err)
				}
			}
			if p.typ == "view" {
				views = append(views, p)
				continue
			}
			if err := createColl(ctx, p.target, p.name, p.options); err != nil {
				return nil, fmt.Errorf("创建 %s.%s 失败：%w", tdb, p.name, err)
			}
			res.Collections++
			p.in = newInserter(ctx, p.target.Collection(p.name), &opt)
			if p.options != nil {
				if _, err := p.options.LookupErr("validator"); err == nil {
					p.in.bypass = true
				}
			}
			cur = p
		case strings.HasSuffix(name, ".ndjson"):
			if cur == nil || !strings.HasPrefix(name, cur.prefix) {
				// 没选的库，或者包里的顺序不对：跳过这一段
				continue
			}
			br := bufio.NewReaderSize(tr, 1<<20)
			for {
				line, err := readLine(br)
				if err == io.EOF {
					break
				}
				if err != nil {
					return nil, fmt.Errorf("读取 %s 失败：%w", name, err)
				}
				if len(bytes.TrimSpace(line)) == 0 {
					continue
				}
				var doc bson.Raw
				if err := bson.UnmarshalExtJSON(line, true, &doc); err != nil {
					return nil, fmt.Errorf("%s 里有一行不是合法的 Extended JSON：%w", name, err)
				}
				if err := cur.in.put(doc); err != nil {
					return nil, fmt.Errorf("导入 %s.%s 失败：%w", cur.srcDB, cur.name, err)
				}
			}
		}
	}
	if err := finish(); err != nil {
		return nil, err
	}
	for _, v := range views {
		if err := createColl(ctx, v.target, v.name, v.options); err != nil {
			return nil, fmt.Errorf("创建视图 %s.%s 失败：%w", v.target.Name(), v.name, err)
		}
		res.Views++
	}
	if !sawManifest {
		res.Warnings = append(res.Warnings, "包里没有清单文件，可能不完整")
	}
	return res, nil
}

// JSONImportOptions 是 mongoexport JSON 的导入选项。
type JSONImportOptions struct {
	BatchDocs  int
	BatchBytes int
	AddDocs    func(n int64)
}

// ImportJSON 导入 mongoexport 的输出（每行一篇，或 --jsonArray 的数组；relaxed 与 canonical 都认，字段顺序保留）。
func ImportJSON(ctx context.Context, coll *mongo.Collection, r io.Reader, opt JSONImportOptions) (int64, error) {
	br := bufio.NewReaderSize(r, 1<<20)
	in := newInserter(ctx, coll, &ImportOptions{BatchDocs: opt.BatchDocs, BatchBytes: opt.BatchBytes, AddDocs: opt.AddDocs})
	// 去掉 UTF-8 BOM，看第一个非空白字符
	if b, _ := br.Peek(3); len(b) == 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		_, _ = br.Discard(3)
	}
	first := byte(0)
	for {
		b, err := br.Peek(1)
		if err != nil {
			if err == io.EOF {
				return 0, nil
			}
			return 0, err
		}
		if b[0] == ' ' || b[0] == '\t' || b[0] == '\r' || b[0] == '\n' {
			_, _ = br.Discard(1)
			continue
		}
		first = b[0]
		break
	}
	put := func(text []byte, n int64) error {
		var doc bson.Raw
		if err := bson.UnmarshalExtJSON(text, false, &doc); err != nil {
			return fmt.Errorf("第 %d 篇不是合法的 Extended JSON：%w", n, err)
		}
		return in.put(doc)
	}
	var n int64
	if first == '[' {
		dec := json.NewDecoder(br)
		if _, err := dec.Token(); err != nil {
			return 0, err
		}
		for dec.More() {
			var raw json.RawMessage
			if err := dec.Decode(&raw); err != nil {
				return in.n, fmt.Errorf("第 %d 篇不是合法的 JSON：%w", n+1, err)
			}
			n++
			if err := put(raw, n); err != nil {
				return in.n, err
			}
		}
	} else {
		for {
			line, err := readLine(br)
			if err == io.EOF {
				break
			}
			if err != nil {
				return in.n, err
			}
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			n++
			if err := put(line, n); err != nil {
				return in.n, err
			}
		}
	}
	if err := in.flush(); err != nil {
		return in.n, err
	}
	return in.n, nil
}
