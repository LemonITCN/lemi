package sqlclass

// PostgreSQL 语句分类（docs/drivers/postgres.md §7、§8）。
//
// 词法：单引号字符串（双写）、E'…'（反斜杠转义）、U&'…'、B'…'/X'…'/N'…'、双引号标识符、美元引号 $tag$…$tag$、
// 位置参数 $1、-- 行注释、可嵌套的 /* */ 注释、:: 类型转换。
//
// 除了类别与表引用，还给出 Forbidden（禁止执行的原因）：COPY … PROGRAM、读写服务器文件的 COPY 与函数、dblink、
// pg_background、CREATE EXTENSION / LANGUAGE、ALTER SYSTEM、LOAD、用 C 或不受信任的语言建函数、file_fdw 的
// filename/program 选项。DO 块、函数体、接受 SQL 文本的函数（query_to_xml 等）的字符串里出现这些函数名也算。
// 这是第二道关，真正的边界是数据库权限（建议 Lemi 不用超级用户连接）。

import (
	"strings"
)

// pgForbiddenFuncs 一律禁止的函数（名字全大写）。前缀规则见 pgForbiddenFunc。
var pgForbiddenFuncs = map[string]string{
	"PG_READ_FILE":        "读取数据库服务器上的文件",
	"PG_READ_BINARY_FILE": "读取数据库服务器上的文件",
	"PG_STAT_FILE":        "读取数据库服务器上的文件信息",
	"LO_IMPORT":           "把数据库服务器上的文件导入为大对象",
	"LO_EXPORT":           "把大对象写进数据库服务器上的文件",
	"PG_FILE_WRITE":       "写数据库服务器上的文件",
	"PG_FILE_RENAME":      "改名数据库服务器上的文件",
	"PG_FILE_UNLINK":      "删除数据库服务器上的文件",
	"PG_FILE_SYNC":        "操作数据库服务器上的文件",
	"PG_LOGDIR_LS":        "列出数据库服务器上的目录",
}

// pgForbiddenFunc 判断函数名是否禁止，返回原因。
func pgForbiddenFunc(name string) string {
	if r, ok := pgForbiddenFuncs[name]; ok {
		return r
	}
	switch {
	case strings.HasPrefix(name, "PG_LS_") && strings.HasSuffix(name, "DIR"):
		return "列出数据库服务器上的目录"
	case strings.HasPrefix(name, "DBLINK"):
		return "dblink 会连到其他数据库执行 SQL（可绕过只读事务）"
	case strings.HasPrefix(name, "PG_BACKGROUND_"):
		return "pg_background 会在后台会话里执行 SQL（可绕过只读事务）"
	}
	return ""
}

// pgAdminFuncs 在 SELECT 里调用时按管理语句处理的函数。
var pgAdminFuncs = map[string]bool{
	"PG_TERMINATE_BACKEND": true, "PG_CANCEL_BACKEND": true, "PG_RELOAD_CONF": true, "PG_ROTATE_LOGFILE": true,
	"PG_SWITCH_WAL": true, "PG_CREATE_RESTORE_POINT": true, "PG_PROMOTE": true, "PG_WAL_REPLAY_PAUSE": true,
	"PG_WAL_REPLAY_RESUME": true, "PG_NOTIFY": true, "PG_LOGICAL_EMIT_MESSAGE": true, "PG_IMPORT_SYSTEM_COLLATIONS": true,
	"PG_LOG_BACKEND_MEMORY_CONTEXTS": true, "PG_CREATE_PHYSICAL_REPLICATION_SLOT": true, "PG_CREATE_LOGICAL_REPLICATION_SLOT": true,
	"PG_DROP_REPLICATION_SLOT": true, "PG_COPY_PHYSICAL_REPLICATION_SLOT": true, "PG_COPY_LOGICAL_REPLICATION_SLOT": true,
	"PG_REPLICATION_SLOT_ADVANCE": true, "PG_BACKUP_START": true, "PG_BACKUP_STOP": true, "PG_START_BACKUP": true, "PG_STOP_BACKUP": true,
}

// pgWriteFuncs 在 SELECT 里调用时会写数据的函数（序列、大对象）。
var pgWriteFuncs = map[string]bool{
	"NEXTVAL": true, "SETVAL": true, "LO_CREATE": true, "LO_CREAT": true, "LO_UNLINK": true, "LO_FROM_BYTEA": true, "LO_PUT": true,
	"LO_OPEN": true, "LOWRITE": true, "LO_TRUNCATE": true, "LO_TRUNCATE64": true,
}

