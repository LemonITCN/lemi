package redis_test

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"math/rand"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	rdump "github.com/LemonITCN/lemi/lemi-service/internal/datadump/redis"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	redisdrv "github.com/LemonITCN/lemi/lemi-service/internal/driver/redis"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
	goredis "github.com/redis/go-redis/v9"
)

// 连真实服务器（internal/driver/redis/testdata/docker-redis.sh up）：
//   - DUMP 解码：每种类型的每种编码，与命令读出来的值逐项比对
//   - .lemiredis 与命令文本的导出、还原往返（同一台服务器换库；Redis 8 的备份还原到 6 / 7 / Valkey 8 走按类型重建）
//   - 还原校验、截断与篡改的文件

type server struct {
	name string
	addr string
}

func servers(t *testing.T) []server {
	t.Helper()
	spec := os.Getenv("LEMI_TEST_REDIS")
	if spec == "" {
		t.Skip("没有设置 LEMI_TEST_REDIS（见 internal/driver/redis/testdata/docker-redis.sh）")
	}
	var out []server
	for _, kv := range strings.Split(spec, ",") {
		name, addr, _ := strings.Cut(kv, "=")
		out = append(out, server{name, addr})
	}
	return out
}

func rawClient(t *testing.T, s server, db int) *goredis.Client {
	t.Helper()
	cl := goredis.NewClient(&goredis.Options{Addr: s.addr, Password: os.Getenv("LEMI_TEST_REDIS_PASSWORD"), DB: db, Protocol: 3, DisableIdentity: true})
	t.Cleanup(func() { cl.Close() })
	return cl
}

func keyspace(t *testing.T, s server) rdump.Keyspace {
	t.Helper()
	host, port, _ := net.SplitHostPort(s.addr)
	p, _ := strconv.Atoi(port)
	conn, err := (&redisdrv.Driver{}).Open(context.Background(), &driver.ConnConfig{
		Params: map[string]any{"mode": "standalone", "host": host, "port": float64(p), "password": os.Getenv("LEMI_TEST_REDIS_PASSWORD")},
		Dialer: netdial.New(netdial.Config{})})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn.(rdump.Keyspace)
}

func atLeast(t *testing.T, cl *goredis.Client, major, minor int) bool {
	t.Helper()
	info, err := cl.Info(context.Background(), "server").Result()
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(info, "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "redis_version:"); ok {
			parts := strings.Split(v, ".")
			ma, _ := strconv.Atoi(parts[0])
			mi, _ := strconv.Atoi(parts[1])
			return ma > major || (ma == major && mi >= minor)
		}
	}
	return false
}

func hasJSON(cl *goredis.Client) bool {
	ctx := context.Background()
	err := cl.Do(ctx, "JSON.SET", "__probe", "$", "1").Err()
	cl.Del(ctx, "__probe")
	return err == nil
}

