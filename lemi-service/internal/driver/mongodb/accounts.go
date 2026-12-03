package mongodb

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb/mshell"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// 用户与角色（docs/drivers/mongodb.md §10）：用户与自定义角色在一张表里，全部先预览（口令打码）再执行。

const pwMask = "******"

// AccountsInfo 实现 driver.AccountAdmin。
func (c *Conn) AccountsInfo(ctx context.Context) (*driver.AccountsInfo, error) {
	name := driver.FormField{Key: "name", Label: "名称", LabelEN: "Name", Type: "text", Required: true}
	db := driver.FormField{Key: "db", Label: "所在库", LabelEN: "Database", Type: "text", Default: "admin", Placeholder: "admin"}
	pw := driver.FormField{Key: "password", Label: "口令", LabelEN: "Password", Type: "password", Required: true, Secret: true}
	roles := driver.FormField{Key: "roles", Label: "角色", LabelEN: "Roles", Type: "text", Placeholder: "readWrite@app, read@reporting",
		Help: "角色@库，逗号分隔；也可以写 JSON 数组"}
	privs := driver.FormField{Key: "privileges", Label: "权限", LabelEN: "Privileges", Type: "textarea", Required: true,
		Placeholder: `[{"resource": {"db": "app", "collection": ""}, "actions": ["find"]}]`}
	return &driver.AccountsInfo{Title: "用户与角色", TitleEN: "Users & roles", Key: []string{"kind", "name", "db"},
		Columns: []driver.MonitorColumn{
			{Key: "kind", Label: "类型", LabelEN: "Kind"}, {Key: "name", Label: "名称", LabelEN: "Name"}, {Key: "db", Label: "所在库", LabelEN: "Database"},
			{Key: "roles", Label: "角色", LabelEN: "Roles", Kind: "text"}, {Key: "mechanisms", Label: "认证机制", LabelEN: "Mechanisms"},
			{Key: "privileges", Label: "权限数", LabelEN: "Privileges", Kind: "int"},
		},
		Ops: []driver.AccountOp{
			{ID: "create_user", Label: "新建用户", LabelEN: "New user", Scope: "list", Fields: []driver.FormField{name, db, pw, roles,
				{Key: "mechanism", Label: "认证机制", LabelEN: "Mechanism", Type: "select", Default: "SCRAM-SHA-256",
					Options: []driver.Option{{Value: "SCRAM-SHA-256", Label: "SCRAM-SHA-256"}, {Value: "SCRAM-SHA-1", Label: "SCRAM-SHA-1"}, {Value: "both", Label: "两种都支持"}}}}},
			{ID: "readonly_user", Label: "一键只读用户", LabelEN: "Read-only user", Scope: "list", Fields: []driver.FormField{name, pw,
				{Key: "scope_db", Label: "只读的库", LabelEN: "Database", Type: "text", Placeholder: "留空 = 全部库"}}},
			{ID: "create_role", Label: "新建角色", LabelEN: "New role", Scope: "list", Fields: []driver.FormField{name, db, privs, roles}},
			{ID: "password", Label: "改口令", LabelEN: "Change password", Scope: "row", Fields: []driver.FormField{pw}},
			{ID: "grant", Label: "授予角色", LabelEN: "Grant roles", Scope: "row", Fields: []driver.FormField{withRequired(roles)}},
			{ID: "revoke", Label: "收回角色", LabelEN: "Revoke roles", Scope: "row", Fields: []driver.FormField{withRequired(roles)}},
			{ID: "grant_privileges", Label: "授予权限（角色）", LabelEN: "Grant privileges (role)", Scope: "row", Fields: []driver.FormField{privs}},
			{ID: "revoke_privileges", Label: "收回权限（角色）", LabelEN: "Revoke privileges (role)", Scope: "row", Fields: []driver.FormField{privs}},
			{ID: "drop", Label: "删除", LabelEN: "Drop", Scope: "row", Danger: true},
		}}, nil
}

func withRequired(f driver.FormField) driver.FormField { f.Required = true; return f }

