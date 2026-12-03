package esapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Hit 是搜索命中的一篇文档。
type Hit struct {
	Index   string            `json:"_index"`
	ID      string            `json:"_id"`
	Routing string            `json:"_routing,omitempty"`
	Score   json.RawMessage   `json:"_score,omitempty"`
	Source  json.RawMessage   `json:"_source,omitempty"`
	Sort    []json.RawMessage `json:"sort,omitempty"`
}

// SearchResponse 是 _search 响应里驱动关心的部分。
type SearchResponse struct {
	PitID    string `json:"pit_id"`
	ScrollID string `json:"_scroll_id"`
	Hits     struct {
		Total *struct {
			Value    int64  `json:"value"`
			Relation string `json:"relation"`
		} `json:"total"`
		Hits []Hit `json:"hits"`
	} `json:"hits"`
}

// DefaultKeepAlive 是 PIT 与 scroll 的保活时间。
const DefaultKeepAlive = "5m"

// OpenPIT 在一个目标（索引、别名、数据流）上开 PIT：ES 用 _pit，OpenSearch 用 _search/point_in_time。
func OpenPIT(ctx context.Context, r Requester, target, keepAlive string) (string, error) {
	if keepAlive == "" {
		keepAlive = DefaultKeepAlive
	}
	var out struct {
		ID    string `json:"id"`
		PitID string `json:"pit_id"`
	}
	path := []string{target, "_pit"}
	if r.ESFlavor().OpenSearch() {
		path = []string{target, "_search", "point_in_time"}
	}
	if err := Call(ctx, r, http.MethodPost, path, Q("keep_alive", keepAlive), nil, &out); err != nil {
		return "", err
	}
	if out.PitID != "" {
		return out.PitID, nil
	}
	if out.ID == "" {
		return "", errors.New("服务器没有返回 PIT")
	}
	return out.ID, nil
}

// ClosePIT 关闭 PIT（忽略已经过期的错误）。即使 ctx 已经取消也会尝试关闭。
func ClosePIT(ctx context.Context, r Requester, id string) error {
	if id == "" {
		return nil
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	var err error
	if r.ESFlavor().OpenSearch() {
		err = Call(cctx, r, http.MethodDelete, []string{"_search", "point_in_time"}, nil, map[string]any{"pit_id": []string{id}}, nil)
	} else {
		err = Call(cctx, r, http.MethodDelete, []string{"_pit"}, nil, map[string]any{"id": id}, nil)
	}
	if IsStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// PITClause 搜索请求体里的 pit 子句。
func PITClause(id, keepAlive string) map[string]any {
	if keepAlive == "" {
		keepAlive = DefaultKeepAlive
	}
	return map[string]any{"id": id, "keep_alive": keepAlive}
}

// ShardDocSort 是 PIT 搜索的平局字段。
func ShardDocSort() map[string]any { return map[string]any{"_shard_doc": "asc"} }

// IsShardDocUnsupported 错误是否「服务器不认识 _shard_doc」（OpenSearch 的部分版本、ES 7.12 以前）。
func IsShardDocUnsupported(err error) bool {
	var e *Error
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		return false
	}
	s := e.Error()
	return strings.Contains(s, "_shard_doc")
}

// ScanOptions 是一致读取一个目标的全部文档的选项。
type ScanOptions struct {
	// Target 索引、别名或数据流的名称（一个路径段）。
	Target string
	// Query 查询子句（nil = 全部）。
	Query json.RawMessage
	// Batch 每批篇数，默认 1000。
	Batch int
	// KeepAlive PIT / scroll 保活时间，默认 5m。
	KeepAlive string
}

// Scan 一致地读完一个目标的全部文档，每批调用一次 fn：有 PIT 与 _shard_doc 时用 PIT + search_after，
// 否则（或服务器不认识 _shard_doc 且还没读出任何文档时）用 scroll。结束（含出错、取消）时关闭 PIT / scroll。
func Scan(ctx context.Context, r Requester, o ScanOptions, fn func([]Hit) error) error {
	if o.Batch <= 0 {
		o.Batch = 1000
	}
	if o.KeepAlive == "" {
		o.KeepAlive = DefaultKeepAlive
	}
	f := r.ESFlavor()
	if f.HasPIT() && f.HasShardDoc() {
		delivered, err := scanPIT(ctx, r, o, fn)
		if err == nil || delivered || !IsShardDocUnsupported(err) {
			return err
		}
	}
	return scanScroll(ctx, r, o, fn)
}

func scanPIT(ctx context.Context, r Requester, o ScanOptions, fn func([]Hit) error) (bool, error) {
	pit, err := OpenPIT(ctx, r, o.Target, o.KeepAlive)
	if err != nil {
		return false, err
	}
	defer func() { _ = ClosePIT(ctx, r, pit) }()
	var after []json.RawMessage
	delivered := false
	for {
		if err := ctx.Err(); err != nil {
			return delivered, err
		}
		body := map[string]any{"size": o.Batch, "sort": []any{ShardDocSort()}, "pit": PITClause(pit, o.KeepAlive), "track_total_hits": false}
		if len(o.Query) > 0 {
			body["query"] = o.Query
		}
		if after != nil {
			body["search_after"] = after
		}
		var resp SearchResponse
		if err := Call(ctx, r, http.MethodPost, []string{"_search"}, nil, body, &resp); err != nil {
			return delivered, err
		}
		if resp.PitID != "" {
			pit = resp.PitID
		}
		hits := resp.Hits.Hits
		if len(hits) == 0 {
			return delivered, nil
		}
		delivered = true
		if err := fn(hits); err != nil {
			return true, err
		}
		after = hits[len(hits)-1].Sort
		if len(after) == 0 {
			return true, errors.New("服务器没有返回排序值，无法继续读取")
		}
		if len(hits) < o.Batch {
			return true, nil
		}
	}
}

func scanScroll(ctx context.Context, r Requester, o ScanOptions, fn func([]Hit) error) error {
	body := map[string]any{"size": o.Batch, "sort": []any{"_doc"}}
	if len(o.Query) > 0 {
		body["query"] = o.Query
	}
	var resp SearchResponse
	if err := Call(ctx, r, http.MethodPost, []string{o.Target, "_search"}, Q("scroll", o.KeepAlive), body, &resp); err != nil {
		return err
	}
	sid := resp.ScrollID
	defer func() {
		if sid == "" {
			return
		}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = Call(cctx, r, http.MethodDelete, []string{"_search", "scroll"}, nil, map[string]any{"scroll_id": []string{sid}}, nil)
	}()
	for {
		if len(resp.Hits.Hits) == 0 {
			return nil
		}
		if err := fn(resp.Hits.Hits); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		next := SearchResponse{}
		if err := Call(ctx, r, http.MethodPost, []string{"_search", "scroll"}, nil, map[string]any{"scroll": o.KeepAlive, "scroll_id": sid}, &next); err != nil {
			return err
		}
		if next.ScrollID != "" {
			sid = next.ScrollID
		}
		resp = next
	}
}
