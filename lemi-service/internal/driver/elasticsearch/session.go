package elasticsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
)

// 控制台会话（docs/drivers/elasticsearch.md §5.6）。ES 没有会话状态，会话只保存上一条结果的游标（缓存的命中、SQL 游标）。

const (
	maxWindow    = 10000    // from + size 的上限（index.max_result_window 的默认值）
	maxDocBody   = 32 << 20 // kind=doc 的响应上限
	maxDocsCache = 64 << 20 // 为 Document 缓存的整篇文档上限
)

// OpenSession 实现 driver.QueryConn。
func (c *Conn) OpenSession(ctx context.Context, id string, o driver.SessionOptions) (driver.QuerySession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, errors.New("连接已关闭")
	}
	if o.Database != "" && o.Database != DB {
		return nil, fmt.Errorf("Elasticsearch 只有一个库 %s", DB)
	}
	o.Database = DB
	if c.readOnly || c.roPool {
		o.ReadOnly = true
	}
	s := &session{id: id, c: c, opts: o, last: time.Now()}
	c.sessions[id] = s
	return s, nil
}

type session struct {
	id        string
	c         *Conn
	opts      driver.SessionOptions
	mu        sync.Mutex // 同一时间只执行一条
	state     sync.Mutex
	running   context.CancelFunc
	last      time.Time
	cellLimit int
	seq       atomic.Int64
	closed    bool
	cur       *cursor
}

// cursor 是上一条结果的续取状态。
type cursor struct {
	hits    bool     // 文档结果（搜索命中）
	cols    []string // 结果列
	pending [][]any  // 还没返回的行
	docs    [][]esapi.Field
	docsB   int
	served  int // 已经返回的行数
	// 搜索续取：按 from 再查
	search *searchCont
	// SQL 续取：按游标再查
	sql *sqlCont
}

type searchCont struct {
	path    []string
	query   []QueryParam
	body    map[string]json.RawMessage
	from    int   // 原请求的 from
	fetched int   // 已经从服务器取到的命中数
	total   int64 // 总命中数（-1 未知）
	gte     bool  // 总数是下限
	size    int   // 原请求的 size
	done    bool
}

type sqlCont struct {
	path   []string // _sql 或 _plugins/_sql
	cursor string
	os     bool // OpenSearch 的 JDBC 格式
	ncols  int
}

func (s *session) Options() driver.SessionOptions { return s.opts }
func (s *session) InTx() bool                     { return false }
func (s *session) SetCellLimit(n int)             { s.cellLimit = n }
func (s *session) Database(ctx context.Context) string {
	return DB
}

func (s *session) Use(ctx context.Context, db string) error {
	if db != "" && db != DB {
		return fmt.Errorf("Elasticsearch 只有一个库 %s", DB)
	}
	return nil
}

func (s *session) LastActivity() time.Time {
	s.state.Lock()
	defer s.state.Unlock()
	return s.last
}

func (s *session) Running() bool {
	s.state.Lock()
	defer s.state.Unlock()
	return s.running != nil
}

func (s *session) touch() {
	s.state.Lock()
	s.last = time.Now()
	s.state.Unlock()
}

// opaque 本会话的 X-Opaque-Id 前缀。
func (s *session) opaquePrefix() string { return "lemi-" + s.id + "-" }

// Cancel 断开正在执行的请求，并取消服务器上本会话还在跑的任务（按 X-Opaque-Id 找）。
func (s *session) Cancel(ctx context.Context) error {
	s.state.Lock()
	cancel := s.running
	s.state.Unlock()
	if cancel == nil {
		return nil
	}
	cancel()
	cctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.c.cancelTasks(cctx, s.opaquePrefix())
}

