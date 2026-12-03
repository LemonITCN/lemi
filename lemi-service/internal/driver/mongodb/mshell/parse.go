package mshell

import (
	"encoding/base64"
	"encoding/hex"
	"math"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// StmtKind 是语句的种类。
type StmtKind int

const (
	StmtCall      StmtKind = iota // db.… / rs.… / sh.… / session.… 方法调用
	StmtUse                       // use <库>
	StmtShow                      // show <什么>
	StmtTx                        // BEGIN / COMMIT / ROLLBACK
	StmtCurrentDB                 // db（当前库名）
)

// Stmt 是解析出来的一条语句。
type Stmt struct {
	Kind StmtKind
	// Arg：use 的库名；show 的对象（dbs、collections、users、roles、profile）；事务的 BEGIN、COMMIT、ROLLBACK。
	Arg string
	// Root：db | rs | sh | session（StmtCall）。
	Root string
	// DB 由 getSiblingDB / getDB 指定的库（HasDB 为真时有效，否则是会话的当前库）。
	DB    string
	HasDB bool
	// Coll 集合名（HasColl 为真时是集合方法，否则是库方法）。
	Coll    string
	HasColl bool
	// Calls 方法链：第一个是集合或库的方法，后面是游标修饰。
	Calls []Call
}

// Call 是方法链上的一个调用。参数是解析得到的值（用 ToBSON 转成 BSON）。
type Call struct {
	Name string
	Args []any
	Pos  int
}

// Method 第一个方法名（没有时为空）。
func (s *Stmt) Method() string {
	if len(s.Calls) == 0 {
		return ""
	}
	return s.Calls[0].Name
}

// 事务关键字（大写、空白规范化后）。
var txWords = map[string]string{
	"BEGIN": "BEGIN", "BEGIN TRANSACTION": "BEGIN", "START TRANSACTION": "BEGIN",
	"COMMIT": "COMMIT", "COMMIT TRANSACTION": "COMMIT",
	"ROLLBACK": "ROLLBACK", "ROLLBACK TRANSACTION": "ROLLBACK", "ABORT": "ROLLBACK", "ABORT TRANSACTION": "ROLLBACK",
}

// 不支持的 shell 命令。
var unsupportedWords = map[string]bool{"it": true, "exit": true, "quit": true, "help": true, "cls": true, "load": true, "print": true, "printjson": true,
	"var": true, "let": true, "const": true, "function": true, "async": true, "class": true, "for": true, "while": true, "if": true, "return": true,
	"await": true, "import": true, "require": true, "eval": true, "this": true, "globalThis": true, "process": true, "Mongo": true, "connect": true}

// Parse 解析一条语句（不含分隔符）。不执行任何代码。
func Parse(text string) (*Stmt, error) {
	src := strings.TrimSpace(text)
	src = strings.TrimSpace(strings.TrimSuffix(src, ";"))
	if src == "" {
		return nil, synErr(-1, "语句为空")
	}
	word, rest := firstWord(src)
	switch word {
	case "use":
		name := strings.TrimSpace(rest)
		if len(name) >= 2 && (name[0] == '"' || name[0] == '\'') && name[len(name)-1] == name[0] {
			name = name[1 : len(name)-1]
		}
		if name == "" {
			return nil, synErr(-1, "use 后面要写库名")
		}
		if err := ValidDBName(name); err != nil {
			return nil, err
		}
		return &Stmt{Kind: StmtUse, Arg: name}, nil
	case "show":
		what := strings.ToLower(strings.TrimSpace(rest))
		switch what {
		case "dbs", "databases":
			return &Stmt{Kind: StmtShow, Arg: "dbs"}, nil
		case "collections", "tables":
			return &Stmt{Kind: StmtShow, Arg: "collections"}, nil
		case "users", "roles", "profile":
			return &Stmt{Kind: StmtShow, Arg: what}, nil
		}
		return nil, synErr(-1, "不支持 show %s（支持 dbs、collections、users、roles、profile）", strings.TrimSpace(rest))
	}
	if tx, ok := txWords[strings.Join(strings.Fields(strings.ToUpper(src)), " ")]; ok {
		return &Stmt{Kind: StmtTx, Arg: tx}, nil
	}
	if unsupportedWords[word] {
		return nil, synErr(0, "不支持 %s（Lemi 的 mongo 控制台只执行 db、rs、sh 开头的命令，不执行 JavaScript）", word)
	}
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks, src: src}
	return p.statement()
}

// firstWord 第一个标识符与其余部分。
func firstWord(s string) (string, string) {
	end := 0
	for end < len(s) && (isWordByte(s[end]) && s[end] != '$') {
		end++
	}
	return s[:end], s[end:]
}

type parser struct {
	toks  []token
	i     int
	src   string
	depth int
}