// seed 准备覆盖各种编码的数据（小的 listpack / ziplist / intset，大的 quicklist / hashtable / skiplist，流的多个节点与删除标记）。
func seed(t *testing.T, cl *goredis.Client, fieldTTL, withJSON bool) {
	t.Helper()
	ctx := context.Background()
	if err := cl.FlushDB(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewSource(42))
	randBytes := func(n int) string {
		b := make([]byte, n)
		r.Read(b)
		return string(b)
	}
	p := cl.Pipeline()
	p.Set(ctx, "s:int", "12345", 0)
	p.Set(ctx, "s:neg", "-9223372036854775808", 0)
	p.Set(ctx, "s:short", "hello", 0)
	p.Set(ctx, "s:long", strings.Repeat("abcdefgh", 1000), 0) // LZF 压缩
	p.Set(ctx, "s:bin", randBytes(1000), 0)
	p.Set(ctx, "s:big", randBytes(3<<20), 0) // 大键
	p.Set(ctx, "s:empty", "", 0)
	p.Set(ctx, "s:ttl", "v", time.Hour)
	p.Set(ctx, "\xff\x00k", "\x00\x01", 0)
	p.RPush(ctx, "l:small", "a", "1", "-1", "9223372036854775807", "-9223372036854775808", "4096", "-4097", "8388608", "", "中文")
	var big []any
	for i := 0; i < 20000; i++ {
		big = append(big, fmt.Sprintf("item-%d", i))
	}
	p.RPush(ctx, "l:big", big...)
	var ints []any
	for i := -50; i < 50; i++ {
		ints = append(ints, i*1000)
	}
	p.SAdd(ctx, "set:ints", ints...)
	p.SAdd(ctx, "set:small", "a", "b", "c", "中", "\x00\xff")
	var members []any
	for i := 0; i < 2000; i++ {
		members = append(members, fmt.Sprintf("m%05d", i))
	}
	p.SAdd(ctx, "set:big", members...)
	p.ZAdd(ctx, "z:small", goredis.Z{Score: math.Inf(-1), Member: "ninf"}, goredis.Z{Score: math.Inf(1), Member: "pinf"},
		goredis.Z{Score: 0.1, Member: "tenth"}, goredis.Z{Score: 1e300, Member: "huge"}, goredis.Z{Score: -2.5, Member: "neg"}, goredis.Z{Score: 7, Member: "seven"})
	var zs []goredis.Z
	for i := 0; i < 500; i++ {
		zs = append(zs, goredis.Z{Score: float64(i) / 3, Member: fmt.Sprintf("z%04d", i)})
	}
	p.ZAdd(ctx, "z:big", zs...)
	p.HSet(ctx, "h:small", "name", "alice", "age", "30", "neg", "-1", "空", "")
	var hf []any
	for i := 0; i < 1000; i++ {
		hf = append(hf, fmt.Sprintf("f%04d", i), strings.Repeat("v", i%50))
	}
	p.HSet(ctx, "h:big", hf...)
	p.HSet(ctx, "h:bin", "\xff\x00", "\x01\xfe", "k", randBytes(100))
	for i := 1; i <= 3; i++ {
		p.XAdd(ctx, &goredis.XAddArgs{Stream: "x:small", ID: fmt.Sprintf("%d-0", i), Values: []any{"a", strconv.Itoa(i), "b", "x"}})
	}
	for i := 1; i <= 250; i++ {
		vals := []any{"type", "t" + strconv.Itoa(i%3), "n", strconv.Itoa(i)}
		if i%7 == 0 {
			vals = append(vals, "extra", "e")
		}
		p.XAdd(ctx, &goredis.XAddArgs{Stream: "x:big", ID: fmt.Sprintf("1000-%d", i), Values: vals})
	}
	p.XGroupCreateMkStream(ctx, "x:empty", "g", "$")
	if _, err := p.Exec(ctx); err != nil {
		t.Fatal(err)
	}
	cl.XDel(ctx, "x:big", "1000-5", "1000-6", "1000-200")
	cl.XAdd(ctx, &goredis.XAddArgs{Stream: "x:drained", ID: "5-1", Values: []any{"a", "1"}})
	cl.XDel(ctx, "x:drained", "5-1")
	cl.XGroupCreate(ctx, "x:big", "g1", "0")
	cl.XGroupCreate(ctx, "x:big", "g2", "1000-100")
	cl.XReadGroup(ctx, &goredis.XReadGroupArgs{Group: "g1", Consumer: "c1", Streams: []string{"x:big", ">"}, Count: 3})
	cl.XAck(ctx, "x:big", "g1", "1000-1")
	cl.XGroupCreateConsumer(ctx, "x:big", "g2", "idle")
	// 8.6+：幂等写入（IDMP）的设置与跟踪记录；8.8+：XNACK 放回组里的消息（RDB 类型 27）。老版本上第一条就报错，不会建出键
	if cl.Do(ctx, "XADD", "x:idmp", "IDMP", "p1", "i1", "*", "a", "1").Err() == nil {
		cl.Do(ctx, "XCFGSET", "x:idmp", "IDMP-DURATION", "300", "IDMP-MAXSIZE", "50")
		cl.Do(ctx, "XADD", "x:idmp", "IDMP", "p1", "i2", "*", "a", "2")
		cl.Do(ctx, "XADD", "x:idmp", "IDMP", "p2", "i1", "*", "a", "3")
		cl.Do(ctx, "XADD", "x:idmp", "IDMP", "p1", "i2", "*", "a", "4") // 重复的生产者消息，不会写入
		cl.XGroupCreate(ctx, "x:idmp", "g", "0")
		got := cl.XReadGroup(ctx, &goredis.XReadGroupArgs{Group: "g", Consumer: "c1", Streams: []string{"x:idmp", ">"}, Count: 2}).Val()
		if len(got) == 1 && len(got[0].Messages) > 0 {
			cl.Do(ctx, "XNACK", "x:idmp", "g", "SILENT", "IDS", "1", got[0].Messages[0].ID)
		}
	}
	if fieldTTL {
		cl.HSet(ctx, "h:ttl", "a", "1", "b", "2", "c", "3")
		cl.Do(ctx, "HEXPIRE", "h:ttl", "3600", "FIELDS", "2", "a", "b")
		var many []any
		for i := 0; i < 300; i++ {
			many = append(many, fmt.Sprintf("f%d", i), "v")
		}
		cl.HSet(ctx, "h:ttl:big", many...)
		cl.Do(ctx, "HPEXPIRE", "h:ttl:big", "7200000", "FIELDS", "3", "f1", "f2", "f3")
	}
	if withJSON {
		if err := cl.Do(ctx, "JSON.SET", "j:doc", "$", `{"a":1,"b":[true,null,"x"],"c":{"d":1.5}}`).Err(); err != nil {
			t.Fatal(err)
		}
	}
}

