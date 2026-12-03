package driver

import (
	"context"
	"encoding/json"
)

// 非关系库的设计器与管理动作（docs/drivers.md §7）：全部先返回预览（命令文本），用户确认后再执行。
// 关系库的设计器继续用 SQLConn.AlterSQL（TableDesign），不实现这些接口。

// Plan 是一组「先预览、后执行」的步骤。
type Plan struct {
	Steps []PlanStep `json:"steps"`
	// Atomic 全部步骤是否在同一事务里；false 时预览里标出「不在同一事务里」，失败时报告执行到第几步。
	Atomic bool `json:"atomic"`
	// Count 影响对象的数量（例如按模式删除键时匹配到的键数），未知为 nil。
	Count *int64 `json:"count,omitempty"`
	// Warnings 预览时给用户的提醒（例如重建索引会锁表、删除不可撤销）。
	Warnings []string `json:"warnings,omitempty"`
	// Result 执行完成后只给这一次执行的人看的结果（新建 API Key 的密钥、后台任务 ID），由步骤的 Run 填写；
	// 主干原样放进执行响应的 result 字段，不进预览与审计。
	Result map[string]any `json:"-"`
}

// PlanStep 是一步操作。
type PlanStep struct {
	// Text 给用户看、写审计的命令文本（口令等敏感值打码）。
	Text string `json:"text"`
	// Run 执行这一步（预览时不调用）。
	Run func(ctx context.Context) error `json:"-"`
}

// Texts 全部步骤的命令文本。
func (p *Plan) Texts() []string {
	out := make([]string, len(p.Steps))
	for i, s := range p.Steps {
		out[i] = s.Text
	}
	return out
}

// DesignRequest 是结构设计器（POST /connections/{cid}/designer）对非关系库的请求。
// Spec 是驱动自己的 JSON：Mongo 为「索引 + 校验规则 + 集合选项」，ES 为「新建索引（映射 + 设置 + 别名）/ 追加映射字段 /
// 改动态设置 / 别名」（具体字段写在 docs/drivers/<驱动>.md）。Redis 没有设计器。
type DesignRequest struct {
	Catalog  string `json:"catalog,omitempty"`
	Database string `json:"db"`
	// Table 要修改的对象；空 = 新建。
	Table string          `json:"table"`
	Spec  json.RawMessage `json:"spec"`
}

// Designer 是非关系库的结构设计器（ddl 能力）：按 Spec 与现状的差异生成步骤。没有变化时返回空的 Plan。
type Designer interface {
	PlanDesign(ctx context.Context, req DesignRequest) (*Plan, error)
}

// ActionRequest 是对象树上的一个管理动作（POST /connections/{cid}/actions）：
// action 为动作词表里的 drop、truncate、rename、flush、delete_keys、ttl、new_collection、new_key、new_index、
// create_database、drop_database 等；Params 是动作参数（new_name、pattern、ttl、type、value…）。
type ActionRequest struct {
	Action   string         `json:"action"`
	Catalog  string         `json:"catalog,omitempty"`
	Database string         `json:"db"`
	Table    string         `json:"table"`
	Params   map[string]any `json:"params,omitempty"`
}

// ObjectAdmin 是对象树上的管理动作。不支持的动作返回 ErrUnsupported。
// 危险动作（DangerousActions）由主干要求写权限、非只读连接，并由界面要求输入对象名确认。
type ObjectAdmin interface {
	PlanAction(ctx context.Context, req ActionRequest) (*Plan, error)
}
