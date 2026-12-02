package postgres

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// typeInfo 是结果列的类型名与 kind。
type typeInfo struct {
	name string // 显示名：typname 大写，数组为 ELEM[]
	kind string
}

// typeCache 把 OID 解析成类型名（内置类型查 pgx 的类型表，其余在另一条池连接上查 pg_type 并缓存）。
type typeCache struct {
	mu     sync.Mutex
	byOID  map[uint32]typeInfo
	byName map[string]string // 显示名 → kind（ColumnKind 用）
	db     func() *sql.DB
	m      *pgtype.Map
}

func newTypeCache(db func() *sql.DB) *typeCache {
	return &typeCache{byOID: map[uint32]typeInfo{}, byName: map[string]string{}, db: db, m: pgtype.NewMap()}
}

func (tc *typeCache) put(oid uint32, ti typeInfo) typeInfo {
	tc.mu.Lock()
	tc.byOID[oid] = ti
	tc.byName[ti.name] = ti.kind
	tc.mu.Unlock()
	return ti
}

func (tc *typeCache) lookup(oid uint32) typeInfo {
	tc.mu.Lock()
	ti, ok := tc.byOID[oid]
	tc.mu.Unlock()
	if ok {
		return ti
	}
	if t, ok := tc.m.TypeForOID(oid); ok {
		name := t.Name
		if strings.HasPrefix(name, "_") {
			elem := strings.TrimPrefix(name, "_")
			return tc.put(oid, typeInfo{name: strings.ToUpper(elem) + "[]", kind: "array"})
		}
		return tc.put(oid, typeInfo{name: strings.ToUpper(name), kind: kindOf(name, "", "")})
	}
	// 枚举、域、扩展类型：查 pg_type（另一条连接，当前连接正在读结果）
	if tc.db != nil {
		if db := tc.db(); db != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var name, typtype, cat, baseName, baseCat string
			var elem uint32
			err := db.QueryRowContext(ctx, `SELECT t.typname, t.typtype::text, t.typcategory::text, COALESCE(b.typname, ''), COALESCE(b.typcategory::text, ''), t.typelem
				FROM pg_catalog.pg_type t LEFT JOIN pg_catalog.pg_type b ON b.oid = t.typbasetype WHERE t.oid = $1`, oid).
				Scan(&name, &typtype, &cat, &baseName, &baseCat, &elem)
			if err == nil {
				if cat == "A" && strings.HasPrefix(name, "_") {
					return tc.put(oid, typeInfo{name: strings.ToUpper(strings.TrimPrefix(name, "_")) + "[]", kind: "array"})
				}
				k := kindOf(name, typtype, cat)
				if typtype == "d" && baseName != "" {
					k = kindOf(baseName, "b", baseCat)
				}
				return tc.put(oid, typeInfo{name: strings.ToUpper(name), kind: k})
			}
		}
	}
	return typeInfo{name: "OID " + strconv.FormatUint(uint64(oid), 10), kind: "other"}
}

func (tc *typeCache) name(oid uint32) string { return tc.lookup(oid).name }

// kindByName 按显示名找 kind（解析过的类型）。
func (tc *typeCache) kindByName(name string) (string, bool) {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	k, ok := tc.byName[name]
	return k, ok
}

// kindOf 把类型名（pg_type.typname，或 format_type 的写法）归类为前端用的 kind。
// typtype / category 可空（来自 pg_type 时用于枚举、范围、组合类型与几何类型的判断）。
func kindOf(typname, typtype, category string) string {
	t := strings.ToLower(strings.TrimSpace(typname))
	if strings.HasSuffix(t, "[]") || strings.HasPrefix(t, "_") || category == "A" {
		return "array"
	}
	if i := strings.IndexByte(t, '('); i > 0 {
		t = strings.TrimSpace(t[:i])
	}
	switch typtype {
	case "e":
		return "enum"
	case "r", "m":
		return "range"
	case "c":
		return "other"
	}
	switch t {
	case "int2", "int4", "int8", "smallint", "integer", "bigint", "int", "oid", "xid", "xid8", "cid", "smallserial", "serial", "bigserial":
		return "int"
	case "numeric", "decimal":
		return "decimal"
	case "float4", "float8", "real", "double precision", "float":
		return "float"
	case "bool", "boolean":
		return "bool"
	case "varchar", "character varying", "bpchar", "char", "character", "name", "\"char\"", "uuid", "citext":
		return "string"
	case "text":
		return "text"
	case "bytea":
		return "binary"
	case "date":
		return "date"
	case "timestamp", "timestamptz", "timestamp without time zone", "timestamp with time zone":
		return "datetime"
	case "time", "timetz", "time without time zone", "time with time zone":
		return "time"
	case "interval":
		return "interval"
	case "json", "jsonb":
		return "json"
	case "point", "line", "lseg", "box", "path", "polygon", "circle":
		return "geometry"
	case "inet", "cidr", "macaddr", "macaddr8":
		return "inet"
	case "bit", "varbit", "bit varying":
		return "bit"
	case "int4range", "int8range", "numrange", "tsrange", "tstzrange", "daterange",
		"int4multirange", "int8multirange", "nummultirange", "tsmultirange", "tstzmultirange", "datemultirange":
		return "range"
	}
	switch category {
	case "N":
		return "decimal"
	case "S":
		return "string"
	case "D":
		return "datetime"
	case "G":
		return "geometry"
	case "I":
		return "inet"
	case "B":
		return "bool"
	case "R":
		return "range"
	}
	return "other"
}

// ColumnKind 实现 driver.SQLConn：结果列的类型名（大写）→ kind。
func (c *Conn) ColumnKind(t string) string {
	if k, ok := c.types.kindByName(strings.ToUpper(strings.TrimSpace(t))); ok {
		return k
	}
	return kindOf(t, "", "")
}
