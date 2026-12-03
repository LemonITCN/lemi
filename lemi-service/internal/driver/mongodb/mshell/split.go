// Package mshell 是 MongoDB 控制台的 shell 语法子集（docs/drivers/mongodb.md §5）：语句切分、解析、分类。
//
// 安全原则：这里不执行任何 JavaScript。解析器只认识字面量、少数构造器（ObjectId、ISODate、NumberLong…）、
// 正则与常量运算，把一条语句解析成「目标（库 / 集合）+ 方法链 + 参数」，由驱动翻译成数据库命令执行。
// 变量、函数、模板替换、全局对象一律报错。
package mshell

import "strings"

// Statement 是切出来的一条语句。Text 不含分隔符与首尾的注释空白，原文[Start:End] == Text（字节偏移）。
type Statement struct {
	Text       string
	StartLine  int
	Start      int
	End        int
	Terminated bool // 以 ; 结束
}

// Split 把一段 shell 文本切成语句（规则与前端 src/drivers/mongodb/split.ts 一致，共用 testdata/split_cases.json）：
//
//   - 顶层（不在括号、字符串、模板字符串、正则、注释里）的 ; 结束一条语句；
//   - 顶层换行结束一条语句，除非这一行最后一个有效字符是续行符号（. , ( [ { + - * / % = : ? & | ! < > ~ ^），
//     或下一个非空、非注释行以 . 开头（方法链换行）；
//   - // 与 /* */ 注释不单独成句；
//   - / 前一个有效记号是标识符、数字、字符串、) ] } 时是除号，否则是正则开始。
func Split(text string) []Statement {
	var out []Statement
	n := len(text)
	i := 0
	line := 1
	depth := 0
	start := -1 // 当前语句第一个有效字符的偏移
	startLine := 0
	lastEnd := -1      // 当前语句最后一个有效字符之后的偏移
	var last byte      // 最后一个有效字符（续行判断）
	prevValue := false // 前一个有效记号是否是「值」（决定 / 是除号还是正则）
	emit := func(terminated bool) {
		if start >= 0 && lastEnd > start {
			out = append(out, Statement{Text: text[start:lastEnd], StartLine: startLine, Start: start, End: lastEnd, Terminated: terminated})
		}
		start, lastEnd, last, depth, prevValue = -1, -1, 0, 0, false
	}
	mark := func(pos int) {
		if start < 0 {
			start, startLine = pos, line
		}
	}
	for i < n {
		c := text[i]
		switch {
		case c == '\n':
			line++
			i++
			if depth == 0 && start >= 0 && !continues(last) && !nextStartsWithDot(text, i) {
				emit(false)
			}
		case c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '/' && i+1 < n && text[i+1] == '/':
			for i < n && text[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && text[i+1] == '*':
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				line += strings.Count(text[i:], "\n")
				i = n
			} else {
				line += strings.Count(text[i:i+2+end+2], "\n")
				i += 2 + end + 2
			}
		case c == '\'' || c == '"' || c == '`':
			mark(i)
			j, nl := skipQuoted(text, i)
			line += nl
			i = j
			lastEnd, last, prevValue = i, c, true
		case c == '/' && !prevValue:
			mark(i)
			j, ok := skipRegex(text, i)
			if !ok {
				// 不是完整的正则（例如行尾）：当作普通字符
				i++
				lastEnd, last, prevValue = i, c, false
				continue
			}
			i = j
			lastEnd, last, prevValue = i, '/', true
		case c == ';' && depth == 0:
			i++
			emit(true)
		default:
			mark(i)
			switch c {
			case '(', '[', '{':
				depth++
				prevValue = false
			case ')', ']', '}':
				if depth > 0 {
					depth--
				}
				prevValue = true
			default:
				prevValue = isWordByte(c)
			}
			if isWordByte(c) {
				for i < n && isWordByte(text[i]) {
					i++
				}
				lastEnd, last = i, text[i-1]
				continue
			}
			i++
			lastEnd, last = i, c
		}
	}
	emit(false)
	return out
}

// continues 行尾的这个字符说明语句没完（运算符、逗号、开括号、点）。
func continues(c byte) bool {
	return c != 0 && strings.IndexByte(".,([{+-*/%=:?&|!<>~^", c) >= 0
}

// nextStartsWithDot 下一个非空、非注释的字符是不是 .（方法链换行）。i 在换行之后。
func nextStartsWithDot(text string, i int) bool {
	n := len(text)
	for i < n {
		c := text[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '\v':
			i++
		case c == '/' && i+1 < n && text[i+1] == '/':
			for i < n && text[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && text[i+1] == '*':
			end := strings.Index(text[i+2:], "*/")
			if end < 0 {
				return false
			}
			i += 2 + end + 2
		case c == '.':
			// .5 这样的数字不算方法链
			return !(i+1 < n && text[i+1] >= '0' && text[i+1] <= '9')
		case c == '?' && i+1 < n && text[i+1] == '.':
			return true
		default:
			return false
		}
	}
	return false
}

// isWordByte 标识符或数字的字节（含 $ 与 UTF-8 多字节字符）。
func isWordByte(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c >= 0x80
}

// skipQuoted 跳过以 text[i] 为引号的字符串（单、双引号不跨行未闭合时到行尾为止；模板字符串可以跨行）。返回结束位置与经过的换行数。
func skipQuoted(text string, i int) (int, int) {
	q := text[i]
	n := len(text)
	nl := 0
	i++
	for i < n {
		c := text[i]
		if c == '\\' && i+1 < n {
			if text[i+1] == '\n' {
				nl++
			}
			i += 2
			continue
		}
		if c == q {
			return i + 1, nl
		}
		if c == '\n' {
			if q != '`' {
				// 未闭合的普通字符串：到行尾为止（换行交给外层）
				return i, nl
			}
			nl++
		}
		i++
	}
	return n, nl
}

// skipRegex 跳过以 text[i] 为 / 的正则字面量（含字符组与标志），不跨行。不是完整正则时 ok=false。
func skipRegex(text string, i int) (int, bool) {
	n := len(text)
	j := i + 1
	if j >= n || text[j] == '\n' || text[j] == '*' || text[j] == '/' {
		return i, false
	}
	inClass := false
	for j < n {
		c := text[j]
		switch {
		case c == '\n':
			return i, false
		case c == '\\' && j+1 < n:
			if text[j+1] == '\n' {
				return i, false
			}
			j += 2
			continue
		case c == '[':
			inClass = true
		case c == ']':
			inClass = false
		case c == '/' && !inClass:
			j++
			for j < n && isWordByte(text[j]) && text[j] < 0x80 {
				j++
			}
			return j, true
		}
		j++
	}
	return i, false
}
