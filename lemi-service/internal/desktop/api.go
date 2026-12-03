package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// 调用服务端接口（docs/desktop.md §4.5）：本机走进程内，远程走 HTTPS（带会话 Cookie、X-Lemi-CSRF、Origin）。

// endpoint 是一台服务器的 HTTP 入口。
type endpoint struct {
	id       string
	base     string // 远程为 https://host[:port]；本机固定 http://localhost（进程内，不经网络）
	client   *http.Client
	decorate func(r *http.Request) // 加上 User-Agent、Origin、CSRF、X-Lemi-Conn 等
	remote   *remote               // 本机为 nil
}

// endpoint 取服务器的入口。本机要等内核启动。
func (c *Core) endpoint(ctx context.Context, server string) (*endpoint, error) {
	if server == "" || server == LocalID {
		k, err := c.kernelReady(ctx, true)
		if err != nil {
			return nil, err
		}
		return k.endpoint(), nil
	}
	r := c.remote(server)
	if r == nil {
		return nil, Errf(CodeServerUnknown, "没有这台服务器")
	}
	return r.endpoint(), nil
}

const maxAPIBody = 256 << 20

// 不允许界面覆盖的请求头（身份、来源、连接相关由核心决定）。
var blockedHeaders = map[string]bool{
	"Host": true, "Cookie": true, "Origin": true, "Referer": true, "X-Lemi-Csrf": true, "X-Lemi-Conn": true, "X-Lemi-Upload": true,
	"Content-Length": true, "Transfer-Encoding": true, "Connection": true, "Upgrade": true, "Te": true, "Trailer": true,
	"Authorization": true, "Proxy-Authorization": true, "X-Forwarded-For": true, "X-Forwarded-Proto": true, "X-Forwarded-Host": true,
	"X-Real-Ip": true, "Content-Type": true,
}

