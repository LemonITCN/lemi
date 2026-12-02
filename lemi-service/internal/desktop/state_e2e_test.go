package desktop_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/desktop/rpctest"
)

// TestServerStateOrdering 服务器状态的事件与快照（docs/desktop.md §4.4、§4.6「事件与快照按 seq 取新」）：
// 反复退出登录 / 登录、实时通道断开时退出登录、断网重连、断网时退出登录、服务端断开实时通道、改地址之后，
// 界面只按事件流重建的状态、以及事件与途中快照合起来的状态，都与 servers.list 一致；同一台服务器的事件按 seq 严格递增的顺序到达，
// 同一个 seq 只对应一个状态；主动断开（退出登录、重新登录）不会冒出 offline，退出后服务器那边不再有实时通道。
func TestServerStateOrdering(t *testing.T) {
	rk := startRemote(t, false)
	px := newFlakyProxy(t, rk.url)
	c, _ := startCore(t, t.TempDir(), nil)
	ui := newUIModel(t, c)
	h := hello(t, c)
	ui.baseline(h["servers"].([]any))
	if s := ui.mixed["local"]; s.Seq <= 0 || s.State != "connected" {
		t.Fatalf("hello 里本机的 seq 与状态：%+v", s)
	}
	r := mustCall(t, c, "servers.add", map[string]any{"name": "经转发", "url": px.url()})
	ui.baseline([]any{r["server"]})
	id := r["server"].(map[string]any)["id"].(string)
	recovery := loginAdmin(t, c, id)
	ui.settle(id, "connected")

	// 服务器那边这个用户还有没有实时通道
	online := func(want bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for rk.app.Hub.Online(rk.admin.ID, "") != want {
			if time.Now().After(deadline) {
				t.Fatalf("服务器那边的实时通道在线应为 %v", want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	online(true)
	used := 0
	login := func() {
		t.Helper()
		if r := mustCall(t, c, "servers.login", map[string]any{"id": id, "username": "admin", "password": adminPassword}); r["stage"] != "totp" {
			t.Fatalf("登录：%v", r)
		}
		if r := mustCall(t, c, "servers.totp", map[string]any{"id": id, "code": recovery[used]}); r["stage"] != "done" {
			t.Fatalf("恢复码：%v", r)
		}
		used++
		ui.settle(id, "connected")
		online(true)
	}

	// 1. 反复退出登录 / 登录：主动断开不发 offline，界面停在「需要登录」并与清单一致；途中的快照也按 seq 合并
	for i := 0; i < 4; i++ {
		after := c.LastSeq()
		p1, _ := c.Go("servers.list", nil)
		mustCall(t, c, "servers.logout", map[string]any{"id": id})
		p2, _ := c.Go("servers.list", nil)
		ui.snapshots(p1, p2)
		ui.settle(id, "auth_required")
		ui.noState(id, after, "offline")
		online(false)
		after = c.LastSeq()
		login()
		ui.noState(id, after, "offline")
	}

	// 2. 服务端刚断开实时通道（连接循环正在退避重连）时退出登录
	for i := 0; i < 2; i++ {
		rk.app.Hub.CloseNetwork()
		mustCall(t, c, "servers.logout", map[string]any{"id": id})
		ui.settle(id, "auth_required")
		online(false)
		login()
	}

	// 3. 断网（实时通道断开、bootstrap 也连不上）→ 恢复后手动重连 / 等退避自动重连
	for i := 0; i < 2; i++ {
		after := c.LastSeq()
		px.cut()
		waitState(t, c, id, "offline", after)
		ui.settle(id, "offline")
		px.restore()
		if i == 0 {
			mustCall(t, c, "servers.reconnect", map[string]any{"id": id})
		}
		ui.settle(id, "connected")
	}

	// 4. 断网时退出登录：本地照样退出，恢复后停在「需要登录」
	after := c.LastSeq()
	px.cut()
	waitState(t, c, id, "offline", after)
	mustCall(t, c, "servers.logout", map[string]any{"id": id})
	px.restore()
	mustCall(t, c, "servers.reconnect", map[string]any{"id": id})
	ui.settle(id, "auth_required")
	online(false)
	login()

	// 5. 服务端断开实时通道：退避后自动重连
	for i := 0; i < 2; i++ {
		after := c.LastSeq()
		rk.app.Hub.CloseNetwork()
		waitState(t, c, id, "offline", after)
		ui.settle(id, "connected")
	}

	// 6. 改地址：旧连接停止且不再发事件，新连接的初始状态也发事件，seq 继续变大
	before := ui.events[id].Seq
	r = mustCall(t, c, "servers.update", map[string]any{"id": id, "url": rk.url})
	ui.take(id, r["server"].(map[string]any), ui.mixed)
	if s := ui.mixed[id]; s.Seq <= before {
		t.Fatalf("改地址后 seq 应变大：%d → %+v", before, s)
	}
	ui.settle(id, "auth_required")
	online(false)
	login()
}

// ---------- 界面一侧的状态模型 ----------

// uiServer 界面记下的一台服务器的状态。
type uiServer struct {
	Seq   int64
	State string
	Stage string
	Error string
	Code  string
}

func parseUIServer(raw []byte) (string, uiServer) {
	var v struct {
		ID     string `json:"id"`
		Server string `json:"server"`
		Seq    int64  `json:"seq"`
		State  string `json:"state"`
		Stage  string `json:"stage"`
		Error  string `json:"error"`
		Code   string `json:"error_code"`
	}
	_ = json.Unmarshal(raw, &v)
	id := v.ID
	if id == "" {
		id = v.Server
	}
	return id, uiServer{Seq: v.Seq, State: v.State, Stage: v.Stage, Error: v.Error, Code: v.Code}
}

// uiModel 模拟界面维护服务器状态：事件与快照按 seq 取新（seq 小于已记下的丢掉，等于或大于则套用）。
type uiModel struct {
	t      *testing.T
	c      *rpctest.Client
	events map[string]uiServer           // 最初的快照 + 事件流
	mixed  map[string]uiServer           // 事件流 + 途中随时取的快照
	lastEv map[string]int64              // 每台服务器上一个事件的 seq
	bySeq  map[string]map[int64]uiServer // 同一台服务器同一个 seq 见到过的状态
	fed    int                           // 已处理到的事件（rpctest 的到达序号）
}

func newUIModel(t *testing.T, c *rpctest.Client) *uiModel {
	return &uiModel{t: t, c: c, events: map[string]uiServer{}, mixed: map[string]uiServer{}, lastEv: map[string]int64{},
		bySeq: map[string]map[int64]uiServer{}}
}

// record 检查 seq 存在，且同一个 seq 只对应同一个状态。
func (m *uiModel) record(id string, s uiServer, raw []byte) {
	m.t.Helper()
	if s.Seq <= 0 {
		m.t.Fatalf("服务器状态应带 seq：%s", raw)
	}
	seen := m.bySeq[id]
	if seen == nil {
		seen = map[int64]uiServer{}
		m.bySeq[id] = seen
	}
	if old, ok := seen[s.Seq]; ok && old != s {
		m.t.Fatalf("同一个 seq %d 对应了两个状态：%+v 与 %+v", s.Seq, old, s)
	}
	seen[s.Seq] = s
}

func apply(into map[string]uiServer, id string, s uiServer) {
	if cur, ok := into[id]; ok && s.Seq < cur.Seq {
		return
	}
	into[id] = s
}

// take 套用一个快照（Server 对象）。
func (m *uiModel) take(id string, srv map[string]any, into map[string]uiServer) {
	m.t.Helper()
	raw, _ := json.Marshal(srv)
	sid, s := parseUIServer(raw)
	if sid != id {
		m.t.Fatalf("快照的 id：%s", raw)
	}
	m.record(id, s, raw)
	apply(into, id, s)
}

// baseline 最初的快照（hello、servers.add 的返回）：两种模型都从它开始。
func (m *uiModel) baseline(list []any) {
	m.t.Helper()
	for _, x := range list {
		srv := x.(map[string]any)
		id := srv["id"].(string)
		m.take(id, srv, m.events)
		m.take(id, srv, m.mixed)
	}
}

// snapshots 途中取的 servers.list（与别的操作交错）：只并进 mixed。
func (m *uiModel) snapshots(ps ...*rpctest.Pending) {
	m.t.Helper()
	for _, p := range ps {
		if p == nil {
			m.t.Fatal("servers.list 没有发出去")
		}
		raw, err := p.Wait(ctxT(m.t))
		if err != nil {
			m.t.Fatal(err)
		}
		var out struct {
			Servers []map[string]any `json:"servers"`
		}
		_ = json.Unmarshal(raw, &out)
		for _, srv := range out.Servers {
			m.take(srv["id"].(string), srv, m.mixed)
		}
	}
}

// feed 处理新到的 server.state：同一台服务器的 seq 必须按到达顺序严格递增。
func (m *uiModel) feed() {
	m.t.Helper()
	for _, ev := range m.c.Events("server.state") {
		if ev.Seq <= m.fed {
			continue
		}
		m.fed = ev.Seq
		id, s := parseUIServer(ev.P)
		m.record(id, s, ev.P)
		if last, ok := m.lastEv[id]; ok && s.Seq <= last {
			m.t.Fatalf("服务器 %s 的事件 seq 应严格递增：%d 之后到了 %s", id, last, ev.P)
		}
		m.lastEv[id] = s.Seq
		apply(m.events, id, s)
		apply(m.mixed, id, s)
	}
}

// noState after 之后这台服务器没有出现过 state 状态的事件。
func (m *uiModel) noState(id string, after int, state string) {
	m.t.Helper()
	for _, ev := range m.c.Events("server.state") {
		if ev.Seq <= after {
			continue
		}
		if sid, s := parseUIServer(ev.P); sid == id && s.State == state {
			m.t.Fatalf("不应出现 %s：%s", state, ev.P)
		}
	}
}

// settle 等这台服务器稳定在 want：只按事件重建的状态、事件与快照合起来的状态都与 servers.list 完全一致（含 seq）。
func (m *uiModel) settle(id, want string) {
	m.t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		mark := m.c.LastSeq()
		m.feed()
		var cur uiServer
		for _, x := range mustCall(m.t, m.c, "servers.list", nil)["servers"].([]any) {
			srv := x.(map[string]any)
			if srv["id"] == id {
				raw, _ := json.Marshal(srv)
				_, cur = parseUIServer(raw)
				m.record(id, cur, raw)
				apply(m.mixed, id, cur)
			}
		}
		if cur.State == want && m.events[id] == cur && m.mixed[id] == cur {
			return
		}
		if time.Now().After(deadline) {
			m.t.Fatalf("服务器 %s 应稳定在 %s：清单 %+v，按事件 %+v，事件与快照 %+v", id, want, cur, m.events[id], m.mixed[id])
		}
		ctx, cancel := context.WithTimeout(ctxT(m.t), 2*time.Second)
		_, _ = m.c.WaitEvent(ctx, "server.state", mark, nil)
		cancel()
	}
}

// ---------- 可以断开的转发 ----------

// flakyProxy 测试用的 TCP 转发：cut 断开全部连接并让之后的连接立即断开（模拟断网），restore 恢复。
type flakyProxy struct {
	ln     net.Listener
	target string
	mu     sync.Mutex
	down   bool
	conns  map[net.Conn]bool
}

func newFlakyProxy(t *testing.T, target string) *flakyProxy {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &flakyProxy{ln: ln, target: u.Host, conns: map[net.Conn]bool{}}
	go p.serve()
	t.Cleanup(func() {
		_ = ln.Close()
		p.cut()
	})
	return p
}

func (p *flakyProxy) url() string { return "http://" + p.ln.Addr().String() }

func (p *flakyProxy) serve() {
	for {
		in, err := p.ln.Accept()
		if err != nil {
			return
		}
		up, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = in.Close()
			continue
		}
		p.mu.Lock()
		if p.down {
			p.mu.Unlock()
			_ = in.Close()
			_ = up.Close()
			continue
		}
		p.conns[in], p.conns[up] = true, true
		p.mu.Unlock()
		go p.pipe(in, up)
		go p.pipe(up, in)
	}
}

func (p *flakyProxy) pipe(dst, src net.Conn) {
	_, _ = io.Copy(dst, src)
	_ = dst.Close()
	_ = src.Close()
	p.mu.Lock()
	delete(p.conns, dst)
	delete(p.conns, src)
	p.mu.Unlock()
}

func (p *flakyProxy) cut() {
	p.mu.Lock()
	p.down = true
	conns := make([]net.Conn, 0, len(p.conns))
	for c := range p.conns {
		conns = append(conns, c)
	}
	p.conns = map[net.Conn]bool{}
	p.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (p *flakyProxy) restore() {
	p.mu.Lock()
	p.down = false
	p.mu.Unlock()
}
