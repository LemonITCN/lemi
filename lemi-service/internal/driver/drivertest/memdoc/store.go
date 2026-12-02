// Package memdoc 是只在测试里使用的内存文档驱动（ID memdoc，查询语言 memdoc）：用尽量少的代码实现
// navigate / query / edit / introspect / monitor / users 等通用接口，证明主干的通用路径（对象树、控制台、表格浏览与编辑、
// 结构、导入导出、AI 白名单、连接池键）不依赖关系库。它也是写新驱动时的参考实现。
//
// 不要在生产代码里引用它：装配（internal/app）不导入，驱动列表里就没有它；测试用 import _ ".../drivertest/memdoc" 注册。
//
// 数据按连接参数 store 共享（同一个 store 名的多次 Open 看到同一份数据，像一台真实的服务器），分 catalog → 库 → 集合。
// 查询语言每行一条命令：
//
//	find <集合> [过滤器 JSON]          返回文档（结果集，model=document）
//	count <集合> [过滤器 JSON]         返回数量（kind=text）
//	insert <集合> <文档 JSON>
//	update <集合> <过滤器 JSON> <$set 的字段 JSON>
//	delete <集合> <过滤器 JSON>
//	drop <集合>                        删除集合（DDL，危险）
//	dropdb                             删除当前库（危险，任何档位都要确认）
//	stats                              库的统计（kind=doc）
//	ping                               返回 PONG（kind=text）
//	use <库>                           切换当前库
//	shutdown                           一律禁止
//	# 注释
package memdoc

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// oid 是文档 ID（24 位十六进制，模仿 Mongo 的 ObjectId）。
type oid string

func newOID() oid {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return oid(hex.EncodeToString(b))
}

// doc 是一篇文档；keys 记录字段顺序（_id 在最前）。
type doc struct {
	keys []string
	m    map[string]any
}

func (d *doc) get(k string) (any, bool) {
	v, ok := d.m[k]
	return v, ok
}

func (d *doc) set(k string, v any) {
	if _, ok := d.m[k]; !ok {
		d.keys = append(d.keys, k)
	}
	d.m[k] = v
}

func (d *doc) unset(k string) {
	if _, ok := d.m[k]; !ok {
		return
	}
	delete(d.m, k)
	for i, x := range d.keys {
		if x == k {
			d.keys = append(d.keys[:i], d.keys[i+1:]...)
			break
		}
	}
}

func (d *doc) clone() *doc {
	c := &doc{keys: append([]string(nil), d.keys...), m: make(map[string]any, len(d.m))}
	for k, v := range d.m {
		c.m[k] = v
	}
	return c
}

type index struct {
	name   string
	keys   []string
	unique bool
}

type coll struct {
	docs    []*doc
	indexes []index
}

type database struct {
	colls map[string]*coll
}

type catalog struct {
	dbs map[string]*database
}

// account 是测试用的账号。
type account struct {
	user, roles string
}

// Store 是一台「服务器」的全部数据。
type Store struct {
	mu       sync.Mutex
	catalogs map[string]*catalog
	accounts []account
	ops      int64
	opens    []OpenRecord
}

// OpenRecord 记录一次 Open（测试连接池的键）。
type OpenRecord struct {
	Catalog      string
	ReadOnlyPool bool
}

var (
	storesMu sync.Mutex
	stores   = map[string]*Store{}
)

// Get 取（或新建）名为 name 的存储。
func Get(name string) *Store {
	storesMu.Lock()
	defer storesMu.Unlock()
	s := stores[name]
	if s == nil {
		s = &Store{catalogs: map[string]*catalog{}}
		stores[name] = s
	}
	return s
}

// Opens 这个存储被 Open 的记录（每个连接池一次）。
func (s *Store) Opens() []OpenRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]OpenRecord(nil), s.opens...)
}

func (s *Store) cat(name string, create bool) *catalog {
	c := s.catalogs[name]
	if c == nil && create {
		c = &catalog{dbs: map[string]*database{}}
		s.catalogs[name] = c
	}
	return c
}

func (s *Store) db(cat, name string, create bool) *database {
	c := s.cat(cat, create)
	if c == nil {
		return nil
	}
	d := c.dbs[name]
	if d == nil && create {
		d = &database{colls: map[string]*coll{}}
		c.dbs[name] = d
	}
	return d
}

func (s *Store) coll(cat, db, name string, create bool) *coll {
	d := s.db(cat, db, create)
	if d == nil {
		return nil
	}
	c := d.colls[name]
	if c == nil && create {
		c = &coll{indexes: []index{{name: "_id_", keys: []string{"_id"}, unique: true}}}
		d.colls[name] = c
	}
	return c
}

// Seed 在测试里直接放入文档（值为 JSON 解码后的形式；没有 _id 时自动生成）。
func (s *Store) Seed(cat, db, collName string, docs ...map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.coll(cat, db, collName, true)
	for _, m := range docs {
		c.docs = append(c.docs, fromJSON(m))
	}
}

// AddAccount 放入一个测试账号。
func (s *Store) AddAccount(user, roles string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.accounts = append(s.accounts, account{user: user, roles: roles})
}

// Count 集合里的文档数（测试断言用）。
func (s *Store) Count(cat, db, collName string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.coll(cat, db, collName, false)
	if c == nil {
		return -1
	}
	return len(c.docs)
}

// Doc 按 _id 取一篇文档的普通 JSON 形式（测试断言用）。
func (s *Store) Doc(cat, db, collName, id string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.coll(cat, db, collName, false)
	if c == nil {
		return nil
	}
	for _, d := range c.docs {
		if string(idOf(d)) == id {
			out := map[string]any{}
			for _, k := range d.keys {
				out[k] = plain(d.m[k])
			}
			return out
		}
	}
	return nil
}

