package desktop

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

// lockedBuffer 收集核心写出的消息。
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) lines() []map[string]json.RawMessage {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]json.RawMessage
	sc := bufio.NewScanner(bytes.NewReader(l.b.Bytes()))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var m map[string]json.RawMessage
		if json.Unmarshal(sc.Bytes(), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// testCore 一个不启动内核的核心（单元测试用）。
func testCore(t *testing.T) (*Core, *lockedBuffer) {
	t.Helper()
	buf := &lockedBuffer{}
	c := &Core{calls: map[int64]*call{}, shutdownCh: make(chan struct{}), ready: make(chan struct{}),
		remotes: map[string]*remote{}, watches: map[string]*runWatch{}, comp: map[string]*compEntry{},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)), logRing: newLogRing(), dataDir: t.TempDir()}
	c.out = newWriter(buf, nil)
	c.client = &clientConfig{path: filepath.Join(c.dataDir, clientFileName), f: clientFile{Version: 1, Settings: defaultSettings()}}
	c.strs = newStringTable(nil)
	c.reqCtx, c.reqCancel = context.WithCancel(context.Background())
	t.Cleanup(c.reqCancel)
	return c, buf
}

func TestReadLine(t *testing.T) {
	big := strings.Repeat("x", 300<<10) // 超过 bufio 缓冲区，需要拼接
	in := "{\"a\":1}\r\n" + big + "\n\nlast"
	br := bufio.NewReaderSize(strings.NewReader(in), 64<<10)
	l, err := readLine(br)
	if err != nil || string(l) != `{"a":1}` {
		t.Fatalf("第一行：%q %v", l, err)
	}
	l, err = readLine(br)
	if err != nil || len(l) != len(big) {
		t.Fatalf("长行拼接不对：%d %v", len(l), err)
	}
	l, _ = readLine(br)
	if len(l) != 0 {
		t.Fatalf("空行：%q", l)
	}
	l, err = readLine(br)
	if string(l) != "last" || !errors.Is(err, io.EOF) {
		t.Fatalf("最后一行没有换行也要读出来：%q %v", l, err)
	}
}

func TestEncodeIsOneLine(t *testing.T) {
	// 原始 JSON 里的换行（例如服务端带缩进的响应体）必须被压缩掉，保证一条消息一行
	raw := json.RawMessage("{\n  \"a\": \"x\\ny\",\n  \"b\": [1,\n 2]\n}\n")
	b, err := encode(wireResponse{ID: 1, R: map[string]any{"body": raw, "html": "<a&b>", "sep": " "}})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Count(b, []byte("\n")) != 1 || !bytes.HasSuffix(b, []byte("\n")) {
		t.Fatalf("应只有末尾一个换行：%q", b)
	}
	if !bytes.Contains(b, []byte("<a&b>")) {
		t.Fatalf("不应转义 HTML 字符：%s", b)
	}
}

func TestParseID(t *testing.T) {
	for raw, want := range map[string]int64{"17": 17, " 3 ": 3, "0": 0, "-1": 0, `"5"`: 0, "1.5": 0, "": 0, "null": 0} {
		got, ok := parseID(json.RawMessage(raw))
		if got != want || ok != (want > 0) {
			t.Errorf("parseID(%q) = %d %v", raw, got, ok)
		}
	}
}

func TestAPIURL(t *testing.T) {
	ok := map[string]string{
		"/api/v1/workspaces":              "http://x/api/v1/workspaces",
		"/api/v1/a%20b/c?x=1":             "http://x/api/v1/a%20b/c?x=1&y=2",
		"/api/public/reports/tok":         "http://x/api/public/reports/tok",
		"/api/v1/connections/abc/ddl?k=v": "http://x/api/v1/connections/abc/ddl?k=v&y=2",
	}
	for p, want := range ok {
		q := map[string][]string{}
		if strings.Contains(p, "?") {
			q["y"] = []string{"2"}
		}
		got, err := apiURL("http://x", p, q)
		if err != nil || got != want {
			t.Errorf("apiURL(%q) = %q %v，应为 %q", p, got, err, want)
		}
	}
	for _, p := range []string{"/oauth/token", "/mcp", "api/v1/x", "/api/../setup", "/api/v1/%2e%2e/x", "//evil.com/api/", "/api/v1//x", "http://evil.com/api/v1/x", "/api/v1/x#f", `/api/v1\x`} {
		if _, err := apiURL("http://x", p, nil); err == nil {
			t.Errorf("apiURL(%q) 应被拒绝", p)
		}
	}
}

