package elasticsearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
)

// 账号（docs/drivers/elasticsearch.md §10）：ES 的安全功能（用户、角色、API Key），OpenSearch 的安全插件（内部用户、角色）。

type securityInfo struct {
	enabled bool
	os      bool
	reason  string
}

// security 探测安全功能是否开启（结果缓存在这组连接上）。
func (c *Conn) security(ctx context.Context) (*securityInfo, error) {
	c.secMu.Lock()
	defer c.secMu.Unlock()
	if c.secInfo != nil {
		return c.secInfo, nil
	}
	si := &securityInfo{os: c.flavor.OpenSearch()}
	path := "_security/_authenticate"
	if si.os {
		path = "_plugins/_security/authinfo"
	}
	err := c.call(ctx, http.MethodGet, path, nil, nil, nil)
	var ee *esapi.Error
	switch {
	case err == nil:
		si.enabled = true
	case errors.As(err, &ee):
		msg := strings.ToLower(ee.Error())
		// 没有开启安全功能时：ES 8 对这个接口回 405，ES 7 / 基础许可回 security must be explicitly enabled，没有插件时回 404 / no handler
		if ee.Status == http.StatusNotFound || ee.Status == http.StatusMethodNotAllowed || strings.Contains(msg, "no handler found") || strings.Contains(msg, "security must be explicitly enabled") ||
			strings.Contains(msg, "security is not enabled") || strings.Contains(msg, "security is disabled") {
			si.reason = "这个集群没有开启安全功能，没有用户、角色与 API Key"
			if si.os {
				si.reason = "这个集群没有安装或开启安全插件，没有用户与角色"
			}
		} else if ee.Status == http.StatusUnauthorized || ee.Status == http.StatusForbidden {
			return nil, fmt.Errorf("当前凭据不能查看安全信息：%v", err)
		} else {
			return nil, err
		}
	default:
		return nil, err
	}
	c.secInfo = si
	return si, nil
}

func (c *Conn) requireSecurity(ctx context.Context) (*securityInfo, error) {
	si, err := c.security(ctx)
	if err != nil {
		return nil, err
	}
	if !si.enabled {
		return nil, errors.New(si.reason)
	}
	return si, nil
}

func text(key, label, labelEN string, required bool) driver.FormField {
	return driver.FormField{Key: key, Label: label, LabelEN: labelEN, Type: "text", Required: required}
}

