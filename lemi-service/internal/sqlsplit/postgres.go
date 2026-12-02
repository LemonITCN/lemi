package sqlsplit

// PostgreSQL 方言（docs/drivers/postgres.md §7），与 psql 的切分规则（psqlscan.l）一致：
//   - 单引号字符串只认双写（standard_conforming_strings=on，反斜杠是普通字符）；E'…' 转义字符串另外认 \'。
//     U&'…'、B'…'、X'…'、N'…' 按普通字符串（前缀单独成词，后面的引号照常扫描）。
//   - 双引号标识符（双写）；美元引号 $tag$ … $tag$（tag 为空或标识符，不能以数字开头，$1 是参数；
//     前面紧挨标识符字符时 $ 属于该标识符，例如 a$b$）。
//   - -- 到行尾（不要求后面跟空白）；/* */ 可以嵌套；:: 不是注释。
//   - 括号里的分号不切断语句（psql 同样只在括号深度为 0 时切分，例如 CREATE RULE … DO ALSO (…; …)）。
//   - CREATE [OR REPLACE] FUNCTION|PROCEDURE 语句里括号外的 BEGIN … END（SQL 标准函数体 BEGIN ATOMIC，
//     其中的 CASE … END 也计数）内的分号不切断语句。
//   - psql 元命令：语句开头（前面只有空白与注释）的反斜杠到行尾是一条元命令，单独作为一条语句输出（文本以 \ 开头）。
//   - COPY … FROM stdin; 之后的数据由调用方用 ReadCopyData 原样读出（导入器用），Next 不处理。

import (
	"errors"
	"io"
)

// Postgres 是 PostgreSQL 方言。
const Postgres Dialect = "postgres"

// ErrCopyNotTerminated 表示 COPY 数据没有以单独一行 \. 结束（文件被截断）。
var ErrCopyNotTerminated = errors.New("COPY 数据没有结束标记（单独一行 \\.），文件可能被截断")

// pgState 是 PostgreSQL 切分在一条语句内的状态（与 psqlscan.l 的 paren_depth、begin_depth、identifiers 对应）。
type pgState struct {
	paren  int
	begin  int
	words  int
	idents [4]byte
}

func (p *pgState) reset() { *p = pgState{} }

// word 记录语句里的一个标识符（已转成小写），按 psql 的启发式跟踪 CREATE FUNCTION/PROCEDURE 的 BEGIN … END。
func (p *pgState) word(w string) {
	if p.words < len(p.idents) {
		switch w {
		case "create", "function", "procedure", "or", "replace":
			p.idents[p.words] = w[0]
		}
	}
	p.words++
	id := p.idents
	if id[0] == 'c' && (id[1] == 'f' || id[1] == 'p' || (id[1] == 'o' && id[2] == 'r' && (id[3] == 'f' || id[3] == 'p'))) && p.paren == 0 {
		switch w {
		case "begin":
			p.begin++
		case "case":
			if p.begin >= 1 {
				p.begin++
			}
		case "end":
			if p.begin > 0 {
				p.begin--
			}
		}
	}
}