func (p *parser) peek() token { return p.toks[p.i] }
func (p *parser) peekAt(k int) token {
	if p.i+k < len(p.toks) {
		return p.toks[p.i+k]
	}
	return p.toks[len(p.toks)-1]
}
func (p *parser) next() token {
	t := p.toks[p.i]
	if p.i < len(p.toks)-1 {
		p.i++
	}
	return t
}
func (p *parser) isPunct(s string) bool { t := p.peek(); return t.kind == tkPunct && t.text == s }
func (p *parser) expect(s string) error {
	t := p.peek()
	if t.kind != tkPunct || t.text != s {
		return p.unexpected(t, "这里应该是「"+s+"」")
	}
	p.next()
	return nil
}

func (p *parser) unexpected(t token, hint string) error {
	switch t.kind {
	case tkEOF:
		return synErr(t.pos, "语句不完整：%s", hint)
	case tkPunct:
		switch t.text {
		case "=>":
			return synErr(t.pos, "不支持函数（Lemi 的 mongo 控制台不执行 JavaScript）")
		case "=", "+=", "-=", "*=", "/=", "%=", "**=", "++", "--":
			return synErr(t.pos, "不支持赋值")
		case "...":
			return synErr(t.pos, "不支持展开语法 ...")
		case "==", "===", "!=", "!==", "<", ">", "<=", ">=", "&&", "||", "??", "!", "&", "|", "^", "~", "**", "?":
			return synErr(t.pos, "不支持运算符 %s", t.text)
		}
		return synErr(t.pos, "多余的「%s」：%s", t.text, hint)
	}
	return synErr(t.pos, "多余的内容：%s", hint)
}

type segKind int

const (
	segProp segKind = iota
	segIndex
	segCall
)

type seg struct {
	kind segKind
	name string
	args []any
	pos  int
}

// statement 解析 db / rs / sh / session 开头的方法链。
func (p *parser) statement() (*Stmt, error) {
	t := p.next()
	if t.kind != tkIdent {
		return nil, synErr(t.pos, "语句要以 db、rs 或 sh 开头（Lemi 的 mongo 控制台不执行 JavaScript）")
	}
	root := t.text
	switch root {
	case "db", "rs", "sh", "session":
	default:
		if unsupportedWords[root] {
			return nil, synErr(t.pos, "不支持 %s（Lemi 的 mongo 控制台不执行 JavaScript）", root)
		}
		return nil, synErr(t.pos, "不支持的标识符 %s：语句要以 db、rs 或 sh 开头（Lemi 的 mongo 控制台不执行 JavaScript）", root)
	}
	var segs []seg
	for p.peek().kind != tkEOF {
		switch {
		case p.isPunct(".") || p.isPunct("?."):
			p.next()
			n := p.next()
			if n.kind != tkIdent {
				return nil, p.unexpected(n, "点号后面应该是名称")
			}
			segs = append(segs, seg{kind: segProp, name: n.text, pos: n.pos})
		case p.isPunct("["):
			open := p.next()
			v, err := p.expr()
			if err != nil {
				return nil, err
			}
			s, ok := v.(string)
			if !ok {
				return nil, synErr(open.pos, "方括号里应该是集合名字符串")
			}
			if err := p.expect("]"); err != nil {
				return nil, err
			}
			segs = append(segs, seg{kind: segIndex, name: s, pos: open.pos})
		case p.isPunct("("):
			open := p.next()
			args, err := p.args(")")
			if err != nil {
				return nil, err
			}
			segs = append(segs, seg{kind: segCall, args: args, pos: open.pos})
		default:
			return nil, p.unexpected(p.peek(), "只支持 . 名称、[\"集合\"] 与 (参数)")
		}
	}
	st := &Stmt{Kind: StmtCall, Root: root}
	if root == "db" && len(segs) == 0 {
		return &Stmt{Kind: StmtCurrentDB}, nil
	}
	i := 0
	if root == "db" {
	target:
		for i < len(segs) {
			s := segs[i]
			nextCall := i+1 < len(segs) && segs[i+1].kind == segCall
			switch {
			case s.kind == segCall:
				return nil, synErr(s.pos, "这里不能调用")
			case !st.HasColl && s.kind == segProp && nextCall:
				switch s.name {
				case "getSiblingDB", "getDB":
					name, err := stringArg(segs[i+1], s.name)
					if err != nil {
						return nil, err
					}
					if err := ValidDBName(name); err != nil {
						return nil, err
					}
					st.DB, st.HasDB = name, true
					i += 2
					continue
				case "getMongo":
					if len(segs[i+1].args) != 0 {
						return nil, synErr(s.pos, "getMongo() 不接受参数")
					}
					i += 2
					continue
				case "getCollection":
					name, err := stringArg(segs[i+1], s.name)
					if err != nil {
						return nil, err
					}
					if err := ValidCollName(name); err != nil {
						return nil, err
					}
					st.Coll, st.HasColl = name, true
					i += 2
					continue
				}
				break target // 库方法
			case s.kind == segProp && nextCall:
				break target // 集合方法
			case !st.HasColl:
				st.Coll, st.HasColl = s.name, true
				i++
			default:
				st.Coll += "." + s.name
				i++
			}
		}
		if st.HasColl {
			if err := ValidCollName(st.Coll); err != nil {
				return nil, err
			}
		}
	}
	for i < len(segs) {
		s := segs[i]
		if s.kind != segProp || i+1 >= len(segs) || segs[i+1].kind != segCall {
			if s.kind == segProp {
				return nil, synErr(s.pos, "%s 后面要接 (…)：只支持方法调用", s.name)
			}
			return nil, synErr(s.pos, "只支持方法调用")
		}
		st.Calls = append(st.Calls, Call{Name: s.name, Args: segs[i+1].args, Pos: s.pos})
		i += 2
	}
	if len(st.Calls) == 0 {
		if st.HasColl {
			return nil, synErr(-1, "%s 后面要接方法，例如 db.%s.find()", st.Coll, st.Coll)
		}
		return nil, synErr(-1, "语句不完整：要调用一个方法")
	}
	return st, nil
}

