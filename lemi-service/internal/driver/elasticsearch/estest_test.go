package elasticsearch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
)

// 真实服务器的集成测试：LEMI_TEST_ES 列出要测的集群，分号分隔的「名称=地址」，例如
//
//	es8=http://127.0.0.1:19281;es7=http://127.0.0.1:19271;es8sec=https://elastic:口令@127.0.0.1:19282?tls=insecure;os2=http://127.0.0.1:19291
//
// 地址里的用户名口令按 basic 认证，查询参数 tls 为证书校验方式（insecure / fingerprint:<指纹>）。没有设置时跳过。

type esTarget struct {
	name   string
	params map[string]any
	// secured 带认证（开启了安全功能）
	secured bool
}

func esTargets(t *testing.T) []esTarget {
	t.Helper()
	spec := strings.TrimSpace(os.Getenv("LEMI_TEST_ES"))
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_ES，跳过 Elasticsearch 集成测试")
	}
	var out []esTarget
	for _, part := range strings.Split(spec, ";") {
		name, raw, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("LEMI_TEST_ES 里的地址不正确：%s", raw)
		}
		p := map[string]any{"hosts": u.Scheme + "://" + u.Host, "auth": "none"}
		tg := esTarget{name: name, params: p}
		if u.User != nil {
			pw, _ := u.User.Password()
			p["auth"], p["username"], p["password"] = "basic", u.User.Username(), pw
			tg.secured = true
		}
		if tls := u.Query().Get("tls"); tls != "" {
			mode, fp, _ := strings.Cut(tls, ":")
			p["tls_mode"] = mode
			if fp != "" {
				p["tls_fingerprint"] = fp
			}
		}
		out = append(out, tg)
	}
	return out
}

func openES(t *testing.T, params map[string]any, ro bool) *Conn {
	t.Helper()
	cfg := &driver.ConnConfig{ID: "test", Params: params, Dialer: netdial.New(netdial.Config{}), ReadOnlyPool: ro}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := (&Driver{}).Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c.(*Conn)
}

// randName 测试对象的名称前缀（小写，不同测试之间不冲突）。
func randName(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

// mustExec 在会话里执行一条请求，出错即失败。
func mustExec(t *testing.T, s driver.QuerySession, stmt string) *driver.Result {
	t.Helper()
	res, err := s.Exec(context.Background(), stmt, nil, 500)
	if err != nil {
		t.Fatalf("%s：%v", strings.SplitN(stmt, "\n", 2)[0], err)
	}
	return res
}

func openSession(t *testing.T, c *Conn, ro bool) driver.QuerySession {
	t.Helper()
	s, err := c.OpenSession(context.Background(), randName("s"), driver.SessionOptions{ReadOnly: ro, Timeout: 60})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// cleanup 测试结束时删掉前缀开头的索引、数据流与模板。
func cleanup(t *testing.T, c *Conn, prefix string) {
	t.Cleanup(func() { dropPrefix(c, prefix) })
}

// dropPrefix 删掉名称以 prefix 开头的数据流、索引与模板（ES 8 默认不允许通配删除，逐个按名字删）。
func dropPrefix(c *Conn, prefix string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if r, err := c.resolve(ctx, prefix+"*", "all"); err == nil {
		for _, d := range r.DataStreams {
			_ = c.callPath(ctx, "DELETE", []string{"_data_stream", d.Name}, nil, nil, nil)
		}
		for _, x := range r.Indices {
			if x.DataStream == "" {
				_ = c.callPath(ctx, "DELETE", []string{x.Name}, nil, nil, nil)
			}
		}
	}
	if list, err := c.templates(ctx, false); err == nil {
		for _, t := range list {
			if strings.HasPrefix(t.Name, prefix) {
				_ = c.callPath(ctx, "DELETE", []string{templateAPI(t.Kind), t.Name}, nil, nil, nil)
			}
		}
	}
}

func colIndex(res *driver.Result, name string) int {
	for i, c := range res.Columns {
		if c.Name == name {
			return i
		}
	}
	return -1
}
