package redis

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/redis/rsyntax"
	goredis "github.com/redis/go-redis/v9"
)

// ACL 账号（docs/drivers/redis.md §12）：列表来自 ACL LIST，全部操作先生成预览（口令打码）再执行；集群在每个节点各执行一次。

var aclUserField = []driver.FormField{{Key: "user", Label: "用户名", LabelEN: "Username", Type: "text", Required: true}}

// AccountsInfo 实现 driver.AccountAdmin。
func (c *Conn) AccountsInfo(ctx context.Context) (*driver.AccountsInfo, error) {
	pw := driver.FormField{Key: "password", Label: "口令", LabelEN: "Password", Type: "password", Secret: true}
	pwReq := pw
	pwReq.Required = true
	return &driver.AccountsInfo{Title: "ACL 用户", TitleEN: "ACL users", Key: []string{"user"},
		Columns: []driver.MonitorColumn{{Key: "user", Label: "用户", LabelEN: "User"}, {Key: "enabled", Label: "状态", LabelEN: "Status"},
			{Key: "passwords", Label: "口令数", LabelEN: "Passwords", Kind: "int"}, {Key: "keys", Label: "键", LabelEN: "Keys"},
			{Key: "channels", Label: "频道", LabelEN: "Channels"}, {Key: "commands", Label: "命令", LabelEN: "Commands", Kind: "text"},
			{Key: "selectors", Label: "选择器", LabelEN: "Selectors", Kind: "int"}},
		Ops: []driver.AccountOp{
			{ID: "create", Label: "新建用户", LabelEN: "New user", Scope: "list", Fields: []driver.FormField{aclUserField[0], pw,
				{Key: "enabled", Label: "启用", LabelEN: "Enabled", Type: "bool", Default: true},
				{Key: "keys", Label: "键模式", LabelEN: "Key patterns", Type: "text", Default: "~*", Help: "空格分隔，例如 ~app:* %R~report:*"},
				{Key: "channels", Label: "频道", LabelEN: "Channels", Type: "text", Default: "&*"},
				{Key: "commands", Label: "命令规则", LabelEN: "Command rules", Type: "text", Default: "+@all", Help: "例如 +@read +@write -@dangerous"}}},
			{ID: "readonly", Label: "一键只读用户", LabelEN: "Read-only user", Scope: "list", Fields: []driver.FormField{aclUserField[0], pwReq,
				{Key: "keys", Label: "键模式", LabelEN: "Key patterns", Type: "text", Default: "~*"}}},
			{ID: "save", Label: "保存到 ACL 文件", LabelEN: "Save to ACL file", Scope: "list"},
			{ID: "set_password", Label: "改口令", LabelEN: "Set password", Scope: "row", Fields: []driver.FormField{pwReq}},
			{ID: "enable", Label: "启用", LabelEN: "Enable", Scope: "row"},
			{ID: "disable", Label: "停用", LabelEN: "Disable", Scope: "row"},
			{ID: "set_rules", Label: "修改规则", LabelEN: "Edit rules", Scope: "row", Fields: []driver.FormField{{Key: "rules", Label: "规则", LabelEN: "Rules",
				Type: "textarea", Required: true, Help: "按 ACL SETUSER 的写法，例如 ~app:* +@read -@dangerous"}}},
			{ID: "drop", Label: "删除", LabelEN: "Delete", Scope: "row", Danger: true},
		}}, nil
}

// aclList 第一个节点的 ACL LIST。
func (c *Conn) aclList(ctx context.Context) ([]string, error) {
	ns, err := c.nodes(ctx, c.o.db)
	if err != nil {
		return nil, err
	}
	list, err := ns[0].c.ACLList(ctx).Result()
	if err != nil {
		if isPermErr(err) && strings.Contains(err.Error(), "unknown") {
			return nil, errors.New("该服务器不支持 ACL")
		}
		return nil, friendly(err)
	}
	return list, nil
}