// cancelTasks 取消 X-Opaque-Id 以 prefix 开头的任务。
func (c *Conn) cancelTasks(ctx context.Context, prefix string) error {
	var out struct {
		Nodes map[string]struct {
			Tasks map[string]struct {
				Headers     map[string]string `json:"headers"`
				Cancellable bool              `json:"cancellable"`
			} `json:"tasks"`
		} `json:"nodes"`
	}
	if err := c.call(ctx, http.MethodGet, "_tasks", map[string]string{"detailed": "true"}, nil, &out); err != nil {
		return nil // 没有 monitor 权限时不能列任务：断开连接已经让搜索停下
	}
	var firstErr error
	for _, n := range out.Nodes {
		for id, t := range n.Tasks {
			if t.Cancellable && strings.HasPrefix(t.Headers["X-Opaque-Id"], prefix) {
				if err := c.callPath(ctx, http.MethodPost, []string{"_tasks", id, "_cancel"}, nil, nil, nil); err != nil && firstErr == nil {
					firstErr = err
				}
			}
		}
	}
	return firstErr
}

// Close 关闭会话（关闭服务器上的 SQL 游标）。
func (s *session) Close() {
	_ = s.Cancel(context.Background())
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.closeCursor()
	s.c.mu.Lock()
	delete(s.c.sessions, s.id)
	s.c.mu.Unlock()
}

// closeCursor 丢掉上一条结果的游标（SQL 游标在服务器上关闭）。
func (s *session) closeCursor() {
	cur := s.cur
	s.cur = nil
	if cur == nil || cur.sql == nil || cur.sql.cursor == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	path := append(append([]string(nil), cur.sql.path...), "close")
	_ = s.c.callPath(ctx, http.MethodPost, path, nil, map[string]any{"cursor": cur.sql.cursor}, nil)
}

// send 发一个控制台请求：用会话的超时（不用连接设置的请求超时），登记取消函数。
func (s *session) send(ctx context.Context, r *esapi.Request) (*esapi.Response, error) {
	var rctx context.Context
	var cancel context.CancelFunc
	if s.opts.Timeout > 0 {
		rctx, cancel = context.WithTimeout(ctx, time.Duration(s.opts.Timeout)*time.Second)
	} else {
		rctx, cancel = context.WithCancel(ctx)
	}
	s.state.Lock()
	s.running = cancel
	s.state.Unlock()
	defer func() {
		s.state.Lock()
		s.running = nil
		s.state.Unlock()
		cancel()
	}()
	r.Opaque = s.opaquePrefix() + strconv.FormatInt(s.seq.Add(1), 10)
	resp, err := s.c.cl.do(rctx, s.c.auth, r)
	if err != nil {
		switch {
		case errors.Is(rctx.Err(), context.DeadlineExceeded):
			return nil, fmt.Errorf("执行超时（超过 %d 秒），已取消", s.opts.Timeout)
		case errors.Is(rctx.Err(), context.Canceled):
			return nil, errors.New("已取消")
		}
		return nil, err
	}
	return resp, nil
}

