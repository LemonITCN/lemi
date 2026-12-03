package lang

import (
	"sort"
	"strings"
)

// Redis 命令行（docs/drivers/redis.md §6.1、§6.2，与服务端 internal/driver/redis/rsyntax、网页版 syntax.ts 同一规则，
// 共用用例 testdata/split_cases.json）：一行一条命令，空行跳过；命令开头的 # 到行尾是注释（redis-cli 不认注释，
// 这是 Lemi 控制台的约定，执行时跳过）；引号里的换行不切断命令（双引号里反斜杠转义下一个字节，单引号里只有 \' 是转义）；
// 引号外「反斜杠 + 换行」续行。参数按 redis-cli（sdssplitargs）的规则拆：引号可以从参数中间开始，
// 闭合引号后面必须是空白，引号没闭合或闭合引号后面不是空白时执行会报错。

type rarg struct {
	s, e  int
	quote byte // 参数里的第一个引号：0 / '"' / '\''
	open  bool // 引号没闭合
}

type redisStmt struct {
	s, e  int // 与服务端切分一致（去掉末尾空白）
	stop  int // 结束这条命令的换行（或文本末尾）：光标在 [s, stop] 里算这条命令
	args  []rarg
	conts []int // 续行的反斜杠位置
	bad   bool  // 按 redis-cli 规则解析会出错（引号没闭合、闭合引号后面不是空白），格式化时原样保留
}

type redisLine struct {
	cmts  []span
	stmts []redisStmt
}

func isRedisSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '\v'
}

// redisContinuation i 处是不是续行（反斜杠后紧跟换行或 \r\n，不越过 e），是时返回续行的长度。
func redisContinuation(src string, i, e int) int {
	if i < e && src[i] == '\\' {
		if i+1 < e && src[i+1] == '\n' {
			return 2
		}
		if i+2 < e && src[i+1] == '\r' && src[i+2] == '\n' {
			return 3
		}
	}
	return 0
}

// parseRedis 切出命令与注释：命令的范围是服务端 rsyntax.Split 的逐字节移植，参数见 redisArgs。
func parseRedis(src string) redisLine {
	var out redisLine
	n := len(src)
	i := 0
	for i < n {
		for i < n && isRedisSpace(src[i]) {
			i++
		}
		if i >= n {
			break
		}
		if src[i] == '#' {
			s := i
			for i < n && src[i] != '\n' {
				i++
			}
			e := i
			for e > s && isRedisSpace(src[e-1]) {
				e--
			}
			out.cmts = append(out.cmts, span{s, e})
			continue
		}
		start := i
		var quote byte
		for i < n {
			c := src[i]
			if quote == '"' {
				if c == '\\' && i+1 < n {
					i += 2
					continue
				}
				if c == '"' {
					quote = 0
				}
				i++
				continue
			}
			if quote == '\'' {
				if c == '\\' && i+1 < n && src[i+1] == '\'' {
					i += 2
					continue
				}
				if c == '\'' {
					quote = 0
				}
				i++
				continue
			}
			if c == '"' || c == '\'' {
				quote = c
				i++
				continue
			}
			if k := redisContinuation(src, i, n); k > 0 {
				i += k
				continue
			}
			if c == '\n' {
				break
			}
			i++
		}
		end := i
		for end > start && isRedisSpace(src[end-1]) {
			end--
		}
		st := redisStmt{s: start, e: end, stop: i}
		st.args, st.conts, st.bad = redisArgs(src, start, end)
		out.stmts = append(out.stmts, st)
	}
	return out
}

// redisArgs 按 redis-cli 的规则（服务端 rsyntax.Parse）拆 [s, e) 里的参数，记下每个参数的原文范围（含引号）。
// 出错时不中断：没闭合的引号一直到 e，闭合引号后面紧跟的字符并入同一个参数，bad 为真。
func redisArgs(src string, s, e int) (args []rarg, conts []int, bad bool) {
	i := s
	for {
		for i < e {
			if isRedisSpace(src[i]) {
				i++
				continue
			}
			if k := redisContinuation(src, i, e); k > 0 {
				conts = append(conts, i)
				i += k
				continue
			}
			break
		}
		if i >= e {
			return args, conts, bad
		}
		a := rarg{s: i}
		var q byte
		for i < e {
			c := src[i]
			if q == '"' {
				if c == '\\' && i+1 < e {
					i += 2
					continue
				}
				i++
				if c == '"' {
					q = 0
					if i < e && !isRedisSpace(src[i]) && redisContinuation(src, i, e) == 0 {
						bad = true
						continue
					}
					break
				}
				continue
			}
			if q == '\'' {
				if c == '\\' && i+1 < e && src[i+1] == '\'' {
					i += 2
					continue
				}
				i++
				if c == '\'' {
					q = 0
					if i < e && !isRedisSpace(src[i]) && redisContinuation(src, i, e) == 0 {
						bad = true
						continue
					}
					break
				}
				continue
			}
			if isRedisSpace(c) || redisContinuation(src, i, e) > 0 {
				break
			}
			if c == '"' || c == '\'' {
				q = c
				if a.quote == 0 {
					a.quote = c
				}
			}
			i++
		}
		if q != 0 {
			a.open, bad = true, true
		}
		a.e = i
		args = append(args, a)
	}
}

