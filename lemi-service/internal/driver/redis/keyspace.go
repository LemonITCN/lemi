package redis

import (
	"context"
	"strconv"

	rdump "github.com/LemonITCN/lemi/lemi-service/internal/datadump/redis"
	goredis "github.com/redis/go-redis/v9"
)

// 给备份、还原与校验用的访问接口（internal/datadump/redis 的 Keyspace）。

// KeyspaceSource 实现 rdump.Keyspace。
func (c *Conn) KeyspaceSource(ctx context.Context) (rdump.SourceInfo, error) {
	m, err := c.serverInfo(ctx)
	if err != nil {
		return rdump.SourceInfo{}, err
	}
	return rdump.SourceInfo{Product: m.Product, Version: m.Version, Mode: c.o.mode, Major: m.Major, Minor: m.Minor}, nil
}

// KeyspaceCounts 实现 rdump.Keyspace。
func (c *Conn) KeyspaceCounts(ctx context.Context) (map[int]int64, error) { return c.dbKeyCounts(ctx) }

// KeyspaceClient 实现 rdump.Keyspace。
func (c *Conn) KeyspaceClient(ctx context.Context, db int) (goredis.UniversalClient, error) {
	return c.client(db)
}

// KeyspaceScanNodes 实现 rdump.Keyspace。
func (c *Conn) KeyspaceScanNodes(ctx context.Context, db int) ([]goredis.UniversalClient, error) {
	ns, err := c.nodes(ctx, db)
	if err != nil {
		return nil, err
	}
	out := make([]goredis.UniversalClient, len(ns))
	for i, n := range ns {
		out[i] = n.c
	}
	return out, nil
}

// KeyspaceDatabases 实现 rdump.Keyspace：CONFIG GET databases，取不到为 16；集群为 1。
func (c *Conn) KeyspaceDatabases(ctx context.Context) int {
	if c.cluster != nil {
		return 1
	}
	cl, err := c.client(c.o.db)
	if err != nil {
		return 16
	}
	if m, err := cl.ConfigGet(ctx, "databases").Result(); err == nil {
		if n, err := strconv.Atoi(m["databases"]); err == nil && n > 0 {
			return n
		}
	}
	return 16
}

// KeyspaceWritable 实现 rdump.Keyspace。
func (c *Conn) KeyspaceWritable() bool { return !c.readOnly }

var _ rdump.Keyspace = (*Conn)(nil)