func TestQueryValues(t *testing.T) {
	q, err := queryValues(map[string]any{"a": "x", "n": json.Number("12345678901234567890"), "f": 1.5, "b": true, "l": []any{"1", "2"}, "z": nil})
	if err != nil {
		t.Fatal(err)
	}
	if q.Get("a") != "x" || q.Get("n") != "12345678901234567890" || q.Get("f") != "1.5" || q.Get("b") != "true" || len(q["l"]) != 2 || q.Has("z") {
		t.Fatalf("查询参数不对：%v", q)
	}
	if _, err := queryValues(map[string]any{"o": map[string]any{}}); err == nil {
		t.Fatal("对象不能作为查询参数")
	}
}

func TestSettingsMergeAndValidate(t *testing.T) {
	c, _ := testCore(t)
	s, err := c.client.setSettings(map[string]any{"theme": "dark", "zoom": 1.3, "editor": map[string]any{"font_size": json.Number("15")},
		"tabs": map[string]any{"local/ws1": map[string]any{"open": []any{"t1"}}}, "my_ui": map[string]any{"x": 1}}, "macos")
	if err != nil {
		t.Fatal(err)
	}
	if s["theme"] != "dark" || s["zoom"] != 1.25 || s["editor"].(map[string]any)["font_size"] != 15.0 || s["editor"].(map[string]any)["tab_size"] != 2.0 {
		t.Fatalf("合并结果不对：%v", s)
	}
	if _, ok := s["my_ui"]; !ok {
		t.Fatal("未知的顶层键应原样保存")
	}
	// tabs 只合并第一层：另一个键不受影响，null 删除
	s, _ = c.client.setSettings(map[string]any{"tabs": map[string]any{"r1/ws": []any{}, "local/ws1": nil}}, "macos")
	tabs := s["tabs"].(map[string]any)
	if _, ok := tabs["local/ws1"]; ok || tabs["r1/ws"] == nil {
		t.Fatalf("tabs 合并不对：%v", tabs)
	}
	// 平台不支持的关闭行为
	if _, err := c.client.setSettings(map[string]any{"close_action": "tray"}, "macos"); err == nil {
		t.Fatal("macOS 不能选 tray")
	}
	if _, err := c.client.setSettings(map[string]any{"close_action": "menubar"}, "windows"); err == nil {
		t.Fatal("Windows 不能选 menubar")
	}
	if _, err := c.client.setSettings(map[string]any{"theme": "pink"}, ""); err == nil {
		t.Fatal("不认识的主题应拒绝")
	}
	if _, err := c.client.setSettings(map[string]any{"grid": map[string]any{"row_height": 500}}, ""); err == nil {
		t.Fatal("超范围的行高应拒绝")
	}
	// 失败的修改不落盘，成功的在重新读取后还在
	cc, err := loadClientConfig(c.client.path)
	if err != nil {
		t.Fatal(err)
	}
	if got := cc.settings(); got["theme"] != "dark" || got["zoom"] != 1.25 {
		t.Fatalf("重新读取后设置不对：%v", got)
	}
	// null 恢复默认
	s, _ = c.client.setSettings(map[string]any{"theme": nil}, "")
	if s["theme"] != "system" {
		t.Fatalf("null 应恢复默认：%v", s["theme"])
	}
	// 坏文件：备份后用默认值
	_ = os.WriteFile(c.client.path, []byte("{broken"), 0o600)
	cc, err = loadClientConfig(c.client.path)
	if err == nil || cc == nil || cc.settings()["theme"] != "system" {
		t.Fatalf("坏文件应退回默认设置并报告：%v", err)
	}
	if _, err := os.Stat(c.client.path + ".broken"); err != nil {
		t.Fatal("坏文件应保留一份 .broken")
	}
}

