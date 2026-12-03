package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"strconv"
	"sync"
	"sync/atomic"
)

// 帧（docs/desktop.md §4.1）：标准输入输出上一行一条 UTF-8 JSON（紧凑编码）。
//
//	界面 → 核心 请求  {"id": 17, "m": "api", "p": {...}}
//	核心 → 界面 响应  {"id": 17, "r": {...}} 或 {"id": 17, "e": {"code","message","status","extra"}}
//	核心 → 界面 事件  {"ev": "server.event", "p": {...}}
//	取消            {"id": 18, "m": "cancel", "p": {"target": 17}}

// maxLine 单条消息的上限（防止界面写错时把内存撑爆；结果集按页传，正常远小于它）。
const maxLine = 512 << 20

type wireRequest struct {
	ID json.RawMessage `json:"id"`
	M  string          `json:"m"`
	P  json.RawMessage `json:"p"`
}

type wireResponse struct {
	ID int64  `json:"id"`
	R  any    `json:"r,omitempty"`
	E  *Error `json:"e,omitempty"`
}

type wireEvent struct {
	Ev string `json:"ev"`
	P  any    `json:"p"`
}

// writer 把响应与事件写到标准输出：每条消息整行写出并立即刷新，写出加锁保证一行完整。
type writer struct {
	mu     sync.Mutex
	w      *bufio.Writer
	broken atomic.Bool
	onFail func(error)
}

func newWriter(w io.Writer, onFail func(error)) *writer {
	return &writer{w: bufio.NewWriterSize(w, 64<<10), onFail: onFail}
}

