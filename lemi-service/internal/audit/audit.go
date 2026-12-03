// Package audit 记录审计日志：登录、权限与配置变更、每一条执行的 SQL、导出下载还原等。
package audit

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/store"
)

// 来源。
const (
	SrcUI     = "ui"
	SrcGrid   = "grid"
	SrcAgent  = "agent"
	SrcMCP    = "mcp"
	SrcTask   = "task"
	SrcSystem = "system"
	SrcCLI    = "cli"
)

// Entry 是一条审计记录。
type Entry struct {
	ID           int64  `db:"id" json:"id"`
	At           int64  `db:"at" json:"at"`
	UserID       string `db:"user_id" json:"user_id"`
	Username     string `db:"username" json:"username"`
	WorkspaceID  string `db:"workspace_id" json:"workspace_id"`
	ConnectionID string `db:"connection_id" json:"connection_id"`
	Source       string `db:"source" json:"source"`
	Action       string `db:"action" json:"action"`
	Target       string `db:"target" json:"target"`
	Detail       string `db:"detail" json:"detail"`
	IP           string `db:"ip" json:"ip"`
	OK           bool   `db:"ok" json:"ok"`
	Error        string `db:"error" json:"error"`
	DurationMS   int64  `db:"duration_ms" json:"duration_ms"`
	// LocalOnly 这条记录涉及原生客户端的本机文件连接（docs/desktop.md §5.3）：网络会话的检索与导出看不到它。
	// 记录时按连接 ID 自动判断；连接先删除后记录的（例如删除连接本身）由调用方直接标上。
	LocalOnly bool `db:"local_only" json:"-"`
}

// Log 审计服务。写入走异步队列，不拖慢请求；队列满时同步写。
type Log struct {
	st    *store.Store
	log   *slog.Logger
	ch    chan Entry
	flush chan chan struct{} // Flush 的请求：写协程把队列里已有的全部写完再回应
}

// New 创建审计服务并启动写入协程。
func New(st *store.Store, log *slog.Logger) *Log {
	l := &Log{st: st, log: log, ch: make(chan Entry, 4096), flush: make(chan chan struct{})}
	go l.loop()
	return l
}

func (l *Log) loop() {
	batch := make([]Entry, 0, 128)
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	flush := func() {
		if len(batch) == 0 {
			return
		}
		for _, e := range batch {
			l.write(e)
		}
		batch = batch[:0]
	}
	for {
		select {
		case e, ok := <-l.ch:
			if !ok {
				flush()
				return
			}
			batch = append(batch, e)
			if len(batch) >= 128 {
				flush()
			}
		case <-tick.C:
			flush()
		case done := <-l.flush:
			// 把调用 Flush 之前已经进队的记录全部取出写完
			for drained := false; !drained; {
				select {
				case e, ok := <-l.ch:
					if !ok {
						drained = true
						break
					}
					batch = append(batch, e)
				default:
					drained = true
				}
			}
			flush()
			close(done)
		}
	}
}

func (l *Log) write(e Entry) {
	_, err := l.st.Exec(context.Background(), `INSERT INTO audit_log (at, user_id, username, workspace_id, connection_id, source, action, target, detail, ip, ok, error, duration_ms, local_only)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, e.At, e.UserID, e.Username, e.WorkspaceID, e.ConnectionID, e.Source, e.Action, e.Target, e.Detail, e.IP, e.OK, e.Error, e.DurationMS, e.LocalOnly)
	if err != nil {
		l.log.Error("写审计日志失败", "action", e.Action, "err", err)
	}
}

// Record 写一条审计。detail 可以是任意可 JSON 化的值。
func (l *Log) Record(e Entry, detail any) {
	if e.At == 0 {
		e.At = time.Now().UnixMilli()
	}
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil {
			e.Detail = string(b)
		}
	}
	if e.Detail == "" {
		e.Detail = "{}"
	}
	if len(e.Error) > 2000 {
		e.Error = e.Error[:2000]
	}
	if e.ConnectionID != "" && !e.LocalOnly {
		// 在记录的这一刻判断（写入是异步的，等写的时候连接可能已经删了）
		var lo bool
		if err := l.st.Get(context.Background(), &lo, `SELECT local_only FROM connections WHERE id = ?`, e.ConnectionID); err == nil {
			e.LocalOnly = lo
		}
	}
	select {
	case l.ch <- e:
	default:
		l.write(e)
	}
}

// Flush 等到调用之前记下的审计全部写进数据库（测试与退出时用）。
// 由写协程自己取空队列并写完再回应，不靠睡眠估时间（机器繁忙时按时间等会漏）。最多等 10 秒。
func (l *Log) Flush() {
	done := make(chan struct{})
	select {
	case l.flush <- done:
	case <-time.After(10 * time.Second):
		return
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
	}
}

// Query 检索条件。
type Query struct {
	WorkspaceID  string
	UserID       string
	ConnectionID string
	Source       string
	Action       string // 前缀匹配
	Text         string // 在目标与详情中搜索
	Before       int64  // 游标：id 小于它
	Since, Until int64
	Limit        int
	// ExcludeLocalOnly 去掉涉及本机文件连接的记录（网络会话的检索与导出都要设；只有进程内的本机所有者能看全部）
	ExcludeLocalOnly bool
}

// List 检索审计记录（按 id 倒序）。
func (l *Log) List(ctx context.Context, q Query) ([]Entry, error) {
	var conds []string
	var args []any
	add := func(c string, a ...any) { conds = append(conds, c); args = append(args, a...) }
	if q.WorkspaceID != "" {
		add("workspace_id = ?", q.WorkspaceID)
	}
	if q.UserID != "" {
		add("user_id = ?", q.UserID)
	}
	if q.ConnectionID != "" {
		add("connection_id = ?", q.ConnectionID)
	}
	if q.Source != "" {
		add("source = ?", q.Source)
	}
	if q.Action != "" {
		add("action LIKE ? ESCAPE '\\'", escapeLike(q.Action)+"%")
	}
	if q.Text != "" {
		p := "%" + escapeLike(q.Text) + "%"
		add("(target LIKE ? ESCAPE '\\' OR detail LIKE ? ESCAPE '\\')", p, p)
	}
	if q.Before > 0 {
		add("id < ?", q.Before)
	}
	if q.Since > 0 {
		add("at >= ?", q.Since)
	}
	if q.Until > 0 {
		add("at < ?", q.Until)
	}
	if q.ExcludeLocalOnly {
		add("local_only = 0")
	}
	if q.Limit <= 0 || q.Limit > 500 {
		q.Limit = 100
	}
	sql := "SELECT * FROM audit_log"
	if len(conds) > 0 {
		sql += " WHERE " + strings.Join(conds, " AND ")
	}
	sql += " ORDER BY id DESC LIMIT ?"
	args = append(args, q.Limit)
	var out []Entry
	err := l.st.Select(ctx, &out, sql, args...)
	return out, err
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// Prune 删除超过保留期的记录。
func (l *Log) Prune(ctx context.Context, days int) {
	cut := time.Now().Add(-time.Duration(days) * 24 * time.Hour).UnixMilli()
	_, _ = l.st.Exec(ctx, `DELETE FROM audit_log WHERE at < ?`, cut)
}
