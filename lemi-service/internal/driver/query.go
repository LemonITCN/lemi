package driver

import (
	"context"
	"time"
)

// 查询会话（docs/drivers.md §4）：控制台标签页、智能体的一次查询、表格提交都在一个会话里执行。
// 关系库用通用 SQL 会话引擎（*Session，database/sql）；非关系库的 Conn 实现 QueryConn，返回自己的 QuerySession。

// 结果种类（Result.Kind）。
const (
	KindRows  = "rows"  // 结果集（columns + rows，可续取）
	KindExec  = "exec"  // 执行成功，affected 为影响数量
	KindError = "error" // 出错（只出现在 conns 组装的结果里，驱动用 error 返回）
	KindDoc   = "doc"   // 命令返回的 JSON（Mongo 命令结果、ES 响应、Redis 复杂回复）放在 Result.Doc
	KindText  = "text"  // 简单文本回复（Redis +OK、整数回复）放在 Result.Text
)

// QuerySession 是固定在一条数据库连接（或一个客户端会话）上的查询会话。
//
// 约定：
//   - Exec 只执行一条语句（主干已按语言切分、分类，并做过只读与禁止检查）；同一时间只执行一条，忙时返回 ErrBusy。
//   - 返回结果集时先取 firstBatch 行，游标留在会话里供 Fetch 续取，直到下一次 Exec 或 Close；HasMore 表示可能还有。
//   - 只读会话（Options().ReadOnly）里驱动自己也要拒绝写命令（返回 ErrReadOnly），不能只靠主干的分类。
//   - 单元格按 EncodeCell / EncodeJSON / EncodeExt 编码；文档的不存在字段为 None。超过 CellLimit 截断。
//   - Cancel 可以在另一个 goroutine 里调用，取消正在执行的语句；Close 回滚未提交的事务并释放连接，可重复调用。
type QuerySession interface {
	Exec(ctx context.Context, stmt string, args []any, firstBatch int) (*Result, error)
	Fetch(ctx context.Context, n int) ([][]any, bool, error)
	Cancel(ctx context.Context) error
	Running() bool
	// InTx 是否有用户开启的未提交事务（控制台标签显示圆点；空闲回收时记审计）。
	InTx() bool
	// Database 当前库（第二级）；Use 切换。
	Database(ctx context.Context) string
	Use(ctx context.Context, db string) error
	Options() SessionOptions
	// LastActivity 最后一次执行或续取的时间（空闲 30 分钟回收）。
	LastActivity() time.Time
	// SetCellLimit 单元格截断上限（字节），0 = 默认 64 KB；导出与取完整值时调大。
	SetCellLimit(n int)
	Close()
}

// QueryConn 由非关系库驱动的 Conn 实现：打开一个查询会话。实现了 SQLConn 的关系库不需要它（主干用 SQL 会话引擎）。
type QueryConn interface {
	Conn
	OpenSession(ctx context.Context, id string, o SessionOptions) (QuerySession, error)
}

// Explainer 由支持执行计划的会话实现（非关系库；关系库用 SQLConn.ExplainSQL）。
// format 为 json（plan 是 JSON 文本，放在结果第一行第一列）或 table。
type Explainer interface {
	Explain(ctx context.Context, stmt string) (format string, res *Result, err error)
}

// DocumentSession 由返回文档的会话实现：取当前结果集第 row 行（从 0 起）的整篇文档（值面板与 JSON 视图用）。
// 返回值按单元格扩展编码（嵌套对象为 JSONValue，特殊类型为 ExtValue）。
type DocumentSession interface {
	Document(ctx context.Context, row int) (any, error)
}

// OpenQuerySession 打开一个查询会话：Conn 实现 QueryConn 时用驱动自己的会话，实现 SQLConn 时用通用 SQL 会话引擎。
func OpenQuerySession(ctx context.Context, conn Conn, id string, o SessionOptions) (QuerySession, error) {
	if qc, ok := conn.(QueryConn); ok {
		return qc.OpenSession(ctx, id, o)
	}
	if sc, ok := conn.(SQLConn); ok {
		return OpenSession(ctx, sc, id, o)
	}
	return nil, ErrUnsupported
}

// LastActivity 实现 QuerySession。
func (s *Session) LastActivity() time.Time { return s.LastUsed }

// SetCellLimit 实现 QuerySession。
func (s *Session) SetCellLimit(n int) { s.CellLimit = n }

var _ QuerySession = (*Session)(nil)
