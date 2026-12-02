package lang

import (
	"sort"
	"strings"
)

// Redis 命令行：一行一条命令（引号与转义同 redis-cli；行尾单独的 \ 续行到下一行），
// 以 # 开头的行是注释（redis-cli 不认注释，这是 Lemi 控制台的约定，执行时跳过）。

type rarg struct {
	s, e  int
	quote byte // 0 / '"' / '\''
	open  bool // 引号没闭合
}

type redisStmt struct {
	s, e  int
	args  []rarg
	conts []int // 续行符 \ 的位置
}

type redisLine struct {
	cmts  []span
	stmts []redisStmt
}

// parseRedis 切出命令与注释。
func parseRedis(src string) redisLine {
	var out redisLine
	n := len(src)
	var cur *redisStmt
	lineStart := 0
	for lineStart <= n {
		lineEnd := strings.IndexByte(src[lineStart:], '\n')
		if lineEnd < 0 {
			lineEnd = n
		} else {
			lineEnd += lineStart
		}
		i := lineStart
		for i < lineEnd && (src[i] == ' ' || src[i] == '\t' || src[i] == '\r') {
			i++
		}
		if cur == nil && i < lineEnd && src[i] == '#' {
			e := lineEnd
			for e > i && (src[e-1] == '\r' || src[e-1] == ' ' || src[e-1] == '\t') {
				e--
			}
			out.cmts = append(out.cmts, span{i, e})
			lineStart = lineEnd + 1
			continue
		}
		cont := false
		for i < lineEnd {
			c := src[i]
			if c == ' ' || c == '\t' || c == '\r' {
				i++
				continue
			}
			// 行尾单独的 \：续行
			if c == '\\' {
				j := i + 1
				for j < lineEnd && (src[j] == ' ' || src[j] == '\t' || src[j] == '\r') {
					j++
				}
				if j == lineEnd && lineEnd < n {
					if cur != nil {
						cur.conts = append(cur.conts, i)
					}
					cont = true
					i = lineEnd
					break
				}
			}
			a := rarg{s: i}
			if c == '"' || c == '\'' {
				a.quote = c
				j := i + 1
				closed := false
				for j < lineEnd {
					if src[j] == '\\' && j+1 < lineEnd {
						j += 2
						continue
					}
					if src[j] == c {
						closed = true
						j++
						break
					}
					j++
				}
				a.e = j
				a.open = !closed
				i = j
			} else {
				j := i
				for j < lineEnd && src[j] != ' ' && src[j] != '\t' && src[j] != '\r' {
					j++
				}
				a.e = j
				i = j
			}
			if cur == nil {
				out.stmts = append(out.stmts, redisStmt{s: a.s})
				cur = &out.stmts[len(out.stmts)-1]
			}
			cur.args = append(cur.args, a)
			cur.e = a.e
		}
		if !cont && cur != nil {
			cur = nil
		}
		if lineEnd >= n {
			break
		}
		lineStart = lineEnd + 1
	}
	return out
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

// formatRedis：每条命令排成一行、参数之间一个空格，命令名按大小写选项（参数原样，选项词不改，避免改到值）；
// 注释行保留；连续空行合成一个。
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
func redisAt(src string, pos int) (st redisStmt, argIdx int, inArg bool, found bool) {
	p := parseRedis(src)
	// 光标所在行的起止
	ls := strings.LastIndexByte(src[:pos], '\n') + 1
	for _, s := range p.stmts {
		if s.s <= pos && (pos <= s.e || ls <= s.e) {
			st, found = s, true
		}
	}
	if !found {
		// 空行或行尾之后：新命令
		return redisStmt{s: pos, e: pos}, 0, false, false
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
	st, idx, inArg, found := redisAt(src, pos)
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
	// 注释行里不补全
	ls := strings.LastIndexByte(src[:pos], '\n') + 1
	if strings.HasPrefix(strings.TrimLeft(src[ls:pos], " \t"), "#") {
		return r
	}
	st, idx, inArg, found := redisAt(src, pos)
	if inArg {
		a := st.args[idx]
		if a.quote != 0 {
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
