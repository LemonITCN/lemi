package lang

import (
	"github.com/LemonITCN/lemi/lemi-service/internal/sqlclass"
)

// Class 是一条语句的分类（lang.classify，docs/desktop.md §8.8）：界面在 workspace_run_sql 执行前、
// 生产库危险语句确认时用。分类本身由服务端注册的语言分类器给出（sqlclass.ClassifyLang：MySQL、SQLite、PostgreSQL
// 在 internal/sqlclass，MongoDB、Redis、Elasticsearch 由各驱动注册），与服务端执行前的判断是同一套规则；
// 引擎只负责切分、换算 UTF-16 偏移与按界面语言给出原因。
type Class struct {
	Start       int                 `json:"start"` // UTF-16
	End         int                 `json:"end"`
	ReadOnly    bool                `json:"read_only"`           // 只读会话里允许执行
	Kind        string              `json:"kind"`                // read / dml / ddl / admin / tx / session / call / other
	Keyword     string              `json:"keyword"`             // 主命令（大写），审批卡片与审计显示它
	Dangerous   bool                `json:"dangerous"`           // 需要二次确认：危险、必须确认或一律禁止的都算
	Confirm     bool                `json:"confirm,omitempty"`   // 任何 AI 档位都必须逐条确认（删库、删索引、FLUSHALL 等）
	Forbidden   bool                `json:"forbidden,omitempty"` // Lemi 一律不执行（服务端会拒绝）
	Reason      string              `json:"reason,omitempty"`    // 原因（按界面语言）：禁止 > 危险 > 必须确认
	ReturnsRows bool                `json:"returns_rows"`
	Tables      []sqlclass.TableRef `json:"tables,omitempty"` // 引用的表 / 集合 / 键 / 索引
	Complete    bool                `json:"tables_complete"`  // Tables 是否解析完整
}

// Classify 切分并逐条分类；uiLang 为界面语言（zh-CN / en），决定 Reason 的语言。未知语言返回空。
// 语言的分类器没有注册时（不带驱动的构建）按「无法判断」处理：Kind=other、按写处理。
func Classify(language, text, uiLang string) []Class {
	l := normLang(language)
	sp, ok := spansOf(l, text)
	out := make([]Class, 0, len(sp))
	if !ok {
		return out
	}
	cv := newU16(text)
	for _, s := range sp {
		info := sqlclass.ClassifyLang(l, text[s.s:s.e])
		reason := info.Forbidden
		if reason == "" {
			reason = info.Dangerous
		}
		if reason == "" {
			reason = info.Confirm
		}
		kind := string(info.Kind)
		if kind == "" {
			kind = string(sqlclass.Other)
		}
		out = append(out, Class{
			Start: cv.at(s.s), End: cv.at(s.e),
			ReadOnly: info.ReadOnlyOK(), Kind: kind, Keyword: info.Keyword,
			Dangerous: info.Dangerous != "" || info.Confirm != "" || info.Forbidden != "",
			Confirm:   info.Confirm != "", Forbidden: info.Forbidden != "",
			Reason:      Reason(reason, uiLang),
			ReturnsRows: info.ReturnsRows, Tables: info.Tables, Complete: info.TablesComplete,
		})
	}
	return out
}