// AccountsInfo 实现 driver.AccountAdmin。
func (c *Conn) AccountsInfo(ctx context.Context) (*driver.AccountsInfo, error) {
	si, err := c.requireSecurity(ctx)
	if err != nil {
		return nil, err
	}
	pw := driver.FormField{Key: "password", Label: "口令", LabelEN: "Password", Type: "password", Required: true, Secret: true}
	roleBody := driver.FormField{Key: "body", Label: "角色定义（JSON）", LabelEN: "Role definition (JSON)", Type: "textarea", Required: true,
		Placeholder: `{"cluster": ["monitor"], "indices": [{"names": ["logs-*"], "privileges": ["read"]}]}`}
	if si.os {
		roleBody.Placeholder = `{"cluster_permissions": ["cluster_monitor"], "index_permissions": [{"index_patterns": ["logs-*"], "allowed_actions": ["read"]}]}`
	}
	info := &driver.AccountsInfo{Title: "用户、角色与 API Key", TitleEN: "Users, roles and API keys", Key: []string{"type", "id"},
		Columns: []driver.MonitorColumn{
			{Key: "type", Label: "类型", LabelEN: "Type"}, {Key: "id", Label: "标识", LabelEN: "ID"}, {Key: "name", Label: "名称", LabelEN: "Name"},
			{Key: "roles", Label: "角色", LabelEN: "Roles"}, {Key: "status", Label: "状态", LabelEN: "Status"}, {Key: "detail", Label: "说明", LabelEN: "Detail", Kind: "text"},
		}}
	ro := []driver.FormField{
		{Key: "role", Label: "角色名", LabelEN: "Role name", Type: "text", Default: "lemi_readonly", Required: true},
		{Key: "indices", Label: "索引模式（逗号分隔）", LabelEN: "Index patterns", Type: "text", Default: "*", Required: true},
		{Key: "monitor", Label: "允许查看集群状态（monitor）", LabelEN: "Allow cluster monitor", Type: "bool"},
		text("username", "同时新建用户（可选）", "Also create user", false),
		{Key: "password", Label: "新用户的口令", LabelEN: "Password for the new user", Type: "password", Secret: true, ShowIf: nil},
	}
	if si.os {
		info.Title, info.TitleEN = "用户与角色", "Users and roles"
	} else {
		ro = append(ro, text("api_key_name", "同时新建只读 API Key（可选，填名称）", "Also create a read-only API key", false))
	}
	info.Ops = []driver.AccountOp{
		{ID: "create_user", Label: "新建用户", LabelEN: "New user", Scope: "list", Fields: []driver.FormField{
			text("username", "用户名", "Username", true), pw, text("roles", "角色（逗号分隔）", "Roles (comma separated)", false),
			text("full_name", "全名", "Full name", false), text("email", "邮箱", "Email", false)}},
		{ID: "readonly", Label: "一键只读角色", LabelEN: "Read-only role", Scope: "list", Fields: ro},
		{ID: "create_role", Label: "新建角色", LabelEN: "New role", Scope: "list", Fields: []driver.FormField{text("name", "角色名", "Role name", true), roleBody}},
	}
	if !si.os {
		info.Ops = append(info.Ops, driver.AccountOp{ID: "create_api_key", Label: "新建 API Key", LabelEN: "New API key", Scope: "list", Fields: []driver.FormField{
			text("name", "名称", "Name", true), {Key: "expiration", Label: "有效期（例如 30d，留空为永久）", LabelEN: "Expiration (e.g. 30d)", Type: "text"},
			{Key: "body", Label: "权限与元数据（JSON，可选）", LabelEN: "role_descriptors / metadata (JSON)", Type: "textarea",
				Placeholder: `{"role_descriptors": {"reader": {"indices": [{"names": ["logs-*"], "privileges": ["read"]}]}}}`}}})
	}
	info.Ops = append(info.Ops,
		driver.AccountOp{ID: "password", Label: "改口令（用户）", LabelEN: "Change password (user)", Scope: "row", Fields: []driver.FormField{pw}},
		driver.AccountOp{ID: "set_roles", Label: "设置角色（用户）", LabelEN: "Set roles (user)", Scope: "row", Fields: []driver.FormField{text("roles", "角色（逗号分隔）", "Roles", true)}},
	)
	if !si.os {
		info.Ops = append(info.Ops,
			driver.AccountOp{ID: "enable", Label: "启用（用户）", LabelEN: "Enable (user)", Scope: "row"},
			driver.AccountOp{ID: "disable", Label: "停用（用户）", LabelEN: "Disable (user)", Scope: "row", Danger: true},
		)
	}
	info.Ops = append(info.Ops,
		driver.AccountOp{ID: "edit_role", Label: "编辑定义（角色）", LabelEN: "Edit definition (role)", Scope: "row", Fields: []driver.FormField{roleBody}},
		driver.AccountOp{ID: "drop", Label: "删除（用户或角色）", LabelEN: "Delete (user or role)", Scope: "row", Danger: true},
	)
	if !si.os {
		info.Ops = append(info.Ops, driver.AccountOp{ID: "invalidate", Label: "作废（API Key）", LabelEN: "Invalidate (API key)", Scope: "row", Danger: true})
	}
	return info, nil
}

func joinStrs(v any) string {
	var out []string
	for _, x := range esapi.Arr(v) {
		out = append(out, esapi.Str(x))
	}
	return strings.Join(out, ", ")
}

