package postgres

// 通用监控与账号（docs/drivers.md §12.9，docs/drivers/postgres.md §11、§12）：驱动给出分区与账号页的元数据，
// 界面按元数据通用渲染（不走 MySQL 专用的 Monitor / UserAdmin）。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

var monitorSections = []driver.MonitorSection{
	{ID: "processes", Label: "会话", LabelEN: "Sessions", Kind: driver.MonitorTable, RefreshSec: 5, Manage: true, RowKey: "id",
		Actions: []driver.MonitorAction{
			{ID: "cancel", Label: "取消查询", LabelEN: "Cancel query"},
			{ID: "terminate", Label: "断开连接", LabelEN: "Terminate session", Danger: true},
		},
		Help:   "pg_stat_activity：全部会话与后台进程。取消查询用 pg_cancel_backend，断开连接用 pg_terminate_backend（需要超级用户、同一角色或 pg_signal_backend）。",
		HelpEN: "pg_stat_activity: all sessions and background processes. Cancel uses pg_cancel_backend, terminate uses pg_terminate_backend."},
	{ID: "status", Label: "状态", LabelEN: "Status", Kind: driver.MonitorMetrics, RefreshSec: 5,
		Metrics: []driver.MetricDef{
			{Key: "xact_commit", Label: "提交/秒", LabelEN: "Commits/s", Unit: "ops", Rate: true, Chart: "xact"},
			{Key: "xact_rollback", Label: "回滚/秒", LabelEN: "Rollbacks/s", Unit: "ops", Rate: true, Chart: "xact"},
			{Key: "tup_read", Label: "读取行/秒", LabelEN: "Rows read/s", Unit: "ops", Rate: true, Chart: "rows"},
			{Key: "tup_written", Label: "写入行/秒", LabelEN: "Rows written/s", Unit: "ops", Rate: true, Chart: "rows"},
			{Key: "connections", Label: "连接数", LabelEN: "Connections", Unit: "count", Chart: "conns"},
			{Key: "active", Label: "活动连接", LabelEN: "Active", Unit: "count", Chart: "conns"},
			{Key: "cache_hit_pct", Label: "缓存命中率", LabelEN: "Cache hit ratio", Unit: "percent"},
			{Key: "temp_bytes", Label: "临时文件写入", LabelEN: "Temp file bytes/s", Unit: "bytes_rate", Rate: true},
			{Key: "deadlocks", Label: "死锁/秒", LabelEN: "Deadlocks/s", Unit: "ops", Rate: true},
			{Key: "wal_bytes", Label: "WAL 写入", LabelEN: "WAL bytes/s", Unit: "bytes_rate", Rate: true},
		},
		Help: "pg_stat_database 全部数据库的累计值，界面按相邻两次取样算每秒速率；缓存命中率是统计重置以来的 blks_hit / (blks_hit + blks_read)；" +
			"WAL 写入只在主库有。下面「全部值」里有 uptime、max_connections、idle_in_transaction、waiting（等锁）、db_size（当前库）等。",
		HelpEN: "Cumulative counters from pg_stat_database (all databases); rates are computed from consecutive samples. Cache hit ratio is since the last stats reset."},
	{ID: "variables", Label: "设置", LabelEN: "Settings", Kind: driver.MonitorKV, Help: "pg_settings：当前会话看到的全部设置（带单位）。", HelpEN: "pg_settings with units."},
	{ID: "sizes", Label: "表大小", LabelEN: "Table sizes", Kind: driver.MonitorTable,
		Help: "当前数据库里表与物化视图按 pg_total_relation_size 排行（含索引与 TOAST）。", HelpEN: "Tables and materialized views in the current database by total size."},
	{ID: "slow", Label: "慢查询", LabelEN: "Slow queries", Kind: driver.MonitorTable, Manage: true,
		Help: "pg_stat_statements 按总耗时排行：需要在 shared_preload_libraries 里加载它并在当前数据库 CREATE EXTENSION pg_stat_statements；" +
			"看其他角色的语句需要 pg_read_all_stats。", HelpEN: "pg_stat_statements by total time (needs the extension loaded and created)."},
}

// MonitorSections 实现 driver.MonitorProvider。
func (c *Conn) MonitorSections(ctx context.Context) ([]driver.MonitorSection, error) {
	out := make([]driver.MonitorSection, len(monitorSections))
	copy(out, monitorSections)
	return out, nil
}

func col(key, label, en, kind string) driver.MonitorColumn {
	return driver.MonitorColumn{Key: key, Label: label, LabelEN: en, Kind: kind}
}

