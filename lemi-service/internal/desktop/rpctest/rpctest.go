// Package rpctest 是原生客户端核心（lemi desktop --rpc stdio）的 Go 小客户端：发请求、等响应、取消、收事件。
// 测试与联调用；消息格式与三端界面完全相同（docs/desktop.md §4.1），可以当作参考实现：
//
//	界面 → 核心 请求  {"id": 17, "m": "api", "p": {...}}
//	核心 → 界面 响应  {"id": 17, "r": {...}} 或 {"id": 17, "e": {"code","message","status","extra"}}
//	核心 → 界面 事件  {"ev": "server.event", "p": {...}}
//	取消            {"id": 18, "m": "cancel", "p": {"target": 17}}
//
// 用法：
//
//	c, wait := rpctest.StartCore(t, desktop.Options{DataDir: t.TempDir()})   // 进程内跑一个核心
//	r, err := c.Call(ctx, "core.hello", map[string]any{"ui": "macos", "lang": "zh-CN", "theme": "light"})
//	ev, err := c.WaitEvent(ctx, "server.state", func(p json.RawMessage) bool { ... })
//	c.Close(); wait()                                                       // 关闭标准输入 = 让核心退出
//
// 也可以连一个子进程：c := rpctest.New(cmd.Stdout 管道, cmd.Stdin 管道)。
package rpctest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
)

// Error 是核心回的错误（e）。
type Error struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Status  int             `json:"status,omitempty"`
	Extra   json.RawMessage `json:"extra,omitempty"`
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Event 是一个收到的事件。
type Event struct {
	Name string
	P    json.RawMessage
	Seq  int // 收到的先后（从 1 开始）
}

type message struct {
	ID json.RawMessage `json:"id"`
	R  json.RawMessage `json:"r"`
	E  *Error          `json:"e"`
	Ev string          `json:"ev"`
	P  json.RawMessage `json:"p"`
}

type result struct {
	r   json.RawMessage
	err error
}

// Client 连着一个核心。
type Client struct {
	w       io.WriteCloser
	wmu     sync.Mutex
	next    atomic.Int64
	mu      sync.Mutex
	pending map[int64]chan result
	events  []Event
	notify  chan struct{}
	done    chan struct{}
	readErr error
	// Trace 不为空时，每条收发的消息都交给它（方向 ">" 发出、"<" 收到）。
	Trace func(dir string, line []byte)
}

// New 用核心的输出 r 与输入 w 建客户端，并开始读。
func New(r io.Reader, w io.WriteCloser) *Client {
	c := &Client{w: w, pending: map[int64]chan result{}, notify: make(chan struct{}), done: make(chan struct{})}
	go c.read(r)
	return c
}

func (c *Client) read(r io.Reader) {
	defer close(c.done)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 512<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if c.Trace != nil {
			c.Trace("<", line)
		}
		var m message
		if err := json.Unmarshal(line, &m); err != nil {
			continue
		}
		if m.Ev != "" {
			c.mu.Lock()
			c.events = append(c.events, Event{Name: m.Ev, P: append(json.RawMessage(nil), m.P...), Seq: len(c.events) + 1})
			close(c.notify)
			c.notify = make(chan struct{})
			c.mu.Unlock()
			continue
		}
		var id int64
		if json.Unmarshal(m.ID, &id) != nil {
			continue
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch == nil {
			continue
		}
		if m.E != nil {
			ch <- result{err: m.E}
		} else {
			ch <- result{r: append(json.RawMessage(nil), m.R...)}
		}
	}
	c.mu.Lock()
	c.readErr = sc.Err()
	if c.readErr == nil {
		c.readErr = io.EOF
	}
	for id, ch := range c.pending {
		ch <- result{err: fmt.Errorf("核心已退出：%w", c.readErr)}
		delete(c.pending, id)
	}
	close(c.notify)
	c.notify = make(chan struct{})
	c.mu.Unlock()
}

func (c *Client) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if c.Trace != nil {
		c.Trace(">", b)
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.w.Write(append(b, '\n'))
	return err
}

// Pending 是一个已发出、还没回的请求。
type Pending struct {
	ID int64
	c  *Client
	ch chan result
}

