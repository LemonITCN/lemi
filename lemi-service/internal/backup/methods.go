package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"sync"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/dumptools"
	"github.com/LemonITCN/lemi/lemi-service/internal/netdial"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqldump"
)

// 备份方式注册表（docs/drivers.md §8、§12）。每个驱动注册一份 Kit：它有哪些备份方式（Method）、每种方式怎么备份、
// 能用哪些方式还原（Restorer）、怎么做还原校验，以及驱动层面的备份范围、库名映射、还原预检。
// 备份引擎（计划、执行、压缩加密、多目标写入、保留、下载、还原与校验的调度）只按注册表分派，不认识具体驱动。
// MySQL（mysqldump、lemi）与 SQLite（sqlite_file、lemi）的实现在 methods_sql.go。

// MethodInfo 是一种备份方式的静态描述。
type MethodInfo struct {
	// ID 方式标识，计划里保存；同一驱动内唯一，例如 mysqldump、lemi、sqlite_file、pg_dump、mongodump。
	ID string
	// Ext 备份文件的扩展名（不含压缩与加密），例如 .sql、.db、.pgdump、.archive、.lemimongo、.lemiredis、.lemies。
	Ext string
	// PlainContentType 「下载为原始格式」（解密解压后）的 Content-Type。
	PlainContentType string
}

// Availability 是一种方式在当前平台、对这个连接是否可用。
type Availability struct {
	Available bool
	// Default 推荐作为默认方式（多个方式都没有标记时，第一个可用的为默认）。
	Default  bool
	Reason   string
	Warnings []string
}

// Produced 是备份时由方式填写的清单内容（BackupManifest 的一部分）。
type Produced struct {
	// Tool 生成备份的工具与版本，例如 mysqldump 8.4.13、lemi-sqldump/1、sqlite VACUUM INTO。
	Tool string
	// Databases 每个库的对象清单与每张表（集合、索引、逻辑库）的行数与内容哈希；还原校验按它比对。
	Databases []sqldump.DBManifest
	// HashAlgorithm 内容哈希的算法名（没有哈希时为空）。
	HashAlgorithm string
	Warnings      []string
}

// Progress 是方式向界面报告进度的接口（每秒推送给空间成员）。
type Progress interface {
	// Phase preparing_tool | downloading_tool | running | uploading | comparing
	Phase(phase string)
	// Table 当前处理的库与表（集合、键空间、索引）。
	Table(db, table string)
	// Tables 已完成与总的表数。
	Tables(done, total int)
	// Rows 已处理的行数（累计值）；AddRows 增加行数。
	Rows(n int64)
	AddRows(n int64)
	// Statements 还原时已执行的语句数与错误数。
	Statements(n, errs int64)
	// Total 预计的总字节数（未知时不调用）。
	Total(bytes int64)
}

// Env 是方式执行时的环境：连接、打开的数据源、解密后的参数、网络转发、客户端工具、临时目录、进度。
type Env struct {
	s *Service
	// Conn 连接配置（备份时为源连接，还原时为目标连接，校验时为校验连接或源连接）。
	Conn *conns.Connection
	// Server 服务器信息（产品、版本）。
	Server driver.ServerInfo
	// Databases 备份范围（Kit.Scope 之后的库）；还原、校验时为备份记录里的库。
	Databases []string
	// Progress 进度（可能为空操作）。
	Progress Progress
	warnings *[]string
	prog     *progress
}

// Warn 记一条警告（写进运行记录与清单）。
func (e *Env) Warn(msg string) {
	if e.warnings != nil && msg != "" {
		*e.warnings = append(*e.warnings, msg)
	}
}

// DataSource 连接的数据源（默认 catalog 的连接池）。
func (e *Env) DataSource(ctx context.Context) (driver.Conn, error) {
	return e.s.Conns.Open(ctx, e.Conn)
}

// DataSourceAt 连接在某个 catalog 上的数据源（PostgreSQL 每个数据库一组池）。
func (e *Env) DataSourceAt(ctx context.Context, catalog string) (driver.Conn, error) {
	conn, _, err := e.s.Conns.OpenAt(ctx, e.Conn, catalog, false)
	return conn, err
}

// SQL 关系库的数据源（默认 catalog）。
func (e *Env) SQL(ctx context.Context) (driver.SQLConn, error) { return e.s.Conns.SQL(ctx, e.Conn) }

// Params 解密后的连接参数（口令等密钥是明文，只能传给客户端工具的临时选项文件，不能写日志、命令行与清单）。
func (e *Env) Params() (map[string]any, error) { return e.s.Conns.DecryptParams(e.Conn) }

