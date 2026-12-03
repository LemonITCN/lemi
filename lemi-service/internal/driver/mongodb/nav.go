package mongodb

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// 对象树（docs/drivers/mongodb.md §3）：根层是库，库下是分组文件夹（集合、视图、GridFS 桶、系统集合），一次 listCollections 取完。

var systemDBs = map[string]bool{"admin": true, "config": true, "local": true}

// 分组文件夹。
var navGroups = []struct{ id, name string }{
	{"collections", "集合"}, {"views", "视图"}, {"gridfs", "GridFS"}, {"system", "系统集合"},
}

// navGroupIDs 库下的分组类别（Info.NavGroups）。
func navGroupIDs() []string {
	out := make([]string, len(navGroups))
	for i, g := range navGroups {
		out[i] = g.id
	}
	return out
}

// collEntry 是 listCollections 的一项。
type collEntry struct {
	name    string
	typ     string // collection | view | timeseries
	options bson.Raw
	info    bson.Raw
}

// listColls 列出库里的集合（含视图、时序集合）。
func (c *Conn) listColls(ctx context.Context, db string, filter bson.D) ([]collEntry, error) {
	if filter == nil {
		filter = bson.D{}
	}
	cur, err := c.db(db).ListCollections(ctx, filter, options.ListCollections().SetAuthorizedCollections(true))
	if err != nil {
		return nil, c.clean(err)
	}
	defer cur.Close(ctx)
	var out []collEntry
	for cur.Next(ctx) {
		d := append(bson.Raw(nil), cur.Current...)
		e := collEntry{}
		e.name, _ = d.Lookup("name").StringValueOK()
		e.typ, _ = d.Lookup("type").StringValueOK()
		if v, err := d.LookupErr("options"); err == nil {
			e.options, _ = v.DocumentOK()
		}
		if v, err := d.LookupErr("info"); err == nil {
			e.info, _ = v.DocumentOK()
		}
		if e.typ == "" {
			e.typ = "collection"
		}
		out = append(out, e)
	}
	return out, c.clean(cur.Err())
}

// databases 根层的库：有权限的库，加上默认库与认证库。
func (c *Conn) databases(ctx context.Context) ([]bson.Raw, error) {
	raw, err := c.runCmd(ctx, "admin", bson.D{{Key: "listDatabases", Value: 1}, {Key: "authorizedDatabases", Value: true}})
	var list []bson.Raw
	if err == nil {
		list = arrayDocs(raw, "databases")
	} else {
		var ce mongo.CommandError
		if !errors.As(err, &ce) && !strings.Contains(err.Error(), "not authorized") && !strings.Contains(err.Error(), "Unauthorized") {
			return nil, err
		}
	}
	have := map[string]bool{}
	for _, d := range list {
		n, _ := d.Lookup("name").StringValueOK()
		have[n] = true
	}
	for _, extra := range []string{c.defaultDB, c.authDB} {
		if extra != "" && extra != "$external" && !have[extra] {
			have[extra] = true
			list = append(list, rawOf(bson.D{{Key: "name", Value: extra}}))
		}
	}
	if len(list) == 0 && err != nil {
		return nil, err
	}
	return list, nil
}