// Exec 执行一条 Dev Tools 请求。
func (s *session) Exec(ctx context.Context, stmt string, args []any, firstBatch int) (*driver.Result, error) {
	if !s.mu.TryLock() {
		return nil, driver.ErrBusy
	}
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("会话已关闭")
	}
	s.touch()
	s.closeCursor()
	if firstBatch <= 0 {
		firstBatch = 500
	}
	req, err := ParseRequest(stmt)
	if err != nil {
		return nil, err
	}
	info := classifyRequest(req)
	if info.Forbidden != "" {
		return nil, errors.New("出于安全原因，Lemi 不执行这条请求：" + info.Forbidden)
	}
	if s.opts.ReadOnly && !info.ReadOnlyOK() {
		return nil, driver.ErrReadOnly
	}
	_, _, api := apiParts(req.Path)
	kind := resultKind(req, api)
	if kind == "cat" {
		req.SetParam("format", "json")
	}
	if kind == "sql" {
		if _, ok := req.Param("format"); !ok {
			req.SetParam("format", "json")
		}
	}
	start := time.Now()
	resp, err := s.send(ctx, &esapi.Request{Method: req.Method, Path: req.Path, Query: req.Values(), Body: req.Body, NDJSON: req.NDJSON,
		Idempotent: info.Kind == sqlclass.Read, NoAccept: true})
	if err != nil {
		return nil, err
	}
	res := &driver.Result{Statement: stmt, Class: info}
	defer func() { res.DurationMS = time.Since(start).Milliseconds() }()
	if req.Method == http.MethodHead {
		res.Kind, res.Text = driver.KindText, fmt.Sprintf("%d %s", resp.Status, http.StatusText(resp.Status))
		return res, nil
	}
	if !resp.OK() {
		// 没有 error 的 4xx JSON 是正常回答（例如 GET <索引>/_doc/<id> 没找到时的 {"found": false}）
		if resp.JSON() && !hasErrorKey(resp.Body) && resp.Status < 500 {
			return s.docResult(res, resp)
		}
		return nil, esapi.ParseError(resp.Status, resp.Body)
	}
	if !resp.JSON() {
		res.Kind = driver.KindText
		res.Text = textOf(resp.Body)
		return res, nil
	}
	switch kind {
	case "search":
		if ok, err := s.searchRows(res, req, resp.Body, firstBatch); ok || err != nil {
			return res, err
		}
	case "sql", "ossql", "esql":
		if ok, err := s.sqlRows(res, req, kind, resp.Body, firstBatch); ok || err != nil {
			return res, err
		}
	case "cat":
		if ok := s.catRows(res, resp.Body, firstBatch); ok {
			return res, nil
		}
	}
	if info.Kind != sqlclass.Read {
		res.Affected = affectedOf(resp.Body)
	}
	return s.docResult(res, resp)
}

// resultKind 按接口决定怎样展示结果：search（文档行）、sql / ossql / esql（表格行）、cat（表格行）、其余 doc。
func resultKind(r *Request, api []string) string {
	if len(api) == 0 {
		return ""
	}
	switch api[0] {
	case "_search":
		if len(api) == 1 || api[1] == "template" || api[1] == "scroll" {
			if r.Method == http.MethodGet || r.Method == http.MethodPost {
				return "search"
			}
		}
	case "_sql":
		if len(api) == 1 && (r.Method == http.MethodPost || r.Method == http.MethodGet) {
			if f, ok := r.Param("format"); !ok || f == "json" {
				return "sql"
			}
		}
	case "_query":
		if len(api) == 1 && r.Method == http.MethodPost {
			if f, ok := r.Param("format"); !ok || f == "json" {
				return "esql"
			}
		}
	case "_plugins":
		if len(api) == 2 && api[1] == "_sql" && r.Method == http.MethodPost {
			if f, ok := r.Param("format"); !ok || f == "jdbc" {
				return "ossql"
			}
		}
	case "_cat":
		if len(api) > 1 && api[1] != "help" {
			_, hasFormat := r.Param("format")
			_, help := r.Param("help")
			if !hasFormat && !help && (r.Method == http.MethodGet) {
				return "cat"
			}
		}
	}
	return ""
}

func hasErrorKey(b []byte) bool {
	fs, err := esapi.Object(b)
	if err != nil {
		return false
	}
	for _, f := range fs {
		if f.Key == "error" {
			return true
		}
	}
	return false
}

func textOf(b []byte) string {
	const max = 4 << 20
	if len(b) > max {
		return string(b[:max]) + "\n…（响应超过 4 MB，已截断）"
	}
	return string(b)
}

// docResult 整个响应作为 JSON 文档返回（保留原文：数字精度、键的顺序）。
func (s *session) docResult(res *driver.Result, resp *esapi.Response) (*driver.Result, error) {
	if len(resp.Body) > maxDocBody {
		return nil, fmt.Errorf("响应太大（%d MB），请用 filter_path、size 或 _source 缩小结果", len(resp.Body)>>20)
	}
	res.Kind = driver.KindDoc
	res.Doc = json.RawMessage(resp.Body)
	return res, nil
}

