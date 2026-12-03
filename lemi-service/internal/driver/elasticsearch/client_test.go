package elasticsearch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
)

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

const rootJSON = `{"name":"n1","cluster_name":"c","cluster_uuid":"u","version":{"number":"8.17.4","build_flavor":"default"},"tagline":"You Know, for Search"}`

func fakeES(t *testing.T, tls bool, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	var ts *httptest.Server
	if tls {
		ts = httptest.NewTLSServer(h)
	} else {
		ts = httptest.NewServer(h)
	}
	t.Cleanup(ts.Close)
	return ts
}

func openFake(t *testing.T, params map[string]any) (*Conn, error) {
	t.Helper()
	c, err := (&Driver{}).Open(context.Background(), &driver.ConnConfig{Params: params, Dialer: netdial.New(netdial.Config{})})
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { c.Close() })
	return c.(*Conn), nil
}

// 多地址：第一个地址连不上（拒绝连接）时换下一个；只读请求遇到 503 换地址，写请求不重试。
func TestClientFailover(t *testing.T) {
	var hits atomic.Int64
	good := fakeES(t, false, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(rootJSON))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	var busyHits atomic.Int64
	busy := fakeES(t, false, func(w http.ResponseWriter, r *http.Request) {
		busyHits.Add(1)
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(rootJSON))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	// 一个肯定连不上的地址：监听后马上关闭
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := l.Addr().String()
	l.Close()
	c, err := openFake(t, map[string]any{"hosts": "http://" + dead + "\n" + good.URL, "auth": "none"})
	if err != nil {
		t.Fatalf("第一个地址连不上时应换第二个：%v", err)
	}
	for i := 0; i < 4; i++ {
		if err := c.Ping(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if hits.Load() < 5 {
		t.Fatalf("请求应都落到可用的地址：%d", hits.Load())
	}
	// 只读请求遇到 503 换下一个地址
	c2, err := openFake(t, map[string]any{"hosts": busy.URL + "," + good.URL, "auth": "none"})
	if err != nil {
		t.Fatal(err)
	}
	before := hits.Load()
	for i := 0; i < 3; i++ {
		resp, err := c2.request(context.Background(), &esapi.Request{Method: http.MethodGet, Path: []string{"_cat", "health"}, Idempotent: true})
		if err != nil || resp.Status != 200 {
			t.Fatalf("只读请求应换到可用的地址：%v %v", resp, err)
		}
	}
	if hits.Load()-before != 3 {
		t.Fatalf("三次只读请求都应由可用的地址回答：%d", hits.Load()-before)
	}
	// 写请求不重试：落到忙的地址就返回 503
	c3, err := openFake(t, map[string]any{"hosts": busy.URL, "auth": "none"})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c3.request(context.Background(), &esapi.Request{Method: http.MethodPost, Path: []string{"a", "_doc"}, Body: []byte(`{}`)})
	if err != nil || resp.Status != http.StatusServiceUnavailable {
		t.Fatalf("写请求不应重试：%v %v", resp, err)
	}
}

// 认证头、请求头与证书校验方式。
func TestClientAuthAndTLS(t *testing.T) {
	var gotAuth, gotUA, gotOpaque atomic.Value
	ts := fakeES(t, true, func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		gotUA.Store(r.Header.Get("User-Agent"))
		gotOpaque.Store(r.Header.Get("X-Opaque-Id"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(rootJSON))
	})
	certPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}))
	// 系统 CA 校验自签名证书失败
	if _, err := openFake(t, map[string]any{"hosts": ts.URL, "auth": "none"}); err == nil {
		t.Fatal("自签名证书在系统 CA 校验下应失败")
	}
	// 自定义 CA
	c, err := openFake(t, map[string]any{"hosts": ts.URL, "auth": "basic", "username": "u", "password": "p", "tls_mode": "ca", "tls_ca": certPEM})
	if err != nil {
		t.Fatalf("自定义 CA 应通过：%v", err)
	}
	if gotAuth.Load() != "Basic dTpw" || !strings.HasPrefix(gotUA.Load().(string), "Lemi/") {
		t.Fatalf("认证头或 UA 不对：%v %v", gotAuth.Load(), gotUA.Load())
	}
	s, _ := c.OpenSession(context.Background(), "abc", driver.SessionOptions{})
	_, _ = s.Exec(context.Background(), "GET /", nil, 1)
	s.Close()
	if !strings.HasPrefix(gotOpaque.Load().(string), "lemi-abc-") {
		t.Fatalf("控制台请求应带 X-Opaque-Id：%v", gotOpaque.Load())
	}
	// 指纹：对的通过，错的拒绝
	sum := sha256Hex(ts.Certificate().Raw)
	if _, err := openFake(t, map[string]any{"hosts": ts.URL, "auth": "api_key", "api_key": "id:key", "tls_mode": "fingerprint", "tls_fingerprint": strings.ToUpper(sum)}); err != nil {
		t.Fatalf("指纹正确应通过：%v", err)
	}
	if gotAuth.Load() != "ApiKey aWQ6a2V5" {
		t.Fatalf("id:api_key 应编码成 Base64：%v", gotAuth.Load())
	}
	if _, err := openFake(t, map[string]any{"hosts": ts.URL, "auth": "none", "tls_mode": "fingerprint", "tls_fingerprint": strings.Repeat("ab", 32)}); err == nil {
		t.Fatal("指纹不对应拒绝")
	}
	if _, err := openFake(t, map[string]any{"hosts": ts.URL, "auth": "bearer", "bearer_token": "tok", "tls_mode": "insecure"}); err != nil || gotAuth.Load() != "Bearer tok" {
		t.Fatalf("不校验证书与 Bearer：%v %v", err, gotAuth.Load())
	}
	if _, err := openFake(t, map[string]any{"hosts": ts.URL, "tls_mode": "fingerprint", "tls_fingerprint": "xyz"}); err == nil {
		t.Fatal("指纹格式不对应报错")
	}
	// 只读池用只读 Key
	ro, err := (&Driver{}).Open(context.Background(), &driver.ConnConfig{Params: map[string]any{"hosts": ts.URL, "auth": "basic", "username": "u", "password": "p",
		"tls_mode": "insecure", "ro_api_key": "ro:key"}, ReadOnlyPool: true, Dialer: netdial.New(netdial.Config{})})
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	_ = ro.Ping(context.Background())
	if gotAuth.Load() != "ApiKey cm86a2V5" {
		t.Fatalf("只读池应用只读 Key：%v", gotAuth.Load())
	}
}

func TestOpenRejectsNonES(t *testing.T) {
	ts := fakeES(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"hello":"world"}`))
	})
	if _, err := openFake(t, map[string]any{"hosts": ts.URL, "auth": "none"}); err == nil || !strings.Contains(err.Error(), "不像是") {
		t.Fatalf("不是 ES 应报错：%v", err)
	}
	old := fakeES(t, false, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":{"number":"6.8.23"}}`))
	})
	if _, err := openFake(t, map[string]any{"hosts": old.URL, "auth": "none"}); err == nil || !strings.Contains(err.Error(), "7.10") {
		t.Fatalf("太老的版本应拒绝：%v", err)
	}
	unauth := fakeES(t, false, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	if _, err := openFake(t, map[string]any{"hosts": unauth.URL, "auth": "none"}); err == nil || !strings.Contains(err.Error(), "认证失败") {
		t.Fatalf("401 应报认证失败：%v", err)
	}
}