func TestSecretsEncrypted(t *testing.T) {
	dir := t.TempDir()
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	path := filepath.Join(dir, secretsName)
	s, err := openSecrets(path, key)
	if err != nil {
		t.Fatal(err)
	}
	tok := "PLAINTEXT-" + strings.Repeat("v", 24) // 测试用的假令牌（运行时拼出来，免得被密钥扫描误报）
	if err := s.setSession("srv1", tok); err != nil {
		t.Fatal(err)
	}
	if err := s.setPin("https://h:8443", "SHA256:abc"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if bytes.Contains(b, []byte(tok)) || bytes.Contains(b, []byte("srv1")) || bytes.Contains(b, []byte("SHA256:abc")) || !bytes.HasPrefix(b, []byte(secretsMagic)) {
		t.Fatal("secrets.db 应整体加密")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Fatalf("secrets.db 权限应为 0600：%v", fi.Mode())
	}
	s2, err := openSecrets(path, key)
	if err != nil || s2.session("srv1") != tok || s2.pin("https://h:8443") != "SHA256:abc" {
		t.Fatalf("重新打开读不到：%v", err)
	}
	other := make([]byte, 32)
	if _, err := openSecrets(path, other); !errors.Is(err, errSecretsCorrupt) {
		t.Fatalf("主密钥不对时应报 errSecretsCorrupt：%v", err)
	}
	_ = s2.setSession("srv1", "")
	if s2.session("srv1") != "" {
		t.Fatal("删除令牌失败")
	}
}

func TestStringsMerge(t *testing.T) {
	fsys := fstest.MapFS{
		"web.zh-CN.json":     {Data: []byte(`{"common.ok":"确定","common.cancel":"取消","a.only_zh":"只有中文"}`)},
		"web.en.json":        {Data: []byte(`{"common.ok":"OK","common.cancel":"Cancel"}`)},
		"desktop.zh-CN.json": {Data: []byte(`{"common.ok":"好","settings.close.tray":"托盘","settings.close.tray.windows":"托盘（Windows）","menu.settings.macos":"偏好设置…","menu.settings":"设置"}`)},
		"desktop.en.json":    {Data: []byte(`{"settings.close.tray":"Tray","menu.settings":"Settings"}`)},
		"windows.zh-CN.json": {Data: []byte(`{"win.only":"仅 Windows"}`)},
	}
	st := newStringTable(fsys)
	zh, err := st.get("zh-CN", "windows")
	if err != nil {
		t.Fatal(err)
	}
	if zh.Strings["common.ok"] != "好" || zh.Strings["settings.close.tray"] != "托盘（Windows）" || zh.Strings["win.only"] != "仅 Windows" || zh.Strings["menu.settings"] != "设置" {
		t.Fatalf("中文合并不对：%v", zh.Strings)
	}
	mac, _ := st.get("zh-CN", "macos")
	if mac.Strings["menu.settings"] != "偏好设置…" || mac.Strings["settings.close.tray"] != "托盘" || mac.Strings["win.only"] != "" {
		t.Fatalf("macOS 合并不对：%v", mac.Strings)
	}
	en, _ := st.get("en", "windows")
	// 英文没有带平台后缀的键时用英文的通用说法，不混用中文的平台说法
	if en.Strings["common.ok"] != "OK" || en.Strings["settings.close.tray"] != "Tray" || en.Strings["a.only_zh"] != "只有中文" {
		t.Fatalf("英文合并不对：%v", en.Strings)
	}
	if zh.Hash == en.Hash || len(zh.Hash) != 16 {
		t.Fatalf("hash 不对：%s %s", zh.Hash, en.Hash)
	}
}

func TestEmbeddedStrings(t *testing.T) {
	st := newStringTable(nil)
	for _, lang := range Langs {
		s, err := st.get(lang, "linux")
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"common.ok", "settings.close.quit", "settings.close.tray", "server.local", "errors.auth_required", "auth.login",
			"client.open_sqlite", "client.local_file", "conn.local_only", "conn.local_only_help", "errors.not_sqlite_file",
			"client.update.check", "client.grid.sort_asc", "client.value.json_invalid", "client.core.not_found", "client.prefs.group_client"} {
			if s.Strings[k] == "" {
				t.Errorf("%s 缺少 %s", lang, k)
			}
		}
	}
	// 客户端自己的文案中英文键必须一一对应
	read := func(name string) map[string]string {
		b, err := stringsFS.ReadFile("strings/" + name)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]string
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("%s：%v", name, err)
		}
		return m
	}
	zh, en := read("desktop.zh-CN.json"), read("desktop.en.json")
	for k := range zh {
		if _, ok := en[k]; !ok {
			t.Errorf("desktop.en.json 缺少 %s", k)
		}
	}
	for k := range en {
		if _, ok := zh[k]; !ok {
			t.Errorf("desktop.zh-CN.json 缺少 %s", k)
		}
	}
	// 客户端文案不能与网页版词条重名（合并时会悄悄盖掉网页版的文字）
	for _, lang := range Langs {
		web, desk := read("web."+lang+".json"), read("desktop."+lang+".json")
		for k := range desk {
			if _, ok := web[k]; ok {
				t.Errorf("desktop.%s.json 的 %s 与网页版词条重名", lang, k)
			}
		}
	}
}

