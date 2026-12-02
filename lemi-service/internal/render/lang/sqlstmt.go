package lang

import (
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/sqlsplit"
)

// sqlStmt 是一条 SQL 语句（字节偏移），term 表示以分隔符结束。
type sqlStmt struct {
	s, e int
	term bool
}

// sqlStatements 切分语句：MySQL / SQLite / PostgreSQL 都复用 internal/sqlsplit（与服务端执行时同一套规则；
// PostgreSQL 与 psql 一致：美元引号、E'…'、嵌套块注释、BEGIN ATOMIC、括号里的分号、反斜杠元命令自成一条）。
// 其他方言（目前没有）按记号切分。
func sqlStatements(src string, d dialect, toks []stok) []sqlStmt {
	var out []sqlStmt
	switch d {
	case dMySQL, dSQLite, dPostgres:
		dl := sqlsplit.MySQL
		switch d {
		case dSQLite:
			dl = sqlsplit.SQLite
		case dPostgres:
			dl = sqlsplit.Postgres
		}
		for _, st := range sqlsplit.Split(src, dl) {
			out = append(out, sqlStmt{int(st.StartOffset), int(st.EndOffset), st.Terminated})
		}
		return out
	}
	if toks == nil {
		toks = lexSQL(src, d)
	}
	start, last := -1, -1
	atomic, caseDepth := 0, 0
	sig := sigIndex(toks)
	for si, ti := range sig {
		t := toks[ti]
		if t.k == kDelim && atomic == 0 {
			if start >= 0 {
				out = append(out, sqlStmt{start, last, true})
				start = -1
			}
			continue
		}
		if start < 0 {
			start = t.s
		}
		last = t.e
		if t.k != kWord {
			continue
		}
		u := strings.ToUpper(src[t.s:t.e])
		switch {
		case u == "BEGIN" && si+1 < len(sig) && toks[sig[si+1]].k == kWord && strings.EqualFold(src[toks[sig[si+1]].s:toks[sig[si+1]].e], "ATOMIC"):
			atomic++
		case atomic > 0 && u == "CASE":
			caseDepth++
		case atomic > 0 && u == "END":
			if caseDepth > 0 {
				caseDepth--
			} else {
				atomic--
			}
		}
	}
	if start >= 0 {
		out = append(out, sqlStmt{start, last, false})
	}
	return out
}

func sqlSpans(src string, d dialect) []span {
	st := sqlStatements(src, d, nil)
	out := make([]span, len(st))
	for i, s := range st {
		out[i] = span{s.s, s.e}
	}
	return out
}
