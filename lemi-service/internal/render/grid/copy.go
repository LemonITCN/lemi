package grid

import (
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
)

// Column 是结果列（spec §8.5 的 columns 元素）。列在表里的名字取 Origin，没有时取 Name。
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Nullable *bool  `json:"nullable,omitempty"`
	Table    string `json:"table,omitempty"`
	DB       string `json:"db,omitempty"`
	Origin   string `json:"origin,omitempty"`
	PK       bool   `json:"pk,omitempty"`
}

func (c Column) colName() string {
	if c.Origin != "" {
		return c.Origin
	}
	return c.Name
}

// CopyRequest 是 grid.copy 的参数。
type CopyRequest struct {
	// Format：tsv / csv / json / insert / update / markdown / where
	Format  string   `json:"format"`
	Columns []Column `json:"columns"`
	// Rows 每行只含 Columns 这些列的值（编码后的单元格）
	Rows  [][]any `json:"rows"`
	Table string  `json:"table,omitempty"`
	// DB 不参与生成（与网页版一致，SQL 里只写表名）
	DB string `json:"db,omitempty"`
	// Dialect：mysql（默认）/ sqlite / postgres，也接受 sql:mysql 这种查询语言写法
	Dialect string `json:"dialect,omitempty"`
	// Language 是连接的查询语言（驱动 Info.query_language），给了就以它为准决定 insert / update / where 的引号与字面量；
	// 非 SQL 语言（mongo / redis / es）不能复制为这三种格式
	Language string `json:"language,omitempty"`
	// Key 是键列名（复制为 UPDATE 时作条件）
	Key []string `json:"key,omitempty"`
	// KeyRows 是每行的键值，与 Rows 一一对应；没给时若键列在 Columns 里就从 Rows 取
	KeyRows [][]any `json:"key_rows,omitempty"`
	// KeyColumns 是键列的描述（与 Key 一一对应，至少带 kind），决定 UPDATE 条件里键值写不写引号；
	// 没给时键列在 Columns 里就用它的 kind，否则按字符串
	KeyColumns []Column `json:"key_columns,omitempty"`
}

// Dialect 是 SQL 方言。
type Dialect string

// 方言。
const (
	MySQL    Dialect = "mysql"
	SQLite   Dialect = "sqlite"
	Postgres Dialect = "postgres"
)

// ParseDialect 解析方言名（mysql、sqlite、postgres，或 sql:mysql 这种查询语言写法）；不认识的按 MySQL。
func ParseDialect(s string) Dialect {
	s = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(strings.ToLower(s), "sql:")))
	switch s {
	case "sqlite", "sqlite3":
		return SQLite
	case "postgres", "postgresql", "pg", "pgsql":
		return Postgres
	}
	return MySQL
}