func stringArg(s seg, fn string) (string, error) {
	if len(s.args) != 1 {
		return "", synErr(s.pos, "%s 需要一个字符串参数", fn)
	}
	v, ok := s.args[0].(string)
	if !ok {
		return "", synErr(s.pos, "%s 需要一个字符串参数", fn)
	}
	return v, nil
}

// args 解析逗号分隔的参数直到 close（允许末尾逗号）。
func (p *parser) args(close string) ([]any, error) {
	var out []any
	for !p.isPunct(close) {
		if p.peek().kind == tkEOF {
			return nil, synErr(p.peek().pos, "语句不完整：缺少「%s」", close)
		}
		if p.isPunct(",") {
			return nil, synErr(p.peek().pos, "多余的逗号")
		}
		v, err := p.expr()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		if p.isPunct(",") {
			p.next()
			continue
		}
		if !p.isPunct(close) {
			return nil, p.unexpected(p.peek(), "参数之间要用逗号分隔")
		}
	}
	p.next()
	return out, nil
}

// arrowAhead 当前的 ( 配对的 ) 后面是不是 =>（箭头函数）。
func (p *parser) arrowAhead() bool {
	depth := 0
	for k := p.i; k < len(p.toks); k++ {
		t := p.toks[k]
		if t.kind != tkPunct {
			continue
		}
		switch t.text {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return k+1 < len(p.toks) && p.toks[k+1].kind == tkPunct && p.toks[k+1].text == "=>"
			}
		}
	}
	return false
}

func (p *parser) enter(pos int) error {
	p.depth++
	if p.depth > maxDepth {
		return synErr(pos, "嵌套层数太多")
	}
	return nil
}

func (p *parser) leave() { p.depth-- }

// expr := additive
func (p *parser) expr() (any, error) {
	if err := p.enter(p.peek().pos); err != nil {
		return nil, err
	}
	defer p.leave()
	left, err := p.term()
	if err != nil {
		return nil, err
	}
	for p.isPunct("+") || p.isPunct("-") {
		op := p.next()
		right, err := p.term()
		if err != nil {
			return nil, err
		}
		if left, err = arith(op, left, right); err != nil {
			return nil, err
		}
	}
	return left, nil
}

func (p *parser) term() (any, error) {
	left, err := p.unary()
	if err != nil {
		return nil, err
	}
	for p.isPunct("*") || p.isPunct("/") || p.isPunct("%") {
		op := p.next()
		right, err := p.unary()
		if err != nil {
			return nil, err
		}
		if left, err = arith(op, left, right); err != nil {
			return nil, err
		}
	}
	return left, nil
}

func (p *parser) unary() (any, error) {
	if p.isPunct("-") || p.isPunct("+") {
		op := p.next()
		if err := p.enter(op.pos); err != nil {
			return nil, err
		}
		defer p.leave()
		v, err := p.unary()
		if err != nil {
			return nil, err
		}
		n, ok := v.(num)
		if !ok {
			return nil, synErr(op.pos, "%s 只能用在数字前面", op.text)
		}
		if op.text == "-" {
			return -n, nil
		}
		return n, nil
	}
	return p.primary()
}

// arith 常量运算：数字之间的 + - * / %，字符串（与数字）之间的 +。
func arith(op token, a, b any) (any, error) {
	an, aok := a.(num)
	bn, bok := b.(num)
	if aok && bok {
		x, y := float64(an), float64(bn)
		switch op.text {
		case "+":
			return num(x + y), nil
		case "-":
			return num(x - y), nil
		case "*":
			return num(x * y), nil
		case "/":
			return num(x / y), nil
		case "%":
			return num(math.Mod(x, y)), nil
		}
	}
	if op.text == "+" {
		as, aStr := a.(string)
		bs, bStr := b.(string)
		switch {
		case aStr && bStr:
			return as + bs, nil
		case aStr && bok:
			return as + JSNumberString(float64(bn)), nil
		case aok && bStr:
			return JSNumberString(float64(an)) + bs, nil
		}
	}
	return nil, synErr(op.pos, "只支持数字之间的运算与字符串拼接")
}

