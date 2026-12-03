package mongodb

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb/mshell"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// 控制台会话（docs/drivers/mongodb.md §5.4）：一个控制台会话持有一个服务器会话（因果一致性与事务），
// 结果集的游标留在会话里供 Fetch 续取。

// maxRetainBytes 整篇文档最多保留的字节数（Document 用）。
const maxRetainBytes = 64 << 20

// docSource 是结果集的来源：服务器游标或内存里的文档。
type docSource interface {
	next(ctx context.Context) (bson.Raw, bool, error)
	more() bool
	close()
}

type cursorSource struct {
	cur  *mongo.Cursor
	done bool
}

func (c *cursorSource) next(ctx context.Context) (bson.Raw, bool, error) {
	if c.done {
		return nil, false, nil
	}
	if !c.cur.Next(ctx) {
		c.done = true
		return nil, false, c.cur.Err()
	}
	return append(bson.Raw(nil), c.cur.Current...), true, nil
}

func (c *cursorSource) more() bool {
	return !c.done && (c.cur.RemainingBatchLength() > 0 || c.cur.ID() != 0)
}

func (c *cursorSource) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = c.cur.Close(ctx) // 服务器端 killCursors
}

type sliceSource struct {
	docs []bson.Raw
	i    int
}

func (s *sliceSource) next(context.Context) (bson.Raw, bool, error) {
	if s.i >= len(s.docs) {
		return nil, false, nil
	}
	d := s.docs[s.i]
	s.i++
	return d, true, nil
}

func (s *sliceSource) more() bool { return s.i < len(s.docs) }
func (s *sliceSource) close()     {}

type session struct {
	id   string
	c    *Conn
	opts driver.SessionOptions

	mu    sync.Mutex // 同一时间只执行一条语句
	state sync.Mutex // 保护下面的字段
	db    string
	ms    *mongo.Session
	inTx  bool

	running   bool
	cancel    context.CancelFunc
	cancelled bool
	last      time.Time
	cellLimit int
	closed    bool

	src      docSource
	cols     []string
	coll     string
	docs     []bson.Raw // 本结果集已返回的文档（整篇文档用）
	docBytes int
	trimmed  bool // 超过保留上限后不再保留
	views    map[string]bool
}

// OpenSession 实现 driver.QueryConn。
func (c *Conn) OpenSession(ctx context.Context, id string, o driver.SessionOptions) (driver.QuerySession, error) {
	if c.readOnly {
		o.ReadOnly = true
	}
	db := o.Database
	if db == "" {
		db = c.defaultDB
	}
	if db == "" {
		db = "test"
	}
	if err := mshell.ValidDBName(db); err != nil {
		return nil, err
	}
	ms, err := c.client.StartSession()
	if err != nil {
		return nil, c.clean(err)
	}
	s := &session{id: id, c: c, opts: o, db: db, ms: ms, last: time.Now(), views: map[string]bool{}}
	c.mu.Lock()
	c.sessions[id] = s
	c.mu.Unlock()
	return s, nil
}

func (s *session) Options() driver.SessionOptions { return s.opts }

func (s *session) LastActivity() time.Time {
	s.state.Lock()
	defer s.state.Unlock()
	return s.last
}

func (s *session) SetCellLimit(n int) {
	s.state.Lock()
	s.cellLimit = n
	s.state.Unlock()
}

func (s *session) limit() int {
	s.state.Lock()
	defer s.state.Unlock()
	return s.cellLimit
}

func (s *session) Running() bool {
	s.state.Lock()
	defer s.state.Unlock()
	return s.running
}

func (s *session) InTx() bool {
	s.state.Lock()
	defer s.state.Unlock()
	return s.inTx
}

func (s *session) Database(ctx context.Context) string {
	s.state.Lock()
	defer s.state.Unlock()
	return s.db
}

func (s *session) setDB(db string) {
	s.state.Lock()
	s.db = db
	s.state.Unlock()
}

// Use 切换当前库。
func (s *session) Use(ctx context.Context, db string) error {
	if err := mshell.ValidDBName(db); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.InTx() {
		return errors.New("事务进行中不能切换库，请先提交或回滚")
	}
	s.setDB(db)
	return nil
}

// Cancel 取消正在执行的语句：取消客户端等待，并结束这个服务器会话上的全部操作（killSessions）。
func (s *session) Cancel(ctx context.Context) error {
	s.state.Lock()
	cancel := s.cancel
	running := s.running
	ms := s.ms
	if running {
		s.cancelled = true
	}
	s.state.Unlock()
	if !running || cancel == nil {
		return nil
	}
	cancel()
	if ms != nil {
		kctx, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = s.c.client.Database("admin").RunCommand(kctx, bson.D{{Key: "killSessions", Value: bson.A{ms.ID()}}},
			options.RunCmd().SetReadPreference(readpref.Primary())).Err()
	}
	return nil
}

