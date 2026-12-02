package desktop

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 实时事件转发与智能体运行续传（docs/desktop.md §4.6）。
//
// 服务器 WebSocket 上的消息（本机是进程内连接）经 server.event {server, t, d} 原样转给界面。
// 界面用 agent.watch 登记关注的运行后，这个运行的 run_event 按 seq 严格连续地转发：
// 重复的丢掉，跳号的先缓存；登记时与每次实时通道重连后，用 GET /agent/runs/{id}/events?after= 补发漏掉的，
// 补齐后接着按实时推送转发，界面只看到连续的 run_event。运行结束（run_done）后自动取消关注。

type runWatch struct {
	server string
	runID  string
	convID string
	last   int64                     // 已经转给界面的最大序号
	buf    map[int64]json.RawMessage // 先到的、跳号的事件
	cancel context.CancelFunc        // 进行中的补发
	gen    int
}

const maxWatchBuffer = 20000

func watchKey(server, run string) string { return server + "\x00" + run }

// forwardEvent 转发一条服务器实时消息。
func (c *Core) forwardEvent(server, t string, d json.RawMessage) {
	if t == "run_event" {
		c.forwardRunEvent(server, d)
		return
	}
	c.emit("server.event", map[string]any{"server": server, "t": t, "d": d})
}

type runEventHead struct {
	RunID string `json:"run_id"`
	Seq   int64  `json:"seq"`
	Type  string `json:"type"`
}

// forwardRunEvent 关注中的运行按序号转发，其他运行原样转发。在 watchMu 里写出，保证同一运行的事件顺序。
func (c *Core) forwardRunEvent(server string, d json.RawMessage) {
	var h runEventHead
	_ = json.Unmarshal(d, &h)
	c.watchMu.Lock()
	defer c.watchMu.Unlock()
	w := c.watches[watchKey(server, h.RunID)]
	if w == nil || h.Seq <= 0 {
		c.emit("server.event", map[string]any{"server": server, "t": "run_event", "d": d})
		return
	}
	switch {
	case h.Seq <= w.last:
		return // 重复
	case h.Seq > w.last+1:
		if len(w.buf) >= maxWatchBuffer {
			c.flushWatchLocked(w)
		}
		w.buf[h.Seq] = d
		return
	}
	c.emitRunLocked(w, d, h.Type)
	for {
		nd, ok := w.buf[w.last+1]
		if !ok {
			break
		}
		delete(w.buf, w.last+1)
		var nh runEventHead
		_ = json.Unmarshal(nd, &nh)
		c.emitRunLocked(w, nd, nh.Type)
	}
}

// emitRunLocked 转发一条并推进序号；运行结束时取消关注。
func (c *Core) emitRunLocked(w *runWatch, d json.RawMessage, typ string) {
	var h runEventHead
	_ = json.Unmarshal(d, &h)
	w.last = h.Seq
	c.emit("server.event", map[string]any{"server": w.server, "t": "run_event", "d": d})
	if typ == "run_done" {
		if w.cancel != nil {
			w.cancel()
		}
		delete(c.watches, watchKey(w.server, w.runID))
	}
}

// flushWatchLocked 补发没能补齐时：把缓存的按序号全部发出（接受中间的缺口），避免一直卡住。
func (c *Core) flushWatchLocked(w *runWatch) {
	if len(w.buf) == 0 {
		return
	}
	seqs := make([]int64, 0, len(w.buf))
	for s := range w.buf {
		seqs = append(seqs, s)
	}
	sort.Slice(seqs, func(i, j int) bool { return seqs[i] < seqs[j] })
	c.log.Warn("智能体事件有缺口，已跳过", "server", w.server, "run", w.runID, "from", w.last+1, "to", seqs[0]-1)
	for _, s := range seqs {
		d := w.buf[s]
		delete(w.buf, s)
		var h runEventHead
		_ = json.Unmarshal(d, &h)
		c.emitRunLocked(w, d, h.Type)
		if c.watches[watchKey(w.server, w.runID)] != w {
			return
		}
	}
}