// pgSQLTextFuncs 参数是一段 SQL 文本的函数：字符串参数里也检查禁止的函数名。
var pgSQLTextFuncs = map[string]bool{"QUERY_TO_XML": true, "QUERY_TO_XMLSCHEMA": true, "QUERY_TO_XML_AND_XMLSCHEMA": true}

// untrustedLang 是否是 C 或不受信任的过程语言（可以执行任意代码、读写服务器文件）。
func untrustedLang(l string) bool {
	l = strings.ToLower(strings.TrimSpace(l))
	switch l {
	case "c", "internal", "plsh", "plr":
		return true
	}
	return strings.HasPrefix(l, "pl") && strings.HasSuffix(l, "u") && l != "plpgsql"
}

func pgIdentByte(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

func pgIdentStart(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

// tokenizePG 是 PostgreSQL 词法切分。字符串记号的 v 是内容（双写的引号已合并；E 字符串的反斜杠转义已去掉）。
func tokenizePG(sql string) []token {
	var out []token
	i, n := 0, len(sql)
	scanQuoted := func(start, body int, q byte, backslash bool) int { // 返回结束位置（含引号）
		var b strings.Builder
		j := body
		for j < n {
			c := sql[j]
			if backslash && c == '\\' && j+1 < n {
				b.WriteByte(sql[j+1])
				j += 2
				continue
			}
			if c == q {
				if j+1 < n && sql[j+1] == q {
					b.WriteByte(q)
					j += 2
					continue
				}
				j++
				break
			}
			b.WriteByte(c)
			j++
		}
		t := byte('s')
		if q == '"' {
			t = 'q'
		}
		out = append(out, token{t: t, v: b.String(), raw: sql[start:min(j, n)], pos: start})
		return j
	}
	for i < n {
		c := sql[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '-' && i+1 < n && sql[i+1] == '-':
			for i < n && sql[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && sql[i+1] == '*':
			depth := 1
			i += 2
			for i < n && depth > 0 {
				switch {
				case sql[i] == '*' && i+1 < n && sql[i+1] == '/':
					depth--
					i += 2
				case sql[i] == '/' && i+1 < n && sql[i+1] == '*':
					depth++
					i += 2
				default:
					i++
				}
			}
		case c == '\'':
			i = scanQuoted(i, i+1, '\'', false)
		case c == '"':
			i = scanQuoted(i, i+1, '"', false)
		case (c == 'E' || c == 'e') && i+1 < n && sql[i+1] == '\'':
			i = scanQuoted(i, i+2, '\'', true)
		case (c == 'U' || c == 'u') && i+2 < n && sql[i+1] == '&' && (sql[i+2] == '\'' || sql[i+2] == '"'):
			i = scanQuoted(i, i+3, sql[i+2], false)
		case (c == 'B' || c == 'b' || c == 'X' || c == 'x' || c == 'N' || c == 'n') && i+1 < n && sql[i+1] == '\'':
			i = scanQuoted(i, i+2, '\'', false)
		case c == '$':
			j := i + 1
			if j < n && sql[j] >= '0' && sql[j] <= '9' {
				for j < n && sql[j] >= '0' && sql[j] <= '9' {
					j++
				}
				out = append(out, token{t: 'n', v: sql[i:j], raw: sql[i:j], pos: i})
				i = j
				continue
			}
			k := j
			if k < n && pgIdentStart(sql[k]) {
				for k < n && pgIdentByte(sql[k]) && sql[k] != '$' {
					k++
				}
			}
			if k < n && sql[k] == '$' {
				tag := sql[i : k+1]
				end := strings.Index(sql[k+1:], tag)
				body, stop := "", n
				if end >= 0 {
					body, stop = sql[k+1:k+1+end], k+1+end+len(tag)
				} else {
					body = sql[k+1:]
				}
				out = append(out, token{t: 's', v: body, raw: sql[i:stop], pos: i})
				i = stop
				continue
			}
			out = append(out, token{t: 'p', v: "$", raw: "$", pos: i})
			i++
		case pgIdentStart(c):
			j := i
			for j < n && pgIdentByte(sql[j]) {
				j++
			}
			w := sql[i:j]
			out = append(out, token{t: 'w', v: strings.ToUpper(w), raw: w, pos: i})
			i = j
		case c >= '0' && c <= '9' || c == '.' && i+1 < n && sql[i+1] >= '0' && sql[i+1] <= '9':
			j := i
			for j < n {
				d := sql[j]
				if d >= '0' && d <= '9' || d == '.' || d == '_' || d|0x20 >= 'a' && d|0x20 <= 'z' {
					j++
					continue
				}
				if (d == '+' || d == '-') && j > i && sql[j-1]|0x20 == 'e' {
					j++
					continue
				}
				break
			}
			out = append(out, token{t: 'n', v: sql[i:j], raw: sql[i:j], pos: i})
			i = j
		default:
			out = append(out, token{t: 'p', v: string(c), raw: string(c), pos: i})
			i++
		}
	}
	return out
}

// pgTextMentionsForbidden 在一段字符串（函数体、DO 块、SQL 文本参数）里找禁止的函数调用。
func pgTextMentionsForbidden(s string) string {
	up := strings.ToUpper(s)
	for i := 0; i < len(up); i++ {
		c := up[i]
		if !pgIdentStart(c) || (i > 0 && pgIdentByte(up[i-1])) {
			continue
		}
		j := i
		for j < len(up) && pgIdentByte(up[j]) {
			j++
		}
		word := up[i:j]
		k := j
		for k < len(up) && (up[k] == ' ' || up[k] == '\t' || up[k] == '\n' || up[k] == '\r') {
			k++
		}
		if k < len(up) && up[k] == '(' {
			if r := pgForbiddenFunc(word); r != "" {
				return r
			}
		}
		i = j - 1
	}
	return ""
}

func nextWordAt(ts []token, i int) (token, int) {
	for ; i < len(ts); i++ {
		if ts[i].t == 'w' {
			return ts[i], i
		}
		if ts[i].t != 'p' {
			return ts[i], i
		}
	}
	return token{}, len(ts)
}

// classifyPG 对单条 PostgreSQL 语句分类。
func classifyPG(sql string) Info {
	toks := tokenizePG(sql)
	k := 0
	for k < len(toks) && toks[k].t == 'p' && toks[k].v == "(" {
		k++
	}
	if k >= len(toks) || toks[k].t != 'w' {
		info := Info{Kind: Other, TablesComplete: true}
		if k < len(toks) && toks[k].t == 'p' && toks[k].v == "\\" {
			info.Keyword = "\\"
		}
		return info
	}
	kw := toks[k].v
	info := Info{Keyword: kw, TablesComplete: true}
	rest := toks[k+1:]
	next := func(i int) token {
		if i < len(rest) {
			return rest[i]
		}
		return token{}
	}
	scanStrings := false // 字符串参数里也检查禁止的函数名
	switch kw {
	case "SELECT", "VALUES", "TABLE":
		info.Kind, info.ReturnsRows = Read, true
		if kw == "SELECT" && pgSelectInto(rest) {
			info.Kind, info.ReturnsRows = DDL, false // SELECT … INTO 新表
		}
	case "WITH":
		info.Kind, info.ReturnsRows = Read, true
		if w := pgWriteKeyword(rest); w != "" {
			info.Kind = DML
			main := cteMain(rest)
			if main == "" || main == "SELECT" || main == "TABLE" || main == "VALUES" {
				info.ReturnsRows = true
			} else {
				info.Keyword = main
				info.ReturnsRows = hasWord(rest, "RETURNING")
			}
			if info.Keyword == "WITH" {
				info.Keyword = w
			}
		}
	case "SHOW", "FETCH":
		info.Kind, info.ReturnsRows = Read, true
	case "EXPLAIN":
		info.Kind, info.ReturnsRows = Read, true
		analyze, sub := pgExplainTarget(rest)
		if sub >= 0 && sub < len(rest) {
			subInfo := classifyPG(sql[rest[sub].pos:])
			if analyze && subInfo.Kind != Read {
				info.Kind = subInfo.Kind
			}
			if subInfo.Forbidden != "" {
				info.Forbidden = subInfo.Forbidden
			}
			info.Tables, info.TablesComplete = subInfo.Tables, subInfo.TablesComplete
			return info
		}
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		info.Kind = DML
		if hasWord(rest, "RETURNING") {
			info.ReturnsRows = true
		}
		if (kw == "UPDATE" || kw == "DELETE") && !hasWord(rest, "WHERE") {
			info.Dangerous = "没有 WHERE 条件，会影响整张表"
		}
	case "COPY":
		from, target := pgCopyDirection(rest)
		if from {
			info.Kind = DML
		} else {
			info.Kind = Read
		}
		switch {
		case target.t == 'w' && target.v == "PROGRAM":
			info.Forbidden = "COPY … PROGRAM 会在数据库服务器上执行系统命令"
		case target.t == 's':
			info.Forbidden = "COPY 不能读写数据库服务器上的文件"
		}
	case "CREATE":
		info.Kind = DDL
		obj, oi := pgObjectType(rest)
		switch obj {
		case "EXTENSION":
			info.Forbidden = "CREATE EXTENSION 可能装入能读写服务器文件或执行代码的扩展，请由数据库管理员创建"
		case "LANGUAGE":
			info.Forbidden = "不允许创建过程语言"
		case "ROLE", "USER", "GROUP":
			info.Kind = Admin
		case "TABLESPACE", "ACCESS", "SUBSCRIPTION", "DATABASE":
			info.Kind = Admin
			if obj == "DATABASE" {
				info.Kind = DDL
			}
		case "FUNCTION", "PROCEDURE", "AGGREGATE":
			if l := pgLanguage(rest); l != "" && untrustedLang(l) {
				info.Forbidden = "不允许用 C 或不受信任的语言（" + l + "）创建函数"
			}
			scanStrings = true
		case "FOREIGN", "SERVER", "USER MAPPING":
			if pgFileOptions(rest[oi:]) {
				info.Forbidden = "不允许外部表或外部服务器使用 filename / program 选项（会读服务器文件或执行命令）"
			}
		case "TRIGGER", "EVENT", "RULE":
			scanStrings = true
		}
	case "ALTER":
		info.Kind = DDL
		obj, oi := pgObjectType(rest)
		switch obj {
		case "SYSTEM":
			info.Forbidden = "不允许 ALTER SYSTEM（修改服务器配置文件）"
		case "ROLE", "USER", "GROUP":
			info.Kind = Admin
		case "DATABASE", "TABLESPACE":
			info.Kind = Admin
		case "FOREIGN", "SERVER", "USER MAPPING":
			if pgFileOptions(rest[oi:]) {
				info.Forbidden = "不允许外部表或外部服务器使用 filename / program 选项（会读服务器文件或执行命令）"
			}
		case "FUNCTION", "PROCEDURE":
			scanStrings = true
		}
	case "DROP":
		info.Kind = DDL
		info.Dangerous = "删除对象或清空数据"
		if obj, _ := pgObjectType(rest); obj == "ROLE" || obj == "USER" || obj == "GROUP" {
			info.Kind = Admin
		}
	case "TRUNCATE":
		info.Kind = DDL
		info.Dangerous = "删除对象或清空数据"
	case "COMMENT", "SECURITY", "IMPORT", "REASSIGN", "REFRESH", "GRANT", "REVOKE":
		info.Kind = DDL
	case "VACUUM", "ANALYZE", "ANALYSE", "REINDEX", "CLUSTER", "CHECKPOINT", "LISTEN", "NOTIFY", "UNLISTEN", "LOCK", "DISCARD":
		info.Kind = Admin
	case "LOAD":
		info.Kind = Admin
		info.Forbidden = "不允许 LOAD（在数据库服务器上加载动态库）"
	case "BEGIN", "COMMIT", "END", "SAVEPOINT", "RELEASE":
		info.Kind = Tx
	case "ROLLBACK", "ABORT":
		info.Kind = Tx
		info.Keyword = "ROLLBACK"
	case "START":
		info.Kind = Other
		if isWord(next(0), "TRANSACTION") {
			info.Kind = Tx
		}
	case "PREPARE":
		info.Kind, info.ReturnsRows = Call, false
		if isWord(next(0), "TRANSACTION") {
			info.Kind = Tx
		}
	case "SET":
		info.Kind = Session
		info.sessionRO = true
		// SET [SESSION | LOCAL] 名称 …；SESSION AUTHORIZATION / SESSION CHARACTERISTICS 是语句本身的一部分
		i := 0
		if isWord(next(i), "LOCAL") {
			i++
		}
		if isWord(next(i), "SESSION") && !isWord(next(i+1), "AUTHORIZATION", "CHARACTERISTICS") {
			i++
		}
		w := next(i)
		switch {
		case isWord(w, "ROLE"), isWord(w, "SESSION") && isWord(next(i+1), "AUTHORIZATION"):
			info.Kind, info.sessionRO = Admin, false
		case isWord(w, "SESSION") && isWord(next(i+1), "CHARACTERISTICS"), isWord(w, "TRANSACTION"):
			if hasWord(rest, "WRITE") {
				info.Kind, info.sessionRO = Admin, false // 只读会话里不允许把事务改回读写
			}
		case isWord(w, "TRANSACTION_READ_ONLY", "DEFAULT_TRANSACTION_READ_ONLY"):
			v, _ := nextWordAt(rest, i+1)
			if v.t == 'p' || isWord(v, "TO") {
				v, _ = nextWordAt(rest, i+2)
			}
			val := strings.ToUpper(strings.Trim(v.v, " "))
			if v.t == 's' {
				val = strings.ToUpper(v.v)
			}
			if val == "OFF" || val == "FALSE" || val == "0" || val == "NO" || val == "F" || val == "N" || isWord(v, "DEFAULT") {
				info.Kind, info.sessionRO = Admin, false
			}
		}
	case "RESET":
		info.Kind = Session
		info.sessionRO = true
	case "CALL":
		info.Kind, info.ReturnsRows = Call, true
	case "EXECUTE":
		info.Kind, info.ReturnsRows = Call, true
	case "DO":
		info.Kind = Call
		scanStrings = true
	case "DEALLOCATE", "DECLARE", "CLOSE", "MOVE":
		info.Kind = Call
	default:
		info.Kind = Other
	}
	// 语句里的函数调用：禁止的函数、管理函数、会写数据的函数
	for i := k; i < len(toks); i++ {
		t := toks[i]
		if t.t != 'w' || i+1 >= len(toks) || toks[i+1].t != 'p' || toks[i+1].v != "(" {
			continue
		}
		if r := pgForbiddenFunc(t.v); r != "" && info.Forbidden == "" {
			info.Forbidden = "不允许调用 " + strings.ToLower(t.v) + "：" + r
		}
		if pgSQLTextFuncs[t.v] {
			scanStrings = true
		}
		if info.Kind == Read {
			switch {
			case pgAdminFuncs[t.v] || strings.HasPrefix(t.v, "PG_STAT_RESET"):
				info.Kind = Admin
			case pgWriteFuncs[t.v]:
				info.Kind = DML
			}
		}
	}
	if scanStrings && info.Forbidden == "" {
		for _, t := range toks[k:] {
			if t.t == 's' {
				if r := pgTextMentionsForbidden(t.v); r != "" {
					info.Forbidden = "函数体或动态 SQL 里调用了禁止的函数：" + r
					break
				}
			}
		}
	}
	if info.Forbidden != "" && info.Kind == Read {
		info.Kind = Admin
	}
	if info.Forbidden != "" && info.Dangerous == "" {
		info.Dangerous = info.Forbidden
	}
	info.Tables, info.TablesComplete = tableRefsPG(toks[k:])
	return info
}

// pgSelectInto 顶层的 SELECT … INTO 表（不在括号里，出现在 FROM 之前）。
func pgSelectInto(ts []token) bool {
	depth := 0
	for _, t := range ts {
		if t.t == 'p' {
			switch t.v {
			case "(":
				depth++
			case ")":
				depth--
			}
			continue
		}
		if depth != 0 || t.t != 'w' {
			continue
		}
		switch t.v {
		case "INTO":
			return true
		case "FROM", "UNION", "EXCEPT", "INTERSECT", "WHERE":
			return false
		}
	}
	return false
}

// pgWriteKeyword WITH 语句里（含公共表表达式）出现的写语句关键字；FOR UPDATE / FOR NO KEY UPDATE 不算。
func pgWriteKeyword(ts []token) string {
	for i, t := range ts {
		if t.t != 'w' {
			continue
		}
		switch t.v {
		case "INSERT", "DELETE", "MERGE":
			return t.v
		case "UPDATE":
			if i > 0 && isWord(ts[i-1], "FOR", "KEY") {
				continue
			}
			if i > 0 && isWord(ts[i-1], "DO") { // ON CONFLICT DO UPDATE 已经由 INSERT 返回
				continue
			}
			return t.v
		}
	}
	return ""
}

// pgExplainTarget 返回 EXPLAIN 是否带 ANALYZE，以及被分析语句在 ts 里的下标（-1 表示没找到）。
func pgExplainTarget(ts []token) (bool, int) {
	analyze := false
	i := 0
	if i < len(ts) && ts[i].t == 'p' && ts[i].v == "(" {
		depth := 0
		for ; i < len(ts); i++ {
			t := ts[i]
			if t.t == 'p' && t.v == "(" {
				depth++
				continue
			}
			if t.t == 'p' && t.v == ")" {
				depth--
				if depth == 0 {
					i++
					break
				}
				continue
			}
			if depth == 1 && isWord(t, "ANALYZE", "ANALYSE") {
				// ANALYZE [true|on|1|false|off|0]
				on := true
				if i+1 < len(ts) {
					switch v := strings.ToUpper(ts[i+1].v); {
					case v == "FALSE" || v == "OFF" || v == "0":
						on = false
					}
				}
				if on {
					analyze = true
				}
			}
		}
	}
	for i < len(ts) && isWord(ts[i], "ANALYZE", "ANALYSE", "VERBOSE") {
		if !isWord(ts[i], "VERBOSE") {
			analyze = true
		}
		i++
	}
	if i >= len(ts) {
		return analyze, -1
	}
	return analyze, i
}

// pgCopyDirection 分析 COPY 语句：from=true 表示 COPY … FROM（写入）；target 是 FROM/TO 之后的记号
// （STDIN/STDOUT/PROGRAM 单词或文件名字符串）。
func pgCopyDirection(ts []token) (bool, token) {
	depth := 0
	for i, t := range ts {
		if t.t == 'p' {
			switch t.v {
			case "(":
				depth++
			case ")":
				depth--
			}
			continue
		}
		if depth != 0 || !isWord(t, "FROM", "TO") {
			continue
		}
		var target token
		if i+1 < len(ts) {
			target = ts[i+1]
		}
		return t.v == "FROM", target
	}
	return false, token{}
}

// pgObjectType 找 CREATE/ALTER/DROP 之后的对象类型（跳过 OR REPLACE、TEMP、UNLOGGED、TRUSTED、PROCEDURAL 等修饰词）。
// 返回大写类型名（USER MAPPING 合成一个）与类型词之后的下标。
func pgObjectType(ts []token) (string, int) {
	for i := 0; i < len(ts); i++ {
		t := ts[i]
		if t.t != 'w' {
			return "", i
		}
		switch t.v {
		case "OR", "REPLACE", "TEMP", "TEMPORARY", "UNLOGGED", "GLOBAL", "LOCAL", "TRUSTED", "PROCEDURAL", "UNIQUE", "DEFAULT",
			"RECURSIVE", "MATERIALIZED", "CONSTRAINT", "IF", "NOT", "EXISTS":
			continue
		case "USER":
			if i+1 < len(ts) && isWord(ts[i+1], "MAPPING") {
				return "USER MAPPING", i + 2
			}
		}
		return t.v, i + 1
	}
	return "", len(ts)
}

// pgLanguage 取 CREATE FUNCTION/PROCEDURE 的 LANGUAGE（单词或字符串）。
func pgLanguage(ts []token) string {
	for i := 0; i+1 < len(ts); i++ {
		if isWord(ts[i], "LANGUAGE") {
			n := ts[i+1]
			if n.t == 's' || n.t == 'q' {
				return n.v
			}
			return n.raw
		}
	}
	return ""
}

// pgFileOptions OPTIONS (…) 里有 filename / program 选项。
func pgFileOptions(ts []token) bool {
	for i := 0; i+1 < len(ts); i++ {
		if (isWord(ts[i], "FILENAME", "PROGRAM") || ts[i].t == 'q' && (strings.EqualFold(ts[i].v, "filename") || strings.EqualFold(ts[i].v, "program"))) && ts[i+1].t == 's' {
			return true
		}
	}
	return false
}

// pgStopWords 表名之后不会是别名的关键字。
var pgStopWords = func() map[string]bool {
	m := map[string]bool{}
	for k := range reserved {
		m[k] = true
	}
	for _, w := range strings.Fields(`ONLY TABLESAMPLE FETCH RETURNING OVERRIDING DO NOTHING CONFLICT CASCADE RESTRICT RESTART CONTINUE IDENTITY
		MODE NOWAIT IN TO FROM STDIN STDOUT PROGRAM WITH OWNER RENAME ADD ALTER DROP COLUMN CONSTRAINT VALIDATE ATTACH DETACH
		PARTITION INHERIT NO ENABLE DISABLE CLUSTER CONCURRENTLY BEFORE AFTER INSTEAD EACH ROW STATEMENT EXECUTE`) {
		m[w] = true
	}
	return m
}()

// tableRefsPG 提取表引用：FROM / JOIN / INTO / UPDATE / TABLE / TRUNCATE / LOCK / COPY / DELETE·MERGE 的 USING /
// CREATE INDEX·TRIGGER·POLICY 的 ON / GRANT·REVOKE 的 ON 列表 / VIEW / SEQUENCE；名字最多三段（库.模式.表，取后两段）。
func tableRefsPG(ts []token) ([]TableRef, bool) {
	var refs []TableRef
	complete := true
	seen := map[string]bool{}
	add := func(db, t string) {
		key := strings.ToLower(db + "." + t)
		if t == "" || seen[key] {
			return
		}
		seen[key] = true
		refs = append(refs, TableRef{Database: db, Table: t})
	}
	nameOf := func(t token) (string, bool) {
		if t.t == 'q' {
			return t.v, true
		}
		if t.t == 'w' && !pgStopWords[t.v] {
			return t.raw, true
		}
		return "", false
	}
	// readName 读最多三段的名字，返回（模式, 表, 下一个下标, 成功）。
	readName := func(i int) (string, string, int, bool) {
		if i >= len(ts) {
			return "", "", i, false
		}
		var parts []string
		a, ok := nameOf(ts[i])
		if !ok {
			return "", "", i, false
		}
		parts = append(parts, a)
		j := i + 1
		for len(parts) < 3 && j+1 < len(ts) && ts[j].t == 'p' && ts[j].v == "." {
			b, ok := nameOf(ts[j+1])
			if !ok && ts[j+1].t == 'w' { // 第二、三段可以是关键字
				b, ok = ts[j+1].raw, true
			}
			if !ok {
				break
			}
			parts = append(parts, b)
			j += 2
		}
		switch len(parts) {
		case 1:
			return "", parts[0], j, true
		default:
			return parts[len(parts)-2], parts[len(parts)-1], j, true
		}
	}
	stmt := ""
	if len(ts) > 0 && ts[0].t == 'w' {
		stmt = ts[0].v
	}
	if stmt == "FETCH" || stmt == "MOVE" || stmt == "CLOSE" || stmt == "DECLARE" && !hasWord(ts, "FOR") {
		return nil, true
	}
	isDDLSub := func(i int) bool { // ts[i] 之前是不是 CREATE/ALTER/DROP（允许中间有修饰词）
		for j := i - 1; j >= 0; j-- {
			if ts[j].t != 'w' {
				return false
			}
			switch ts[j].v {
			case "CREATE", "ALTER", "DROP", "REFRESH", "COMMENT", "LOCK", "TRUNCATE":
				return true
			case "OR", "REPLACE", "TEMP", "TEMPORARY", "UNLOGGED", "GLOBAL", "LOCAL", "MATERIALIZED", "FOREIGN", "ON", "RECURSIVE":
				continue
			}
			return false
		}
		return false
	}
	var parens []string
	for i := 0; i < len(ts); i++ {
		t := ts[i]
		if t.t == 'p' {
			switch t.v {
			case "(":
				fn := ""
				if i > 0 && ts[i-1].t == 'w' {
					fn = ts[i-1].v
				}
				parens = append(parens, fn)
			case ")":
				if len(parens) > 0 {
					parens = parens[:len(parens)-1]
				}
			}
			continue
		}
		if t.t != 'w' {
			continue
		}
		if t.v == "FROM" && len(parens) > 0 && fromFuncs[parens[len(parens)-1]] {
			continue
		}
		trigger := t.v
		funcCallOK := false // 名字后面跟括号是列清单（INSERT INTO t (…)），不是函数调用
		listOK := false
		switch t.v {
		case "FROM":
			if i > 0 && isWord(ts[i-1], "DISTINCT") { // IS [NOT] DISTINCT FROM
				continue
			}
			if stmt == "COPY" || stmt == "REVOKE" || stmt == "ALTER" && hasWord(ts[:i], "DEFAULT") {
				continue
			}
			if i > 0 && isWord(ts[i-1], "NEXT", "PRIOR", "FIRST", "LAST", "ABSOLUTE", "RELATIVE", "FORWARD", "BACKWARD", "ALL") {
				continue
			}
			listOK = true
		case "JOIN":
		case "INTO":
			funcCallOK = true
		case "UPDATE":
			if i > 0 && isWord(ts[i-1], "FOR", "KEY", "DO") {
				continue
			}
		case "USING":
			if stmt != "DELETE" && stmt != "MERGE" && !(stmt == "WITH" && hasWord(ts, "DELETE", "MERGE")) {
				continue
			}
			listOK = true
		case "TABLE":
			if i == 0 {
				// TABLE t（查询）
			} else if !isDDLSub(i) && !isWord(ts[i-1], "ON", "TRUNCATE", "LOCK", "INTO") {
				continue
			}
			funcCallOK, listOK = true, true
		case "VIEW", "SEQUENCE":
			if !isDDLSub(i) && !isWord(ts[i-1], "ON") {
				continue
			}
			listOK = true
		case "TRUNCATE", "LOCK":
			if i != 0 {
				continue
			}
			listOK = true
		case "COPY", "VACUUM", "ANALYZE", "ANALYSE", "CLUSTER":
			if i != 0 {
				continue
			}
			funcCallOK, listOK = true, true
		case "ON":
			// CREATE INDEX … ON t、CREATE TRIGGER … ON t、CREATE POLICY … ON t、GRANT … ON [TABLE] t
			switch {
			case stmt == "CREATE" && hasWord(ts[:i], "INDEX", "TRIGGER", "POLICY", "RULE", "STATISTICS"):
			case stmt == "GRANT" || stmt == "REVOKE":
				if i+1 < len(ts) && isWord(ts[i+1], "ALL") && i+2 < len(ts) && isWord(ts[i+2], "TABLES", "SEQUENCES") {
					complete = false // ON ALL TABLES IN SCHEMA：无法逐表校验
					continue
				}
				if i+1 < len(ts) && isWord(ts[i+1], "SCHEMA", "DATABASE", "FUNCTION", "PROCEDURE", "ROUTINE", "LANGUAGE", "TYPE", "DOMAIN",
					"FOREIGN", "LARGE", "TABLESPACE", "PARAMETER", "ALL") {
					continue // 不是表的对象
				}
				listOK = true
			default:
				continue
			}
		default:
			continue
		}
		_ = trigger
		j := i + 1
		for j < len(ts) && isWord(ts[j], "IF", "NOT", "EXISTS", "ONLY", "LATERAL", "TEMPORARY", "TEMP", "UNLOGGED", "TABLE", "CONCURRENTLY", "VERBOSE", "FULL", "FREEZE", "MATERIALIZED", "VIEW", "SEQUENCE", "NOWAIT") && !(t.v == "TABLE" && isWord(ts[j], "TABLE")) {
			if (t.v == "COPY" || t.v == "VACUUM" || t.v == "ANALYZE") && j > i+1 {
				break
			}
			j++
		}
		if t.v == "VACUUM" || t.v == "ANALYZE" || t.v == "ANALYSE" {
			if j < len(ts) && ts[j].t == 'p' && ts[j].v == "(" { // VACUUM (选项) 表
				depth := 0
				for ; j < len(ts); j++ {
					if ts[j].t == 'p' && ts[j].v == "(" {
						depth++
					} else if ts[j].t == 'p' && ts[j].v == ")" {
						depth--
						if depth == 0 {
							j++
							break
						}
					}
				}
			}
		}
		for {
			if j < len(ts) && ts[j].t == 'p' && ts[j].v == "(" {
				break // 子查询或派生表，内部的 FROM 后面再识别
			}
			if j < len(ts) && isWord(ts[j], "SELECT", "WITH", "VALUES", "ROWS") {
				break
			}
			db, tb, nx, ok := readName(j)
			if !ok {
				if t.v == "FROM" || t.v == "JOIN" {
					if j < len(ts) && !(ts[j].t == 'w' && pgStopWords[ts[j].v]) {
						complete = false
					}
				}
				break
			}
			if nx < len(ts) && ts[nx].t == 'p' && ts[nx].v == "(" && !funcCallOK {
				break // FROM 函数(…)：不是表
			}
			add(db, tb)
			j = nx
			if j < len(ts) && ts[j].t == 'p' && ts[j].v == "*" { // t *（含子表）
				j++
			}
			if j < len(ts) && isWord(ts[j], "AS") {
				j++
			}
			if j < len(ts) && (ts[j].t == 'q' || ts[j].t == 'w' && !pgStopWords[ts[j].v]) {
				j++
				if j < len(ts) && ts[j].t == 'p' && ts[j].v == "(" && (t.v == "FROM" || t.v == "JOIN") {
					// 别名的列清单 t AS a (x, y)
					depth := 0
					for ; j < len(ts); j++ {
						if ts[j].t == 'p' && ts[j].v == "(" {
							depth++
						} else if ts[j].t == 'p' && ts[j].v == ")" {
							depth--
							if depth == 0 {
								j++
								break
							}
						}
					}
				}
			}
			if listOK && j < len(ts) && ts[j].t == 'p' && ts[j].v == "," {
				j++
				continue
			}
			break
		}
	}
	return refs, complete
}
