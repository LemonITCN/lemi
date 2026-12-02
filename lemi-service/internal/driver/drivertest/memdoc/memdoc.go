package memdoc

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
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

// Language 是 memdoc 的查询语言名。
const Language = "memdoc"

func init() {
	driver.Register(&Driver{})
	sqlsplit.RegisterLanguage(Language, func(text string) []sqlsplit.Statement { return sqlsplit.Lines(text, "#") })
	sqlclass.RegisterLanguage(Language, sqlclass.Language{Classify: Classify})
}

// Driver 是内存文档驱动。
type Driver struct{}

// Info 驱动描述。
func (d *Driver) Info() driver.Info {
	return driver.Info{
		ID: "memdoc", Name: "MemDoc（测试）", Category: driver.ModelDocument, Model: driver.ModelDocument, QueryLanguage: Language,
		Levels: driver.Levels{Catalog: "实例", DB: "数据库", Table: "集合"}, LevelsEN: driver.Levels{Catalog: "Instance", DB: "Database", Table: "Collection"},
		Console:     driver.ConsoleInfo{Language: Language, Split: true, Explain: true, Example: `find users {"age": {"$gt": 18}}`},
		EditKeyHint: "_id", Methods: []string{},
		Capabilities: []string{driver.CapNavigate, driver.CapIntrospect, driver.CapQuery, driver.CapEdit, driver.CapDDL, driver.CapMonitor,
			driver.CapUsers, driver.CapReadOnly},
		Form: []driver.FormField{
			{Key: "store", Label: "存储名", LabelEN: "Store", Type: "text", Group: "basic", Required: true},
			{Key: "catalog", Label: "默认实例", LabelEN: "Default instance", Type: "text", Group: "basic", Default: "main"},
			{Key: "ro_user", Label: "只读账号", LabelEN: "Read-only user", Type: "text", Group: "advanced"},
			{Key: "password", Label: "口令", LabelEN: "Password", Type: "password", Group: "basic", Secret: true},
		},
	}
}

// DefaultCatalog 实现 driver.CatalogDriver。
func (d *Driver) DefaultCatalog(params map[string]any) string {
	if v, _ := params["catalog"].(string); v != "" {
		return v
	}
	return "main"
}

// SeparateReadOnlyPool 实现 driver.ReadOnlyPooler：填了只读账号时只读会话单独建池。
func (d *Driver) SeparateReadOnlyPool(params map[string]any) bool {
	v, _ := params["ro_user"].(string)
	return v != ""
}

// Conn 是一组「连接池」（一个 catalog、一种会话类型）。
type Conn struct {
	st       *Store
	catalog  string
	readOnly bool // 只读池（用只读账号登录）
	mu       sync.Mutex
	sessions map[string]*session
	closed   bool
}

// Open 打开数据源。
func (d *Driver) Open(ctx context.Context, cfg *driver.ConnConfig) (driver.Conn, error) {
	name := strings.TrimSpace(cfg.Str("store"))
	if name == "" {
		return nil, errors.New("请填写存储名")
	}
	if cfg.Str("password") == "wrong" {
		return nil, errors.New("认证失败")
	}
	cat := cfg.Catalog
	if cat == "" {
		cat = d.DefaultCatalog(cfg.Params)
	}
	st := Get(name)
	st.mu.Lock()
	st.opens = append(st.opens, OpenRecord{Catalog: cfg.Catalog, ReadOnlyPool: cfg.ReadOnlyPool})
	st.mu.Unlock()
	return &Conn{st: st, catalog: cat, readOnly: cfg.ReadOnly || cfg.ReadOnlyPool, sessions: map[string]*session{}}, nil
}

// Ping 检查连通。
func (c *Conn) Ping(ctx context.Context) error { return nil }

// Server 服务器信息。
func (c *Conn) Server(ctx context.Context) (driver.ServerInfo, error) {
	return driver.ServerInfo{Product: "MemDoc", Version: "1.0", Extra: map[string]any{"catalog": c.catalog}}, nil
}

// Close 关闭。
func (c *Conn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}