// JSNumberString 与 JavaScript 的 String(number) 相同的数字文本。
func JSNumberString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	abs := math.Abs(f)
	if abs >= 1e21 || abs < 1e-6 {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		// Go 写成 1e-07，JavaScript 写成 1e-7
		if i := strings.IndexAny(s, "e"); i >= 0 {
			mant, exp := s[:i], s[i+1:]
			sign := exp[0]
			digits := strings.TrimLeft(exp[1:], "0")
			if digits == "" {
				digits = "0"
			}
			return mant + "e" + string(sign) + digits
		}
		return s
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func (p *parser) primary() (any, error) {
	t := p.peek()
	switch t.kind {
	case tkNumber:
		p.next()
		f, err := parseNumber(t.text)
		if err != nil {
			return nil, synErr(t.pos, "数字格式不正确：%s", t.text)
		}
		return num(f), nil
	case tkBigInt:
		p.next()
		n, err := parseBigInt(t.text)
		if err != nil {
			return nil, synErr(t.pos, "整数超出 64 位范围：%sn", t.text)
		}
		return n, nil
	case tkString:
		p.next()
		return t.text, nil
	case tkRegex:
		p.next()
		return regexValue(t)
	case tkPunct:
		switch t.text {
		case "{":
			return p.object()
		case "[":
			return p.array()
		case "(":
			if p.arrowAhead() {
				return nil, synErr(t.pos, "不支持函数（Lemi 的 mongo 控制台不执行 JavaScript）")
			}
			p.next()
			v, err := p.expr()
			if err != nil {
				return nil, err
			}
			if err := p.expect(")"); err != nil {
				return nil, err
			}
			return v, nil
		}
		return nil, p.unexpected(t, "这里应该是一个值")
	case tkIdent:
		return p.identValue()
	}
	return nil, p.unexpected(t, "这里应该是一个值")
}

func parseNumber(s string) (float64, error) {
	s = strings.ReplaceAll(s, "_", "")
	ls := strings.ToLower(s)
	switch {
	case strings.HasPrefix(ls, "0x"):
		u, err := strconv.ParseUint(s[2:], 16, 64)
		return float64(u), err
	case strings.HasPrefix(ls, "0o"):
		u, err := strconv.ParseUint(s[2:], 8, 64)
		return float64(u), err
	case strings.HasPrefix(ls, "0b"):
		u, err := strconv.ParseUint(s[2:], 2, 64)
		return float64(u), err
	}
	if len(s) > 1 && s[0] == '0' && s[1] >= '0' && s[1] <= '9' && !strings.ContainsAny(s, ".eE") {
		return 0, strconv.ErrSyntax // 旧式八进制 010 容易误解，不支持
	}
	return strconv.ParseFloat(s, 64)
}

func parseBigInt(s string) (int64, error) {
	s = strings.ReplaceAll(s, "_", "")
	ls := strings.ToLower(s)
	switch {
	case strings.HasPrefix(ls, "0x"):
		return strconv.ParseInt(s[2:], 16, 64)
	case strings.HasPrefix(ls, "0o"):
		return strconv.ParseInt(s[2:], 8, 64)
	case strings.HasPrefix(ls, "0b"):
		return strconv.ParseInt(s[2:], 2, 64)
	}
	return strconv.ParseInt(s, 10, 64)
}

// regexValue 正则字面量 → bson.Regex。JavaScript 的 g、y、d 标志在 MongoDB 里没有意义，拒绝以免误解。
func regexValue(t token) (any, error) {
	return makeRegex(t.pos, t.text, t.flags)
}

func makeRegex(pos int, pattern, flags string) (any, error) {
	var opts []byte
	for _, f := range flags {
		switch f {
		case 'i', 'm', 's', 'u', 'x', 'l':
			if !strings.ContainsRune(string(opts), f) {
				opts = append(opts, byte(f))
			}
		default:
			return nil, synErr(pos, "正则标志 %c 在 MongoDB 里不支持（可用 i、m、s、u、x）", f)
		}
	}
	// BSON 要求选项按字母顺序
	o := []byte(opts)
	for i := 1; i < len(o); i++ {
		for j := i; j > 0 && o[j] < o[j-1]; j-- {
			o[j], o[j-1] = o[j-1], o[j]
		}
	}
	return bson.Regex{Pattern: pattern, Options: string(o)}, nil
}

func (p *parser) object() (any, error) {
	open := p.next()
	if err := p.enter(open.pos); err != nil {
		return nil, err
	}
	defer p.leave()
	o := &Object{}
	for !p.isPunct("}") {
		t := p.next()
		var key string
		switch t.kind {
		case tkIdent:
			key = t.text
		case tkString:
			key = t.text
		case tkNumber:
			f, err := parseNumber(t.text)
			if err != nil {
				return nil, synErr(t.pos, "键的数字格式不正确")
			}
			key = JSNumberString(f)
		case tkPunct:
			switch t.text {
			case "[":
				return nil, synErr(t.pos, "不支持计算出来的键 [ … ]")
			case "...":
				return nil, synErr(t.pos, "不支持展开语法 ...")
			}
			return nil, p.unexpected(t, "这里应该是键")
		default:
			return nil, p.unexpected(t, "这里应该是键")
		}
		if !p.isPunct(":") {
			if p.isPunct("(") {
				return nil, synErr(p.peek().pos, "不支持对象里的方法（Lemi 的 mongo 控制台不执行 JavaScript）")
			}
			if p.isPunct(",") || p.isPunct("}") {
				return nil, synErr(t.pos, "不支持对象简写 {%s}：请写成 {%s: 值}", key, key)
			}
			return nil, p.unexpected(p.peek(), "键后面应该是冒号")
		}
		p.next()
		v, err := p.expr()
		if err != nil {
			return nil, err
		}
		dup := false
		for i, k := range o.Keys {
			if k == key {
				o.Vals[i] = v // 与 JavaScript 一样：后写的值覆盖，位置不变
				dup = true
				break
			}
		}
		if !dup {
			o.Keys = append(o.Keys, key)
			o.Vals = append(o.Vals, v)
		}
		if p.isPunct(",") {
			p.next()
			continue
		}
		if !p.isPunct("}") {
			return nil, p.unexpected(p.peek(), "属性之间要用逗号分隔")
		}
	}
	p.next()
	return o, nil
}

func (p *parser) array() (any, error) {
	open := p.next()
	if err := p.enter(open.pos); err != nil {
		return nil, err
	}
	defer p.leave()
	a := &Array{Elems: []any{}}
	for !p.isPunct("]") {
		if p.isPunct(",") {
			return nil, synErr(p.peek().pos, "数组里不能有空位")
		}
		if p.peek().kind == tkEOF {
			return nil, synErr(p.peek().pos, "语句不完整：缺少「]」")
		}
		v, err := p.expr()
		if err != nil {
			return nil, err
		}
		a.Elems = append(a.Elems, v)
		if p.isPunct(",") {
			p.next()
			continue
		}
		if !p.isPunct("]") {
			return nil, p.unexpected(p.peek(), "元素之间要用逗号分隔")
		}
	}
	p.next()
	return a, nil
}

// identValue 标识符开头的值：常量、构造器（可带 new）、Date.now() 等。
func (p *parser) identValue() (any, error) {
	t := p.next()
	isNew := false
	if t.text == "new" {
		isNew = true
		t = p.next()
		if t.kind != tkIdent {
			return nil, p.unexpected(t, "new 后面应该是构造器")
		}
	}
	name := t.text
	if name == "function" || name == "async" || name == "class" || p.isPunct("=>") {
		return nil, synErr(t.pos, "不支持函数（Lemi 的 mongo 控制台不执行 JavaScript）")
	}
	if !isNew {
		switch name {
		case "true":
			return true, nil
		case "false":
			return false, nil
		case "null":
			return nil, nil
		case "undefined":
			return undefinedVal{}, nil
		case "NaN":
			return num(math.NaN()), nil
		case "Infinity":
			return num(math.Inf(1)), nil
		}
	}
	// 静态方法：Date.now()、ObjectId.createFromHexString(…)、Binary.createFromBase64(…) 等
	if p.isPunct(".") {
		p.next()
		m := p.next()
		if m.kind != tkIdent {
			return nil, p.unexpected(m, "点号后面应该是名称")
		}
		if !p.isPunct("(") {
			return nil, synErr(m.pos, "不支持 %s.%s", name, m.text)
		}
		p.next()
		args, err := p.args(")")
		if err != nil {
			return nil, err
		}
		return staticCall(t.pos, name+"."+m.text, args)
	}
	if !p.isPunct("(") {
		switch name {
		case "MinKey":
			return bson.MinKey{}, nil
		case "MaxKey":
			return bson.MaxKey{}, nil
		}
		if unsupportedWords[name] {
			return nil, synErr(t.pos, "不支持 %s（Lemi 的 mongo 控制台不执行 JavaScript）", name)
		}
		return nil, synErr(t.pos, "不支持变量 %s（Lemi 的 mongo 控制台不执行 JavaScript，请直接写值）", name)
	}
	p.next()
	args, err := p.args(")")
	if err != nil {
		return nil, err
	}
	return construct(t.pos, name, isNew, args)
}

func argNum(pos int, fn string, v any) (float64, error) {
	switch x := v.(type) {
	case num:
		return float64(x), nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, synErr(pos, "%s 的参数不是数字：%q", fn, x)
		}
		return f, nil
	}
	return 0, synErr(pos, "%s 的参数应该是数字", fn)
}

