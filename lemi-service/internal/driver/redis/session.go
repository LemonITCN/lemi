package redis

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// 控制台会话（docs/drivers/redis.md §6.6、§6.7）：每个会话一条独占连接（集群为每个节点一条），
// SELECT 换到选中该库的新连接；MULTI / EXEC 与 WATCH 的状态记在会话上，断线后不会在新连接上继续执行。

var errTxLost = errors.New("连接已断开，未提交的事务已被服务器放弃")

// session 是 driver.QuerySession。
type session struct {
	c    *Conn
	id   string
	opts driver.SessionOptions

	mu        sync.Mutex // 同一时间只执行一条命令
	state     sync.Mutex
	db        int
	cli       goredis.UniversalClient // 独占的客户端；nil = 下次用时再建
	running   bool
	last      time.Time
	inTx      bool // 已发出 MULTI
	watching  bool // 有 WATCH
	dialed    bool // 当前客户端已经拨过号（再拨号说明断线重连了）
	cellLimit int
	cancel    context.CancelFunc
	closed    bool

	// 续取：上一条命令剩下的行，或 SCAN 系列的继续扫描
	pending [][]any
	scan    *scanState
}

// OpenSession 实现 driver.QueryConn。
func (c *Conn) OpenSession(ctx context.Context, id string, o driver.SessionOptions) (driver.QuerySession, error) {
	db := c.o.db
	if strings.TrimSpace(o.Database) != "" {
		n, err := c.parseDB(o.Database)
		if err != nil {
			return nil, fmt.Errorf("逻辑库 %q 不存在", o.Database)
		}
		db = n
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errClosed
	}
	if c.nsess >= maxSessions {
		c.mu.Unlock()
		return nil, fmt.Errorf("该连接同时打开的控制台太多（最多 %d 个），请先关闭不用的控制台", maxSessions)
	}
	c.nsess++
	c.mu.Unlock()
	if c.readOnly {
		o.ReadOnly = true
	}
	s := &session{c: c, id: id, opts: o, db: db, last: time.Now()}
	return s, nil
}

// onConnect 在会话的连接（重新）建立后检查：断线前有未提交的事务或 WATCH 时让这条新连接作废、命令报错，
// 不会在新连接上继续执行（不能在拨号时报错：go-redis 的连接池会把拨号错误记下来，之后一段时间都返回它）。
// 哨兵模式下哨兵本身的连接也会调用它，用 ROLE 认出来跳过。
func (s *session) onConnect(ctx context.Context, cn *goredis.Conn) error {
	if s.c.o.mode == modeSentinel {
		if role, err := cn.Do(ctx, "ROLE").Slice(); err == nil && len(role) > 0 && fmt.Sprint(role[0]) == "sentinel" {
			return nil
		}
	}
	s.state.Lock()
	lost := s.dialed && (s.inTx || s.watching)
	s.dialed = true
	if lost {
		s.inTx, s.watching = false, false
	}
	s.state.Unlock()
	if lost {
		return errTxLost
	}
	return nil
}

// client 会话的独占客户端（没有就新建）。
func (s *session) client() goredis.UniversalClient {
	s.state.Lock()
	defer s.state.Unlock()
	if s.cli != nil {
		return s.cli
	}
	c := s.c
	switch c.o.mode {
	case modeCluster:
		o := c.clusterOptions(1, "lemi-console")
		o.ReadTimeout, o.ConnMaxIdleTime = -1, 40*time.Minute
		s.cli = goredis.NewClusterClient(o)
	case modeSentinel:
		o := c.failoverOptions(s.db, 1, "lemi-console")
		o.ReadTimeout, o.ConnMaxIdleTime, o.OnConnect = -1, 40*time.Minute, s.onConnect
		s.cli = goredis.NewFailoverClient(o)
	default:
		o := c.clientOptions(s.db, 1, "lemi-console")
		o.ReadTimeout, o.ConnMaxIdleTime, o.OnConnect = -1, 40*time.Minute, s.onConnect
		s.cli = goredis.NewClient(o)
	}
	s.dialed = false
	return s.cli
}