// encode 紧凑编码（不转义 HTML 字符，json.RawMessage 会被压缩成一行），末尾带换行。
func encode(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func (w *writer) write(v any) error {
	if w.broken.Load() {
		return io.ErrClosedPipe
	}
	b, err := encode(v)
	if err != nil {
		return err
	}
	w.mu.Lock()
	_, err = w.w.Write(b)
	if err == nil {
		err = w.w.Flush()
	}
	w.mu.Unlock()
	if err != nil && !w.broken.Swap(true) && w.onFail != nil {
		w.onFail(err)
	}
	return err
}

// call 是一个进行中的请求。
type call struct {
	cancel   context.CancelFunc
	canceled atomic.Bool
}

// parseID 请求 ID 必须是正整数。
func parseID(raw json.RawMessage) (int64, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] == '"' {
		return 0, false
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// respond 写出响应：result 为 nil 时写 {}（保证成功响应总带 r）。
func (c *Core) respond(id int64, result any, err error) {
	if err != nil {
		e := toRPCError(err)
		if e.Code == CodeInternal {
			c.log.Error("请求处理失败", "id", id, "err", e.Message)
		}
		_ = c.out.write(wireResponse{ID: id, E: e.localized(c.effectiveLang())})
		return
	}
	if result == nil {
		result = struct{}{}
	}
	if werr := c.out.write(wireResponse{ID: id, R: result}); werr != nil && !errors.Is(werr, io.ErrClosedPipe) {
		// 结果编码失败（例如处理函数返回了不能 JSON 化的值）：回一个错误，界面不至于一直等
		c.log.Error("响应编码失败", "id", id, "err", werr)
		_ = c.out.write(wireResponse{ID: id, E: Errf(CodeInternal, "响应编码失败").localized(c.effectiveLang())})
	}
}

// emit 发一个事件。
func (c *Core) emit(ev string, p any) {
	if p == nil {
		p = struct{}{}
	}
	if err := c.out.write(wireEvent{Ev: ev, P: p}); err != nil && !errors.Is(err, io.ErrClosedPipe) {
		c.log.Warn("事件写出失败", "event", ev, "err", err)
	}
}

// errTooLong 一行超过 maxLine：这一行被丢弃，继续读下一行。
var errTooLong = fmt.Errorf("消息超过 %d 字节，已丢弃", maxLine)

// readLoop 逐行读请求，直到输入结束（EOF）或 ctx 结束。返回 nil 表示正常结束（界面关闭了管道）。
func (c *Core) readLoop(ctx context.Context, in io.Reader) error {
	br := bufio.NewReaderSize(in, 256<<10)
	for {
		line, err := readLine(br)
		if errors.Is(err, errTooLong) {
			c.log.Warn("收到超长消息，已丢弃")
			continue
		}
		if len(bytes.TrimSpace(line)) > 0 {
			c.dispatch(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

// readLine 读一行（不含换行）。超过 maxLine 的行整行丢弃，返回 errTooLong。
func readLine(br *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := br.ReadSlice('\n')
		if len(buf)+len(chunk) > maxLine {
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			if err != nil {
				return nil, err
			}
			return nil, errTooLong
		}
		buf = append(buf, chunk...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return bytes.TrimRight(buf, "\r\n"), err
	}
}

// dispatch 处理一行请求：每个请求一个 goroutine，可乱序完成。
func (c *Core) dispatch(line []byte) {
	var req wireRequest
	if err := json.Unmarshal(line, &req); err != nil {
		c.log.Warn("收到无法解析的消息，已忽略", "bytes", len(line))
		return
	}
	id, ok := parseID(req.ID)
	if !ok {
		c.log.Warn("收到没有合法 id 的请求，已忽略", "method", req.M)
		return
	}
	if len(bytes.TrimSpace(req.P)) == 0 || string(bytes.TrimSpace(req.P)) == "null" {
		req.P = json.RawMessage("{}")
	}
	if req.M == "cancel" {
		c.respond(id, c.cancelCall(req.P), nil)
		return
	}
	if req.M == "core.shutdown" {
		// 先回响应再退出（界面收到 {} 后等管道关闭即可）
		c.respond(id, nil, nil)
		c.requestShutdown()
		return
	}
	if c.closing.Load() {
		c.respond(id, nil, Errf(CodeCoreNotReady, "核心正在退出"))
		return
	}
	h := c.handler(req.M)
	if h == nil {
		c.respond(id, nil, badRequest("未知的方法：%s", req.M))
		return
	}
	ctx, cancel := context.WithCancel(c.reqCtx)
	cl := &call{cancel: cancel}
	c.callsMu.Lock()
	if _, dup := c.calls[id]; dup {
		c.callsMu.Unlock()
		cancel()
		c.respond(id, nil, badRequest("请求 id %d 正在处理中", id))
		return
	}
	c.calls[id] = cl
	c.callsMu.Unlock()
	c.inflight.Add(1)
	go func() {
		defer c.inflight.Done()
		defer func() {
			c.callsMu.Lock()
			delete(c.calls, id)
			c.callsMu.Unlock()
			cancel()
		}()
		res, err := c.safeCall(ctx, req.M, h, req.P)
		if cl.canceled.Load() {
			c.respond(id, nil, Errf(CodeCanceled, "已取消"))
			return
		}
		c.respond(id, res, err)
	}()
}

// cancelCall 取消一个进行中的请求；被取消的请求回 e.code = canceled。
func (c *Core) cancelCall(p json.RawMessage) any {
	var in struct {
		Target int64 `json:"target"`
	}
	_ = json.Unmarshal(p, &in)
	c.callsMu.Lock()
	cl := c.calls[in.Target]
	c.callsMu.Unlock()
	if cl == nil {
		return map[string]any{"canceled": false}
	}
	cl.canceled.Store(true)
	cl.cancel()
	return map[string]any{"canceled": true}
}

// safeCall 调用处理函数，崩溃时转成内部错误（不让一个请求带垮整个核心）。
func (c *Core) safeCall(ctx context.Context, method string, h Handler, p json.RawMessage) (res any, err error) {
	defer func() {
		if v := recover(); v != nil {
			c.log.Error("请求处理崩溃", "method", method, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			res, err = nil, Errf(CodeInternal, "内部错误：%v", v)
		}
	}()
	return h(ctx, p)
}

// bind 解析参数。
func bind(p json.RawMessage, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(p))
	dec.UseNumber()
	if err := dec.Decode(dst); err != nil {
		return badRequest("参数格式不正确：%v", err)
	}
	return nil
}
