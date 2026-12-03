package elasticsearch

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 表格浏览与编辑（docs/drivers/elasticsearch.md §6）。

const (
	bulkMaxDocs  = 1000
	bulkMaxBytes = 10 << 20
)

// dataTarget 表格的目标（索引、别名、数据流、索引模式）；模板没有文档。
func dataTarget(table string) (string, error) {
	t := strings.TrimSpace(table)
	if t == "" {
		return "", errors.New("请指定索引")
	}
	if isTemplateRef(t) {
		return "", errors.New("模板没有文档")
	}
	return t, nil
}

// parseWhere 解析筛选条件：空 = 全部；以 { 开头为 Query DSL（只有一个键 query 时取它的值）；其余为 query_string。
func parseWhere(w string) (json.RawMessage, error) {
	w = strings.TrimSpace(w)
	if w == "" {
		return nil, nil
	}
	if strings.HasPrefix(w, "{") {
		fs, err := esapi.Object([]byte(w))
		if err != nil {
			return nil, fmt.Errorf("查询条件不是合法的 JSON 对象：%v", err)
		}
		if len(fs) == 1 && fs[0].Key == "query" {
			if esapi.Kind(fs[0].Value) != "object" {
				return nil, errors.New("query 必须是 JSON 对象")
			}
			return esapi.Compact(fs[0].Value)
		}
		return esapi.Compact([]byte(w))
	}
	return esapi.Marshal(map[string]any{"query_string": map[string]any{"query": w}})
}

// parseOrder 解析排序：以 [ 或 { 开头为 ES 的 sort JSON；其余为逗号分隔的「字段[:asc|desc]」（也接受「字段 desc」）。
func parseOrder(o string) ([]json.RawMessage, error) {
	o = strings.TrimSpace(o)
	if o == "" {
		return nil, nil
	}
	if strings.HasPrefix(o, "[") {
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(o), &arr); err != nil {
			return nil, fmt.Errorf("排序不是合法的 JSON 数组：%v", err)
		}
		return arr, nil
	}
	if strings.HasPrefix(o, "{") {
		if !json.Valid([]byte(o)) {
			return nil, errors.New("排序不是合法的 JSON")
		}
		c, _ := esapi.Compact([]byte(o))
		return []json.RawMessage{c}, nil
	}
	var out []json.RawMessage
	for _, part := range strings.Split(o, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		field, dir := part, "asc"
		if f, d, ok := strings.Cut(part, " "); ok {
			field, dir = strings.TrimSpace(f), strings.TrimSpace(d)
		} else if i := strings.LastIndex(part, ":"); i > 0 {
			if d := strings.ToLower(part[i+1:]); d == "asc" || d == "desc" {
				field, dir = part[:i], d
			}
		}
		dir = strings.ToLower(dir)
		if dir != "asc" && dir != "desc" {
			return nil, fmt.Errorf("排序方向只能是 asc 或 desc：%s", part)
		}
		if field == "" {
			return nil, fmt.Errorf("排序缺少字段：%s", part)
		}
		out = append(out, esapi.MustMarshal(map[string]any{field: map[string]any{"order": dir}}))
	}
	return out, nil
}

// browseCursor 是表格翻页的续取标记（Base64 的 JSON）：偏移游标 o，或 PIT 游标 p + a（search_after）+ n（之前已读的条数）。
type browseCursor struct {
	O int               `json:"o,omitempty"`
	P string            `json:"p,omitempty"`
	A []json.RawMessage `json:"a,omitempty"`
	N int               `json:"n,omitempty"`
}