// logical 用命令读出一个键的值，与解码结果比对。
func checkDecoded(t *testing.T, cl *goredis.Client, key string) {
	t.Helper()
	ctx := context.Background()
	payload, err := cl.Dump(ctx, key).Bytes()
	if err != nil {
		t.Fatalf("%q：%v", key, err)
	}
	v, err := rdump.DecodeDump(payload)
	if err != nil {
		t.Fatalf("%q 解码失败（编码 %s）：%v", key, cl.ObjectEncoding(ctx, key).Val(), err)
	}
	where := fmt.Sprintf("%q（编码 %s，RDB 类型 %d）", key, cl.ObjectEncoding(ctx, key).Val(), v.Encoding)
	switch typ := cl.Type(ctx, key).Val(); typ {
	case "string":
		if s := cl.Get(ctx, key).Val(); v.Type != "string" || string(v.Str) != s {
			t.Fatalf("%s 字符串不一致", where)
		}
	case "list":
		want := cl.LRange(ctx, key, 0, -1).Val()
		if v.Type != "list" || len(v.List) != len(want) {
			t.Fatalf("%s 列表长度不一致：%d / %d", where, len(v.List), len(want))
		}
		for i := range want {
			if string(v.List[i]) != want[i] {
				t.Fatalf("%s 第 %d 个元素不一致：%q / %q", where, i, v.List[i], want[i])
			}
		}
	case "set":
		want := cl.SMembers(ctx, key).Val()
		got := make([]string, len(v.Set))
		for i, m := range v.Set {
			got[i] = string(m)
		}
		sort.Strings(want)
		sort.Strings(got)
		if v.Type != "set" || strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("%s 集合不一致", where)
		}
	case "zset":
		want := cl.ZRangeWithScores(ctx, key, 0, -1).Val()
		got := map[string]float64{}
		for _, m := range v.ZSet {
			got[string(m.Member)] = m.Score
		}
		if v.Type != "zset" || len(got) != len(want) {
			t.Fatalf("%s 有序集合长度不一致", where)
		}
		for _, z := range want {
			if s, ok := got[z.Member.(string)]; !ok || s != z.Score {
				t.Fatalf("%s 成员 %v 的分数不一致：%v / %v", where, z.Member, s, z.Score)
			}
		}
	case "hash":
		want := cl.HGetAll(ctx, key).Val()
		if v.Type != "hash" || len(v.Hash) != len(want) {
			t.Fatalf("%s hash 字段数不一致：%d / %d", where, len(v.Hash), len(want))
		}
		for _, f := range v.Hash {
			if want[string(f.Field)] != string(f.Value) {
				t.Fatalf("%s 字段 %q 不一致", where, f.Field)
			}
			if f.ExpireAt > 0 {
				exp, err := cl.Do(ctx, "HPEXPIRETIME", key, "FIELDS", "1", f.Field).Slice()
				if err != nil || len(exp) != 1 || exp[0].(int64) != f.ExpireAt {
					t.Fatalf("%s 字段 %q 的过期时刻不一致：%d / %v %v", where, f.Field, f.ExpireAt, exp, err)
				}
			}
		}
	case "stream":
		msgs := cl.XRange(ctx, key, "-", "+").Val()
		s := v.Stream
		if v.Type != "stream" || len(s.Entries) != len(msgs) {
			t.Fatalf("%s 消息数不一致：%d / %d", where, len(s.Entries), len(msgs))
		}
		for i, m := range msgs {
			if s.Entries[i].ID.String() != m.ID || len(s.Entries[i].Fields) != len(m.Values) {
				t.Fatalf("%s 第 %d 条消息不一致", where, i)
			}
			for _, f := range s.Entries[i].Fields {
				if fmt.Sprint(m.Values[string(f[0])]) != string(f[1]) {
					t.Fatalf("%s 第 %d 条消息的字段 %s 不一致", where, i, f[0])
				}
			}
		}
		info := cl.XInfoStream(ctx, key).Val()
		if s.LastID.String() != info.LastGeneratedID || (s.HasMeta && (int64(s.EntriesAdded) != info.EntriesAdded || s.MaxDeletedID.String() != info.MaxDeletedEntryID)) {
			t.Fatalf("%s 流的元数据不一致：%+v / %+v", where, s, info)
		}
		groups := cl.XInfoGroups(ctx, key).Val()
		if len(groups) != len(s.Groups) {
			t.Fatalf("%s 消费组数不一致", where)
		}
		for i, g := range groups {
			dg := s.Groups[i]
			if string(dg.Name) != g.Name || dg.LastID.String() != g.LastDeliveredID || int64(len(dg.PEL)) != g.Pending || int64(len(dg.Consumers)) != g.Consumers {
				t.Fatalf("%s 消费组 %s 不一致：%+v / %+v", where, g.Name, dg, g)
			}
			// XNACK 放回组里的消息不属于任何消费者
			unowned := 0
			for _, p := range cl.XPendingExt(ctx, &goredis.XPendingExtArgs{Stream: key, Group: g.Name, Start: "-", End: "+", Count: 100000}).Val() {
				if p.Consumer == "" {
					unowned++
				}
			}
			if unowned != len(dg.Nacked) {
				t.Fatalf("%s 消费组 %s 放回的消息数不一致：%d / %d", where, g.Name, len(dg.Nacked), unowned)
			}
		}
		raw := map[string]string{}
		switch r := cl.Do(ctx, "XINFO", "STREAM", key).Val().(type) {
		case map[any]any:
			for k, v := range r {
				raw[fmt.Sprint(k)] = fmt.Sprint(v)
			}
		case []any:
			for i := 0; i+1 < len(r); i += 2 {
				raw[fmt.Sprint(r[i])] = fmt.Sprint(r[i+1])
			}
		}
		if d, ok := raw["idmp-duration"]; ok && (d != strconv.FormatUint(s.IdmpDuration, 10) || raw["idmp-maxsize"] != strconv.FormatUint(s.IdmpMaxSize, 10)) {
			t.Fatalf("%s 幂等写入设置不一致：%d/%d / %s/%s", where, s.IdmpDuration, s.IdmpMaxSize, d, raw["idmp-maxsize"])
		}
	case "ReJSON-RL":
		if v.Type != "module" || v.Module != "ReJSON-RL" {
			t.Fatalf("%s 模块类型名不对：%s", where, v.Module)
		}
	default:
		t.Fatalf("%s 没有覆盖的类型 %s", where, typ)
	}
}

