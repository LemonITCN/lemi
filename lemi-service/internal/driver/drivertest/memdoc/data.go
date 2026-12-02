package memdoc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// ---------------- 表格浏览与编辑（docs/drivers.md §5，document 模型） ----------------

func (c *Conn) find(q driver.DataRequest) (*coll, []*doc, error) {
	filter, err := parseJSONObject(q.Where)
	if err != nil {
		return nil, nil, fmt.Errorf("筛选条件：%w", err)
	}
	keys, err := parseSort(q.OrderBy)
	if err != nil {
		return nil, nil, err
	}
	co := c.st.coll(c.cat(q.Catalog), q.Database, q.Table, false)
	if co == nil {
		return nil, nil, driver.ErrNotFound
	}
	var docs []*doc
	for _, d := range co.docs {
		ok, err := match(d, filter)
		if err != nil {
			return nil, nil, err
		}
		if ok {
			docs = append(docs, d.clone())
		}
	}
	sortDocs(docs, keys)
	return co, docs, nil
}

// BrowseData 实现 driver.DataBrowser：where 为过滤器 JSON，order_by 为排序 JSON，按 offset / limit 分页。
func (c *Conn) BrowseData(ctx context.Context, q driver.DataRequest) (*driver.DataPage, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	_, docs, err := c.find(q)
	if err != nil {
		return nil, err
	}
	off := q.Offset
	if q.Cursor != "" {
		off, _ = strconv.Atoi(q.Cursor)
	}
	if off > len(docs) {
		off = len(docs)
	}
	end := off + q.Limit
	if q.Limit <= 0 || end > len(docs) {
		end = len(docs)
	}
	page := docs[off:end]
	cols := columnsOf(page)
	res := &driver.Result{Kind: driver.KindRows, Model: driver.ModelDocument, Columns: resultColumns(cols, page, q.Database, q.Table), HasMore: end < len(docs)}
	for _, d := range page {
		res.Rows = append(res.Rows, rowOf(d, cols, q.CellLimit))
	}
	if res.HasMore {
		res.Cursor = strconv.Itoa(end)
	}
	res.Editable = &driver.Editable{OK: !c.readOnly, Database: q.Database, Table: q.Table, Key: []string{"_id"}}
	if c.readOnly {
		res.Editable.Reason = "只读连接"
	}
	return &driver.DataPage{Result: res}, nil
}

// CountData 实现 driver.DataBrowser。
func (c *Conn) CountData(ctx context.Context, q driver.DataRequest) (int64, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	_, docs, err := c.find(q)
	if err != nil {
		return 0, err
	}
	return int64(len(docs)), nil
}

func text(v any) string {
	b, _ := json.Marshal(plain(v))
	return string(b)
}

