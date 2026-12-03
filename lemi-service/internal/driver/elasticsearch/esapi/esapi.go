// Package esapi 是 Elasticsearch / OpenSearch 驱动与自研导出器（internal/datadump/elasticsearch）共用的底层：
// 请求接口、服务器版本差异、错误解析、有序 JSON、规范化哈希、PIT / scroll 一致读取。
//
// 驱动包的 Conn 实现 Requester；导出器拿到 driver.Conn 后断言成 Requester 使用，不依赖驱动包本身（驱动包导入导出器注册备份方式，
// 反过来导入会成环）。
package esapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Request 是发给服务器的一个请求。Path 是相对路径的各段（未编码），由客户端编码后拼在连接的基地址后面。
type Request struct {
	Method string
	// Path 路径分段（未编码），例如 ["books", "_doc", "1"]。
	Path  []string
	Query url.Values
	// Body 请求体（JSON 或 NDJSON）；nil 表示没有。
	Body []byte
	// NDJSON 请求体是每行一个 JSON（_bulk、_msearch）。
	NDJSON bool
	// Idempotent 可以安全重试（只读请求）：请求发出后的网络错误与 502/503/504 会换下一个地址重试。
	Idempotent bool
	// Opaque 请求头 X-Opaque-Id（任务列表里看得到，取消时按它找任务）。
	Opaque string
	// NoAccept 不加 Accept 头（控制台透传：_cat 按服务器默认返回文本）。
	NoAccept bool
}

// Response 是服务器的响应。
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// OK 状态码是否 2xx。
func (r *Response) OK() bool { return r.Status >= 200 && r.Status < 300 }

// JSON 响应是否 JSON。
func (r *Response) JSON() bool {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "json") {
		return true
	}
	b := strings.TrimSpace(string(r.Body[:min(len(r.Body), 8)]))
	return ct == "" && (strings.HasPrefix(b, "{") || strings.HasPrefix(b, "["))
}

// Requester 由驱动的连接实现：发一个请求（经连接的拨号器、认证、多地址故障切换）。
type Requester interface {
	ESRequest(ctx context.Context, r *Request) (*Response, error)
	// ESFlavor 服务器的发行版与版本。
	ESFlavor() Flavor
}

// 发行版。
const (
	Elasticsearch = "elasticsearch"
	OpenSearch    = "opensearch"
)

// Flavor 是服务器的发行版与版本号。
type Flavor struct {
	Distribution string // elasticsearch | opensearch
	Major        int
	Minor        int
	Patch        int
	Number       string
}

// ParseVersion 解析 8.17.4、2.11.0-SNAPSHOT 这类版本号。
func ParseVersion(dist, number string) Flavor {
	f := Flavor{Distribution: dist, Number: number}
	if f.Distribution == "" {
		f.Distribution = Elasticsearch
	}
	core, _, _ := strings.Cut(number, "-")
	parts := strings.Split(core, ".")
	nums := []*int{&f.Major, &f.Minor, &f.Patch}
	for i := 0; i < len(parts) && i < 3; i++ {
		*nums[i], _ = strconv.Atoi(parts[i])
	}
	return f
}

// OpenSearch 是否 OpenSearch。
func (f Flavor) OpenSearch() bool { return f.Distribution == OpenSearch }

// AtLeast 版本是否不低于 major.minor。
func (f Flavor) AtLeast(major, minor int) bool {
	return f.Major > major || (f.Major == major && f.Minor >= minor)
}

// HasPIT 是否有 PIT（ES 7.10+，OpenSearch 2.4+）。
func (f Flavor) HasPIT() bool {
	if f.OpenSearch() {
		return f.AtLeast(2, 4)
	}
	return f.AtLeast(7, 10)
}

// HasShardDoc PIT 是否支持 _shard_doc 平局字段（ES 7.12+；OpenSearch 2.x 不支持，实测 2.19 报 No mapping found for [_shard_doc]）。
func (f Flavor) HasShardDoc() bool {
	if f.OpenSearch() {
		return false
	}
	return f.AtLeast(7, 12)
}

// Tiebreak PIT + search_after 翻页时追加在排序最后的平局字段：ES 用 _shard_doc；OpenSearch 没有它，用 _index + _id
// （同一索引里 _id 唯一；按 _id 排序要加载 _id 的 fielddata，超大索引可能触发熔断）。
func (f Flavor) Tiebreak() []any {
	if f.HasShardDoc() {
		return []any{ShardDocSort()}
	}
	return []any{map[string]any{"_index": "asc"}, map[string]any{"_id": "asc"}}
}

// DataStreamQuery GET _data_stream 的查询参数：OpenSearch 不认 expand_wildcards。
func (f Flavor) DataStreamQuery(expand string) map[string]string {
	if f.OpenSearch() || expand == "" {
		return nil
	}
	return map[string]string{"expand_wildcards": expand}
}