// aclTokens 把 ACL LIST 的一行拆成规则（选择器的括号整体算一个）。
func aclTokens(line string) []string {
	var out []string
	depth, start := 0, -1
	for i := 0; i <= len(line); i++ {
		if i == len(line) || (line[i] == ' ' && depth == 0) {
			if start >= 0 {
				out = append(out, line[start:i])
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
		switch line[i] {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		}
	}
	return out
}

// maskRule 规则里的口令打码（明文 >pw / <pw 与哈希 #… / !…）。
func maskRule(r string) string {
	if len(r) > 1 && (r[0] == '>' || r[0] == '<' || r[0] == '#' || r[0] == '!') {
		return r[:1] + "******"
	}
	return r
}

// ListAccounts 实现 driver.AccountAdmin。
func (c *Conn) ListAccounts(ctx context.Context) ([]map[string]any, error) {
	list, err := c.aclList(ctx)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, line := range list {
		toks := aclTokens(line)
		if len(toks) < 2 || toks[0] != "user" {
			continue
		}
		row := map[string]any{"user": toks[1], "enabled": "off", "passwords": 0, "selectors": 0}
		var keys, chans, cmds []string
		for _, t := range toks[2:] {
			switch {
			case t == "on" || t == "off":
				row["enabled"] = t
			case t == "nopass":
				row["passwords"] = "nopass"
			case strings.HasPrefix(t, "#"):
				if n, ok := row["passwords"].(int); ok {
					row["passwords"] = n + 1
				}
			case strings.HasPrefix(t, "~") || strings.HasPrefix(t, "%") || t == "allkeys" || t == "resetkeys":
				keys = append(keys, t)
			case strings.HasPrefix(t, "&") || t == "allchannels" || t == "resetchannels":
				chans = append(chans, t)
			case strings.HasPrefix(t, "+") || strings.HasPrefix(t, "-") || t == "allcommands" || t == "nocommands":
				cmds = append(cmds, t)
			case strings.HasPrefix(t, "("):
				row["selectors"] = row["selectors"].(int) + 1
			}
		}
		row["keys"], row["channels"], row["commands"] = strings.Join(keys, " "), strings.Join(chans, " "), strings.Join(cmds, " ")
		out = append(out, row)
	}
	return out, nil
}

// AccountDetail 实现 driver.AccountAdmin：可重建的 ACL SETUSER（口令打码）。
func (c *Conn) AccountDetail(ctx context.Context, key map[string]string) (*driver.AccountDetail, error) {
	list, err := c.aclList(ctx)
	if err != nil {
		return nil, err
	}
	for _, line := range list {
		toks := aclTokens(line)
		if len(toks) < 2 || toks[0] != "user" || toks[1] != key["user"] {
			continue
		}
		rules := make([]string, 0, len(toks))
		for _, t := range toks[2:] {
			rules = append(rules, maskRule(t))
		}
		return &driver.AccountDetail{Language: Language, Lines: []string{
			"# " + rsyntax.ArgString(toks[1]) + " 的规则（口令已打码）",
			"ACL SETUSER " + rsyntax.ArgString(toks[1]) + " reset " + strings.Join(rules, " "),
		}}, nil
	}
	return nil, driver.ErrNotFound
}

// readOnlyRules 一键只读用户的规则：读数据、客户端握手需要的命令、对象树统计用的 INFO，不给 KEYS。
func readOnlyRules(meta *serverMeta) []string {
	r := []string{"-@all", "+@read", "-keys", "+ping", "+echo", "+select", "+hello", "+info", "+command", "+client|setname", "+client|getname", "+client|id"}
	if meta.atLeast(7, 2) {
		r = append(r, "+client|setinfo")
	}
	r = append(r, "+cluster|info", "+cluster|slots", "+cluster|nodes", "+cluster|myid")
	if meta.atLeast(7, 0) {
		r = append(r, "+cluster|shards")
	}
	return r
}

// PlanAccount 实现 driver.AccountAdmin。
func (c *Conn) PlanAccount(ctx context.Context, op string, params map[string]any) (*driver.Plan, error) {
	user := strings.TrimSpace(actionParam(params, "user"))
	if user == "" && op != "save" {
		return nil, errors.New("请填写用户名")
	}
	if strings.ContainsAny(user, " \t\r\n") {
		return nil, errors.New("用户名不能含空白")
	}
	meta, err := c.serverInfo(ctx)
	if err != nil {
		return nil, err
	}
	exists := func() (bool, error) {
		list, err := c.aclList(ctx)
		if err != nil {
			return false, err
		}
		for _, line := range list {
			if toks := aclTokens(line); len(toks) >= 2 && toks[1] == user {
				return true, nil
			}
		}
		return false, nil
	}
	ruleArgs := func(text string) ([]string, error) {
		args, err := rsyntax.Parse(text)
		if err != nil {
			return nil, err
		}
		out := make([]string, len(args))
		for i, a := range args {
			out[i] = string(a)
		}
		return out, nil
	}
	var rules []string
	switch op {
	case "create", "readonly":
		ok, err := exists()
		if err != nil {
			return nil, err
		}
		if ok {
			return nil, fmt.Errorf("用户 %s 已存在", user)
		}
		pw := actionParam(params, "password")
		rules = []string{"reset", "on"}
		if op == "create" && actionParam(params, "enabled") == "false" {
			rules[1] = "off"
		}
		if pw != "" {
			rules = append(rules, ">"+pw)
		} else if op == "create" {
			rules = append(rules, "nopass")
		} else {
			return nil, errors.New("请填写口令")
		}
		keys := strings.TrimSpace(actionParam(params, "keys"))
		if keys == "" {
			keys = "~*"
		}
		k, err := ruleArgs(keys)
		if err != nil {
			return nil, err
		}
		rules = append(rules, k...)
		if op == "readonly" {
			rules = append(rules, "&*")
			rules = append(rules, readOnlyRules(meta)...)
			break
		}
		for _, f := range []struct{ key, def string }{{"channels", "&*"}, {"commands", "+@all"}} {
			v := strings.TrimSpace(actionParam(params, f.key))
			if v == "" {
				v = f.def
			}
			a, err := ruleArgs(v)
			if err != nil {
				return nil, err
			}
			rules = append(rules, a...)
		}
	case "set_password":
		pw := actionParam(params, "password")
		if pw == "" {
			return nil, errors.New("请填写口令")
		}
		rules = []string{"resetpass", ">" + pw}
	case "enable":
		rules = []string{"on"}
	case "disable":
		rules = []string{"off"}
	case "set_rules":
		a, err := ruleArgs(actionParam(params, "rules"))
		if err != nil {
			return nil, err
		}
		if len(a) == 0 {
			return nil, errors.New("请填写规则")
		}
		rules = a
	case "drop":
		ns, err := c.nodes(ctx, c.o.db)
		if err != nil {
			return nil, err
		}
		if me, err := ns[0].c.Do(ctx, "ACL", "WHOAMI").Text(); err == nil && me == user {
			return nil, errors.New("不能删除当前登录的用户")
		}
		return c.aclPlan(ctx, []string{"ACL", "DELUSER", user}, "ACL DELUSER "+rsyntax.ArgString(user), true)
	case "save":
		return c.aclPlan(ctx, []string{"ACL", "SAVE"}, "ACL SAVE", false)
	default:
		return nil, driver.ErrUnsupported
	}
	if op != "create" && op != "readonly" {
		ok, err := exists()
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, driver.ErrNotFound
		}
	}
	args := append([]string{"ACL", "SETUSER", user}, rules...)
	shown := make([]string, len(rules))
	for i, r := range rules {
		shown[i] = rsyntax.ArgString(maskRule(r))
	}
	return c.aclPlan(ctx, args, "ACL SETUSER "+rsyntax.ArgString(user)+" "+strings.Join(shown, " "), false)
}

// aclPlan 在每个节点（集群含从节点）执行同一条 ACL 命令。
func (c *Conn) aclPlan(ctx context.Context, args []string, text string, danger bool) (*driver.Plan, error) {
	ns, err := c.allNodes(ctx)
	if err != nil {
		return nil, err
	}
	plan := &driver.Plan{Atomic: len(ns) == 1}
	if danger {
		plan.Warnings = []string{"删除后不能撤销"}
	}
	if len(ns) > 1 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("ACL 不随集群复制：在全部 %d 个节点上各执行一次", len(ns)))
	}
	av := make([]any, len(args))
	for i, a := range args {
		av[i] = a
	}
	for _, n := range ns {
		n := n
		t := text
		if len(ns) > 1 {
			t += "（" + n.addr + "）"
		}
		plan.Steps = append(plan.Steps, driver.PlanStep{Text: t, Run: func(ctx context.Context) error {
			if err := c.writable(); err != nil {
				return err
			}
			if err := n.c.Do(ctx, av...).Err(); err != nil && err != goredis.Nil {
				return friendly(err)
			}
			return nil
		}})
	}
	return plan, nil
}

var _ driver.AccountAdmin = (*Conn)(nil)