func reserved(meta any) bool {
	b, _ := esapi.M(meta, "_reserved").(bool)
	return b
}

// ListAccounts 实现 driver.AccountAdmin。
func (c *Conn) ListAccounts(ctx context.Context) ([]map[string]any, error) {
	si, err := c.requireSecurity(ctx)
	if err != nil {
		return nil, err
	}
	if si.os {
		return c.listOSAccounts(ctx)
	}
	var out []map[string]any
	var users map[string]map[string]any
	if err := c.call(ctx, http.MethodGet, "_security/user", nil, nil, &users); err != nil {
		return nil, err
	}
	for name, u := range users {
		status := "启用"
		if b, ok := u["enabled"].(bool); ok && !b {
			status = "停用"
		}
		if reserved(u["metadata"]) {
			status += " · 内置"
		}
		out = append(out, map[string]any{"type": "user", "id": name, "name": esapi.Str(u["full_name"]), "roles": joinStrs(u["roles"]), "status": status,
			"detail": esapi.Str(u["email"])})
	}
	var roles map[string]map[string]any
	if err := c.call(ctx, http.MethodGet, "_security/role", nil, nil, &roles); err != nil {
		return nil, err
	}
	for name, r := range roles {
		status := ""
		if reserved(r["metadata"]) {
			status = "内置"
		}
		var parts []string
		if cl := joinStrs(r["cluster"]); cl != "" {
			parts = append(parts, "集群："+cl)
		}
		for _, ix := range esapi.Arr(r["indices"]) {
			parts = append(parts, joinStrs(esapi.M(ix, "names"))+"："+joinStrs(esapi.M(ix, "privileges")))
		}
		out = append(out, map[string]any{"type": "role", "id": name, "name": "", "roles": "", "status": status, "detail": strings.Join(parts, "；")})
	}
	var keys struct {
		APIKeys []map[string]any `json:"api_keys"`
	}
	if err := c.call(ctx, http.MethodGet, "_security/api_key", nil, nil, &keys); err == nil {
		now := time.Now().UnixMilli()
		for _, k := range keys.APIKeys {
			status := "有效"
			if b, _ := k["invalidated"].(bool); b {
				status = "已作废"
			} else if exp := esapi.Int(k["expiration"]); exp > 0 && exp < now {
				status = "已过期"
			}
			detail := "所有者 " + esapi.Str(k["username"])
			if exp := esapi.Int(k["expiration"]); exp > 0 {
				detail += " · 到期 " + time.UnixMilli(exp).UTC().Format("2006-01-02 15:04 UTC")
			}
			out = append(out, map[string]any{"type": "api_key", "id": esapi.Str(k["id"]), "name": esapi.Str(k["name"]), "roles": "", "status": status, "detail": detail})
		}
	}
	sortAccounts(out)
	return out, nil
}

func sortAccounts(out []map[string]any) {
	order := map[string]int{"user": 0, "role": 1, "api_key": 2}
	sort.Slice(out, func(i, j int) bool {
		a, b := order[esapi.Str(out[i]["type"])], order[esapi.Str(out[j]["type"])]
		if a != b {
			return a < b
		}
		return esapi.Str(out[i]["id"]) < esapi.Str(out[j]["id"])
	})
}

