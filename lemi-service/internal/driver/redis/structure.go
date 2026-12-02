package redis

import (
	"bytes"
	"context"
	"sort"
	"strconv"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 结构与补全（docs/drivers/redis.md §9）。

// valueKind 一个值看起来是什么：int、float、json、string。
func valueKind(v string) string {
	if _, err := strconv.ParseInt(v, 10, 64); err == nil {
		return "int"
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil {
		return "float"
	}
	if len(v) > 1 && (v[0] == '{' || v[0] == '[') && jsonValid(v) {
		return "json"
	}
	return "string"
}

// Collection 实现 driver.StructureReader：键的结构（hash 为抽样的字段）。
func (c *Conn) Collection(ctx context.Context, catalog, db, name string) (*driver.CollectionInfo, error) {
	n, err := c.parseDB(db)
	if err != nil {
		return nil, err
	}
	cl, err := c.client(n)
	if err != nil {
		return nil, err
	}
	key := rsyntax.DecodeKeyString(name)
	ki, err := c.keyInfo(ctx, cl, key)
	if err != nil {
		return nil, err
	}
	cols, keyCols := keyColumns(ki.Type, name, strconv.Itoa(n))
	ci := &driver.CollectionInfo{Kind: "key", Name: name, DB: strconv.Itoa(n), Indexes: []driver.CollectionIndex{}, Key: keyCols,
		Stats: &driver.Stats{Count: ki.Length, Size: ki.Memory}, Extra: map[string]any{"type": ki.Type, "ttl": ki.TTL, "encoding": ki.Encoding}}
	if ki.Type == "hash" {
		items, _, err := scanMembers(ctx, cl, "HSCAN", key, "", "", 200, 2)
		if err != nil {
			return nil, err
		}
		for i := 0; i+1 < len(items) && len(ci.Fields) < 200; i += 2 {
			ci.Fields = append(ci.Fields, driver.FieldStat{Name: docString(items[i]), Types: map[string]float64{valueKind(items[i+1]): 1}, Count: 1,
				Sample: encodeValue(items[i+1], 200)})
		}
		ci.Sampled = len(ci.Fields)
		return ci, nil
	}
	for _, col := range cols {
		ci.Fields = append(ci.Fields, driver.FieldStat{Name: col.Name, Types: map[string]float64{col.Kind: 1}, Count: ki.Length})
	}
	return ci, nil
}

// Completion 实现 driver.Completer：常用键前缀（前两层）与示例键，字段不多的 hash 附上字段名。
func (c *Conn) Completion(ctx context.Context, catalog, db string) (map[string][]string, error) {
	n, err := c.parseDB(db)
	if err != nil {
		return map[string][]string{}, nil
	}
	cl, err := c.client(n)
	if err != nil {
		return nil, err
	}
	keys, _, err := c.scanPage(ctx, n, "", "", nil, 2000, time.Second)
	if err != nil {
		return nil, err
	}
	sort.Slice(keys, func(i, j int) bool { return bytes.Compare(keys[i], keys[j]) < 0 })
	out := map[string][]string{}
	sep := []byte(c.o.sep)
	for _, k := range keys {
		if len(sep) == 0 {
			break
		}
		if i := bytes.Index(k, sep); i >= 0 {
			out[rsyntax.EncodeKey(k[:i+len(sep)])] = []string{}
			if j := bytes.Index(k[i+len(sep):], sep); j >= 0 {
				out[rsyntax.EncodeKey(k[:i+len(sep)+j+len(sep)])] = []string{}
			}
		}
		if len(out) >= 300 {
			break
		}
	}
	sample := keys
	if len(sample) > 300 {
		sample = sample[:300]
	}
	types, err := keyTypes(ctx, cl, sample)
	if err != nil {
		return out, nil
	}
	var hashes []string
	for i, k := range sample {
		if types[i] == "none" {
			continue
		}
		out[rsyntax.EncodeKey(k)] = []string{}
		if types[i] == "hash" && len(hashes) < 50 {
			hashes = append(hashes, string(k))
		}
	}
	if len(hashes) == 0 {
		return out, nil
	}
	lens := make([]*goredis.IntCmd, len(hashes))
	_, _ = cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for i, h := range hashes {
			lens[i] = p.HLen(ctx, h)
		}
		return nil
	})
	var small []string
	for i, h := range hashes {
		if n, err := lens[i].Result(); err == nil && n > 0 && n <= 100 {
			small = append(small, h)
		}
	}
	fields := make([]*goredis.StringSliceCmd, len(small))
	_, _ = cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for i, h := range small {
			fields[i] = p.HKeys(ctx, h)
		}
		return nil
	})
	for i, h := range small {
		if fs, err := fields[i].Result(); err == nil {
			list := make([]string, len(fs))
			for j, f := range fs {
				list[j] = docString(f)
			}
			sort.Strings(list)
			out[rsyntax.EncodeKey([]byte(h))] = list
		}
	}
	return out, nil
}

var (
	_ driver.StructureReader = (*Conn)(nil)
	_ driver.Completer       = (*Conn)(nil)
)