// dropClient 关掉当前连接（取消、切换逻辑库）。
func (s *session) dropClient() {
	s.state.Lock()
	cli := s.cli
	s.cli = nil
	s.inTx, s.watching, s.dialed = false, false, false
	s.state.Unlock()
	if cli != nil {
		cli.Close()
	}
}

func (s *session) Options() driver.SessionOptions { return s.opts }
func (s *session) SetCellLimit(n int)             { s.cellLimit = n }
func (s *session) InTx() bool {
	s.state.Lock()
	defer s.state.Unlock()
	return s.inTx
}
func (s *session) Running() bool {
	s.state.Lock()
	defer s.state.Unlock()
	return s.running
}
func (s *session) LastActivity() time.Time {
	s.state.Lock()
	defer s.state.Unlock()
	return s.last
}
func (s *session) Database(ctx context.Context) string {
	s.state.Lock()
	defer s.state.Unlock()
	return strconv.Itoa(s.db)
}

func (s *session) touch(running bool) {
	s.state.Lock()
	s.running, s.last = running, time.Now()
	s.state.Unlock()
}

// Use 切换逻辑库。
func (s *session) Use(ctx context.Context, db string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.c.parseDB(db)
	if err != nil {
		return fmt.Errorf("逻辑库 %q 不存在", db)
	}
	return s.selectDB(ctx, n)
}

// selectDB 换到选中 n 号库的新连接（先连上验证，失败时保持原来的库）。
func (s *session) selectDB(ctx context.Context, n int) error {
	if s.InTx() {
		return errors.New("事务进行中不能切换逻辑库，请先 EXEC 或 DISCARD")
	}
	if s.c.cluster != nil {
		if n != 0 {
			return errors.New("集群只有逻辑库 0")
		}
		return nil
	}
	s.state.Lock()
	old, oldDB := s.cli, s.db
	s.cli, s.db = nil, n
	s.state.Unlock()
	if err := s.client().Ping(ctx).Err(); err != nil {
		s.dropClient()
		s.state.Lock()
		s.cli, s.db = old, oldDB
		s.state.Unlock()
		return friendly(err)
	}
	if old != nil {
		old.Close()
	}
	return nil
}

// Cancel 取消正在执行的命令：关掉会话当前的连接（服务器上阻塞的命令随之结束），下一条命令自动重连。
func (s *session) Cancel(ctx context.Context) error {
	s.state.Lock()
	cancel := s.cancel
	s.state.Unlock()
	if cancel != nil {
		cancel()
	}
	s.dropClient()
	return nil
}

// Close 释放连接（未提交的事务随连接关闭被服务器放弃）。
func (s *session) Close() {
	s.state.Lock()
	if s.closed {
		s.state.Unlock()
		return
	}
	s.closed = true
	s.state.Unlock()
	s.dropClient()
	s.c.mu.Lock()
	s.c.nsess--
	s.c.mu.Unlock()
}

// Exec 执行一条命令。
func (s *session) Exec(ctx context.Context, stmt string, _ []any, firstBatch int) (*driver.Result, error) {
	if !s.mu.TryLock() {
		return nil, driver.ErrBusy
	}
	defer s.mu.Unlock()
	if s.closed {
		return nil, errClosed
	}
	s.touch(true)
	defer s.touch(false)
	s.pending, s.scan = nil, nil
	argv, err := rsyntax.Parse(stmt)
	if err != nil {
		return nil, err
	}
	if len(argv) == 0 {
		return nil, rsyntax.ErrEmpty
	}
	info := classifyArgs(argv)
	if info.Forbidden != "" {
		return nil, errors.New("出于安全原因，Lemi 不执行这条命令：" + info.Forbidden)
	}
	if s.opts.ReadOnly && !info.ReadOnlyOK() {
		return nil, driver.ErrReadOnly
	}
	if s.opts.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(s.opts.Timeout)*time.Second)
		defer cancel()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s.state.Lock()
	s.cancel = cancel
	s.state.Unlock()
	defer func() {
		s.state.Lock()
		s.cancel = nil
		s.state.Unlock()
	}()
	start := time.Now()
	res, err := s.run(ctx, argv, firstBatch)
	if err != nil {
		var rerr goredis.Error
		if !errors.As(err, &rerr) && !errors.Is(err, errTxLost) {
			// 网络错误：连接已经坏了，服务器上的事务与 WATCH 随之作废
			s.state.Lock()
			lost := s.inTx || s.watching
			s.inTx, s.watching = false, false
			s.state.Unlock()
			if lost && !errors.Is(err, context.Canceled) {
				return nil, fmt.Errorf("%w（%v）", errTxLost, err)
			}
		}
		if errors.Is(err, goredis.ErrClosed) || errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		return nil, friendly(err)
	}
	res.Statement = stmt
	res.DurationMS = time.Since(start).Milliseconds()
	return res, nil
}