// Forward 为客户端工具开一个本机回环转发：127.0.0.1 随机端口 → 数据库 host:port，拨号经连接的 SSH 隧道、代理与网络策略。
// 返回本机地址与关闭函数（工具退出后调用）。
func (e *Env) Forward(ctx context.Context, host string, port int) (string, func(), error) {
	nc, err := e.s.Conns.DecryptNetwork(e.Conn)
	if err != nil {
		return "", nil, err
	}
	sys := e.s.Settings.System(ctx)
	nc.Policy = netdial.ParsePolicy(sys.ConnAllow, sys.ConnDeny)
	d := netdial.New(nc)
	fw, err := dumptools.Forward(d.DialContext, net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		d.Close()
		return "", nil, err
	}
	return fw.Addr(), func() { fw.Close(); d.Close() }, nil
}

// Tools 客户端工具管理（工具族：mysql、postgres、mongo）；没有配置时为 nil。
func (e *Env) Tools() *dumptools.Manager { return e.s.Tools }

// TmpDir 临时目录 <数据目录>/tmp/backup/<子目录>（客户端选项文件、快照、校验用的临时文件），用完即删。
func (e *Env) TmpDir(sub string) string { return e.s.tmpDir(sub) }

// RestoreEnv 是还原时的环境。
type RestoreEnv struct {
	Env
	// Run 要还原的备份记录（含清单）。
	Run *Run
	// Mapping 备份里的库名 → 目标库名（Kit.Mapping 规范化过；不支持改名的驱动为空）。
	Mapping map[string]string
}

// VerifyEnv 是还原校验时的环境。
type VerifyEnv struct {
	Env
	// Run 要校验的备份记录；Manifest 是它的清单。
	Run      *Run
	Manifest *BackupManifest
	// Target 校验连接（Kit.VerifyConnection 为 true 时是空间设置里同类型的校验连接，否则为空）。
	Target *conns.Connection
}

// Restorer 是一种还原方式。
type Restorer interface {
	// ID 还原方式：mysql | lemi | sqlite_file | psql | pg_restore | mongorestore …（还原记录里保存）。
	ID() string
	// Available 当前平台能否用（例如客户端工具缺失），不可用时给出原因。
	Available(ctx context.Context, env *Env) (bool, string)
	// Restore 把 src（解密解压后的原始备份数据）还原到 env.Conn，返回写进还原记录的结果。
	Restore(ctx context.Context, env *RestoreEnv, src io.Reader) (map[string]any, error)
}

// RestorerNamer 由还原方式实现（可选）：界面上的名称（中文、英文），GET /backups/methods 的 restore_methods 里返回。
// 没实现时：lemi 为「Lemi 自研导入器」，其他用 ID。
type RestorerNamer interface {
	Name() (zh, en string)
}

// RestorerRenamer 由还原方式实现（可选）：还原时能否按映射改名（MySQL 库名、PostgreSQL 模式名、MongoDB 库名、
// Redis 逻辑库号……），GET /backups/methods 的 restore_methods[].rename 里返回，界面按它决定是否显示库名映射。
// 没实现时 Kit 有 Mapping 就算能；Kit 没有 Mapping 时一律不能（引擎不会把映射交给还原方式）。
type RestorerRenamer interface {
	CanRename() bool
}

// CanRename 这种还原方式能否按映射改名（见 RestorerRenamer）。
func CanRename(k *Kit, r Restorer) bool {
	if k == nil || k.Mapping == nil {
		return false
	}
	if x, ok := r.(RestorerRenamer); ok {
		return x.CanRename()
	}
	return true
}

// RestorerName 还原方式的显示名（中文、英文）。
func RestorerName(r Restorer) (string, string) {
	if n, ok := r.(RestorerNamer); ok {
		if zh, en := n.Name(); zh != "" {
			if en == "" {
				en = zh
			}
			return zh, en
		}
	}
	if r.ID() == RestoreLemi {
		return "Lemi 自研导入器", "Lemi importer"
	}
	return r.ID(), r.ID()
}

// Method 是一种备份方式。
type Method interface {
	Info() MethodInfo
	// Available 当前平台与这个连接能否用（工具缺失、平台不支持、服务器版本），以及警告与是否推荐为默认。
	Available(ctx context.Context, env *Env) Availability
	// Backup 把整份备份（原始数据，压缩加密由引擎做）写到 w，并填写 out。env.Databases 是备份范围。
	Backup(ctx context.Context, env *Env, w io.Writer, out *Produced) error
	// Restorers 这种备份可以用的还原方式，按优先顺序：没有指定时用第一个可用的。
	Restorers() []Restorer
	// Verify 还原校验：把 src 还原到临时位置（校验连接上的临时库，或数据目录里的临时文件），与清单比对后清理，结果写进 res。
	Verify(ctx context.Context, env *VerifyEnv, src io.Reader, res *VerifyResult) error
}