// affectedOf 写操作的影响数量：_bulk 的成功条数、_update_by_query 的 updated、_delete_by_query 的 deleted、单文档写为 1。
func affectedOf(body []byte) int64 {
	var v struct {
		Items   []map[string]struct{ Status int } `json:"items"`
		Updated *int64                            `json:"updated"`
		Deleted *int64                            `json:"deleted"`
		Created *int64                            `json:"created"`
		Result  string                            `json:"result"`
	}
	if json.Unmarshal(body, &v) != nil {
		return 0
	}
	switch {
	case v.Items != nil:
		n := int64(0)
		for _, it := range v.Items {
			for _, x := range it {
				if x.Status < 300 {
					n++
				}
			}
		}
		return n
	case v.Updated != nil || v.Deleted != nil || v.Created != nil:
		n := int64(0)
		for _, p := range []*int64{v.Updated, v.Deleted, v.Created} {
			if p != nil {
				n += *p
			}
		}
		return n
	case v.Result == "created" || v.Result == "updated" || v.Result == "deleted":
		return 1
	}
	return 0
}

// ---------------- 搜索结果 ----------------

// searchRows 把 _search 的命中展开为文档行；响应里有聚合、建议、profile 时返回 false（整个响应作为文档）。
func (s *session) searchRows(res *driver.Result, req *Request, body []byte, firstBatch int) (bool, error) {
	top, err := esapi.Object(body)
	if err != nil {
		return false, nil
	}
	var hitsRaw json.RawMessage
	for _, f := range top {
		switch f.Key {
		case "aggregations", "suggest", "profile":
			return false, nil
		case "hits":
			hitsRaw = f.Value
		}
	}
	if hitsRaw == nil {
		return false, nil
	}
	var hits struct {
		Total *struct {
			Value    int64  `json:"value"`
			Relation string `json:"relation"`
		} `json:"total"`
		Hits []json.RawMessage `json:"hits"`
	}
	if err := json.Unmarshal(hitsRaw, &hits); err != nil {
		return false, nil
	}
	docs := make([][]esapi.Field, 0, len(hits.Hits))
	routing := false
	for _, h := range hits.Hits {
		d, r, err := flattenHit(h)
		if err != nil {
			return false, nil
		}
		routing = routing || r
		docs = append(docs, d)
	}
	cols := []string{"_id", "_index", "_score"}
	if routing {
		cols = append(cols, "_routing")
	}
	seen := map[string]bool{"_id": true, "_index": true, "_score": true, "_routing": true}
	for i, d := range docs {
		if i >= firstBatch {
			break
		}
		for _, f := range d {
			if !seen[f.Key] {
				seen[f.Key] = true
				cols = append(cols, f.Key)
			}
		}
	}
	cur := &cursor{hits: true, cols: cols}
	for _, d := range docs {
		cur.add(d, s.cellLimit)
	}
	// 续取：原请求没有 search_after、pit、scroll、聚合时，按 from 继续查
	_, _, api := apiParts(req.Path)
	if len(api) == 1 && api[0] == "_search" && hits.Total != nil {
		if _, scroll := req.Param("scroll"); !scroll {
			if sc := newSearchCont(req, len(docs), hits.Total.Value, hits.Total.Relation == "gte"); sc != nil {
				cur.search = sc
			}
		}
	}
	s.cur = cur
	rows, more := s.next(firstBatch)
	idxExpr := "*"
	if i, has, _ := apiParts(req.Path); has {
		idxExpr = i
	}
	res.Kind, res.Model, res.Rows, res.HasMore = driver.KindRows, driver.ModelDocument, rows, more
	res.Columns = docColumns(cols, idxExpr)
	res.Editable = &driver.Editable{OK: !s.opts.ReadOnly, Database: DB, Table: idxExpr, Key: editKey(routing, true)}
	if s.opts.ReadOnly {
		res.Editable.Reason = "当前是只读会话"
	}
	return true, nil
}

// editKey 文档结果的键列：_id、_index（有路由时另带 _routing）；控制台结果另带 _score，让它在表格里不能被修改。
func editKey(routing, score bool) []string {
	k := []string{"_id", "_index"}
	if routing {
		k = append(k, "_routing")
	}
	if score {
		k = append(k, "_score")
	}
	return k
}