func (c *Conn) listOSAccounts(ctx context.Context) ([]map[string]any, error) {
	var users map[string]map[string]any
	if err := c.call(ctx, http.MethodGet, "_plugins/_security/api/internalusers", nil, nil, &users); err != nil {
		return nil, err
	}
	var mappings map[string]map[string]any
	_ = c.call(ctx, http.MethodGet, "_plugins/_security/api/rolesmapping", nil, nil, &mappings)
	userRoles := map[string][]string{}
	for role, m := range mappings {
		for _, u := range esapi.Arr(m["users"]) {
			userRoles[esapi.Str(u)] = append(userRoles[esapi.Str(u)], role)
		}
	}
	var out []map[string]any
	for name, u := range users {
		if b, _ := u["hidden"].(bool); b {
			continue
		}
		roles := append([]string(nil), userRoles[name]...)
		for _, r := range esapi.Arr(u["opendistro_security_roles"]) {
			roles = append(roles, esapi.Str(r))
		}
		sort.Strings(roles)
		status := "启用"
		if b, _ := u["reserved"].(bool); b {
			status += " · 内置"
		}
		out = append(out, map[string]any{"type": "user", "id": name, "name": esapi.Str(u["description"]), "roles": strings.Join(roles, ", "), "status": status,
			"detail": "后端角色 " + joinStrs(u["backend_roles"])})
	}
	var roles map[string]map[string]any
	if err := c.call(ctx, http.MethodGet, "_plugins/_security/api/roles", nil, nil, &roles); err != nil {
		return nil, err
	}
	for name, r := range roles {
		if b, _ := r["hidden"].(bool); b {
			continue
		}
		status := ""
		if b, _ := r["reserved"].(bool); b {
			status = "内置"
		}
		var parts []string
		if cl := joinStrs(r["cluster_permissions"]); cl != "" {
			parts = append(parts, "集群："+cl)
		}
		for _, ix := range esapi.Arr(r["index_permissions"]) {
			parts = append(parts, joinStrs(esapi.M(ix, "index_patterns"))+"："+joinStrs(esapi.M(ix, "allowed_actions")))
		}
		out = append(out, map[string]any{"type": "role", "id": name, "name": "", "roles": "", "status": status, "detail": strings.Join(parts, "；")})
	}
	sortAccounts(out)
	return out, nil
}

// AccountDetail 实现 driver.AccountAdmin：定义 JSON（格式化）。
func (c *Conn) AccountDetail(ctx context.Context, key map[string]string) (*driver.AccountDetail, error) {
	si, err := c.requireSecurity(ctx)
	if err != nil {
		return nil, err
	}
	id := key["id"]
	if id == "" {
		return nil, driver.ErrNotFound
	}
	var path []string
	q := map[string]string{}
	switch key["type"] {
	case "user":
		path = []string{"_security", "user", id}
		if si.os {
			path = []string{"_plugins", "_security", "api", "internalusers", id}
		}
	case "role":
		path = []string{"_security", "role", id}
		if si.os {
			path = []string{"_plugins", "_security", "api", "roles", id}
		}
	case "api_key":
		path = []string{"_security", "api_key"}
		q["id"] = id
	default:
		return nil, driver.ErrNotFound
	}
	var raw json.RawMessage
	if err := c.callPath(ctx, http.MethodGet, path, q, nil, &raw); err != nil {
		if esapi.IsStatus(err, http.StatusNotFound) {
			return nil, driver.ErrNotFound
		}
		return nil, err
	}
	var b bytes.Buffer
	if json.Indent(&b, raw, "", "  ") != nil {
		b.Reset()
		b.Write(raw)
	}
	return &driver.AccountDetail{Language: "json", Lines: strings.Split(b.String(), "\n")}, nil
}

func pbool(p map[string]any, k string) bool {
	switch v := p[k].(type) {
	case bool:
		return v
	case string:
		return v == "true" || v == "1"
	}
	return false
}

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// maskedStep 生成一步：预览文本里把口令打码，执行时发真实请求。
func (c *Conn) maskedStep(method string, path []string, body any, masked any, after func([]byte)) driver.PlanStep {
	raw := esapi.MustMarshal(body)
	st := c.step(method, path, nil, raw, after)
	if masked != nil {
		st.Text = method + " " + PathText(path, nil) + "\n" + string(pretty(esapi.MustMarshal(masked)))
	}
	return st
}

