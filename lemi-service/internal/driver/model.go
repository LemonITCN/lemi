package driver

import (
	"math"
	"strconv"
	"strings"
)

// 数据模型（docs/drivers.md §2）。主干按模型而不是按驱动分派：表格浏览、结构、导出导入、AI 白名单。
const (
	ModelRelational = "relational" // MySQL、SQLite、PostgreSQL
	ModelDocument   = "document"   // MongoDB
	ModelKeyValue   = "keyvalue"   // Redis
	ModelSearch     = "search"     // Elasticsearch / OpenSearch
)

// Levels 是各层在界面上的叫法（catalog → db → 对象）。Catalog 为空表示没有 catalog 层。
type Levels struct {
	Catalog string `json:"catalog,omitempty"`
	DB      string `json:"db"`
	Table   string `json:"table"`
}

// ConsoleInfo 描述驱动的查询控制台。
type ConsoleInfo struct {
	// Language 查询语言，与 Info.QueryLanguage 相同：sql:mysql | sql:sqlite | sql:postgres | mongo | redis | es。
	Language string `json:"language"`
	// Split 文本是否按语言切成多条语句逐条执行（全部语言都切，留作以后整段执行的语言）。
	Split bool `json:"split"`
	// Explain 是否支持 POST /sessions/{sid}/explain。
	Explain bool `json:"explain"`
	// Transactions 是否支持手动事务（BEGIN / COMMIT / ROLLBACK 与界面上的事务按钮）。
	Transactions bool `json:"transactions"`
	// Example 编辑器占位里的示例写法（AI 环境块也用它告诉模型该写什么语言）。
	Example string `json:"example,omitempty"`
}

// DefaultLevels 按模型给出各层的默认叫法（驱动没有声明时用）。
func DefaultLevels(model string) (zh, en Levels) {
	switch model {
	case ModelDocument:
		return Levels{DB: "数据库", Table: "集合"}, Levels{DB: "Database", Table: "Collection"}
	case ModelKeyValue:
		return Levels{DB: "逻辑库", Table: "键"}, Levels{DB: "Database", Table: "Key"}
	case ModelSearch:
		return Levels{DB: "集群", Table: "索引"}, Levels{DB: "Cluster", Table: "Index"}
	}
	return Levels{DB: "库", Table: "表"}, Levels{DB: "Database", Table: "Table"}
}

// Describe 返回补全了默认值的驱动描述：Model 与 Category 互相补齐，控制台语言取 QueryLanguage，层级叫法按模型取默认值。
// 主干与接口一律用它，不直接用 d.Info()。
func Describe(d Driver) Info {
	return Normalize(d.Info())
}

// Normalize 补全驱动描述的默认值（见 Describe）。
func Normalize(i Info) Info {
	if i.Model == "" {
		i.Model = i.Category
	}
	if i.Model == "" {
		i.Model = ModelRelational
	}
	if i.Category == "" {
		i.Category = i.Model
	}
	if i.Console.Language == "" {
		i.Console.Language = i.QueryLanguage
	}
	if i.QueryLanguage == "" {
		i.QueryLanguage = i.Console.Language
	}
	zh, en := DefaultLevels(i.Model)
	if i.Levels.DB == "" {
		i.Levels.DB = zh.DB
	}
	if i.Levels.Table == "" {
		i.Levels.Table = zh.Table
	}
	if i.LevelsEN.DB == "" {
		i.LevelsEN.DB = en.DB
	}
	if i.LevelsEN.Table == "" {
		i.LevelsEN.Table = en.Table
	}
	if i.Levels.Catalog != "" && i.LevelsEN.Catalog == "" {
		i.LevelsEN.Catalog = i.Levels.Catalog
	}
	if i.Methods == nil {
		i.Methods = []string{}
	}
	if i.Capabilities == nil {
		i.Capabilities = []string{}
	}
	return i
}

// HasCatalogs 驱动是否有 catalog 层（只有 PostgreSQL：一个 catalog 是一个数据库，各自一组连接池）。
func (i Info) HasCatalogs() bool { return i.Levels.Catalog != "" }

// Relational 是否关系库（走通用 SQL 会话引擎、TableInfo、SQL 变更集）。
func (i Info) Relational() bool {
	m := i.Model
	if m == "" {
		m = i.Category
	}
	return m == "" || m == ModelRelational
}

// IsSQLLanguage 查询语言是否 SQL（sql:<方言>）。
func IsSQLLanguage(lang string) bool { return strings.HasPrefix(lang, "sql:") }

// SQLDialect 从 sql:<方言> 取方言名；不是 SQL 返回空。
func SQLDialect(lang string) string {
	if !IsSQLLanguage(lang) {
		return ""
	}
	return strings.TrimPrefix(lang, "sql:")
}

// CatalogDriver 由有 catalog 层的驱动实现：连接设置里的默认 catalog（ConnConfig.Catalog 为空时连它）。
// 主干用它把「空」与「默认库的名字」归一成同一个连接池，并解释 AI 白名单里省略 catalog 的写法。
type CatalogDriver interface {
	DefaultCatalog(params map[string]any) string
}

// ReadOnlyPooler 由需要为只读会话单独建池的驱动实现（连接设置里填了只读凭据：Mongo 用户、Redis ACL 用户、ES API Key）。
// 返回 true 时，只读会话、表格浏览用 ConnConfig.ReadOnlyPool = true 打开另一组连接池，驱动用只读凭据登录。
// 关系库在会话层强制只读，不需要实现。
type ReadOnlyPooler interface {
	SeparateReadOnlyPool(params map[string]any) bool
}

// FormatBytes 与网页版对象树相同的大小格式（B、KB、MB、GB、TB，小于 10 的保留一位小数）。
func FormatBytes(n int64) string {
	if n <= 0 {
		return ""
	}
	u := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	v := float64(n)
	for v >= 1024 && i < len(u)-1 {
		v /= 1024
		i++
	}
	// 与 JavaScript 的 toFixed 一样四舍五入（Go 的 FormatFloat 是银行家舍入）
	if v < 10 && i > 0 {
		return strconv.FormatFloat(math.Floor(v*10+0.5)/10, 'f', 1, 64) + " " + u[i]
	}
	return strconv.FormatFloat(math.Floor(v+0.5), 'f', 0, 64) + " " + u[i]
}
