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

// ---------------- 设计器：只管索引 ----------------

type designSpec struct {
	Indexes []struct {
		Name   string           `json:"name"`
		Keys   driver.IndexKeys `json:"keys"`
		Unique bool             `json:"unique"`
	} `json:"indexes"`
}

// PlanDesign 实现 driver.Designer：Spec 为 {"indexes": [{"name", "keys": {"age": 1}, "unique"}]}，与现有索引（不含 _id_）比较。
func (c *Conn) PlanDesign(ctx context.Context, req driver.DesignRequest) (*driver.Plan, error) {
	var spec designSpec
	if len(req.Spec) > 0 {
		if err := json.Unmarshal(req.Spec, &spec); err != nil {
			return nil, fmt.Errorf("设计不正确：%w", err)
		}
	}
	cat := c.cat(req.Catalog)
	c.st.mu.Lock()
	co := c.st.coll(cat, req.Database, req.Table, false)
	existing := map[string]index{}
	if co != nil {
		for _, ix := range co.indexes {
			if ix.name != "_id_" {
				existing[ix.name] = ix
			}
		}
	}
	c.st.mu.Unlock()
	if req.Table == "" {
		return nil, errors.New("请填写集合名")
	}
	plan := &driver.Plan{Atomic: false}
	if co == nil {
		name := req.Table
		plan.Steps = append(plan.Steps, driver.PlanStep{Text: "createCollection " + name, Run: func(ctx context.Context) error {
			c.st.mu.Lock()
			defer c.st.mu.Unlock()
			c.st.coll(cat, req.Database, name, true)
			return nil
		}})
	}
	want := map[string]bool{}
	for _, ix := range spec.Indexes {
		if ix.Name == "" || len(ix.Keys) == 0 {
			return nil, errors.New("索引需要名称与键")
		}
		want[ix.Name] = true
		if _, ok := existing[ix.Name]; ok {
			continue
		}
		var keys []string
		for _, k := range ix.Keys {
			keys = append(keys, k.Field)
		}
		nx := index{name: ix.Name, keys: keys, unique: ix.Unique}
		kb, _ := json.Marshal(ix.Keys)
		plan.Steps = append(plan.Steps, driver.PlanStep{Text: fmt.Sprintf("createIndex %s %s unique=%v", req.Table, kb, ix.Unique), Run: func(ctx context.Context) error {
			c.st.mu.Lock()
			defer c.st.mu.Unlock()
			co := c.st.coll(cat, req.Database, req.Table, true)
			co.indexes = append(co.indexes, nx)
			return nil
		}})
	}
	var drop []string
	for name := range existing {
		if !want[name] {
			drop = append(drop, name)
		}
	}
	sort.Strings(drop)
	for _, name := range drop {
		name := name
		plan.Steps = append(plan.Steps, driver.PlanStep{Text: "dropIndex " + req.Table + " " + name, Run: func(ctx context.Context) error {
			c.st.mu.Lock()
			defer c.st.mu.Unlock()
			co := c.st.coll(cat, req.Database, req.Table, false)
			if co == nil {
				return driver.ErrNotFound
			}
			for i, ix := range co.indexes {
				if ix.name == name {
					co.indexes = append(co.indexes[:i], co.indexes[i+1:]...)
					break
				}
			}
			return nil
		}})
	}
	return plan, nil
}

// ---------------- 对象树上的管理动作 ----------------