// PlanChecker 由需要在保存计划时检查环境的方式实现（例如本平台根本没有 mysqldump）。
type PlanChecker interface {
	CheckPlan(env *Env) error
}

// Kit 是一个驱动的备份支持。
type Kit struct {
	// Driver 驱动 ID。
	Driver string
	// Methods 全部备份方式（顺序即界面上的顺序）。
	Methods []Method
	// SelectDatabases 计划能否选库（false 时整个数据源一份备份，计划里的库清空）。
	SelectDatabases bool
	// Scope 解析备份范围：selected 为计划选的库（空 = 全部），返回实际要备份的库；为 nil 时固定为 ["main"]。
	Scope func(ctx context.Context, env *Env, selected []string) ([]string, error)
	// Mapping 规范化还原的库名映射（dbs 是备份里的库）；为 nil 表示不支持改名，按原名还原。
	Mapping func(dbs []string, in map[string]string) (map[string]string, error)
	// Precheck 还原前检查目标：是否存在、是否为空、需要输入什么文字确认。
	Precheck func(ctx context.Context, env *RestoreEnv) ([]PrecheckItem, error)
	// VerifyConnection 还原校验是否需要空间备份设置里的同类型校验连接（MySQL、PostgreSQL、MongoDB、Redis、ES 需要；
	// SQLite 在数据目录的临时文件里校验，不需要）。
	VerifyConnection bool
	// MethodError 计划里的方式不属于这个驱动时的错误信息（空时用通用说法）。
	MethodError string
}

var (
	kitsMu sync.RWMutex
	kits   = map[string]*Kit{}
)

// RegisterKit 注册一个驱动的备份支持（重复注册以后注册的为准）。驱动在 init 里调用。
func RegisterKit(k *Kit) {
	if k == nil || k.Driver == "" || len(k.Methods) == 0 {
		panic("backup: Kit 需要驱动 ID 与至少一种方式")
	}
	kitsMu.Lock()
	defer kitsMu.Unlock()
	kits[k.Driver] = k
}

// KitFor 取驱动的备份支持。
func KitFor(driverID string) (*Kit, bool) {
	kitsMu.RLock()
	defer kitsMu.RUnlock()
	k, ok := kits[driverID]
	return k, ok
}