func validAccountName(n, what string) error {
	if strings.TrimSpace(n) == "" {
		return fmt.Errorf("请填写%s", what)
	}
	if strings.ContainsAny(n, "/\\?#\t\r\n") {
		return fmt.Errorf("%s不能包含 / \\ ? # 与换行", what)
	}
	return nil
}

// PlanAccount 实现 driver.AccountAdmin。
func (c *Conn) PlanAccount(ctx context.Context, op string, params map[string]any) (*driver.Plan, error) {
	si, err := c.requireSecurity(ctx)
	if err != nil {
		return nil, err
	}
	p := params
	if p == nil {
		p = map[string]any{}
	}
	if si.os {
		return c.planOSAccount(ctx, op, p)
	}
	typ, id := pstr(p, "type"), pstr(p, "id")
	needType := func(want string) error {
		if typ != want {
			return fmt.Errorf("这个操作只能用在%s上", map[string]string{"user": "用户", "role": "角色", "api_key": "API Key"}[want])
		}
		if id == "" {
			return errors.New("请先选中一行")
		}
		return nil
	}
	plan := &driver.Plan{}
	switch op {
	case "create_user":
		name, pw := pstr(p, "username"), esapi.Str(p["password"])
		if err := validAccountName(name, "用户名"); err != nil {
			return nil, err
		}
		if len(pw) < 6 {
			return nil, errors.New("口令至少 6 位")
		}
		body := map[string]any{"password": pw, "roles": nonNil(splitList(pstr(p, "roles")))}
		if v := pstr(p, "full_name"); v != "" {
			body["full_name"] = v
		}
		if v := pstr(p, "email"); v != "" {
			body["email"] = v
		}
		masked := copyMap(body)
		masked["password"] = "******"
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPut, []string{"_security", "user", name}, body, masked, nil))
	case "readonly":
		role := pstr(p, "role")
		if role == "" {
			role = "lemi_readonly"
		}
		if err := validAccountName(role, "角色名"); err != nil {
			return nil, err
		}
		names := splitList(pstr(p, "indices"))
		if len(names) == 0 {
			names = []string{"*"}
		}
		cluster := []string{}
		if pbool(p, "monitor") {
			cluster = []string{"monitor"}
		}
		def := map[string]any{"cluster": cluster, "indices": []any{map[string]any{"names": names, "privileges": []string{"read", "view_index_metadata"}}}}
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPut, []string{"_security", "role", role}, def, nil, nil))
		if u := pstr(p, "username"); u != "" {
			pw := esapi.Str(p["password"])
			if err := validAccountName(u, "用户名"); err != nil {
				return nil, err
			}
			if len(pw) < 6 {
				return nil, errors.New("新用户的口令至少 6 位")
			}
			plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPut, []string{"_security", "user", u}, map[string]any{"password": pw, "roles": []string{role}},
				map[string]any{"password": "******", "roles": []string{role}}, nil))
		}
		if k := pstr(p, "api_key_name"); k != "" {
			body := map[string]any{"name": k, "role_descriptors": map[string]any{role: def}}
			plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPost, []string{"_security", "api_key"}, body, nil, apiKeyResult(plan)))
		}
	case "create_role", "edit_role":
		name := pstr(p, "name")
		if op == "edit_role" {
			if err := needType("role"); err != nil {
				return nil, err
			}
			name = id
		}
		if err := validAccountName(name, "角色名"); err != nil {
			return nil, err
		}
		body, err := pjson(p, "body")
		if err != nil {
			return nil, err
		}
		if body == nil || esapi.Kind(body) != "object" {
			return nil, errors.New("角色定义必须是 JSON 对象")
		}
		plan.Steps = append(plan.Steps, c.step(http.MethodPut, []string{"_security", "role", name}, nil, body, nil))
	case "create_api_key":
		name := pstr(p, "name")
		if name == "" {
			return nil, errors.New("请填写名称")
		}
		body := map[string]any{"name": name}
		if extra, err := pjson(p, "body"); err != nil {
			return nil, err
		} else if extra != nil {
			var m map[string]json.RawMessage
			if json.Unmarshal(extra, &m) != nil {
				return nil, errors.New("权限与元数据必须是 JSON 对象")
			}
			for k, v := range m {
				switch k {
				case "role_descriptors", "metadata", "expiration":
					body[k] = v
				default:
					return nil, fmt.Errorf("不认识 %s（只能有 role_descriptors、metadata、expiration）", k)
				}
			}
		}
		if exp := pstr(p, "expiration"); exp != "" {
			body["expiration"] = exp
		}
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPost, []string{"_security", "api_key"}, body, nil, apiKeyResult(plan)))
	case "password":
		if err := needType("user"); err != nil {
			return nil, err
		}
		pw := esapi.Str(p["password"])
		if len(pw) < 6 {
			return nil, errors.New("口令至少 6 位")
		}
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPost, []string{"_security", "user", id, "_password"}, map[string]any{"password": pw},
			map[string]any{"password": "******"}, nil))
	case "set_roles":
		if err := needType("user"); err != nil {
			return nil, err
		}
		var cur map[string]map[string]any
		if err := c.callPath(ctx, http.MethodGet, []string{"_security", "user", id}, nil, nil, &cur); err != nil {
			return nil, err
		}
		u, ok := cur[id]
		if !ok {
			return nil, driver.ErrNotFound
		}
		body := map[string]any{"roles": nonNil(splitList(pstr(p, "roles")))}
		for _, k := range []string{"full_name", "email", "metadata"} {
			if v, ok := u[k]; ok && v != nil {
				body[k] = v
			}
		}
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPut, []string{"_security", "user", id}, body, nil, nil))
	case "enable", "disable":
		if err := needType("user"); err != nil {
			return nil, err
		}
		plan.Steps = append(plan.Steps, c.step(http.MethodPut, []string{"_security", "user", id, "_" + op}, nil, nil, nil))
	case "drop":
		if typ != "user" && typ != "role" {
			return nil, errors.New("只能删除用户或角色；API Key 请用「作废」")
		}
		if id == "" {
			return nil, errors.New("请先选中一行")
		}
		plan.Steps = append(plan.Steps, c.step(http.MethodDelete, []string{"_security", typ, id}, nil, nil, nil))
		plan.Warnings = []string{"删除后不可撤销"}
	case "invalidate":
		if err := needType("api_key"); err != nil {
			return nil, err
		}
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodDelete, []string{"_security", "api_key"}, map[string]any{"ids": []string{id}}, nil, nil))
		plan.Warnings = []string{"作废后用这个 Key 的程序会立即无法访问"}
	default:
		return nil, driver.ErrUnsupported
	}
	plan.Atomic = len(plan.Steps) <= 1
	return plan, nil
}

