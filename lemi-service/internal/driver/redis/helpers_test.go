package redis

import (
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
	goredis "github.com/redis/go-redis/v9"
)

// 集成测试连真实服务器：testdata/docker-redis.sh up 启动容器并打印下面的环境变量（CI 同样）。
//
//	LEMI_TEST_REDIS            名称=主机:端口,…（单机，带口令）
//	LEMI_TEST_REDIS_PASSWORD   单机的口令
//	LEMI_TEST_REDIS_CLUSTER    集群种子节点，逗号分隔
//	LEMI_TEST_REDIS_SENTINEL   主节点名@哨兵地址

type target struct {
	name string
	host string
	port int
}

func (t target) addr() string { return net.JoinHostPort(t.host, strconv.Itoa(t.port)) }

func standaloneTargets(t *testing.T) []target {
	t.Helper()
	spec := os.Getenv("LEMI_TEST_REDIS")
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_REDIS（见 testdata/docker-redis.sh）")
	}
	var out []target
	for _, kv := range strings.Split(spec, ",") {
		name, addr, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok {
			t.Fatalf("LEMI_TEST_REDIS 格式不对：%s", kv)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := strconv.Atoi(port)
		out = append(out, target{name: name, host: host, port: p})
	}
	return out
}

func testPassword() string { return os.Getenv("LEMI_TEST_REDIS_PASSWORD") }

func testDialer() *netdial.Dialer { return netdial.New(netdial.Config{}) }

// openParams 用表单参数打开一组连接池。
func openParams(t *testing.T, params map[string]any, readOnlyPool bool) *Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := (&Driver{}).Open(ctx, &driver.ConnConfig{ID: "t", Params: params, Dialer: testDialer(), ReadOnlyPool: readOnlyPool})
	if err != nil {
		t.Fatalf("打开连接失败：%v", err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn.(*Conn)
}

func standaloneParams(tg target, extra map[string]any) map[string]any {
	p := map[string]any{"mode": "standalone", "host": tg.host, "port": float64(tg.port), "password": testPassword()}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

// raw 直连服务器的客户端（准备数据、核对结果）。
func raw(t *testing.T, tg target, db int) *goredis.Client {
	t.Helper()
	cl := goredis.NewClient(&goredis.Options{Addr: tg.addr(), Password: testPassword(), DB: db, Protocol: 3, DisableIdentity: true})
	t.Cleanup(func() { cl.Close() })
	return cl
}

// exec 在会话里执行一条命令，必须成功。
func exec(t *testing.T, s driver.QuerySession, stmt string) *driver.Result {
	t.Helper()
	res, err := s.Exec(context.Background(), stmt, nil, 100)
	if err != nil {
		t.Fatalf("%s：%v", stmt, err)
	}
	return res
}

func execErr(t *testing.T, s driver.QuerySession, stmt string) error {
	t.Helper()
	_, err := s.Exec(context.Background(), stmt, nil, 100)
	if err == nil {
		t.Fatalf("%s 应该失败", stmt)
	}
	return err
}

func nodeNames(nodes []driver.NavNode) []string {
	out := make([]string, len(nodes))
	for i, n := range nodes {
		out[i] = n.Kind + ":" + n.Name
	}
	return out
}

func strCell(t *testing.T, v any) string {
	t.Helper()
	switch x := v.(type) {
	case string:
		return x
	case driver.TruncValue:
		return x.Text
	}
	t.Fatalf("不是字符串单元格：%#v", v)
	return ""
}
