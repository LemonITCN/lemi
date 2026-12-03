package driver

import (
	"context"
	"errors"
	"sort"
	"strings"
)

// 通用对象树（docs/drivers.md §3）：GET /connections/{cid}/nav。所有驱动都实现 Navigator；
// 关系库可以直接用 NavigateSQL 从 Databases / Objects 生成。

// 节点类型（NavNode.Kind）。
const (
	NavCatalog    = "catalog"
	NavDatabase   = "database" // 第二级（MySQL 库、PG 模式、Mongo 数据库、Redis 逻辑库、ES 的 _）
	NavFolder     = "folder"   // 分组（表、视图…）或 Redis 键前缀文件夹
	NavTable      = "table"
	NavView       = "view"
	NavMatView    = "matview"
	NavPartition  = "partition"
	NavProcedure  = "procedure"
	NavFunction   = "function"
	NavTrigger    = "trigger"
	NavEvent      = "event"
	NavSequence   = "sequence"
	NavType       = "type"
	NavExtension  = "extension"
	NavCollection = "collection"
	NavGridFS     = "gridfs"
	NavIndex      = "index" // ES 索引
	NavDataStream = "datastream"
	NavAlias      = "alias"
	NavTemplate   = "template"
	NavKeyNode    = "key" // Redis 键
	NavColumn     = "column"
	NavUser       = "user"
	NavRole       = "role"
)

// 动作词表（NavNode.Actions 与 Open）。界面按词表显示右键菜单与双击动作，未知词忽略。
// 危险动作（drop、truncate、flush、delete_keys）由界面二次确认（输入对象名），服务端按权限与只读再校验。
const (
	ActData           = "data"    // 打开表格 / 集合 / 键视图
	ActConsole        = "console" // 新控制台（定位到该库）
	ActDesign         = "design"  // 结构设计器
	ActDDL            = "ddl"     // 查看定义
	ActERD            = "erd"
	ActExport         = "export"
	ActImport         = "import"
	ActDump           = "dump"         // 整库导出
	ActRunSQLFile     = "run_sql_file" // 运行 SQL 文件
	ActBackup         = "backup"
	ActMonitor        = "monitor"
	ActUsers          = "users"
	ActTruncate       = "truncate"
	ActDrop           = "drop"
	ActRename         = "rename"
	ActCopyName       = "copy_name"
	ActRefresh        = "refresh"
	ActNewTable       = "new_table"
	ActNewCollection  = "new_collection"
	ActNewKey         = "new_key"
	ActNewIndex       = "new_index"
	ActIndexes        = "indexes"
	ActMapping        = "mapping"
	ActSettings       = "settings"
	ActTTL            = "ttl"
	ActDeleteKeys     = "delete_keys"
	ActFlush          = "flush"
	ActStats          = "stats"
	ActCreateDatabase = "create_database"
	ActDropDatabase   = "drop_database"
)

// DangerousActions 需要界面二次确认、服务端校验写权限的动作。
var DangerousActions = map[string]bool{ActDrop: true, ActTruncate: true, ActFlush: true, ActDeleteKeys: true, ActDropDatabase: true}

// NavRef 是节点对应对象的定位：打开标签、调用其他接口（表格、结构、控制台、导出）时用。
type NavRef struct {
	Catalog string `json:"catalog,omitempty"`
	DB      string `json:"db,omitempty"`
	// Table 对象名（表、视图、例程、触发器、集合、键、索引…）；库、文件夹节点为空。
	Table string `json:"table,omitempty"`
	// Type 对象类型（与 Kind 相同；Redis 键为键类型 string / hash / list / set / zset / stream / ReJSON-RL）。
	Type string `json:"type,omitempty"`
}

// NavNode 是对象树上的一个节点。
type NavNode struct {
	// Key 在本连接内唯一（界面用来记住展开状态）。
	Key string `json:"key"`
	// Path 再请求下一层时原样传回（GET /nav?path=<JSON 数组>）。
	Path []string `json:"path"`
	Kind string   `json:"kind"`
	Name string   `json:"name"`
	// Group 分组文件夹的类别（tables、views、procedures、functions、triggers、events、collections、indexes…），
	// 界面按它取本地化名称；为空时显示 Name。
	Group string `json:"group,omitempty"`
	// Icon 图标名（图标集里的）。
	Icon       string `json:"icon"`
	Expandable bool   `json:"expandable"`
	// Detail 灰色附注（可空），例如大小、键数量。
	Detail string `json:"detail,omitempty"`
	// Badge 右侧小标（例如 Redis 键类型 hash、PG 分区数）。
	Badge   string `json:"badge,omitempty"`
	Comment string `json:"comment,omitempty"`
	// Open 双击的默认动作（动作词表之一，空 = 展开）。
	Open    string   `json:"open,omitempty"`
	Actions []string `json:"actions"`
	Ref     NavRef   `json:"ref"`
	// System 系统库 / 系统对象（界面淡色显示）。
	System bool `json:"system,omitempty"`
	// SizeBytes 大小（库、表），界面可按本地习惯重新格式化 Detail。
	SizeBytes int64 `json:"size_bytes,omitempty"`
	// Count 文件夹下的对象数。
	Count int `json:"count,omitempty"`
	// Children 已经取到的下一层（可选）：有它时界面直接显示，不再为这一层发请求（关系库的分组文件夹用它，一次取完一个库）。
	Children []NavNode `json:"children,omitempty"`
}

