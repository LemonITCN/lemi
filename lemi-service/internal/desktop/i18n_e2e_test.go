package desktop_test

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop/rpctest"
	"github.com/LemonITCN/lemi/lemi-service/internal/selfupdate"
)

// cjkText 中文字符与全角、中文标点。
var cjkText = regexp.MustCompile(`[\p{Han}\x{3000}-\x{303F}\x{FF00}-\x{FFEF}]`)

// englishOnly 说明不为空且没有中文。
func englishOnly(t *testing.T, what string, v any) {
	t.Helper()
	s, _ := v.(string)
	t.Logf("%s：%s", what, s)
	if strings.TrimSpace(s) == "" || cjkText.MatchString(s) {
		t.Errorf("%s 应是英文：%q", what, v)
	}
}

// callErr 调用应失败的方法：错误码对，message 是英文。
func callErr(t *testing.T, c *rpctest.Client, method string, params any, code string) *rpctest.Error {
	t.Helper()
	_, err := c.Call(ctxT(t), method, params)
	if err == nil {
		t.Fatalf("%s 应失败", method)
	}
	e := rpcErr(t, err)
	if code != "" && e.Code != code {
		t.Fatalf("%s 应回 %s：%+v", method, code, e)
	}
	englishOnly(t, method+" 的 message", e.Message)
	return e
}

