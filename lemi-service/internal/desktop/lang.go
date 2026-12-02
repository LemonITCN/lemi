package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// 补全（docs/desktop.md §8.8）：核心按 服务器 + 连接 + catalog + 库 缓存结构快照
// （GET /connections/{cid}/databases/{db}/completion），5 分钟过期，lang.invalidate 清除；
// 补全本身由渲染引擎的 Complete 计算（与网页版同一套规则）。

const (
	completionTTL      = 5 * time.Minute
	completionFailTTL  = 30 * time.Second // 取快照失败时，短时间内不再重试（补全照样给关键字与函数）
	completionMaxCache = 200
)

type compEntry struct {
	mu     sync.Mutex // 同一个键同时只取一次
	schema map[string]any
	at     time.Time
	failed bool
	server string
	conn   string
}

func compKey(server, conn, catalog, db string) string {
	return server + "\x00" + conn + "\x00" + catalog + "\x00" + db
}

// schemaFor 取（缓存的）结构快照；取不到时返回 nil（补全只给关键字与函数）。
func (c *Core) schemaFor(ctx context.Context, server, conn, catalog, db string) map[string]any {
	key := compKey(server, conn, catalog, db)
	c.compMu.Lock()
	e := c.comp[key]
	if e == nil {
		if len(c.comp) >= completionMaxCache {
			// 简单起见：满了就清掉最旧的一个
			var oldK string
			var oldT time.Time
			for k, x := range c.comp {
				if oldK == "" || x.at.Before(oldT) {
					oldK, oldT = k, x.at
				}
			}
			delete(c.comp, oldK)
		}
		e = &compEntry{server: server, conn: conn}
		c.comp[key] = e
	}
	c.compMu.Unlock()
	e.mu.Lock()
	defer e.mu.Unlock()
	ttl := completionTTL
	if e.failed {
		ttl = completionFailTTL
	}
	if !e.at.IsZero() && time.Since(e.at) < ttl {
		return e.schema
	}
	ep, err := c.endpoint(ctx, server)
	if err != nil {
		return e.schema
	}
	q := url.Values{}
	if catalog != "" {
		q.Set("catalog", catalog)
	}
	path := "/api/v1/connections/" + url.PathEscape(conn) + "/databases/" + url.PathEscape(db) + "/completion"
	fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := c.doJSON(fctx, ep, http.MethodGet, path, q, nil, false)
	e.at = time.Now()
	if err != nil {
		e.failed = true
		c.log.Debug("取补全结构快照失败", "server", server, "err", err)
		return e.schema
	}
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		e.failed = true
		return e.schema
	}
	e.schema, e.failed = m, false
	return m
}

// invalidateServer 清掉一台服务器的补全缓存（connection 为空时全部）。
func (c *Core) invalidateCompletion(server, conn string) {
	c.compMu.Lock()
	defer c.compMu.Unlock()
	for k, e := range c.comp {
		if e.server == server && (conn == "" || e.conn == conn) {
			delete(c.comp, k)
		}
	}
}

func (c *Core) invalidateServer(server string) { c.invalidateCompletion(server, "") }

// lang.complete {server, connection_id, catalog?, db, language, text, pos, explicit} → 渲染引擎的补全结果
func (c *Core) mLangComplete(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Server   string `json:"server"`
		Conn     string `json:"connection_id"`
		Catalog  string `json:"catalog"`
		DB       string `json:"db"`
		Language string `json:"language"`
		Text     string `json:"text"`
		Pos      int    `json:"pos"`
		Explicit bool   `json:"explicit"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if c.opts.Complete == nil {
		return nil, Errf(CodeNotImplemented, "这个构建没有接上补全引擎")
	}
	if in.Server == "" {
		in.Server = LocalID
	}
	if in.Pos < 0 || in.Pos > len(in.Text) { // pos 是 UTF-16 偏移，不会超过 UTF-8 字节数
		return nil, badRequest("pos 超出文本范围")
	}
	var schema map[string]any
	if in.Conn != "" && strings.TrimSpace(in.DB) != "" {
		schema = c.schemaFor(ctx, in.Server, in.Conn, in.Catalog, in.DB)
	}
	return c.opts.Complete(in.Language, in.Text, in.Pos, schema)
}

// lang.invalidate {server, connection_id?} → {}：DDL 执行成功后清掉补全缓存。
func (c *Core) mLangInvalidate(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Server string `json:"server"`
		Conn   string `json:"connection_id"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if in.Server == "" {
		in.Server = LocalID
	}
	c.invalidateCompletion(in.Server, in.Conn)
	return map[string]any{}, nil
}