// KitDrivers 注册了备份支持的驱动（排序）。
func KitDrivers() []string {
	kitsMu.RLock()
	defer kitsMu.RUnlock()
	out := make([]string, 0, len(kits))
	for id := range kits {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Method 按 ID 取方式。
func (k *Kit) Method(id string) (Method, bool) {
	for _, m := range k.Methods {
		if m.Info().ID == id {
			return m, true
		}
	}
	return nil, false
}

// MethodIDs 全部方式的 ID。
func (k *Kit) MethodIDs() []string {
	out := make([]string, len(k.Methods))
	for i, m := range k.Methods {
		out[i] = m.Info().ID
	}
	return out
}

// errNoKit 驱动没有备份支持。
var errNoKit = errors.New("该数据库类型不支持备份")

// methodOf 取运行记录 / 计划对应的方式。
func methodOf(driverID, method string) (*Kit, Method, error) {
	k, ok := KitFor(driverID)
	if !ok {
		return nil, nil, errNoKit
	}
	m, ok := k.Method(method)
	if !ok {
		return k, nil, fmt.Errorf("未知的备份方式 %q", method)
	}
	return k, m, nil
}

// methodExt 方式的文件扩展名（未注册时按 SQL 处理）。
func methodExt(driverID, method string) string {
	if _, m, err := methodOf(driverID, method); err == nil {
		return extOf(m)
	}
	return ".sql"
}

// extOf 方式产出文件的扩展名：MethodInfo.Ext，没声明时按 SQL 文本（.sql）。
func extOf(m Method) string {
	if e := m.Info().Ext; e != "" {
		return e
	}
	return ".sql"
}

// env 构造方式的执行环境。
func (s *Service) env(c *conns.Connection, prog *progress, warns *[]string) *Env {
	if prog == nil {
		prog = &progress{}
	}
	return &Env{s: s, Conn: c, warnings: warns, Progress: prog, prog: prog}
}

// availability 计算一个连接全部方式的可用性：没有方式标记默认时，第一个可用的为默认。
func (s *Service) availability(ctx context.Context, k *Kit, c *conns.Connection) []methodView {
	e := s.env(c, nil, nil)
	if conn, err := s.Conns.Open(ctx, c); err == nil {
		if info, err := conn.Server(ctx); err == nil {
			e.Server = info
		}
	}
	out := make([]methodView, len(k.Methods))
	hasDefault := false
	for i, m := range k.Methods {
		a := m.Available(ctx, e)
		out[i] = methodView{ID: m.Info().ID, Available: a.Available, Default: a.Default && a.Available, Reason: a.Reason, Warnings: a.Warnings,
			Ext: extOf(m), RestoreMethods: restoreViews(ctx, k, m, e)}
		hasDefault = hasDefault || out[i].Default
	}
	if !hasDefault {
		for i := range out {
			if out[i].Available {
				out[i].Default = true
				break
			}
		}
	}
	return out
}

// methodView 是 GET /backups/methods 的一项。
type methodView struct {
	ID        string   `json:"id"`
	Available bool     `json:"available"`
	Default   bool     `json:"default,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
	// Ext 产出文件的扩展名（不含压缩与加密后缀），例如 .sql、.db、.archive、.lemimongo、.lemiredis、.redis、.lemies。
	Ext string `json:"ext"`
	// RestoreMethods 这种备份能用的还原方式，按优先顺序（还原时不指定就用第一个可用的）。
	RestoreMethods []restoreView `json:"restore_methods"`
}

// restoreView 是 methodView 里的一种还原方式。
type restoreView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	NameEN    string `json:"name_en"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// Rename 还原时能否按映射改名（库名、模式名、逻辑库号……）；不能时界面不显示映射，按原名还原。
	Rename bool `json:"rename"`
}

// restoreViews 方式的全部还原方式、在本平台是否可用、能否改名。
func restoreViews(ctx context.Context, k *Kit, m Method, e *Env) []restoreView {
	rs := m.Restorers()
	out := make([]restoreView, 0, len(rs))
	for _, r := range rs {
		zh, en := RestorerName(r)
		ok, why := r.Available(ctx, e)
		v := restoreView{ID: r.ID(), Name: zh, NameEN: en, Available: ok, Rename: CanRename(k, r)}
		if !ok {
			v.Reason = why
		}
		out = append(out, v)
	}
	return out
}

// chooseRestorer 选还原方式：want 为空时取第一个可用的；指定了就必须是这种备份能用的、而且可用。
func (s *Service) chooseRestorer(ctx context.Context, r *Run, c *conns.Connection, want string) (Restorer, error) {
	_, m, err := methodOf(r.Driver, r.Method)
	if err != nil {
		return nil, apperr.Bad("%s", err.Error())
	}
	rs := m.Restorers()
	e := s.env(c, nil, nil)
	if want != "" {
		for _, x := range rs {
			if x.ID() == want {
				if ok, why := x.Available(ctx, e); !ok {
					return nil, apperr.Bad("%s", why)
				}
				return x, nil
			}
		}
		return nil, apperr.Bad("%s", restoreMismatch(r.Method, want))
	}
	for _, x := range rs {
		if ok, _ := x.Available(ctx, e); ok {
			return x, nil
		}
	}
	return nil, apperr.Bad("不支持的还原方式")
}

// restoreMismatch 指定的还原方式不适用于这种备份时的说明。
func restoreMismatch(method, want string) string {
	switch method {
	case MethodSQLiteFile:
		return "SQLite 文件快照只能直接替换文件"
	case MethodLemi:
		return "自研导出器的备份只能用自研导入器还原"
	}
	return "不支持的还原方式"
}

// ---------------- progress 实现 Progress ----------------

func (p *progress) Phase(phase string) { p.set(func(x *progress) { x.phase = phase }) }
func (p *progress) Table(db, table string) {
	p.set(func(x *progress) { x.database, x.table = db, table })
}
func (p *progress) Tables(done, total int) {
	p.set(func(x *progress) { x.tablesDone, x.tablesTotal = done, total })
}
func (p *progress) Rows(n int64)    { p.rows.Store(n) }
func (p *progress) AddRows(n int64) { p.rows.Add(n) }
func (p *progress) Statements(n, errs int64) {
	p.set(func(x *progress) { x.statements, x.errors = n, errs })
}
func (p *progress) Total(bytes int64) { p.total.Store(bytes) }

var _ Progress = (*progress)(nil)