// NavRequest 是一次取下一层的请求。
type NavRequest struct {
	// Path 要展开的节点的 path；根层为空。
	Path []string
	// Catalog 要展开的节点的 ref.catalog（只有 PostgreSQL 用）；连接池按它选。
	Catalog string
	// Cursor 上一页的 next_cursor（Redis 键、超大库分页）。
	Cursor string
	// Filter 名称过滤（Redis 为键模式 user:*，走 SCAN MATCH）。
	Filter string
	// Limit 本页最多返回的节点数，0 = 驱动默认（500；Redis 每层 SCAN 1000 个键再聚合）。
	Limit int
}

// NavResult 是一层节点。
type NavResult struct {
	Nodes      []NavNode `json:"nodes"`
	NextCursor string    `json:"next_cursor"`
}

// Navigator 是对象树能力（navigate）。
//
// 约定：根层（Path 为空）关系库返回库（PG 返回模式；设置了「显示全部数据库」时返回 catalog 节点），Mongo 返回数据库，
// Redis 返回有键的逻辑库，ES 返回分组文件夹；Path 不存在时返回 ErrNotFound；结果超过 Limit 时给 NextCursor。
type Navigator interface {
	Navigate(ctx context.Context, req NavRequest) (*NavResult, error)
}

// ErrNotFound 对象不存在（对象树路径、表、集合、键）。
var ErrNotFound = errors.New("对象不存在")

// NavKey 由路径生成节点键：各段转义「/」与「%」后用「/」连接。
func NavKey(path ...string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = strings.NewReplacer("%", "%25", "/", "%2F").Replace(p)
	}
	return strings.Join(parts, "/")
}

// ---------------- 关系库适配器 ----------------

// SQLNavOptions 关系库对象树的选项。
type SQLNavOptions struct {
	// OnlyDatabase 只显示这个库（MySQL 连接设置了默认库时）。
	OnlyDatabase string
	// Catalog 节点 ref 里带上的 catalog（PostgreSQL 用）。
	Catalog string
}

// sqlGroup 是关系库一个库里的对象分组（顺序与网页版旧对象树一致）。
type sqlGroup struct {
	id, name, kind, icon string
	list                 func(*ObjectList) []ObjectInfo
}

var sqlGroups = []sqlGroup{
	{"tables", "表", NavTable, "table", func(o *ObjectList) []ObjectInfo { return o.Tables }},
	{"views", "视图", NavView, "view", func(o *ObjectList) []ObjectInfo { return o.Views }},
	{"procedures", "存储过程", NavProcedure, "procedure", func(o *ObjectList) []ObjectInfo { return o.Procedures }},
	{"functions", "函数", NavFunction, "function", func(o *ObjectList) []ObjectInfo { return o.Functions }},
	{"triggers", "触发器", NavTrigger, "trigger", func(o *ObjectList) []ObjectInfo { return o.Triggers }},
	{"events", "事件", NavEvent, "event", func(o *ObjectList) []ObjectInfo { return o.Events }},
}

// SQLNavGroups 关系库通用对象树（NavigateSQL）的分组类别，按显示顺序（驱动的 Info.NavGroups 用）。
func SQLNavGroups() []string {
	out := make([]string, len(sqlGroups))
	for i, g := range sqlGroups {
		out[i] = g.id
	}
	return out
}

// sqlActions 关系库各类节点的动作，与网页版旧对象树的菜单一致。
func sqlActions(kind string, info Info) []string {
	has := info.Has
	switch kind {
	case NavDatabase:
		a := []string{ActConsole, ActRefresh}
		if has(CapIntrospect) {
			a = append(a, ActERD)
		}
		if has(CapDump) {
			a = append(a, ActDump, ActRunSQLFile)
		}
		if has(CapDDL) {
			a = append(a, ActNewTable)
		}
		return a
	case NavTable:
		a := []string{ActData, ActConsole}
		if has(CapDDL) {
			a = append(a, ActDesign)
		}
		a = append(a, ActDDL, ActExport)
		if has(CapDump) {
			a = append(a, ActDump)
		}
		if has(CapEdit) {
			a = append(a, ActImport)
		}
		a = append(a, ActCopyName)
		if has(CapDDL) {
			a = append(a, ActTruncate, ActDrop)
		}
		return a
	case NavView:
		a := []string{ActData, ActConsole, ActDDL, ActExport}
		if has(CapDump) {
			a = append(a, ActDump)
		}
		return append(a, ActCopyName)
	case NavFolder:
		return []string{ActRefresh}
	}
	return []string{ActDDL, ActCopyName}
}