// Wait 等响应（ctx 结束时返回 ctx 的错误，请求本身不取消；需要取消用 Client.Cancel）。
func (p *Pending) Wait(ctx context.Context) (json.RawMessage, error) {
	select {
	case r := <-p.ch:
		return r.r, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Go 发一个请求，不等响应。
func (c *Client) Go(method string, params any) (*Pending, error) {
	id := c.next.Add(1)
	ch := make(chan result, 1)
	c.mu.Lock()
	if c.readErr != nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("核心已退出：%w", c.readErr)
	}
	c.pending[id] = ch
	c.mu.Unlock()
	if params == nil {
		params = struct{}{}
	}
	if err := c.send(map[string]any{"id": id, "m": method, "p": params}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}
	return &Pending{ID: id, c: c, ch: ch}, nil
}

// Call 发请求并等响应。核心回 e 时返回 *Error。
func (c *Client) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p, err := c.Go(method, params)
	if err != nil {
		return nil, err
	}
	return p.Wait(ctx)
}

// CallInto 发请求并把 r 解到 out。
func (c *Client) CallInto(ctx context.Context, method string, params any, out any) error {
	r, err := c.Call(ctx, method, params)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(r, out)
}

// Cancel 取消一个请求（被取消的请求回 e.code = canceled）。
func (c *Client) Cancel(ctx context.Context, target int64) error {
	_, err := c.Call(ctx, "cancel", map[string]any{"target": target})
	return err
}

// SendRaw 直接写一行（测试坏消息用）。
func (c *Client) SendRaw(line []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err := c.w.Write(append(bytes.TrimRight(line, "\n"), '\n'))
	return err
}

// Events 收到的全部名为 name 的事件（name 为空时全部）。
func (c *Client) Events(name string) []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []Event
	for _, e := range c.events {
		if name == "" || e.Name == name {
			out = append(out, e)
		}
	}
	return out
}

// WaitEvent 等第一个满足条件的事件（包括已经收到的；afterSeq 之前的不算）。
func (c *Client) WaitEvent(ctx context.Context, name string, afterSeq int, match func(p json.RawMessage) bool) (Event, error) {
	for {
		c.mu.Lock()
		for _, e := range c.events {
			if e.Seq > afterSeq && e.Name == name && (match == nil || match(e.P)) {
				c.mu.Unlock()
				return e, nil
			}
		}
		ch, done := c.notify, c.readErr
		c.mu.Unlock()
		if done != nil {
			return Event{}, fmt.Errorf("核心已退出：%w", done)
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return Event{}, fmt.Errorf("等事件 %s 超时：%w", name, ctx.Err())
		}
	}
}

// LastSeq 当前已收到的事件数（配合 WaitEvent 的 afterSeq 只等之后的事件）。
func (c *Client) LastSeq() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.events)
}

// Close 关闭核心的输入（核心读到 EOF 后正常退出）。
func (c *Client) Close() error { return c.w.Close() }

// Done 核心的输出结束后可读。
func (c *Client) Done() <-chan struct{} { return c.done }

// StartCore 在当前进程里运行一个核心，返回客户端与「等它退出」的函数（测试结束时自动关闭并等待）。
func StartCore(t testing.TB, opts desktop.Options) (*Client, func() error) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	opts.In, opts.Out = inR, outW
	errCh := make(chan error, 1)
	go func() {
		err := desktop.Run(context.Background(), opts)
		_ = outW.Close()
		_ = inR.Close()
		errCh <- err
	}()
	c := New(outR, inW)
	var once sync.Once
	var runErr error
	var waited atomic.Bool
	stop := func() error {
		once.Do(func() {
			_ = c.Close()
			select {
			case runErr = <-errCh:
			case <-time.After(90 * time.Second):
				runErr = errors.New("核心 90 秒内没有退出")
			}
		})
		return runErr
	}
	wait := func() error {
		waited.Store(true)
		return stop()
	}
	t.Cleanup(func() {
		// 测试自己等过的，错误由测试处理；没等过的退出出错算测试失败
		if err := stop(); err != nil && !waited.Load() {
			t.Errorf("核心退出出错：%v", err)
		}
	})
	return c, wait
}