func wantArgs(pos int, fn string, args []any, min, max int) error {
	if len(args) < min || len(args) > max {
		if min == max {
			return synErr(pos, "%s 需要 %d 个参数", fn, min)
		}
		return synErr(pos, "%s 需要 %d 到 %d 个参数", fn, min, max)
	}
	return nil
}

// construct 构造器：ObjectId、ISODate、Date、NumberLong…（docs/drivers/mongodb.md §5.1）。
func construct(pos int, name string, isNew bool, args []any) (any, error) {
	switch name {
	case "ObjectId", "ObjectID":
		if err := wantArgs(pos, name, args, 0, 1); err != nil {
			return nil, err
		}
		if len(args) == 0 {
			return bson.NewObjectID(), nil
		}
		s, ok := args[0].(string)
		if !ok {
			return nil, synErr(pos, "ObjectId 的参数应该是 24 位十六进制字符串")
		}
		id, err := bson.ObjectIDFromHex(s)
		if err != nil {
			return nil, synErr(pos, "ObjectId 必须是 24 位十六进制：%q", s)
		}
		return id, nil
	case "ISODate":
		if err := wantArgs(pos, name, args, 0, 1); err != nil {
			return nil, err
		}
		if len(args) == 0 {
			return bson.NewDateTimeFromTime(time.Now()), nil
		}
		return dateArg(pos, args[0])
	case "Date":
		if !isNew {
			// 与 JavaScript 一样：不带 new 的 Date() 是当前时间的字符串
			return time.Now().UTC().Format("Mon Jan 02 2006 15:04:05 GMT+0000 (Coordinated Universal Time)"), nil
		}
		switch len(args) {
		case 0:
			return bson.NewDateTimeFromTime(time.Now()), nil
		case 1:
			return dateArg(pos, args[0])
		}
		if len(args) > 7 {
			return nil, synErr(pos, "Date 最多 7 个参数")
		}
		parts := make([]int, 7)
		parts[2] = 1
		for i, a := range args {
			f, err := argNum(pos, "Date", a)
			if err != nil {
				return nil, err
			}
			parts[i] = int(f)
		}
		tm := time.Date(parts[0], time.Month(parts[1]+1), parts[2], parts[3], parts[4], parts[5], parts[6]*int(time.Millisecond), time.UTC)
		return bson.NewDateTimeFromTime(tm), nil
	case "NumberInt", "Int32":
		if err := wantArgs(pos, name, args, 0, 1); err != nil {
			return nil, err
		}
		if len(args) == 0 {
			return int32(0), nil
		}
		f, err := argNum(pos, name, args[0])
		if err != nil {
			return nil, err
		}
		if f != math.Trunc(f) || f < math.MinInt32 || f > math.MaxInt32 {
			return nil, synErr(pos, "%s 的值超出 32 位整数范围或不是整数", name)
		}
		return int32(f), nil
	case "NumberLong", "Long":
		if err := wantArgs(pos, name, args, 0, 1); err != nil {
			return nil, err
		}
		if len(args) == 0 {
			return int64(0), nil
		}
		switch x := args[0].(type) {
		case string:
			n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
			if err != nil {
				return nil, synErr(pos, "%s 的值不正确：%q", name, x)
			}
			return n, nil
		case num:
			f := float64(x)
			if f != math.Trunc(f) || math.Abs(f) >= 1<<53 {
				return nil, synErr(pos, "%s 的数字参数超出精确范围，请写成字符串，例如 NumberLong(\"9007199254740993\")", name)
			}
			return int64(f), nil
		case int64:
			return x, nil
		}
		return nil, synErr(pos, "%s 的参数应该是数字或字符串", name)
	case "NumberDecimal", "Decimal128":
		if err := wantArgs(pos, name, args, 0, 1); err != nil {
			return nil, err
		}
		s := "0"
		if len(args) == 1 {
			switch x := args[0].(type) {
			case string:
				s = x
			case num:
				s = JSNumberString(float64(x))
			default:
				return nil, synErr(pos, "%s 的参数应该是字符串", name)
			}
		}
		d, err := bson.ParseDecimal128(strings.TrimSpace(s))
		if err != nil {
			return nil, synErr(pos, "%s 的值不正确：%q", name, s)
		}
		return d, nil
	case "Double", "NumberDouble":
		if err := wantArgs(pos, name, args, 1, 1); err != nil {
			return nil, err
		}
		if s, ok := args[0].(string); ok {
			f, err := ParseDouble(s)
			if err != nil {
				return nil, synErr(pos, "%s", err.Error())
			}
			return explicitDouble(f), nil
		}
		f, err := argNum(pos, name, args[0])
		if err != nil {
			return nil, err
		}
		return explicitDouble(f), nil
	case "Timestamp":
		if len(args) == 1 {
			if o, ok := args[0].(*Object); ok {
				tv, _ := o.Get("t")
				iv, _ := o.Get("i")
				args = []any{tv, iv}
			}
		}
		if err := wantArgs(pos, name, args, 0, 2); err != nil {
			return nil, err
		}
		var ti [2]uint32
		for i, a := range args {
			f, err := argNum(pos, name, a)
			if err != nil {
				return nil, err
			}
			if f < 0 || f > math.MaxUint32 || f != math.Trunc(f) {
				return nil, synErr(pos, "Timestamp 的参数应该是 0 到 4294967295 的整数")
			}
			ti[i] = uint32(f)
		}
		return bson.Timestamp{T: ti[0], I: ti[1]}, nil
	case "BinData":
		if err := wantArgs(pos, name, args, 2, 2); err != nil {
			return nil, err
		}
		st, err := argNum(pos, name, args[0])
		if err != nil {
			return nil, err
		}
		s, ok := args[1].(string)
		if !ok || st < 0 || st > 255 || st != math.Trunc(st) {
			return nil, synErr(pos, "BinData(子类型, base64) 的参数不正确")
		}
		raw, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, synErr(pos, "BinData 的 base64 不正确")
		}
		return bson.Binary{Subtype: byte(st), Data: raw}, nil
	case "HexData":
		if err := wantArgs(pos, name, args, 2, 2); err != nil {
			return nil, err
		}
		st, err := argNum(pos, name, args[0])
		if err != nil {
			return nil, err
		}
		s, ok := args[1].(string)
		if !ok || st < 0 || st > 255 || st != math.Trunc(st) {
			return nil, synErr(pos, "HexData(子类型, 十六进制) 的参数不正确")
		}
		raw, err := hex.DecodeString(s)
		if err != nil {
			return nil, synErr(pos, "HexData 的十六进制不正确")
		}
		return bson.Binary{Subtype: byte(st), Data: raw}, nil
	case "MD5":
		if err := wantArgs(pos, name, args, 1, 1); err != nil {
			return nil, err
		}
		s, ok := args[0].(string)
		raw, err := hex.DecodeString(s)
		if !ok || err != nil || len(raw) != 16 {
			return nil, synErr(pos, "MD5 需要 32 位十六进制")
		}
		return bson.Binary{Subtype: bson.TypeBinaryMD5, Data: raw}, nil
	case "UUID":
		if err := wantArgs(pos, name, args, 0, 1); err != nil {
			return nil, err
		}
		if len(args) == 0 {
			return NewUUID(), nil
		}
		s, ok := args[0].(string)
		if !ok {
			return nil, synErr(pos, "UUID 的参数应该是字符串")
		}
		b, err := ParseUUID(s)
		if err != nil {
			return nil, synErr(pos, "%s", err.Error())
		}
		return b, nil
	case "MinKey":
		return bson.MinKey{}, wantArgs(pos, name, args, 0, 0)
	case "MaxKey":
		return bson.MaxKey{}, wantArgs(pos, name, args, 0, 0)
	case "RegExp":
		if err := wantArgs(pos, name, args, 1, 2); err != nil {
			return nil, err
		}
		pat, ok := args[0].(string)
		if !ok {
			if r, isRe := args[0].(bson.Regex); isRe {
				pat = r.Pattern
			} else {
				return nil, synErr(pos, "RegExp 的参数应该是字符串")
			}
		}
		flags := ""
		if len(args) == 2 {
			if flags, ok = args[1].(string); !ok {
				return nil, synErr(pos, "RegExp 的标志应该是字符串")
			}
		}
		return makeRegex(pos, pat, flags)
	case "Code":
		if err := wantArgs(pos, name, args, 1, 2); err != nil {
			return nil, err
		}
		s, ok := args[0].(string)
		if !ok {
			return nil, synErr(pos, "Code 的参数应该是字符串（Lemi 不执行代码，只把它作为数据保存）")
		}
		if len(args) == 2 {
			scope, err := ToBSON(args[1])
			if err != nil {
				return nil, err
			}
			sd, ok := scope.(bson.D)
			if !ok {
				return nil, synErr(pos, "Code 的作用域应该是对象")
			}
			return bson.CodeWithScope{Code: bson.JavaScript(s), Scope: sd}, nil
		}
		return bson.JavaScript(s), nil
	case "DBRef":
		if err := wantArgs(pos, name, args, 2, 3); err != nil {
			return nil, err
		}
		coll, ok := args[0].(string)
		if !ok {
			return nil, synErr(pos, "DBRef 的集合名应该是字符串")
		}
		o := &Object{Keys: []string{"$ref", "$id"}, Vals: []any{coll, args[1]}}
		if len(args) == 3 {
			dbn, ok := args[2].(string)
			if !ok {
				return nil, synErr(pos, "DBRef 的库名应该是字符串")
			}
			o.Keys = append(o.Keys, "$db")
			o.Vals = append(o.Vals, dbn)
		}
		return o, nil
	}
	if unsupportedWords[name] {
		return nil, synErr(pos, "不支持 %s（Lemi 的 mongo 控制台不执行 JavaScript）", name)
	}
	return nil, synErr(pos, "不支持的函数 %s（Lemi 的 mongo 控制台不执行 JavaScript）", name)
}

