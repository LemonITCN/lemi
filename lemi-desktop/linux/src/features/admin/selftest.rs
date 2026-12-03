//! 设置窗口里账号、空间与实例管理页的自测：先经真接口造数据（普通用户与停用用户、个人指令、空间约定、
//! 访问令牌），逐页截图；打开模型供应商编辑、新建访问令牌、审计详情三个对话框截图；导出两种审计 CSV 并核对内容。

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::selftest::{err_text, find_all, settle, wait_until, window_titled, Env, Report};
use crate::core::api;
use crate::core::tr;
use crate::features::settings::with_reauth;

async fn ensure_user(server: &str, ws: &str, username: &str, display: &str, disabled: bool) -> Result<(), String> {
    let list = api::get(server, "/admin/users").await.map_err(err_text)?;
    let found = api::arr(&list, "users").iter().find(|u| api::s(u, "username") == username).cloned();
    let id = match found {
        Some(u) => api::s(&u, "id").to_string(),
        None => {
            let v = api::post(
                server,
                "/admin/users",
                json!({"username": username, "display_name": display, "email": format!("{username}@example.com"), "role": "user", "workspace_id": ws, "workspace_role": "member"}),
            )
            .await
            .map_err(err_text)?;
            api::s(v.get("user").unwrap_or(&v), "id").to_string()
        }
    };
    if disabled {
        api::patch(server, &format!("/admin/users/{}", api::enc(&id)), json!({"status": "disabled"})).await.map_err(err_text)?;
    }
    Ok(())
}

async fn seed(server: &str, env: &Env) -> Result<String, String> {
    let zh = crate::core::strings::is_zh();
    let ws = env.ws.as_str();
    ensure_user(server, ws, "analyst", if zh { "数据分析" } else { "Data analyst" }, false).await?;
    ensure_user(server, ws, "intern", if zh { "实习生" } else { "Intern" }, true).await?;
    let me_text = if zh { "金额统一保留两位小数；时间按北京时间；回答用中文。" } else { "Round amounts to two decimals; use UTC+8 for times." };
    api::put(server, "/me/ai", json!({"instructions": me_text})).await.map_err(err_text)?;
    let ws_text = if zh { "orders.status = 'refunded' 表示已退款；GMV 不含退款订单。" } else { "orders.status = 'refunded' means refunded; GMV excludes refunded orders." };
    // 空间只允许自测模型（页面上能看到勾选的模型列表）
    let model = api::s(&env.seed, "model_ref");
    let models: Vec<&str> = if model.is_empty() { vec![] } else { vec![model] };
    api::put(server, &format!("/workspaces/{}/ai/settings", api::enc(ws)), json!({"models": models, "default_model": "", "instructions": ws_text})).await.map_err(err_text)?;
    // 访问令牌（本机所有者经进程内通道，不需要二次验证）
    let mut levels = serde_json::Map::new();
    levels.insert(env.conn.id.clone(), json!("read"));
    let body = json!({"name": if zh { "笔记本上的 Claude Code" } else { "Claude Code on my laptop" }, "workspace_id": ws, "levels": levels, "expires_days": 30});
    let s2 = server.to_string();
    let v = with_reauth(server, || {
        let (s, b) = (s2.clone(), body.clone());
        async move { api::post(&s, "/me/mcp/tokens", b).await }
    })
    .await
    .map_err(err_text)?;
    let tok = api::s(&v, "token");
    if !tok.starts_with("lemi_pat_") {
        return Err(format!("unexpected token: {v}"));
    }
    Ok(format!("token {}…", &tok[..tok.len().min(14)]))
}

/// 页面里还有转圈的加载指示。
fn busy(w: &gtk::Widget) -> bool {
    find_all::<gtk::Spinner>(w).iter().any(|s| s.is_mapped() && s.is_spinning())
}

