package postgres

import (
	"context"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// 对象树（docs/drivers/postgres.md §3、docs/drivers.md §3）：
//
//	根层（path 为空、请求不带 catalog）：连接设置了「显示全部数据库」时是 catalog 节点（path 为空、ref.catalog 为库名，
//	    展开时带着这个 catalog 再请求根层），否则是默认数据库里的模式。
//	根层（带 catalog）：这个数据库里的模式。
//	[模式]：分组文件夹（表、视图、物化视图、函数、过程、序列、类型、触发器、扩展），只列有对象的分组，带 children（一次取完一个模式）。
//	[模式, 分组]：这个分组里的对象。
//	[模式, "tables", 表]：分区表的子分区；[子分区的模式, "partitions", 子分区]：多级分区的下一级。
//
// 节点键在一个连接里唯一：带 catalog 时键以库名开头。函数与过程按参数类型区分重载（ref.table 为「名字(参数类型)」，
// DDL 接口按它定位）；触发器名在模式里重名时 ref.table 写成「表.触发器」。

type pgGroup struct {
	id, name, kind, icon string
	list                 func(*driver.ObjectList) []driver.ObjectInfo
}

var pgGroups = []pgGroup{
	{"tables", "表", driver.NavTable, "table", func(o *driver.ObjectList) []driver.ObjectInfo { return o.Tables }},
	{"views", "视图", driver.NavView, "view", func(o *driver.ObjectList) []driver.ObjectInfo { return o.Views }},
	{"matviews", "物化视图", driver.NavMatView, "matview", func(o *driver.ObjectList) []driver.ObjectInfo { return o.MatViews }},
	{"functions", "函数", driver.NavFunction, "function", nil},
	{"procedures", "过程", driver.NavProcedure, "procedure", nil},
	{"sequences", "序列", driver.NavSequence, "sequence", func(o *driver.ObjectList) []driver.ObjectInfo { return o.Sequences }},
	{"types", "类型", driver.NavType, "datatype", func(o *driver.ObjectList) []driver.ObjectInfo { return o.Types }},
	{"triggers", "触发器", driver.NavTrigger, "trigger", func(o *driver.ObjectList) []driver.ObjectInfo { return o.Triggers }},
	{"extensions", "扩展", driver.NavExtension, "extension", func(o *driver.ObjectList) []driver.ObjectInfo { return o.Extensions }},
}

// navGroupIDs 模式下的分组类别（Info.NavGroups）。
func navGroupIDs() []string {
	out := make([]string, len(pgGroups))
	for i, g := range pgGroups {
		out[i] = g.id
	}
	return out
}

// navActions 各类节点的动作（与 MySQL 的关系库对象树一致；PostgreSQL 另有的对象只有查看与复制）。
func navActions(kind string) []string {
	switch kind {
	case driver.NavCatalog:
		return []string{driver.ActConsole, driver.ActRefresh}
	case driver.NavDatabase:
		return []string{driver.ActConsole, driver.ActRefresh, driver.ActERD, driver.ActDump, driver.ActRunSQLFile, driver.ActNewTable}
	case driver.NavFolder:
		return []string{driver.ActRefresh}
	case driver.NavTable:
		return []string{driver.ActData, driver.ActConsole, driver.ActDesign, driver.ActDDL, driver.ActExport, driver.ActDump, driver.ActImport,
			driver.ActCopyName, driver.ActTruncate, driver.ActDrop}
	case driver.NavView:
		return []string{driver.ActData, driver.ActConsole, driver.ActDDL, driver.ActExport, driver.ActDump, driver.ActCopyName}
	case driver.NavMatView, driver.NavPartition:
		return []string{driver.ActData, driver.ActConsole, driver.ActDDL, driver.ActExport, driver.ActCopyName}
	}
	return []string{driver.ActDDL, driver.ActCopyName}
}

// Navigate 实现 driver.Navigator。
func (c *Conn) Navigate(ctx context.Context, req driver.NavRequest) (*driver.NavResult, error) {
	cat := strings.TrimSpace(req.Catalog)
	filter := strings.ToLower(strings.TrimSpace(req.Filter))
	match := func(name string) bool { return filter == "" || strings.Contains(strings.ToLower(name), filter) }
	key := func(path ...string) string {
		if cat != "" {
			return driver.NavKey(append([]string{cat}, path...)...)
		}
		return driver.NavKey(path...)
	}
	path := req.Path
	switch {
	case len(path) == 0 && cat == "" && c.ShowAllDatabases():
		list, err := c.Catalogs(ctx)
		if err != nil {
			return nil, err
		}
		out := &driver.NavResult{Nodes: []driver.NavNode{}}
		for _, d := range list {
			out.Nodes = append(out.Nodes, driver.NavNode{Key: driver.NavKey(d.Name), Path: []string{}, Kind: driver.NavCatalog, Name: d.Name, Icon: "catalog",
				Expandable: true, Detail: driver.FormatBytes(d.SizeBytes), SizeBytes: d.SizeBytes, Actions: navActions(driver.NavCatalog),
				Ref: driver.NavRef{Catalog: d.Name, Type: driver.NavCatalog}})
		}
		return out, nil
	case len(path) == 0:
		dbs, err := c.Databases(ctx)
		if err != nil {
			return nil, err
		}
		out := &driver.NavResult{Nodes: []driver.NavNode{}}
		for _, d := range dbs {
			out.Nodes = append(out.Nodes, driver.NavNode{Key: key(d.Name), Path: []string{d.Name}, Kind: driver.NavDatabase, Name: d.Name, Icon: "schema",
				Expandable: true, Detail: driver.FormatBytes(d.SizeBytes), SizeBytes: d.SizeBytes, System: d.System, Actions: navActions(driver.NavDatabase),
				Ref: driver.NavRef{Catalog: cat, DB: d.Name, Type: driver.NavDatabase}})
		}
		return out, nil
	case len(path) <= 2:
		schema := path[0]
		if !c.schemaExists(ctx, schema) {
			return nil, driver.ErrNotFound
		}
		objs, routines, err := c.objects(ctx, schema)
		if err != nil {
			return nil, err
		}
		folders := []driver.NavNode{}
		for _, g := range pgGroups {
			if len(path) == 2 && path[1] != g.id {
				continue
			}
			kids, total := c.groupNodes(cat, schema, g, objs, routines, match, key)
			if len(path) == 2 {
				return &driver.NavResult{Nodes: kids}, nil
			}
			if total == 0 {
				continue
			}
			folders = append(folders, driver.NavNode{Key: key(schema, g.id), Path: []string{schema, g.id}, Kind: driver.NavFolder, Name: g.name, Group: g.id,
				Icon: "folder", Expandable: true, Count: total, Actions: navActions(driver.NavFolder),
				Ref: driver.NavRef{Catalog: cat, DB: schema, Type: g.id}, Children: kids})
		}
		if len(path) == 2 {
			return nil, driver.ErrNotFound
		}
		return &driver.NavResult{Nodes: folders}, nil
	case len(path) == 3 && (path[1] == "tables" || path[1] == "partitions"):
		list, err := c.partitions(ctx, path[0], path[2])
		if err != nil {
			return nil, err
		}
		out := &driver.NavResult{Nodes: []driver.NavNode{}}
		for _, x := range list {
			if !match(x.Name) {
				continue
			}
			name := qualifyIfOther(path[0], QName{x.Schema, x.Name})
			n := driver.NavNode{Key: key(x.Schema, "partitions", x.Name), Path: []string{x.Schema, "partitions", x.Name}, Kind: driver.NavPartition,
				Name: name, Icon: "partition", Detail: x.Bound, Comment: x.Comment, Open: driver.ActData, Expandable: x.Kind == "p",
				Actions: navActions(driver.NavPartition), Ref: driver.NavRef{Catalog: cat, DB: x.Schema, Table: x.Name, Type: driver.NavPartition}}
			if x.Kind == "p" {
				n.Badge = "分区表"
			}
			out.Nodes = append(out.Nodes, n)
		}
		return out, nil
	}
	return &driver.NavResult{Nodes: []driver.NavNode{}}, nil
}

// groupNodes 一个分组的对象节点（按名称过滤）与分组里的对象总数。
func (c *Conn) groupNodes(cat, schema string, g pgGroup, objs *driver.ObjectList, routines []*Routine, match func(string) bool,
	key func(...string) string) ([]driver.NavNode, int) {
	kids := []driver.NavNode{}
	leaf := func(id, name, table string, o driver.ObjectInfo) driver.NavNode {
		n := driver.NavNode{Key: key(schema, g.id, id), Path: []string{schema, g.id, id}, Kind: g.kind, Name: name, Icon: g.icon,
			Detail: o.Detail, Comment: o.Comment, SizeBytes: o.SizeBytes, Actions: navActions(g.kind),
			Ref: driver.NavRef{Catalog: cat, DB: schema, Table: table, Type: g.kind}}
		switch g.kind {
		case driver.NavTable, driver.NavView, driver.NavMatView:
			n.Open = driver.ActData
		default:
			n.Open = driver.ActDDL
		}
		return n
	}
	switch g.id {
	case "functions", "procedures":
		total := 0
		for _, r := range routines {
			if (r.Kind == "p") != (g.id == "procedures") {
				continue
			}
			total++
			if !match(r.Name) {
				continue
			}
			detail := "(" + r.Args + ")"
			switch r.Kind {
			case "a":
				detail += " · 聚合"
			case "w":
				detail += " · 窗口"
			}
			if r.Result != "" && r.Kind != "p" {
				detail += " → " + r.Result
			}
			sig := r.Name + "(" + r.ArgTypes + ")"
			kids = append(kids, leaf(sig, r.Name, sig, driver.ObjectInfo{Detail: detail, Comment: r.Comment}))
		}
		return kids, total
	case "triggers":
		count := map[string]int{}
		for _, o := range objs.Triggers {
			count[o.Name]++
		}
		for _, o := range objs.Triggers {
			if !match(o.Name) {
				continue
			}
			ref := o.Name
			if count[o.Name] > 1 {
				ref = o.Table + "." + o.Name
			}
			o.Detail = strings.TrimSpace(o.Detail + " · " + o.Table)
			kids = append(kids, leaf(o.Table+"."+o.Name, o.Name, ref, o))
		}
		return kids, len(objs.Triggers)
	}
	list := g.list(objs)
	for _, o := range list {
		if !match(o.Name) {
			continue
		}
		n := leaf(o.Name, o.Name, o.Name, o)
		if g.kind == driver.NavTable && o.Engine == "partitioned" {
			n.Expandable = true
			if parts := strings.TrimPrefix(o.Detail, "分区表 · "); parts != o.Detail {
				n.Badge = parts
			}
		}
		kids = append(kids, n)
	}
	return kids, len(list)
}

// schemaExists 模式是否存在（对象树路径不存在时返回 404，而不是空分组）。
func (c *Conn) schemaExists(ctx context.Context, schema string) bool {
	var ok bool
	if err := c.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_namespace WHERE nspname = $1)`, schema).Scan(&ok); err != nil {
		return true // 查不了时交给后面的查询报错
	}
	return ok
}

var (
	_ driver.Navigator     = (*Conn)(nil)
	_ driver.Completer     = (*Conn)(nil)
	_ driver.CatalogDriver = (*Driver)(nil)
)