func dateArg(pos int, v any) (any, error) {
	switch x := v.(type) {
	case string:
		d, err := ParseDate(x)
		if err != nil {
			return nil, synErr(pos, "%s", err.Error())
		}
		return d, nil
	case num:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, synErr(pos, "日期不正确")
		}
		return bson.DateTime(int64(f)), nil
	case bson.DateTime:
		return x, nil
	}
	return nil, synErr(pos, "日期参数应该是字符串或毫秒数")
}

// staticCall 静态方法：Date.now()、ObjectId.createFromHexString、ObjectId.createFromTime、Binary.createFromBase64、
// Binary.createFromHexString、UUID.generate 等。
func staticCall(pos int, name string, args []any) (any, error) {
	switch name {
	case "Date.now":
		if err := wantArgs(pos, name, args, 0, 0); err != nil {
			return nil, err
		}
		return num(float64(time.Now().UnixMilli())), nil
	case "ObjectId.createFromHexString", "ObjectID.createFromHexString":
		return construct(pos, "ObjectId", true, args)
	case "ObjectId.createFromTime", "ObjectID.createFromTime":
		if err := wantArgs(pos, name, args, 1, 1); err != nil {
			return nil, err
		}
		f, err := argNum(pos, name, args[0])
		if err != nil {
			return nil, err
		}
		if f < 0 || f > math.MaxUint32 {
			return nil, synErr(pos, "%s 的秒数超出范围", name)
		}
		var id bson.ObjectID
		u := uint32(f)
		id[0], id[1], id[2], id[3] = byte(u>>24), byte(u>>16), byte(u>>8), byte(u)
		return id, nil
	case "Binary.createFromBase64", "Binary.createFromHexString":
		if err := wantArgs(pos, name, args, 1, 2); err != nil {
			return nil, err
		}
		st := num(0)
		if len(args) == 2 {
			n, ok := args[1].(num)
			if !ok {
				return nil, synErr(pos, "%s 的子类型应该是数字", name)
			}
			st = n
		}
		fn := "BinData"
		if strings.HasSuffix(name, "HexString") {
			fn = "HexData"
		}
		return construct(pos, fn, true, []any{st, args[0]})
	case "UUID.generate":
		return construct(pos, "UUID", true, nil)
	}
	return nil, synErr(pos, "不支持 %s（Lemi 的 mongo 控制台不执行 JavaScript）", name)
}

