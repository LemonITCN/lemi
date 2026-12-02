package grid

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
)

// ChangesetRequest 是 grid.changeset 的参数：三端的编辑状态只记录 edits，提交格式由核心统一生成。
type ChangesetRequest struct {
	DB      string   `json:"db"`
	Table   string   `json:"table"`
	Key     []string `json:"key"`
	Columns []Column `json:"columns"`
	Edits   []Edit   `json:"edits"`
}

// Edit 是一条改动（docs/desktop.md §8.9；两种写法都接受，三端按第一种）：
//
//	{"op": "update", "row": [原始行], "set": {"<列序号>": 新值, ...}}      或 "orig" + "set": [[列序号, 新值], ...]
//	{"op": "insert", "values": {"<列序号>": 值, ...}}                    或 "values": [每列的值；{"$default": true} 表示不写该列]
//	{"op": "delete", "row": [原始行]}                                    或 "orig"
type Edit struct {
	Op     string  `json:"op"`
	Orig   []any   `json:"orig,omitempty"`
	Set    [][]any `json:"set,omitempty"`
	Values []any   `json:"values,omitempty"`
}

// UnmarshalJSON 按上面两种写法解析，单元格里的数值保留原文（json.Number）。
func (e *Edit) UnmarshalJSON(data []byte) error {
	var raw struct {
		Op     string          `json:"op"`
		Row    json.RawMessage `json:"row"`
		Orig   json.RawMessage `json:"orig"`
		Set    json.RawMessage `json:"set"`
		Values json.RawMessage `json:"values"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*e = Edit{Op: raw.Op}
	row := raw.Row
	if len(row) == 0 || string(row) == "null" {
		row = raw.Orig
	}
	if err := decodeNum(row, &e.Orig); err != nil {
		return err
	}
	pairs, err := decodeCells(raw.Set)
	if err != nil {
		return err
	}
	e.Set = pairs
	if v := bytes.TrimSpace(raw.Values); len(v) > 0 && v[0] == '{' {
		cells, err := decodeCells(raw.Values)
		if err != nil {
			return err
		}
		n := 0
		for _, p := range cells {
			c, _ := colIndex(p[0])
			n = max(n, c+1)
		}
		e.Values = make([]any, n)
		for i := range e.Values {
			e.Values[i] = map[string]any{"$default": true}
		}
		for _, p := range cells {
			c, _ := colIndex(p[0])
			e.Values[c] = p[1]
		}
	} else if err := decodeNum(raw.Values, &e.Values); err != nil {
		return err
	}
	return nil
}

func decodeNum(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(v)
}

// decodeCells 把 {"<列序号>": 值} 或 [[列序号, 值], ...] 解析成按列序号排好的 [列序号, 值] 对。
func decodeCells(raw json.RawMessage) ([][]any, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '[' {
		var pairs [][]any
		if err := decodeNum(raw, &pairs); err != nil {
			return nil, err
		}
		return pairs, nil
	}
	var m map[string]any
	if err := decodeNum(raw, &m); err != nil {
		return nil, err
	}
	out := make([][]any, 0, len(m))
	for k, v := range m {
		c, err := strconv.Atoi(strings.TrimSpace(k))
		if err != nil || c < 0 || c > 1<<20 {
			return nil, fmt.Errorf("列序号 %q 不是非负整数", k)
		}
		out = append(out, []any{json.Number(strconv.Itoa(c)), v})
	}
	sort.Slice(out, func(i, j int) bool {
		a, _ := colIndex(out[i][0])
		b, _ := colIndex(out[j][0])
		return a < b
	})
	return out, nil
}

// Change 是 spec §9.2 变更集里的一条：update 输出 op、key、set、old；insert 输出 op、values（可为 {}）；delete 输出 op、key。
type Change struct {
	Op     string
	Key    map[string]any
	Set    map[string]any
	Old    map[string]any
	Values map[string]any
}

// MarshalJSON 按 op 输出对应字段，键的顺序固定。
func (c Change) MarshalJSON() ([]byte, error) {
	o := orderedObject{vals: map[string]any{}}
	add := func(k string, v any) {
		o.keys = append(o.keys, k)
		o.vals[k] = v
	}
	add("op", c.Op)
	nz := func(m map[string]any) map[string]any {
		if m == nil {
			return map[string]any{}
		}
		return m
	}
	switch c.Op {
	case "update":
		add("key", nz(c.Key))
		add("set", nz(c.Set))
		add("old", nz(c.Old))
	case "insert":
		add("values", nz(c.Values))
	default:
		add("key", nz(c.Key))
	}
	return []byte(compactJSON(o)), nil
}

// Decode 解析 grid.* 方法的参数：单元格里的 JSON 数值保留原文（json.Number），不丢精度。
func Decode(raw json.RawMessage, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return apperr.Bad("参数格式不对：%s", err.Error())
	}
	return nil
}

// DecodeChangeset 解析 grid.changeset 的参数（同 Decode）。
func DecodeChangeset(raw json.RawMessage) (ChangesetRequest, error) {
	var req ChangesetRequest
	err := Decode(raw, &req)
	return req, err
}

// Changeset 组装 spec §9.2 的变更集请求体 {db, table, key, dry_run: false, changes}（与网页版 buildChanges 一致）：
// 先全部 update（按给定顺序），再 insert，再 delete。update 的 key 取原始行里键列的值，set / old 只含改了的列；
// 没有 origin 也没有 table 的列（表达式列）跳过，新值与原值相同的跳过，一行没有可改的列就不出这条；
// 同一行既改又删时只删。insert 跳过 {"$default": true} 与表达式列。
// 所有列都没有 origin 与 table 时（例如文档结果没有来源信息）按列名照常生成。
func Changeset(req ChangesetRequest) (map[string]any, error) {
	cols := req.Columns
	anyOrigin := false
	for _, c := range cols {
		if c.Origin != "" || c.Table != "" {
			anyOrigin = true
			break
		}
	}
	editable := func(c Column) bool { return !anyOrigin || c.Origin != "" || c.Table != "" }
	idx := map[string]int{}
	for i, c := range cols {
		idx[c.colName()] = i
	}
	keyIdx := make([]int, len(req.Key))
	for i, k := range req.Key {
		j, ok := idx[k]
		if !ok {
			return nil, apperr.Bad("键列 %s 不在结果列里", k)
		}
		keyIdx[i] = j
	}
	keyOf := func(row []any) map[string]any {
		m := make(map[string]any, len(req.Key))
		for i, k := range req.Key {
			var v any
			if j := keyIdx[i]; j < len(row) {
				v = row[j]
			}
			m[k] = v
		}
		return m
	}
	needKey := false
	for _, e := range req.Edits {
		if e.Op == "update" || e.Op == "delete" {
			needKey = true
		}
	}
	if needKey && len(req.Key) == 0 {
		return nil, apperr.Bad("没有键列，不能修改或删除行")
	}

	deletedKeys := map[string]bool{}
	for _, e := range req.Edits {
		if e.Op == "delete" {
			deletedKeys[compactJSON(keyOf(e.Orig))] = true
		}
	}

	var updates, inserts, deletes []Change
	for n, e := range req.Edits {
		switch e.Op {
		case "update":
			key := keyOf(e.Orig)
			if deletedKeys[compactJSON(key)] {
				continue
			}
			set, old := map[string]any{}, map[string]any{}
			for _, pair := range e.Set {
				if len(pair) != 2 {
					return nil, apperr.Bad("第 %d 条改动的 set 应为 [列下标, 新值]", n+1)
				}
				c, ok := colIndex(pair[0])
				if !ok || c < 0 || c >= len(cols) {
					return nil, apperr.Bad("第 %d 条改动的列下标超出范围", n+1)
				}
				col := cols[c]
				if !editable(col) {
					continue
				}
				var ov any
				if c < len(e.Orig) {
					ov = e.Orig[c]
				}
				if SameCell(ov, pair[1]) {
					continue
				}
				name := col.colName()
				set[name] = pair[1]
				old[name] = ov
			}
			if len(set) > 0 {
				updates = append(updates, Change{Op: "update", Key: key, Set: set, Old: old})
			}
		case "insert":
			values := map[string]any{}
			for c, v := range e.Values {
				if c >= len(cols) || IsDefault(v) || !editable(cols[c]) {
					continue
				}
				values[cols[c].colName()] = v
			}
			inserts = append(inserts, Change{Op: "insert", Values: values})
		case "delete":
			deletes = append(deletes, Change{Op: "delete", Key: keyOf(e.Orig)})
		default:
			return nil, apperr.Bad("第 %d 条改动的 op 应为 update、insert 或 delete", n+1)
		}
	}
	changes := make([]Change, 0, len(updates)+len(inserts)+len(deletes))
	changes = append(changes, updates...)
	changes = append(changes, inserts...)
	changes = append(changes, deletes...)
	key := req.Key
	if key == nil {
		key = []string{}
	}
	return map[string]any{"db": req.DB, "table": req.Table, "key": key, "dry_run": false, "changes": changes}, nil
}

func colIndex(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		if x != float64(int(x)) {
			return 0, false
		}
		return int(x), true
	case json.Number:
		n, err := strconv.Atoi(x.String())
		return n, err == nil
	case int:
		return x, true
	case int64:
		return int(x), true
	}
	return 0, false
}