func TestDecodeRealPayloads(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers(t) {
		t.Run(s.name, func(t *testing.T) {
			cl := rawClient(t, s, 5)
			seed(t, cl, atLeast(t, cl, 7, 4) && !strings.HasPrefix(s.name, "valkey"), hasJSON(cl))
			keys := cl.Keys(ctx, "*").Val() // 测试数据很少，直接用 KEYS
			if len(keys) < 20 {
				t.Fatalf("测试数据太少：%d", len(keys))
			}
			for _, k := range keys {
				checkDecoded(t, cl, k)
			}
		})
	}
}

func export(t *testing.T, ks rdump.Keyspace, commands bool, dbs ...int) ([]byte, []rdump.DBSummary) {
	t.Helper()
	var buf bytes.Buffer
	var sums []rdump.DBSummary
	var err error
	if commands {
		_, sums, _, err = rdump.WriteCommands(context.Background(), ks, &buf, rdump.ExportOptions{Databases: dbs})
	} else {
		_, sums, err = rdump.ExportLemi(context.Background(), ks, &buf, rdump.ExportOptions{Databases: dbs})
	}
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), sums
}

func restore(t *testing.T, ks rdump.Keyspace, data []byte, commands bool, mapping map[int]int) *rdump.RestoreResult {
	t.Helper()
	var res *rdump.RestoreResult
	var err error
	if commands {
		res, err = rdump.RestoreCommands(context.Background(), ks, bytes.NewReader(data), rdump.RestoreOptions{Mapping: mapping})
	} else {
		res, err = rdump.RestoreLemi(context.Background(), ks, bytes.NewReader(data), rdump.RestoreOptions{Mapping: mapping})
	}
	if err != nil {
		t.Fatalf("还原失败：%v", err)
	}
	return res
}