// ValidDBName 库名是否合法（MongoDB 的规则：不含 /\. "$*<>:|? 与空字符，不超过 63 字节）。
func ValidDBName(name string) error {
	if name == "" {
		return synErr(-1, "库名不能为空")
	}
	if len(name) > 63 {
		return synErr(-1, "库名太长（不超过 63 字节）")
	}
	if strings.ContainsAny(name, "/\\. \"$*<>:|?\x00") {
		return synErr(-1, "库名不能包含 /\\. \"$*<>:|? 与空格：%q", name)
	}
	return nil
}

// ValidCollName 集合名是否合法（不为空、不含 $ 与空字符；system. 开头的只能读）。
func ValidCollName(name string) error {
	if name == "" {
		return synErr(-1, "集合名不能为空")
	}
	if strings.ContainsAny(name, "$\x00") {
		return synErr(-1, "集合名不能包含 $ 与空字符：%q", name)
	}
	if len(name) > 255 {
		return synErr(-1, "集合名太长")
	}
	return nil
}

// ParseValue 解析单个值（表格页的过滤器、排序、投影，设计器里的 JSON）：shell 字面量写法，兼容严格 JSON 与 Extended JSON。
// 返回 BSON 值；空文本返回 nil。
func ParseValue(text string) (any, error) {
	src := strings.TrimSpace(text)
	if src == "" {
		return nil, nil
	}
	toks, err := lex(src)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks, src: src}
	v, err := p.expr()
	if err != nil {
		return nil, err
	}
	if t := p.peek(); t.kind != tkEOF {
		return nil, p.unexpected(t, "只能写一个值")
	}
	if why := ForbiddenIn(v); why != "" {
		return nil, synErr(-1, "不允许：%s", why)
	}
	return ToBSON(v)
}