func redisSpans(src string) []span {
	p := parseRedis(src)
	out := make([]span, len(p.stmts))
	for i, s := range p.stmts {
		out[i] = span{s.s, s.e}
	}
	return out
}

// redisCommandOf 返回命令（两词命令合并）与命令占用的参数个数。
func redisCommandOf(src string, st redisStmt) (*redisCmd, int) {
	if len(st.args) == 0 {
		return nil, 0
	}
	tbl := redisTable()
	first := strings.ToUpper(argText(src, st.args[0]))
	if redisContainers[first] && len(st.args) > 1 {
		two := first + " " + strings.ToUpper(argText(src, st.args[1]))
		if c, ok := tbl[two]; ok {
			return c, 2
		}
	}
	if c, ok := tbl[first]; ok {
		return c, 1
	}
	return nil, 1
}

func argText(src string, a rarg) string { return src[a.s:a.e] }

func isRedisNumber(s string) bool {
	if s == "" {
		return false
	}
	l := strings.ToLower(s)
	if l == "inf" || l == "+inf" || l == "-inf" {
		return true
	}
	i := 0
	if s[0] == '-' || s[0] == '+' {
		i = 1
	}
	if i >= len(s) {
		return false
	}
	dot := false
	for ; i < len(s); i++ {
		c := s[i]
		if c == '.' && !dot {
			dot = true
			continue
		}
		if !isDigit(c) {
			return false
		}
	}
	return true
}

func redisHighlight(src string) []rtok {
	p := parseRedis(src)
	var out []rtok
	for _, c := range p.cmts {
		out = append(out, rtok{c.s, c.e, TComment})
	}
	for _, st := range p.stmts {
		cmd, n := redisCommandOf(src, st)
		for i, a := range st.args {
			s := argText(src, a)
			var typ string
			switch {
			case i == 0, i == 1 && n == 2:
				typ = TCommand
			case a.quote != 0:
				typ = TString
			case isRedisNumber(s):
				typ = TNumber
			case cmd != nil && cmd.options[strings.ToUpper(s)] && !cmd.isKeyArg(i, len(st.args)-1):
				typ = TKeyword
			default:
				typ = TIdent
			}
			out = append(out, rtok{a.s, a.e, typ})
		}
		for _, c := range st.conts {
			out = append(out, rtok{c, c + 1, TPunct})
		}
	}
	sortRtoks(out)
	return out
}

func sortRtoks(t []rtok) {
	sort.SliceStable(t, func(i, j int) bool { return t[i].s < t[j].s })
}

// formatRedis：每条命令排成一行、参数之间一个空格（续行合成一行；引号里的换行是值的一部分，原样），
// 命令名按大小写选项（参数原样，选项词不改，避免改到值）；解析会出错的命令原样；注释行保留；连续空行合成一个。
func formatRedis(src string, o FormatOptions) string {
	p := parseRedis(src)
	type item struct {
		s, e int
		text string
	}
	var items []item
	for _, c := range p.cmts {
		items = append(items, item{c.s, c.e, src[c.s:c.e]})
	}
	for _, st := range p.stmts {
		if st.bad {
			items = append(items, item{st.s, st.e, src[st.s:st.e]})
			continue
		}
		_, n := redisCommandOf(src, st)
		parts := make([]string, len(st.args))
		for i, a := range st.args {
			s := argText(src, a)
			if i < n && a.quote == 0 {
				s = o.recase(s)
			}
			parts[i] = s
		}
		items = append(items, item{st.s, st.e, strings.Join(parts, " ")})
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].s < items[j].s })
	var b strings.Builder
	prevEnd := -1
	for _, it := range items {
		if prevEnd >= 0 {
			b.WriteString("\n")
			if prevEnd <= it.s && strings.Count(src[prevEnd:it.s], "\n") > 1 {
				b.WriteString("\n")
			}
		}
		b.WriteString(it.text)
		prevEnd = it.e
	}
	out := b.String()
	if out != "" && strings.HasSuffix(src, "\n") && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out
}

