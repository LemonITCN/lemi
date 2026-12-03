package sqldump

import (
	"bytes"
	"strings"
)

// PGDumpObserver 边写边读 PostgreSQL 的 plain 转储（pg_dump 的输出，或 Lemi 的 COPY 格式文件），统计每张表 COPY 段的行数与
// 内容哈希，算法与 TableChecksum 相同：pg_dump 在同样的会话设置下导出时（TimeZone=UTC、bytea_output=hex，pg_dump 自己设
// DateStyle=ISO、IntervalStyle=postgres、extra_float_digits=3），哈希与还原后 TableChecksum 算出的一致，官方工具的备份也能逐表
// 比对内容。它只读不改，可以作为 io.MultiWriter 的一路；COPY 目标没写模式时按最近的 SET search_path 取模式。
type PGDumpObserver struct {
	// OnTable 开始一张表的数据；OnRows 新读到的行数（每 1000 行与每段结束时各报一次）。
	OnTable func(schema, table string)
	OnRows  func(n int64)

	line    []byte
	inCopy  bool
	noCols  bool
	cur     *pgObsTable
	pending int64
	path    string
	order   []*pgObsTable
	byKey   map[string]*pgObsTable
	fields  [][]byte
	scratch []byte
}

type pgObsTable struct {
	schema, name string
	h            rowHasher
}

// NewPGDumpObserver 新建观察器。
func NewPGDumpObserver() *PGDumpObserver { return &PGDumpObserver{byKey: map[string]*pgObsTable{}} }

// Write 实现 io.Writer（按行处理，跨块的行先缓存起来）。
func (o *PGDumpObserver) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			o.line = append(o.line, p...)
			break
		}
		if len(o.line) > 0 {
			o.line = append(o.line, p[:i]...)
			o.handle(o.line)
			o.line = o.line[:0]
		} else {
			o.handle(p[:i])
		}
		p = p[i+1:]
	}
	return n, nil
}

func (o *PGDumpObserver) flushRows() {
	if o.pending > 0 && o.OnRows != nil {
		o.OnRows(o.pending)
	}
	o.pending = 0
}

func (o *PGDumpObserver) handle(line []byte) {
	if o.inCopy {
		if len(line) == 2 && line[0] == '\\' && line[1] == '.' {
			o.inCopy = false
			o.flushRows()
			return
		}
		if o.noCols {
			o.cur.h.reset()
			o.cur.h.endRow()
		} else {
			o.fields, o.scratch = copyFields(line, o.fields, o.scratch)
			hashCopyRow(&o.cur.h, o.fields)
		}
		o.pending++
		if o.pending >= 1000 {
			o.flushRows()
		}
		return
	}
	line = bytes.TrimRight(line, "\r")
	switch {
	case bytes.HasPrefix(line, []byte("COPY ")) && bytes.HasSuffix(line, []byte(" FROM stdin;")):
		schema, table, rest, ok := parseQualified(string(line[len("COPY "):]))
		if !ok {
			return
		}
		if schema == "" {
			schema = o.path
		}
		key := schema + "\x00" + table
		t := o.byKey[key]
		if t == nil {
			t = &pgObsTable{schema: schema, name: table}
			o.byKey[key] = t
			o.order = append(o.order, t)
		}
		o.cur, o.inCopy = t, true
		o.noCols = !strings.HasPrefix(strings.TrimSpace(rest), "(")
		if o.OnTable != nil {
			o.OnTable(schema, table)
		}
	case bytes.HasPrefix(line, []byte("SET search_path = ")):
		// SET search_path = "app", pg_catalog;：第一个名字是当前模式
		first, _, _ := strings.Cut(string(line[len("SET search_path = "):]), ",")
		if _, name, _, ok := parseQualified(strings.TrimSuffix(strings.TrimSpace(first), ";")); ok {
			o.path = name
		}
	}
}

// parseQualified 解析 名字 或 模式.名字（标识符可带双引号）：返回模式（可空）、名字与剩下的文本。
func parseQualified(s string) (schema, name, rest string, ok bool) {
	first, rest, ok := parseIdent(s)
	if !ok {
		return "", "", s, false
	}
	if strings.HasPrefix(rest, ".") {
		second, rest2, ok2 := parseIdent(rest[1:])
		if !ok2 {
			return "", "", s, false
		}
		return first, second, rest2, true
	}
	return "", first, rest, true
}

func parseIdent(s string) (string, string, bool) {
	if s == "" {
		return "", s, false
	}
	if s[0] == '"' {
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '"' {
				if i+1 < len(s) && s[i+1] == '"' {
					b.WriteByte('"')
					i++
					continue
				}
				return b.String(), s[i+1:], true
			}
			b.WriteByte(s[i])
		}
		return "", s, false
	}
	i := 0
	for i < len(s) && s[i] != '.' && s[i] != ' ' && s[i] != '(' && s[i] != ',' && s[i] != ';' {
		i++
	}
	if i == 0 {
		return "", s, false
	}
	return s[:i], s[i:], true
}

// Manifest 每个模式里每张表的行数与内容哈希（按第一次出现的顺序）。
func (o *PGDumpObserver) Manifest() []DBManifest {
	var out []DBManifest
	idx := map[string]int{}
	for _, t := range o.order {
		i, ok := idx[t.schema]
		if !ok {
			i = len(out)
			idx[t.schema] = i
			out = append(out, DBManifest{Name: t.schema})
		}
		out[i].Tables = append(out[i].Tables, TableManifest{Name: t.name, Rows: t.h.rows, Hash: t.h.String()})
	}
	return out
}