// PlanAction 实现 driver.ObjectAdmin：drop、truncate、rename（params.new_name）、new_collection（params.name）。
func (c *Conn) PlanAction(ctx context.Context, req driver.ActionRequest) (*driver.Plan, error) {
	cat := c.cat(req.Catalog)
	str := func(k string) string { v, _ := req.Params[k].(string); return strings.TrimSpace(v) }
	exists := func(name string) bool {
		c.st.mu.Lock()
		defer c.st.mu.Unlock()
		return c.st.coll(cat, req.Database, name, false) != nil
	}
	switch req.Action {
	case driver.ActDrop, driver.ActTruncate:
		if !exists(req.Table) {
			return nil, driver.ErrNotFound
		}
		n := int64(c.countLocked(cat, req.Database, req.Table))
		text := "drop " + req.Table
		if req.Action == driver.ActTruncate {
			text = "delete " + req.Table + " {}"
		}
		return &driver.Plan{Count: &n, Warnings: []string{"不可撤销"}, Steps: []driver.PlanStep{{Text: text, Run: func(ctx context.Context) error {
			c.st.mu.Lock()
			defer c.st.mu.Unlock()
			d := c.st.db(cat, req.Database, false)
			if d == nil || d.colls[req.Table] == nil {
				return driver.ErrNotFound
			}
			if req.Action == driver.ActDrop {
				delete(d.colls, req.Table)
			} else {
				d.colls[req.Table].docs = nil
			}
			return nil
		}}}}, nil
	case driver.ActRename:
		to := str("new_name")
		if to == "" {
			return nil, errors.New("请填写新名称")
		}
		if !exists(req.Table) {
			return nil, driver.ErrNotFound
		}
		return &driver.Plan{Steps: []driver.PlanStep{{Text: "rename " + req.Table + " " + to, Run: func(ctx context.Context) error {
			c.st.mu.Lock()
			defer c.st.mu.Unlock()
			d := c.st.db(cat, req.Database, false)
			if d == nil || d.colls[req.Table] == nil {
				return driver.ErrNotFound
			}
			if d.colls[to] != nil {
				return errors.New("目标名称已存在")
			}
			d.colls[to] = d.colls[req.Table]
			delete(d.colls, req.Table)
			return nil
		}}}}, nil
	case driver.ActNewCollection:
		name := str("name")
		if name == "" {
			return nil, errors.New("请填写集合名")
		}
		return &driver.Plan{Steps: []driver.PlanStep{{Text: "createCollection " + name, Run: func(ctx context.Context) error {
			c.st.mu.Lock()
			defer c.st.mu.Unlock()
			c.st.coll(cat, req.Database, name, true)
			return nil
		}}}}, nil
	}
	return nil, driver.ErrUnsupported
}

func (c *Conn) countLocked(cat, db, name string) int {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if co := c.st.coll(cat, db, name, false); co != nil {
		return len(co.docs)
	}
	return 0
}

// ---------------- 通用监控 ----------------

// MonitorSections 实现 driver.MonitorProvider。
func (c *Conn) MonitorSections(ctx context.Context) ([]driver.MonitorSection, error) {
	return []driver.MonitorSection{
		{ID: "status", Label: "状态", LabelEN: "Status", Kind: driver.MonitorMetrics, RefreshSec: 5, Metrics: []driver.MetricDef{
			{Key: "ops", Label: "操作", LabelEN: "Operations", Unit: "ops", Rate: true, Chart: "ops"},
			{Key: "docs", Label: "文档数", LabelEN: "Documents", Unit: "count", Chart: "docs"},
		}},
		{ID: "processes", Label: "会话", LabelEN: "Sessions", Kind: driver.MonitorTable, RefreshSec: 5, Manage: true, RowKey: "id",
			Actions: []driver.MonitorAction{{ID: "kill", Label: "断开", LabelEN: "Kill", Danger: true}}},
		{ID: "variables", Label: "设置", LabelEN: "Settings", Kind: driver.MonitorKV},
	}, nil
}

// MonitorData 实现 driver.MonitorProvider。
func (c *Conn) MonitorData(ctx context.Context, section string, q map[string]string) (*driver.MonitorData, error) {
	switch section {
	case "status":
		c.st.mu.Lock()
		docs := 0
		for _, ct := range c.st.catalogs {
			for _, d := range ct.dbs {
				for _, co := range d.colls {
					docs += len(co.docs)
				}
			}
		}
		ops := c.st.ops
		c.st.mu.Unlock()
		return &driver.MonitorData{Values: map[string]string{"ops": strconv.FormatInt(ops, 10), "docs": strconv.Itoa(docs)}}, nil
	case "processes":
		c.mu.Lock()
		defer c.mu.Unlock()
		out := &driver.MonitorData{Columns: []driver.MonitorColumn{{Key: "id", Label: "会话"}, {Key: "db", Label: "库"}}, Rows: []map[string]any{}}
		ids := make([]string, 0, len(c.sessions))
		for id := range c.sessions {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			out.Rows = append(out.Rows, map[string]any{"id": id, "db": c.sessions[id].db})
		}
		return out, nil
	case "variables":
		return &driver.MonitorData{Values: map[string]string{"catalog": c.catalog, "read_only_pool": strconv.FormatBool(c.readOnly)}}, nil
	}
	return nil, driver.ErrUnsupported
}

