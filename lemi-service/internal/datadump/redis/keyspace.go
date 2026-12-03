package redis

import (
	"context"
	"crypto/md5"
	"errors"
	"strings"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Keyspace 是驱动（internal/driver/redis 的 Conn）给备份、还原与校验用的访问接口。
// 这个包不导入驱动包（驱动包导入这个包完成 Kit 注册），所以用接口隔开。
type Keyspace interface {
	// KeyspaceSource 服务器的产品、版本与连接方式。
	KeyspaceSource(ctx context.Context) (SourceInfo, error)
	// KeyspaceCounts 各逻辑库的键数（集群为 0 号库的合计）。
	KeyspaceCounts(ctx context.Context) (map[int]int64, error)
	// KeyspaceClient 某个逻辑库的客户端（集群只有 0）。
	KeyspaceClient(ctx context.Context, db int) (goredis.UniversalClient, error)
	// KeyspaceScanNodes 执行 SCAN 的节点：单机、哨兵为这个库的客户端，集群为各主节点。
	KeyspaceScanNodes(ctx context.Context, db int) ([]goredis.UniversalClient, error)
	// KeyspaceDatabases 逻辑库的数量（CONFIG GET databases，取不到为 16；集群为 1）。
	KeyspaceDatabases(ctx context.Context) int
	// KeyspaceWritable 能否写（只读连接、只读账号的连接池为 false）。
	KeyspaceWritable() bool
}

// SourceInfo 是服务器信息（写进 .lemiredis 的头部；还原时用目标的版本决定能用哪些命令选项）。
type SourceInfo struct {
	Product    string `json:"product"`
	Version    string `json:"version"`
	Mode       string `json:"mode"`
	RDBVersion int    `json:"rdb_version,omitempty"`
	Major      int    `json:"-"`
	Minor      int    `json:"-"`
}

// AtLeast 版本（按 redis_version）不低于 major.minor。
func (s SourceInfo) AtLeast(major, minor int) bool {
	return s.Major > major || (s.Major == major && s.Minor >= minor)
}

// rdbVersionOf 按产品与版本推断 DUMP 的 RDB 版本（只写进头部给人看，还原不依赖它）。
func rdbVersionOf(s SourceInfo) int {
	switch {
	case s.Product == "Dragonfly":
		return 0
	case s.Product == "Valkey":
		return 11
	case s.AtLeast(7, 4):
		return 12
	case s.AtLeast(7, 2):
		return 11
	case s.AtLeast(7, 0):
		return 10
	case s.AtLeast(5, 0):
		return 9
	}
	return 0
}

// keyItem 是取回来的一个键。
type keyItem struct {
	Key  []byte
	Type string
	TTL  int64 // 剩余毫秒；-1 = 不过期
	Dump []byte
	JSON string // ReJSON-RL 的 JSON.GET
}

// keyScanner 扫描一个逻辑库的全部键：SCAN 可能返回重复的键，按键的 16 字节摘要去重
// （每千万个键约 250 MB 内存，见 docs/drivers/redis.md §13.2）。
type keyScanner struct {
	seen map[[16]byte]struct{}
}

func newKeyScanner() *keyScanner { return &keyScanner{seen: map[[16]byte]struct{}{}} }

// each 逐批取键（TYPE、PTTL、DUMP，ReJSON 另取 JSON.GET）交给 fn。被删掉的键（DUMP 为空）跳过。
func (sc *keyScanner) each(ctx context.Context, ks Keyspace, db int, fn func(batch []keyItem) error) error {
	nodes, err := ks.KeyspaceScanNodes(ctx, db)
	if err != nil {
		return err
	}
	cl, err := ks.KeyspaceClient(ctx, db)
	if err != nil {
		return err
	}
	for _, n := range nodes {
		cur := uint64(0)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			keys, next, err := n.Scan(ctx, cur, "", 1000).Result()
			if err != nil {
				return err
			}
			var batch []string
			for _, k := range keys {
				h := md5.Sum([]byte(k))
				if _, dup := sc.seen[h]; dup {
					continue
				}
				sc.seen[h] = struct{}{}
				batch = append(batch, k)
			}
			for len(batch) > 0 {
				part := batch
				if len(part) > 100 {
					part = part[:100]
				}
				batch = batch[len(part):]
				items, err := fetchKeys(ctx, cl, part)
				if err != nil {
					return err
				}
				if len(items) > 0 {
					if err := fn(items); err != nil {
						return err
					}
				}
			}
			if next == 0 {
				break
			}
			cur = next
		}
	}
	return nil
}

// fetchKeys 用流水线取一批键的类型、剩余毫秒与 DUMP。
func fetchKeys(ctx context.Context, cl goredis.UniversalClient, keys []string) ([]keyItem, error) {
	types := make([]*goredis.StatusCmd, len(keys))
	ttls := make([]*goredis.DurationCmd, len(keys))
	dumps := make([]*goredis.StringCmd, len(keys))
	_, _ = cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
		for i, k := range keys {
			types[i] = p.Type(ctx, k)
			ttls[i] = p.PTTL(ctx, k)
			dumps[i] = p.Dump(ctx, k)
		}
		return nil
	})
	// 个别命令出错（例如 DUMP 被 ACL 拒绝、网络中断）时整批报错，不悄悄跳过键；DUMP 为空是键已被删除
	for i := range keys {
		if e := types[i].Err(); e != nil {
			return nil, e
		}
		if e := dumps[i].Err(); e != nil && !errors.Is(e, goredis.Nil) {
			return nil, e
		}
	}
	var out []keyItem
	var jsonIdx []int
	for i, k := range keys {
		d, err := dumps[i].Bytes()
		if err != nil {
			continue // 已经被删除或过期
		}
		it := keyItem{Key: []byte(k), Type: types[i].Val(), TTL: -1, Dump: d}
		if t, err := ttls[i].Result(); err == nil && t >= 0 {
			it.TTL = int64(t / time.Millisecond)
			if it.TTL == 0 {
				it.TTL = 1
			}
		}
		if it.Type == "ReJSON-RL" {
			jsonIdx = append(jsonIdx, len(out))
		}
		out = append(out, it)
	}
	if len(jsonIdx) > 0 {
		cmds := make([]*goredis.Cmd, len(jsonIdx))
		_, _ = cl.Pipelined(ctx, func(p goredis.Pipeliner) error {
			for j, i := range jsonIdx {
				cmds[j] = p.Do(ctx, "JSON.GET", out[i].Key)
			}
			return nil
		})
		for j, i := range jsonIdx {
			if s, err := cmds[j].Text(); err == nil {
				out[i].JSON = s
			}
		}
	}
	return out, nil
}

// isVersionErr RESTORE 因为 DUMP 版本或格式不兼容而失败（目标服务器比源旧、缺模块）：退回按类型重建。
func isVersionErr(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "payload version") || strings.Contains(m, "checksum") || strings.Contains(m, "Bad data format")
}