// closedAddr 一个没有人监听的本机地址。
func closedAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// gateGitHub 在假 GitHub 前面加一道开关：limited 时版本列表回 403（GitHub 接口限流）。
func gateGitHub(t *testing.T, g *fakeGitHub, limited *atomic.Bool) *httptest.Server {
	t.Helper()
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if limited.Load() {
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			return
		}
		g.srv.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// TestEnglishMessages 界面语言是英文时，核心自己产生的说明（RPC 错误的 message、extra 里的说明、update.check 的
// reason / error、server.state 与 servers.list 的 error）都是英文；服务端返回的错误原样转发、不翻译；
// 改回中文后，同一个保存着的说明给出中文。
func TestEnglishMessages(t *testing.T) {
	arch := archName(t)
	g, k := newFakeGitHub(t), newReleaseKit(t)
	var limited atomic.Bool
	gh := gateGitHub(t, g, &limited)
	root := t.TempDir()
	app := filepath.Join(root, "opt", "Lemi")
	writeFile(t, filepath.Join(app, "Lemi"), []byte("ui"), 0o755)
	writeFile(t, filepath.Join(app, "lemi-core"), []byte("core"), 0o755)
	c, _ := startCore(t, filepath.Join(root, "data"), func(o *desktop.Options) {
		o.Lang = "en"
		o.Update = desktop.UpdateOptions{APIURL: gh.URL + "/releases", Client: g.srv.Client(), PublicKey: k.pub, GOOS: "linux",
			Exe: filepath.Join(app, "lemi-core"), NoWaitCore: true}
	})
	enHello := func(kind string) map[string]any {
		return mustCall(t, c, "core.hello", map[string]any{"ui": "linux", "ui_version": "0.1", "os_version": "test", "lang": "en", "theme": "light",
			"install_kind": kind})
	}
	enHello("tarball")
	dir := t.TempDir()

	t.Run("参数与本机文件", func(t *testing.T) {
		callErr(t, c, "no.such_method", nil, "bad_request")
		callErr(t, c, "core.hello", map[string]any{"ui": "beos"}, "bad_request")
		callErr(t, c, "core.settings.set", map[string]any{"zoom": "big"}, "bad_request")
		callErr(t, c, "file.read_text", []int{1}, "bad_request")
		callErr(t, c, "file.read_text", map[string]any{"path": "relative.sql"}, "bad_request")
		callErr(t, c, "file.read_text", map[string]any{"path": filepath.Join(dir, "missing.sql")}, "io_error")
		callErr(t, c, "file.write_text", map[string]any{"path": dir, "text": "select 1"}, "io_error")
		callErr(t, c, "qr.encode", map[string]any{"text": ""}, "bad_request")
		callErr(t, c, "qr.encode", map[string]any{"text": strings.Repeat("x", 5000)}, "bad_request")
		callErr(t, c, "api", map[string]any{"server": "local", "method": "GET", "path": "/x"}, "bad_request")
		callErr(t, c, "service.set", map[string]any{"listen": "bad"}, "bad_request")
		callErr(t, c, "service.create_admin", map[string]any{"username": "boss", "password": "short"}, "bad_request")
		callErr(t, c, "service.create_admin", map[string]any{"username": "x", "password": adminPassword}, "bad_request")
	})

	t.Run("服务端的错误原样转发", func(t *testing.T) {
		// 本机内核（服务端）的说明不随界面语言变：英文界面与中文界面拿到的完全一样
		get := func() *rpctest.Error {
			_, err := c.Call(ctxT(t), "api", map[string]any{"server": "local", "method": "GET", "path": "/api/v1/connections/no-such-connection"})
			if err == nil {
				t.Fatal("不存在的连接应失败")
			}
			return rpcErr(t, err)
		}
		en := get()
		mustCall(t, c, "core.settings.set", map[string]any{"lang": "zh-CN"})
		zh := get()
		mustCall(t, c, "core.settings.set", map[string]any{"lang": "en"})
		if en.Code != zh.Code || en.Message != zh.Message || en.Message == "" {
			t.Fatalf("服务端的错误不应翻译：英文界面 %+v，中文界面 %+v", en, zh)
		}
	})

	t.Run("服务器管理与证书", func(t *testing.T) {
		callErr(t, c, "servers.add", map[string]any{"name": "x", "url": "ftp://example.com"}, "bad_request")
		callErr(t, c, "servers.add", map[string]any{"name": "x", "url": "http://" + closedAddr(t)}, "server_offline")
		callErr(t, c, "servers.trust", map[string]any{"url": "https://" + closedAddr(t), "fingerprint": "md5"}, "bad_request")
		callErr(t, c, "servers.login", map[string]any{"id": "no-such-server", "username": "a", "password": "b"}, "server_unknown")
		// 自签名证书：message 与 extra.reason 都是英文
		ts := httptest.NewUnstartedServer(http.NotFoundHandler())
		ts.Config.ErrorLog = log.New(io.Discard, "", 0) // 客户端拒绝证书时服务端的握手失败日志
		ts.StartTLS()
		defer ts.Close()
		e := callErr(t, c, "servers.add", map[string]any{"name": "x", "url": ts.URL}, "tls_untrusted")
		var extra map[string]any
		_ = json.Unmarshal(e.Extra, &extra)
		englishOnly(t, "tls_untrusted 的 extra.reason", extra["reason"])
		if !strings.HasPrefix(extra["fingerprint"].(string), "SHA256:") {
			t.Fatalf("extra 里应有指纹：%v", extra)
		}
	})

	t.Run("远程服务器断线的状态说明", func(t *testing.T) {
		rk := startRemote(t, false)
		px := newFlakyProxy(t, rk.url)
		r := mustCall(t, c, "servers.add", map[string]any{"name": "remote", "url": px.url()})
		id := r["server"].(map[string]any)["id"].(string)
		loginAdmin(t, c, id)
		after := c.LastSeq()
		px.cut()
		st := waitState(t, c, id, "offline", after)
		englishOnly(t, "server.state 的 error", st["error"])
		for _, s := range mustCall(t, c, "servers.list", nil)["servers"].([]any) {
			if s := s.(map[string]any); s["id"] == id {
				englishOnly(t, "servers.list 的 error", s["error"])
			}
		}
		// 改成中文：快照里同一个说明给出中文
		mustCall(t, c, "core.settings.set", map[string]any{"lang": "zh-CN"})
		for _, s := range mustCall(t, c, "servers.list", nil)["servers"].([]any) {
			if s := s.(map[string]any); s["id"] == id && !cjkText.MatchString(s["error"].(string)) {
				t.Fatalf("中文界面的 error 应是中文：%v", s["error"])
			}
		}
		mustCall(t, c, "core.settings.set", map[string]any{"lang": "en"})
		mustCall(t, c, "servers.remove", map[string]any{"id": id})
	})

	t.Run("在线升级", func(t *testing.T) {
		name := "Lemi-0.2.0-linux-" + arch + "-portable.tar.gz"
		pkg := tarGzOf(t, []archiveEntry{{"Lemi", []byte("ui"), 0o755}, {"lemi-core", []byte("core"), 0o755}})
		// 联网检查失败（GitHub 限流）：refresh 回错误；之后的 update.check 里 error 与 reason 是英文
		limited.Store(true)
		callErr(t, c, "update.check", map[string]any{"refresh": true}, "update_failed")
		chk := mustCall(t, c, "update.check", nil)
		englishOnly(t, "update.check 的 error", chk["error"])
		englishOnly(t, "update.check 的 reason", chk["reason"])
		mustCall(t, c, "core.settings.set", map[string]any{"lang": "zh-CN"})
		if chk := mustCall(t, c, "update.check", nil); !cjkText.MatchString(chk["reason"].(string)) {
			t.Fatalf("中文界面的 reason 应是中文：%v", chk["reason"])
		}
		mustCall(t, c, "core.settings.set", map[string]any{"lang": "en"})
		limited.Store(false)

		// 签名不是官方的：update.download 拒绝
		k.publish(g, "0.2.0", map[string][]byte{name: pkg})
		other := newReleaseKit(t)
		g.edit(func(f map[string][]byte) {
			f[selfupdate.SigName] = selfupdate.SignSums(other.priv, f[selfupdate.SumsName])
		})
		c2, _ := startCore(t, t.TempDir(), func(o *desktop.Options) {
			o.Lang = "en"
			o.Update = desktop.UpdateOptions{APIURL: gh.URL + "/releases", Client: g.srv.Client(), PublicKey: k.pub, GOOS: "linux",
				Exe: filepath.Join(app, "lemi-core"), NoWaitCore: true}
		})
		mustCall(t, c2, "core.hello", map[string]any{"ui": "linux", "lang": "en", "install_kind": "tarball"})
		if chk := mustCall(t, c2, "update.check", map[string]any{"refresh": true}); chk["can_install"] != true {
			t.Fatalf("检查更新：%v", chk)
		}
		callErr(t, c2, "update.download", nil, "update_bad_signature")

		// 不能在线安装的原因（开发版没有报告安装方式）：reason 与 update.download 的错误是英文
		mustCall(t, c2, "core.hello", map[string]any{"ui": "linux", "lang": "en"})
		chk = mustCall(t, c2, "update.check", nil)
		if chk["can_install"] != false {
			t.Fatalf("开发版不能在线升级：%v", chk)
		}
		englishOnly(t, "开发版的 reason", chk["reason"])
		callErr(t, c2, "update.download", nil, "update_unavailable")
		callErr(t, c2, "update.apply", map[string]any{"path": filepath.Join(dir, "x.tar.gz")}, "update_unavailable")
	})
}