var (
	processColumns = []driver.MonitorColumn{
		col("id", "PID", "PID", "int"), col("user", "用户", "User", "string"), col("host", "客户端", "Client", "string"), col("db", "数据库", "Database", "string"),
		col("command", "状态", "State", "string"), col("time", "时长（秒）", "Time (s)", "int"), col("state", "等待", "Wait", "string"),
		col("info", "语句", "Query", "text"), col("application_name", "应用", "Application", "string"), col("backend_type", "进程类型", "Backend type", "string"),
		col("blocked_by", "被阻塞于", "Blocked by", "string"), col("xact_start", "事务开始", "Transaction start", "datetime"),
	}
	sizeColumns = []driver.MonitorColumn{
		col("db", "模式", "Schema", "string"), col("name", "表", "Table", "string"), col("engine", "访问方法", "Access method", "string"),
		col("rows_est", "估计行数", "Rows (est.)", "int"), col("data_bytes", "数据", "Data", "bytes"), col("index_bytes", "索引", "Indexes", "bytes"),
		col("total_bytes", "合计", "Total", "bytes"), col("dead_rows", "死元组", "Dead rows", "int"),
		col("last_vacuum", "最近清理", "Last vacuum", "datetime"), col("last_analyze", "最近分析", "Last analyze", "datetime"),
	}
	slowColumns = []driver.MonitorColumn{
		col("db", "数据库", "Database", "string"), col("query", "语句", "Query", "text"), col("calls", "次数", "Calls", "int"),
		col("total_ms", "总耗时", "Total", "ms"), col("avg_ms", "平均", "Mean", "ms"), col("max_ms", "最长", "Max", "ms"),
		col("rows_sent", "返回行数", "Rows", "int"), col("rows_examined", "读取块数", "Blocks read", "int"),
	}
)

// MonitorData 实现 driver.MonitorProvider。
func (c *Conn) MonitorData(ctx context.Context, section string, q map[string]string) (*driver.MonitorData, error) {
	limit, _ := strconv.Atoi(q["limit"])
	switch section {
	case "processes":
		rows, err := c.processes(ctx)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			delete(r, "self")
			delete(r, "query_start")
			delete(r, "backend_start")
		}
		return &driver.MonitorData{Columns: processColumns, Rows: rows}, nil
	case "status":
		v, err := c.status(ctx)
		if err != nil {
			return nil, err
		}
		n := func(k string) float64 { f, _ := strconv.ParseFloat(v[k], 64); return f }
		sum := func(keys ...string) string {
			t := 0.0
			for _, k := range keys {
				t += n(k)
			}
			return strconv.FormatFloat(t, 'f', -1, 64)
		}
		v["tup_read"] = sum("tup_returned", "tup_fetched")
		v["tup_written"] = sum("tup_inserted", "tup_updated", "tup_deleted")
		if hit, read := n("blks_hit"), n("blks_read"); hit+read > 0 {
			v["cache_hit_pct"] = strconv.FormatFloat(math.Round(hit/(hit+read)*10000)/100, 'f', -1, 64)
		}
		return &driver.MonitorData{Values: v}, nil
	case "variables":
		v, err := c.variables(ctx)
		if err != nil {
			return nil, err
		}
		return &driver.MonitorData{Values: v}, nil
	case "sizes":
		rows, err := c.tableSizes(ctx, limit)
		if err != nil {
			return nil, err
		}
		return &driver.MonitorData{Columns: sizeColumns, Rows: rows}, nil
	case "slow":
		rows, err := c.slowQueries(ctx, limit)
		if err != nil {
			return nil, err
		}
		return &driver.MonitorData{Columns: slowColumns, Rows: rows}, nil
	}
	return nil, driver.ErrUnsupported
}

// MonitorAction 实现 driver.MonitorProvider：取消查询或断开会话。
func (c *Conn) MonitorAction(ctx context.Context, section, action, id string) error {
	if section != "processes" {
		return driver.ErrUnsupported
	}
	switch action {
	case "cancel":
		return c.killProcess(ctx, id, true)
	case "terminate":
		return c.killProcess(ctx, id, false)
	}
	return driver.ErrUnsupported
}

// ---------------- 账号 ----------------

var keepYesNo = []driver.Option{{Value: "", Label: "不变"}, {Value: "yes", Label: "是"}, {Value: "no", Label: "否"}}