func digest(t *testing.T, ks rdump.Keyspace, db int) (int64, string) {
	t.Helper()
	n, h, err := rdump.DigestDB(context.Background(), ks, db)
	if err != nil {
		t.Fatal(err)
	}
	return n, h
}

// diffKeys 列出两个库里摘要不同的键（最多 10 个），给失败信息用。
func diffKeys(t *testing.T, ks1 rdump.Keyspace, db1 int, ks2 rdump.Keyspace, db2 int) string {
	t.Helper()
	ctx := context.Background()
	a, err := rdump.KeyDigestsForTest(ctx, ks1, db1)
	if err != nil {
		return err.Error()
	}
	b, err := rdump.KeyDigestsForTest(ctx, ks2, db2)
	if err != nil {
		return err.Error()
	}
	var out []string
	for k, d := range a {
		if e, ok := b[k]; !ok {
			out = append(out, fmt.Sprintf("%q 缺失", k))
		} else if e != d {
			out = append(out, fmt.Sprintf("%q 不同", k))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, fmt.Sprintf("%q 多出", k))
		}
	}
	sort.Strings(out)
	if len(out) > 10 {
		out = out[:10]
	}
	return strings.Join(out, "，")
}

func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	for _, s := range servers(t) {
		t.Run(s.name, func(t *testing.T) {
			src := rawClient(t, s, 5)
			seed(t, src, atLeast(t, src, 7, 4) && !strings.HasPrefix(s.name, "valkey"), hasJSON(src))
			ks := keyspace(t, s)
			n, h := digest(t, ks, 5)
			for _, commands := range []bool{false, true} {
				dst := rawClient(t, s, 6)
				dst.FlushDB(ctx)
				data, sums := export(t, ks, commands, 5)
				if len(sums) != 1 || sums[0].Keys != n || sums[0].Hash != h {
					t.Fatalf("导出的摘要不对：%+v（库里 %d 个键 %s）", sums, n, h)
				}
				res := restore(t, ks, data, commands, map[int]int{5: 6})
				if res.Failed != 0 || res.Keys != n {
					t.Fatalf("还原结果（命令文本=%v）：%+v", commands, res)
				}
				if n2, h2 := digest(t, ks, 6); n2 != n || h2 != h {
					t.Fatalf("还原后内容不一致（命令文本=%v）：%d %s / %d %s：%s", commands, n2, h2, n, h, diffKeys(t, ks, 5, ks, 6))
				}
				if ttl := dst.PTTL(ctx, "s:ttl").Val(); ttl <= 0 {
					t.Fatalf("TTL 没有保留（命令文本=%v）：%v", commands, ttl)
				}
				if v := dst.Get(ctx, "\xff\x00k").Val(); v != "\x00\x01" {
					t.Fatal("二进制键没有还原")
				}
				// 目标非空：同名键被覆盖、其他键保留
				dst.Set(ctx, "s:short", "changed", 0)
				dst.Set(ctx, "other", "keep", 0)
				restore(t, ks, data, commands, map[int]int{5: 6})
				if dst.Get(ctx, "s:short").Val() != "hello" || dst.Get(ctx, "other").Val() != "keep" {
					t.Fatal("覆盖还原不对")
				}
			}
			// 截断的文件
			data, _ := export(t, ks, false, 5)
			cut := data[:bytes.LastIndex(data[:len(data)-1], []byte("\n"))+1]
			if _, err := rdump.RestoreLemi(ctx, ks, bytes.NewReader(cut), rdump.RestoreOptions{Mapping: map[int]int{5: 7}}); err == nil || !strings.Contains(err.Error(), "不完整") {
				t.Fatalf("截断的文件应报错：%v", err)
			}
			cmds, _ := export(t, ks, true, 5)
			bad := bytes.Replace(cmds, []byte("SELECT 5\n"), []byte("SELECT 5\nFLUSHALL\n"), 1)
			if _, err := rdump.RestoreCommands(ctx, ks, bytes.NewReader(bad), rdump.RestoreOptions{Mapping: map[int]int{5: 7}}); err == nil || !strings.Contains(err.Error(), "FLUSHALL") {
				t.Fatalf("篡改的命令文本应被拒绝：%v", err)
			}
			if !bytes.HasPrefix(cmds, []byte("# Lemi Redis")) || !bytes.Contains(cmds, []byte("\nHSET h:small ")) || !bytes.Contains(cmds, []byte("\n# done ")) {
				t.Fatalf("命令文本的格式不对：%.300s", cmds)
			}
			rawClient(t, s, 7).FlushDB(ctx)
		})
	}
}

