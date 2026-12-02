package lang

import "strings"

// dialect 是 SQL 方言。
type dialect int

const (
	dMySQL dialect = iota
	dSQLite
	dPostgres
)

// tkind 是 SQL 词法记号的种类。
type tkind uint8

const (
	kWS           tkind = iota
	kWord               // 标识符或关键字（还没区分）
	kQIdent             // 引号标识符
	kString             // 字符串（含 PG 美元引号、E''、N''）
	kNumber             // 数字（含 0x、x''、b'' 字面量）
	kLineComment        // -- 或 # 注释
	kBlockComment       // /* */ 注释
	kCondOpen           // MySQL 条件注释开头 /*!40101
	kCondClose          // 条件注释结尾 */
	kOp                 // 运算符
	kPunct              // ( ) , . [ ] { } :
	kDelim              // 语句分隔符（; 或 MySQL DELIMITER 改过的分隔符）
	kVar                // 变量与参数：@x @@x ? $1 :name
	kDirective          // MySQL DELIMITER 指令整行
	kError              // 不认识的字符
)

// stok 是 SQL 记号（字节偏移）。
type stok struct {
	k    tkind
	s, e int
}

func (t stok) sig() bool {
	switch t.k {
	case kWS, kLineComment, kBlockComment:
		return false
	}
	return true
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHexDigit(c byte) bool { return isDigit(c) || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }

func isLetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

// isIdentStart 判断标识符的首字节（>= 0x80 的多字节字符都算）。
func (d dialect) isIdentStart(c byte) bool {
	return isLetter(c) || c == '_' || c >= 0x80 || (d == dMySQL && c == '$')
}

func (d dialect) isIdentPart(c byte) bool {
	return isLetter(c) || isDigit(c) || c == '_' || c >= 0x80 || c == '$'
}

type sqlLexer struct {
	src       string
	d         dialect
	pos       int
	out       []stok
	delim     string
	inCond    bool
	stmtStart bool // 自上一个分隔符以来还没有有效记号（MySQL DELIMITER 指令只能出现在这里）
}

// lexSQL 把 SQL 文本切成记号（含空白与注释），规则与 internal/sqlsplit 一致：
// MySQL 认 DELIMITER 指令与条件注释，条件注释里的分号不算分隔符。
func lexSQL(src string, d dialect) []stok {
	l := &sqlLexer{src: src, d: d, delim: ";", stmtStart: true, out: make([]stok, 0, len(src)/3+4)}
	l.run()
	return l.out
}

func (l *sqlLexer) emit(k tkind, s int) {
	// MySQL 改过分隔符（例如 $$）时，与 internal/sqlsplit 一样在任何位置先认分隔符：
	// 词、数字、运算符、变量里出现分隔符就在那里截断（字符串、注释、引号标识符里不认）
	if l.d == dMySQL && l.delim != ";" && !l.inCond && l.pos-s > 1 && !strings.ContainsAny(l.src[s:l.pos], "'\"`") {
		// 带引号的部分（x'…'、@'…'）与 sqlsplit 一样不认分隔符
		switch k {
		case kWord, kNumber, kOp, kVar, kError:
			// 分隔符可能从记号中间开始、越过记号末尾（例如分隔符 $" 遇到 00$"0）
			for i := s + 1; i < l.pos; i++ {
				if strings.HasPrefix(l.src[i:], l.delim) {
					l.pos = i
					break
				}
			}
		}
	}
	l.out = append(l.out, stok{k: k, s: s, e: l.pos})
	switch k {
	case kWS, kLineComment, kBlockComment, kDirective:
	case kDelim:
		l.stmtStart = true
	default:
		l.stmtStart = false
	}
}

func (l *sqlLexer) at(i int) byte {
	if l.pos+i < len(l.src) {
		return l.src[l.pos+i]
	}
	return 0
}

func (l *sqlLexer) run() {
	src := l.src
	n := len(src)
	mysql := l.d == dMySQL
	for l.pos < n {
		c := src[l.pos]
		start := l.pos
		// 文件开头的 BOM 当空白
		if l.pos == 0 && strings.HasPrefix(src, "\xef\xbb\xbf") {
			l.pos += 3
			l.emit(kWS, start)
			continue
		}
		if isSpaceByte(c) {
			for l.pos < n && isSpaceByte(src[l.pos]) {
				l.pos++
			}
			l.emit(kWS, start)
			continue
		}
		if l.inCond {
			if c == '*' && l.at(1) == '/' {
				l.pos += 2
				l.inCond = false
				l.emit(kCondClose, start)
				continue
			}
		} else if mysql {
			if strings.HasPrefix(src[l.pos:], l.delim) {
				l.pos += len(l.delim)
				l.emit(kDelim, start)
				continue
			}
			if l.stmtStart && (c == 'd' || c == 'D') && l.directive() {
				l.emit(kDirective, start)
				continue
			}
		}
		if c == ';' {
			l.pos++
			if mysql {
				l.emit(kPunct, start) // 条件注释里的分号，或分隔符改过之后的分号
			} else {
				l.emit(kDelim, start)
			}
			continue
		}
		// 注释
		if c == '#' && mysql {
			l.skipLine()
			l.emit(kLineComment, start)
			continue
		}
		if c == '-' && l.at(1) == '-' {
			n2 := l.at(2)
			if !mysql || l.pos+2 >= n || n2 <= ' ' || n2 == 0x7f {
				l.skipLine()
				l.emit(kLineComment, start)
				continue
			}
		}
		if c == '/' && l.at(1) == '*' {
			if mysql && !l.inCond && (l.at(2) == '!' || (l.at(2) == 'M' && l.at(3) == '!')) {
				if l.at(2) == '!' {
					l.pos += 3
				} else {
					l.pos += 4
				}
				for l.pos < n && isDigit(src[l.pos]) {
					l.pos++
				}
				l.inCond = true
				l.emit(kCondOpen, start)
				continue
			}
			l.skipBlock()
			l.emit(kBlockComment, start)
			continue
		}
		// 带前缀的字面量：N'' X'' B'' E'' U&'' U&""
		if isLetter(c) && l.prefixed() {
			continue
		}
		switch {
		case c == '\'':
			l.scanQuoted('\'', mysql)
			l.emit(kString, start)
		case c == '"':
			if mysql {
				l.scanQuoted('"', true)
				l.emit(kString, start)
			} else {
				l.scanQuoted('"', false)
				l.emit(kQIdent, start)
			}
		case c == '`':
			if l.d == dPostgres {
				l.pos++
				l.emit(kError, start)
			} else {
				l.scanQuoted('`', false)
				l.emit(kQIdent, start)
			}
		case c == '[' && l.d == dSQLite:
			l.pos++
			for l.pos < n && src[l.pos] != ']' {
				l.pos++
			}
			if l.pos < n {
				l.pos++
			}
			l.emit(kQIdent, start)
		case isDigit(c) || (c == '.' && isDigit(l.at(1))):
			l.scanNumber()
		case c == '$':
			l.dollar()
		case c == '@':
			l.at_()
		case c == '?':
			if l.d == dPostgres {
				l.scanOp()
			} else {
				l.pos++
				for l.pos < n && isDigit(src[l.pos]) {
					l.pos++
				}
				l.emit(kVar, start)
			}
		case c == ':':
			if l.at(1) == ':' {
				l.pos += 2
				l.emit(kOp, start)
			} else if l.at(1) == '=' {
				l.pos += 2
				l.emit(kOp, start)
			} else if l.d != dMySQL && l.d.isIdentStart(l.at(1)) {
				l.pos++
				for l.pos < n && l.d.isIdentPart(src[l.pos]) {
					l.pos++
				}
				l.emit(kVar, start)
			} else {
				l.pos++
				l.emit(kPunct, start)
			}
		case c == '(' || c == ')' || c == ',' || c == '.' || c == '[' || c == ']' || c == '{' || c == '}':
			l.pos++
			l.emit(kPunct, start)
		case l.d.isIdentStart(c):
			for l.pos < n && l.d.isIdentPart(src[l.pos]) && !l.atDelim(l.pos) {
				l.pos++
			}
			l.emit(kWord, start)
		case strings.IndexByte("+-*/<>=~!&|^%#`?", c) >= 0:
			l.scanOp()
		default:
			// 不认识的字符（按完整的 UTF-8 字符跳过）
			l.pos++
			for l.pos < n && src[l.pos]&0xC0 == 0x80 {
				l.pos++
			}
			l.emit(kError, start)
		}
	}
}

// directive 识别 MySQL 的 DELIMITER 指令（规则同 internal/sqlsplit），是指令时把 pos 移到行尾并改分隔符。
func (l *sqlLexer) directive() bool {
	const kw = "delimiter"
	src := l.src
	if len(src)-l.pos < len(kw)+1 || !strings.EqualFold(src[l.pos:l.pos+len(kw)], kw) {
		return false
	}
	if sep := src[l.pos+len(kw)]; sep != ' ' && sep != '\t' {
		return false
	}
	end := len(kw)
	for end < 4096 && l.pos+end < len(src) && src[l.pos+end] != '\n' && src[l.pos+end] != '\r' {
		end++
	}
	rest := strings.TrimLeft(src[l.pos+len(kw):l.pos+end], " \t")
	arg := ""
	if rest != "" {
		if q := rest[0]; q == '\'' || q == '"' || q == '`' {
			if j := strings.IndexByte(rest[1:], q); j >= 0 {
				arg = rest[1 : 1+j]
			}
		} else {
			j := strings.IndexAny(rest, " \t")
			if j < 0 {
				j = len(rest)
			}
			arg = rest[:j]
		}
	}
	if arg == "" || strings.ContainsRune(arg, '\\') {
		return false
	}
	l.delim = arg
	l.pos += end
	return true
}

func (l *sqlLexer) skipLine() {
	for l.pos < len(l.src) && l.src[l.pos] != '\n' {
		l.pos++
	}
}

func (l *sqlLexer) skipBlock() {
	src := l.src
	l.pos += 2
	depth := 1
	for l.pos < len(src) {
		if src[l.pos] == '*' && l.pos+1 < len(src) && src[l.pos+1] == '/' {
			l.pos += 2
			depth--
			if depth == 0 || l.d != dPostgres {
				return
			}
			continue
		}
		if l.d == dPostgres && src[l.pos] == '/' && l.pos+1 < len(src) && src[l.pos+1] == '*' {
			depth++
			l.pos += 2
			continue
		}
		l.pos++
	}
}

// scanQuoted 扫描引号内容（含两端引号），引号双写为转义，backslash 为真时反斜杠转义下一个字符。未闭合则到末尾。
func (l *sqlLexer) scanQuoted(q byte, backslash bool) {
	src := l.src
	l.pos++
	for l.pos < len(src) {
		c := src[l.pos]
		if backslash && c == '\\' {
			l.pos += 2
			continue
		}
		if c == q {
			l.pos++
			if l.pos < len(src) && src[l.pos] == q {
				l.pos++
				continue
			}
			return
		}
		l.pos++
	}
	if l.pos > len(src) {
		l.pos = len(src)
	}
}

// prefixed 识别带前缀的字面量，识别到时已经输出记号。
func (l *sqlLexer) prefixed() bool {
	src := l.src
	start := l.pos
	c := src[l.pos] | 0x20
	n1 := l.at(1)
	switch {
	case (c == 'n') && n1 == '\'':
		l.pos++
		l.scanQuoted('\'', l.d == dMySQL)
		l.emit(kString, start)
		return true
	case (c == 'x' || c == 'b') && n1 == '\'':
		l.pos++
		l.scanQuoted('\'', false)
		l.emit(kNumber, start)
		return true
	case c == 'e' && n1 == '\'' && l.d == dPostgres:
		l.pos++
		l.scanQuoted('\'', true)
		l.emit(kString, start)
		return true
	case c == 'u' && n1 == '&' && l.d == dPostgres && (l.at(2) == '\'' || l.at(2) == '"'):
		q := l.at(2)
		l.pos += 2
		l.scanQuoted(q, false)
		if q == '\'' {
			l.emit(kString, start)
		} else {
			l.emit(kQIdent, start)
		}
		return true
	}
	return false
}

func (l *sqlLexer) scanNumber() {
	src := l.src
	n := len(src)
	start := l.pos
	if src[l.pos] == '0' && l.pos+1 < n {
		switch src[l.pos+1] | 0x20 {
		case 'x':
			if l.pos+2 < n && isHexDigit(src[l.pos+2]) {
				l.pos += 2
				for l.pos < n && (isHexDigit(src[l.pos]) || src[l.pos] == '_') {
					l.pos++
				}
				l.numberTail(start)
				return
			}
		case 'b', 'o':
			if l.pos+2 < n && isDigit(src[l.pos+2]) && (src[l.pos+1]|0x20 == 'b' || l.d == dPostgres) {
				l.pos += 2
				for l.pos < n && (isDigit(src[l.pos]) || src[l.pos] == '_') {
					l.pos++
				}
				l.numberTail(start)
				return
			}
		}
	}
	digits := func() {
		for l.pos < n && (isDigit(src[l.pos]) || (src[l.pos] == '_' && l.d == dPostgres && l.pos+1 < n && isDigit(src[l.pos+1]))) {
			l.pos++
		}
	}
	digits()
	if l.pos < n && src[l.pos] == '.' && !(l.pos+1 < n && src[l.pos+1] == '.') {
		l.pos++
		digits()
	}
	if l.pos < n && (src[l.pos]|0x20) == 'e' {
		j := l.pos + 1
		if j < n && (src[j] == '+' || src[j] == '-') {
			j++
		}
		if j < n && isDigit(src[j]) {
			l.pos = j
			digits()
		}
	}
	l.numberTail(start)
}

// numberTail 处理数字后紧跟标识符字符的情况：MySQL 里 1abc 是标识符，其他方言只取数字部分。
func (l *sqlLexer) numberTail(start int) {
	if l.d == dMySQL && l.pos < len(l.src) && l.d.isIdentPart(l.src[l.pos]) && !l.atDelim(l.pos) &&
		!strings.ContainsRune(l.src[start:l.pos], '.') {
		for l.pos < len(l.src) && l.d.isIdentPart(l.src[l.pos]) && !l.atDelim(l.pos) {
			l.pos++
		}
		l.emit(kWord, start)
		return
	}
	l.emit(kNumber, start)
}

// atDelim 判断 i 处是不是 MySQL 改过的分隔符开头（与 internal/sqlsplit 一样，在任何位置都先认分隔符）。
func (l *sqlLexer) atDelim(i int) bool {
	return l.d == dMySQL && l.delim != ";" && !l.inCond && strings.HasPrefix(l.src[i:], l.delim)
}

// dollar 处理 $：PG 的 $1 参数与 $tag$…$tag$ 美元引号、SQLite 的 $name 参数；MySQL 里 $ 可以出现在标识符里。
func (l *sqlLexer) dollar() {
	src := l.src
	n := len(src)
	start := l.pos
	switch l.d {
	case dPostgres:
		if isDigit(l.at(1)) {
			l.pos++
			for l.pos < n && isDigit(src[l.pos]) {
				l.pos++
			}
			l.emit(kVar, start)
			return
		}
		j := l.pos + 1
		for j < n && (isLetter(src[j]) || isDigit(src[j]) || src[j] == '_' || src[j] >= 0x80) {
			j++
		}
		if j < n && src[j] == '$' && (j == l.pos+1 || !isDigit(src[l.pos+1])) {
			tag := src[l.pos : j+1]
			k := strings.Index(src[j+1:], tag)
			if k < 0 {
				l.pos = n
			} else {
				l.pos = j + 1 + k + len(tag)
			}
			l.emit(kString, start)
			return
		}
		l.pos++
		l.emit(kError, start)
	case dSQLite:
		l.pos++
		for l.pos < n && (l.d.isIdentPart(src[l.pos]) || src[l.pos] == ':') {
			l.pos++
		}
		l.emit(kVar, start)
	default:
		for l.pos < n && l.d.isIdentPart(src[l.pos]) {
			l.pos++
		}
		l.emit(kWord, start)
	}
}

// at_ 处理 @：MySQL 的 @变量、@@系统变量、@'带引号'；SQLite 的 @name；PG 里 @ 是运算符。
func (l *sqlLexer) at_() {
	src := l.src
	n := len(src)
	start := l.pos
	switch l.d {
	case dMySQL:
		l.pos++
		if l.pos < n && src[l.pos] == '@' {
			l.pos++
			for l.pos < n && (l.d.isIdentPart(src[l.pos]) || src[l.pos] == '.') {
				l.pos++
			}
			l.emit(kVar, start)
			return
		}
		if l.pos < n && (src[l.pos] == '\'' || src[l.pos] == '"' || src[l.pos] == '`') {
			l.scanQuoted(src[l.pos], src[l.pos] != '`')
			l.emit(kVar, start)
			return
		}
		for l.pos < n && (l.d.isIdentPart(src[l.pos]) || src[l.pos] == '.') {
			l.pos++
		}
		if l.pos == start+1 {
			l.emit(kOp, start)
			return
		}
		l.emit(kVar, start)
	case dSQLite:
		l.pos++
		for l.pos < n && l.d.isIdentPart(src[l.pos]) {
			l.pos++
		}
		l.emit(kVar, start)
	default:
		l.scanOp()
	}
}

var mysqlOps = []string{"<=>", "->>", "<=", ">=", "<>", "!=", "<<", ">>", "&&", "||", "->", "+", "-", "*", "/", "%", "=", "<", ">", "!", "~", "&", "|", "^"}
var sqliteOps = []string{"->>", "||", "<<", ">>", "<=", ">=", "==", "!=", "<>", "->", "+", "-", "*", "/", "%", "=", "<", ">", "&", "|", "~"}

const pgOpChars = "+-*/<>=~!@#%^&|`?"

func (l *sqlLexer) scanOp() {
	src := l.src
	start := l.pos
	switch l.d {
	case dPostgres:
		// PG 运算符最长 63 个字符
		j := l.pos
		for j < len(src) && j-l.pos < 63 && strings.IndexByte(pgOpChars, src[j]) >= 0 {
			if j > l.pos && (strings.HasPrefix(src[j:], "--") || strings.HasPrefix(src[j:], "/*")) {
				break
			}
			j++
		}
		op := src[l.pos:j]
		// 多字符运算符不能以 + - 结尾，除非含有 ~ ! @ # % ^ & | ` ?
		if !strings.ContainsAny(op, "~!@#%^&|`?") {
			for len(op) > 1 && (op[len(op)-1] == '+' || op[len(op)-1] == '-') {
				op = op[:len(op)-1]
			}
		}
		if op == "" {
			op = src[l.pos : l.pos+1]
		}
		l.pos += len(op)
		l.emit(kOp, start)
		return
	}
	ops := mysqlOps
	if l.d == dSQLite {
		ops = sqliteOps
	}
	for _, op := range ops {
		if strings.HasPrefix(src[l.pos:], op) {
			l.pos += len(op)
			l.emit(kOp, start)
			return
		}
	}
	l.pos++
	l.emit(kError, start)
}

// sigIndex 返回有效记号（非空白、非注释）的下标列表。
func sigIndex(toks []stok) []int {
	out := make([]int, 0, len(toks)/2+1)
	for i, t := range toks {
		if t.sig() {
			out = append(out, i)
		}
	}
	return out
}

// upperWord 返回记号文本的大写形式（只对 ASCII）。
func upperWord(s string) string { return strings.ToUpper(s) }