func (s *Splitter) nextPG() (Statement, error) {
	for {
		if !s.ensure(1) {
			if s.err != nil {
				return Statement{}, s.err
			}
			if s.stmtStart >= 0 {
				s.pg.reset()
				return s.emit(false), nil
			}
			return Statement{}, io.EOF
		}
		c := s.buf[s.pos]

		if c == 0xEF && s.base+int64(s.pos) == 0 && s.ensure(3) && s.buf[s.pos+1] == 0xBB && s.buf[s.pos+2] == 0xBF {
			s.pos += 3
			continue
		}
		if isSpace(c) {
			if c == '\n' {
				s.line++
			}
			s.pos++
			continue
		}
		if c == ';' && s.pg.paren == 0 && s.pg.begin == 0 {
			s.pos++
			s.pg.reset()
			if s.stmtStart >= 0 {
				return s.emit(true), nil
			}
			continue
		}
		if c == '-' {
			if n, ok := s.at(1); ok && n == '-' {
				s.skipLine()
				continue
			}
		}
		if c == '/' {
			if n, ok := s.at(1); ok && n == '*' {
				s.skipNestedComment()
				continue
			}
		}
		if c == '\\' && s.stmtStart < 0 {
			s.mark(s.pos, s.line)
			s.scanMetaCommand()
			s.pg.reset()
			return s.emit(true), nil
		}

		s.mark(s.pos, s.line)
		switch {
		case c == '\'':
			s.scanQuoted('\'', false)
		case c == '"':
			s.scanQuoted('"', false)
		case c == '$':
			s.scanDollar()
		case c == '(':
			s.pg.paren++
			s.pos++
		case c == ')':
			if s.pg.paren > 0 {
				s.pg.paren--
			}
			s.pos++
		case c >= '0' && c <= '9':
			s.scanPGNumber()
		case isIdent(c):
			if s.scanPGWord() {
				// E'…'：紧跟的引号是转义字符串
				s.scanQuoted('\'', true)
			}
		default:
			s.pos++
		}
		s.sig()
	}
}

// skipNestedComment 跳过可嵌套的 /* … */（未闭合则到末尾）。
func (s *Splitter) skipNestedComment() {
	s.pos += 2
	depth := 1
	for {
		if s.pos >= len(s.buf) && !s.ensure(1) {
			return
		}
		c := s.buf[s.pos]
		switch {
		case c == '\n':
			s.line++
			s.pos++
		case c == '*':
			if n, ok := s.at(1); ok && n == '/' {
				s.pos += 2
				depth--
				if depth == 0 {
					return
				}
				continue
			}
			s.pos++
		case c == '/':
			if n, ok := s.at(1); ok && n == '*' {
				s.pos += 2
				depth++
				continue
			}
			s.pos++
		default:
			s.pos++
		}
	}
}

// scanMetaCommand 扫描 psql 元命令到行尾（不含换行），去掉行尾空白。
func (s *Splitter) scanMetaCommand() {
	for {
		if s.pos >= len(s.buf) && !s.ensure(1) {
			return
		}
		c := s.buf[s.pos]
		if c == '\n' {
			return
		}
		s.pos++
		if !isSpace(c) {
			s.sig()
		}
	}
}

// scanPGNumber 扫描以数字开头的记号（数字、小数、指数，以及紧跟的标识符字符，例如 1e5、0x1F）。不参与关键字跟踪。
func (s *Splitter) scanPGNumber() {
	for {
		if s.pos >= len(s.buf) && !s.ensure(1) {
			return
		}
		c := s.buf[s.pos]
		if !isIdent(c) && c != '.' {
			return
		}
		s.pos++
	}
}

// scanPGWord 扫描一个标识符或关键字（含其中的 $ 与数字），交给关键字跟踪。
// 返回 true 表示这个词是单独的 E/e 且后面紧跟单引号（转义字符串前缀）。
func (s *Splitter) scanPGWord() bool {
	var w [10]byte
	n := 0
	for {
		if s.pos >= len(s.buf) && !s.ensure(1) {
			break
		}
		c := s.buf[s.pos]
		if !isIdent(c) {
			break
		}
		if n < len(w) {
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			w[n] = c
		}
		n++
		s.pos++
	}
	if n <= len(w) {
		s.pg.word(string(w[:n]))
	} else {
		s.pg.word("")
	}
	if n == 1 && w[0] == 'e' {
		if q, ok := s.at(0); ok && q == '\'' {
			return true
		}
	}
	return false
}

func isDollarTagStart(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c >= 0x80
}

func isDollarTagCont(c byte) bool {
	return isDollarTagStart(c) || c >= '0' && c <= '9'
}