// apiURL 校验路径（只能是 /api/... 的相对路径，不能有 . / .. 段）并拼上查询参数。
func apiURL(base, p string, query url.Values) (string, error) {
	if !strings.HasPrefix(p, "/api/") {
		return "", badRequest("path 必须以 /api/ 开头")
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Fragment != "" || strings.Contains(p, "\\") {
		return "", badRequest("path 不正确")
	}
	if strings.Contains(u.Path, "//") {
		return "", badRequest("path 不正确")
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == "." || seg == ".." {
			return "", badRequest("path 不能包含 . 或 .. 段")
		}
	}
	q := u.Query()
	for k, vs := range query {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	out := base + u.EscapedPath()
	if enc := q.Encode(); enc != "" {
		out += "?" + enc
	}
	return out, nil
}

// queryValues 把 {"k": 值} 转成查询参数：字符串、数字、布尔原样，数组展开为多个同名参数，null 忽略。
func queryValues(m map[string]any) (url.Values, error) {
	q := url.Values{}
	var add func(k string, v any) error
	add = func(k string, v any) error {
		switch x := v.(type) {
		case nil:
		case string:
			q.Add(k, x)
		case json.Number:
			q.Add(k, x.String())
		case float64:
			q.Add(k, strconv.FormatFloat(x, 'f', -1, 64))
		case bool:
			q.Add(k, strconv.FormatBool(x))
		case []any:
			for _, e := range x {
				if _, nested := e.([]any); nested {
					return badRequest("query.%s 不能是嵌套数组", k)
				}
				if err := add(k, e); err != nil {
					return err
				}
			}
		default:
			return badRequest("query.%s 只能是字符串、数字、布尔或它们的数组", k)
		}
		return nil
	}
	for k, v := range m {
		if err := add(k, v); err != nil {
			return nil, err
		}
	}
	return q, nil
}

// newRequest 组一个请求：校验路径、加界面给的请求头（过滤掉核心自己管的）、再由 endpoint 加身份与来源头。
func (c *Core) newRequest(ctx context.Context, ep *endpoint, method, path string, query url.Values, body io.Reader, contentType string, hdr map[string]string) (*http.Request, error) {
	u, err := apiURL(ep.base, path, query)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, badRequest("请求不正确：%v", err)
	}
	for k, v := range hdr {
		ck := http.CanonicalHeaderKey(k)
		if blockedHeaders[ck] || strings.ContainsAny(v, "\r\n") {
			return nil, badRequest("不允许设置请求头 %s", k)
		}
		req.Header.Set(ck, v)
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	ep.decorate(req)
	return req, nil
}

// send 发请求并处理网络层错误；状态码 ≥ 400 时读错误体转成 RPC 错误（authFlow：登录流程里的 401 是口令或验证码错误，
// 不当成会话失效）。成功时返回的响应由调用方关闭。
func (c *Core) send(ep *endpoint, req *http.Request, authFlow bool) (*http.Response, error) {
	// 这个请求带的会话令牌：回 401 / 403 时据此判断失效的是不是现在的会话（期间重新登录过就不动新会话）
	var tok string
	if ep.remote != nil {
		tok = ep.remote.sessionToken()
	}
	resp, err := ep.client.Do(req)
	if err != nil {
		return nil, c.netError(ep, req.Context(), err)
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		return nil, c.httpError(ep, resp.StatusCode, data, authFlow, tok)
	}
	if resp.StatusCode >= 300 && resp.StatusCode != http.StatusNotModified {
		resp.Body.Close()
		e := Errf(fmt.Sprintf("http_%d", resp.StatusCode), "服务器返回了跳转（%s），请检查服务器地址", resp.Header.Get("Location"))
		e.Status, e.Extra = resp.StatusCode, map[string]any{"location": resp.Header.Get("Location")}
		return nil, e
	}
	return resp, nil
}

// netError 网络层错误：证书不受信 → tls_untrusted（远程同时进入 error 状态）；取消 → canceled；超时 → timeout；其他 → server_offline。
func (c *Core) netError(ep *endpoint, ctx context.Context, err error) error {
	var tu *TLSUntrustedError
	switch {
	case errors.As(err, &tu):
		if ep.remote != nil {
			ep.remote.tlsFailed(tu)
		}
		return tu.rpcError()
	case ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled):
		return Errf(CodeCanceled, "已取消")
	case ctx.Err() != nil:
		return Errf(CodeTimeout, "请求超时")
	}
	if ep.remote == nil {
		return Errf(CodeInternal, "%v", err)
	}
	return Errf(CodeServerOffline, "连不上服务器：%v", shortNetErr(err))
}

// shortNetErr 网络错误去掉外层的请求说明（url.Error 的方法与地址），只留原因。返回 error：里面有核心自己的说明时按界面语言渲染。
func shortNetErr(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// 会话失效类的错误码（服务端 401）：远程服务器状态改为 auth_required。
var sessionCodes = map[string]bool{"unauthorized": true, "session_invalid": true, "mfa_required": true}

// httpError 把服务端错误体 {"error":{"code","message","extra"}} 转成 RPC 错误。tok 是请求带的会话令牌。
func (c *Core) httpError(ep *endpoint, status int, data []byte, authFlow bool, tok string) *Error {
	var eb struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Extra   any    `json:"extra"`
		} `json:"error"`
	}
	e := &Error{Status: status}
	if json.Unmarshal(data, &eb) == nil && eb.Error != nil && eb.Error.Code != "" {
		e.Code, e.Message, e.Extra = eb.Error.Code, eb.Error.Message, eb.Error.Extra
	} else {
		// 不是 Lemi 的错误体（例如反向代理的错误页）：状态说明 + 原文（原文不翻译）
		code := fmt.Sprintf("http_%d", status)
		if t := strings.TrimSpace(string(data)); t != "" && utf8.ValidString(t) && len(t) < 300 {
			e = Errf(code, "%s：%s", http.StatusText(status), t)
		} else {
			e = Errf(code, "%s", http.StatusText(status))
		}
		e.Status = status
	}
	if ep.remote != nil && !authFlow {
		switch {
		case status == 401 && sessionCodes[e.Code]:
			ep.remote.authLost(e.Message, tok)
			return &Error{Code: CodeAuthRequired, Message: e.Message, Status: 401, Extra: map[string]any{"server_code": e.Code}}
		case status == 403 && e.Code == "must_change_password":
			ep.remote.needStage(stageMustChange, tok)
		case status == 403 && e.Code == "totp_setup_required":
			ep.remote.needStage(stageTOTPSetup, tok)
		}
	}
	return e
}

