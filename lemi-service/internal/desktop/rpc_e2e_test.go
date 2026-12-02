package desktop_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop/rpctest"
)

// testMethods 注入的测试方法（与渲染引擎的方法走同一个入口）。
func testMethods(envCalls *atomic.Int32) func(*desktop.Options) {
	return func(o *desktop.Options) {
		o.Methods = map[string]desktop.Handler{
			"test.echo": func(ctx context.Context, p json.RawMessage) (any, error) { return p, nil },
			"test.sleep": func(ctx context.Context, p json.RawMessage) (any, error) {
				var in struct {
					MS int `json:"ms"`
				}
				_ = json.Unmarshal(p, &in)
				select {
				case <-time.After(time.Duration(in.MS) * time.Millisecond):
					return map[string]any{"slept": in.MS}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
			"test.block": func(ctx context.Context, p json.RawMessage) (any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			"test.panic": func(ctx context.Context, p json.RawMessage) (any, error) { panic("故意的") },
			"test.apperr": func(ctx context.Context, p json.RawMessage) (any, error) {
				return nil, apperr.Bad("参数 %s 不对", "x")
			},
			"core.hello": func(ctx context.Context, p json.RawMessage) (any, error) {
				return map[string]any{"hijacked": true}, nil // 不能覆盖内置方法
			},
		}
		o.SetEnv = func(theme string, metrics json.RawMessage) {
			if envCalls != nil {
				envCalls.Add(1)
			}
		}
	}
}

func TestRPCFramingConcurrencyCancel(t *testing.T) {
	var envCalls atomic.Int32
	c, wait := startCore(t, t.TempDir(), testMethods(&envCalls))
	ctx := ctxT(t)
	h := hello(t, c)
	if h["protocol"] != 1.0 || h["hijacked"] != nil || envCalls.Load() != 1 {
		t.Fatalf("hello 不对：%v（SetEnv 调用 %d 次）", h, envCalls.Load())
	}
	servers := h["servers"].([]any)
	if len(servers) != 1 || servers[0].(map[string]any)["id"] != "local" || servers[0].(map[string]any)["state"] != "connected" {
		t.Fatalf("应只有本机且已连接：%v", servers)
	}

	// 并发：慢请求先发，快请求先回
	slow, err := c.Go("test.sleep", map[string]any{"ms": 800})
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Call(ctx, "test.echo", map[string]any{"x": "中文\n换行", "big": strings.Repeat("y", 3<<20)})
	if err != nil {
		t.Fatal(err)
	}
	var echo map[string]any
	_ = json.Unmarshal(r, &echo)
	if echo["x"] != "中文\n换行" || len(echo["big"].(string)) != 3<<20 {
		t.Fatal("回显不对")
	}
	if _, err := slow.Wait(ctx); err != nil {
		t.Fatalf("慢请求应成功：%v", err)
	}

	// 取消
	blk, _ := c.Go("test.block", nil)
	time.Sleep(50 * time.Millisecond)
	if err := c.Cancel(ctx, blk.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := blk.Wait(ctx); rpcErr(t, err).Code != "canceled" {
		t.Fatalf("被取消的请求应回 canceled：%v", err)
	}
	var cr map[string]any
	_ = c.CallInto(ctx, "cancel", map[string]any{"target": 99999}, &cr)
	if cr["canceled"] != false {
		t.Fatalf("取消不存在的请求：%v", cr)
	}

	// 坏消息被忽略，之后照常工作
	_ = c.SendRaw([]byte("not json at all"))
	_ = c.SendRaw([]byte(`{"id":"7","m":"test.echo"}`))
	_ = c.SendRaw([]byte(`{"m":"test.echo"}`))
	if _, err := c.Call(ctx, "test.echo", map[string]any{"ok": 1}); err != nil {
		t.Fatalf("坏消息之后应能继续：%v", err)
	}
	// 未知方法、崩溃、apperr
	if _, err := c.Call(ctx, "nope.nope", nil); rpcErr(t, err).Code != "bad_request" {
		t.Fatalf("未知方法：%v", err)
	}
	if _, err := c.Call(ctx, "test.panic", nil); rpcErr(t, err).Code != "internal" {
		t.Fatalf("崩溃应回 internal：%v", err)
	}
	if _, err := c.Call(ctx, "test.apperr", nil); rpcErr(t, err).Code != "bad_request" || !strings.Contains(err.Error(), "参数 x 不对") {
		t.Fatalf("apperr 应原样回给界面：%v", err)
	}
	// 渲染引擎没接上的方法
	if _, err := c.Call(ctx, "render.chart", map[string]any{}); rpcErr(t, err).Code != "not_implemented" {
		t.Fatalf("没接上的渲染方法应回 not_implemented：%v", err)
	}
	if _, err := c.Call(ctx, "lang.complete", map[string]any{"text": "sel", "pos": 3}); rpcErr(t, err).Code != "not_implemented" {
		t.Fatalf("没有补全引擎时：%v", err)
	}

	// 文案、设置、主题、日志
	var st struct {
		Lang    string            `json:"lang"`
		Strings map[string]string `json:"strings"`
		Hash    string            `json:"hash"`
	}
	if err := c.CallInto(ctx, "core.strings", map[string]any{"lang": "en"}, &st); err != nil {
		t.Fatal(err)
	}
	if st.Lang != "en" || st.Strings["common.ok"] != "OK" || st.Strings["settings.close.quit"] != "Quit Lemi" || st.Strings["menu.settings"] != "Settings…" {
		t.Fatalf("英文文案不对：%s %q %q", st.Lang, st.Strings["common.ok"], st.Strings["menu.settings"])
	}
	set := mustCall(t, c, "core.settings.set", map[string]any{"theme": "dark", "close_action": "menubar"})
	if set["theme"] != "dark" || set["close_action"] != "menubar" {
		t.Fatalf("设置没生效：%v", set)
	}
	if _, err := c.Call(ctx, "core.settings.set", map[string]any{"close_action": "tray"}); rpcErr(t, err).Code != "bad_request" {
		t.Fatal("macOS 不能选托盘")
	}
	if g := mustCall(t, c, "core.settings.get", nil); g["theme"] != "dark" {
		t.Fatalf("读设置：%v", g)
	}
	mustCall(t, c, "core.set_theme", map[string]any{"theme": "dark"})
	if envCalls.Load() != 2 {
		t.Fatalf("set_theme 应调用 SetEnv：%d", envCalls.Load())
	}
	logs := mustCall(t, c, "core.logs", map[string]any{"tail": 50, "follow": true})
	if len(logs["lines"].([]any)) == 0 {
		t.Fatal("应有日志")
	}
	after := c.LastSeq()
	_, _ = c.Call(ctx, "test.panic", nil) // 产生一行错误日志
	if _, err := c.WaitEvent(ctx, "core.log", after, nil); err != nil {
		t.Fatalf("打开 follow 后应收到 core.log：%v", err)
	}
	mustCall(t, c, "core.logs", map[string]any{"follow": false})

	// core.shutdown：先回 {}，然后核心退出（输出结束）
	if r, err := c.Call(ctx, "core.shutdown", nil); err != nil || string(r) != "{}" {
		t.Fatalf("shutdown：%s %v", r, err)
	}
	select {
	case <-c.Done():
	case <-time.After(30 * time.Second):
		t.Fatal("shutdown 后核心应退出")
	}
	if err := wait(); err != nil {
		t.Fatal(err)
	}
}

func TestEOFAndSingleInstance(t *testing.T) {
	dir := t.TempDir()
	c1, wait1 := startCore(t, dir, nil)
	hello(t, c1)
	// 同一数据目录的第二个核心：发 core.fatal 后退出
	c2, wait2 := startCore(t, dir, nil)
	ev, err := c2.WaitEvent(ctxT(t), "core.fatal", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ev.P), `"locked"`) {
		t.Fatalf("core.fatal 内容：%s", ev.P)
	}
	if err := wait2(); err == nil {
		t.Fatal("第二个核心应以错误退出")
	}
	// 关闭标准输入：正常退出
	if err := wait1(); err != nil {
		t.Fatalf("EOF 应正常退出：%v", err)
	}
	// 锁释放后可以再启动
	c3, _ := startCore(t, dir, nil)
	hello(t, c3)
}

func TestDuplicateRequestID(t *testing.T) {
	// 同一个 id 还在处理中时又来一个：后来的回 bad_request（界面的 id 必须单调递增）
	c, _ := startCore(t, t.TempDir(), testMethods(nil))
	ctx := ctxT(t)
	p1, _ := c.Go("test.sleep", map[string]any{"ms": 300})
	_ = c.SendRaw([]byte(`{"id":` + itoa(p1.ID) + `,"m":"test.echo","p":{}}`))
	if _, err := p1.Wait(ctx); err != nil {
		var e *rpctest.Error
		if !errors.As(err, &e) || e.Code != "bad_request" {
			t.Fatalf("重复 id：%v", err)
		}
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