func textResult(t string) *driver.Result { return &driver.Result{Kind: driver.KindText, Text: t} }

// run 按命令分派。
func (s *session) run(ctx context.Context, argv [][]byte, firstBatch int) (*driver.Result, error) {
	cm, _ := lookup(argv)
	name := upper(argv[0])
	cluster := s.c.cluster != nil
	switch name {
	case "SELECT":
		if len(argv) != 2 {
			return nil, errors.New("用法：SELECT <逻辑库号>")
		}
		n, err := strconv.Atoi(string(argv[1]))
		if err != nil || n < 0 {
			return nil, errors.New("逻辑库号必须是非负整数")
		}
		if err := s.selectDB(ctx, n); err != nil {
			return nil, err
		}
		return textResult("OK"), nil
	case "BEGIN", "MULTI", "COMMIT", "EXEC", "ROLLBACK", "DISCARD", "WATCH", "UNWATCH":
		if cluster {
			return nil, errors.New("集群模式不支持控制台事务（MULTI / WATCH）")
		}
		return s.tx(ctx, name, argv)
	}
	if cluster && fanOut(cm, s.InTx()) {
		return s.fanOutAll(ctx, cm, argv)
	}
	if cm != nil {
		switch cm.Name {
		case "SCAN", "HSCAN", "SSCAN", "ZSCAN":
			if !s.InTx() {
				return s.scanStart(ctx, cm.Name, argv, firstBatch)
			}
		}
	}
	reply, err := s.client().Do(ctx, args(argv)...).Result()
	if err == goredis.Nil {
		reply, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	return s.encode(cm, argv, reply, firstBatch), nil
}

func args(argv [][]byte) []any {
	out := make([]any, len(argv))
	for i, a := range argv {
		out[i] = a
	}
	return out
}

// tx 事务命令：BEGIN / COMMIT / ROLLBACK 分别当作 MULTI / EXEC / DISCARD。
func (s *session) tx(ctx context.Context, name string, argv [][]byte) (*driver.Result, error) {
	switch name {
	case "BEGIN":
		name, argv = "MULTI", [][]byte{[]byte("MULTI")}
	case "COMMIT":
		name, argv = "EXEC", [][]byte{[]byte("EXEC")}
	case "ROLLBACK":
		name, argv = "DISCARD", [][]byte{[]byte("DISCARD")}
	}
	cli := s.client()
	reply, err := cli.Do(ctx, args(argv)...).Result()
	s.state.Lock()
	switch name {
	case "MULTI":
		if err == nil {
			s.inTx = true
		}
	case "EXEC", "DISCARD":
		s.inTx, s.watching = false, false
	case "WATCH":
		if err == nil {
			s.watching = true
		}
	case "UNWATCH":
		if err == nil {
			s.watching = false
		}
	}
	s.state.Unlock()
	if name == "EXEC" && err == goredis.Nil {
		return textResult("(nil) 被 WATCH 的键在事务提交前已被修改，事务没有执行"), nil
	}
	if err != nil {
		return nil, err
	}
	if name == "EXEC" {
		return &driver.Result{Kind: driver.KindDoc, Doc: toDoc(reply)}, nil
	}
	return s.encode(commands[name], argv, reply, 0), nil
}

// fanOut 集群里这条命令要不要发往全部主节点（无键的读、管理命令与清空库；PUBLISH 由服务器自己在集群里传播）。
func fanOut(cm *Command, inTx bool) bool {
	if cm == nil || inTx {
		return false
	}
	switch cm.Name {
	case "PUBLISH", "SPUBLISH", "WAIT", "WAITAOF", "CLUSTER KEYSLOT", "SCAN", "KEYS":
		return false
	case "FLUSHDB", "FLUSHALL", "RANDOMKEY":
		return true
	}
	return cm.keys == kNone && (cm.Kind == kRead || cm.Kind == kAdmin)
}

// fanOutAll 在集群的每个主节点各执行一次，结果按节点列出（DBSIZE 另给合计；RANDOMKEY 随机取一个节点的结果）。
func (s *session) fanOutAll(ctx context.Context, cm *Command, argv [][]byte) (*driver.Result, error) {
	cl, ok := s.client().(*goredis.ClusterClient)
	if !ok {
		return nil, errors.New("内部错误：不是集群客户端")
	}
	type item struct {
		addr  string
		reply any
		err   error
	}
	var mu sync.Mutex
	var items []item
	err := cl.ForEachMaster(ctx, func(ctx context.Context, m *goredis.Client) error {
		r, err := m.Do(ctx, args(argv)...).Result()
		if err == goredis.Nil {
			r, err = nil, nil
		}
		mu.Lock()
		items = append(items, item{addr: m.Options().Addr, reply: r, err: err})
		mu.Unlock()
		return nil
	})
	if err != nil {
		return nil, err
	}
	if cm.Name == "RANDOMKEY" {
		for _, it := range items {
			if it.err == nil && it.reply != nil {
				return s.encode(cm, argv, it.reply, 0), nil
			}
		}
		return textResult("(nil)"), nil
	}
	doc := map[string]any{}
	var total int64
	for _, it := range items {
		if it.err != nil {
			doc[it.addr] = map[string]any{"error": it.err.Error()}
			continue
		}
		if n, ok := it.reply.(int64); ok {
			total += n
		}
		doc[it.addr] = toDoc(it.reply)
	}
	if cm.Name == "DBSIZE" {
		doc["total"] = total
	}
	return &driver.Result{Kind: driver.KindDoc, Doc: doc}, nil
}

// ---------------- SCAN 系列：一页是这次调用的结果，续取用返回的游标接着扫描 ----------------

type scanState struct {
	name   string
	argv   [][]byte // 原命令（游标位置在 curIdx）
	curIdx int
	cursor string // 下一次的游标（"0" = 扫完；集群 SCAN 为 节点:游标）
	cols   []driver.Column
}

func (st *scanState) more() bool { return st.cursor != "0" && st.cursor != "" }

func (s *session) scanStart(ctx context.Context, name string, argv [][]byte, firstBatch int) (*driver.Result, error) {
	st := &scanState{name: name, argv: append([][]byte{}, argv...), curIdx: 2}
	switch name {
	case "SCAN":
		st.curIdx = 1
		st.cols = []driver.Column{{Name: "key", Kind: "text"}}
	case "HSCAN":
		st.cols = []driver.Column{{Name: "field", Kind: "text"}, {Name: "value", Kind: "text"}}
		for _, a := range argv[3:] {
			if upper(a) == "NOVALUES" {
				st.cols = st.cols[:1]
			}
		}
	case "SSCAN":
		st.cols = []driver.Column{{Name: "member", Kind: "text"}}
	case "ZSCAN":
		st.cols = []driver.Column{{Name: "member", Kind: "text"}, {Name: "score", Kind: "float"}}
	}
	if len(argv) <= st.curIdx {
		return nil, fmt.Errorf("用法：%s %s", name, commands[name].Args)
	}
	st.cursor = string(argv[st.curIdx])
	if firstBatch <= 0 {
		firstBatch = 500
	}
	rows, err := s.scanMore(ctx, st, firstBatch, true)
	if err != nil {
		return nil, err
	}
	s.scan = st
	res := &driver.Result{Kind: driver.KindRows, Columns: st.cols, Rows: rows, HasMore: st.more()}
	if st.more() {
		res.Cursor = st.cursor
	}
	return res, nil
}

// scanMore 继续扫描，直到凑够 n 行或扫完；first 为真时只调用一次（第一页就是这次调用的结果）。
func (s *session) scanMore(ctx context.Context, st *scanState, n int, first bool) ([][]any, error) {
	var rows [][]any
	cli := s.client()
	for {
		var reply any
		var err error
		if st.name == "SCAN" && s.c.cluster != nil {
			reply, err = s.clusterScan(ctx, cli.(*goredis.ClusterClient), st)
		} else {
			st.argv[st.curIdx] = []byte(st.cursor)
			reply, err = cli.Do(ctx, args(st.argv)...).Result()
		}
		if err != nil {
			return nil, err
		}
		arr, ok := reply.([]any)
		if !ok || len(arr) != 2 {
			return nil, errors.New("SCAN 的回复格式不对")
		}
		st.cursor = fmt.Sprint(arr[0])
		items, _ := arr[1].([]any)
		w := len(st.cols)
		for i := 0; i+w <= len(items); i += w {
			row := make([]any, w)
			for j := 0; j < w; j++ {
				row[j] = s.cell(items[i+j])
			}
			rows = append(rows, row)
		}
		if first || !st.more() || len(rows) >= n {
			return rows, nil
		}
	}
}

// clusterScan 集群的 SCAN：游标为「主节点序号:游标」，按地址排序的主节点依次扫描。
func (s *session) clusterScan(ctx context.Context, cl *goredis.ClusterClient, st *scanState) (any, error) {
	var masters []*goredis.Client
	var mu sync.Mutex
	if err := cl.ForEachMaster(ctx, func(ctx context.Context, m *goredis.Client) error {
		mu.Lock()
		masters = append(masters, m)
		mu.Unlock()
		return nil
	}); err != nil {
		return nil, err
	}
	sortClients(masters)
	cur, err := parseScanCursor(st.cursor, true)
	if st.cursor == "0" {
		cur, err = scanCursor{}, nil
	}
	if err != nil {
		return nil, errors.New("集群的 SCAN 游标应写成 节点序号:游标（第一次用 0）")
	}
	if cur.node >= len(masters) {
		return []any{"0", []any{}}, nil
	}
	argv := append([][]byte{}, st.argv...)
	argv[st.curIdx] = []byte(strconv.FormatUint(cur.cur, 10))
	r, err := masters[cur.node].Do(ctx, args(argv)...).Result()
	if err != nil {
		return nil, err
	}
	arr, ok := r.([]any)
	if !ok || len(arr) != 2 {
		return nil, errors.New("SCAN 的回复格式不对")
	}
	next, _ := strconv.ParseUint(fmt.Sprint(arr[0]), 10, 64)
	nc := scanCursor{node: cur.node, cur: next}
	if next == 0 {
		nc = scanCursor{node: cur.node + 1}
	}
	cs := nc.String(true)
	if nc.node >= len(masters) {
		cs = "0"
	}
	return []any{cs, arr[1]}, nil
}

// Fetch 续取：SCAN 系列接着扫描，其他命令取剩下的行。
func (s *session) Fetch(ctx context.Context, n int) ([][]any, bool, error) {
	if !s.mu.TryLock() {
		return nil, false, driver.ErrBusy
	}
	defer s.mu.Unlock()
	s.touch(false)
	if n <= 0 {
		n = 500
	}
	if st := s.scan; st != nil {
		if !st.more() {
			return nil, false, nil
		}
		rows, err := s.scanMore(ctx, st, n, false)
		if err != nil {
			return nil, false, friendly(err)
		}
		return rows, st.more(), nil
	}
	if len(s.pending) == 0 {
		return nil, false, nil
	}
	k := min(n, len(s.pending))
	rows := s.pending[:k]
	s.pending = s.pending[k:]
	return rows, len(s.pending) > 0, nil
}

var (
	_ driver.QueryConn    = (*Conn)(nil)
	_ driver.QuerySession = (*session)(nil)
)