// ApplyData 实现 driver.DataEditor：先在副本上执行全部修改，全部成功才替换（Atomic = true）；
// update 按 _id 与 old 里的字段等值匹配（乐观并发）。
func (c *Conn) ApplyData(ctx context.Context, req driver.DataApply) (*driver.DataApplyResult, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if c.readOnly && !req.DryRun {
		return nil, driver.ErrReadOnly
	}
	cat := c.cat(req.Catalog)
	res := &driver.DataApplyResult{FailedAt: -1, Atomic: true, Statements: []string{}}
	co := c.st.coll(cat, req.Database, req.Table, false)
	var work []*doc
	if co != nil {
		for _, d := range co.docs {
			work = append(work, d.clone())
		}
	}
	find := func(key map[string]any) (int, error) {
		raw, ok := key["_id"]
		if !ok {
			return -1, errors.New("缺少 _id")
		}
		v, _, err := decodeWire(raw)
		if err != nil {
			return -1, err
		}
		id, ok := toOID(v)
		if !ok {
			return -1, errors.New("_id 不正确")
		}
		for i, d := range work {
			if idOf(d) == id {
				return i, nil
			}
		}
		return -1, nil
	}
	fail := func(i int, err error) (*driver.DataApplyResult, error) {
		res.FailedAt, res.Error, res.Applied = i, err.Error(), 0
		return res, nil
	}
	for i, ch := range req.Changes {
		switch ch.Op {
		case "insert":
			m := map[string]any{}
			for k, raw := range ch.Values {
				v, unset, err := decodeWire(raw)
				if err != nil {
					return fail(i, err)
				}
				if !unset {
					m[k] = v
				}
			}
			d := fromJSON(m)
			res.Statements = append(res.Statements, "insert "+req.Table+" "+text(docMap(d)))
			work = append(work, d)
			res.InsertedKeys = append(res.InsertedKeys, encode(idOf(d), 0))
		case "update":
			idx, err := find(ch.Key)
			if err != nil {
				return fail(i, err)
			}
			set := map[string]any{}
			var unsets []string
			for k, raw := range ch.Set {
				v, unset, err := decodeWire(raw)
				if err != nil {
					return fail(i, err)
				}
				if unset {
					unsets = append(unsets, k)
				} else {
					set[k] = v
				}
			}
			sort.Strings(unsets)
			stmt := "update " + req.Table + " " + text(map[string]any{"_id": ch.Key["_id"]}) + " " + text(set)
			if len(unsets) > 0 {
				stmt += " unset " + strings.Join(unsets, ",")
			}
			res.Statements = append(res.Statements, stmt)
			if req.DryRun {
				continue
			}
			if idx < 0 {
				return fail(i, fmt.Errorf("第 %d 处修改没有生效：该行已被别人修改或删除，请刷新后重试", i+1))
			}
			d := work[idx]
			for k, raw := range ch.Old {
				want, unset, err := decodeWire(raw)
				if err != nil {
					continue
				}
				cur, has := d.get(k)
				if unset {
					if has {
						return fail(i, fmt.Errorf("第 %d 处修改没有生效：该行已被别人修改或删除，请刷新后重试", i+1))
					}
					continue
				}
				if !has || !equal(cur, want) {
					return fail(i, fmt.Errorf("第 %d 处修改没有生效：该行已被别人修改或删除，请刷新后重试", i+1))
				}
			}
			for k, v := range set {
				if k != "_id" {
					d.set(k, v)
				}
			}
			for _, k := range unsets {
				d.unset(k)
			}
		case "delete":
			idx, err := find(ch.Key)
			if err != nil {
				return fail(i, err)
			}
			res.Statements = append(res.Statements, "delete "+req.Table+" "+text(map[string]any{"_id": ch.Key["_id"]}))
			if req.DryRun {
				continue
			}
			if idx < 0 {
				return fail(i, fmt.Errorf("第 %d 处修改没有生效：该行已被别人修改或删除，请刷新后重试", i+1))
			}
			work = append(work[:idx], work[idx+1:]...)
		default:
			return fail(i, fmt.Errorf("不支持的修改类型 %q", ch.Op))
		}
	}
	if req.DryRun {
		res.InsertedKeys = nil
		return res, nil
	}
	if co == nil {
		co = c.st.coll(cat, req.Database, req.Table, true)
	}
	co.docs = work
	c.st.ops += int64(len(req.Changes))
	res.Applied = len(req.Changes)
	return res, nil
}

func docMap(d *doc) map[string]any {
	out := map[string]any{}
	for _, k := range d.keys {
		out[k] = d.m[k]
	}
	return out
}

// ReadCell 实现 driver.CellReader。
func (c *Conn) ReadCell(ctx context.Context, req driver.CellRequest) (any, driver.Column, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	col := driver.Column{Name: req.Column, Kind: "other", Origin: req.Column, Table: req.Table, Database: req.Database}
	co := c.st.coll(c.cat(req.Catalog), req.Database, req.Table, false)
	if co == nil {
		return nil, col, driver.ErrNotFound
	}
	v, _, err := decodeWire(req.Key["_id"])
	if err != nil {
		return nil, col, err
	}
	id, _ := toOID(v)
	for _, d := range co.docs {
		if idOf(d) == id {
			val, ok := d.get(req.Column)
			if !ok {
				return driver.None, col, nil
			}
			return encode(val, req.Limit), col, nil
		}
	}
	return nil, col, driver.ErrNotFound
}

var (
	_ driver.DataBrowser = (*Conn)(nil)
	_ driver.DataEditor  = (*Conn)(nil)
	_ driver.CellReader  = (*Conn)(nil)
)