// QuoteIdent 引用标识符：MySQL 用反引号，SQLite 与 PostgreSQL 用双引号（内部的引号双写）。
func QuoteIdent(name string, d Dialect) string {
	if d == MySQL {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

var mysqlQuoter = strings.NewReplacer(`\`, `\\`, `'`, `''`, "\x00", `\0`, "\n", `\n`, "\r", `\r`, "\x1a", `\Z`)

// QuoteString 字符串字面量：MySQL 转义反斜杠、NUL、换行与 Ctrl+Z 并双写单引号；SQLite 与 PostgreSQL 只双写单引号。
func QuoteString(s string, d Dialect) string {
	if d == MySQL {
		return "'" + mysqlQuoter.Replace(s) + "'"
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// HexLiteral 二进制字面量：MySQL 0xABCD（空为 ”），SQLite X'ABCD'，PostgreSQL '\xABCD'::bytea。
func HexLiteral(h string, d Dialect) string {
	h = trimHexPrefix(h)
	switch d {
	case SQLite:
		return "X'" + h + "'"
	case Postgres:
		return `'\x` + h + `'::bytea`
	}
	if h == "" {
		return "''"
	}
	return "0x" + h
}

var numRe = regexp.MustCompile(`^[+-]?(\d+(\.\d*)?|\.\d+)([eE][+-]?\d+)?$`)

// IsNumericText 判断文本是否是数字（网页版 isNumericText，先去掉首尾空白）。
func IsNumericText(s string) bool { return numRe.MatchString(strings.TrimSpace(s)) }

// sqlLit 把单元格转成 SQL 字面量（网页版 sqlLit）。
func sqlLit(v any, kind string, d Dialect) string {
	if v == nil {
		return "NULL"
	}
	if IsDefault(v) {
		return "DEFAULT"
	}
	if b64, _, ok := isBin(v); ok {
		return HexLiteral(hex.EncodeToString(b64Bytes(b64)), d)
	}
	if h, ok := isHex(v); ok {
		return HexLiteral(h, d)
	}
	if isNone(v) {
		return "NULL"
	}
	s := PlainText(v, "")
	if NumericKinds[kind] && IsNumericText(s) {
		return s
	}
	return QuoteString(s, d)
}

var tsvSpecial = regexp.MustCompile(`[\t\n\r"]`)

// ToTSV 生成与 Excel 兼容的 TSV：含制表符、换行、引号的字段用双引号包住并双写引号。
func ToTSV(rows [][]string) string {
	lines := make([]string, len(rows))
	for i, r := range rows {
		fs := make([]string, len(r))
		for j, f := range r {
			if tsvSpecial.MatchString(f) {
				f = `"` + strings.ReplaceAll(f, `"`, `""`) + `"`
			}
			fs[j] = f
		}
		lines[i] = strings.Join(fs, "\t")
	}
	return strings.Join(lines, "\n")
}

var csvSpecial = regexp.MustCompile(`[",\n\r]`)

func csvField(s string) string {
	if csvSpecial.MatchString(s) {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

var mdNewline = regexp.MustCompile(`\r?\n`)

func mdEsc(s string) string {
	return mdNewline.ReplaceAllString(strings.ReplaceAll(s, "|", `\|`), "<br>")
}

// normRows 把每行补齐或截到列数（行里缺的值当 NULL）。
func normRows(cols []Column, rows [][]any) [][]any {
	if len(cols) == 0 {
		return rows
	}
	out := make([][]any, len(rows))
	for i, r := range rows {
		row := make([]any, len(cols))
		copy(row, r)
		out[i] = row
	}
	return out
}

// Copy 把选中的单元格转成某种格式的文本（grid.copy）。
func Copy(req CopyRequest) (string, error) {
	d := ParseDialect(req.Dialect)
	if l := strings.ToLower(strings.TrimSpace(req.Language)); l != "" {
		switch f := strings.ToLower(strings.TrimSpace(req.Format)); {
		case strings.HasPrefix(l, "sql:"):
			d = ParseDialect(l)
		case f == "insert" || f == "update" || f == "where":
			return "", apperr.Bad("%s 连接不能复制为 SQL（%s）", req.Language, f)
		}
	}
	cols := req.Columns
	rows := normRows(cols, req.Rows)
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.colName()
	}
	kindOf := func(i int) string {
		if i < len(cols) {
			return cols[i].Kind
		}
		return ""
	}
	nameOf := func(i int) string {
		if i < len(names) {
			return names[i]
		}
		return ""
	}
	table := req.Table
	if table == "" {
		table = "table_name"
	}
	switch strings.ToLower(strings.TrimSpace(req.Format)) {
	case "", "tsv":
		data := make([][]string, len(rows))
		for i, r := range rows {
			data[i] = make([]string, len(r))
			for j, v := range r {
				data[i][j] = PlainText(v, "")
			}
		}
		return ToTSV(data), nil
	case "csv":
		lines := make([]string, 0, len(rows)+1)
		hdr := make([]string, len(names))
		for i, n := range names {
			hdr[i] = csvField(n)
		}
		lines = append(lines, strings.Join(hdr, ","))
		for _, r := range rows {
			fs := make([]string, len(r))
			for j, v := range r {
				fs[j] = csvField(PlainText(v, ""))
			}
			lines = append(lines, strings.Join(fs, ","))
		}
		return strings.Join(lines, "\n"), nil
	case "json":
		arr := make([]any, len(rows))
		for i, r := range rows {
			o := orderedObject{vals: map[string]any{}}
			for j, n := range names {
				var v any
				if j < len(r) {
					v = r[j]
				}
				if _, seen := o.vals[n]; !seen {
					o.keys = append(o.keys, n)
				}
				if v == nil {
					o.vals[n] = nil
				} else {
					o.vals[n] = PlainText(v, "")
				}
			}
			arr[i] = o
		}
		return prettyJSON(arr), nil
	case "markdown":
		lines := make([]string, 0, len(rows)+2)
		hdr := make([]string, len(names))
		sep := ""
		for i, n := range names {
			hdr[i] = mdEsc(n)
			sep += " --- |"
		}
		lines = append(lines, "| "+strings.Join(hdr, " | ")+" |", "|"+sep)
		for _, r := range rows {
			fs := make([]string, len(r))
			for j, v := range r {
				fs[j] = mdEsc(PlainText(v, "NULL"))
			}
			lines = append(lines, "| "+strings.Join(fs, " | ")+" |")
		}
		return strings.Join(lines, "\n"), nil
	case "insert":
		t := QuoteIdent(table, d)
		qc := make([]string, len(names))
		for i, n := range names {
			qc[i] = QuoteIdent(n, d)
		}
		cl := strings.Join(qc, ", ")
		lines := make([]string, len(rows))
		for i, r := range rows {
			vals := make([]string, len(r))
			for j, v := range r {
				vals[j] = sqlLit(v, kindOf(j), d)
			}
			lines[i] = "INSERT INTO " + t + " (" + cl + ") VALUES (" + strings.Join(vals, ", ") + ");"
		}
		return strings.Join(lines, "\n"), nil
	case "update":
		t := QuoteIdent(table, d)
		keyRows := req.KeyRows
		if keyRows == nil && len(req.Key) > 0 {
			keyRows = keyRowsFromRows(req.Key, names, rows)
		}
		lines := make([]string, len(rows))
		for i, r := range rows {
			sets := make([]string, len(r))
			for j, v := range r {
				sets[j] = QuoteIdent(nameOf(j), d) + " = " + sqlLit(v, kindOf(j), d)
			}
			where := "/* 条件 */"
			if len(req.Key) > 0 {
				var kr []any
				if i < len(keyRows) {
					kr = keyRows[i]
				}
				conds := make([]string, len(req.Key))
				for k, name := range req.Key {
					var kv any
					if k < len(kr) {
						kv = kr[k]
					}
					conds[k] = QuoteIdent(name, d) + " = " + sqlLit(kv, keyKind(req, names, k, name), d)
				}
				where = strings.Join(conds, " AND ")
			}
			lines[i] = "UPDATE " + t + " SET " + strings.Join(sets, ", ") + " WHERE " + where + ";"
		}
		return strings.Join(lines, "\n"), nil
	case "where":
		parts := make([]string, len(rows))
		for i, r := range rows {
			conds := make([]string, len(r))
			for j, v := range r {
				if v == nil || isNone(v) {
					conds[j] = QuoteIdent(nameOf(j), d) + " IS NULL"
				} else {
					conds[j] = QuoteIdent(nameOf(j), d) + " = " + sqlLit(v, kindOf(j), d)
				}
			}
			switch {
			case len(conds) > 1:
				parts[i] = "(" + strings.Join(conds, " AND ") + ")"
			case len(conds) == 1:
				parts[i] = conds[0]
			}
		}
		return strings.Join(parts, " OR "), nil
	}
	return "", apperr.Bad("不支持的复制格式 %q（可用：tsv、csv、json、insert、update、markdown、where）", req.Format)
}

// keyKind 键列的种类：优先 KeyColumns，其次所选列里的同名列，都没有按字符串（加引号最安全）。
func keyKind(req CopyRequest, names []string, k int, name string) string {
	if k < len(req.KeyColumns) && req.KeyColumns[k].Kind != "" {
		return req.KeyColumns[k].Kind
	}
	for j, n := range names {
		if n == name && j < len(req.Columns) && req.Columns[j].Kind != "" {
			return req.Columns[j].Kind
		}
	}
	return "string"
}

// keyRowsFromRows 在键列都在所选列里时，从行里取出键值。
func keyRowsFromRows(key, names []string, rows [][]any) [][]any {
	idx := make([]int, len(key))
	for i, k := range key {
		idx[i] = -1
		for j, n := range names {
			if n == k {
				idx[i] = j
				break
			}
		}
		if idx[i] < 0 {
			return nil
		}
	}
	out := make([][]any, len(rows))
	for i, r := range rows {
		kr := make([]any, len(key))
		for k, j := range idx {
			if j < len(r) {
				kr[k] = r[j]
			}
		}
		out[i] = kr
	}
	return out
}

// FilterFor 一个单元格作为 WHERE 条件片段（右键「按此值筛选」，网页版 filterFor）。
func FilterFor(col Column, v any, d Dialect) string {
	n := QuoteIdent(col.colName(), d)
	if v == nil {
		return n + " IS NULL"
	}
	return n + " = " + sqlLit(v, col.Kind, d)
}
