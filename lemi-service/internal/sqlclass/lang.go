package sqlclass

import (
	"strings"
	"sync"
	"unicode"
)

// 按查询语言分派的语句分类（docs/drivers.md §6）。语言名是驱动的 Info.QueryLanguage。分类结果统一用 Info：
// AI 档位、只读会话、审计、库表白名单都按它判断。驱动在 init 里 RegisterLanguage；sql:mysql、sql:sqlite 内置。

// Language 是一种查询语言的分类实现。
type Language struct {
	// Classify 对单条语句分类（必填）。要求：
	//   - Kind 按语义给出：只读 → Read（返回数据时 ReturnsRows=true），写数据 → DML，改结构 → DDL，管理 → Admin，
	//     事务控制 → Tx，切换库等会话命令 → Session（只有 Keyword 为 USE 的 Session 在只读会话里放行）；拿不准 → Other（按写处理）。
	//   - Keyword 是主命令（大写），审计与审批卡片显示它。
	//   - Tables 是引用的对象（库可空 = 当前库）；解析不完整时 TablesComplete=false（有 AI 白名单时拒绝执行）。
	//   - Dangerous 非空：没有条件的批量修改、删除对象、清空等，审批卡片醒目显示。
	//   - Forbidden 非空：Lemi 一律不执行（例如读写服务器文件、执行任意脚本），主干直接报错。
	//   - Confirm 非空：即使 AI 档位是「完全放开」也要逐条确认（Redis FLUSHALL、Mongo dropDatabase、ES 删除索引）。
	Classify func(stmt string) Info
	// CTENames 语句里定义的临时名字（SQL 的 WITH 公共表表达式），白名单检查时不当作真实对象；可空。
	CTENames func(stmt string) []string
}

var (
	langMu sync.RWMutex
	langs  = map[string]Language{
		"sql:mysql": {
			Classify: func(s string) Info { return Classify(s, "mysql") },
			CTENames: func(s string) []string { return CTENames(s, "mysql") },
		},
		"sql:sqlite": {
			Classify: func(s string) Info { return Classify(s, "sqlite") },
			CTENames: func(s string) []string { return CTENames(s, "sqlite") },
		},
	}
)

// RegisterLanguage 注册一种语言的分类器（重复注册以后注册的为准）。
func RegisterLanguage(lang string, l Language) {
	if l.Classify == nil {
		panic("sqlclass: 语言 " + lang + " 没有分类函数")
	}
	langMu.Lock()
	defer langMu.Unlock()
	langs[lang] = l
}

// Registered 语言是否注册了分类器。
func Registered(lang string) bool {
	langMu.RLock()
	defer langMu.RUnlock()
	_, ok := langs[lang]
	return ok
}

func lookup(lang string) (Language, bool) {
	langMu.RLock()
	defer langMu.RUnlock()
	l, ok := langs[lang]
	return l, ok
}

// ClassifyLang 按语言分类一条语句。没有注册的 sql:<方言> 交给 Classify(stmt, 方言)；
// 其他没有注册的语言一律按「无法判断」处理：Kind=Other（按写处理，只读会话拒绝）、TablesComplete=false（白名单拒绝）。
func ClassifyLang(lang, stmt string) Info {
	if l, ok := lookup(lang); ok {
		return l.Classify(stmt)
	}
	if d, ok := strings.CutPrefix(lang, "sql:"); ok {
		return Classify(stmt, d)
	}
	return Info{Kind: Other, Keyword: firstWord(stmt), TablesComplete: false}
}

// CTENamesLang 语句里定义的临时名字（只有 SQL 有）。
func CTENamesLang(lang, stmt string) []string {
	if l, ok := lookup(lang); ok {
		if l.CTENames == nil {
			return nil
		}
		return l.CTENames(stmt)
	}
	if d, ok := strings.CutPrefix(lang, "sql:"); ok {
		return CTENames(stmt, d)
	}
	return nil
}

// firstWord 取第一个单词（大写）。
func firstWord(s string) string {
	s = strings.TrimSpace(s)
	end := strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || r == '(' || r == ';' })
	if end < 0 {
		end = len(s)
	}
	if end > 64 {
		end = 64
	}
	return strings.ToUpper(s[:end])
}
