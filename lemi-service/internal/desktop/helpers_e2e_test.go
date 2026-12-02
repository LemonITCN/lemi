package desktop_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/app"
	"github.com/LemonITCN/lemi/lemi-service/internal/config"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
	"github.com/LemonITCN/lemi/lemi-service/internal/desktop/rpctest"
)

const adminPassword = "Lemi-Strong-2026"

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// startCore 在进程内起一个核心并握手。
func startCore(t *testing.T, dir string, mod func(*desktop.Options)) (*rpctest.Client, func() error) {
	t.Helper()
	opts := desktop.Options{DataDir: dir, Lang: "zh-CN", Hostname: "test-host"}
	if mod != nil {
		mod(&opts)
	}
	c, wait := rpctest.StartCore(t, opts)
	return c, wait
}

func hello(t *testing.T, c *rpctest.Client) map[string]any {
	t.Helper()
	var out map[string]any
	if err := c.CallInto(ctxT(t), "core.hello", map[string]any{"ui": "macos", "ui_version": "0.1", "os_version": "macOS 15.1", "lang": "zh-CN", "theme": "light",
		"metrics": map[string]any{"font": "SF", "size": 12}}, &out); err != nil {
		t.Fatalf("core.hello：%v", err)
	}
	return out
}

func mustCall(t *testing.T, c *rpctest.Client, method string, params any) map[string]any {
	t.Helper()
	var out map[string]any
	if err := c.CallInto(ctxT(t), method, params, &out); err != nil {
		t.Fatalf("%s：%v", method, err)
	}
	return out
}

func rpcErr(t *testing.T, err error) *rpctest.Error {
	t.Helper()
	var e *rpctest.Error
	if !errors.As(err, &e) {
		t.Fatalf("应返回 RPC 错误，实际：%v", err)
	}
	return e
}

// api 调接口，返回响应体。
func api(t *testing.T, c *rpctest.Client, server, method, path string, body any) map[string]any {
	t.Helper()
	p := map[string]any{"server": server, "method": method, "path": path}
	if body != nil {
		p["body"] = body
	}
	var out struct {
		Status int            `json:"status"`
		Body   map[string]any `json:"body"`
	}
	if err := c.CallInto(ctxT(t), "api", p, &out); err != nil {
		t.Fatalf("api %s %s：%v", method, path, err)
	}
	return out.Body
}

func apiErr(t *testing.T, c *rpctest.Client, server, method, path string, body any) *rpctest.Error {
	t.Helper()
	p := map[string]any{"server": server, "method": method, "path": path}
	if body != nil {
		p["body"] = body
	}
	_, err := c.Call(ctxT(t), "api", p)
	if err == nil {
		t.Fatalf("api %s %s 应失败", method, path)
	}
	return rpcErr(t, err)
}

// waitState 等某台服务器进入某状态。
func waitState(t *testing.T, c *rpctest.Client, server, state string, after int) map[string]any {
	t.Helper()
	ev, err := c.WaitEvent(ctxT(t), "server.state", after, func(p json.RawMessage) bool {
		var s struct {
			Server string `json:"server"`
			State  string `json:"state"`
		}
		_ = json.Unmarshal(p, &s)
		return s.Server == server && s.State == state
	})
	if err != nil {
		t.Fatalf("等服务器 %s 进入 %s：%v", server, state, err)
	}
	var m map[string]any
	_ = json.Unmarshal(ev.P, &m)
	return m
}

// remoteKernel 是测试里的「远程服务器」：第二个完整内核（按环境变量方式建好实例管理员）。
type remoteKernel struct {
	app   *app.App
	url   string
	admin *accounts.User
	hs    *http.Server
	cert  atomic.Pointer[tls.Certificate]
}

func startRemote(t *testing.T, withTLS bool) *remoteKernel {
	t.Helper()
	dir := t.TempDir()
	cfg, err := config.Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	cfg.AdminUsername, cfg.AdminPassword = "admin", adminPassword
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := app.Open(context.Background(), cfg, app.Options{Log: log})
	if err != nil {
		t.Fatal(err)
	}
	bg, cancel := context.WithCancel(context.Background())
	wait := a.Start(bg)
	rk := &remoteKernel{app: a}
	rk.admin, _ = a.Accounts.UserByName(context.Background(), "admin")
	if withTLS {
		c := selfSigned(t, "lemi-a")
		rk.cert.Store(&c)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		tln := tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
			GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return rk.cert.Load(), nil }})
		rk.hs = &http.Server{Handler: a.Web.Handler(), ReadHeaderTimeout: 10 * time.Second}
		go func() { _ = rk.hs.Serve(tln) }()
		rk.url = "https://" + ln.Addr().String()
		t.Cleanup(func() {
			a.Hub.CloseNetwork()
			ctx, c := context.WithTimeout(context.Background(), 5*time.Second)
			defer c()
			_ = rk.hs.Shutdown(ctx)
			cancel()
			wait()
			a.Close()
		})
		return rk
	}
	srv := httptest.NewServer(a.Web.Handler())
	rk.url = srv.URL
	t.Cleanup(func() {
		a.Hub.CloseNetwork()
		srv.CloseClientConnections()
		srv.Close()
		cancel()
		wait()
		a.Close()
	})
	return rk
}

// selfSigned 生成一张 127.0.0.1 的自签名证书。
func selfSigned(t *testing.T, cn string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}