// Product 显示名。
func (f Flavor) Product() string {
	if f.OpenSearch() {
		return "OpenSearch"
	}
	return "Elasticsearch"
}

// Error 是服务器返回的错误（状态码 ≥ 400 且有 error 对象）。
type Error struct {
	Status    int
	Type      string
	Reason    string
	RootCause string
	// Raw 原始响应（截断到 4 KB）。
	Raw string
}

func (e *Error) Error() string {
	msg := fmt.Sprintf("[%d] ", e.Status)
	switch {
	case e.Type != "" && e.Reason != "":
		msg += e.Type + ": " + e.Reason
	case e.Reason != "":
		msg += e.Reason
	case e.Type != "":
		msg += e.Type
	default:
		msg += strings.TrimSpace(e.Raw)
	}
	if e.RootCause != "" && !strings.Contains(msg, e.RootCause) {
		msg += "（" + e.RootCause + "）"
	}
	return msg
}

// IsStatus 错误是否某个状态码的服务器错误。
func IsStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

// IsType 错误是否某种服务器错误类型（例如 version_conflict_engine_exception）。
func IsType(err error, typ string) bool {
	var e *Error
	return errors.As(err, &e) && (e.Type == typ || strings.Contains(e.RootCause, typ))
}

// ParseError 把非 2xx 响应解析成 *Error。
func ParseError(status int, body []byte) *Error {
	e := &Error{Status: status}
	raw := string(body)
	if len(raw) > 4096 {
		raw = raw[:4096]
	}
	e.Raw = raw
	var v struct {
		Error json.RawMessage `json:"error"`
		// OpenSearch 安全插件、部分接口：{"status": "FORBIDDEN", "message": "..."}（status 可能是字符串）
		Message string `json:"message"`
		Reason  string `json:"reason"`
	}
	if json.Unmarshal(body, &v) != nil {
		e.Reason = strings.TrimSpace(raw)
		if e.Reason == "" {
			e.Reason = http.StatusText(status)
		}
		return e
	}
	if len(v.Error) > 0 {
		var s string
		if json.Unmarshal(v.Error, &s) == nil {
			e.Reason = s
		} else {
			var obj struct {
				Type      string `json:"type"`
				Reason    string `json:"reason"`
				RootCause []struct {
					Type   string `json:"type"`
					Reason string `json:"reason"`
				} `json:"root_cause"`
				CausedBy *struct {
					Type   string `json:"type"`
					Reason string `json:"reason"`
				} `json:"caused_by"`
			}
			if json.Unmarshal(v.Error, &obj) == nil {
				e.Type, e.Reason = obj.Type, obj.Reason
				if len(obj.RootCause) > 0 && (obj.RootCause[0].Reason != obj.Reason || obj.RootCause[0].Type != obj.Type) {
					e.RootCause = strings.TrimSpace(obj.RootCause[0].Type + ": " + obj.RootCause[0].Reason)
				} else if obj.CausedBy != nil {
					e.RootCause = strings.TrimSpace(obj.CausedBy.Type + ": " + obj.CausedBy.Reason)
				}
			}
		}
	}
	if e.Reason == "" {
		e.Reason = v.Message
	}
	if e.Reason == "" {
		e.Reason = v.Reason
	}
	if e.Reason == "" && e.Type == "" {
		e.Reason = http.StatusText(status)
	}
	return e
}

// Call 发一个 JSON 请求：body 为 nil、[]byte / json.RawMessage（原样）或任意可序列化的值；非 2xx 返回 *Error；out 非 nil 时解码响应（数字保留为 json.Number）。
func Call(ctx context.Context, r Requester, method string, path []string, q url.Values, body any, out any) error {
	req := &Request{Method: method, Path: path, Query: q, Idempotent: method == http.MethodGet || method == http.MethodHead}
	switch b := body.(type) {
	case nil:
	case []byte:
		req.Body = b
	case json.RawMessage:
		req.Body = b
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return err
		}
		req.Body = raw
	}
	resp, err := r.ESRequest(ctx, req)
	if err != nil {
		return err
	}
	if !resp.OK() {
		return ParseError(resp.Status, resp.Body)
	}
	if out == nil || len(resp.Body) == 0 {
		return nil
	}
	if raw, ok := out.(*json.RawMessage); ok {
		*raw = append((*raw)[:0], resp.Body...)
		return nil
	}
	return Decode(resp.Body, out)
}

// Decode 解码 JSON（数字保留为 json.Number）。
func Decode(b []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(out)
}

// Path 把 "a/b/c" 拆成路径分段（只用于驱动内部写死的路径；用户输入的路径由 Dev Tools 解析器处理）。
func Path(p string) []string {
	var out []string
	for _, s := range strings.Split(strings.Trim(p, "/"), "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Join 把名称拼成一个路径段（逗号分隔的多个索引）。
func Join(names []string) string { return strings.Join(names, ",") }

// Q 构造查询参数：Q("format", "json", "bytes", "b")。
func Q(kv ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return q
}