func (b browseCursor) encode() string {
	raw, _ := json.Marshal(b)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(s string) (browseCursor, error) {
	var b browseCursor
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(raw, &b) != nil {
		return b, errors.New("翻页标记不正确，请从第一页重新查询")
	}
	return b, nil
}

// hitsOf 取 _search 响应里的命中原文与总数。
func hitsOf(body []byte) (hits []json.RawMessage, total int64, gte bool, pit string, err error) {
	var v struct {
		PitID string `json:"pit_id"`
		Hits  struct {
			Total *struct {
				Value    int64  `json:"value"`
				Relation string `json:"relation"`
			} `json:"total"`
			Hits []json.RawMessage `json:"hits"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, 0, false, "", err
	}
	total = -1
	if v.Hits.Total != nil {
		total, gte = v.Hits.Total.Value, v.Hits.Total.Relation == "gte"
	}
	return v.Hits.Hits, total, gte, v.PitID, nil
}

// pageOf 把一页命中编码成表格：列为 _id、_index、（有路由时）_routing 与本页 _source 顶层字段的并集。
func (c *Conn) pageOf(table string, hits []json.RawMessage, limit int) (*driver.Result, []json.RawMessage, error) {
	var docs [][]esapi.Field
	routing := false
	var lastSort []json.RawMessage
	for _, h := range hits {
		d, r, err := flattenHit(h)
		if err != nil {
			return nil, nil, err
		}
		routing = routing || r
		// 表格不显示 _score
		kept := d[:0:0]
		for _, f := range d {
			if f.Key != "_score" {
				kept = append(kept, f)
			}
		}
		docs = append(docs, kept)
		var s struct {
			Sort []json.RawMessage `json:"sort"`
		}
		_ = json.Unmarshal(h, &s)
		lastSort = s.Sort
	}
	cols := []string{"_id", "_index"}
	if routing {
		cols = append(cols, "_routing")
	}
	seen := map[string]bool{"_id": true, "_index": true, "_routing": true}
	for _, d := range docs {
		for _, f := range d {
			if !seen[f.Key] {
				seen[f.Key] = true
				cols = append(cols, f.Key)
			}
		}
	}
	cur := &cursor{hits: true, cols: cols}
	for _, d := range docs {
		cur.add(d, limit)
	}
	res := &driver.Result{Kind: driver.KindRows, Model: driver.ModelDocument, Columns: docColumns(cols, table), Rows: cur.pending}
	if res.Rows == nil {
		res.Rows = [][]any{}
	}
	res.Editable = &driver.Editable{OK: !c.readOnly, Database: DB, Table: table, Key: editKey(routing, false)}
	if c.readOnly {
		res.Editable.Reason = "只读连接"
	}
	return res, lastSort, nil
}

// BrowseData 实现 driver.DataBrowser：from / size 翻页；命中超过 1 万篇时从第一页起改用 PIT + search_after。
func (c *Conn) BrowseData(ctx context.Context, q driver.DataRequest) (*driver.DataPage, error) {
	target, err := dataTarget(q.Table)
	if err != nil {
		return nil, err
	}
	query, err := parseWhere(q.Where)
	if err != nil {
		return nil, err
	}
	sorts, err := parseOrder(q.OrderBy)
	if err != nil {
		return nil, err
	}
	limit := q.Limit
	if limit <= 0 {
		limit = 500
	}
	if limit > maxWindow {
		limit = maxWindow
	}
	var cur browseCursor
	if q.Cursor != "" {
		if cur, err = decodeCursor(q.Cursor); err != nil {
			return nil, err
		}
	}
	if cur.P != "" {
		return c.browsePIT(ctx, q, target, query, sorts, limit, cur)
	}
	from := q.Offset
	if q.Cursor != "" {
		from = cur.O
	}
	if from >= maxWindow {
		return nil, errors.New("表格最多直接翻到第 1 万篇；更多的数据请从第一页开始逐页往后翻（会自动改用 PIT），或者导出")
	}
	size := min(limit, maxWindow-from)
	body := map[string]any{"from": from, "size": size, "track_total_hits": maxWindow + 1}
	if query != nil {
		body["query"] = query
	}
	if sorts != nil {
		body["sort"] = sorts
	}
	var raw json.RawMessage
	if err := c.callPath(ctx, http.MethodPost, []string{target, "_search"}, nil, body, &raw); err != nil {
		return nil, err
	}
	hits, total, gte, _, err := hitsOf(raw)
	if err != nil {
		return nil, err
	}
	large := gte || total > maxWindow
	if large && from == 0 && q.Cursor == "" && c.flavor.HasPIT() {
		pit, err := esapi.OpenPIT(ctx, c, target, esapi.DefaultKeepAlive)
		if err == nil {
			page, err := c.browsePIT(ctx, q, target, query, sorts, limit, browseCursor{P: pit})
			if err == nil || !esapi.IsShardDocUnsupported(err) {
				return page, err
			}
			_ = esapi.ClosePIT(ctx, c, pit)
		}
	}
	res, _, err := c.pageOf(q.Table, hits, q.CellLimit)
	if err != nil {
		return nil, err
	}
	end := from + len(hits)
	res.HasMore = len(hits) > 0 && (int64(end) < total || gte) && end < maxWindow
	if res.HasMore {
		res.Cursor = browseCursor{O: end}.encode()
	}
	return &driver.DataPage{Result: res}, nil
}

// browsePIT 用 PIT + search_after 读一页；最后一页读完关闭 PIT。
func (c *Conn) browsePIT(ctx context.Context, q driver.DataRequest, target string, query json.RawMessage, sorts []json.RawMessage, limit int, cur browseCursor) (*driver.DataPage, error) {
	all := append([]json.RawMessage(nil), sorts...)
	for _, s := range c.flavor.Tiebreak() {
		all = append(all, esapi.MustMarshal(s))
	}
	body := map[string]any{"size": limit, "sort": all, "pit": esapi.PITClause(cur.P, esapi.DefaultKeepAlive), "track_total_hits": false}
	if query != nil {
		body["query"] = query
	}
	if cur.A != nil {
		body["search_after"] = cur.A
	}
	var raw json.RawMessage
	if err := c.callPath(ctx, http.MethodPost, []string{"_search"}, nil, body, &raw); err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) || esapi.IsType(err, "search_context_missing_exception") || strings.Contains(err.Error(), "No search context found") {
			return nil, errors.New("翻页标记已过期（超过 5 分钟没有翻页），请从第一页重新查询")
		}
		return nil, err
	}
	hits, _, _, pit, err := hitsOf(raw)
	if err != nil {
		return nil, err
	}
	if pit == "" {
		pit = cur.P
	}
	res, last, err := c.pageOf(q.Table, hits, q.CellLimit)
	if err != nil {
		return nil, err
	}
	if len(hits) < limit || len(last) == 0 {
		// 最后一页：不立即关闭 PIT（用户还可能往回翻，前几页的游标用的是同一个 PIT），由服务器在保活到期后回收
		return &driver.DataPage{Result: res}, nil
	}
	res.HasMore = true
	res.Cursor = browseCursor{P: pit, A: last, N: cur.N + len(hits)}.encode()
	return &driver.DataPage{Result: res}, nil
}

// CountData 实现 driver.DataBrowser。
func (c *Conn) CountData(ctx context.Context, q driver.DataRequest) (int64, error) {
	target, err := dataTarget(q.Table)
	if err != nil {
		return 0, err
	}
	query, err := parseWhere(q.Where)
	if err != nil {
		return 0, err
	}
	var body any
	if query != nil {
		body = map[string]any{"query": query}
	}
	var out struct {
		Count json.Number `json:"count"`
	}
	if err := c.callPath(ctx, http.MethodPost, []string{target, "_count"}, nil, body, &out); err != nil {
		return 0, err
	}
	return out.Count.Int64()
}

// ---------------- 编辑 ----------------

// docKey 一处修改定位的文档：_id、_index（没有时用表格的目标）、_routing。
type docKey struct{ id, index, routing string }

func keyOf(key map[string]any, table string) (docKey, error) {
	var k docKey
	var err error
	if k.id, err = keyString(key, "_id"); err != nil {
		return k, err
	}
	if k.id == "" {
		return k, errors.New("缺少 _id")
	}
	if k.index, err = keyString(key, "_index"); err != nil {
		return k, err
	}
	if k.index == "" {
		k.index = table
	}
	if k.routing, err = keyString(key, "_routing"); err != nil {
		return k, err
	}
	return k, nil
}

func (k docKey) query(extra ...string) url.Values {
	q := url.Values{}
	if k.routing != "" {
		q.Set("routing", k.routing)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		q.Set(extra[i], extra[i+1])
	}
	return q
}

// fieldName 列名 → _source 里的字段名（_source.<名> 是与元数据重名的字段）。
func fieldName(col string) string {
	if strings.HasPrefix(col, "_source.") && metaCols[strings.TrimPrefix(col, "_source.")] {
		return strings.TrimPrefix(col, "_source.")
	}
	return col
}

// seqPlaceholder 预览里乐观并发参数的占位（真正执行时才读当前文档取 _seq_no / _primary_term）。
const seqPlaceholder = "<读取时>"

// previewText 预览文本里把被 URL 编码的占位还原成原文，界面直接显示（真正的请求不经过这里）。
func previewText(s string) string {
	return strings.ReplaceAll(s, url.QueryEscape(seqPlaceholder), seqPlaceholder)
}

func stmtText(method string, path []string, q url.Values, body []byte) string {
	s := method + " " + PathText(path, q)
	if body != nil {
		s += "\n" + string(body)
	}
	return s
}

// getDoc 实时读一篇文档。
type gotDoc struct {
	Index   string          `json:"_index"`
	ID      string          `json:"_id"`
	Found   bool            `json:"found"`
	SeqNo   json.Number     `json:"_seq_no"`
	Term    json.Number     `json:"_primary_term"`
	Routing string          `json:"_routing"`
	Source  json.RawMessage `json:"_source"`
}

func (c *Conn) getDoc(ctx context.Context, k docKey) (*gotDoc, error) {
	resp, err := c.request(ctx, &esapi.Request{Method: http.MethodGet, Path: []string{k.index, "_doc", k.id}, Query: k.query(), Idempotent: true})
	if err != nil {
		return nil, err
	}
	if resp.Status == http.StatusNotFound && !hasErrorKey(resp.Body) {
		return &gotDoc{}, nil
	}
	if !resp.OK() {
		return nil, esapi.ParseError(resp.Status, resp.Body)
	}
	var d gotDoc
	if err := esapi.Decode(resp.Body, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

// ApplyData 实现 driver.DataEditor（不在同一事务里：逐条执行，连续的新增合并成 _bulk）。
func (c *Conn) ApplyData(ctx context.Context, req driver.DataApply) (*driver.DataApplyResult, error) {
	if c.readOnly && !req.DryRun {
		return nil, driver.ErrReadOnly
	}
	res := &driver.DataApplyResult{FailedAt: -1, Statements: []string{}}
	fail := func(i int, err error) (*driver.DataApplyResult, error) {
		res.FailedAt, res.Error = i, err.Error()
		if res.Applied > i {
			res.Applied = i
		}
		return res, nil
	}
	conflict := func(i int) error {
		return fmt.Errorf("第 %d 处修改没有生效：该行已被别人修改或删除，请刷新后重试", i+1)
	}
	for i := 0; i < len(req.Changes); {
		ch := req.Changes[i]
		switch ch.Op {
		case "insert":
			j := i
			var batch []insertDoc
			size := 0
			for j < len(req.Changes) && req.Changes[j].Op == "insert" && len(batch) < bulkMaxDocs && (size < bulkMaxBytes || len(batch) == 0) {
				d, err := buildInsert(req.Table, req.Changes[j].Values)
				if err != nil {
					for _, x := range batch {
						res.Statements = append(res.Statements, x.text())
					}
					return fail(j, err)
				}
				batch = append(batch, d)
				size += len(d.source)
				j++
			}
			for _, d := range batch {
				res.Statements = append(res.Statements, d.text())
			}
			if req.DryRun {
				i = j
				continue
			}
			keys, failAt, err := c.bulkInsert(ctx, batch)
			if err != nil {
				res.Applied = i + failAt
				return fail(i+failAt, err)
			}
			res.InsertedKeys = append(res.InsertedKeys, keys...)
			res.Applied += len(batch)
			i = j
		case "update":
			text, err := c.update(ctx, req.Table, ch, req.DryRun)
			if text != "" {
				res.Statements = append(res.Statements, text)
			}
			if errors.Is(err, errConflict) {
				return fail(i, conflict(i))
			}
			if err != nil {
				return fail(i, err)
			}
			if !req.DryRun {
				res.Applied++
			}
			i++
		case "delete":
			k, err := keyOf(ch.Key, req.Table)
			if err != nil {
				return fail(i, err)
			}
			path := []string{k.index, "_doc", k.id}
			q := k.query("refresh", "wait_for")
			res.Statements = append(res.Statements, stmtText(http.MethodDelete, path, q, nil))
			if req.DryRun {
				i++
				continue
			}
			resp, err := c.request(ctx, &esapi.Request{Method: http.MethodDelete, Path: path, Query: q})
			if err != nil {
				return fail(i, err)
			}
			if resp.Status == http.StatusNotFound {
				return fail(i, conflict(i))
			}
			if !resp.OK() {
				return fail(i, esapi.ParseError(resp.Status, resp.Body))
			}
			res.Applied++
			i++
		default:
			return fail(i, fmt.Errorf("不支持的修改类型 %q", ch.Op))
		}
	}
	if req.DryRun {
		res.InsertedKeys = nil
	}
	return res, nil
}

var errConflict = errors.New("conflict")

type insertDoc struct {
	index, id, routing string
	source             []byte
}

func (d insertDoc) text() string {
	q := url.Values{"refresh": {"wait_for"}}
	if d.routing != "" {
		q.Set("routing", d.routing)
	}
	if d.id != "" {
		return stmtText(http.MethodPut, []string{d.index, "_create", d.id}, q, d.source)
	}
	return stmtText(http.MethodPost, []string{d.index, "_doc"}, q, d.source)
}

// buildInsert 把新增的一行变成文档：_id 为文档 ID、_index 为目标索引（没有时用表格的目标）、_routing 为路由，_score 忽略。
func buildInsert(table string, values map[string]any) (insertDoc, error) {
	d := insertDoc{index: table}
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var fields []esapi.Field
	for _, k := range keys {
		v := values[k]
		switch k {
		case "_id", "_index", "_routing":
			s, err := keyString(values, k)
			if err != nil {
				return d, err
			}
			switch k {
			case "_id":
				d.id = s
			case "_index":
				if s != "" {
					d.index = s
				}
			case "_routing":
				d.routing = s
			}
			continue
		case "_score":
			continue
		}
		raw, unset, err := wireJSON(v)
		if err != nil {
			return d, fmt.Errorf("字段 %s：%w", k, err)
		}
		if unset {
			continue
		}
		fields = append(fields, esapi.Field{Key: fieldName(k), Value: raw})
	}
	if d.index == "" || strings.ContainsAny(d.index, "*,") {
		return d, errors.New("请在 _index 里写明新文档放进哪个索引（当前表格对应多个索引）")
	}
	d.source = fieldsJSON(fields)
	return d, nil
}

// fieldsJSON 把有序字段写成 JSON 对象。
func fieldsJSON(fs []esapi.Field) []byte {
	var b strings.Builder
	b.WriteByte('{')
	for i, f := range fs {
		if i > 0 {
			b.WriteByte(',')
		}
		k, _ := esapi.Marshal(f.Key)
		b.Write(k)
		b.WriteByte(':')
		b.Write(f.Value)
	}
	b.WriteByte('}')
	return []byte(b.String())
}

// bulkInsert 用 _bulk 的 create 写入一批新文档；某一篇失败时删掉排在它后面、已经成功的文档，返回失败的位置（批内）。
func (c *Conn) bulkInsert(ctx context.Context, batch []insertDoc) ([]any, int, error) {
	var b strings.Builder
	for _, d := range batch {
		meta := map[string]any{"_index": d.index}
		if d.id != "" {
			meta["_id"] = d.id
		}
		if d.routing != "" {
			meta["routing"] = d.routing
		}
		b.Write(esapi.MustMarshal(map[string]any{"create": meta}))
		b.WriteByte('\n')
		b.Write(d.source)
		b.WriteByte('\n')
	}
	resp, err := c.request(ctx, &esapi.Request{Method: http.MethodPost, Path: []string{"_bulk"}, Query: url.Values{"refresh": {"wait_for"}}, Body: []byte(b.String()), NDJSON: true})
	if err != nil {
		return nil, 0, err
	}
	if !resp.OK() {
		return nil, 0, esapi.ParseError(resp.Status, resp.Body)
	}
	items, err := bulkItems(resp.Body)
	if err != nil {
		return nil, 0, err
	}
	if len(items) != len(batch) {
		return nil, 0, fmt.Errorf("_bulk 返回了 %d 条结果，应为 %d 条", len(items), len(batch))
	}
	var keys []any
	failAt := -1
	for i, it := range items {
		if it.Status >= 300 {
			if failAt < 0 {
				failAt = i
			}
			continue
		}
		if failAt < 0 {
			keys = append(keys, it.ID)
		}
	}
	if failAt < 0 {
		return keys, 0, nil
	}
	itemErr := items[failAt].err()
	// 回滚：失败那篇后面已经写进去的文档删掉，让「前 applied 条成功、其余没有执行」成立
	var del strings.Builder
	n := 0
	for _, it := range items[failAt+1:] {
		if it.Status < 300 {
			meta := map[string]any{"_index": it.Index, "_id": it.ID}
			if r := batch[it.pos].routing; r != "" {
				meta["routing"] = r
			}
			del.Write(esapi.MustMarshal(map[string]any{"delete": meta}))
			del.WriteByte('\n')
			n++
		}
	}
	if n > 0 {
		r2, err := c.request(context.WithoutCancel(ctx), &esapi.Request{Method: http.MethodPost, Path: []string{"_bulk"}, Query: url.Values{"refresh": {"wait_for"}}, Body: []byte(del.String()), NDJSON: true})
		if err != nil {
			itemErr = fmt.Errorf("%v（撤销后面已写入的 %d 篇时出错：%v）", itemErr, n, err)
		} else if !r2.OK() {
			itemErr = fmt.Errorf("%v（撤销后面已写入的 %d 篇时出错：%v）", itemErr, n, esapi.ParseError(r2.Status, r2.Body))
		}
	}
	return keys, failAt, itemErr
}

type bulkItem struct {
	pos    int
	Index  string          `json:"_index"`
	ID     string          `json:"_id"`
	Status int             `json:"status"`
	Error  json.RawMessage `json:"error"`
}

func (b bulkItem) err() error {
	if len(b.Error) == 0 {
		return fmt.Errorf("[%d] 写入失败", b.Status)
	}
	e := esapi.ParseError(b.Status, []byte(`{"error":`+string(b.Error)+`}`))
	return e
}

func bulkItems(body []byte) ([]bulkItem, error) {
	var v struct {
		Items []map[string]bulkItem `json:"items"`
	}
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, err
	}
	out := make([]bulkItem, 0, len(v.Items))
	for i, m := range v.Items {
		for _, it := range m {
			it.pos = i
			out = append(out, it)
		}
	}
	return out, nil
}

// update 修改一篇文档（docs/drivers/elasticsearch.md §6）：实时读当前文档、按 old 比较、按读到的 _seq_no / _primary_term 写入。
// 新值都是标量或数组且没有删字段时用 _update 的部分文档，否则写入合并后的整篇文档。返回命令文本。
func (c *Conn) update(ctx context.Context, table string, ch driver.DataChange, dryRun bool) (string, error) {
	k, err := keyOf(ch.Key, table)
	if err != nil {
		return "", err
	}
	set := map[string]json.RawMessage{}
	var setKeys, unsets []string
	partial := true
	keys := make([]string, 0, len(ch.Set))
	for col := range ch.Set {
		keys = append(keys, col)
	}
	sort.Strings(keys)
	for _, col := range keys {
		if metaCols[col] {
			return "", fmt.Errorf("不能修改 %s", col)
		}
		f := fieldName(col)
		raw, unset, err := wireJSON(ch.Set[col])
		if err != nil {
			return "", fmt.Errorf("字段 %s：%w", col, err)
		}
		if unset {
			unsets = append(unsets, f)
			partial = false
			continue
		}
		if esapi.Kind(raw) == "object" {
			partial = false
		}
		set[f] = raw
		setKeys = append(setKeys, f)
	}
	if len(set) == 0 && len(unsets) == 0 {
		return "", nil
	}
	if dryRun {
		q := k.query("if_seq_no", seqPlaceholder, "if_primary_term", seqPlaceholder, "refresh", "wait_for")
		if partial {
			return previewText(stmtText(http.MethodPost, []string{k.index, "_update", k.id}, q, partialDoc(setKeys, set))), nil
		}
		desc := "<读取当前文档后"
		if len(setKeys) > 0 {
			desc += "替换字段 " + strings.Join(setKeys, "、")
		}
		if len(unsets) > 0 {
			if len(setKeys) > 0 {
				desc += "，"
			}
			desc += "删除字段 " + strings.Join(unsets, "、")
		}
		return previewText(stmtText(http.MethodPut, []string{k.index, "_doc", k.id}, q, []byte(desc+">"))), nil
	}
	cur, err := c.getDoc(ctx, k)
	if err != nil {
		return "", err
	}
	if !cur.Found {
		return stmtText(http.MethodGet, []string{k.index, "_doc", k.id}, k.query(), nil), errConflict
	}
	fields, err := esapi.Object(cur.Source)
	if err != nil {
		return "", errors.New("这篇文档没有 _source，不能在表格里修改")
	}
	find := func(name string) (json.RawMessage, bool) {
		for _, f := range fields {
			if f.Key == name {
				return f.Value, true
			}
		}
		return nil, false
	}
	for col, old := range ch.Old {
		if metaCols[col] {
			continue
		}
		v, has := find(fieldName(col))
		if !sameValue(v, has, old) {
			return stmtText(http.MethodGet, []string{k.index, "_doc", k.id}, k.query(), nil), errConflict
		}
	}
	index := cur.Index
	if index == "" {
		index = k.index
	}
	q := k.query("if_seq_no", cur.SeqNo.String(), "if_primary_term", cur.Term.String(), "refresh", "wait_for")
	var method string
	var path []string
	var body []byte
	if partial {
		method, path, body = http.MethodPost, []string{index, "_update", k.id}, partialDoc(setKeys, set)
	} else {
		var out []esapi.Field
		drop := map[string]bool{}
		for _, u := range unsets {
			drop[u] = true
		}
		done := map[string]bool{}
		for _, f := range fields {
			if drop[f.Key] {
				continue
			}
			if v, ok := set[f.Key]; ok {
				f.Value = v
				done[f.Key] = true
			}
			out = append(out, f)
		}
		for _, k := range setKeys {
			if !done[k] {
				out = append(out, esapi.Field{Key: k, Value: set[k]})
			}
		}
		method, path, body = http.MethodPut, []string{index, "_doc", k.id}, fieldsJSON(out)
	}
	text := stmtText(method, path, q, body)
	resp, err := c.request(ctx, &esapi.Request{Method: method, Path: path, Query: q, Body: body})
	if err != nil {
		return text, err
	}
	if resp.Status == http.StatusConflict || resp.Status == http.StatusNotFound {
		return text, errConflict
	}
	if !resp.OK() {
		return text, esapi.ParseError(resp.Status, resp.Body)
	}
	return text, nil
}

func partialDoc(keys []string, set map[string]json.RawMessage) []byte {
	fs := make([]esapi.Field, len(keys))
	for i, k := range keys {
		fs[i] = esapi.Field{Key: k, Value: set[k]}
	}
	return []byte(`{"doc":` + string(fieldsJSON(fs)) + `}`)
}

// ReadCell 实现 driver.CellReader：按键实时读文档取字段；列名 _source 返回整篇 _source（文档编辑器用）。
func (c *Conn) ReadCell(ctx context.Context, req driver.CellRequest) (any, driver.Column, error) {
	col := driver.Column{Name: req.Column, Kind: "other", Origin: req.Column, Table: req.Table, Database: DB}
	if _, err := dataTarget(req.Table); err != nil {
		return nil, col, err
	}
	k, err := keyOf(req.Key, req.Table)
	if err != nil {
		return nil, col, err
	}
	d, err := c.getDoc(ctx, k)
	if err != nil {
		return nil, col, err
	}
	if !d.Found {
		return nil, col, driver.ErrNotFound
	}
	switch req.Column {
	case "_id":
		return d.ID, col, nil
	case "_index":
		return d.Index, col, nil
	case "_routing":
		if d.Routing == "" {
			return driver.None, col, nil
		}
		return d.Routing, col, nil
	case "_source":
		col.Kind = "json"
		if d.Source == nil {
			return driver.None, col, nil
		}
		return driver.EncodeJSON(d.Source, req.Limit), col, nil
	}
	fs, err := esapi.Object(d.Source)
	if err != nil {
		return driver.None, col, nil
	}
	name := fieldName(req.Column)
	for _, f := range fs {
		if f.Key == name {
			return docCell(f.Value, req.Limit), col, nil
		}
	}
	return driver.None, col, nil
}

// itoa 是 strconv.Itoa 的简写（拼查询参数用）。
func itoa(n int) string { return strconv.Itoa(n) }

var (
	_ driver.DataBrowser = (*Conn)(nil)
	_ driver.DataEditor  = (*Conn)(nil)
	_ driver.CellReader  = (*Conn)(nil)
)
