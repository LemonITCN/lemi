package postgres

// 服务器监控与账号权限（docs/drivers/postgres.md §11、§12）。

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

func scanMaps(rows *sql.Rows) ([]map[string]any, error) {
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		m := map[string]any{}
		for i, c := range cols {
			if vals[i].Valid {
				m[c] = vals[i].String
			} else {
				m[c] = nil
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Processes pg_stat_activity。键与 MySQL 进程列表对齐（id、user、host、db、command、time、state、info），另带 PostgreSQL 字段。
func (c *Conn) Processes(ctx context.Context) ([]map[string]any, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT a.pid AS id, a.usename AS "user",
		CASE WHEN a.client_addr IS NOT NULL THEN host(a.client_addr) || ':' || a.client_port
		     WHEN a.backend_type = 'client backend' THEN 'local' ELSE '' END AS host,
		a.datname AS db,
		CASE WHEN a.backend_type = 'client backend' THEN COALESCE(a.state, '') ELSE a.backend_type END AS command,
		COALESCE(EXTRACT(EPOCH FROM now() - CASE WHEN a.state = 'active' THEN a.query_start ELSE COALESCE(a.state_change, a.backend_start) END)::bigint, 0) AS time,
		CASE WHEN a.wait_event IS NOT NULL THEN a.wait_event_type || ':' || a.wait_event ELSE '' END AS state,
		left(a.query, 2000) AS info,
		a.application_name, a.backend_type, a.xact_start, a.backend_start, a.query_start,
		array_to_string(pg_blocking_pids(a.pid), ',') AS blocked_by,
		a.pid = pg_backend_pid() AS self
		FROM pg_stat_activity a
		ORDER BY time DESC`)
	if err != nil {
		return nil, err
	}
	return scanMaps(rows)
}

// KillProcess 取消查询（pg_cancel_backend）或结束连接（pg_terminate_backend）。
func (c *Conn) KillProcess(ctx context.Context, id string, queryOnly bool) error {
	pid, err := strconv.ParseInt(id, 10, 32)
	if err != nil || pid <= 0 {
		return errors.New("进程 ID 不正确")
	}
	fn := "pg_terminate_backend"
	if queryOnly {
		fn = "pg_cancel_backend"
	}
	var ok bool
	if err := c.db.QueryRowContext(ctx, "SELECT "+fn+"($1)", int32(pid)).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return errors.New("没有权限或进程已结束")
	}
	return nil
}

// Status 指标（累计值或当前值），界面按相邻两次差值算速率。
func (c *Conn) Status(ctx context.Context) (map[string]string, error) {
	out := map[string]string{}
	var uptime, conns, active, idleTx, waiting, maxConn, commit, rollback, blksRead, blksHit, tupRet, tupFetch, tupIns, tupUpd, tupDel,
		deadlocks, tempFiles, tempBytes, conflicts, dbSize sql.NullString
	err := c.db.QueryRowContext(ctx, `SELECT EXTRACT(EPOCH FROM now() - pg_postmaster_start_time())::bigint,
		(SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend'),
		(SELECT count(*) FROM pg_stat_activity WHERE backend_type = 'client backend' AND state = 'active'),
		(SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%'),
		(SELECT count(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock'),
		current_setting('max_connections'),
		sum(xact_commit), sum(xact_rollback), sum(blks_read), sum(blks_hit), sum(tup_returned), sum(tup_fetched),
		sum(tup_inserted), sum(tup_updated), sum(tup_deleted), sum(deadlocks), sum(temp_files), sum(temp_bytes), sum(conflicts),
		pg_database_size(current_database())
		FROM pg_stat_database`).Scan(&uptime, &conns, &active, &idleTx, &waiting, &maxConn, &commit, &rollback, &blksRead, &blksHit, &tupRet, &tupFetch,
		&tupIns, &tupUpd, &tupDel, &deadlocks, &tempFiles, &tempBytes, &conflicts, &dbSize)
	if err != nil {
		return nil, err
	}
	for k, v := range map[string]sql.NullString{"uptime": uptime, "connections": conns, "active": active, "idle_in_transaction": idleTx, "waiting": waiting,
		"max_connections": maxConn, "xact_commit": commit, "xact_rollback": rollback, "blks_read": blksRead, "blks_hit": blksHit, "tup_returned": tupRet,
		"tup_fetched": tupFetch, "tup_inserted": tupIns, "tup_updated": tupUpd, "tup_deleted": tupDel, "deadlocks": deadlocks, "temp_files": tempFiles,
		"temp_bytes": tempBytes, "conflicts": conflicts, "db_size": dbSize} {
		out[k] = v.String
	}
	var rec bool
	if c.db.QueryRowContext(ctx, "SELECT pg_is_in_recovery()").Scan(&rec) == nil {
		out["in_recovery"] = map[bool]string{true: "t", false: "f"}[rec]
		if !rec {
			var wal sql.NullString
			if c.db.QueryRowContext(ctx, "SELECT pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint").Scan(&wal) == nil {
				out["wal_bytes"] = wal.String
			}
		}
	}
	out["server_version_num"] = strconv.Itoa(c.VersionNum())
	return out, nil
}

// Variables pg_settings：名称 → 值（带单位）。
func (c *Conn) Variables(ctx context.Context) (map[string]string, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT name, COALESCE(setting, '') || COALESCE(CASE WHEN unit IS NOT NULL AND unit <> '' THEN ' ' || unit END, '') FROM pg_settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if rows.Scan(&k, &v) == nil {
			out[k] = v
		}
	}
	return out, rows.Err()
}

// TableSizes 当前库按总大小排行。
func (c *Conn) TableSizes(ctx context.Context, limit int) ([]map[string]any, error) {
	if limit <= 0 || limit > 1000 {
		limit = 50
	}
	rows, err := c.db.QueryContext(ctx, `SELECT n.nspname AS db, c.relname AS name, COALESCE(am.amname, '') AS engine,
		GREATEST(c.reltuples, 0)::bigint AS rows_est, pg_table_size(c.oid) AS data_bytes, pg_indexes_size(c.oid) AS index_bytes,
		pg_total_relation_size(c.oid) AS total_bytes, s.n_dead_tup AS dead_rows,
		GREATEST(s.last_vacuum, s.last_autovacuum) AS last_vacuum, GREATEST(s.last_analyze, s.last_autoanalyze) AS last_analyze
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace LEFT JOIN pg_am am ON am.oid = c.relam
		LEFT JOIN pg_stat_all_tables s ON s.relid = c.oid
		WHERE c.relkind IN ('r', 'm') AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%'
		ORDER BY total_bytes DESC LIMIT `+strconv.Itoa(limit))
	if err != nil {
		return nil, err
	}
	return scanMaps(rows)
}

// SlowQueries pg_stat_statements（当前库装了该扩展时）。
func (c *Conn) SlowQueries(ctx context.Context, limit int) ([]map[string]any, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	var schema string
	if err := c.db.QueryRowContext(ctx, `SELECT n.nspname FROM pg_extension e JOIN pg_namespace n ON n.oid = e.extnamespace WHERE e.extname = 'pg_stat_statements'`).Scan(&schema); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("读取慢查询需要 pg_stat_statements：在 shared_preload_libraries 里加载它，并在当前数据库执行 CREATE EXTENSION pg_stat_statements")
		}
		return nil, err
	}
	total, mean, max := "s.total_exec_time", "s.mean_exec_time", "s.max_exec_time"
	if c.VersionNum() < 130000 {
		total, mean, max = "s.total_time", "s.mean_time", "s.max_time"
	}
	rows, err := c.db.QueryContext(ctx, `SELECT d.datname AS db, left(s.query, 2000) AS query, s.calls,
		round(`+total+`::numeric, 1) AS total_ms, round(`+mean+`::numeric, 2) AS avg_ms, round(`+max+`::numeric, 2) AS max_ms,
		s.rows AS rows_sent, s.shared_blks_hit + s.shared_blks_read AS rows_examined
		FROM `+QuoteIdent(schema)+`.pg_stat_statements s LEFT JOIN pg_database d ON d.oid = s.dbid
		ORDER BY `+total+` DESC LIMIT `+strconv.Itoa(limit))
	if err != nil {
		return nil, fmt.Errorf("读取 pg_stat_statements 失败（需要 pg_read_all_stats 角色或超级用户才能看到其他用户的语句）：%w", err)
	}
	return scanMaps(rows)
}

// ---------------- 账号与权限 ----------------

// Users 角色列表（不含 pg_ 开头的内置角色）。
func (c *Conn) Users(ctx context.Context) ([]driver.DBUser, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT r.rolname, r.rolcanlogin, r.rolsuper, r.rolcreatedb, r.rolcreaterole, r.rolreplication, r.rolbypassrls,
		r.rolinherit, r.rolconnlimit, COALESCE(r.rolvaliduntil::text, ''),
		COALESCE(to_json(ARRAY(SELECT g.rolname FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid WHERE m.member = r.oid ORDER BY g.rolname))::text, '[]')
		FROM pg_roles r WHERE r.rolname NOT LIKE 'pg\_%' ORDER BY r.rolname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []driver.DBUser
	for rows.Next() {
		var u driver.DBUser
		var login, super, createdb, createrole, repl, bypass, inherit bool
		var connLimit int
		var member string
		if err := rows.Scan(&u.User, &login, &super, &createdb, &createrole, &repl, &bypass, &inherit, &connLimit, &u.ValidUntil, &member); err != nil {
			return nil, err
		}
		u.Locked = !login
		for _, a := range []struct {
			on   bool
			name string
		}{{login, "LOGIN"}, {super, "SUPERUSER"}, {createdb, "CREATEDB"}, {createrole, "CREATEROLE"}, {repl, "REPLICATION"}, {bypass, "BYPASSRLS"}, {!inherit, "NOINHERIT"}} {
			if a.on {
				u.Attrs = append(u.Attrs, a.name)
			}
		}
		if connLimit >= 0 {
			u.Attrs = append(u.Attrs, "CONNECTION LIMIT "+strconv.Itoa(connLimit))
		}
		u.MemberOf = jsonStrings(member)
		out = append(out, u)
	}
	return out, rows.Err()
}

// Grants 角色在当前库的权限，拼成可执行的 GRANT 语句。
func (c *Conn) Grants(ctx context.Context, user, _ string) ([]string, error) {
	if user == "" {
		return nil, errors.New("请指定角色")
	}
	var out []string
	q := func(query string, args ...any) error {
		rows, err := c.db.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if rows.Scan(&s) == nil {
				out = append(out, s)
			}
		}
		return rows.Err()
	}
	who := QuoteIdent(user)
	// 成员关系
	if err := q(`SELECT 'GRANT ' || quote_ident(g.rolname) || ' TO ' || quote_ident(r.rolname) || CASE WHEN m.admin_option THEN ' WITH ADMIN OPTION' ELSE '' END
		FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid JOIN pg_roles r ON r.oid = m.member WHERE r.rolname = $1 ORDER BY g.rolname`, user); err != nil {
		return nil, err
	}
	// 数据库
	_ = q(`SELECT 'GRANT ' || string_agg(a.privilege_type, ', ' ORDER BY a.privilege_type) || ' ON DATABASE ' || quote_ident(d.datname) || ' TO ' || $2
		FROM pg_database d, aclexplode(d.datacl) a JOIN pg_roles r ON r.oid = a.grantee
		WHERE d.datname = current_database() AND r.rolname = $1 GROUP BY d.datname`, user, who)
	// 模式
	_ = q(`SELECT 'GRANT ' || string_agg(a.privilege_type, ', ' ORDER BY a.privilege_type) || ' ON SCHEMA ' || quote_ident(n.nspname) || ' TO ' || $2
		FROM pg_namespace n, aclexplode(n.nspacl) a JOIN pg_roles r ON r.oid = a.grantee
		WHERE r.rolname = $1 GROUP BY n.nspname ORDER BY n.nspname`, user, who)
	// 表、视图、序列
	_ = q(`SELECT 'GRANT ' || string_agg(a.privilege_type, ', ' ORDER BY a.privilege_type) || ' ON ' ||
		CASE WHEN c.relkind = 'S' THEN 'SEQUENCE ' ELSE 'TABLE ' END || quote_ident(n.nspname) || '.' || quote_ident(c.relname) || ' TO ' || $2 ||
		CASE WHEN bool_or(a.is_grantable) THEN ' WITH GRANT OPTION' ELSE '' END
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace, aclexplode(c.relacl) a JOIN pg_roles r ON r.oid = a.grantee
		WHERE r.rolname = $1 AND c.relkind IN ('r', 'p', 'v', 'm', 'f', 'S') GROUP BY n.nspname, c.relname, c.relkind ORDER BY n.nspname, c.relname`, user, who)
	// 列
	_ = q(`SELECT 'GRANT ' || a.privilege_type || ' (' || string_agg(quote_ident(att.attname), ', ' ORDER BY att.attnum) || ') ON TABLE ' ||
		quote_ident(n.nspname) || '.' || quote_ident(c.relname) || ' TO ' || $2
		FROM pg_attribute att JOIN pg_class c ON c.oid = att.attrelid JOIN pg_namespace n ON n.oid = c.relnamespace, aclexplode(att.attacl) a
		JOIN pg_roles r ON r.oid = a.grantee WHERE r.rolname = $1 GROUP BY n.nspname, c.relname, a.privilege_type ORDER BY n.nspname, c.relname`, user, who)
	// 函数
	_ = q(`SELECT 'GRANT EXECUTE ON ' || CASE WHEN p.prokind = 'p' THEN 'PROCEDURE ' ELSE 'FUNCTION ' END || quote_ident(n.nspname) || '.' || quote_ident(p.proname) ||
		'(' || pg_get_function_identity_arguments(p.oid) || ') TO ' || $2
		FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace, aclexplode(p.proacl) a JOIN pg_roles r ON r.oid = a.grantee
		WHERE r.rolname = $1 AND n.nspname NOT IN ('pg_catalog', 'information_schema') ORDER BY n.nspname, p.proname`, user, who)
	// 默认权限
	_ = q(`SELECT 'ALTER DEFAULT PRIVILEGES FOR ROLE ' || quote_ident(o.rolname) || COALESCE(' IN SCHEMA ' || quote_ident(n.nspname), '') || ' GRANT ' ||
		string_agg(a.privilege_type, ', ' ORDER BY a.privilege_type) || ' ON ' ||
		CASE d.defaclobjtype WHEN 'r' THEN 'TABLES' WHEN 'S' THEN 'SEQUENCES' WHEN 'f' THEN 'FUNCTIONS' WHEN 'T' THEN 'TYPES' WHEN 'n' THEN 'SCHEMAS' END || ' TO ' || $2
		FROM pg_default_acl d JOIN pg_roles o ON o.oid = d.defaclrole LEFT JOIN pg_namespace n ON n.oid = d.defaclnamespace, aclexplode(d.defaclacl) a
		JOIN pg_roles r ON r.oid = a.grantee WHERE r.rolname = $1 GROUP BY o.rolname, n.nspname, d.defaclobjtype`, user, who)
	return out, nil
}

var pgPrivWhitelist = map[string]bool{
	"ALL PRIVILEGES": true, "ALL": true, "SELECT": true, "INSERT": true, "UPDATE": true, "DELETE": true, "TRUNCATE": true, "REFERENCES": true,
	"TRIGGER": true, "USAGE": true, "CREATE": true, "CONNECT": true, "TEMPORARY": true, "TEMP": true, "EXECUTE": true, "MAINTAIN": true,
}

var roleAttrs = map[string]bool{
	"SUPERUSER": true, "NOSUPERUSER": true, "CREATEDB": true, "NOCREATEDB": true, "CREATEROLE": true, "NOCREATEROLE": true,
	"INHERIT": true, "NOINHERIT": true, "LOGIN": true, "NOLOGIN": true, "REPLICATION": true, "NOREPLICATION": true,
	"BYPASSRLS": true, "NOBYPASSRLS": true,
}

func pstr(p map[string]any, k string) string {
	if v, ok := p[k].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// scramVerifier 计算 SCRAM-SHA-256 口令校验值（与 psql 的 \password 相同：16 字节随机盐、4096 次迭代）。
func scramVerifier(password string) (string, error) {
	for _, r := range password {
		if r < 0x20 || r > 0x7e {
			return "", errors.New("口令请只用 ASCII 可见字符（服务器对非 ASCII 口令做 SASLprep 规范化，不同客户端可能不一致）")
		}
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	const iter = 4096
	salted, err := pbkdf2.Key(sha256.New, password, salt, iter, 32)
	if err != nil {
		return "", err
	}
	mac := func(key []byte, msg string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(msg))
		return h.Sum(nil)
	}
	clientKey := mac(salted, "Client Key")
	stored := sha256.Sum256(clientKey)
	serverKey := mac(salted, "Server Key")
	b64 := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", iter, b64(salt), b64(stored[:]), b64(serverKey)), nil
}

func passwordClause(pw string, min int) (string, error) {
	if len(pw) < min {
		return "", fmt.Errorf("口令至少 %d 位", min)
	}
	v, err := scramVerifier(pw)
	if err != nil {
		return "", err
	}
	return "PASSWORD " + QuoteString(v), nil
}

// UserSQL 生成角色操作语句（docs/drivers/postgres.md §12）。
// op：create | drop | password | lock | unlock | attrs | grant | revoke | member | unmember | readonly。
func (c *Conn) UserSQL(op string, p map[string]any) ([]string, error) {
	user := pstr(p, "user")
	if user == "" {
		return nil, errors.New("请填写角色名")
	}
	if len(user) > 63 {
		return nil, errors.New("角色名最多 63 个字符")
	}
	role := QuoteIdent(user)
	attrs := func() ([]string, error) {
		raw, _ := p["attrs"].([]any)
		var out []string
		for _, x := range raw {
			s := strings.ToUpper(strings.TrimSpace(fmt.Sprint(x)))
			if !roleAttrs[s] {
				return nil, fmt.Errorf("不支持的角色属性：%s", s)
			}
			out = append(out, s)
		}
		if n := pstr(p, "conn_limit"); n != "" {
			v, err := strconv.Atoi(n)
			if err != nil || v < -1 {
				return nil, errors.New("连接数上限不正确")
			}
			out = append(out, "CONNECTION LIMIT "+strconv.Itoa(v))
		}
		if vu := pstr(p, "valid_until"); vu != "" {
			out = append(out, "VALID UNTIL "+QuoteString(vu))
		}
		return out, nil
	}
	privs := func() (string, error) {
		raw, _ := p["privileges"].([]any)
		var out []string
		for _, x := range raw {
			s := strings.ToUpper(strings.TrimSpace(fmt.Sprint(x)))
			if !pgPrivWhitelist[s] {
				return "", fmt.Errorf("不支持的权限：%s", s)
			}
			out = append(out, s)
		}
		if len(out) == 0 {
			return "", errors.New("请至少选择一项权限")
		}
		return strings.Join(out, ", "), nil
	}
	target := func() (string, error) {
		obj := strings.ToLower(pstr(p, "object"))
		schema, table := pstr(p, "database"), pstr(p, "table")
		if obj == "" {
			switch {
			case schema == "" || schema == "*":
				obj = "database"
			case table == "" || table == "*":
				obj = "all_tables"
			default:
				obj = "table"
			}
		}
		need := func() error {
			if schema == "" || schema == "*" {
				return errors.New("请选择模式")
			}
			return nil
		}
		switch obj {
		case "database":
			return "DATABASE " + QuoteIdent(c.catalog), nil
		case "schema":
			return "SCHEMA " + QuoteIdent(schema), need()
		case "table", "sequence", "function":
			if err := need(); err != nil {
				return "", err
			}
			if table == "" {
				return "", errors.New("请选择对象")
			}
			name := QuoteIdent(schema) + "." + QuoteIdent(table)
			if obj == "function" {
				fn := table
				if i := strings.IndexByte(table, '('); i > 0 && strings.HasSuffix(table, ")") {
					args := table[i+1 : len(table)-1]
					if err := checkFragment("函数参数", args); err != nil || strings.ContainsAny(args, "'\";") {
						return "", errors.New("函数参数格式不正确")
					}
					fn = table[:i]
					name = QuoteIdent(schema) + "." + QuoteIdent(fn) + "(" + args + ")"
				}
				return "FUNCTION " + name, nil
			}
			return strings.ToUpper(obj) + " " + name, nil
		case "all_tables":
			return "ALL TABLES IN SCHEMA " + QuoteIdent(schema), need()
		case "all_sequences":
			return "ALL SEQUENCES IN SCHEMA " + QuoteIdent(schema), need()
		case "all_functions":
			return "ALL FUNCTIONS IN SCHEMA " + QuoteIdent(schema), need()
		}
		return "", fmt.Errorf("不支持的授权对象 %q", obj)
	}
	switch op {
	case "create":
		pw, err := passwordClause(pstr(p, "password"), 8)
		if err != nil {
			return nil, err
		}
		as, err := attrs()
		if err != nil {
			return nil, err
		}
		hasLogin := false
		for _, a := range as {
			if a == "LOGIN" || a == "NOLOGIN" {
				hasLogin = true
			}
		}
		if !hasLogin {
			as = append([]string{"LOGIN"}, as...)
		}
		return []string{"CREATE ROLE " + role + " WITH " + strings.Join(as, " ") + " " + pw}, nil
	case "drop":
		return []string{"DROP ROLE " + role}, nil
	case "password":
		pw, err := passwordClause(pstr(p, "password"), 8)
		if err != nil {
			return nil, err
		}
		return []string{"ALTER ROLE " + role + " WITH " + pw}, nil
	case "lock":
		return []string{"ALTER ROLE " + role + " NOLOGIN"}, nil
	case "unlock":
		return []string{"ALTER ROLE " + role + " LOGIN"}, nil
	case "attrs":
		as, err := attrs()
		if err != nil {
			return nil, err
		}
		if len(as) == 0 {
			return nil, errors.New("请选择要修改的属性")
		}
		return []string{"ALTER ROLE " + role + " WITH " + strings.Join(as, " ")}, nil
	case "member", "unmember":
		g := pstr(p, "role")
		if g == "" {
			return nil, errors.New("请选择角色")
		}
		if op == "member" {
			s := "GRANT " + QuoteIdent(g) + " TO " + role
			if b, _ := p["with_admin"].(bool); b {
				s += " WITH ADMIN OPTION"
			}
			return []string{s}, nil
		}
		return []string{"REVOKE " + QuoteIdent(g) + " FROM " + role}, nil
	case "grant", "revoke":
		pv, err := privs()
		if err != nil {
			return nil, err
		}
		t, err := target()
		if err != nil {
			return nil, err
		}
		if op == "grant" {
			s := "GRANT " + pv + " ON " + t + " TO " + role
			if b, _ := p["with_grant"].(bool); b {
				s += " WITH GRANT OPTION"
			}
			return []string{s}, nil
		}
		return []string{"REVOKE " + pv + " ON " + t + " FROM " + role}, nil
	case "readonly":
		pw, err := passwordClause(pstr(p, "password"), 12)
		if err != nil {
			return nil, err
		}
		out := []string{"CREATE ROLE " + role + " WITH LOGIN " + pw, "GRANT CONNECT ON DATABASE " + QuoteIdent(c.catalog) + " TO " + role}
		schema := pstr(p, "database")
		if schema == "" || schema == "*" {
			if c.VersionNum() < 140000 {
				return nil, errors.New("PostgreSQL 14 以下请选择一个模式（全部模式的只读需要 14+ 的 pg_read_all_data）")
			}
			return append(out, "GRANT pg_read_all_data TO "+role), nil
		}
		s := QuoteIdent(schema)
		return append(out,
			"GRANT USAGE ON SCHEMA "+s+" TO "+role,
			"GRANT SELECT ON ALL TABLES IN SCHEMA "+s+" TO "+role,
			"GRANT SELECT ON ALL SEQUENCES IN SCHEMA "+s+" TO "+role,
			"ALTER DEFAULT PRIVILEGES IN SCHEMA "+s+" GRANT SELECT ON TABLES TO "+role,
			"ALTER DEFAULT PRIVILEGES IN SCHEMA "+s+" GRANT SELECT ON SEQUENCES TO "+role,
		), nil
	}
	return nil, fmt.Errorf("未知操作 %q", op)
}

var (
	_ driver.SQLConn       = (*Conn)(nil)
	_ driver.Monitor       = (*Conn)(nil)
	_ driver.UserAdmin     = (*Conn)(nil)
	_ driver.NetworkDriver = (*Driver)(nil)
)