// redisAt 找光标所在的命令与参数位置：argIdx 为正在输入的参数下标（0 为命令名）；inArg 为真时光标在该参数里。
// 光标在命令里、命令末尾同一行的空白里或续行之后都算这条命令；在结束命令的换行之后是新命令。
func redisAt(src string, p redisLine, pos int) (st redisStmt, argIdx int, inArg bool, found bool) {
	for _, s := range p.stmts {
		if s.s <= pos && pos <= s.stop {
			st, found = s, true
		}
	}
	if !found {
		// 空行或行尾之后：新命令
		return redisStmt{s: pos, e: pos, stop: pos}, 0, false, false
	}
	if pos > st.e {
		// 光标在末尾空白或续行之后：按到光标为止的文本拆参数（行尾的反斜杠后面已经换行，是续行而不是参数）
		st.args, st.conts, _ = redisArgs(src, st.s, pos)
	}
	argIdx = len(st.args)
	for i, a := range st.args {
		if a.s < pos && pos <= a.e {
			return st, i, true, true
		}
		if pos <= a.s {
			return st, i, false, true
		}
	}
	return st, argIdx, false, true
}

func redisSignature(src string, pos int) Signature {
	if pos > len(src) {
		pos = len(src)
	}
	st, idx, inArg, found := redisAt(src, parseRedis(src), pos)
	if !found || len(st.args) == 0 || (idx == 0) || (idx == 1 && inArg && redisContainers[strings.ToUpper(argText(src, st.args[0]))]) {
		return emptySignature()
	}
	cmd, n := redisCommandOf(src, st)
	if cmd == nil {
		return emptySignature()
	}
	params := redisParams(cmd.args)
	label := cmd.name
	if cmd.args != "" {
		label += " " + cmd.args
	}
	active := idx - n
	if active < 0 {
		return emptySignature()
	}
	if len(params) == 0 {
		return Signature{Label: label, Params: []string{}, Active: -1}
	}
	// 可变参数（…）之后的都算它；可选参数 [..] 不细分
	for i, p := range params {
		if strings.Contains(p, "...") && active >= i {
			active = i
			break
		}
	}
	if active >= len(params) {
		active = len(params) - 1
	}
	return Signature{Label: label, Params: params, Active: active}
}

func redisComplete(src string, pos int, schema map[string]any, explicit bool) compResult {
	if pos > len(src) {
		pos = len(src)
	}
	r := compResult{from: pos, to: pos}
	p := parseRedis(src)
	// 注释行里不补全（续行或引号里以 # 开头的行不是注释）
	for _, c := range p.cmts {
		if c.s >= pos {
			break
		}
		le := strings.IndexByte(src[c.s:], '\n')
		if le < 0 || pos <= c.s+le {
			return r
		}
	}
	st, idx, inArg, found := redisAt(src, p, pos)
	if inArg {
		a := st.args[idx]
		if a.quote != 0 && src[a.s] == a.quote {
			r.from = a.s + 1
		} else {
			r.from = a.s
		}
		if r.from <= pos {
			r.prefix = src[r.from:pos]
		}
	} else if !explicit {
		return r
	}
	redisTable() // 初始化 redisList
	if !found || idx == 0 {
		for _, c := range redisList {
			r.add(c.name, KCommand, c.args, "", 0)
		}
		return r
	}
	first := strings.ToUpper(argText(src, st.args[0]))
	if idx == 1 && redisContainers[first] {
		for _, c := range redisList {
			if strings.HasPrefix(c.name, first+" ") {
				sub := strings.TrimPrefix(c.name, first+" ")
				r.add(sub, KCommand, c.args, "", 0)
			}
		}
		return r
	}
	cmd, _ := redisCommandOf(src, st)
	if cmd == nil {
		return r
	}
	total := len(st.args) - 1
	if idx > total {
		total = idx
	}
	if cmd.isKeyArg(idx, total) {
		for _, p := range schemaList(schema, "prefixes") {
			r.add(p, KKey, "", "", 0)
		}
		for _, k := range schemaList(schema, "keys") {
			r.add(k, KKey, "", "", 1)
		}
		return r
	}
	opts := make([]string, 0, len(cmd.options))
	for o := range cmd.options {
		opts = append(opts, o)
	}
	sortStrings(opts)
	for _, o := range opts {
		r.add(o, KKeyword, "", "", 0)
	}
	return r
}

func sortStrings(a []string) { sort.Strings(a) }