// scanDollar 处理以 $ 开头的记号：美元引号字符串、位置参数 $1，或者单独的 $。
func (s *Splitter) scanDollar() {
	n, ok := s.at(1)
	if !ok {
		s.pos++
		return
	}
	if n >= '0' && n <= '9' {
		// 位置参数
		s.pos++
		for {
			c, ok := s.at(0)
			if !ok || c < '0' || c > '9' {
				return
			}
			s.pos++
		}
	}
	// 找结束的 $，确定 tag
	tagLen := 0
	if n != '$' {
		if !isDollarTagStart(n) {
			s.pos++
			return
		}
		i := 1
		for {
			c, ok := s.at(i)
			if !ok {
				s.pos++
				return
			}
			if c == '$' {
				break
			}
			if !isDollarTagCont(c) {
				s.pos++
				return
			}
			i++
		}
		tagLen = i - 1
	}
	delimLen := tagLen + 2
	tag := make([]byte, delimLen)
	copy(tag, s.buf[s.pos:s.pos+delimLen])
	s.pos += delimLen
	// 扫到相同的结束标记（未闭合则到末尾）
	for {
		if s.pos >= len(s.buf) && !s.ensure(1) {
			return
		}
		c := s.buf[s.pos]
		if c == '\n' {
			s.line++
			s.pos++
			continue
		}
		if c != '$' {
			s.pos++
			continue
		}
		if s.ensure(delimLen) && string(s.buf[s.pos:s.pos+delimLen]) == string(tag) {
			s.pos += delimLen
			return
		}
		s.pos++
	}
}

// ReadCopyData 在 Next 返回一条 `COPY … FROM stdin` 语句之后调用：跳过该语句分号所在行的剩余部分，
// 把之后的数据行原样写进 w，直到单独一行 `\.`（这一行被消费、不写出）。返回写出的数据行数。
// 读到末尾仍没有结束标记返回 ErrCopyNotTerminated。只用于 PostgreSQL 方言。
func (s *Splitter) ReadCopyData(w io.Writer) (int64, error) {
	if s.err != nil {
		return 0, s.err
	}
	// 分号之后到行尾只能是空白
	for {
		if !s.ensure(1) {
			if s.err != nil {
				return 0, s.err
			}
			return 0, ErrCopyNotTerminated
		}
		c := s.buf[s.pos]
		s.pos++
		if c == '\n' {
			s.line++
			break
		}
		if !isSpace(c) {
			return 0, errors.New("COPY … FROM stdin 语句的分号之后同一行不能再有内容")
		}
	}
	var rows int64
	for {
		// 行首：判断是不是结束标记 \.
		if !s.ensure(1) {
			if s.err != nil {
				return rows, s.err
			}
			return rows, ErrCopyNotTerminated
		}
		if s.buf[s.pos] == '\\' {
			if n, ok := s.at(1); ok && n == '.' {
				// \. 之后只能是行尾（\n、\r\n）或文件末尾
				n2, ok2 := s.at(2)
				switch {
				case !ok2:
					s.pos += 2
					return rows, nil
				case n2 == '\n':
					s.pos += 3
					s.line++
					return rows, nil
				case n2 == '\r':
					if n3, ok3 := s.at(3); !ok3 || n3 == '\n' {
						s.pos += 3
						if ok3 {
							s.pos++
							s.line++
						}
						return rows, nil
					}
				}
			}
		}
		// 写出这一行（可能分多次写出）
		for {
			if s.pos >= len(s.buf) && !s.ensure(1) {
				if s.err != nil {
					return rows, s.err
				}
				return rows, ErrCopyNotTerminated
			}
			b := s.buf[s.pos:]
			i := 0
			for i < len(b) && b[i] != '\n' {
				i++
			}
			if i < len(b) {
				if _, err := w.Write(b[:i+1]); err != nil {
					return rows, err
				}
				s.pos += i + 1
				s.line++
				rows++
				break
			}
			if _, err := w.Write(b); err != nil {
				return rows, err
			}
			s.pos += len(b)
		}
	}
}
