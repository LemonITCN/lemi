package conns

import (
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// AI 库表白名单的写法按驱动的数据模型解释（docs/spec.md §16.4，docs/drivers.md §2）：
//
//	MySQL / SQLite   库.表（SQLite 的库是 main）；只写库名表示整个库
//	PostgreSQL       数据库.模式.表；模式.表 = 默认数据库；只写模式名表示默认数据库里的整个模式
//	MongoDB          数据库.集合（集合名可以带点，按第一个点分开）；只写库名表示整个库
//	Redis            库号.键模式，例如 0.session:*（键模式区分大小写，* 可以匹配任何字符）；只写库号表示整个逻辑库
//	Elasticsearch    _.索引模式，也可以直接写索引模式（索引名可以带点，不按点拆分）
//
// 通配：* 任意多个字符，? 一个字符，[abc] / [a-z] / [^a] 字符组，\ 转义。除 Redis 键以外不区分大小写。
// 关系库（没有 catalog 层）沿用原来的 path.Match 规则（* 不跨越 /），行为与以前一致。

// Allow 是一个连接上的 AI 库表白名单。
type Allow struct {
	Patterns []string
	// Model 驱动的数据模型（driver.ModelXxx）。
	Model string
	// HasCatalogs 驱动有 catalog 层（PostgreSQL）。
	HasCatalogs bool
	// DefaultCatalog 连接设置里的默认 catalog（省略 catalog 的写法指它）。
	DefaultCatalog string
}

// AllowOf 取连接的白名单（按驱动解释写法）。
func (s *Service) AllowOf(c *Connection) Allow {
	a := Allow{Patterns: c.AIAllowList(), Model: driver.ModelRelational}
	if info, ok := s.Info(c); ok {
		a.Model, a.HasCatalogs = info.Model, info.HasCatalogs()
		if a.HasCatalogs {
			a.DefaultCatalog = s.DefaultCatalog(c)
		}
	}
	return a
}

// Empty 白名单为空（不限）。
func (a Allow) Empty() bool { return len(a.Patterns) == 0 }

type allowRule struct {
	catalog string // 空 = 默认 catalog
	db      string
	obj     string // 空 = 整个库
}

func (a Allow) legacy() bool { return a.Model == driver.ModelRelational && !a.HasCatalogs }

func (a Allow) parse(p string) allowRule {
	p = strings.TrimSpace(p)
	switch {
	case a.Model == driver.ModelSearch:
		if p == "_" || p == "_.*" || p == "*" {
			return allowRule{db: "_"}
		}
		return allowRule{db: "_", obj: strings.TrimPrefix(p, "_.")}
	case a.HasCatalogs:
		parts := strings.SplitN(p, ".", 3)
		switch len(parts) {
		case 3:
			return allowRule{catalog: parts[0], db: parts[1], obj: parts[2]}
		case 2:
			return allowRule{db: parts[0], obj: parts[1]}
		}
		return allowRule{db: parts[0]}
	}
	db, obj, ok := strings.Cut(p, ".")
	if !ok {
		return allowRule{db: db}
	}
	return allowRule{db: db, obj: obj}
}

func (a Allow) catalogOK(r allowRule, catalog string) bool {
	if !a.HasCatalogs {
		return true
	}
	want := r.catalog
	if want == "" {
		want = a.DefaultCatalog
	}
	if catalog == "" {
		catalog = a.DefaultCatalog
	}
	return GlobMatch(strings.ToLower(want), strings.ToLower(catalog))
}

func (a Allow) objOK(r allowRule, obj string) bool {
	if r.obj == "" || r.obj == "*" {
		return true
	}
	if a.Model == driver.ModelKeyValue {
		return GlobMatch(r.obj, obj) // Redis 键区分大小写
	}
	return GlobMatch(strings.ToLower(r.obj), strings.ToLower(obj))
}

// Table 白名单是否允许某个对象（表、集合、键、索引）。catalog 为空表示默认 catalog。
func (a Allow) Table(catalog, db, table string) bool {
	if len(a.Patterns) == 0 {
		return true
	}
	if a.legacy() {
		return AllowsTable(a.Patterns, db, table)
	}
	if a.Model == driver.ModelSearch {
		db = "_"
	}
	for _, p := range a.Patterns {
		r := a.parse(p)
		if a.catalogOK(r, catalog) && GlobMatch(strings.ToLower(r.db), strings.ToLower(db)) && a.objOK(r, table) {
			return true
		}
	}
	return false
}

// Database 白名单里是否有该库（第二级）的任何对象。
func (a Allow) Database(catalog, db string) bool {
	if len(a.Patterns) == 0 {
		return true
	}
	if a.legacy() {
		return AllowsDatabase(a.Patterns, db)
	}
	if a.Model == driver.ModelSearch {
		return db == "" || db == "_"
	}
	for _, p := range a.Patterns {
		r := a.parse(p)
		if a.catalogOK(r, catalog) && GlobMatch(strings.ToLower(r.db), strings.ToLower(db)) {
			return true
		}
	}
	return false
}

// Catalog 白名单里是否有该 catalog 的任何对象（只对有 catalog 层的驱动有意义）。
func (a Allow) Catalog(catalog string) bool {
	if len(a.Patterns) == 0 || !a.HasCatalogs {
		return true
	}
	for _, p := range a.Patterns {
		if a.catalogOK(a.parse(p), catalog) {
			return true
		}
	}
	return false
}

// GlobMatch 通配匹配：* 任意多个字符（含 / 与 .），? 一个字符，[abc] / [a-z] / [^a] 字符组，\ 转义下一个字符。
// 与 Redis 的 SCAN MATCH 写法相同。按 rune 比较，调用方负责大小写。
func GlobMatch(pattern, s string) bool {
	p, t := []rune(pattern), []rune(s)
	var pi, ti int
	starP, starT := -1, -1
	for ti < len(t) {
		if pi < len(p) {
			switch p[pi] {
			case '*':
				starP, starT = pi, ti
				pi++
				continue
			case '?':
				pi++
				ti++
				continue
			case '[':
				if ok, next, valid := matchClass(p, pi, t[ti]); valid {
					if ok {
						pi, ti = next, ti+1
						continue
					}
				} else if t[ti] == '[' { // 没有闭合的 [ 按普通字符
					pi++
					ti++
					continue
				}
			case '\\':
				if pi+1 < len(p) && p[pi+1] == t[ti] {
					pi += 2
					ti++
					continue
				}
			default:
				if p[pi] == t[ti] {
					pi++
					ti++
					continue
				}
			}
		}
		if starP >= 0 {
			pi = starP + 1
			starT++
			ti = starT
			continue
		}
		return false
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// matchClass 匹配 p[i] 开始的字符组。valid=false 表示没有闭合的 ]。
func matchClass(p []rune, i int, c rune) (ok bool, next int, valid bool) {
	j := i + 1
	neg := false
	if j < len(p) && (p[j] == '^' || p[j] == '!') {
		neg = true
		j++
	}
	first := true
	for j < len(p) && (first || p[j] != ']') {
		first = false
		lo := p[j]
		if lo == '\\' && j+1 < len(p) {
			j++
			lo = p[j]
		}
		hi := lo
		if j+2 < len(p) && p[j+1] == '-' && p[j+2] != ']' {
			hi = p[j+2]
			j += 2
		}
		if lo <= c && c <= hi {
			ok = true
		}
		j++
	}
	if j >= len(p) {
		return false, 0, false
	}
	return ok != neg, j + 1, true
}
