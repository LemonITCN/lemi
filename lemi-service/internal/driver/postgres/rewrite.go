package postgres

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// scanPlaceholders 按 PostgreSQL 词法扫描语句，返回语句外层（不在字符串、美元引号、引号标识符、注释里）的
// `?` 位置，以及是否出现了 `$n` 参数。
func scanPlaceholders(q string) (marks []int, dollar bool) {
	n := len(q)
	for i := 0; i < n; {
		c := q[i]
		switch {
		case c == '-' && i+1 < n && q[i+1] == '-':
			for i < n && q[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && q[i+1] == '*':
			depth := 1
			i += 2
			for i < n && depth > 0 {
				switch {
				case q[i] == '*' && i+1 < n && q[i+1] == '/':
					depth--
					i += 2
				case q[i] == '/' && i+1 < n && q[i+1] == '*':
					depth++
					i += 2
				default:
					i++
				}
			}
		case c == '\'' || c == '"':
			esc := c == '\'' && i > 0 && (q[i-1] == 'E' || q[i-1] == 'e') && (i < 2 || !identByte(q[i-2]))
			i = skipQuoted(q, i, c, esc)
		case c == '$':
			j := i + 1
			if j < n && q[j] >= '0' && q[j] <= '9' {
				dollar = true
				for j < n && q[j] >= '0' && q[j] <= '9' {
					j++
				}
				i = j
				continue
			}
			if i > 0 && identByte(q[i-1]) {
				i++
				continue
			}
			k := j
			for k < n && identByte(q[k]) && q[k] != '$' && !(k == j && q[k] >= '0' && q[k] <= '9') {
				k++
			}
			if k < n && q[k] == '$' {
				tag := q[i : k+1]
				if end := strings.Index(q[k+1:], tag); end >= 0 {
					i = k + 1 + end + len(tag)
				} else {
					i = n
				}
				continue
			}
			i++
		case c == '?':
			marks = append(marks, i)
			i++
		case identByte(c):
			for i < n && identByte(q[i]) {
				i++
			}
		default:
			i++
		}
	}
	return
}

func identByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// skipQuoted 跳过以 q[i] 开头的引号内容，返回结束引号之后的位置。
func skipQuoted(q string, i int, quote byte, backslash bool) int {
	n := len(q)
	i++
	for i < n {
		c := q[i]
		if backslash && c == '\\' {
			i += 2
			continue
		}
		if c == quote {
			if i+1 < n && q[i+1] == quote {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

const isndf = "IS NOT DISTINCT FROM"

var dmlTargetRe = regexp.MustCompile(`(?is)^\s*(?:UPDATE|DELETE\s+FROM)\s+("(?:[^"]|"")*"\s*\.\s*"(?:[^"]|"")*")`)

// dmlTarget UPDATE / DELETE 语句的目标表（主干生成的 "模式"."表" 写法），找不到返回空。
func dmlTarget(q string) string {
	if m := dmlTargetRe.FindStringSubmatch(q); m != nil {
		return strings.Join(strings.Fields(m[1]), "")
	}
	return ""
}

// trailingQuotedIdent s 末尾的双引号标识符（含引号），没有返回空。
func trailingQuotedIdent(s string) string {
	if !strings.HasSuffix(s, `"`) {
		return ""
	}
	i := len(s) - 2
	for i >= 0 {
		if s[i] == '"' {
			if i > 0 && s[i-1] == '"' {
				i -= 2
				continue
			}
			return s[i:]
		}
		i--
	}
	return ""
}

// rewritePlaceholders 把主干生成的 `?` 占位符改写成 `$1…$n`。只在有参数、语句里没有 `$n`、
// 外层 `?` 的个数与参数个数相同时改写，否则原样返回（交给服务器报错）。
// `列 IS NOT DISTINCT FROM ?`：参数非空改成 `列 = $n`，为空改成 `列 IS NULL`（并去掉这个参数），语义相同但能用索引；
// textCmp 认定该列没有相等运算符（xml、json 等）时改成 `列::text = $n::text`。
func rewritePlaceholders(q string, args []any, textCmp func(col string) bool) (string, []any) {
	if len(args) == 0 {
		return q, args
	}
	marks, dollar := scanPlaceholders(q)
	if dollar || len(marks) != len(args) {
		return q, args
	}
	var b strings.Builder
	b.Grow(len(q) + len(marks)*3)
	out := make([]any, 0, len(args))
	last := 0
	for k, pos := range marks {
		head := q[last:pos]
		trimmed := strings.TrimRight(head, " \t\r\n")
		if len(trimmed) >= len(isndf) && strings.EqualFold(trimmed[len(trimmed)-len(isndf):], isndf) &&
			(len(trimmed) == len(isndf) || !identByte(trimmed[len(trimmed)-len(isndf)-1])) {
			base := trimmed[:len(trimmed)-len(isndf)]
			if args[k] == nil {
				b.WriteString(base)
				b.WriteString("IS NULL")
			} else {
				out = append(out, args[k])
				col := trailingQuotedIdent(strings.TrimRight(base, " \t\r\n"))
				if col != "" && textCmp != nil && textCmp(col) {
					b.WriteString(strings.TrimRight(base, " \t\r\n"))
					b.WriteString("::text = $" + strconv.Itoa(len(out)) + "::text")
				} else {
					b.WriteString(base)
					b.WriteString("= $" + strconv.Itoa(len(out)))
				}
			}
		} else {
			b.WriteString(head)
			out = append(out, args[k])
			b.WriteString("$" + strconv.Itoa(len(out)))
		}
		last = pos + 1
	}
	b.WriteString(q[last:])
	return b.String(), out
}

var emptyInsertRe = regexp.MustCompile(`(?is)^\s*INSERT\s+INTO\s+((?:"(?:[^"]|"")*"\s*\.\s*)?"(?:[^"]|"")*")\s*\(\s*\)\s*VALUES\s*\(\s*\)\s*$`)

// rewriteEmptyInsert 主干在新行没有任何值时生成 `INSERT INTO 表 () VALUES ()`（MySQL 写法），改成 PostgreSQL 的 DEFAULT VALUES。
func rewriteEmptyInsert(q string) string {
	if m := emptyInsertRe.FindStringSubmatch(q); m != nil {
		return "INSERT INTO " + m[1] + " DEFAULT VALUES"
	}
	return q
}

// interpolate 把 $n 参数换成字面量（参数超过协议上限时用）。字符串一律单引号、双写单引号
// （连接固定 standard_conforming_strings=on），二进制写成 '\x..'，由服务器按列类型解析。
func interpolate(q string, args []any) (string, error) {
	lits := make([]string, len(args))
	for i, a := range args {
		s, err := literal(a)
		if err != nil {
			return "", fmt.Errorf("第 %d 个参数：%w", i+1, err)
		}
		lits[i] = s
	}
	var b strings.Builder
	n := len(q)
	for i := 0; i < n; {
		c := q[i]
		switch {
		case c == '-' && i+1 < n && q[i+1] == '-':
			j := i
			for j < n && q[j] != '\n' {
				j++
			}
			b.WriteString(q[i:j])
			i = j
		case c == '\'' || c == '"':
			esc := c == '\'' && i > 0 && (q[i-1] == 'E' || q[i-1] == 'e') && (i < 2 || !identByte(q[i-2]))
			j := skipQuoted(q, i, c, esc)
			b.WriteString(q[i:j])
			i = j
		case c == '$' && i+1 < n && q[i+1] >= '0' && q[i+1] <= '9' && (i == 0 || !identByte(q[i-1])):
			j := i + 1
			for j < n && q[j] >= '0' && q[j] <= '9' {
				j++
			}
			k, _ := strconv.Atoi(q[i+1 : j])
			if k < 1 || k > len(lits) {
				return "", fmt.Errorf("参数 $%d 超出范围", k)
			}
			b.WriteString(lits[k-1])
			i = j
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String(), nil
}

// literal 参数的 SQL 字面量。
func literal(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "NULL", nil
	case string:
		if strings.IndexByte(x, 0) >= 0 {
			return "", errors.New("文本里不能有 \\0 字符")
		}
		return QuoteString(x), nil
	case []byte:
		return "'\\x" + hex.EncodeToString(x) + "'", nil
	case bool:
		if x {
			return "true", nil
		}
		return "false", nil
	case int:
		return strconv.Itoa(x), nil
	case int32:
		return strconv.FormatInt(int64(x), 10), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case uint64:
		return strconv.FormatUint(x, 10), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return "'" + strconv.FormatFloat(x, 'g', -1, 64) + "'", nil
		}
		return strconv.FormatFloat(x, 'g', -1, 64), nil
	case float32:
		return strconv.FormatFloat(float64(x), 'g', -1, 32), nil
	case time.Time:
		return "'" + x.Format("2006-01-02 15:04:05.999999999Z07:00") + "'", nil
	}
	return "", fmt.Errorf("不支持的参数类型 %T", v)
}