// MonitorAction 实现 driver.MonitorProvider。
func (c *Conn) MonitorAction(ctx context.Context, section, action, id string) error {
	if section != "processes" || action != "kill" {
		return driver.ErrUnsupported
	}
	c.mu.Lock()
	s := c.sessions[id]
	c.mu.Unlock()
	if s == nil {
		return driver.ErrNotFound
	}
	s.Close()
	return nil
}

// ---------------- 通用账号 ----------------

// AccountsInfo 实现 driver.AccountAdmin。
func (c *Conn) AccountsInfo(ctx context.Context) (*driver.AccountsInfo, error) {
	return &driver.AccountsInfo{Title: "账号", TitleEN: "Accounts", Key: []string{"user"},
		Columns: []driver.MonitorColumn{{Key: "user", Label: "用户"}, {Key: "roles", Label: "角色"}},
		Ops: []driver.AccountOp{
			{ID: "create", Label: "新建账号", LabelEN: "New account", Scope: "list", Fields: []driver.FormField{
				{Key: "user", Label: "用户名", Type: "text", Required: true}, {Key: "password", Label: "口令", Type: "password", Required: true, Secret: true}}},
			{ID: "drop", Label: "删除", LabelEN: "Drop", Scope: "row", Danger: true},
		}}, nil
}

// ListAccounts 实现 driver.AccountAdmin。
func (c *Conn) ListAccounts(ctx context.Context) ([]map[string]any, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	out := []map[string]any{}
	for _, a := range c.st.accounts {
		out = append(out, map[string]any{"user": a.user, "roles": a.roles})
	}
	return out, nil
}

// AccountDetail 实现 driver.AccountAdmin。
func (c *Conn) AccountDetail(ctx context.Context, key map[string]string) (*driver.AccountDetail, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	for _, a := range c.st.accounts {
		if a.user == key["user"] {
			return &driver.AccountDetail{Language: Language, Lines: []string{"grant " + a.roles + " to " + a.user}}, nil
		}
	}
	return nil, driver.ErrNotFound
}

// PlanAccount 实现 driver.AccountAdmin：步骤文本里的口令打码。
func (c *Conn) PlanAccount(ctx context.Context, op string, params map[string]any) (*driver.Plan, error) {
	user, _ := params["user"].(string)
	if strings.TrimSpace(user) == "" {
		return nil, errors.New("请填写用户名")
	}
	switch op {
	case "create":
		pw, _ := params["password"].(string)
		if len(pw) < 8 {
			return nil, errors.New("口令至少 8 位")
		}
		return &driver.Plan{Steps: []driver.PlanStep{{Text: "createUser " + user + " password '******'", Run: func(ctx context.Context) error {
			c.st.AddAccount(user, "read")
			return nil
		}}}}, nil
	case "drop":
		return &driver.Plan{Steps: []driver.PlanStep{{Text: "dropUser " + user, Run: func(ctx context.Context) error {
			c.st.mu.Lock()
			defer c.st.mu.Unlock()
			for i, a := range c.st.accounts {
				if a.user == user {
					c.st.accounts = append(c.st.accounts[:i], c.st.accounts[i+1:]...)
					return nil
				}
			}
			return driver.ErrNotFound
		}}}}, nil
	}
	return nil, driver.ErrUnsupported
}

var (
	_ driver.Designer        = (*Conn)(nil)
	_ driver.ObjectAdmin     = (*Conn)(nil)
	_ driver.MonitorProvider = (*Conn)(nil)
	_ driver.AccountAdmin    = (*Conn)(nil)
)