// roleAttrFields 角色属性：表单字段键 → 属性关键字（否定写 NO 前缀）。
var roleAttrFields = []struct{ key, attr, label, en string }{
	{"login", "LOGIN", "可以登录", "Can log in"},
	{"superuser", "SUPERUSER", "超级用户", "Superuser"},
	{"createdb", "CREATEDB", "可以建库", "Create databases"},
	{"createrole", "CREATEROLE", "可以建角色", "Create roles"},
	{"replication", "REPLICATION", "复制", "Replication"},
	{"bypassrls", "BYPASSRLS", "绕过行级安全", "Bypass RLS"},
	{"inherit", "INHERIT", "继承所属角色的权限", "Inherit"},
}

func accountsInfo() *driver.AccountsInfo {
	f := func(key, label, en, typ string, req bool) driver.FormField {
		return driver.FormField{Key: key, Label: label, LabelEN: en, Type: typ, Required: req}
	}
	createFields := []driver.FormField{f("user", "角色名", "Role name", "text", true), f("password", "口令", "Password", "password", true)}
	for _, a := range roleAttrFields {
		ff := f(a.key, a.label, a.en, "bool", false)
		if a.key == "login" || a.key == "inherit" {
			ff.Default = true
		}
		createFields = append(createFields, ff)
	}
	createFields = append(createFields,
		driver.FormField{Key: "conn_limit", Label: "连接数上限（留空为不限）", LabelEN: "Connection limit", Type: "number"},
		driver.FormField{Key: "valid_until", Label: "口令有效期至", LabelEN: "Password valid until", Type: "text", Placeholder: "2027-12-31"})
	attrFields := []driver.FormField{}
	for _, a := range roleAttrFields {
		attrFields = append(attrFields, driver.FormField{Key: a.key, Label: a.label, LabelEN: a.en, Type: "select", Default: "", Options: keepYesNo})
	}
	attrFields = append(attrFields,
		driver.FormField{Key: "conn_limit", Label: "连接数上限（-1 为不限，留空不变）", LabelEN: "Connection limit (-1 = unlimited)", Type: "number"},
		driver.FormField{Key: "valid_until", Label: "口令有效期至（infinity 为永久，留空不变）", LabelEN: "Password valid until", Type: "text"})
	objects := []driver.Option{
		{Value: "all_tables", Label: "模式里的全部表"}, {Value: "table", Label: "一张表或视图"}, {Value: "schema", Label: "模式"},
		{Value: "database", Label: "当前数据库"}, {Value: "all_sequences", Label: "模式里的全部序列"}, {Value: "sequence", Label: "一个序列"},
		{Value: "all_functions", Label: "模式里的全部函数"}, {Value: "function", Label: "一个函数（名字(参数类型)）"},
	}
	grantFields := []driver.FormField{
		{Key: "privileges", Label: "权限（逗号分隔）", LabelEN: "Privileges (comma separated)", Type: "text", Required: true, Placeholder: "SELECT, INSERT, UPDATE 或 ALL PRIVILEGES"},
		{Key: "object", Label: "对象", LabelEN: "Object", Type: "select", Default: "all_tables", Options: objects},
		{Key: "database", Label: "模式", LabelEN: "Schema", Type: "text", Placeholder: "public"},
		{Key: "table", Label: "对象名", LabelEN: "Object name", Type: "text", ShowIf: map[string][]string{"object": {"table", "sequence", "function"}}},
	}
	return &driver.AccountsInfo{
		Title: "角色", TitleEN: "Roles",
		Columns: []driver.MonitorColumn{
			col("user", "角色", "Role", "string"), col("login", "可以登录", "Login", "bool"), col("superuser", "超级用户", "Superuser", "bool"),
			col("createdb", "建库", "Create DB", "bool"), col("createrole", "建角色", "Create role", "bool"), col("replication", "复制", "Replication", "bool"),
			col("bypassrls", "绕过行级安全", "Bypass RLS", "bool"), col("conn_limit", "连接数上限", "Connection limit", "int"),
			col("valid_until", "口令有效期至", "Valid until", "string"), col("member_of", "所属角色", "Member of", "string"),
		},
		Key: []string{"user"},
		Ops: []driver.AccountOp{
			{ID: "create", Label: "新建角色", LabelEN: "New role", Scope: "list", Fields: createFields},
			{ID: "readonly", Label: "一键只读角色", LabelEN: "Read-only role", Scope: "list", Fields: []driver.FormField{
				f("user", "角色名", "Role name", "text", true), f("password", "口令（至少 12 位）", "Password (12+ chars)", "password", true),
				{Key: "database", Label: "模式（留空或 * 为全部模式，需要 14+）", LabelEN: "Schema (empty or * = all, PG 14+)", Type: "text", Placeholder: "public"},
			}},
			{ID: "grant", Label: "授权", LabelEN: "Grant", Scope: "row", Fields: append(append([]driver.FormField{}, grantFields...),
				driver.FormField{Key: "with_grant", Label: "允许转授（WITH GRANT OPTION）", LabelEN: "With grant option", Type: "bool"})},
			{ID: "revoke", Label: "回收权限", LabelEN: "Revoke", Scope: "row", Fields: grantFields},
			{ID: "member", Label: "加入角色", LabelEN: "Grant role", Scope: "row", Fields: []driver.FormField{
				f("role", "角色", "Role", "text", true), f("with_admin", "允许管理成员（WITH ADMIN OPTION）", "With admin option", "bool", false)}},
			{ID: "unmember", Label: "退出角色", LabelEN: "Revoke role", Scope: "row", Fields: []driver.FormField{f("role", "角色", "Role", "text", true)}},
			{ID: "attrs", Label: "修改属性", LabelEN: "Change attributes", Scope: "row", Fields: attrFields},
			{ID: "password", Label: "改口令", LabelEN: "Change password", Scope: "row", Fields: []driver.FormField{f("password", "新口令", "New password", "password", true)}},
			{ID: "lock", Label: "禁止登录", LabelEN: "Disable login", Scope: "row"},
			{ID: "unlock", Label: "允许登录", LabelEN: "Enable login", Scope: "row"},
			{ID: "drop", Label: "删除角色", LabelEN: "Drop role", Scope: "row", Danger: true},
		},
	}
}

