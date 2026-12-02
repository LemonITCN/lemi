package driver

import "context"

// 通用监控与账号（docs/drivers.md §7）：驱动返回元数据，界面按元数据通用渲染，不需要为每个驱动写页面。
// MySQL / SQLite 继续用 Monitor、UserAdmin（界面有专门的页面）；新驱动实现 MonitorProvider、AccountAdmin。

// 监控分区的展示方式（MonitorSection.Kind）。
const (
	MonitorTable   = "table"   // 表格：columns + rows（进程列表、表大小排行、慢查询）
	MonitorKV      = "kv"      // 可搜索的键值表：values（变量、设置、INFO 全部值）
	MonitorMetrics = "metrics" // 指标曲线：values 按 Metrics 的定义取数，界面定时取样画曲线（计数器按相邻两次的差值算每秒速率）
)

// MonitorSection 是监控页的一个分区。
type MonitorSection struct {
	// ID 分区标识（GET /monitor/{id}）：processes | status | variables | sizes | slow 或驱动自定义。
	ID      string `json:"id"`
	Label   string `json:"label"`
	LabelEN string `json:"label_en"`
	Kind    string `json:"kind"`
	// RefreshSec 自动刷新间隔（秒），0 = 手动刷新。标签不在前台时界面暂停。
	RefreshSec int `json:"refresh_sec,omitempty"`
	// Manage 只给连接管理者（含其他会话的命令原文、可杀会话）。
	Manage bool `json:"manage,omitempty"`
	// RowKey 行动作用哪一列的值作为 ID（kind=table）。
	RowKey string `json:"row_key,omitempty"`
	// Actions 对一行可执行的动作（取消查询、断开连接），需要连接管理权限。
	Actions []MonitorAction `json:"actions,omitempty"`
	// Metrics kind=metrics 时的曲线定义。
	Metrics []MetricDef `json:"metrics,omitempty"`
	// Help 分区说明（界面放在「i」气泡里）。
	Help   string `json:"help,omitempty"`
	HelpEN string `json:"help_en,omitempty"`
}

// MonitorAction 是对一行的动作。
type MonitorAction struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	LabelEN string `json:"label_en"`
	Danger  bool   `json:"danger,omitempty"`
}

// MetricDef 是一条指标曲线。
type MetricDef struct {
	// Key 取 MonitorData.Values 里的哪个键。
	Key     string `json:"key"`
	Label   string `json:"label"`
	LabelEN string `json:"label_en"`
	// Unit count | bytes | percent | ms | ops（每秒次数）| bytes_rate（每秒字节）
	Unit string `json:"unit"`
	// Rate 计数器：界面按相邻两次取样的差值除以间隔得到每秒速率。
	Rate bool `json:"rate,omitempty"`
	// Chart 同一张图里的曲线用同一个 Chart 名（最多两条）。
	Chart string `json:"chart,omitempty"`
}

// MonitorColumn 是表格分区的一列。
type MonitorColumn struct {
	Key     string `json:"key"`
	Label   string `json:"label"`
	LabelEN string `json:"label_en,omitempty"`
	// Kind 决定对齐与格式：string | int | bytes | ms | datetime | text（长文本，界面折行显示）
	Kind string `json:"kind,omitempty"`
}

// MonitorData 是一次取数的结果。
type MonitorData struct {
	Columns []MonitorColumn   `json:"columns,omitempty"`
	Rows    []map[string]any  `json:"rows,omitempty"`
	Values  map[string]string `json:"values,omitempty"`
}

// MonitorProvider 是通用监控能力（monitor）。
type MonitorProvider interface {
	MonitorSections(ctx context.Context) ([]MonitorSection, error)
	// MonitorData 取一个分区的数据；q 是查询参数（limit 等）。
	MonitorData(ctx context.Context, section string, q map[string]string) (*MonitorData, error)
	// MonitorAction 对一行执行动作（id 是 RowKey 列的值）；不支持返回 ErrUnsupported。
	MonitorAction(ctx context.Context, section, action, id string) error
}

// AccountsInfo 描述账号页：列表的列、定位账号的键、可用操作。
type AccountsInfo struct {
	// Title / TitleEN 页面标题（例如「角色」「用户与角色」「ACL 用户」）。
	Title   string          `json:"title"`
	TitleEN string          `json:"title_en"`
	Columns []MonitorColumn `json:"columns"`
	// Key 定位一个账号的列（例如 user，MySQL 为 user + host）。
	Key []string `json:"key"`
	// Ops 可用操作：Scope=list 的在列表上方（新建、一键只读账号），Scope=row 的针对选中的账号（授权、改口令、删除）。
	Ops []AccountOp `json:"ops"`
}

// AccountOp 是一个账号操作。
type AccountOp struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	LabelEN string `json:"label_en"`
	// Scope list | row
	Scope  string `json:"scope"`
	Danger bool   `json:"danger,omitempty"`
	// Fields 表单字段（与连接表单同一种描述；row 操作会自动带上账号的键）。
	Fields []FormField `json:"fields,omitempty"`
}

// AccountDetail 是一个账号的详情（授权、规则），以只读文本展示。
type AccountDetail struct {
	// Language 文本的语言（编辑器着色用），例如 sql:postgres、redis。
	Language string   `json:"language"`
	Lines    []string `json:"lines"`
}

// AccountAdmin 是通用账号能力（users）。PlanAccount 生成的步骤文本里口令必须打码；执行时运行真实命令。
type AccountAdmin interface {
	AccountsInfo(ctx context.Context) (*AccountsInfo, error)
	ListAccounts(ctx context.Context) ([]map[string]any, error)
	AccountDetail(ctx context.Context, key map[string]string) (*AccountDetail, error)
	PlanAccount(ctx context.Context, op string, params map[string]any) (*Plan, error)
}