func TestQR(t *testing.T) {
	q, err := makeQR("otpauth://totp/Lemi:admin?algorithm=SHA1&digits=6&issuer=Lemi&period=30&secret=JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatal(err)
	}
	if q.Size < 21 || (q.Size-17)%4 != 0 {
		t.Fatalf("二维码尺寸不对：%d", q.Size)
	}
	// 三个角上的定位图案：7×7 外框黑、内圈白、中心 3×3 黑
	for _, o := range [][2]int{{0, 0}, {q.Size - 7, 0}, {0, q.Size - 7}} {
		for d := 0; d < 7; d++ {
			if !q.Black(o[0]+d, o[1]) || !q.Black(o[0], o[1]+d) || !q.Black(o[0]+6, o[1]+d) || !q.Black(o[0]+d, o[1]+6) {
				t.Fatalf("定位图案外框不对：%v", o)
			}
		}
		if q.Black(o[0]+1, o[1]+1) || !q.Black(o[0]+3, o[1]+3) {
			t.Fatalf("定位图案内部不对：%v", o)
		}
	}
}

func TestVersionCompare(t *testing.T) {
	for v, ok := range map[string]bool{"0.1.0": true, "0.1.0-dev": true, "v0.2.3": true, "1.0.0": true, "0.0.9": false, "garbage": true} {
		if versionOK(v) != ok {
			t.Errorf("versionOK(%q) 应为 %v", v, ok)
		}
	}
}

func TestNormalizeServerURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://Lemi.Example.com/":    "https://lemi.example.com",
		"https://lemi.example.com:443": "https://lemi.example.com",
		"http://10.0.0.5:7700":         "http://10.0.0.5:7700",
		"lemi.example.com:8443":        "https://lemi.example.com:8443",
		"https://[::1]:7700":           "https://[::1]:7700",
	} {
		got, _, err := normalizeServerURL(in)
		if err != nil || got != want {
			t.Errorf("normalizeServerURL(%q) = %q %v，应为 %q", in, got, err, want)
		}
	}
	for _, in := range []string{"ftp://x", "https://u:p@x", "https://x/lemi", "https://x?a=1", "https://x:99999", ""} {
		if _, _, err := normalizeServerURL(in); err == nil {
			t.Errorf("normalizeServerURL(%q) 应报错", in)
		}
	}
	if !insecureHost("http://8.8.8.8:7700", "8.8.8.8") || insecureHost("http://192.168.1.2", "192.168.1.2") || insecureHost("https://x.com", "x.com") {
		t.Fatal("明文 HTTP 判断不对")
	}
}

// runEvents 取写出的 run_event 序号。
func runSeqs(buf *lockedBuffer) []int64 {
	var out []int64
	for _, m := range buf.lines() {
		if string(m["ev"]) != `"server.event"` {
			continue
		}
		var p struct {
			T string `json:"t"`
			D struct {
				Seq int64 `json:"seq"`
			} `json:"d"`
		}
		_ = json.Unmarshal(m["p"], &p)
		if p.T == "run_event" {
			out = append(out, p.D.Seq)
		}
	}
	return out
}