// AccountsInfo 实现 driver.AccountAdmin。
func (c *Conn) AccountsInfo(ctx context.Context) (*driver.AccountsInfo, error) {
	return accountsInfo(), nil
}

// ListAccounts 实现 driver.AccountAdmin：角色列表（不含 pg_ 开头的内置角色）。
func (c *Conn) ListAccounts(ctx context.Context) ([]map[string]any, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT r.rolname, r.rolcanlogin, r.rolsuper, r.rolcreatedb, r.rolcreaterole, r.rolreplication, r.rolbypassrls,
		r.rolinherit, r.rolconnlimit, COALESCE(r.rolvaliduntil::text, ''),
		COALESCE((SELECT string_agg(g.rolname, ', ' ORDER BY g.rolname) FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid WHERE m.member = r.oid), '')
		FROM pg_roles r WHERE r.rolname NOT LIKE 'pg\_%' ORDER BY r.rolname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var name, valid, member string
		var login, super, createdb, createrole, repl, bypass, inherit bool
		var limit int
		if err := rows.Scan(&name, &login, &super, &createdb, &createrole, &repl, &bypass, &inherit, &limit, &valid, &member); err != nil {
			return nil, err
		}
		m := map[string]any{"user": name, "login": login, "superuser": super, "createdb": createdb, "createrole": createrole, "replication": repl,
			"bypassrls": bypass, "inherit": inherit, "conn_limit": nil, "valid_until": valid, "member_of": member}
		if limit >= 0 {
			m["conn_limit"] = limit
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AccountDetail 实现 driver.AccountAdmin：角色属性与在当前数据库里的授权（可执行的 GRANT 语句）。
func (c *Conn) AccountDetail(ctx context.Context, key map[string]string) (*driver.AccountDetail, error) {
	user := strings.TrimSpace(key["user"])
	if user == "" {
		return nil, errors.New("请指定角色")
	}
	var attrs, member string
	err := c.db.QueryRowContext(ctx, `SELECT concat_ws(' ',
			CASE WHEN r.rolcanlogin THEN 'LOGIN' ELSE 'NOLOGIN' END, CASE WHEN r.rolsuper THEN 'SUPERUSER' END,
			CASE WHEN r.rolcreatedb THEN 'CREATEDB' END, CASE WHEN r.rolcreaterole THEN 'CREATEROLE' END,
			CASE WHEN r.rolreplication THEN 'REPLICATION' END, CASE WHEN r.rolbypassrls THEN 'BYPASSRLS' END,
			CASE WHEN NOT r.rolinherit THEN 'NOINHERIT' END,
			CASE WHEN r.rolconnlimit >= 0 THEN 'CONNECTION LIMIT ' || r.rolconnlimit END,
			CASE WHEN r.rolvaliduntil IS NOT NULL THEN 'VALID UNTIL ' || quote_literal(r.rolvaliduntil::text) END),
		COALESCE((SELECT string_agg(g.rolname, ', ' ORDER BY g.rolname) FROM pg_auth_members m JOIN pg_roles g ON g.oid = m.roleid WHERE m.member = r.oid), '')
		FROM pg_roles r WHERE r.rolname = $1`, user).Scan(&attrs, &member)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, driver.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	lines := []string{"-- 角色属性：" + attrs}
	if member != "" {
		lines = append(lines, "-- 所属角色："+member)
	}
	grants, err := c.grants(ctx, user)
	if err != nil {
		return nil, err
	}
	lines = append(lines, fmt.Sprintf("-- 在数据库 %s 里的授权（%d 条）：", c.catalog, len(grants)))
	for _, g := range grants {
		lines = append(lines, g+";")
	}
	return &driver.AccountDetail{Language: "sql:postgres", Lines: lines}, nil
}

var rePasswordLit = regexp.MustCompile(`(?i)\bPASSWORD\s+'(?:[^']|'')*'`)

// maskPassword 把语句里的口令（SCRAM 校验值或明文）换成星号，用于预览与审计。
func maskPassword(s string) string { return rePasswordLit.ReplaceAllString(s, "PASSWORD '******'") }

// PlanAccount 实现 driver.AccountAdmin：按表单生成角色语句（预览文本里口令打码），逐条执行。
func (c *Conn) PlanAccount(ctx context.Context, op string, params map[string]any) (*driver.Plan, error) {
	p, err := accountParams(op, params)
	if err != nil {
		return nil, err
	}
	stmts, err := c.userSQL(op, p)
	if err != nil {
		return nil, err
	}
	plan := &driver.Plan{Atomic: len(stmts) == 1}
	for _, st := range stmts {
		st := st
		plan.Steps = append(plan.Steps, driver.PlanStep{Text: maskPassword(st), Run: func(ctx context.Context) error {
			_, err := c.db.ExecContext(ctx, st)
			return err
		}})
	}
	if op == "drop" {
		plan.Warnings = append(plan.Warnings, "角色拥有对象或在其他数据库里有授权时删除会失败：先用 REASSIGN OWNED BY / DROP OWNED BY 处理（每个数据库各执行一次）。")
	}
	return plan, nil
}

// accountParams 把通用账号页的表单值转成 userSQL 的参数（属性、权限列表等）。
func accountParams(op string, in map[string]any) (map[string]any, error) {
	str := func(k string) string {
		switch v := in[k].(type) {
		case string:
			return strings.TrimSpace(v)
		case float64:
			return strconv.FormatFloat(v, 'f', -1, 64)
		case int:
			return strconv.Itoa(v)
		case nil:
			return ""
		}
		return strings.TrimSpace(fmt.Sprint(in[k]))
	}
	truthy := func(k string) bool {
		switch v := in[k].(type) {
		case bool:
			return v
		case string:
			return v == "true" || v == "yes" || v == "1"
		}
		return false
	}
	out := map[string]any{"user": str("user")}
	for _, k := range []string{"password", "database", "table", "object", "role", "valid_until"} {
		if v := str(k); v != "" {
			out[k] = v
		}
	}
	if v := str("conn_limit"); v != "" {
		out["conn_limit"] = v
	}
	out["with_grant"] = truthy("with_grant")
	out["with_admin"] = truthy("with_admin")
	switch op {
	case "create":
		var attrs []any
		for _, a := range roleAttrFields {
			on := truthy(a.key)
			if _, set := in[a.key]; !set && (a.key == "login" || a.key == "inherit") {
				on = true
			}
			switch {
			case on && a.key != "inherit":
				attrs = append(attrs, a.attr)
			case !on && (a.key == "login" || a.key == "inherit"):
				attrs = append(attrs, "NO"+a.attr)
			}
		}
		out["attrs"] = attrs
	case "attrs":
		var attrs []any
		for _, a := range roleAttrFields {
			switch str(a.key) {
			case "yes", "true":
				attrs = append(attrs, a.attr)
			case "no", "false":
				attrs = append(attrs, "NO"+a.attr)
			}
		}
		out["attrs"] = attrs
	case "grant", "revoke":
		var privs []any
		for _, x := range strings.Split(str("privileges"), ",") {
			if x = strings.Join(strings.Fields(x), " "); x != "" {
				privs = append(privs, strings.ToUpper(x))
			}
		}
		out["privileges"] = privs
	}
	return out, nil
}

var (
	_ driver.MonitorProvider = (*Conn)(nil)
	_ driver.AccountAdmin    = (*Conn)(nil)
)