func sqlLeaf(path []string, g sqlGroup, o ObjectInfo, opts SQLNavOptions, info Info) NavNode {
	n := NavNode{
		Key: NavKey(path...), Path: path, Kind: g.kind, Name: o.Name, Icon: g.icon, Comment: o.Comment,
		Actions: sqlActions(g.kind, info), Ref: NavRef{Catalog: opts.Catalog, DB: path[0], Table: o.Name, Type: g.kind},
		SizeBytes: o.SizeBytes,
	}
	switch g.kind {
	case NavTable, NavView:
		n.Open = ActData
	default:
		n.Open = ActDDL
	}
	return n
}

// NavigateSQL 用 Databases / Objects 生成关系库的对象树：根层是库；库下是分组文件夹（表、视图、存储过程、函数、触发器、事件，
// 只列有对象的分组，并带上 Children，一次取完一个库）；分组下是对象。与网页版旧对象树的结构、顺序、菜单一致。
// filter 按对象名包含匹配（不区分大小写）。
func NavigateSQL(ctx context.Context, sc SQLConn, info Info, req NavRequest, opts SQLNavOptions) (*NavResult, error) {
	info = Normalize(info)
	filter := strings.ToLower(strings.TrimSpace(req.Filter))
	match := func(name string) bool { return filter == "" || strings.Contains(strings.ToLower(name), filter) }
	switch len(req.Path) {
	case 0:
		dbs, err := sc.Databases(ctx)
		if err != nil {
			return nil, err
		}
		out := &NavResult{Nodes: []NavNode{}}
		for _, d := range dbs {
			if opts.OnlyDatabase != "" && d.Name != opts.OnlyDatabase {
				continue
			}
			out.Nodes = append(out.Nodes, NavNode{Key: NavKey(d.Name), Path: []string{d.Name}, Kind: NavDatabase, Name: d.Name, Icon: "database",
				Expandable: true, Detail: FormatBytes(d.SizeBytes), SizeBytes: d.SizeBytes, System: d.System, Actions: sqlActions(NavDatabase, info),
				Ref: NavRef{Catalog: opts.Catalog, DB: d.Name, Type: NavDatabase}})
		}
		return out, nil
	case 1, 2:
		db := req.Path[0]
		objs, err := sc.Objects(ctx, db)
		if err != nil {
			return nil, err
		}
		folders := []NavNode{}
		for _, g := range sqlGroups {
			list := g.list(objs)
			if len(list) == 0 {
				continue
			}
			fpath := []string{db, g.id}
			if len(req.Path) == 2 && req.Path[1] != g.id {
				continue
			}
			kids := make([]NavNode, 0, len(list))
			for _, o := range list {
				if !match(o.Name) {
					continue
				}
				kids = append(kids, sqlLeaf([]string{db, g.id, o.Name}, g, o, opts, info))
			}
			if len(req.Path) == 2 {
				return &NavResult{Nodes: kids}, nil
			}
			folders = append(folders, NavNode{Key: NavKey(fpath...), Path: fpath, Kind: NavFolder, Name: g.name, Group: g.id, Icon: "folder",
				Expandable: true, Count: len(list), Actions: sqlActions(NavFolder, info), Ref: NavRef{Catalog: opts.Catalog, DB: db, Type: g.id}, Children: kids})
		}
		if len(req.Path) == 2 {
			// 分组为空或不存在
			known := false
			for _, g := range sqlGroups {
				known = known || g.id == req.Path[1]
			}
			if !known {
				return nil, ErrNotFound
			}
			return &NavResult{Nodes: []NavNode{}}, nil
		}
		return &NavResult{Nodes: folders}, nil
	}
	// 对象没有下一层（列在结构页里看）
	return &NavResult{Nodes: []NavNode{}}, nil
}

// SortNodes 按名称排序（不区分大小写，同名按原名）。
func SortNodes(nodes []NavNode) {
	sort.SliceStable(nodes, func(i, j int) bool {
		a, b := strings.ToLower(nodes[i].Name), strings.ToLower(nodes[j].Name)
		if a != b {
			return a < b
		}
		return nodes[i].Name < nodes[j].Name
	})
}
