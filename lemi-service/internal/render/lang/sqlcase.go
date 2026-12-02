package lang

import "strings"

// 格式化时决定哪些词改大小写。原则：只改确定是关键字的词，可能是表名、别名、列名的一律不动
// （MySQL 在 Linux 上表名与表别名区分大小写，改了会出错；列名改大写也难看）。
//   - 保留字总是关键字；点号前后的词总是标识符；
//   - 紧跟 ( 的：表名位置是标识符，结构关键字（VALUES、IN…）是关键字，内置函数保持原样，类型改；
//   - 非保留关键字：语句开头、跟在关键字/字面量/右括号后面时是关键字；跟在表名引导词、AS、逗号、左括号、运算符、
//     表达式起始词（WHERE、AND、BY…）后面，或在查询语句里跟在标识符后面（别名位置）时是标识符；
//     DDL 语句里跟在标识符后面的类型与关键字（列定义的类型、ALTER TABLE t ADD …）是关键字；
//   - 若干短语按后一个词判断（PARTITION BY、NULLS FIRST、ROWS BETWEEN、ON DUPLICATE KEY…）。

var exprStart = wordSet(`SELECT DISTINCT ALL ANY SOME WHERE AND OR NOT XOR ON SET BY HAVING WHEN THEN ELSE RETURNING LIKE
ILIKE RLIKE REGEXP IN IS BETWEEN CASE RETURN VALUES DIV MOD TOP USING`)

var phraseNext = map[string][]string{
	"PARTITION": {"BY"}, "ORDER": {"BY"}, "GROUP": {"BY"},
	"NULLS": {"FIRST", "LAST"},
	"ROWS":  {"BETWEEN", "UNBOUNDED", "CURRENT"}, "RANGE": {"BETWEEN", "UNBOUNDED", "CURRENT"}, "GROUPS": {"BETWEEN", "UNBOUNDED", "CURRENT"},
	"UNBOUNDED": {"PRECEDING", "FOLLOWING"}, "CURRENT": {"ROW"},
	"DUPLICATE": {"KEY"}, "SHARE": {"MODE"}, "SKIP": {"LOCKED"},
	"DELETE": {"CASCADE", "RESTRICT", "SET", "NO"}, "UPDATE": {"CASCADE", "RESTRICT", "SET", "NO", "CURRENT_TIMESTAMP"},
	"NO": {"ACTION"}, "IF": {"NOT", "EXISTS"},
}

var ddlFirst = wordSet(`CREATE ALTER DROP TRUNCATE RENAME GRANT REVOKE COMMENT ANALYZE OPTIMIZE REPAIR`)

func isKwTok(t *ftok) bool { return t != nil && t.k == kWord && t.cls != wcIdent }

// decideCase 给语句里的词定类别与是否改大小写（结果写在 ftok.cls / ftok.rec）。
func decideCase(ft []*ftok, d dialect) {
	w := words(d)
	if len(ft) == 0 {
		return
	}
	first := ""
	if ft[0].k == kWord {
		first = ft[0].up
	}
	ddl := ddlFirst[first]
	caseDepth := 0
	var owners []string
	for i, t := range ft {
		var prev, next *ftok
		if i > 0 {
			prev = ft[i-1]
		}
		if i+1 < len(ft) {
			next = ft[i+1]
		}
		if t.k == kPunct {
			switch t.txt {
			case "(":
				o := ""
				if prev != nil && prev.k == kWord {
					o = prev.up
				}
				owners = append(owners, o)
			case ")":
				if len(owners) > 0 {
					owners = owners[:len(owners)-1]
				}
			}
			continue
		}
		if t.k != kWord {
			continue
		}
		u := t.up
		pu, nu := "", ""
		if prev != nil && prev.k == kWord {
			pu = prev.up
		}
		if next != nil && next.k == kWord {
			nu = next.up
		}
		owner := ""
		if len(owners) > 0 {
			owner = owners[len(owners)-1]
		}
		isP := func(x *ftok, p string) bool { return x != nil && x.k == kPunct && x.txt == p }
		isOp := func(x *ftok) bool { return x != nil && x.k == kOp }
		kw := func() { t.cls, t.rec = wcKeyword, true }
		typ := func() { t.cls, t.rec = wcType, true }
		ident := func() { t.cls, t.rec = wcIdent, false }
		known := w.keywords[u] || w.types[u]
		switch {
		case isP(prev, ".") || isP(next, "."):
			if isP(next, "(") {
				t.cls = wcFunction
			} else {
				ident()
			}
		case d == dPostgres && prev != nil && prev.k == kOp && prev.txt == "::":
			typ()
		case pu == "AS" && castFuncs[owner]:
			typ()
		case u == "CASE":
			kw()
			caseDepth++
		case u == "END" && caseDepth > 0:
			kw()
			caseDepth--
		case u == "VALUES" && isP(next, "(") && isOp(prev):
			// ON DUPLICATE KEY UPDATE a = VALUES(a)：函数用法，保持紧贴括号
			t.cls, t.rec = wcFunction, true
		case w.reserved[u]:
			if isP(next, "(") && w.funcs[u].Name != "" && !structuralKW[u] && !w.types[u] {
				t.cls = wcFunction // MySQL 的 LEFT(、IF(、REPLACE( 等：函数名保持原样
			} else if w.types[u] {
				typ()
			} else {
				kw()
			}
		case isP(next, "("):
			prevIdent := prev != nil && (prev.k == kQIdent || prev.k == kWord && prev.cls == wcIdent)
			switch {
			case tableIntro[pu]:
				ident()
			case structuralKW[u]:
				kw()
			case ddl && w.types[u] && (w.funcs[u].Name == "" || prevIdent):
				typ()
			case w.funcs[u].Name != "":
				t.cls = wcFunction
			case w.types[u]:
				typ()
			case w.keywords[u]:
				kw()
			default:
				t.cls = wcFunction
			}
		case !known:
			ident()
		case u == "IF" && (nu == "NOT" || nu == "EXISTS"):
			kw()
		case u == "CONFLICT" && pu == "ON", u == "REPLACE" && pu == "OR":
			kw()
		case u == "INTERVAL" && next != nil && (next.k == kString || next.k == kNumber):
			kw()
		case w.types[u] && next != nil && next.k == kString && !tableIntro[pu]:
			typ()
		case phraseMatch(u, nu):
			kw()
		case tableIntro[pu] || pu == "AS":
			ident()
		case prev == nil:
			kw()
		case first == "SET" && i == 1 && !isOp(next) && !isP(next, ".") && nu != "TO":
			kw() // SET NAMES、SET GLOBAL、SET SESSION TRANSACTION
		case isP(prev, "(") && owner == "EXTRACT":
			kw()
		case isP(prev, ",") || isP(prev, "(") || isOp(prev):
			ident()
		case exprStart[pu]:
			ident()
		case prev.k == kQIdent || (prev.k == kWord && prev.cls == wcIdent):
			if ddl {
				if w.types[u] {
					typ()
				} else {
					kw()
				}
			} else {
				ident()
			}
		default:
			if w.types[u] && !w.keywords[u] {
				typ()
			} else {
				kw()
			}
		}
	}
}

func phraseMatch(u, nu string) bool {
	if nu == "" {
		return false
	}
	for _, x := range phraseNext[u] {
		if x == nu {
			return true
		}
	}
	return false
}

// caseOut 按选项给出词的输出文本。
func (t *ftok) caseOut(o FormatOptions) string {
	if t.k == kWord && t.rec {
		return o.recase(t.txt)
	}
	return t.txt
}

func hasPrefixFold(s, p string) bool { return len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) }