// Redis 8 的备份（RDB 12）还原到更老的服务器：RESTORE 报版本不兼容，解码后按类型重建。
func TestCrossVersion(t *testing.T) {
	ctx := context.Background()
	all := servers(t)
	var src *server
	for i := range all {
		if all[i].name == "8" {
			src = &all[i]
		}
	}
	if src == nil {
		t.Skip("没有 Redis 8")
	}
	sc := rawClient(t, *src, 5)
	seed(t, sc, true, false)
	sks := keyspace(t, *src)
	n, h := digest(t, sks, 5)
	data, _ := export(t, sks, false, 5)
	for _, s := range all {
		if s.name == "8" {
			continue
		}
		t.Run("8→"+s.name, func(t *testing.T) {
			dst := rawClient(t, s, 6)
			dst.FlushDB(ctx)
			ks := keyspace(t, s)
			res := restore(t, ks, data, false, map[int]int{5: 6})
			if res.Failed != 0 || res.Rebuilt == 0 {
				t.Fatalf("跨版本还原：%+v", res)
			}
			if n2, h2 := digest(t, ks, 6); n2 != n || h2 != h {
				t.Fatalf("跨版本还原后内容不一致：%d %s / %d %s（%+v）：%s", n2, h2, n, h, res, diffKeys(t, sks, 5, ks, 6))
			}
			if !strings.Contains(strings.Join(res.Warnings, " "), "PEL") {
				t.Fatalf("应提醒 PEL 没有还原：%v", res.Warnings)
			}
			dst.FlushDB(ctx)
		})
	}
}

func TestVerify(t *testing.T) {
	ctx := context.Background()
	s := servers(t)[0]
	src := rawClient(t, s, 5)
	seed(t, src, false, false)
	ks := keyspace(t, s)
	for _, commands := range []bool{false, true} {
		data, sums := export(t, ks, commands, 5)
		expect := map[int]rdump.Expect{5: {Keys: sums[0].Keys, Hash: sums[0].Hash}}
		rep, err := rdump.Verify(ctx, ks, bytes.NewReader(data), commands, expect, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Checked) != 1 || rep.Checked[0].GotKeys != sums[0].Keys || rep.Checked[0].GotHash != sums[0].Hash || !rep.Cleaned {
			t.Fatalf("校验（命令文本=%v）：%+v", commands, rep)
		}
		if n := rawClient(t, s, rep.TempDB).DBSize(ctx).Val(); n != 0 {
			t.Fatalf("校验后应清理干净：%d", n)
		}
		// 清单与内容不符
		expect[5] = rdump.Expect{Keys: sums[0].Keys + 1, Hash: sums[0].Hash}
		rep, err = rdump.Verify(ctx, ks, bytes.NewReader(data), commands, expect, t.TempDir())
		if err != nil || rep.Checked[0].GotKeys == expect[5].Keys {
			t.Fatalf("不一致应能看出来：%v %+v", err, rep)
		}
	}
}