// Navigate 实现 driver.Navigator。
func (c *Conn) Navigate(ctx context.Context, req driver.NavRequest) (*driver.NavResult, error) {
	filter := strings.ToLower(strings.TrimSpace(req.Filter))
	match := func(name string) bool { return filter == "" || strings.Contains(strings.ToLower(name), filter) }
	limit := req.Limit
	if limit <= 0 {
		limit = 500
	}
	switch len(req.Path) {
	case 0:
		dbs, err := c.databases(ctx)
		if err != nil {
			return nil, err
		}
		var user, sys []driver.NavNode
		for _, d := range dbs {
			name, _ := d.Lookup("name").StringValueOK()
			size, _ := d.Lookup("sizeOnDisk").AsInt64OK()
			n := driver.NavNode{Key: driver.NavKey(name), Path: []string{name}, Kind: driver.NavDatabase, Name: name, Icon: "database",
				Expandable: true, Detail: driver.FormatBytes(size), SizeBytes: size, System: systemDBs[name],
				Actions: []string{driver.ActConsole, driver.ActNewCollection, driver.ActCreateDatabase, driver.ActRefresh, driver.ActCopyName, driver.ActDropDatabase},
				Ref:     driver.NavRef{DB: name, Type: driver.NavDatabase}}
			if n.System {
				n.Actions = []string{driver.ActConsole, driver.ActRefresh, driver.ActCopyName}
				sys = append(sys, n)
			} else {
				user = append(user, n)
			}
		}
		driver.SortNodes(user)
		driver.SortNodes(sys)
		return &driver.NavResult{Nodes: append(user, sys...)}, nil
	case 1, 2:
		db := req.Path[0]
		colls, err := c.listColls(ctx, db, nil)
		if err != nil {
			return nil, err
		}
		groups := c.groupColls(ctx, db, colls)
		if len(req.Path) == 2 {
			list, ok := groups[req.Path[1]]
			if !ok {
				known := false
				for _, g := range navGroups {
					known = known || g.id == req.Path[1]
				}
				if !known {
					return nil, driver.ErrNotFound
				}
				return &driver.NavResult{Nodes: []driver.NavNode{}}, nil
			}
			return page(list, match, req.Cursor, limit), nil
		}
		out := &driver.NavResult{Nodes: []driver.NavNode{}}
		for _, g := range navGroups {
			list := groups[g.id]
			if len(list) == 0 {
				continue
			}
			fpath := []string{db, g.id}
			f := driver.NavNode{Key: driver.NavKey(fpath...), Path: fpath, Kind: driver.NavFolder, Name: g.name, Group: g.id, Icon: "folder",
				Expandable: true, Count: len(list), Actions: []string{driver.ActRefresh}, Ref: driver.NavRef{DB: db, Type: g.id}, System: g.id == "system"}
			if len(list) <= limit {
				var kids []driver.NavNode
				for _, n := range list {
					if match(n.Name) {
						kids = append(kids, n)
					}
				}
				if kids == nil {
					kids = []driver.NavNode{}
				}
				f.Children = kids
			}
			out.Nodes = append(out.Nodes, f)
		}
		return out, nil
	}
	return &driver.NavResult{Nodes: []driver.NavNode{}}, nil
}

func page(list []driver.NavNode, match func(string) bool, cursor string, limit int) *driver.NavResult {
	var filtered []driver.NavNode
	for _, n := range list {
		if match(n.Name) {
			filtered = append(filtered, n)
		}
	}
	start := 0
	if cursor != "" {
		start, _ = strconv.Atoi(cursor)
		if start < 0 || start > len(filtered) {
			start = len(filtered)
		}
	}
	end := start + limit
	out := &driver.NavResult{Nodes: []driver.NavNode{}}
	if end < len(filtered) {
		out.NextCursor = strconv.Itoa(end)
	} else {
		end = len(filtered)
	}
	out.Nodes = append(out.Nodes, filtered[start:end]...)
	return out
}

// groupColls 把集合分到文件夹里（GridFS 的 files / chunks 合成一个桶），并给集合附上文档数与大小。
func (c *Conn) groupColls(ctx context.Context, db string, colls []collEntry) map[string][]driver.NavNode {
	names := map[string]bool{}
	for _, e := range colls {
		names[e.name] = true
	}
	buckets := map[string]bool{}
	for _, e := range colls {
		if b, ok := strings.CutSuffix(e.name, ".files"); ok && names[b+".chunks"] {
			buckets[b] = true
		}
	}
	groups := map[string][]driver.NavNode{}
	collNodes := map[string]*driver.NavNode{}
	var plain []string
	for _, e := range colls {
		switch {
		case strings.HasPrefix(e.name, "system."):
			groups["system"] = append(groups["system"], leafNode(db, "system", e, true))
		case e.typ == "view":
			groups["views"] = append(groups["views"], leafNode(db, "views", e, false))
		default:
			if b, ok := strings.CutSuffix(e.name, ".files"); ok && buckets[b] {
				continue
			}
			if b, ok := strings.CutSuffix(e.name, ".chunks"); ok && buckets[b] {
				continue
			}
			groups["collections"] = append(groups["collections"], leafNode(db, "collections", e, false))
			plain = append(plain, e.name)
		}
	}
	for b := range buckets {
		path := []string{db, "gridfs", b}
		groups["gridfs"] = append(groups["gridfs"], driver.NavNode{Key: driver.NavKey(path...), Path: path, Kind: driver.NavGridFS, Name: b, Icon: "gridfs",
			Open: driver.ActData, Actions: []string{driver.ActData, driver.ActConsole, driver.ActCopyName, driver.ActDrop},
			Ref: driver.NavRef{DB: db, Table: b, Type: driver.NavGridFS}})
	}
	for k := range groups {
		driver.SortNodes(groups[k])
	}
	list := groups["collections"]
	for i := range list {
		collNodes[list[i].Name] = &list[i]
	}
	// 集合不多时并发取文档数与大小（最多等 3 秒，取不到就不显示）
	if len(plain) > 0 && len(plain) <= 200 {
		sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var mu sync.Mutex
		var wg sync.WaitGroup
		sem := make(chan struct{}, 8)
		for _, name := range plain {
			wg.Add(1)
			go func(name string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
				case <-sctx.Done():
					return
				}
				defer func() { <-sem }()
				count, size, ok := c.collStats(sctx, db, name)
				if !ok {
					return
				}
				mu.Lock()
				if n := collNodes[name]; n != nil {
					n.SizeBytes = size
					n.Detail = countText(count) + " · " + driver.FormatBytes(size)
					if size <= 0 {
						n.Detail = countText(count)
					}
				}
				mu.Unlock()
			}(name)
		}
		wg.Wait()
	}
	return groups
}