// Catalog 这组池所在的 catalog（测试用）。
func (c *Conn) Catalog() string { return c.catalog }

// ---------------- 分类 ----------------

var writeCmds = map[string]bool{"INSERT": true, "UPDATE": true, "DELETE": true}

// Classify 对一条 memdoc 命令分类（sqlclass.Language）。
func Classify(stmt string) sqlclass.Info {
	cmd, coll, _ := splitCmd(stmt)
	info := sqlclass.Info{Keyword: cmd, TablesComplete: true}
	ref := func() {
		if coll != "" {
			info.Tables = []sqlclass.TableRef{{Table: coll}}
		}
	}
	switch cmd {
	case "FIND", "COUNT":
		info.Kind, info.ReturnsRows = sqlclass.Read, true
		ref()
	case "STATS", "PING":
		info.Kind, info.ReturnsRows = sqlclass.Read, true
	case "INSERT", "UPDATE", "DELETE":
		info.Kind = sqlclass.DML
		ref()
		if cmd != "INSERT" {
			if _, rest, _ := strings.Cut(strings.TrimSpace(stmt), coll); strings.TrimSpace(rest) == "" || strings.HasPrefix(strings.TrimSpace(rest), "{}") {
				info.Dangerous = "没有过滤条件，会影响整个集合"
			}
		}
	case "DROP":
		info.Kind, info.Dangerous = sqlclass.DDL, "删除集合"
		ref()
	case "DROPDB":
		info.Kind, info.Dangerous, info.Confirm = sqlclass.DDL, "删除整个库", "删除整个库必须由用户确认"
	case "USE":
		info.Kind = sqlclass.Session
	case "SHUTDOWN":
		info.Kind, info.Forbidden = sqlclass.Admin, "关闭服务器"
	default:
		info.Kind, info.TablesComplete = sqlclass.Other, false
	}
	return info
}

// splitCmd 取命令名（大写）、集合名与剩下的参数文本。
func splitCmd(stmt string) (cmd, coll, rest string) {
	f := strings.TrimSpace(stmt)
	cmd, f, _ = strings.Cut(f, " ")
	cmd = strings.ToUpper(strings.TrimSpace(cmd))
	f = strings.TrimSpace(f)
	switch cmd {
	case "STATS", "PING", "DROPDB", "SHUTDOWN":
		return cmd, "", f
	case "USE":
		return cmd, "", f
	}
	coll, rest, _ = strings.Cut(f, " ")
	return cmd, strings.TrimSpace(coll), strings.TrimSpace(rest)
}

// splitJSON 把参数文本拆成若干个 JSON 值的原文。
func splitJSON(s string) ([]string, error) {
	var out []string
	s = strings.TrimSpace(s)
	for s != "" {
		depth, inStr, esc := 0, false, false
		end := -1
		for i, r := range s {
			switch {
			case esc:
				esc = false
			case inStr && r == '\\':
				esc = true
			case r == '"':
				inStr = !inStr
			case inStr:
			case r == '{' || r == '[':
				depth++
			case r == '}' || r == ']':
				depth--
				if depth == 0 {
					end = i + 1
				}
			}
			if end > 0 {
				break
			}
		}
		if end < 0 {
			return nil, errors.New("参数必须是 JSON 对象")
		}
		out = append(out, s[:end])
		s = strings.TrimSpace(s[end:])
	}
	return out, nil
}

// ---------------- 单元格编码 ----------------

func encode(v any, limit int) any {
	switch x := v.(type) {
	case nil:
		return nil
	case string:
		return driver.EncodeCell(x, "string", limit)
	case oid:
		return driver.EncodeExt(driver.ExtObjectID, string(x))
	}
	return driver.EncodeJSON(plain(v), limit)
}