/// 审计 CSV：表头 + 至少一行。
fn check_csv(path: &std::path::Path) -> Result<String, String> {
    let data = std::fs::read(path).map_err(|e| e.to_string())?;
    let text = String::from_utf8_lossy(&data);
    let text = text.trim_start_matches('\u{feff}');
    let lines: Vec<&str> = text.lines().filter(|l| !l.trim().is_empty()).collect();
    match lines.first() {
        Some(h) if h.starts_with("id,time,username") && lines.len() >= 2 => Ok(format!("{} bytes, {} rows", data.len(), lines.len() - 1)),
        Some(h) => Err(format!("{} lines, header: {}", lines.len(), h.chars().take(80).collect::<String>())),
        None => Err("empty file".into()),
    }
}

pub async fn run(rep: &mut Report, env: &Env) {
    let server = env.server.clone();
    rep.check("admin.seed", seed(&server, env).await);

    let Some((win, stack)) = crate::features::settings::window_for_selftest() else {
        rep.check("admin", Err("settings window did not open".into()));
        return;
    };
    win.set_default_size(980, 700);
    let pages = [
        ("users", "settings-users"),
        ("system", "settings-system"),
        ("audit", "settings-audit"),
        ("ws-audit", "settings-ws-audit"),
        ("ai-providers", "settings-ai-providers"),
        ("ai-me", "settings-ai-me"),
        ("mcp", "settings-mcp"),
        ("ai-workspace", "settings-ai-workspace"),
    ];
    for (id, name) in pages {
        if stack.child_by_name(id).is_none() {
            rep.check(name, Err(format!("settings page {id} is not available")));
            continue;
        }
        stack.set_visible_child_name(id);
        settle(win.upcast_ref(), 600).await;
        let st = stack.clone();
        wait_until(10, move || st.visible_child().map(|c| !busy(&c)).unwrap_or(true)).await;
        settle(win.upcast_ref(), 700).await;
        let page = stack.visible_child();
        let err = match (id, &page) {
            ("audit" | "ws-audit", Some(p)) => {
                let n = find_all::<gtk::ListBoxRow>(p).len();
                if n == 0 {
                    Some("no audit entries".to_string())
                } else {
                    None
                }
            }
            ("ai-providers", Some(p)) => {
                if find_all::<gtk::Switch>(p).is_empty() {
                    Some("no providers listed".to_string())
                } else {
                    None
                }
            }
            ("mcp", Some(p)) => {
                if !find_all::<gtk::Label>(p).iter().any(|l| l.text().starts_with("lemi_pat_")) {
                    Some("the new token is not listed".to_string())
                } else {
                    None
                }
            }
            _ => None,
        };
        rep.shot(name, &win, err).await;

        // 对话框
        match id {
            "users" => {
                // 新建用户（临时口令的说明在底部「i」里）、生成邀请链接（只显示一次，本机没开对外服务时有警示）
                for (label, title, shot) in [
                    (tr("settings.newUser"), tr("settings.newUser"), "settings-users-new"),
                    (tr("settings.invite"), tr("settings.inviteLink"), "settings-users-invite"),
                ] {
                    let btn = page.as_ref().and_then(|p| {
                        find_all::<gtk::Button>(p).into_iter().find(|b| find_all::<gtk::Label>(b.upcast_ref()).iter().any(|l| l.text().as_str() == label.as_str()))
                    });
                    let Some(btn) = btn else {
                        rep.check(shot, Err(format!("button {label} not found")));
                        continue;
                    };
                    btn.emit_clicked();
                    let t2 = title.clone();
                    if wait_until(6, move || window_titled(&t2).is_some()).await {
                        if let Some(d) = window_titled(&title) {
                            settle(d.upcast_ref(), 500).await;
                            rep.shot(shot, &d, None).await;
                            d.close();
                        }
                    } else {
                        rep.check(shot, Err(format!("dialog {title} did not open")));
                    }
                    glib::timeout_future(std::time::Duration::from_millis(200)).await;
                }
            }
            "system" => {
                // 下半页：网络策略、查询与 AI 限制、保存
                if let Some(sw) = page.as_ref().and_then(|p| p.clone().downcast::<gtk::ScrolledWindow>().ok()) {
                    let adj = sw.vadjustment();
                    adj.set_value(adj.upper() - adj.page_size());
                    settle(win.upcast_ref(), 500).await;
                    rep.shot("settings-system-end", &win, None).await;
                    adj.set_value(0.0);
                }
            }
            "audit" => {
                // 点第一条看详情
                if let Some(row) = page.as_ref().and_then(|p| find_all::<gtk::ListBoxRow>(p).into_iter().next()) {
                    row.activate();
                    let prefix = format!("{} · ", tr("settings.audit"));
                    let p2 = prefix.clone();
                    let ok = wait_until(6, move || gtk::Window::list_toplevels().into_iter().filter_map(|w| w.downcast::<gtk::Window>().ok()).any(|w| w.is_visible() && w.title().map(|t| t.starts_with(&p2)).unwrap_or(false))).await;
                    if let Some(d) = gtk::Window::list_toplevels().into_iter().filter_map(|w| w.downcast::<gtk::Window>().ok()).find(|w| w.is_visible() && w.title().map(|t| t.starts_with(&prefix)).unwrap_or(false)) {
                        settle(d.upcast_ref(), 400).await;
                        rep.shot("settings-audit-detail", &d, if ok { None } else { Some("detail did not open".into()) }).await;
                        d.close();
                    } else {
                        rep.check("settings-audit-detail", Err("audit detail dialog did not open".into()));
                    }
                }
            }
            "ai-providers" => {
                if let Some(btn) = page.as_ref().and_then(|p| find_all::<gtk::Button>(p).into_iter().find(|b| b.tooltip_text().as_deref() == Some(tr("common.edit").as_str()))) {
                    btn.emit_clicked();
                    let title = tr("agent.prov.edit");
                    let t2 = title.clone();
                    if wait_until(6, move || window_titled(&t2).is_some()).await {
                        if let Some(d) = window_titled(&title) {
                            settle(d.upcast_ref(), 500).await;
                            rep.shot("settings-ai-provider-edit", &d, None).await;
                            d.close();
                        }
                    } else {
                        rep.check("settings-ai-provider-edit", Err("provider dialog did not open".into()));
                    }
                }
            }
            "mcp" => {
                let label = tr("agent.mcp.newToken");
                let btn = page.as_ref().and_then(|p| {
                    find_all::<gtk::Button>(p).into_iter().find(|b| find_all::<gtk::Label>(b.upcast_ref()).iter().any(|l| l.text().as_str() == label.as_str()))
                });
                if let Some(btn) = btn {
                    btn.emit_clicked();
                    let t2 = label.clone();
                    if wait_until(6, move || window_titled(&t2).is_some()).await {
                        if let Some(d) = window_titled(&label) {
                            let d2 = d.clone();
                            wait_until(6, move || find_all::<gtk::DropDown>(d2.upcast_ref()).len() >= 3).await;
                            settle(d.upcast_ref(), 500).await;
                            rep.shot("settings-mcp-new-token", &d, None).await;
                            d.close();
                        }
                    } else {
                        rep.check("settings-mcp-new-token", Err("new token dialog did not open".into()));
                    }
                }
            }
            _ => {}
        }
    }
    win.close();
    glib::timeout_future(std::time::Duration::from_millis(200)).await;

    // 审计 CSV 导出（全局与空间）
    let dir = std::env::temp_dir().join(format!("lemi-selftest-audit-{}", std::process::id()));
    let _ = std::fs::create_dir_all(&dir);
    for (name, ws) in [("audit.export-csv", None), ("audit.export-csv-workspace", Some(env.ws.clone()))] {
        let dest = dir.join(format!("{name}.csv"));
        let progress = std::rc::Rc::new(std::cell::Cell::new(0i64));
        let p2 = progress.clone();
        let r = super::audit::export_csv(&server, ws.as_deref(), &[], &dest, |_| {}, move |done, _| p2.set(done)).await;
        let check = r.map_err(err_text).and_then(|v: Value| {
            let size = api::i(&v, "size");
            check_csv(&dest).map(|s| format!("{s}, reported {size} bytes"))
        });
        rep.check(name, check);
    }
    let _ = std::fs::remove_dir_all(&dir);
}
