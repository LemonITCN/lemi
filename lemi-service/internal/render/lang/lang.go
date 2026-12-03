// Package lang 是公共引擎的语言服务（docs/desktop.md §8.8）：六种查询语言（sql:mysql、sql:sqlite、sql:postgres、
// mongo、redis、es）外加 json 的词法着色、语句切分、当前语句定位、格式化、函数参数提示与补全。
//
// 对外的位置一律是 UTF-16 码元偏移（三端文本控件都按 UTF-16 计）；内部按字节处理，出入口统一换算。
// 所有函数都是纯函数，可以并发调用；输入不合法时返回空结果，不 panic。
package lang

import (
	"errors"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

// 词法类型（§8.8 的词表，颜色取 core.palette 的 syntax.<类型>）。
const (
	TKeyword  = "keyword"
	TFunction = "function"
	TType     = "type"
	TIdent    = "ident"
	TQuoted   = "quoted_ident"
	TString   = "string"
	TNumber   = "number"
	TComment  = "comment"
	TOperator = "operator"
	TPunct    = "punct"
	TVariable = "variable"
	TField    = "field"
	TCommand  = "command"
	TError    = "error"
)

// 语言名（驱动 Info.query_language 的取值，另加 json）。
const (
	LangMySQL    = "sql:mysql"
	LangSQLite   = "sql:sqlite"
	LangPostgres = "sql:postgres"
	LangMongo    = "mongo"
	LangRedis    = "redis"
	LangES       = "es"
	LangJSON     = "json"
)

// Languages 返回支持的语言。
func Languages() []string {
	return []string{LangMySQL, LangSQLite, LangPostgres, LangMongo, LangRedis, LangES, LangJSON}
}

// Token 是一个着色记号：[开始, 长度, 类型]（UTF-16）。
type Token struct {
	Start, Len int
	Type       string
}

// MarshalJSON 输出 [start, len, "type"]。
func (t Token) MarshalJSON() ([]byte, error) {
	b := make([]byte, 0, 24+len(t.Type))
	b = append(b, '[')
	b = strconv.AppendInt(b, int64(t.Start), 10)
	b = append(b, ',')
	b = strconv.AppendInt(b, int64(t.Len), 10)
	b = append(b, ',')
	b = strconv.AppendQuote(b, t.Type)
	b = append(b, ']')
	return b, nil
}

// Statement 是切出的一条语句：[Start, End) 是 UTF-16 偏移，Text 是这段原文。
type Statement struct {
	Start int    `json:"start"`
	End   int    `json:"end"`
	Text  string `json:"text"`
}

// FormatOptions 是格式化选项。
type FormatOptions struct {
	// KeywordCase 关键字大小写：upper（默认）/ lower / preserve。
	KeywordCase string `json:"keyword_case"`
	// Indent 缩进空格数，默认 2（1~8）。
	Indent int `json:"indent"`
}

// Signature 是函数参数提示。不在函数参数里时 Label 为空、Params 为空、Active 为 -1。
type Signature struct {
	Label  string   `json:"label"`
	Params []string `json:"params"`
	Active int      `json:"active"`
}

// Item 是一个补全项。Insert 是选中后替换 [From, To) 的文本（需要时已加引号）。
type Item struct {
	Label  string `json:"label"`
	Kind   string `json:"kind"`
	Detail string `json:"detail,omitempty"`
	Insert string `json:"insert"`
	Sort   int    `json:"sort"`
}

// Completion 是补全结果：[From, To) 是要替换的范围（UTF-16）。
type Completion struct {
	From  int    `json:"from"`
	To    int    `json:"to"`
	Items []Item `json:"items"`
}

// 补全项种类。
const (
	KAlias      = "alias"
	KTable      = "table"
	KColumn     = "column"
	KKeyword    = "keyword"
	KFunction   = "function"
	KType       = "type"
	KCollection = "collection"
	KField      = "field"
	KOperator   = "operator"
	KMethod     = "method"
	KCommand    = "command"
	KKey        = "key"
	KPath       = "path"
	KIndex      = "index"
	KValue      = "value"
)

// MaxItems 是补全项的上限。
const MaxItems = 200

// rtok 是内部记号：字节偏移 [s, e)。
type rtok struct {
	s, e int
	typ  string
}

// span 是内部语句范围：字节偏移 [s, e)。
type span struct{ s, e int }

func normLang(language string) string {
	l := strings.ToLower(strings.TrimSpace(language))
	switch l {
	case "mysql", "mariadb", "sql":
		return LangMySQL
	case "sqlite", "sqlite3":
		return LangSQLite
	case "postgres", "postgresql", "pg", "pgsql":
		return LangPostgres
	case "mongodb":
		return LangMongo
	case "elasticsearch", "opensearch":
		return LangES
	}
	return l
}

// Tokens 词法着色。from/to（UTF-16）只过滤返回的记号：与 [from, to) 有交集的才返回，小于 0 表示不限。
// 词法总是从文本开头算起，保证跨区域的块注释与字符串正确。未知语言返回空。
func Tokens(language, text string, from, to int) []Token {
	var toks []rtok
	switch normLang(language) {
	case LangMySQL:
		toks = sqlHighlight(text, dMySQL)
	case LangSQLite:
		toks = sqlHighlight(text, dSQLite)
	case LangPostgres:
		toks = sqlHighlight(text, dPostgres)
	case LangMongo:
		toks = mongoHighlight(text)
	case LangRedis:
		toks = redisHighlight(text)
	case LangES:
		toks = esHighlight(text)
	case LangJSON:
		toks = jsonHighlight(text, 0, len(text))
	default:
		return []Token{}
	}
	out := make([]Token, 0, len(toks))
	cv := newU16(text)
	for _, t := range toks {
		if t.e <= t.s {
			continue
		}
		s := cv.at(t.s)
		e := cv.at(t.e)
		if from >= 0 && e <= from {
			continue
		}
		if to >= 0 && s >= to {
			break
		}
		out = append(out, Token{Start: s, Len: e - s, Type: t.typ})
	}
	return out
}

// spansOf 是切分、当前语句与语句分类共用的语句范围（字节）。执行时服务端按 sqlsplit.SplitLang 切分，引擎要切出
// 同样的语句，「执行当前语句」才不会多发或少发：SQL 三种方言本来就复用 internal/sqlsplit；mongo、redis、es
// 直接调用驱动注册的切分器（与 lang.classify 调用驱动注册的分类器同一做法），不带驱动的构建退回本包的同规则移植
// （mongoSpans / redisSpans / esSpans，用共用用例与服务端逐条对拍，见 split_shared_test.go）。
func spansOf(language, text string) ([]span, bool) {
	switch l := normLang(language); l {
	case LangMySQL:
		return sqlSpans(text, dMySQL), true
	case LangSQLite:
		return sqlSpans(text, dSQLite), true
	case LangPostgres:
		return sqlSpans(text, dPostgres), true
	case LangMongo, LangRedis, LangES:
		if sp, ok := serverSpans(l, text); ok {
			return sp, true
		}
		switch l {
		case LangMongo:
			return mongoSpans(text), true
		case LangRedis:
			return redisSpans(text), true
		}
		return esSpans(text), true
	case LangJSON:
		return jsonSpans(text), true
	}
	return nil, false
}

// serverSpans 取驱动为这门语言注册的切分器（sqlsplit.RegisterLanguage）切出的语句；没有注册，或者偏移不合法
// （不应发生）时 ok 为假，由调用方退回本包的切分。
func serverSpans(lang, text string) ([]span, bool) {
	if !sqlsplit.Registered(lang) {
		return nil, false
	}
	sts := sqlsplit.SplitLang(lang, text)
	out := make([]span, 0, len(sts))
	prev := 0
	for _, s := range sts {
		a, b := int(s.StartOffset), int(s.EndOffset)
		if a < prev || b < a || b > len(text) {
			return nil, false
		}
		out = append(out, span{a, b})
		prev = b
	}
	return out, true
}

// Split 切分语句（lang.split）。未知语言返回空。
func Split(language, text string) []Statement {
	sp, ok := spansOf(language, text)
	out := make([]Statement, 0, len(sp))
	if !ok {
		return out
	}
	cv := newU16(text)
	for _, s := range sp {
		out = append(out, Statement{Start: cv.at(s.s), End: cv.at(s.e), Text: text[s.s:s.e]})
	}
	return out
}

// StatementAt 返回光标（UTF-16 偏移）所在的语句（lang.statement_at，「执行当前语句」用）。
// 光标在语句内或语句后的分隔符与空白里都算这一条；光标在两条语句之间且与上一条隔了换行、后面到下一条之间只有空白时取下一条。
func StatementAt(language, text string, pos int) (start, end int, ok bool) {
	sp, known := spansOf(language, text)
	if !known || len(sp) == 0 {
		return 0, 0, false
	}
	b := u16ToByte(text, pos)
	s := pickStatement(text, sp, b)
	cv := newU16(text)
	return cv.at(s.s), cv.at(s.e), true
}

// pickStatement 与网页版 lemi-console/src/lib/sqlsplit.ts 的 statementAt 同一规则。
func pickStatement(src string, list []span, cur int) span {
	bi := -1
	for i, s := range list {
		if cur >= s.s {
			bi = i
		} else {
			break
		}
	}
	if bi < 0 {
		return list[0]
	}
	best := list[bi]
	if bi+1 < len(list) && cur > best.e {
		next := list[bi+1]
		between := src[best.e:cur]
		if strings.Contains(between, "\n") && strings.TrimSpace(src[cur:next.s]) == "" {
			return next
		}
	}
	return best
}

// ErrUnknownLanguage 表示不认识的语言。
var ErrUnknownLanguage = errors.New("不支持的语言")

// Format 格式化（lang.format）。只改空白与关键字大小写，不改变语义；看不懂的结构原样保留。
func Format(language, text string, o FormatOptions) (string, error) {
	o = o.norm()
	switch normLang(language) {
	case LangMySQL:
		return formatSQL(text, dMySQL, o), nil
	case LangSQLite:
		return formatSQL(text, dSQLite, o), nil
	case LangPostgres:
		return formatSQL(text, dPostgres, o), nil
	case LangMongo:
		return formatMongo(text, o), nil
	case LangRedis:
		return formatRedis(text, o), nil
	case LangES:
		return formatES(text, o), nil
	case LangJSON:
		return formatJSONText(text, o), nil
	}
	return "", ErrUnknownLanguage
}

func (o FormatOptions) norm() FormatOptions {
	switch strings.ToLower(o.KeywordCase) {
	case "lower":
		o.KeywordCase = "lower"
	case "preserve", "keep", "none":
		o.KeywordCase = "preserve"
	default:
		o.KeywordCase = "upper"
	}
	if o.Indent <= 0 {
		o.Indent = 2
	}
	if o.Indent > 8 {
		o.Indent = 8
	}
	return o
}

// recase 按选项改关键字大小写。只动 ASCII 字母（关键字都是 ASCII；非 ASCII 字节原样保留，不做 Unicode 大小写变换）。
func (o FormatOptions) recase(s string) string {
	switch o.KeywordCase {
	case "preserve":
		return s
	case "lower":
		return asciiCase(s, false)
	}
	return asciiCase(s, true)
}

func asciiCase(s string, upper bool) string {
	b := []byte(s)
	for i, c := range b {
		if upper && c >= 'a' && c <= 'z' {
			b[i] = c - 32
		} else if !upper && c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func emptySignature() Signature { return Signature{Params: []string{}, Active: -1} }

// SignatureAt 返回光标处的函数参数提示（lang.signature）。不在函数参数里时返回空提示。
func SignatureAt(language, text string, pos int) Signature {
	b := u16ToByte(text, pos)
	switch normLang(language) {
	case LangMySQL:
		return sqlSignature(text, b, dMySQL)
	case LangSQLite:
		return sqlSignature(text, b, dSQLite)
	case LangPostgres:
		return sqlSignature(text, b, dPostgres)
	case LangMongo:
		return mongoSignature(text, b)
	case LangRedis:
		return redisSignature(text, b)
	}
	return emptySignature()
}

// Complete 补全（lang.complete 的纯函数部分）。schema 是客户端核心拉取的结构快照（格式见包说明与契约 §8.8）；
// explicit 为假时，光标不在词上（例如刚输入空格）不给结果。
func Complete(language, text string, pos int, schema map[string]any, explicit bool) Completion {
	b := u16ToByte(text, pos)
	var r compResult
	switch normLang(language) {
	case LangMySQL:
		r = sqlComplete(text, b, dMySQL, schema, explicit)
	case LangSQLite:
		r = sqlComplete(text, b, dSQLite, schema, explicit)
	case LangPostgres:
		r = sqlComplete(text, b, dPostgres, schema, explicit)
	case LangMongo:
		r = mongoComplete(text, b, schema, explicit)
	case LangRedis:
		r = redisComplete(text, b, schema, explicit)
	case LangES:
		r = esComplete(text, b, schema, explicit)
	default:
		r = compResult{from: b, to: b}
	}
	return r.finish(text)
}