// decodeWire 前端传回的值 → 内部值；unset=true 表示删掉这个字段。
func decodeWire(v any) (val any, unset bool, err error) {
	w, err := driver.DecodeWire(v)
	if err != nil {
		return nil, false, err
	}
	switch x := w.(type) {
	case nil, string, bool:
		return x, false, nil
	case []byte:
		return string(x), false, nil
	case driver.JSONValue:
		return normalize(x.V), false, nil
	case driver.ExtValue:
		switch x.Type {
		case driver.ExtObjectID:
			return oid(x.V), false, nil
		case driver.ExtDouble, driver.ExtInt32, driver.ExtInt64:
			f, err := strconv.ParseFloat(x.V, 64)
			if err != nil {
				return nil, false, fmt.Errorf("%s 的值不正确：%s", x.Type, x.V)
			}
			return f, false, nil
		}
		return x.V, false, nil
	case driver.NoneValue:
		return nil, true, nil
	case driver.DefaultValue:
		return nil, false, errors.New("文档没有默认值")
	}
	return nil, false, errors.New("不支持的单元格值")
}

func typeName(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case oid:
		return "ObjectId"
	case float64:
		return "number"
	case bool:
		return "bool"
	case []any:
		return "array"
	}
	return "object"
}

// columnsOf 一批文档的字段并集：_id 在最前，其余按首次出现的顺序。
func columnsOf(docs []*doc) []string {
	seen := map[string]bool{"_id": true}
	cols := []string{"_id"}
	for _, d := range docs {
		for _, k := range d.keys {
			if !seen[k] {
				seen[k] = true
				cols = append(cols, k)
			}
		}
	}
	return cols
}

func resultColumns(names []string, docs []*doc, db, table string) []driver.Column {
	out := make([]driver.Column, len(names))
	for i, n := range names {
		types := map[string]int{}
		for _, d := range docs {
			if v, ok := d.get(n); ok {
				types[typeName(v)]++
			}
		}
		best, bn := "", 0
		for t, c := range types {
			if c > bn || (c == bn && t < best) {
				best, bn = t, c
			}
		}
		kind := "other"
		if n == "_id" {
			kind = "objectid"
		}
		out[i] = driver.Column{Name: n, Type: best, Kind: kind, Origin: n, Table: table, Database: db, PK: n == "_id"}
	}
	return out
}

func rowOf(d *doc, cols []string, limit int) []any {
	row := make([]any, len(cols))
	for i, k := range cols {
		if v, ok := d.get(k); ok {
			row[i] = encode(v, limit)
		} else {
			row[i] = driver.None
		}
	}
	return row
}

// ---------------- 对象树 ----------------