// rolesText 角色列表的文本：role@db, …
func rolesText(raw bson.Raw, key string) string {
	v, err := raw.LookupErr(key)
	if err != nil {
		return ""
	}
	vals, _ := bson.Raw(v.Value).Values()
	var out []string
	for _, x := range vals {
		if d, ok := x.DocumentOK(); ok {
			r, _ := d.Lookup("role").StringValueOK()
			db, _ := d.Lookup("db").StringValueOK()
			out = append(out, r+"@"+db)
		}
	}
	return strings.Join(out, ", ")
}

// ListAccounts 实现 driver.AccountAdmin：全部库的用户与自定义角色（没有全局权限时只列认证库的）。
func (c *Conn) ListAccounts(ctx context.Context) ([]map[string]any, error) {
	out := []map[string]any{}
	raw, err := c.runPrimary(ctx, "admin", bson.D{{Key: "usersInfo", Value: bson.D{{Key: "forAllDBs", Value: true}}}})
	if err != nil {
		db := c.authDB
		if db == "" || db == "$external" {
			db = "admin"
		}
		raw, err = c.runPrimary(ctx, db, bson.D{{Key: "usersInfo", Value: 1}})
		if err != nil {
			return nil, err
		}
	}
	for _, u := range arrayDocs(raw, "users") {
		row := map[string]any{"kind": "user"}
		row["name"], _ = u.Lookup("user").StringValueOK()
		row["db"], _ = u.Lookup("db").StringValueOK()
		row["roles"] = rolesText(u, "roles")
		if v, err := u.LookupErr("mechanisms"); err == nil {
			vals, _ := bson.Raw(v.Value).Values()
			var ms []string
			for _, x := range vals {
				if s, ok := x.StringValueOK(); ok {
					ms = append(ms, s)
				}
			}
			row["mechanisms"] = strings.Join(ms, ", ")
		}
		out = append(out, row)
	}
	dbs, err := c.databases(ctx)
	if err == nil {
		for _, d := range dbs {
			db, _ := d.Lookup("name").StringValueOK()
			if db == "local" || db == "config" {
				continue
			}
			r, err := c.runPrimary(ctx, db, bson.D{{Key: "rolesInfo", Value: 1}, {Key: "showPrivileges", Value: true}})
			if err != nil {
				continue
			}
			for _, role := range arrayDocs(r, "roles") {
				row := map[string]any{"kind": "role"}
				row["name"], _ = role.Lookup("role").StringValueOK()
				row["db"], _ = role.Lookup("db").StringValueOK()
				row["roles"] = rolesText(role, "roles")
				if v, err := role.LookupErr("privileges"); err == nil {
					vals, _ := bson.Raw(v.Value).Values()
					row["privileges"] = len(vals)
				}
				out = append(out, row)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a["kind"] != b["kind"] {
			return a["kind"] == "user"
		}
		if a["db"] != b["db"] {
			return fmt.Sprint(a["db"]) < fmt.Sprint(b["db"])
		}
		return fmt.Sprint(a["name"]) < fmt.Sprint(b["name"])
	})
	return out, nil
}

// AccountDetail 实现 driver.AccountAdmin：重建这个账号的 shell 语句（口令打码）。
func (c *Conn) AccountDetail(ctx context.Context, key map[string]string) (*driver.AccountDetail, error) {
	kind, name, db := key["kind"], key["name"], key["db"]
	if name == "" || db == "" {
		return nil, errors.New("缺少账号名称或所在库")
	}
	if kind == "role" {
		raw, err := c.runPrimary(ctx, db, bson.D{{Key: "rolesInfo", Value: name}, {Key: "showPrivileges", Value: true}})
		if err != nil {
			return nil, err
		}
		roles := arrayDocs(raw, "roles")
		if len(roles) == 0 {
			return nil, driver.ErrNotFound
		}
		r := roles[0]
		spec := bson.D{{Key: "role", Value: name}}
		for _, k := range []string{"privileges", "roles", "authenticationRestrictions"} {
			if v, err := r.LookupErr(k); err == nil {
				spec = append(spec, bson.E{Key: k, Value: v})
			}
		}
		lines := []string{dbRef(db) + ".createRole(" + shellJSON(spec) + ")"}
		if v, err := r.LookupErr("inheritedPrivileges"); err == nil {
			lines = append(lines, "// 继承得到的全部权限："+string(rawJSON(v, modeDisplay)))
		}
		return &driver.AccountDetail{Language: Language, Lines: lines}, nil
	}
	raw, err := c.runPrimary(ctx, db, bson.D{{Key: "usersInfo", Value: name}})
	if err != nil {
		return nil, err
	}
	users := arrayDocs(raw, "users")
	if len(users) == 0 {
		return nil, driver.ErrNotFound
	}
	u := users[0]
	spec := bson.D{{Key: "user", Value: name}, {Key: "pwd", Value: pwMask}}
	for _, k := range []string{"roles", "mechanisms", "customData", "authenticationRestrictions"} {
		if v, err := u.LookupErr(k); err == nil {
			spec = append(spec, bson.E{Key: k, Value: v})
		}
	}
	return &driver.AccountDetail{Language: Language, Lines: []string{dbRef(db) + ".createUser(" + shellJSON(spec) + ")"}}, nil
}

// parseRoles 角色：「角色@库, …」或 JSON 数组。省略库的用 defDB。
func parseRoles(s, defDB string) (bson.A, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return bson.A{}, nil
	}
	if strings.HasPrefix(t, "[") {
		v, err := extJSONValue([]byte(t))
		if err != nil {
			return nil, fmt.Errorf("角色：%w", err)
		}
		a, ok := v.(bson.A)
		if !ok {
			return nil, errors.New("角色应该是数组")
		}
		return a, nil
	}
	out := bson.A{}
	for _, part := range strings.Split(t, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		role, db, ok := strings.Cut(part, "@")
		if !ok {
			db = defDB
		}
		role, db = strings.TrimSpace(role), strings.TrimSpace(db)
		if role == "" || mshell.ValidDBName(db) != nil {
			return nil, fmt.Errorf("角色写法不对：%q（应为 角色@库）", part)
		}
		out = append(out, bson.D{{Key: "role", Value: role}, {Key: "db", Value: db}})
	}
	return out, nil
}