func docColumns(cols []string, table string) []driver.Column {
	out := make([]driver.Column, len(cols))
	for i, n := range cols {
		kind := "other"
		if n == "_id" || n == "_index" || n == "_routing" {
			kind = "string"
		}
		out[i] = driver.Column{Name: n, Type: n, Kind: kind, Origin: n, Table: table, Database: DB, PK: n == "_id"}
		if !metaCols[n] {
			out[i].Type = ""
		}
	}
	return out
}

// flattenHit 把一个命中展开成有序的字段：_id、_index、_score、（有路由时）_routing，然后是 _source 顶层字段
// （与元数据重名的写成 _source.<名>）。
func flattenHit(raw json.RawMessage) ([]esapi.Field, bool, error) {
	top, err := esapi.Object(raw)
	if err != nil {
		return nil, false, err
	}
	var id, index, score, routing, source json.RawMessage
	for _, f := range top {
		switch f.Key {
		case "_id":
			id = f.Value
		case "_index":
			index = f.Value
		case "_score":
			score = f.Value
		case "_routing":
			routing = f.Value
		case "_source":
			source = f.Value
		}
	}
	if score == nil {
		score = json.RawMessage("null")
	}
	out := []esapi.Field{{Key: "_id", Value: id}, {Key: "_index", Value: index}, {Key: "_score", Value: score}}
	if routing != nil {
		out = append(out, esapi.Field{Key: "_routing", Value: routing})
	}
	if source != nil && esapi.Kind(source) == "object" {
		fs, err := esapi.Object(source)
		if err != nil {
			return nil, false, err
		}
		for _, f := range fs {
			if metaCols[f.Key] {
				f.Key = "_source." + f.Key
			}
			out = append(out, f)
		}
	}
	return out, routing != nil, nil
}

// add 把一篇文档编码成一行放进待返回队列，并为 Document 缓存整篇（超过上限后不再缓存）。
func (cur *cursor) add(d []esapi.Field, limit int) {
	row := make([]any, len(cur.cols))
	for i := range row {
		row[i] = driver.None
	}
	idx := cur.colIndex()
	for _, f := range d {
		if i, ok := idx[f.Key]; ok {
			if cur.hits {
				row[i] = docCell(f.Value, limit)
			} else {
				row[i] = tableCell(f.Value, limit)
			}
		}
	}
	if cur.hits {
		// _score、_routing 缺失时为 null / $none；_id、_index 一定是字符串
		if i, ok := idx["_score"]; ok && driver.IsNone(row[i]) {
			row[i] = nil
		}
	}
	cur.pending = append(cur.pending, row)
	size := 0
	for _, f := range d {
		size += len(f.Key) + len(f.Value)
	}
	if cur.docsB+size <= maxDocsCache {
		cur.docs = append(cur.docs, d)
		cur.docsB += size
	} else {
		cur.docs = append(cur.docs, nil)
	}
}

func (cur *cursor) colIndex() map[string]int {
	m := make(map[string]int, len(cur.cols))
	for i, c := range cur.cols {
		m[c] = i
	}
	return m
}

func newSearchCont(req *Request, got int, total int64, gte bool) *searchCont {
	body := map[string]json.RawMessage{}
	if len(req.Bodies) > 0 {
		if json.Unmarshal(req.Bodies[0], &body) != nil {
			return nil
		}
	}
	for _, k := range []string{"search_after", "pit", "aggs", "aggregations", "suggest", "collapse", "rescore"} {
		if _, ok := body[k]; ok {
			return nil
		}
	}
	from, size := 0, 10
	if v, ok := body["from"]; ok {
		if n, err := strconv.Atoi(string(v)); err == nil {
			from = n
		} else {
			return nil
		}
	}
	if v, ok := body["size"]; ok {
		if n, err := strconv.Atoi(string(v)); err == nil {
			size = n
		} else {
			return nil
		}
	}
	for _, p := range req.Query {
		switch p.Key {
		case "from", "size", "scroll", "search_after":
			return nil
		}
	}
	if size <= 0 {
		return nil
	}
	// 第一页就不满：没有更多
	return &searchCont{path: req.Path, query: req.Query, body: body, from: from, fetched: got, total: total, gte: gte, size: size, done: got < size}
}