func runEvent(run string, seq int64, typ string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"run_id":%q,"conversation_id":"c1","seq":%d,"type":%q,"data":{},"at":1}`, run, seq, typ))
}

func TestRunEventGating(t *testing.T) {
	c, buf := testCore(t)
	// 没关注的运行原样转发
	c.forwardEvent("s1", "run_event", runEvent("other", 5, "text"))
	c.watches[watchKey("s1", "r1")] = &runWatch{server: "s1", runID: "r1", last: 2, buf: map[int64]json.RawMessage{}}
	for _, s := range []int64{2, 4, 5, 3, 3, 6} { // 2 重复；4、5 先到；3 补上后 4、5 跟着发；再来的 3 丢掉
		c.forwardEvent("s1", "run_event", runEvent("r1", s, "text"))
	}
	c.forwardEvent("s1", "run_event", runEvent("r1", 7, "run_done"))
	got := runSeqs(buf)
	want := []int64{5, 3, 4, 5, 6, 7}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("转发顺序 %v，应为 %v", got, want)
	}
	if len(c.watches) != 0 {
		t.Fatal("run_done 后应取消关注")
	}
}

// TestRunWatchSSE 登记关注后用 SSE 补发：补发与实时推送交错时界面只看到连续的序号。
func TestRunWatchSSE(t *testing.T) {
	c, buf := testCore(t)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/agent/runs/r1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"r1","conversation_id":"conv9","state":"running"}`))
		case "/api/v1/agent/runs/r1/events":
			if r.URL.Query().Get("after") != "1" {
				http.Error(w, "after 不对", 400)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fl := w.(http.Flusher)
			for _, s := range []int{2, 3} {
				fmt.Fprintf(w, "id: %d\ndata: {\"seq\":%d,\"type\":\"text\",\"data\":{\"text\":\"x\"},\"at\":1}\n\n", s, s)
			}
			fl.Flush()
			<-release
			fmt.Fprint(w, ": ping\n\nid: 4\ndata: {\"seq\":4,\"type\":\"text\",\"data\":{},\"at\":1}\n\nid: 5\ndata: {\"seq\":5,\"type\":\"run_done\",\"data\":{\"status\":\"done\"},\"at\":1}\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	r, err := newRemote(c, serverConfig{ID: "s1", URL: srv.URL}, func() string { return "" }, false)
	if err != nil {
		t.Fatal(err)
	}
	c.remotes["s1"] = r
	if _, err := c.mAgentWatch(context.Background(), json.RawMessage(`{"server":"s1","run_id":"r1","after":1}`)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(runSeqs(buf)) >= 2 })
	// 实时推送先到了 4 与 5（WebSocket 比 SSE 快）：要等 SSE 的 4、5 之前不能乱序
	c.forwardEvent("s1", "run_event", runEvent("r1", 5, "run_done"))
	c.forwardEvent("s1", "run_event", runEvent("r1", 4, "text"))
	close(release)
	waitFor(t, func() bool { return len(runSeqs(buf)) >= 4 })
	time.Sleep(100 * time.Millisecond)
	if got := fmt.Sprint(runSeqs(buf)); got != "[2 3 4 5]" {
		t.Fatalf("补发后的序号 %s", got)
	}
	// SSE 里的事件补上了 run_id 与 conversation_id
	for _, m := range buf.lines() {
		var p struct {
			D struct {
				RunID  string `json:"run_id"`
				ConvID string `json:"conversation_id"`
			} `json:"d"`
		}
		_ = json.Unmarshal(m["p"], &p)
		if p.D.RunID != "r1" || (p.D.ConvID != "conv9" && p.D.ConvID != "c1") {
			t.Fatalf("事件缺字段：%s", m["p"])
		}
	}
	c.watchMu.Lock()
	n := len(c.watches)
	c.watchMu.Unlock()
	if n != 0 {
		t.Fatal("运行结束后应取消关注")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待超时")
}

func TestLogRing(t *testing.T) {
	r := newLogRing()
	log := slog.New(slog.NewTextHandler(r, nil))
	for i := 0; i < ringSize+10; i++ {
		log.Info("第", "i", i)
	}
	log.Warn("最后一条")
	tail := r.tail(3)
	if len(tail) != 3 || tail[2].Level != "warn" || !strings.Contains(tail[2].Text, "最后一条") {
		t.Fatalf("tail 不对：%v", tail)
	}
	if len(r.tail(0)) != ringSize {
		t.Fatalf("应只保留 %d 行", ringSize)
	}
}