func countText(n int64) string {
	switch {
	case n >= 100000000:
		return strconv.FormatFloat(float64(n)/100000000, 'f', 1, 64) + " 亿篇"
	case n >= 10000:
		return strconv.FormatFloat(float64(n)/10000, 'f', 1, 64) + " 万篇"
	}
	return strconv.FormatInt(n, 10) + " 篇"
}

// collStats 集合的文档数与数据大小（$collStats，取不到时 ok=false）。
func (c *Conn) collStats(ctx context.Context, db, coll string) (count, size int64, ok bool) {
	cur, err := c.db(db).Collection(coll).Aggregate(ctx, bson.A{bson.D{{Key: "$collStats", Value: bson.D{{Key: "count", Value: bson.D{}}, {Key: "storageStats", Value: bson.D{}}}}}})
	if err != nil {
		return 0, 0, false
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		n, _ := cur.Current.Lookup("count").AsInt64OK()
		count += n
		if s, err := cur.Current.LookupErr("storageStats", "size"); err == nil {
			v, _ := s.AsInt64OK()
			size += v
		}
		ok = true
	}
	return
}

func leafNode(db, group string, e collEntry, system bool) driver.NavNode {
	path := []string{db, group, e.name}
	n := driver.NavNode{Key: driver.NavKey(path...), Path: path, Name: e.name, Ref: driver.NavRef{DB: db, Table: e.name}, System: system, Open: driver.ActData}
	switch {
	case e.typ == "view":
		n.Kind, n.Icon = driver.NavView, "view"
		n.Actions = []string{driver.ActData, driver.ActConsole, driver.ActDesign, driver.ActExport, driver.ActCopyName, driver.ActDrop}
		if on, ok := e.options.Lookup("viewOn").StringValueOK(); ok {
			n.Comment = fmt.Sprintf("基于 %s", on)
		}
	default:
		n.Kind, n.Icon = driver.NavCollection, "collection"
		n.Actions = []string{driver.ActData, driver.ActConsole, driver.ActDesign, driver.ActIndexes, driver.ActStats, driver.ActExport, driver.ActImport,
			driver.ActNewIndex, driver.ActRename, driver.ActCopyName, driver.ActTruncate, driver.ActDrop}
		if system {
			n.Actions = []string{driver.ActData, driver.ActConsole, driver.ActDesign, driver.ActExport, driver.ActCopyName}
		}
		if e.typ == "timeseries" {
			n.Badge = "时序"
		} else if capped, _ := e.options.Lookup("capped").BooleanOK(); capped {
			n.Badge = "固定"
		}
	}
	n.Ref.Type = n.Kind
	return n
}

// sortStrings 排序（不区分大小写）。
func sortStrings(list []string) {
	sort.Slice(list, func(i, j int) bool {
		a, b := strings.ToLower(list[i]), strings.ToLower(list[j])
		if a != b {
			return a < b
		}
		return list[i] < list[j]
	})
}

var _ driver.Navigator = (*Conn)(nil)