// more 服务器上还有没取的命中（某一批不满即结束；总数是下限时只要没结束就认为还有）。
func (sc *searchCont) more() bool {
	if sc == nil || sc.done {
		return false
	}
	next := sc.from + sc.fetched
	if next >= maxWindow {
		return false
	}
	if sc.gte || sc.total < 0 {
		return true
	}
	return int64(next) < sc.total
}

// next 从待返回队列取 n 行。
func (s *session) next(n int) ([][]any, bool) {
	cur := s.cur
	if cur == nil {
		return nil, false
	}
	k := min(n, len(cur.pending))
	rows := cur.pending[:k]
	cur.pending = cur.pending[k:]
	cur.served += k
	return rows, len(cur.pending) > 0 || cur.search.more() || (cur.sql != nil && cur.sql.cursor != "")
}

// Fetch 续取：先取缓存的行，用完了再向服务器要下一批（搜索按 from，SQL 按游标）。
func (s *session) Fetch(ctx context.Context, n int) ([][]any, bool, error) {
	if !s.mu.TryLock() {
		return nil, false, driver.ErrBusy
	}
	defer s.mu.Unlock()
	s.touch()
	cur := s.cur
	if cur == nil {
		return nil, false, nil
	}
	if n <= 0 {
		n = 500
	}
	for len(cur.pending) < n {
		got, err := s.refill(ctx, n-len(cur.pending))
		if err != nil {
			return nil, false, err
		}
		if got == 0 {
			break
		}
	}
	rows, more := s.next(n)
	return rows, more, nil
}

// refill 向服务器要下一批，返回取到的行数。
func (s *session) refill(ctx context.Context, want int) (int, error) {
	cur := s.cur
	switch {
	case cur.search.more():
		sc := cur.search
		from := sc.from + sc.fetched
		size := min(max(want, sc.size), maxWindow-from)
		body := map[string]json.RawMessage{}
		for k, v := range sc.body {
			body[k] = v
		}
		body["from"] = json.RawMessage(strconv.Itoa(from))
		body["size"] = json.RawMessage(strconv.Itoa(size))
		raw, _ := json.Marshal(body)
		q := map[string][]string{}
		for _, p := range sc.query {
			q[p.Key] = append(q[p.Key], p.Value)
		}
		resp, err := s.send(ctx, &esapi.Request{Method: http.MethodPost, Path: sc.path, Query: q, Body: raw, Idempotent: true})
		if err != nil {
			return 0, err
		}
		if !resp.OK() {
			return 0, esapi.ParseError(resp.Status, resp.Body)
		}
		var out struct {
			Hits struct {
				Hits []json.RawMessage `json:"hits"`
			} `json:"hits"`
		}
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			return 0, err
		}
		for _, h := range out.Hits.Hits {
			d, _, err := flattenHit(h)
			if err != nil {
				return 0, err
			}
			cur.add(d, s.cellLimit)
		}
		sc.fetched += len(out.Hits.Hits)
		if len(out.Hits.Hits) < size {
			sc.done = true
		}
		return len(out.Hits.Hits), nil
	case cur.sql != nil && cur.sql.cursor != "":
		q := cur.sql
		var vals map[string][]string
		if !q.os {
			vals = map[string][]string{"format": {"json"}}
		}
		raw, _ := json.Marshal(map[string]any{"cursor": q.cursor})
		resp, err := s.send(ctx, &esapi.Request{Method: http.MethodPost, Path: q.path, Query: vals, Body: raw, Idempotent: true})
		if err != nil {
			return 0, err
		}
		if !resp.OK() {
			q.cursor = ""
			return 0, esapi.ParseError(resp.Status, resp.Body)
		}
		var out struct {
			Rows     [][]json.RawMessage `json:"rows"`
			DataRows [][]json.RawMessage `json:"datarows"`
			Cursor   string              `json:"cursor"`
		}
		if err := json.Unmarshal(resp.Body, &out); err != nil {
			return 0, err
		}
		rows := out.Rows
		if q.os {
			rows = out.DataRows
		}
		for _, r := range rows {
			cur.add(tableFields(cur.cols, r), s.cellLimit)
		}
		q.cursor = out.Cursor
		return len(rows), nil
	}
	return 0, nil
}