// Close 中止未提交的事务、关闭游标、结束服务器会话。可以重复调用。
func (s *session) Close() {
	s.state.Lock()
	if s.closed {
		s.state.Unlock()
		return
	}
	s.closed = true
	cancel := s.cancel
	s.state.Unlock()
	if cancel != nil {
		cancel()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeCursor()
	ctx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if s.ms != nil {
		if s.ms.TransactionRunning() {
			_ = s.ms.AbortTransaction(ctx)
		}
		s.ms.EndSession(ctx)
	}
	s.state.Lock()
	s.inTx = false
	s.state.Unlock()
	s.c.mu.Lock()
	delete(s.c.sessions, s.id)
	s.c.mu.Unlock()
}

func (s *session) closeCursor() {
	if s.src != nil {
		s.src.close()
		s.src = nil
	}
	s.cols, s.coll, s.docs, s.docBytes, s.trimmed = nil, "", nil, 0, false
}

// renewSession 取消之后换一个新的服务器会话（旧会话上的操作已被结束，事务已回滚）。
func (s *session) renewSession() {
	ctx, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	if s.ms != nil {
		s.ms.EndSession(ctx)
	}
	ms, err := s.c.client.StartSession()
	s.state.Lock()
	if err == nil {
		s.ms = ms
	} else {
		s.ms = nil
	}
	s.inTx = false
	s.state.Unlock()
}

// sctx 在服务器会话里执行的上下文。
func (s *session) sctx(ctx context.Context) context.Context {
	if s.ms == nil {
		return ctx
	}
	return mongo.NewSessionContext(ctx, s.ms)
}

// readPref 读命令用的读偏好：事务里固定 primary。
func (s *session) readPref() *readpref.ReadPref {
	if s.InTx() {
		return readpref.Primary()
	}
	return s.c.readPref
}

// Exec 执行一条语句。
func (s *session) Exec(ctx context.Context, stmt string, args []any, firstBatch int) (*driver.Result, error) {
	if !s.mu.TryLock() {
		return nil, driver.ErrBusy
	}
	defer s.mu.Unlock()
	s.state.Lock()
	if s.closed {
		s.state.Unlock()
		return nil, errors.New("会话已关闭")
	}
	s.last = time.Now()
	s.state.Unlock()
	s.closeCursor()
	st, err := mshell.Parse(stmt)
	if err != nil {
		return nil, err
	}
	info := mshell.ClassifyStmt(st)
	if info.Forbidden != "" {
		return nil, errors.New("出于安全原因，Lemi 不执行这条命令：" + info.Forbidden)
	}
	if s.opts.ReadOnly && !info.ReadOnlyOK() {
		return nil, driver.ErrReadOnly
	}
	if s.ms == nil {
		s.renewSession()
		if s.ms == nil {
			return nil, errors.New("无法建立服务器会话")
		}
	}
	rctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopParent := context.AfterFunc(ctx, cancel)
	s.state.Lock()
	s.running, s.cancel, s.cancelled = true, cancel, false
	s.state.Unlock()
	var timedOut atomic.Bool
	var timer *time.Timer
	if s.opts.Timeout > 0 {
		// 超时与取消一样：结束服务器上的操作（不用带截止时间的上下文：Go 驱动看到截止时间会自动加 maxTimeMS，
		// 与命令里用户写的 maxTimeMS 冲突）
		timer = time.AfterFunc(time.Duration(s.opts.Timeout)*time.Second, func() {
			timedOut.Store(true)
			_ = s.Cancel(context.Background())
		})
	}
	start := time.Now()
	res, err := s.run(rctx, st, info, firstBatch)
	if timer != nil {
		timer.Stop()
	}
	stopParent()
	s.state.Lock()
	s.running, s.cancel = false, nil
	cancelled := s.cancelled
	s.last = time.Now()
	s.state.Unlock()
	cancel()
	if cancelled {
		s.closeCursor()
		s.renewSession()
		if err == nil {
			err = context.Canceled
		}
	}
	if err != nil {
		if timedOut.Load() {
			return nil, errors.New("执行超时（超过会话的超时时间），已结束服务器上的操作")
		}
		if cancelled {
			return nil, context.Canceled
		}
		return nil, s.c.clean(err)
	}
	if res.Statement == "" {
		res.Statement = stmt
	}
	res.Class = info
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

// rowsResult 从文档来源取首批 first 行，列为首批文档顶层字段的并集（_id 在前）。游标留在会话里。
func (s *session) rowsResult(ctx context.Context, src docSource, db, coll string, first int) (*driver.Result, error) {
	if first <= 0 {
		first = 500
	}
	var batch []bson.Raw
	for len(batch) < first {
		d, ok, err := src.next(ctx)
		if err != nil {
			src.close()
			return nil, err
		}
		if !ok {
			break
		}
		batch = append(batch, d)
	}
	s.src, s.coll = src, coll
	s.cols = columnsOf(batch)
	res := &driver.Result{Kind: driver.KindRows, Model: driver.ModelDocument, Columns: resultColumns(s.cols, batch, db, coll)}
	res.Rows = s.encodeRows(batch)
	res.HasMore = src.more()
	if !res.HasMore {
		src.close()
		s.src = nil
	}
	return res, nil
}

// encodeRows 按当前列编码，并保留文档（Document 用）。
func (s *session) encodeRows(batch []bson.Raw) [][]any {
	limit := s.limit()
	rows := make([][]any, 0, len(batch))
	for _, d := range batch {
		rows = append(rows, rowOf(d, s.cols, limit))
		if !s.trimmed {
			if s.docBytes+len(d) > maxRetainBytes {
				s.trimmed = true
			} else {
				s.docs = append(s.docs, d)
				s.docBytes += len(d)
			}
		}
	}
	return rows
}

// Fetch 续取。
func (s *session) Fetch(ctx context.Context, n int) ([][]any, bool, error) {
	if !s.mu.TryLock() {
		return nil, false, driver.ErrBusy
	}
	defer s.mu.Unlock()
	s.state.Lock()
	s.last = time.Now()
	s.state.Unlock()
	if s.src == nil {
		return [][]any{}, false, nil
	}
	if n <= 0 {
		n = 500
	}
	fctx, fcancel := context.WithCancel(context.WithoutCancel(ctx))
	defer fcancel()
	defer context.AfterFunc(ctx, fcancel)()
	if s.opts.Timeout > 0 {
		t := time.AfterFunc(time.Duration(s.opts.Timeout)*time.Second, fcancel)
		defer t.Stop()
	}
	var batch []bson.Raw
	for len(batch) < n {
		d, ok, err := s.src.next(s.sctx(fctx))
		if err != nil {
			s.src.close()
			s.src = nil
			return nil, false, s.c.clean(err)
		}
		if !ok {
			break
		}
		batch = append(batch, d)
	}
	rows := s.encodeRows(batch)
	more := s.src.more()
	if !more {
		s.src.close()
		s.src = nil
	}
	return rows, more, nil
}

// Document 实现 driver.DocumentSession：当前结果集第 row 行的整篇文档（顶层值按单元格编码，不截断）。
func (s *session) Document(ctx context.Context, row int) (any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if row < 0 {
		return nil, driver.ErrNotFound
	}
	if row >= len(s.docs) {
		if s.trimmed {
			return nil, errors.New("结果太大，整篇文档只保留了前面的部分，请缩小查询范围")
		}
		return nil, driver.ErrNotFound
	}
	return documentCells(s.docs[row], 16<<20), nil
}

// columnsOf 一批文档顶层字段的并集：_id 在前，其余按首次出现的顺序。
func columnsOf(docs []bson.Raw) []string {
	seen := map[string]bool{}
	var cols []string
	hasID := false
	for _, d := range docs {
		elems, _ := d.Elements()
		for _, e := range elems {
			k := e.Key()
			if k == "_id" {
				hasID = true
				continue
			}
			if !seen[k] {
				seen[k] = true
				cols = append(cols, k)
			}
		}
	}
	if hasID {
		cols = append([]string{"_id"}, cols...)
	}
	return cols
}

// resultColumns 列描述：类型取这一批里出现最多的 BSON 类型。
func resultColumns(names []string, docs []bson.Raw, db, coll string) []driver.Column {
	out := make([]driver.Column, len(names))
	for i, n := range names {
		counts := map[string]int{}
		for _, d := range docs {
			if v, err := d.LookupErr(n); err == nil {
				counts[typeName(v.Type)]++
			}
		}
		best, bn := "", 0
		for t, c := range counts {
			if c > bn || (c == bn && t < best) {
				best, bn = t, c
			}
		}
		if len(counts) > 1 && counts["null"] != len(docs) {
			delete(counts, "null")
			if len(counts) > 1 {
				best = "mixed"
			}
		}
		out[i] = driver.Column{Name: n, Type: best, Kind: kindOf(best), Origin: n, Table: coll, Database: db, PK: n == "_id" && coll != ""}
	}
	return out
}

// rowOf 一篇文档按列取单元格；没有的字段为 $none。
func rowOf(d bson.Raw, cols []string, limit int) []any {
	row := make([]any, len(cols))
	for i, k := range cols {
		v, err := d.LookupErr(k)
		if err != nil {
			row[i] = driver.None
			continue
		}
		row[i] = encodeCell(v, limit)
	}
	return row
}

// classify 便于测试：语句的分类。
func classify(stmt string) sqlclass.Info { return mshell.Classify(stmt) }

var (
	_ driver.QueryConn       = (*Conn)(nil)
	_ driver.QuerySession    = (*session)(nil)
	_ driver.DocumentSession = (*session)(nil)
	_ driver.Explainer       = (*session)(nil)
)
