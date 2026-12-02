package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// 非关系库（MongoDB、Redis、Elasticsearch）的结构工具：库与对象列表来自通用对象树（driver.Navigator），
// 结构来自 driver.StructureReader（CollectionInfo），字段来自 driver.Completer。

// objectKinds 对象树里算作「表」的节点类型。
var objectKinds = map[string]bool{
	driver.NavTable: true, driver.NavView: true, driver.NavMatView: true, driver.NavCollection: true, driver.NavGridFS: true,
	driver.NavIndex: true, driver.NavDataStream: true, driver.NavAlias: true, driver.NavKeyNode: true,
}

// navDatabases 第二级（库）：对象树根层里 kind=database 的节点；Elasticsearch 固定为 _。
func (env *Env) navDatabases(ctx context.Context, a *ConnAccess) ([]driver.NavNode, error) {
	if a.info().Model == driver.ModelSearch {
		return []driver.NavNode{{Name: "_", Kind: driver.NavDatabase, Path: []string{"_"}, Ref: driver.NavRef{DB: "_"}}}, nil
	}
	res, err := env.Svc.Conns.Navigate(ctx, a.Conn, driver.NavRequest{})
	if err != nil {
		return nil, err
	}
	var out []driver.NavNode
	for _, n := range res.Nodes {
		if n.Kind == driver.NavDatabase {
			out = append(out, n)
		}
	}
	return out, nil
}