// apiKeyResult 把新建 API Key 的密钥放进执行结果（只显示这一次）。
func apiKeyResult(plan *driver.Plan) func([]byte) {
	return func(resp []byte) {
		var v struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			APIKey  string `json:"api_key"`
			Encoded string `json:"encoded"`
		}
		if json.Unmarshal(resp, &v) != nil {
			return
		}
		if plan.Result == nil {
			plan.Result = map[string]any{}
		}
		plan.Result["api_key_id"] = v.ID
		plan.Result["api_key_name"] = v.Name
		plan.Result["encoded"] = v.Encoded
		plan.Result["api_key"] = v.APIKey
	}
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (c *Conn) planOSAccount(ctx context.Context, op string, p map[string]any) (*driver.Plan, error) {
	typ, id := pstr(p, "type"), pstr(p, "id")
	base := []string{"_plugins", "_security", "api"}
	at := func(parts ...string) []string { return append(append([]string(nil), base...), parts...) }
	plan := &driver.Plan{}
	switch op {
	case "create_user":
		name, pw := pstr(p, "username"), esapi.Str(p["password"])
		if err := validAccountName(name, "用户名"); err != nil {
			return nil, err
		}
		if len(pw) < 8 {
			return nil, errors.New("口令至少 8 位")
		}
		body := map[string]any{"password": pw, "opendistro_security_roles": nonNil(splitList(pstr(p, "roles"))), "backend_roles": []string{}}
		if v := pstr(p, "full_name"); v != "" {
			body["description"] = v
		}
		masked := copyMap(body)
		masked["password"] = "******"
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPut, at("internalusers", name), body, masked, nil))
	case "readonly":
		role := pstr(p, "role")
		if role == "" {
			role = "lemi_readonly"
		}
		if err := validAccountName(role, "角色名"); err != nil {
			return nil, err
		}
		names := splitList(pstr(p, "indices"))
		if len(names) == 0 {
			names = []string{"*"}
		}
		cluster := []string{}
		if pbool(p, "monitor") {
			cluster = []string{"cluster_monitor"}
		}
		def := map[string]any{"cluster_permissions": cluster, "index_permissions": []any{map[string]any{"index_patterns": names,
			"allowed_actions": []string{"read", "indices:admin/mappings/get", "indices:admin/get", "indices:admin/aliases/get", "indices:monitor/settings/get"}}}}
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPut, at("roles", role), def, nil, nil))
		if u := pstr(p, "username"); u != "" {
			pw := esapi.Str(p["password"])
			if len(pw) < 8 {
				return nil, errors.New("新用户的口令至少 8 位")
			}
			plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPut, at("internalusers", u), map[string]any{"password": pw, "opendistro_security_roles": []string{role}, "backend_roles": []string{}},
				map[string]any{"password": "******", "opendistro_security_roles": []string{role}, "backend_roles": []string{}}, nil))
		}
	case "create_role", "edit_role":
		name := pstr(p, "name")
		if op == "edit_role" {
			if typ != "role" || id == "" {
				return nil, errors.New("这个操作只能用在角色上")
			}
			name = id
		}
		if err := validAccountName(name, "角色名"); err != nil {
			return nil, err
		}
		body, err := pjson(p, "body")
		if err != nil {
			return nil, err
		}
		if body == nil || esapi.Kind(body) != "object" {
			return nil, errors.New("角色定义必须是 JSON 对象")
		}
		plan.Steps = append(plan.Steps, c.step(http.MethodPut, at("roles", name), nil, body, nil))
	case "password":
		if typ != "user" || id == "" {
			return nil, errors.New("这个操作只能用在用户上")
		}
		pw := esapi.Str(p["password"])
		if len(pw) < 8 {
			return nil, errors.New("口令至少 8 位")
		}
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPatch, at("internalusers", id), []any{map[string]any{"op": "add", "path": "/password", "value": pw}},
			[]any{map[string]any{"op": "add", "path": "/password", "value": "******"}}, nil))
	case "set_roles":
		if typ != "user" || id == "" {
			return nil, errors.New("这个操作只能用在用户上")
		}
		plan.Steps = append(plan.Steps, c.maskedStep(http.MethodPatch, at("internalusers", id),
			[]any{map[string]any{"op": "add", "path": "/opendistro_security_roles", "value": nonNil(splitList(pstr(p, "roles")))}}, nil, nil))
	case "drop":
		if (typ != "user" && typ != "role") || id == "" {
			return nil, errors.New("只能删除用户或角色")
		}
		kind := "internalusers"
		if typ == "role" {
			kind = "roles"
		}
		plan.Steps = append(plan.Steps, c.step(http.MethodDelete, at(kind, id), nil, nil, nil))
		plan.Warnings = []string{"删除后不可撤销"}
	default:
		return nil, driver.ErrUnsupported
	}
	plan.Atomic = len(plan.Steps) <= 1
	return plan, nil
}

var _ driver.AccountAdmin = (*Conn)(nil)
