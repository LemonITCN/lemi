package driver

import (
	"context"
	"encoding/json"
)

// 非关系库的表格浏览与编辑（docs/drivers.md §5）。关系库继续由主干拼 SQL（spec §9），不实现这些接口。
//
// POST /connections/{cid}/data/query、/data/count、/data/apply、/data/cell 对所有驱动通用，按 model 解释：
//
//	document（Mongo）where = 过滤器 JSON（Extended JSON）；order_by = 排序 JSON；另有 projection；键 = _id
//	search（ES）    where = Query DSL JSON 或 query string（以 { 开头视为 DSL）；order_by = 排序 JSON 或「字段:asc」；键 = _id（另带 _index、_routing）
//	keyvalue（Redis）打开一个键（table = 键名，db = 逻辑库号）：返回键信息与按类型展开的行（§5.1）

// DataRequest 是表格页的一次查询。
type DataRequest struct {
	Catalog    string `json:"catalog,omitempty"`
	Database   string `json:"db"`
	Table      string `json:"table"`
	Where      string `json:"where"`
	OrderBy    string `json:"order_by"`
	Projection string `json:"projection,omitempty"`
	Limit      int    `json:"limit"`
	Offset     int    `json:"offset"`
	// Cursor 上一页结果的 cursor（ES search_after、Redis HSCAN/SSCAN 游标），有它时忽略 Offset。
	Cursor string `json:"cursor,omitempty"`
	// CellLimit 单元格截断上限（字节），0 = 默认 64 KB。
	CellLimit int `json:"-"`
}

// KeyInfo 是 Redis 键视图上方的键信息（§5.1）。
type KeyInfo struct {
	Type     string `json:"type"`               // string | hash | list | set | zset | stream | ReJSON-RL
	TTL      int64  `json:"ttl"`                // 秒；-1 = 永不过期
	Encoding string `json:"encoding,omitempty"` // OBJECT ENCODING
	Memory   int64  `json:"memory,omitempty"`   // MEMORY USAGE（字节）
	Length   int64  `json:"length"`             // STRLEN / HLEN / LLEN / SCARD / ZCARD / XLEN
	// Extra 类型特有的信息（stream 的消费组等）。
	Extra map[string]any `json:"extra,omitempty"`
}

// DataPage 是一页数据：Result 的 columns / rows / has_more / cursor / editable / model，Redis 另有键信息。
type DataPage struct {
	Result  *Result  `json:"result"`
	KeyInfo *KeyInfo `json:"key_info,omitempty"`
}

// DataBrowser 是非关系库的表格浏览。
//
// 约定：BrowseData 只读（永远不写数据）；按 Limit 返回一页，Result.HasMore 表示还有，能续取时给 Result.Cursor；
// 列 = 本页文档顶层字段的并集，_id 在最前、其余按首次出现顺序，文档缺少的字段为 None；
// Result.Editable 说明能否编辑（键是什么、为什么不能）；条件写错时返回给用户看的错误（不要泄露连接信息）。
type DataBrowser interface {
	BrowseData(ctx context.Context, q DataRequest) (*DataPage, error)
	CountData(ctx context.Context, q DataRequest) (int64, error)
}

// DataChange 是表格里的一处修改（按 model 解释，见 docs/drivers.md §5）。
type DataChange struct {
	// Op update | insert | delete；Redis 另有 set、hset、hdel、lset、lpush、rpush、lrem、sadd、srem、zadd、zrem、xadd、xdel、
	// expire、persist、rename、json_set。
	Op string `json:"op"`
	// Key 定位一行：文档为 {"_id": …}（ES 另带 _index、_routing），Redis 为 {"field"|"index"|"member"|"id": …}。
	Key map[string]any `json:"key,omitempty"`
	// Set 新值；值为 $none 表示删掉这个字段。
	Set map[string]any `json:"set,omitempty"`
	// Old 改之前的值（乐观并发：文档按这些字段等值匹配，ES 用 if_seq_no / if_primary_term）。
	Old map[string]any `json:"old,omitempty"`
	// Values 新增的一行 / 一篇文档。
	Values map[string]any `json:"values,omitempty"`
	// Args Redis 扩展操作的参数（value、score、ttl、new_name、count…）。
	Args map[string]any `json:"args,omitempty"`
	// Raw 前端提交的这处修改的原始 JSON（主干原样转交，可能为空：导入等内部调用没有）。上面几个 map 是解码后的值，
	// 嵌套对象的字段顺序已经丢了；要按提交时的字段顺序写入的驱动（Redis 的 JSON 文档与 Stream 消息字段）从这里保序解析。
	Raw json.RawMessage `json:"-"`
}

// DataApply 是一次提交。
type DataApply struct {
	Catalog  string       `json:"catalog,omitempty"`
	Database string       `json:"db"`
	Table    string       `json:"table"`
	Changes  []DataChange `json:"changes"`
	// DryRun 只返回将执行的命令文本（预览），不执行。
	DryRun bool `json:"dry_run"`
}

// DataApplyResult 是提交结果（与关系库的 /data/apply 返回同样的字段）。
type DataApplyResult struct {
	// Statements 每处修改对应的命令文本（预览与审计用，口令等敏感值打码）。
	Statements []string `json:"statements"`
	// Applied 已执行成功的修改数。
	Applied int `json:"applied"`
	// FailedAt 第几处修改失败（从 0 起），-1 表示全部成功。
	FailedAt int    `json:"failed_at"`
	Error    string `json:"error,omitempty"`
	// Atomic 全部修改是否在同一事务里（失败时整体回滚）。false 时界面在预览里标出「不在同一事务里」，失败时已执行的部分不会撤销。
	Atomic bool `json:"atomic"`
	// InsertedKeys 新增文档的键（按单元格编码，例如 ObjectId 为 $ext）。
	InsertedKeys []any `json:"inserted_keys,omitempty"`
}

// DataEditor 是非关系库的表格编辑。
//
// 约定：update 必须做乐观并发检查（文档：键 + Old 里的字段等值匹配，matchedCount != 1 视为「该行已被修改或删除」）；
// 能用事务时整体在一个事务里执行（Atomic = true），失败整体回滚；不能时逐条执行，在 FailedAt / Applied 里如实报告；
// DryRun 时不连数据库写任何东西。权限、只读、审计由主干在调用前后处理。
type DataEditor interface {
	ApplyData(ctx context.Context, req DataApply) (*DataApplyResult, error)
}

// CellRequest 取一个单元格的完整值（/data/cell）。
type CellRequest struct {
	Catalog  string         `json:"catalog,omitempty"`
	Database string         `json:"db"`
	Table    string         `json:"table"`
	Column   string         `json:"column"`
	Key      map[string]any `json:"key"`
	// Limit 上限（字节），主干传 16 MB。
	Limit int `json:"-"`
}

// CellReader 取被截断的单元格的完整值（长文本、大的 $json），按单元格编码返回。
type CellReader interface {
	ReadCell(ctx context.Context, req CellRequest) (value any, col Column, err error)
}

// Completer 是编辑器补全用的结构快照：集合 / 索引 → 字段（Mongo 抽样，ES 取映射；Redis 可返回常用键前缀）。
// 关系库由主干从 information_schema / pragma 取，不需要实现。
type Completer interface {
	Completion(ctx context.Context, catalog, db string) (map[string][]string, error)
}