// navObjects 一个库里的对象：展开库节点，遇到文件夹再展开一层（最多 limit 个对象）。返回对象节点与是否被截断。
func (env *Env) navObjects(ctx context.Context, a *ConnAccess, db string, limit int) ([]driver.NavNode, bool, error) {
	res, err := env.Svc.Conns.Navigate(ctx, a.Conn, driver.NavRequest{Path: []string{db}, Limit: limit})
	if err != nil {
		return nil, false, err
	}
	var out []driver.NavNode
	more := res.NextCursor != ""
	var walk func(nodes []driver.NavNode, depth int) error
	walk = func(nodes []driver.NavNode, depth int) error {
		for _, n := range nodes {
			if len(out) >= limit {
				more = true
				return nil
			}
			switch {
			case objectKinds[n.Kind]:
				out = append(out, n)
			case n.Kind == driver.NavFolder && depth < 2:
				kids := n.Children
				if kids == nil && n.Expandable {
					r, err := env.Svc.Conns.Navigate(ctx, a.Conn, driver.NavRequest{Path: n.Path, Catalog: n.Ref.Catalog, Limit: limit - len(out)})
					if err != nil {
						continue
					}
					kids = r.Nodes
					more = more || r.NextCursor != ""
				}
				if err := walk(kids, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(res.Nodes, 0); err != nil {
		return nil, false, err
	}
	return out, more, nil
}

func (env *Env) listDatabasesNav(a *ConnAccess) (*Result, error) {
	dbs, err := env.navDatabases(env.Ctx, a)
	if err != nil {
		return nil, fail("读取库列表失败：%s", errText(err))
	}
	var b strings.Builder
	var data []map[string]any
	for _, d := range dbs {
		if !a.CanSeeDB(d.Name) {
			continue
		}
		data = append(data, map[string]any{"name": d.Name, "detail": d.Detail, "system": d.System})
		fmt.Fprintf(&b, "- %s", d.Name)
		if d.System {
			b.WriteString("（系统库）")
		}
		if d.Detail != "" {
			b.WriteString(" " + d.Detail)
		}
		b.WriteString("\n")
	}
	if len(data) == 0 {
		return &Result{Text: "没有可见的库。"}, nil
	}
	return &Result{Text: b.String(), Data: map[string]any{"databases": data}}, nil
}

func (env *Env) listTablesNav(a *ConnAccess, db, pattern string) (*Result, error) {
	nodes, more, err := env.navObjects(env.Ctx, a, db, 1000)
	if err != nil {
		return nil, fail("读取对象列表失败：%s", errText(err))
	}
	var b strings.Builder
	var data []map[string]any
	n := 0
	for _, o := range nodes {
		if !a.CanSeeTable(db, o.Name) || !matchPattern(pattern, o.Name) {
			continue
		}
		n++
		fmt.Fprintf(&b, "- %s（%s", o.Name, o.Kind)
		if o.Badge != "" {
			b.WriteString("，" + o.Badge)
		}
		b.WriteString("）")
		if o.Detail != "" {
			b.WriteString(" " + o.Detail)
		}
		if o.Comment != "" {
			fmt.Fprintf(&b, " — %s", strings.ReplaceAll(o.Comment, "\n", " "))
		}
		b.WriteString("\n")
		data = append(data, map[string]any{"name": o.Name, "kind": o.Kind, "detail": o.Detail, "badge": o.Badge, "comment": o.Comment})
	}
	if n == 0 {
		return &Result{Text: "没有匹配的对象。"}, nil
	}
	head := fmt.Sprintf("库 %s 共 %d 个对象：\n", db, n)
	if more {
		head = fmt.Sprintf("库 %s 的对象很多，这里列出 %d 个（用 pattern 缩小范围）：\n", db, n)
	}
	return &Result{Text: head + b.String(), Data: map[string]any{"tables": data}}, nil
}

func (env *Env) describeCollections(a *ConnAccess, db string, names []string) (*Result, error) {
	var b strings.Builder
	var data []*driver.CollectionInfo
	for _, name := range names {
		if !a.CanSeeTable(db, name) {
			fmt.Fprintf(&b, "## %s\n对象不存在或不在 AI 库表白名单内\n\n", name)
			continue
		}
		ci, err := env.Svc.Conns.Collection(env.Ctx, a.Conn, "", db, name)
		if err != nil {
			fmt.Fprintf(&b, "## %s\n读取失败：%s\n\n", name, errText(err))
			continue
		}
		fmt.Fprintf(&b, "## %s.%s（%s", db, ci.Name, ci.Kind)
		if ci.Stats != nil {
			fmt.Fprintf(&b, "，%d 条", ci.Stats.Count)
			if ci.Stats.Size > 0 {
				fmt.Fprintf(&b, "，%s", humanBytes(ci.Stats.Size))
			}
		}
		b.WriteString("）")
		if ci.Comment != "" {
			b.WriteString(" " + ci.Comment)
		}
		b.WriteString("\n")
		if len(ci.Fields) > 0 {
			if ci.Sampled > 0 {
				fmt.Fprintf(&b, "字段（抽样 %d 条推断，类型后为占比）：\n", ci.Sampled)
			} else {
				b.WriteString("字段：\n")
			}
			for i, f := range ci.Fields {
				if i >= 200 {
					fmt.Fprintf(&b, "…共 %d 个字段\n", len(ci.Fields))
					break
				}
				fmt.Fprintf(&b, "- %s %s", f.Name, typeMix(f.Types))
				if f.Sample != nil {
					s := driver.CellText(f.Sample)
					if r := []rune(s); len(r) > 60 {
						s = string(r[:60]) + "…"
					}
					fmt.Fprintf(&b, " 例 %s", strings.ReplaceAll(s, "\n", " "))
				}
				b.WriteString("\n")
			}
		}
		if len(ci.Indexes) > 0 {
			b.WriteString("索引：")
			for i, x := range ci.Indexes {
				if i > 0 {
					b.WriteString("；")
				}
				keys, _ := json.Marshal(x.Keys)
				b.WriteString(x.Name + " " + string(keys))
				if x.Unique {
					b.WriteString(" UNIQUE")
				}
				if x.TTL != nil {
					fmt.Fprintf(&b, " TTL %d 秒", *x.TTL)
				}
			}
			b.WriteString("\n")
		}
		if len(ci.Key) > 0 {
			b.WriteString("键：" + strings.Join(ci.Key, ", ") + "\n")
		}
		if ci.Validator != nil {
			v, _ := json.Marshal(ci.Validator)
			b.WriteString("校验规则：" + clip(string(v), 2000) + "\n")
		}
		if ci.Mapping != nil {
			v, _ := json.Marshal(ci.Mapping)
			b.WriteString("映射：" + clip(string(v), 4000) + "\n")
		}
		if len(ci.Aliases) > 0 {
			b.WriteString("别名：" + strings.Join(ci.Aliases, ", ") + "\n")
		}
		b.WriteString("\n")
		data = append(data, ci)
	}
	return &Result{Text: b.String(), Data: map[string]any{"collections": data}}, nil
}

// typeMix 类型分布的文字：string 97% / null 3%。
func typeMix(types map[string]float64) string {
	type kv struct {
		k string
		v float64
	}
	var list []kv
	for k, v := range types {
		list = append(list, kv{k, v})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].v != list[j].v {
			return list[i].v > list[j].v
		}
		return list[i].k < list[j].k
	})
	parts := make([]string, len(list))
	for i, x := range list {
		if len(list) == 1 && x.v >= 0.999 {
			parts[i] = x.k
			continue
		}
		parts[i] = fmt.Sprintf("%s %.0f%%", x.k, x.v*100)
	}
	return strings.Join(parts, " / ")
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// searchNav 在非关系库里按名称搜索对象与字段，返回找到的数量。
func (env *Env) searchNav(ctx context.Context, a *ConnAccess, q, onlyDB string, limit int, b *strings.Builder) int {
	if limit <= 0 {
		return 0
	}
	dbs, err := env.navDatabases(ctx, a)
	if err != nil {
		fmt.Fprintf(b, "（连接「%s」读取失败：%s）\n", a.Conn.Name, errText(err))
		return 0
	}
	found := 0
	scanned := 0
	for _, d := range dbs {
		if d.System || !a.CanSeeDB(d.Name) || (onlyDB != "" && !strings.EqualFold(onlyDB, d.Name)) {
			continue
		}
		if found >= limit || scanned >= 50 {
			break
		}
		scanned++
		objs, _, err := env.navObjects(ctx, a, d.Name, 2000)
		if err != nil {
			continue
		}
		for _, o := range objs {
			if !a.CanSeeTable(d.Name, o.Name) {
				continue
			}
			if strings.Contains(strings.ToLower(o.Name), q) || strings.Contains(strings.ToLower(o.Comment), q) {
				found++
				if found <= limit {
					fmt.Fprintf(b, "对象 %s / %s.%s（%s）\n", a.Conn.ID, d.Name, o.Name, o.Kind)
				}
			}
		}
		fields, err := env.Svc.Conns.CompletionAt(ctx, a.Conn, "", d.Name)
		if err != nil {
			continue
		}
		names := make([]string, 0, len(fields))
		for t := range fields {
			names = append(names, t)
		}
		sort.Strings(names)
		for _, t := range names {
			if !a.CanSeeTable(d.Name, t) {
				continue
			}
			for _, f := range fields[t] {
				if strings.Contains(strings.ToLower(f), q) {
					found++
					if found <= limit {
						fmt.Fprintf(b, "字段 %s / %s.%s.%s\n", a.Conn.ID, d.Name, t, f)
					}
				}
			}
		}
	}
	return found
}