// bodyValue 响应体：JSON 时原样（解析后的值），空为 null，文本为 {"$text": …}，非 UTF-8 为 {"$base64": …}。
func bodyValue(h http.Header, data []byte) json.RawMessage {
	if len(bytes.TrimSpace(data)) == 0 {
		return json.RawMessage("null")
	}
	if strings.Contains(strings.ToLower(h.Get("Content-Type")), "json") && json.Valid(data) {
		return json.RawMessage(data)
	}
	var v any
	if utf8.Valid(data) {
		v = map[string]string{"$text": string(data)}
	} else {
		v = map[string]string{"$base64": base64.StdEncoding.EncodeToString(data)}
	}
	b, _ := json.Marshal(v)
	return b
}

// 返回给界面的响应头（只挑有用的几个，不含 Set-Cookie 等）。
var returnedHeaders = []string{"Content-Type", "Content-Disposition", "Content-Length", "ETag", "Last-Modified", "Retry-After"}

func pickHeaders(h http.Header) map[string]string {
	out := map[string]string{}
	for _, k := range returnedHeaders {
		if v := h.Get(k); v != "" {
			out[strings.ToLower(k)] = v
		}
	}
	return out
}

type apiParams struct {
	Server    string            `json:"server"`
	Method    string            `json:"method"`
	Path      string            `json:"path"`
	Query     map[string]any    `json:"query"`
	Body      json.RawMessage   `json:"body"`
	Headers   map[string]string `json:"headers"`
	TimeoutMS int64             `json:"timeout_ms"`
}

type apiResult struct {
	Status  int               `json:"status"`
	Body    json.RawMessage   `json:"body"`
	Headers map[string]string `json:"headers,omitempty"`
}

var allowedMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true, "HEAD": true}

// mApi：{server, method, path, query?, body?, headers?, timeout_ms?} → {status, body, headers}；状态 ≥ 400 以 e 返回。
func (c *Core) mAPI(ctx context.Context, p json.RawMessage) (any, error) {
	var in apiParams
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	method := strings.ToUpper(strings.TrimSpace(in.Method))
	if method == "" {
		method = "GET"
	}
	if !allowedMethods[method] {
		return nil, badRequest("不支持的请求方法 %s", in.Method)
	}
	q, err := queryValues(in.Query)
	if err != nil {
		return nil, err
	}
	ep, err := c.endpoint(ctx, in.Server)
	if err != nil {
		return nil, err
	}
	if in.TimeoutMS > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(in.TimeoutMS)*time.Millisecond)
		defer cancel()
	}
	var body io.Reader
	ct := ""
	if b := bytes.TrimSpace(in.Body); len(b) > 0 && string(b) != "null" && method != "GET" && method != "HEAD" {
		body, ct = bytes.NewReader(b), "application/json"
	} else if method == "POST" || method == "PUT" || method == "PATCH" {
		// 和网页版一致：POST / PUT / PATCH 没有正文时发 {}，服务端统一按 JSON 解析
		body, ct = strings.NewReader("{}"), "application/json"
	}
	req, err := c.newRequest(ctx, ep, method, in.Path, q, body, ct, in.Headers)
	if err != nil {
		return nil, err
	}
	resp, err := c.send(ep, req, false)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIBody+1))
	if err != nil {
		return nil, c.netError(ep, ctx, err)
	}
	if len(data) > maxAPIBody {
		return nil, badRequest("响应超过 %d MB，请改用 file.api_to_file", maxAPIBody>>20)
	}
	return apiResult{Status: resp.StatusCode, Body: bodyValue(resp.Header, data), Headers: pickHeaders(resp.Header)}, nil
}

// doJSON 发一个 JSON 请求并返回响应体（核心内部用：登录流程、补全快照、自测数据等）。
func (c *Core) doJSON(ctx context.Context, ep *endpoint, method, path string, query url.Values, body any, authFlow bool) (json.RawMessage, error) {
	var rd io.Reader
	ct := ""
	if method != "GET" {
		if body == nil {
			body = struct{}{}
		}
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd, ct = bytes.NewReader(b), "application/json"
	}
	req, err := c.newRequest(ctx, ep, method, path, query, rd, ct, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.send(ep, req, authFlow)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIBody))
	if err != nil {
		return nil, c.netError(ep, ctx, err)
	}
	return data, nil
}
