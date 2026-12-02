package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
)

// 非关系库的结构（docs/drivers.md §7）：GET /connections/{cid}/databases/{db}/tables/{table} 对关系库返回 TableInfo，
// 对非关系库返回 CollectionInfo。

// CollectionInfo 是集合 / 索引 / 键的结构。
type CollectionInfo struct {
	// Kind collection | view | gridfs | index | datastream | alias | key
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Catalog string `json:"catalog,omitempty"`
	DB      string `json:"db"`
	// Fields 字段（Mongo 抽样推断，ES 取映射；嵌套字段用点号路径 address.city）。
	Fields []FieldStat `json:"fields"`
	// Sampled 抽样的文档数（Mongo 默认 1000）；0 表示来自映射或没有抽样。
	Sampled int               `json:"sampled,omitempty"`
	Indexes []CollectionIndex `json:"indexes"`
	// Key 表格编辑用的键（_id；ES 为 _id），空表示不能编辑。
	Key []string `json:"key,omitempty"`
	// Validator Mongo 的 $jsonSchema 校验规则。
	Validator any `json:"validator,omitempty"`
	// Mapping ES 的 mappings。
	Mapping any `json:"mapping,omitempty"`
	// Settings ES 的 settings / Mongo 的集合选项（capped、timeseries、collation）。
	Settings any      `json:"settings,omitempty"`
	Aliases  []string `json:"aliases,omitempty"`
	Stats    *Stats   `json:"stats,omitempty"`
	Comment  string   `json:"comment,omitempty"`
	// Extra 驱动特有的信息（Redis 键的类型、编码等）。
	Extra map[string]any `json:"extra,omitempty"`
}

// FieldStat 是一个字段的类型分布。
type FieldStat struct {
	Name string `json:"name"`
	// Types 类型 → 占比（0–1），例如 {"string": 0.97, "null": 0.03}；来自映射时为 {"keyword": 1}。
	Types map[string]float64 `json:"types"`
	// Count 有这个字段的文档数（抽样内）。
	Count int64 `json:"count"`
	// Sample 一个示例值（按单元格编码）。
	Sample any `json:"sample,omitempty"`
}

// Stats 是集合 / 索引的统计。
type Stats struct {
	Count       int64 `json:"count"`
	Size        int64 `json:"size"`
	StorageSize int64 `json:"storage_size,omitempty"`
	IndexSize   int64 `json:"index_size,omitempty"`
}

// CollectionIndex 是集合上的一个索引。
type CollectionIndex struct {
	Name string `json:"name"`
	// Keys 有序的索引键，JSON 为对象 {"age": 1, "name": -1}（值为 1 / -1 / "text" / "2dsphere" / "hashed"…），保持顺序。
	Keys    IndexKeys `json:"keys"`
	Unique  bool      `json:"unique"`
	Sparse  bool      `json:"sparse"`
	TTL     *int64    `json:"ttl"`     // expireAfterSeconds
	Partial any       `json:"partial"` // partialFilterExpression
	Options any       `json:"options,omitempty"`
}

// IndexKey 是索引的一个键。
type IndexKey struct {
	Field string
	Order any // 1、-1 或索引类型字符串
}

// IndexKeys 是有序的索引键，JSON 编码为保持顺序的对象。
type IndexKeys []IndexKey

// MarshalJSON 按顺序写成 JSON 对象。
func (k IndexKeys) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, x := range k {
		if i > 0 {
			b.WriteByte(',')
		}
		name, _ := json.Marshal(x.Field)
		val, err := json.Marshal(x.Order)
		if err != nil {
			return nil, err
		}
		b.Write(name)
		b.WriteByte(':')
		b.Write(val)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// UnmarshalJSON 按顺序读 JSON 对象。
func (k *IndexKeys) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil {
		return err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return errors.New("索引键必须是 JSON 对象")
	}
	out := IndexKeys{}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		name, _ := t.(string)
		var v any
		if err := dec.Decode(&v); err != nil {
			return err
		}
		if n, ok := v.(json.Number); ok {
			if i, err := n.Int64(); err == nil {
				v = i
			} else if f, err := n.Float64(); err == nil {
				v = f
			}
		}
		out = append(out, IndexKey{Field: name, Order: v})
	}
	*k = out
	return nil
}

// StructureReader 是非关系库的结构能力（introspect）：集合、视图、索引、键的结构。不存在时返回 ErrNotFound。
type StructureReader interface {
	Collection(ctx context.Context, catalog, db, name string) (*CollectionInfo, error)
}