// agent.watch {server, run_id, after, conversation_id?} → {}
func (c *Core) mAgentWatch(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Server string `json:"server"`
		RunID  string `json:"run_id"`
		After  int64  `json:"after"`
		ConvID string `json:"conversation_id"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if in.Server == "" {
		in.Server = LocalID
	}
	if in.RunID == "" || len(in.RunID) > 64 {
		return nil, badRequest("缺少 run_id")
	}
	if _, err := c.endpoint(ctx, in.Server); err != nil {
		return nil, err
	}
	c.watchMu.Lock()
	w := c.watches[watchKey(in.Server, in.RunID)]
	if w == nil {
		w = &runWatch{server: in.Server, runID: in.RunID, buf: map[int64]json.RawMessage{}}
		c.watches[watchKey(in.Server, in.RunID)] = w
	}
	w.last = max(in.After, 0)
	if in.ConvID != "" {
		w.convID = in.ConvID
	}
	for s := range w.buf {
		if s <= w.last {
			delete(w.buf, s)
		}
	}
	c.startCatchUpLocked(w)
	c.watchMu.Unlock()
	return map[string]any{}, nil
}

// agent.unwatch {server, run_id} → {}
func (c *Core) mAgentUnwatch(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Server string `json:"server"`
		RunID  string `json:"run_id"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if in.Server == "" {
		in.Server = LocalID
	}
	c.watchMu.Lock()
	if w := c.watches[watchKey(in.Server, in.RunID)]; w != nil {
		if w.cancel != nil {
			w.cancel()
		}
		delete(c.watches, watchKey(in.Server, in.RunID))
	}
	c.watchMu.Unlock()
	return map[string]any{}, nil
}

// resumeWatches 实时通道（重新）连上后，对这台服务器上关注的运行补发漏掉的事件。
func (c *Core) resumeWatches(server string) {
	c.watchMu.Lock()
	defer c.watchMu.Unlock()
	for _, w := range c.watches {
		if w.server == server {
			c.startCatchUpLocked(w)
		}
	}
}

// dropWatches 删除服务器时取消它的全部关注。
func (c *Core) dropWatches(server string) {
	c.watchMu.Lock()
	defer c.watchMu.Unlock()
	for k, w := range c.watches {
		if w.server == server {
			if w.cancel != nil {
				w.cancel()
			}
			delete(c.watches, k)
		}
	}
}

// startCatchUpLocked 开一个补发（取消上一个）。
func (c *Core) startCatchUpLocked(w *runWatch) {
	if w.cancel != nil {
		w.cancel()
	}
	ctx, cancel := context.WithCancel(c.reqCtx)
	w.cancel = cancel
	w.gen++
	go c.catchUp(ctx, w, w.gen, w.last, w.convID)
}

// catchUp 用 SSE 从 after 之后补发；结束时（运行结束、断开、出错）若还有跳号的缓存就按序发出。
func (c *Core) catchUp(ctx context.Context, w *runWatch, gen int, after int64, convID string) {
	defer func() {
		c.watchMu.Lock()
		if c.watches[watchKey(w.server, w.runID)] == w && w.gen == gen {
			c.flushWatchLocked(w)
			w.cancel = nil
		}
		c.watchMu.Unlock()
	}()
	ep, err := c.endpoint(ctx, w.server)
	if err != nil {
		return
	}
	runPath := "/api/v1/agent/runs/" + url.PathEscape(w.runID)
	if convID == "" {
		data, err := c.doJSON(ctx, ep, http.MethodGet, runPath, nil, nil, false)
		if err != nil {
			if e, ok := err.(*Error); ok && e.Status == http.StatusNotFound {
				c.dropWatch(w)
			}
			return
		}
		var run struct {
			ConvID string `json:"conversation_id"`
			State  string `json:"state"`
		}
		_ = json.Unmarshal(data, &run)
		convID = run.ConvID
		c.watchMu.Lock()
		if w.convID == "" {
			w.convID = convID
		}
		c.watchMu.Unlock()
	}
	q := url.Values{"after": {strconv.FormatInt(after, 10)}}
	req, err := c.newRequest(ctx, ep, http.MethodGet, runPath+"/events", q, nil, "", map[string]string{"Accept": "text/event-stream"})
	if err != nil {
		return
	}
	resp, err := c.send(ep, req, false)
	if err != nil {
		if e, ok := err.(*Error); ok && e.Status == http.StatusNotFound {
			// 运行已经不在服务端内存里（早就结束了）：不会再有事件
			c.dropWatch(w)
		}
		return
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 64<<20)
	var data strings.Builder
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if data.Len() > 0 {
				c.feedSSE(w, convID, data.String())
				data.Reset()
			}
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// feedSSE SSE 里的事件是 {seq, type, data, at}，补上 run_id、conversation_id 后与 WebSocket 的 run_event 同形。
func (c *Core) feedSSE(w *runWatch, convID, payload string) {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(payload), &m) != nil {
		return
	}
	rid, _ := json.Marshal(w.runID)
	cid, _ := json.Marshal(convID)
	m["run_id"], m["conversation_id"] = rid, cid
	if _, ok := m["at"]; !ok {
		at, _ := json.Marshal(time.Now().UnixMilli())
		m["at"] = at
	}
	d, err := json.Marshal(m)
	if err != nil {
		return
	}
	c.forwardRunEvent(w.server, d)
}

func (c *Core) dropWatch(w *runWatch) {
	c.watchMu.Lock()
	if c.watches[watchKey(w.server, w.runID)] == w {
		delete(c.watches, watchKey(w.server, w.runID))
	}
	c.watchMu.Unlock()
}