// Navigate 实现 driver.Navigator：根层是库，库下是集合（支持名称过滤与按 limit 分页）。
func (c *Conn) Navigate(ctx context.Context, req driver.NavRequest) (*driver.NavResult, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	cat := c.cat(req.Catalog)
	ref := driver.NavRef{Catalog: req.Catalog}
	filter := strings.ToLower(strings.TrimSpace(req.Filter))
	limit := req.Limit
	if limit <= 0 {
		limit = 500
	}
	switch len(req.Path) {
	case 0:
		ct := c.st.cat(cat, false)
		out := &driver.NavResult{Nodes: []driver.NavNode{}}
		if ct == nil {
			return out, nil
		}
		for name, d := range ct.dbs {
			r := ref
			r.DB, r.Type = name, driver.NavDatabase
			out.Nodes = append(out.Nodes, driver.NavNode{Key: driver.NavKey(name), Path: []string{name}, Kind: driver.NavDatabase, Name: name, Icon: "database",
				Expandable: true, Detail: fmt.Sprintf("%d 个集合", len(d.colls)), Actions: []string{driver.ActConsole, driver.ActRefresh, driver.ActNewCollection}, Ref: r})
		}
		driver.SortNodes(out.Nodes)
		return out, nil
	case 1:
		db := c.st.db(cat, req.Path[0], false)
		if db == nil {
			return nil, driver.ErrNotFound
		}
		names := make([]string, 0, len(db.colls))
		for n := range db.colls {
			if filter == "" || strings.Contains(strings.ToLower(n), filter) {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		start := 0
		if req.Cursor != "" {
			start, _ = strconv.Atoi(req.Cursor)
		}
		out := &driver.NavResult{Nodes: []driver.NavNode{}}
		for i := start; i < len(names) && len(out.Nodes) < limit; i++ {
			n := names[i]
			r := ref
			r.DB, r.Table, r.Type = req.Path[0], n, driver.NavCollection
			out.Nodes = append(out.Nodes, driver.NavNode{Key: driver.NavKey(req.Path[0], n), Path: []string{req.Path[0], n}, Kind: driver.NavCollection, Name: n,
				Icon: "collection", Detail: fmt.Sprintf("%d 篇", len(db.colls[n].docs)), Open: driver.ActData,
				Actions: []string{driver.ActData, driver.ActConsole, driver.ActDesign, driver.ActExport, driver.ActImport, driver.ActRename, driver.ActTruncate, driver.ActDrop, driver.ActCopyName}, Ref: r})
			if len(out.Nodes) == limit && i+1 < len(names) {
				out.NextCursor = strconv.Itoa(i + 1)
			}
		}
		return out, nil
	}
	return &driver.NavResult{Nodes: []driver.NavNode{}}, nil
}

// cat 请求的 catalog：空 = 这组池的 catalog。
func (c *Conn) cat(req string) string {
	if req != "" {
		return req
	}
	return c.catalog
}

// ---------------- 结构 ----------------

// Collection 实现 driver.StructureReader：按全部文档统计字段类型分布。
func (c *Conn) Collection(ctx context.Context, catalog, db, name string) (*driver.CollectionInfo, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	co := c.st.coll(c.cat(catalog), db, name, false)
	if co == nil {
		return nil, driver.ErrNotFound
	}
	ci := &driver.CollectionInfo{Kind: "collection", Name: name, Catalog: catalog, DB: db, Key: []string{"_id"}, Sampled: len(co.docs),
		Stats: &driver.Stats{Count: int64(len(co.docs))}}
	cols := columnsOf(co.docs)
	for _, f := range cols {
		fs := driver.FieldStat{Name: f, Types: map[string]float64{}}
		for _, d := range co.docs {
			if v, ok := d.get(f); ok {
				fs.Count++
				fs.Types[typeName(v)]++
				if fs.Sample == nil && v != nil {
					fs.Sample = encode(v, 200)
				}
			}
		}
		for t, n := range fs.Types {
			fs.Types[t] = n / float64(len(co.docs))
		}
		ci.Fields = append(ci.Fields, fs)
	}
	for _, ix := range co.indexes {
		keys := driver.IndexKeys{}
		for _, k := range ix.keys {
			keys = append(keys, driver.IndexKey{Field: k, Order: int64(1)})
		}
		ci.Indexes = append(ci.Indexes, driver.CollectionIndex{Name: ix.name, Keys: keys, Unique: ix.unique})
	}
	return ci, nil
}

// Completion 实现 driver.Completer：集合 → 字段。
func (c *Conn) Completion(ctx context.Context, catalog, db string) (map[string][]string, error) {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	d := c.st.db(c.cat(catalog), db, false)
	out := map[string][]string{}
	if d == nil {
		return out, nil
	}
	for n, co := range d.colls {
		out[n] = columnsOf(co.docs)
	}
	return out, nil
}

// ---------------- 会话 ----------------

// OpenSession 实现 driver.QueryConn。
func (c *Conn) OpenSession(ctx context.Context, id string, o driver.SessionOptions) (driver.QuerySession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, errors.New("连接已关闭")
	}
	db := o.Database
	if db == "" {
		db = "app"
	}
	s := &session{id: id, c: c, opts: o, db: db, last: time.Now()}
	if c.readOnly {
		s.opts.ReadOnly = true
	}
	c.sessions[id] = s
	return s, nil
}

type session struct {
	id        string
	c         *Conn
	opts      driver.SessionOptions
	mu        sync.Mutex
	state     sync.Mutex
	db        string
	running   bool
	last      time.Time
	cellLimit int
	cols      []string
	table     string
	all       []*doc // 上一次 find 的全部文档（Document 用）
	pos       int    // 已经返回到第几篇
	closed    bool
}

func (s *session) Options() driver.SessionOptions { return s.opts }
func (s *session) LastActivity() time.Time {
	s.state.Lock()
	defer s.state.Unlock()
	return s.last
}
func (s *session) SetCellLimit(n int) { s.cellLimit = n }
func (s *session) InTx() bool         { return false }
func (s *session) Running() bool {
	s.state.Lock()
	defer s.state.Unlock()
	return s.running
}
func (s *session) Database(ctx context.Context) string { return s.db }
func (s *session) Use(ctx context.Context, db string) error {
	s.db = db
	return nil
}
func (s *session) Cancel(ctx context.Context) error { return nil }
func (s *session) Close() {
	s.state.Lock()
	s.closed = true
	s.state.Unlock()
	s.c.mu.Lock()
	delete(s.c.sessions, s.id)
	s.c.mu.Unlock()
}

func (s *session) touch(running bool) {
	s.state.Lock()
	s.running, s.last = running, time.Now()
	s.state.Unlock()
}

// Exec 执行一条命令。
func (s *session) Exec(ctx context.Context, stmt string, args []any, firstBatch int) (*driver.Result, error) {
	if !s.mu.TryLock() {
		return nil, driver.ErrBusy
	}
	defer s.mu.Unlock()
	s.touch(true)
	defer s.touch(false)
	info := Classify(stmt)
	if s.opts.ReadOnly && !info.ReadOnlyOK() {
		return nil, driver.ErrReadOnly
	}
	if info.Forbidden != "" {
		return nil, errors.New("不允许：" + info.Forbidden)
	}
	start := time.Now()
	cmd, collName, rest := splitCmd(stmt)
	parts, err := splitJSON(rest)
	if cmd == "USE" {
		parts, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	obj := func(i int) (map[string]any, error) {
		if i >= len(parts) {
			return map[string]any{}, nil
		}
		return parseJSONObject(parts[i])
	}
	st := s.c.st
	cat := s.c.catalog
	res := &driver.Result{Statement: stmt, Class: info}
	s.all, s.pos, s.cols = nil, 0, nil
	switch cmd {
	case "FIND":
		filter, err := obj(0)
		if err != nil {
			return nil, err
		}
		st.mu.Lock()
		co := st.coll(cat, s.db, collName, false)
		var docs []*doc
		if co != nil {
			for _, d := range co.docs {
				ok, err := match(d, filter)
				if err != nil {
					st.mu.Unlock()
					return nil, err
				}
				if ok {
					docs = append(docs, d.clone())
				}
			}
		}
		st.ops++
		st.mu.Unlock()
		s.all, s.table, s.cols = docs, collName, columnsOf(docs)
		rows, more := s.next(firstBatch)
		res.Kind, res.Model, res.Rows, res.HasMore = driver.KindRows, driver.ModelDocument, rows, more
		res.Columns = resultColumns(s.cols, docs, s.db, collName)
		res.Editable = &driver.Editable{OK: !s.opts.ReadOnly, Database: s.db, Table: collName, Key: []string{"_id"}}
		if s.opts.ReadOnly {
			res.Editable.Reason = "当前是只读会话"
		}
	case "COUNT":
		filter, err := obj(0)
		if err != nil {
			return nil, err
		}
		st.mu.Lock()
		n := 0
		if co := st.coll(cat, s.db, collName, false); co != nil {
			for _, d := range co.docs {
				if ok, _ := match(d, filter); ok {
					n++
				}
			}
		}
		st.ops++
		st.mu.Unlock()
		res.Kind, res.Text = driver.KindText, strconv.Itoa(n)
	case "PING":
		res.Kind, res.Text = driver.KindText, "PONG"
	case "STATS":
		st.mu.Lock()
		d := st.db(cat, s.db, false)
		stats := map[string]any{"db": s.db, "collections": 0, "objects": 0}
		if d != nil {
			n := 0
			for _, co := range d.colls {
				n += len(co.docs)
			}
			stats["collections"], stats["objects"] = len(d.colls), n
		}
		st.mu.Unlock()
		res.Kind, res.Doc = driver.KindDoc, stats
	case "INSERT":
		m, err := obj(0)
		if err != nil {
			return nil, err
		}
		st.mu.Lock()
		st.coll(cat, s.db, collName, true).docs = append(st.coll(cat, s.db, collName, true).docs, fromJSON(m))
		st.ops++
		st.mu.Unlock()
		res.Kind, res.Affected = driver.KindExec, 1
	case "UPDATE":
		filter, err := obj(0)
		if err != nil {
			return nil, err
		}
		set, err := obj(1)
		if err != nil {
			return nil, err
		}
		st.mu.Lock()
		if co := st.coll(cat, s.db, collName, false); co != nil {
			for _, d := range co.docs {
				if ok, _ := match(d, filter); ok {
					for k, v := range set {
						if k != "_id" {
							d.set(k, normalize(v))
						}
					}
					res.Affected++
				}
			}
		}
		st.ops++
		st.mu.Unlock()
		res.Kind = driver.KindExec
	case "DELETE":
		filter, err := obj(0)
		if err != nil {
			return nil, err
		}
		st.mu.Lock()
		if co := st.coll(cat, s.db, collName, false); co != nil {
			keep := co.docs[:0]
			for _, d := range co.docs {
				if ok, _ := match(d, filter); ok {
					res.Affected++
					continue
				}
				keep = append(keep, d)
			}
			co.docs = keep
		}
		st.ops++
		st.mu.Unlock()
		res.Kind = driver.KindExec
	case "DROP":
		st.mu.Lock()
		if d := st.db(cat, s.db, false); d != nil {
			delete(d.colls, collName)
		}
		st.mu.Unlock()
		res.Kind = driver.KindExec
	case "DROPDB":
		st.mu.Lock()
		if ct := st.cat(cat, false); ct != nil {
			delete(ct.dbs, s.db)
		}
		st.mu.Unlock()
		res.Kind = driver.KindExec
	case "USE":
		s.db = strings.TrimSpace(rest)
		res.Kind = driver.KindExec
	default:
		return nil, fmt.Errorf("不认识的命令 %s", strings.ToLower(cmd))
	}
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

// next 再取 n 篇（按首批的列编码；之后才出现的字段只在 Document 里看得到）。
func (s *session) next(n int) ([][]any, bool) {
	if n <= 0 {
		n = 500
	}
	var rows [][]any
	for s.pos < len(s.all) && len(rows) < n {
		rows = append(rows, rowOf(s.all[s.pos], s.cols, s.cellLimit))
		s.pos++
	}
	return rows, s.pos < len(s.all)
}

// Fetch 续取。
func (s *session) Fetch(ctx context.Context, n int) ([][]any, bool, error) {
	if !s.mu.TryLock() {
		return nil, false, driver.ErrBusy
	}
	defer s.mu.Unlock()
	s.touch(false)
	rows, more := s.next(n)
	return rows, more, nil
}

// Document 实现 driver.DocumentSession。
func (s *session) Document(ctx context.Context, row int) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if row < 0 || row >= len(s.all) {
		return nil, driver.ErrNotFound
	}
	d := s.all[row]
	out := map[string]any{}
	for _, k := range d.keys {
		out[k] = encode(d.m[k], 16<<20)
	}
	return out, nil
}

// Explain 实现 driver.Explainer。
func (s *session) Explain(ctx context.Context, stmt string) (string, *driver.Result, error) {
	cmd, coll, _ := splitCmd(stmt)
	if cmd != "FIND" && cmd != "COUNT" {
		return "", nil, errors.New("只能分析 find 与 count")
	}
	plan := fmt.Sprintf(`{"stage":"COLLSCAN","collection":%q}`, coll)
	return "json", &driver.Result{Statement: stmt, Kind: driver.KindRows, Columns: []driver.Column{{Name: "plan", Kind: "json"}}, Rows: [][]any{{plan}}}, nil
}

var (
	_ driver.QueryConn       = (*Conn)(nil)
	_ driver.Navigator       = (*Conn)(nil)
	_ driver.StructureReader = (*Conn)(nil)
	_ driver.Completer       = (*Conn)(nil)
	_ driver.DocumentSession = (*session)(nil)
	_ driver.Explainer       = (*session)(nil)
	_ driver.CatalogDriver   = (*Driver)(nil)
	_ driver.ReadOnlyPooler  = (*Driver)(nil)
)
