package tools_test

import (
	"context"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/aitest"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/tools"
)

// TestLocalOnlyVisibility 本机文件连接（docs/desktop.md §5.3）：本机所有者在本机界面里的智能体按档位可用；
// MCP 与定时任务即使以本机所有者身份、授权里写了它也看不见；其他用户一律看不见（与不存在一样）。
func TestLocalOnlyVisibility(t *testing.T) {
	f := aitest.New(t)
	ctx := context.Background()
	normal := f.SQLite(t, "normal", conns.AIRead, nil)
	local := f.SQLite(t, "local", conns.AIRead, nil)
	if _, err := f.Store.Exec(ctx, `UPDATE connections SET local_only = 1 WHERE id = ?`, local.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Store.Exec(ctx, `UPDATE users SET local_owner = 1 WHERE id = ?`, f.Owner.ID); err != nil {
		t.Fatal(err)
	}
	owner, _ := f.Accounts.UserByID(ctx, f.Owner.ID)
	local, _ = f.Conns.Get(ctx, local.ID)
	if !local.LocalOnly {
		t.Fatal("连接应带 local_only")
	}
	visible := func(env *tools.Env) map[string]bool {
		list, err := env.Visible()
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, a := range list {
			out[a.Conn.ID] = true
		}
		return out
	}
	env := f.Env(owner)
	env.Source = audit.SrcAgent
	if v := visible(env); !v[local.ID] || !v[normal.ID] {
		t.Fatalf("本机界面的智能体应能用本机文件连接：%v", v)
	}
	if _, err := env.Access(local.ID); err != nil {
		t.Fatalf("按 ID 取本机文件连接：%v", err)
	}
	grant := tools.Grant{local.ID: conns.AIRead, normal.ID: conns.AIRead} // 授权里写了也不行
	for _, src := range []string{audit.SrcMCP, audit.SrcTask} {
		e := f.Env(owner)
		e.Source, e.Grant = src, grant
		if v := visible(e); v[local.ID] || !v[normal.ID] {
			t.Fatalf("%s 不应看见本机文件连接：%v", src, v)
		}
		if _, err := e.Access(local.ID); err == nil {
			t.Fatalf("%s 按 ID 也不能用本机文件连接", src)
		}
	}
	// 其他用户（例如经对外服务登录的成员）看不见
	m := f.Env(f.Member)
	m.Source = audit.SrcAgent
	if v := visible(m); v[local.ID] || !v[normal.ID] {
		t.Fatalf("其他用户不应看见本机文件连接：%v", v)
	}
	if lvl := f.Conns.Access(ctx, f.Member, local); lvl != conns.LevelNone {
		t.Fatalf("其他用户的权限应为 none：%s", lvl)
	}
	// 只带 ID 的用户对象（按用户推送健康状态时）也认得出本机所有者
	if lvl := f.Conns.Access(ctx, &accounts.User{ID: owner.ID}, local); lvl == conns.LevelNone {
		t.Fatal("只带 ID 的本机所有者也应看得见")
	}
}