// ---------------- SQL / ES|QL / _cat ----------------

// sqlRows 把 SQL（ES 的 columns + rows、OpenSearch 的 schema + datarows）与 ES|QL（columns + values）的结果展开为表格行。
func (s *session) sqlRows(res *driver.Result, req *Request, kind string, body []byte, firstBatch int) (bool, error) {
	var out struct {
		Columns []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"columns"`
		Schema []struct {
			Name  string `json:"name"`
			Alias string `json:"alias"`
			Type  string `json:"type"`
		} `json:"schema"`
		Rows     [][]json.RawMessage `json:"rows"`
		Values   [][]json.RawMessage `json:"values"`
		DataRows [][]json.RawMessage `json:"datarows"`
		Cursor   string              `json:"cursor"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return false, nil
	}
	var cols []driver.Column
	var names []string
	for _, c := range out.Columns {
		cols = append(cols, driver.Column{Name: c.Name, Type: c.Type, Kind: sqlKind(c.Type)})
		names = append(names, c.Name)
	}
	for _, c := range out.Schema {
		n := c.Name
		if c.Alias != "" {
			n = c.Alias
		}
		cols = append(cols, driver.Column{Name: n, Type: c.Type, Kind: sqlKind(c.Type)})
		names = append(names, n)
	}
	if len(cols) == 0 {
		return false, nil
	}
	rows := out.Rows
	switch kind {
	case "esql":
		rows = out.Values
	case "ossql":
		rows = out.DataRows
	}
	cur := &cursor{cols: uniqueNames(names)}
	for i := range cols {
		cols[i].Name = cur.cols[i]
	}
	for _, r := range rows {
		cur.add(tableFields(cur.cols, r), s.cellLimit)
	}
	if out.Cursor != "" {
		path := []string{"_sql"}
		if kind == "ossql" {
			path = []string{"_plugins", "_sql"}
		}
		cur.sql = &sqlCont{path: path, cursor: out.Cursor, os: kind == "ossql", ncols: len(cols)}
	}
	s.cur = cur
	data, more := s.next(firstBatch)
	res.Kind, res.Columns, res.Rows, res.HasMore = driver.KindRows, cols, data, more
	return true, nil
}

// uniqueNames 重名的列加序号（结果里列名必须唯一，界面按列名定位）。
func uniqueNames(names []string) []string {
	out := make([]string, len(names))
	seen := map[string]int{}
	for i, n := range names {
		seen[n]++
		if seen[n] > 1 {
			out[i] = fmt.Sprintf("%s_%d", n, seen[n])
		} else {
			out[i] = n
		}
	}
	return out
}

func tableFields(cols []string, vals []json.RawMessage) []esapi.Field {
	out := make([]esapi.Field, 0, len(cols))
	for i, c := range cols {
		v := json.RawMessage("null")
		if i < len(vals) {
			v = vals[i]
		}
		out = append(out, esapi.Field{Key: c, Value: v})
	}
	return out
}