func parsePrivileges(s string) (bson.A, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil, errors.New("请填写权限（JSON 数组）")
	}
	v, err := extJSONValue([]byte(t))
	if err != nil {
		return nil, fmt.Errorf("权限：%w", err)
	}
	a, ok := v.(bson.A)
	if !ok {
		return nil, errors.New("权限应该是 JSON 数组")
	}
	return a, nil
}

// PlanAccount 实现 driver.AccountAdmin。步骤文本里的口令一律打码。
func (c *Conn) PlanAccount(ctx context.Context, op string, params map[string]any) (*driver.Plan, error) {
	str := func(k string) string { v, _ := params[k].(string); return strings.TrimSpace(v) }
	pw, _ := params["password"].(string)
	name, kind := str("name"), str("kind")
	db := str("db")
	if db == "" {
		db = "admin"
	}
	if err := mshell.ValidDBName(db); err != nil {
		return nil, err
	}
	if name == "" {
		return nil, errors.New("请填写名称")
	}
	step := func(text, dbn string, cmd bson.D) *driver.Plan {
		return &driver.Plan{Steps: []driver.PlanStep{{Text: text, Run: func(ctx context.Context) error {
			if c.cfg.ReadOnly {
				return driver.ErrReadOnly
			}
			_, err := c.runPrimary(ctx, dbn, cmd)
			return err
		}}}}
	}
	needPW := func() error {
		if len(pw) < 8 {
			return errors.New("口令至少 8 位")
		}
		return nil
	}
	switch op {
	case "create_user", "readonly_user":
		if err := needPW(); err != nil {
			return nil, err
		}
		var roles bson.A
		mechs := bson.A{"SCRAM-SHA-256"}
		if op == "readonly_user" {
			db = "admin"
			if scope := str("scope_db"); scope != "" {
				if err := mshell.ValidDBName(scope); err != nil {
					return nil, err
				}
				roles = bson.A{bson.D{{Key: "role", Value: "read"}, {Key: "db", Value: scope}}}
			} else {
				roles = bson.A{bson.D{{Key: "role", Value: "readAnyDatabase"}, {Key: "db", Value: "admin"}}}
			}
		} else {
			r, err := parseRoles(str("roles"), db)
			if err != nil {
				return nil, err
			}
			roles = r
			switch str("mechanism") {
			case "SCRAM-SHA-1":
				mechs = bson.A{"SCRAM-SHA-1"}
			case "both":
				mechs = bson.A{"SCRAM-SHA-1", "SCRAM-SHA-256"}
			}
		}
		cmd := bson.D{{Key: "createUser", Value: name}, {Key: "pwd", Value: pw}, {Key: "roles", Value: roles}, {Key: "mechanisms", Value: mechs}}
		text := dbRef(db) + ".createUser(" + shellJSON(bson.D{{Key: "user", Value: name}, {Key: "pwd", Value: pwMask}, {Key: "roles", Value: roles}, {Key: "mechanisms", Value: mechs}}) + ")"
		return step(text, db, cmd), nil
	case "create_role":
		privs, err := parsePrivileges(str("privileges"))
		if err != nil {
			return nil, err
		}
		roles, err := parseRoles(str("roles"), db)
		if err != nil {
			return nil, err
		}
		cmd := bson.D{{Key: "createRole", Value: name}, {Key: "privileges", Value: privs}, {Key: "roles", Value: roles}}
		text := dbRef(db) + ".createRole(" + shellJSON(bson.D{{Key: "role", Value: name}, {Key: "privileges", Value: privs}, {Key: "roles", Value: roles}}) + ")"
		return step(text, db, cmd), nil
	case "password":
		if kind == "role" {
			return nil, errors.New("角色没有口令")
		}
		if err := needPW(); err != nil {
			return nil, err
		}
		cmd := bson.D{{Key: "updateUser", Value: name}, {Key: "pwd", Value: pw}}
		return step(dbRef(db)+".changeUserPassword("+quoteJSON(name)+", "+quoteJSON(pwMask)+")", db, cmd), nil
	case "grant", "revoke":
		roles, err := parseRoles(str("roles"), db)
		if err != nil {
			return nil, err
		}
		if len(roles) == 0 {
			return nil, errors.New("请填写角色")
		}
		m := map[string]string{"grant": "grantRolesTo", "revoke": "revokeRolesFrom"}[op]
		if kind == "role" {
			m += "Role"
		} else {
			m += "User"
		}
		cmd := bson.D{{Key: m, Value: name}, {Key: "roles", Value: roles}}
		return step(dbRef(db)+"."+m+"("+quoteJSON(name)+", "+shellJSON(roles)+")", db, cmd), nil
	case "grant_privileges", "revoke_privileges":
		if kind != "role" {
			return nil, errors.New("只有角色能直接授予权限；用户请授予角色")
		}
		privs, err := parsePrivileges(str("privileges"))
		if err != nil {
			return nil, err
		}
		m := "grantPrivilegesToRole"
		if op == "revoke_privileges" {
			m = "revokePrivilegesFromRole"
		}
		cmd := bson.D{{Key: m, Value: name}, {Key: "privileges", Value: privs}}
		return step(dbRef(db)+"."+m+"("+quoteJSON(name)+", "+shellJSON(privs)+")", db, cmd), nil
	case "drop":
		if kind == "role" {
			return step(dbRef(db)+".dropRole("+quoteJSON(name)+")", db, bson.D{{Key: "dropRole", Value: name}}), nil
		}
		return step(dbRef(db)+".dropUser("+quoteJSON(name)+")", db, bson.D{{Key: "dropUser", Value: name}}), nil
	}
	return nil, driver.ErrUnsupported
}

var _ driver.AccountAdmin = (*Conn)(nil)