// fromJSON 把 JSON 解码后的对象变成文档：_id 为 {"$oid": …} 或字符串时转成 oid，没有就生成。
func fromJSON(m map[string]any) *doc {
	d := &doc{m: map[string]any{}}
	id := newOID()
	if v, ok := m["_id"]; ok {
		if x, ok := toOID(v); ok {
			id = x
		}
	}
	d.set("_id", id)
	keys := make([]string, 0, len(m))
	for k := range m {
		if k != "_id" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		d.set(k, normalize(m[k]))
	}
	return d
}

func toOID(v any) (oid, bool) {
	switch x := v.(type) {
	case oid:
		return x, true
	case string:
		if len(x) == 24 {
			if _, err := hex.DecodeString(x); err == nil {
				return oid(x), true
			}
		}
		return oid(x), true
	case map[string]any:
		if s, ok := x["$oid"].(string); ok {
			return oid(s), true
		}
	}
	return "", false
}

func idOf(d *doc) oid {
	id, _ := d.m["_id"].(oid)
	return id
}

// normalize 把 JSON 数字统一成 float64（json.Number 也转）。
func normalize(v any) any {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return x.String()
		}
		return f
	case map[string]any:
		if s, ok := x["$oid"].(string); ok && len(x) == 1 {
			return oid(s)
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = normalize(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalize(e)
		}
		return out
	}
	return v
}

// plain 内部值 → 普通 JSON 值（oid 写成 {"$oid": …}）。
func plain(v any) any {
	switch x := v.(type) {
	case oid:
		return map[string]any{"$oid": string(x)}
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = plain(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = plain(e)
		}
		return out
	}
	return v
}

// ---------------- 过滤与排序 ----------------

func number(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil && !math.IsNaN(f)
	}
	return 0, false
}

func equal(a, b any) bool {
	a, b = normalize(a), normalize(b)
	if fa, ok := number(a); ok {
		if fb, ok := number(b); ok {
			_, as := a.(string)
			_, bs := b.(string)
			if !as && !bs {
				return fa == fb
			}
		}
	}
	ja, _ := json.Marshal(plain(a))
	jb, _ := json.Marshal(plain(b))
	return string(ja) == string(jb)
}

func compare(a, b any) int {
	if fa, ok := number(a); ok {
		if fb, ok := number(b); ok {
			switch {
			case fa < fb:
				return -1
			case fa > fb:
				return 1
			}
			return 0
		}
	}
	sa, sb := fmt.Sprint(plain(a)), fmt.Sprint(plain(b))
	return strings.Compare(sa, sb)
}

// match 文档是否满足过滤器：{字段: 值} 等值，{字段: {$gt, $gte, $lt, $lte, $ne, $in, $exists}}。
func match(d *doc, filter map[string]any) (bool, error) {
	for field, cond := range filter {
		v, has := d.get(field)
		if field == "_id" {
			if id, ok := toOID(cond); ok {
				if idOf(d) != id {
					return false, nil
				}
				continue
			}
		}
		ops, isOps := cond.(map[string]any)
		if isOps && len(ops) > 0 && strings.HasPrefix(firstKey(ops), "$") {
			for op, arg := range ops {
				ok, err := matchOp(v, has, op, arg)
				if err != nil {
					return false, err
				}
				if !ok {
					return false, nil
				}
			}
			continue
		}
		if !has || !equal(v, cond) {
			return false, nil
		}
	}
	return true, nil
}

func firstKey(m map[string]any) string {
	for k := range m {
		return k
	}
	return ""
}

func matchOp(v any, has bool, op string, arg any) (bool, error) {
	switch op {
	case "$exists":
		want, _ := arg.(bool)
		return has == want, nil
	case "$ne":
		return !has || !equal(v, arg), nil
	case "$in":
		list, ok := arg.([]any)
		if !ok {
			return false, fmt.Errorf("$in 需要数组")
		}
		for _, x := range list {
			if has && equal(v, x) {
				return true, nil
			}
		}
		return false, nil
	case "$gt", "$gte", "$lt", "$lte":
		if !has {
			return false, nil
		}
		c := compare(v, arg)
		switch op {
		case "$gt":
			return c > 0, nil
		case "$gte":
			return c >= 0, nil
		case "$lt":
			return c < 0, nil
		}
		return c <= 0, nil
	}
	return false, fmt.Errorf("不支持的运算符 %s", op)
}

// parseJSONObject 解析一个 JSON 对象（空串为空对象）。
func parseJSONObject(s string) (map[string]any, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return map[string]any{}, nil
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("不是合法的 JSON 对象：%v", err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

type sortKey struct {
	field string
	desc  bool
}

func parseSort(s string) ([]sortKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil || t != json.Delim('{') {
		return nil, fmt.Errorf("排序必须是 JSON 对象，例如 {\"age\": -1}")
	}
	var out []sortKey
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var dir any
		if err := dec.Decode(&dir); err != nil {
			return nil, err
		}
		f, _ := number(dir)
		out = append(out, sortKey{field: fmt.Sprint(k), desc: f < 0})
	}
	return out, nil
}

func sortDocs(docs []*doc, keys []sortKey) {
	if len(keys) == 0 {
		return
	}
	sort.SliceStable(docs, func(i, j int) bool {
		for _, k := range keys {
			a, _ := docs[i].get(k.field)
			b, _ := docs[j].get(k.field)
			c := compare(a, b)
			if c == 0 {
				continue
			}
			if k.desc {
				return c > 0
			}
			return c < 0
		}
		return false
	})
}