// catRows 把 _cat 的 JSON（对象数组）展开为表格行，列为第一行的键。
func (s *session) catRows(res *driver.Result, body []byte, firstBatch int) bool {
	var arr []json.RawMessage
	if json.Unmarshal(body, &arr) != nil {
		return false
	}
	var names []string
	seen := map[string]bool{}
	var objs [][]esapi.Field
	for _, a := range arr {
		fs, err := esapi.Object(a)
		if err != nil {
			return false
		}
		objs = append(objs, fs)
		for _, f := range fs {
			if !seen[f.Key] {
				seen[f.Key] = true
				names = append(names, f.Key)
			}
		}
	}
	cur := &cursor{cols: names}
	for _, o := range objs {
		cur.add(o, s.cellLimit)
	}
	s.cur = cur
	cols := make([]driver.Column, len(names))
	for i, n := range names {
		cols[i] = driver.Column{Name: n, Type: "string", Kind: "string"}
	}
	data, more := s.next(firstBatch)
	res.Kind, res.Columns, res.Rows, res.HasMore = driver.KindRows, cols, data, more
	if len(names) == 0 {
		res.Columns = []driver.Column{}
	}
	return true
}

// Document 实现 driver.DocumentSession：第 row 行的全部字段（文档结果含首批列以外的字段）。
func (s *session) Document(ctx context.Context, row int) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.cur
	if cur == nil || row < 0 || row >= len(cur.docs) || cur.docs[row] == nil {
		return nil, driver.ErrNotFound
	}
	out := map[string]any{}
	for _, f := range cur.docs[row] {
		if cur.hits {
			out[f.Key] = docCell(f.Value, 16<<20)
		} else {
			out[f.Key] = tableCell(f.Value, 16<<20)
		}
	}
	return out, nil
}

// Explain 实现 driver.Explainer：_search 加 profile 执行，_sql 用 _sql/translate。
func (s *session) Explain(ctx context.Context, stmt string) (string, *driver.Result, error) {
	if !s.mu.TryLock() {
		return "", nil, driver.ErrBusy
	}
	defer s.mu.Unlock()
	req, err := ParseRequest(stmt)
	if err != nil {
		return "", nil, err
	}
	info := classifyRequest(req)
	if info.Forbidden != "" {
		return "", nil, errors.New("出于安全原因，Lemi 不执行这条请求：" + info.Forbidden)
	}
	_, _, api := apiParts(req.Path)
	body := map[string]json.RawMessage{}
	if len(req.Bodies) > 0 && json.Unmarshal(req.Bodies[0], &body) != nil {
		return "", nil, errors.New("请求体必须是 JSON 对象")
	}
	var path []string
	var keep func([]byte) (any, error)
	switch {
	case len(api) == 1 && api[0] == "_search":
		body["profile"] = json.RawMessage("true")
		path = req.Path
		keep = func(b []byte) (any, error) {
			var v struct {
				Took    json.RawMessage                 `json:"took"`
				Hits    struct{ Total json.RawMessage } `json:"hits"`
				Profile json.RawMessage                 `json:"profile"`
			}
			if err := json.Unmarshal(b, &v); err != nil {
				return nil, err
			}
			return map[string]any{"took": v.Took, "total": v.Hits.Total, "profile": v.Profile}, nil
		}
	case len(api) == 1 && api[0] == "_sql":
		path = []string{"_sql", "translate"}
		keep = func(b []byte) (any, error) { return json.RawMessage(b), nil }
	default:
		return "", nil, errors.New("只能分析 _search 与 _sql 请求")
	}
	raw, _ := json.Marshal(body)
	resp, err := s.send(ctx, &esapi.Request{Method: http.MethodPost, Path: path, Query: req.Values(), Body: raw, Idempotent: true})
	if err != nil {
		return "", nil, err
	}
	if !resp.OK() {
		return "", nil, esapi.ParseError(resp.Status, resp.Body)
	}
	v, err := keep(resp.Body)
	if err != nil {
		return "", nil, err
	}
	plan, _ := json.Marshal(v)
	return "json", &driver.Result{Statement: stmt, Kind: driver.KindRows, Columns: []driver.Column{{Name: "plan", Kind: "json"}}, Rows: [][]any{{string(plan)}}}, nil
}

var (
	_ driver.QueryConn       = (*Conn)(nil)
	_ driver.QuerySession    = (*session)(nil)
	_ driver.DocumentSession = (*session)(nil)
	_ driver.Explainer       = (*session)(nil)
)
