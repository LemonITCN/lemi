//! 设置窗口（§9.2、§9.6）：左边按组列出各页（客户端、我的账号、当前空间、实例管理），右边是页面，第一次显示时才构造。
//! 客户端：通用、编辑器、表格、对外服务（开关、监听、证书、建管理员）、服务器、关于（在线升级，§11.4）；
//! 当前服务器上：个人资料、登录与安全、个人 AI、MCP 与访问令牌；当前空间：基本信息、成员、空间 AI、通知渠道、存储目标、审计；
//! 实例管理（实例管理员）：用户、系统设置、模型供应商、系统邮件、mysqldump 工具、全局审计。页面与网页版设置一一对应。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::theme;
use crate::core::api;
use crate::core::ctx::{ctx, Topic};
use crate::core::rpc::{call, RpcError};
use crate::core::{icons, tr};
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::util;

thread_local! {
    static WINDOW: RefCell<Option<(gtk::Window, gtk::Stack)>> = const { RefCell::new(None) };
}

/// 设置的一页：id、分组（client / account / workspace / admin）、文案键、图标、构造函数。
struct PageDef {
    id: &'static str,
    group: &'static str,
    label: &'static str,
    icon: &'static str,
    build: fn() -> gtk::Widget,
}

fn page_defs() -> Vec<PageDef> {
    vec![
        PageDef { id: "general", group: "client", label: "client.settings.general", icon: "settings", build: || page_general().upcast() },
        PageDef { id: "editor", group: "client", label: "client.settings.editor", icon: "code", build: || page_editor().upcast() },
        PageDef { id: "grid", group: "client", label: "client.settings.grid", icon: "table", build: || page_grid().upcast() },
        PageDef { id: "service", group: "client", label: "client.settings.service", icon: "globe", build: || page_service().upcast() },
        PageDef { id: "servers", group: "client", label: "client.settings.servers", icon: "server", build: || page_servers().upcast() },
        PageDef { id: "about", group: "client", label: "settings.about", icon: "info", build: page_about },
        PageDef { id: "account", group: "account", label: "settings.account", icon: "user", build: || page_account().upcast() },
        PageDef { id: "security", group: "account", label: "settings.security", icon: "shield", build: || page_security().upcast() },
        PageDef { id: "ai-me", group: "account", label: "agent.settings.me", icon: "assistant", build: crate::features::admin::ai_personal_page },
        PageDef { id: "mcp", group: "account", label: "agent.settings.mcp", icon: "plug", build: crate::features::admin::mcp_page },
        PageDef { id: "workspace", group: "workspace", label: "settings.workspace", icon: "settings", build: || page_workspace().upcast() },
        PageDef { id: "members", group: "workspace", label: "settings.members", icon: "users", build: || page_members().upcast() },
        PageDef { id: "ai-workspace", group: "workspace", label: "agent.settings.workspace", icon: "assistant", build: crate::features::admin::ai_workspace_page },
        PageDef { id: "notify-channels", group: "workspace", label: "notify.channels", icon: "bell", build: crate::features::notify::channels_page },
        PageDef { id: "backup-targets", group: "workspace", label: "backup.form.targets", icon: "cloud-up", build: crate::features::backup::targets_page },
        PageDef { id: "ws-audit", group: "workspace", label: "settings.audit", icon: "history", build: || crate::features::admin::audit_page(true) },
        PageDef { id: "users", group: "admin", label: "settings.users", icon: "users", build: crate::features::admin::users_page },
        PageDef { id: "system", group: "admin", label: "settings.system", icon: "server", build: crate::features::admin::system_page },
        PageDef { id: "ai-providers", group: "admin", label: "agent.settings.providers", icon: "sparkle", build: crate::features::admin::ai_providers_page },
        PageDef { id: "smtp", group: "admin", label: "notify.smtp", icon: "mail", build: crate::features::notify::smtp_page },
        PageDef { id: "dumptools", group: "admin", label: "backup.tools.title", icon: "download", build: crate::features::backup::tools_page },
        PageDef { id: "audit", group: "admin", label: "settings.auditAll", icon: "history", build: || crate::features::admin::audit_page(false) },
    ]
}

/// 这一页对当前用户是否可见：空间页至少是空间的查看者（审计要空间管理员），实例管理页要实例管理员。
fn page_visible(d: &PageDef) -> bool {
    match d.group {
        "client" => true,
        "account" => ctx().current_workspace().map(|(s, _)| s.user.is_some()).unwrap_or(false),
        "workspace" => {
            let min = if d.id == "ws-audit" { 3 } else { 1 };
            ctx().current_workspace().map(|(_, w)| w.rank() >= min).unwrap_or(false)
        }
        "admin" => ctx().current_workspace().and_then(|(s, _)| s.user).map(|u| u.is_admin).unwrap_or(false),
        _ => false,
    }
}

/// 分组标题：空间组带空间名，远程服务器的账号与实例管理组带服务器名。
fn group_title(group: &str) -> String {
    let cur = ctx().current_workspace();
    let remote = cur.as_ref().filter(|(s, _)| !s.is_local()).map(|(s, _)| s.display_name());
    match group {
        "client" => tr("client.prefs.group_client"),
        "account" => match remote {
            Some(n) => format!("{} · {n}", tr("settings.groupAccount")),
            None => tr("settings.groupAccount"),
        },
        "workspace" => match cur {
            Some((_, w)) => format!("{} · {}", tr("settings.groupWorkspace"), w.name),
            None => tr("settings.groupWorkspace"),
        },
        _ => match remote {
            Some(n) => format!("{} · {n}", tr("settings.groupAdmin")),
            None => tr("settings.groupAdmin"),
        },
    }
}

/// 打开设置窗口（`page` 指定首先显示的页，见 `page_defs` 的 id）。
pub fn open(page: Option<&str>) {
    let existing = WINDOW.with(|w| w.borrow().clone());
    if let Some((win, stack)) = existing {
        if let Some(p) = page {
            if stack.child_by_name(p).is_some() {
                stack.set_visible_child_name(p);
            }
        }
        win.present();
        return;
    }
    let win = gtk::Window::builder().title(tr("client.settings.title")).default_width(920).default_height(640).build();
    if let Some(m) = crate::app::main_window() {
        win.set_transient_for(Some(&m));
    }
    let hb = gtk::HeaderBar::new();
    win.set_titlebar(Some(&hb));
    let stack = gtk::Stack::new();
    stack.set_transition_type(gtk::StackTransitionType::Crossfade);
    stack.set_hexpand(true);
    WINDOW.with(|w| *w.borrow_mut() = Some((win.clone(), stack.clone())));
    build_content(&win, &stack, page.unwrap_or("general"));
    // 切换了当前服务器 / 工作空间：各页按新的对象重建（停在同一页，不可见了回到通用）
    let wk = win.downgrade();
    let sub = ctx().on(Topic::Current, move || {
        let Some(win) = wk.upgrade() else { return };
        let Some((_, stack)) = WINDOW.with(|w| w.borrow().clone()) else { return };
        let cur = stack.visible_child_name().map(|s| s.to_string()).unwrap_or_else(|| "general".into());
        let fresh = gtk::Stack::new();
        fresh.set_transition_type(gtk::StackTransitionType::Crossfade);
        fresh.set_hexpand(true);
        WINDOW.with(|w| *w.borrow_mut() = Some((win.clone(), fresh.clone())));
        build_content(&win, &fresh, &cur);
    });
    win.connect_close_request(move |_| {
        WINDOW.with(|w| w.borrow_mut().take());
        ctx().off(sub);
        glib::Propagation::Proceed
    });
    let key = gtk::EventControllerKey::new();
    {
        let w = win.downgrade();
        key.connect_key_pressed(move |_, k, _, _| {
            if k == gtk::gdk::Key::Escape {
                if let Some(w) = w.upgrade() {
                    w.close();
                }
                return glib::Propagation::Stop;
            }
            glib::Propagation::Proceed
        });
    }
    win.add_controller(key);
    win.present();
}

/// 左边分组列表 + 右边页面（第一次显示时构造）。
fn build_content(win: &gtk::Window, stack: &gtk::Stack, first: &str) {
    let defs: Vec<PageDef> = page_defs().into_iter().filter(page_visible).collect();
    let list = gtk::ListBox::new();
    list.add_css_class("navigation-sidebar");
    list.set_selection_mode(gtk::SelectionMode::Single);
    let groups: Vec<&'static str> = defs.iter().map(|d| d.group).collect();
    let builders: Rc<Vec<(String, fn() -> gtk::Widget)>> = Rc::new(defs.iter().map(|d| (d.id.to_string(), d.build)).collect());
    for d in &defs {
        let row = gtk::ListBoxRow::new();
        let bx = util::hbox(10);
        bx.set_margin_top(2);
        bx.set_margin_bottom(2);
        bx.append(&icons::image(d.icon, 16));
        let l = util::label(&tr(d.label));
        util::ellipsize(&l);
        bx.append(&l);
        row.set_child(Some(&bx));
        list.append(&row);
        // 页面的外壳：滚动容器，内容第一次显示时才构造
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        stack.add_named(&sw, Some(d.id));
    }
    {
        let groups = groups.clone();
        list.set_header_func(move |row, before| {
            let i = row.index();
            if i < 0 {
                return;
            }
            let g = groups.get(i as usize).copied().unwrap_or("");
            let prev = before.and_then(|b| groups.get(b.index().max(0) as usize).copied());
            if prev == Some(g) {
                row.set_header(None::<&gtk::Widget>);
                return;
            }
            let h = util::label(&group_title(g));
            h.add_css_class("lemi-settings-group");
            util::ellipsize(&h);
            row.set_header(Some(&h));
        });
    }
    let ensure = {
        let builders = builders.clone();
        move |stack: &gtk::Stack| {
            let Some(name) = stack.visible_child_name() else { return };
            let Some(sw) = stack.visible_child().and_downcast::<gtk::ScrolledWindow>() else { return };
            if sw.child().is_some() {
                return;
            }
            let Some((_, build)) = builders.iter().find(|(id, _)| *id == name.as_str()) else { return };
            let clamp = util::vbox(0);
            clamp.set_margin_start(24);
            clamp.set_margin_end(24);
            clamp.set_margin_top(18);
            clamp.set_margin_bottom(24);
            clamp.append(&build());
            sw.set_child(Some(&clamp));
        }
    };
    let syncing = Rc::new(std::cell::Cell::new(false));
    {
        let (stack, syncing, builders) = (stack.clone(), syncing.clone(), builders.clone());
        list.connect_row_selected(move |_, row| {
            if syncing.get() {
                return;
            }
            let Some(row) = row else { return };
            if let Some((id, _)) = builders.get(row.index().max(0) as usize) {
                stack.set_visible_child_name(id);
            }
        });
    }
    {
        let (lw, syncing, builders) = (list.downgrade(), syncing.clone(), builders.clone());
        stack.connect_visible_child_name_notify(move |st| {
            ensure(st);
            let (Some(list), Some(name)) = (lw.upgrade(), st.visible_child_name()) else { return };
            if let Some(i) = builders.iter().position(|(id, _)| *id == name.as_str()) {
                syncing.set(true);
                list.select_row(list.row_at_index(i as i32).as_ref());
                syncing.set(false);
            }
        });
    }
    let side = gtk::ScrolledWindow::new();
    side.set_hscrollbar_policy(gtk::PolicyType::Never);
    side.set_child(Some(&list));
    side.set_size_request(220, -1);
    let paned = gtk::Paned::new(gtk::Orientation::Horizontal);
    paned.set_start_child(Some(&side));
    paned.set_end_child(Some(stack));
    paned.set_resize_start_child(false);
    paned.set_shrink_start_child(false);
    win.set_child(Some(&paned));
    let first = if stack.child_by_name(first).is_some() { first } else { "general" };
    stack.set_visible_child_name(first);
    // 第一页：notify 不一定触发（同名），直接构造并选中
    if let Some(i) = builders.iter().position(|(id, _)| id == first) {
        list.select_row(list.row_at_index(i as i32).as_ref());
    }
    if let Some(sw) = stack.visible_child().and_downcast::<gtk::ScrolledWindow>() {
        if sw.child().is_none() {
            if let Some((_, build)) = builders.iter().find(|(id, _)| id == first) {
                let clamp = util::vbox(0);
                clamp.set_margin_start(24);
                clamp.set_margin_end(24);
                clamp.set_margin_top(18);
                clamp.set_margin_bottom(24);
                clamp.append(&build());
                sw.set_child(Some(&clamp));
            }
        }
    }
}

/// 自测：打开设置窗口并返回它（逐页截图用）。
pub fn window_for_selftest() -> Option<(gtk::Window, gtk::Stack)> {
    open(None);
    WINDOW.with(|w| w.borrow().clone())
}

/// 页面里的小节标题。
pub fn section(title: &str) -> gtk::Label {
    let l = util::heading(title);
    l.add_css_class("lemi-title");
    l.set_margin_bottom(6);
    l
}

/// 小节标题右边带「i」说明气泡。
pub fn section_tip(title: &str, tip: &str) -> gtk::Box {
    let row = util::hbox(6);
    let l = section(title);
    row.append(&l);
    let t = util::info_tip(tip);
    t.set_valign(gtk::Align::Start);
    t.set_margin_top(2);
    row.append(&t);
    row
}

/// 一组「标签 + 控件」的表单。
pub fn group() -> util::FormGrid {
    let g = util::FormGrid::new();
    g.grid.set_margin_bottom(18);
    g
}

/// 当前服务器 / 工作空间（个人与空间页面作用的对象）。
pub fn current() -> Option<(String, String, String)> {
    let (s, w) = ctx().current_workspace()?;
    Some((s.id.clone(), w.id.clone(), s.display_name()))
}

/// 需要二次验证的操作：服务端回 reauth_required 时让用户输口令再重试一次。
pub async fn with_reauth<F, Fut>(server: &str, f: F) -> Result<Value, RpcError>
where
    F: Fn() -> Fut,
    Fut: std::future::Future<Output = Result<Value, RpcError>>,
{
    match f().await {
        Err(e) if e.code == "reauth_required" => {
            let d = Dialog::new(None, &tr("auth.reauthTitle"), 400);
            d.content.append(&util::muted(&tr("auth.reauthHint")));
            let pw = util::password_entry(&tr("auth.password"));
            pw.set_activates_default(true);
            d.content.append(&pw);
            let code = util::entry("", &tr("auth.code"));
            d.content.append(&code);
            d.add_button(&tr("common.cancel"), "cancel", "");
            let ok = d.add_button(&tr("common.confirm"), "ok", "primary");
            d.set_default(&ok);
            if d.run().await.as_deref() != Some("ok") {
                d.close();
                return Err(e);
            }
            let body = if !code.text().trim().is_empty() { json!({"code": code.text().trim()}) } else { json!({"password": pw.text().to_string()}) };
            d.close();
            api::post(server, "/me/reauth", body).await?;
            f().await
        }
        other => other,
    }
}

// ---------- 客户端：通用 ----------

fn page_general() -> gtk::Box {
    let root = util::vbox(4);
    root.append(&section(&tr("client.settings.general")));
    let g = group();
    let c = ctx();
    let langs: Vec<(String, String)> = vec![("".into(), tr("client.settings.lang.system")), ("zh-CN".into(), "简体中文".into()), ("en".into(), "English".into())];
    let lang = util::dropdown(&langs, &c.setting_str("lang", ""));
    g.add(&tr("settings.language"), &tr("linux.settings.langRestart"), &lang);
    let themes: Vec<(String, String)> = vec![("system".into(), tr("client.settings.theme.system")), ("light".into(), tr("client.settings.theme.light")), ("dark".into(), tr("client.settings.theme.dark"))];
    let theme_dd = util::dropdown(&themes, &c.setting_str("theme", "system"));
    g.add(&tr("client.settings.theme"), "", &theme_dd);
    let zooms: Vec<(String, String)> = theme::ZOOM_LEVELS.iter().map(|z| (z.to_string(), format!("{}%", (z * 100.0).round()))).collect();
    let cur_zoom = theme::ZOOM_LEVELS.iter().min_by(|a, b| (*a - theme::zoom()).abs().partial_cmp(&(*b - theme::zoom()).abs()).unwrap()).copied().unwrap_or(1.0);
    let zoom = util::dropdown(&zooms, &cur_zoom.to_string());
    g.add(&tr("client.settings.zoom"), "", &zoom);
    // 关闭窗口时
    let tray_ok = crate::app::tray::available();
    let close_box = util::vbox(4);
    let quit_r = gtk::CheckButton::with_label(&tr("settings.close.quit"));
    let tray_r = gtk::CheckButton::with_label(&tr("settings.close.tray"));
    tray_r.set_group(Some(&quit_r));
    let ca = c.setting_str("close_action", "");
    if ca == "tray" && tray_ok {
        tray_r.set_active(true);
    } else {
        quit_r.set_active(true);
    }
    let quit_row = util::hbox(4);
    quit_row.append(&quit_r);
    quit_row.append(&util::info_tip(&tr("settings.close.quit_desc")));
    close_box.append(&quit_row);
    let tray_row = util::hbox(4);
    tray_row.append(&tray_r);
    tray_row.append(&util::info_tip(&if tray_ok { tr("settings.close.tray_desc") } else { tr("settings.close.tray_unsupported") }));
    close_box.append(&tray_row);
    tray_r.set_sensitive(tray_ok);
    g.add(&tr("settings.close.title"), "", &close_box);
    let switch = |on: bool| {
        let s = gtk::Switch::new();
        s.set_active(on);
        s.set_halign(gtk::Align::Start);
        s
    };
    let confirm = switch(c.setting_bool("confirm_quit", true));
    g.add(&tr("client.settings.confirm_quit"), "", &confirm);
    let restore = switch(c.setting_bool("restore_tabs", true));
    g.add(&tr("client.settings.restore_tabs"), "", &restore);
    let upd = switch(c.setting_bool("check_update", true));
    g.add(&tr("client.settings.check_update"), "", &upd);
    root.append(&g.grid);
    lang.connect_selected_notify(move |dd| ctx().update_settings(json!({"lang": util::dropdown_value(dd, &langs)})));
    theme_dd.connect_selected_notify(move |dd| ctx().update_settings(json!({"theme": util::dropdown_value(dd, &themes)})));
    zoom.connect_selected_notify(move |dd| {
        let v: f64 = util::dropdown_value(dd, &zooms).parse().unwrap_or(1.0);
        ctx().update_settings(json!({"zoom": v}));
    });
    quit_r.connect_toggled(|b| {
        if b.is_active() {
            ctx().update_settings(json!({"close_action": "quit"}));
        }
    });
    tray_r.connect_toggled(|b| {
        if b.is_active() {
            ctx().update_settings(json!({"close_action": "tray"}));
        }
    });
    confirm.connect_active_notify(|s| ctx().update_settings(json!({"confirm_quit": s.is_active()})));
    restore.connect_active_notify(|s| ctx().update_settings(json!({"restore_tabs": s.is_active()})));
    upd.connect_active_notify(|s| ctx().update_settings(json!({"check_update": s.is_active()})));
    root
}

fn num_entry(v: f64) -> gtk::SpinButton {
    let s = gtk::SpinButton::with_range(1.0, 100000.0, 1.0);
    s.set_value(v);
    s.set_halign(gtk::Align::Start);
    s
}

fn page_editor() -> gtk::Box {
    let root = util::vbox(4);
    root.append(&section(&tr("client.settings.editor")));
    let g = group();
    let c = ctx();
    let font = util::entry(&c.setting_str("editor.font", ""), "Monospace");
    g.add(&tr("client.settings.editor.font"), "", &font);
    let size = num_entry(c.setting_f64("editor.font_size", 13.0));
    size.set_range(6.0, 72.0);
    g.add(&tr("client.settings.editor.font_size"), "", &size);
    let tab = num_entry(c.setting_f64("editor.tab_size", 2.0));
    tab.set_range(1.0, 16.0);
    g.add(&tr("client.settings.editor.tab_size"), "", &tab);
    let wrap = gtk::Switch::new();
    wrap.set_active(c.setting_bool("editor.word_wrap", false));
    wrap.set_halign(gtk::Align::Start);
    g.add(&tr("client.settings.editor.word_wrap"), "", &wrap);
    let ln = gtk::Switch::new();
    ln.set_active(c.setting_bool("editor.line_numbers", true));
    ln.set_halign(gtk::Align::Start);
    g.add(&tr("client.settings.editor.line_numbers"), "", &ln);
    root.append(&g.grid);
    font.connect_changed(|e| ctx().update_settings(json!({"editor": {"font": e.text().trim()}})));
    size.connect_value_changed(|s| ctx().update_settings(json!({"editor": {"font_size": s.value()}})));
    tab.connect_value_changed(|s| ctx().update_settings(json!({"editor": {"tab_size": s.value() as i64}})));
    wrap.connect_active_notify(|s| ctx().update_settings(json!({"editor": {"word_wrap": s.is_active()}})));
    ln.connect_active_notify(|s| ctx().update_settings(json!({"editor": {"line_numbers": s.is_active()}})));
    root
}

fn page_grid() -> gtk::Box {
    let root = util::vbox(4);
    root.append(&section(&tr("client.settings.grid")));
    let g = group();
    let c = ctx();
    let size = num_entry(c.setting_f64("grid.font_size", 13.0));
    size.set_range(6.0, 72.0);
    g.add(&tr("client.settings.grid.font_size"), "", &size);
    let rh = num_entry(c.setting_f64("grid.row_height", 24.0));
    rh.set_range(12.0, 80.0);
    g.add(&tr("client.settings.grid.row_height"), "", &rh);
    let ps = num_entry(c.setting_f64("grid.page_size", 500.0));
    g.add(&tr("client.settings.grid.page_size"), "", &ps);
    let nt = util::entry(&c.setting_str("grid.null_text", "NULL"), "NULL");
    g.add(&tr("client.settings.grid.null_text"), "", &nt);
    let df = util::entry(&c.setting_str("grid.date_format", ""), "YYYY-MM-DD HH:mm:ss");
    g.add(&tr("client.settings.grid.date_format"), "", &df);
    root.append(&g.grid);
    size.connect_value_changed(|s| ctx().update_settings(json!({"grid": {"font_size": s.value()}})));
    rh.connect_value_changed(|s| ctx().update_settings(json!({"grid": {"row_height": s.value()}})));
    ps.connect_value_changed(|s| ctx().update_settings(json!({"grid": {"page_size": s.value() as i64}})));
    nt.connect_changed(|e| ctx().update_settings(json!({"grid": {"null_text": e.text().to_string()}})));
    df.connect_changed(|e| ctx().update_settings(json!({"grid": {"date_format": e.text().to_string()}})));
    root
}

// ---------- 对外服务 ----------

/// 托盘菜单「对外服务」开关：打开前若还没有能经网络登录的管理员，先到设置页建一个。
pub fn toggle_service() {
    let on = ctx().service_enabled();
    glib::spawn_future_local(async move {
        if on {
            if !dialogs::confirm(None, &tr("service.title"), &tr("service.stop_confirm"), &tr("common.confirm"), true).await {
                return;
            }
        } else if !ctx().service().get("admin_exists").and_then(Value::as_bool).unwrap_or(false) {
            open(Some("service"));
            return;
        }
        match call("service.set", json!({"enabled": !on})).await {
            Ok(v) => ctx().set_service(v),
            Err(e) => util::toast_error(&e.text()),
        }
    });
}

fn page_service() -> gtk::Box {
    let root = util::vbox(8);
    root.append(&section_tip(&tr("service.title"), &tr("service.desc")));
    let body = util::vbox(8);
    root.append(&body);
    let render: Rc<dyn Fn()> = {
        let body = body.clone();
        Rc::new(move || render_service(&body))
    };
    render();
    let r = render.clone();
    ctx().on(Topic::Service, move || r());
    root
}

fn render_service(body: &gtk::Box) {
    util::clear_box(body);
    let svc = ctx().service();
    let enabled = svc.get("enabled").and_then(Value::as_bool).unwrap_or(false);
    let running = svc.get("running").and_then(Value::as_bool).unwrap_or(enabled);
    let row = util::hbox(10);
    let sw = gtk::Switch::new();
    sw.set_active(enabled);
    row.append(&sw);
    row.append(&util::label(&if running { tr("service.enabled") } else { tr("service.disabled") }));
    body.append(&row);
    if let Some(e) = svc.get("error").and_then(Value::as_str).filter(|e| !e.is_empty()) {
        body.append(&util::message_box("error", &trf!("service.error", error = e)));
    }
    match svc.get("warning").and_then(Value::as_str).unwrap_or("") {
        "" => {}
        w if w.starts_with("insecure_http") => body.append(&util::message_box("info", &tr("service.insecure_warning"))),
        w if w.starts_with("acme_redirect_failed") => body.append(&util::message_box("info", &tr("service.acme_redirect_failed"))),
        w => body.append(&util::message_box("info", w)),
    }
    if svc.get("restart_required").and_then(Value::as_bool).unwrap_or(false) {
        body.append(&util::message_box("info", &tr("service.restart_required")));
    }
    // 访问地址
    let urls: Vec<String> = svc.get("urls").and_then(Value::as_array).map(|a| a.iter().filter_map(|x| x.as_str().map(String::from)).collect()).unwrap_or_default();
    if running && !urls.is_empty() {
        body.append(&util::heading(&tr("service.urls")));
        for u in urls {
            let r = util::hbox(6);
            let l = util::label(&u);
            l.add_css_class("lemi-mono");
            l.set_selectable(true);
            l.set_hexpand(true);
            r.append(&l);
            let c = util::icon_button("copy", &tr("service.copy_url"));
            let u2 = u.clone();
            c.connect_clicked(move |_| {
                util::copy_text(&u2);
                util::toast_info(&tr("common.copied"));
            });
            r.append(&c);
            body.append(&r);
        }
    }
    // 监听与证书
    let g = group();
    let listen = util::entry(svc.get("listen").and_then(Value::as_str).unwrap_or(""), "0.0.0.0:7700");
    g.add(&tr("service.listen"), &tr("service.listen_hint"), &listen);
    let public_url = util::entry(svc.get("public_url").and_then(Value::as_str).unwrap_or(""), "https://lemi.example.com");
    g.add(&tr("service.public_url"), "", &public_url);
    let modes: Vec<(String, String)> = vec![("off".into(), tr("service.tls.off")), ("manual".into(), tr("service.tls.manual")), ("acme".into(), tr("service.tls.acme"))];
    let mode = util::dropdown(&modes, svc.get("tls_mode").and_then(Value::as_str).filter(|s| !s.is_empty()).unwrap_or("off"));
    g.add("TLS", "", &mode);
    let cert = util::entry(svc.get("tls_cert").and_then(Value::as_str).unwrap_or(""), "/etc/ssl/certs/lemi.pem");
    let key = util::entry(svc.get("tls_key").and_then(Value::as_str).unwrap_or(""), "/etc/ssl/private/lemi.key");
    let domains = util::entry(&svc.get("acme_domains").and_then(Value::as_array).map(|a| a.iter().filter_map(|x| x.as_str()).collect::<Vec<_>>().join(", ")).unwrap_or_default(), "lemi.example.com");
    let email = util::entry(svc.get("acme_email").and_then(Value::as_str).unwrap_or(""), "");
    g.add(&tr("service.tls_cert"), "", &cert);
    g.add(&tr("service.tls_key"), "", &key);
    g.add(&tr("service.acme_domains"), "", &domains);
    g.add(&tr("service.acme_email"), "", &email);
    body.append(&g.grid);
    let upd_vis = {
        let (cert, key, domains, email, mode, modes) = (cert.clone(), key.clone(), domains.clone(), email.clone(), mode.clone(), modes.clone());
        move || {
            let m = util::dropdown_value(&mode, &modes);
            for w in [cert.upcast_ref::<gtk::Widget>(), key.upcast_ref()] {
                w.set_sensitive(m == "manual");
            }
            for w in [domains.upcast_ref::<gtk::Widget>(), email.upcast_ref()] {
                w.set_sensitive(m == "acme");
            }
        }
    };
    upd_vis();
    mode.connect_selected_notify(move |_| upd_vis());
    let apply = util::button(Some("check"), &tr("common.apply"));
    apply.set_halign(gtk::Align::Start);
    body.append(&apply);
    let gather = {
        let (listen, public_url, mode, modes, cert, key, domains, email) = (listen.clone(), public_url.clone(), mode.clone(), modes.clone(), cert.clone(), key.clone(), domains.clone(), email.clone());
        move |enabled: bool| {
            json!({
                "enabled": enabled, "listen": listen.text().trim(), "public_url": public_url.text().trim(), "tls_mode": util::dropdown_value(&mode, &modes),
                "tls_cert": cert.text().trim(), "tls_key": key.text().trim(),
                "acme_domains": domains.text().split(',').map(|s| s.trim()).filter(|s| !s.is_empty()).collect::<Vec<_>>(), "acme_email": email.text().trim(),
            })
        }
    };
    let gather = Rc::new(gather);
    {
        let g2 = gather.clone();
        let sw2 = sw.clone();
        apply.connect_clicked(move |_| {
            let body = g2(sw2.is_active());
            glib::spawn_future_local(async move {
                match call("service.set", body).await {
                    Ok(v) => ctx().set_service(v),
                    Err(e) => util::toast_error(&e.text()),
                }
            });
        });
    }
    {
        let g2 = gather.clone();
        sw.connect_state_set(move |sw, on| {
            let body = g2(on);
            let sw = sw.clone();
            glib::spawn_future_local(async move {
                if !on && !dialogs::confirm(None, &tr("service.title"), &tr("service.stop_confirm"), &tr("common.confirm"), true).await {
                    sw.set_active(true);
                    return;
                }
                match call("service.set", body).await {
                    Ok(v) => ctx().set_service(v),
                    Err(e) => {
                        util::toast_error(&e.text());
                        sw.set_active(!on);
                    }
                }
            });
            glib::Propagation::Proceed
        });
    }
    // 建管理员
    if !svc.get("admin_exists").and_then(Value::as_bool).unwrap_or(true) {
        body.append(&section_tip(&tr("service.admin_title"), &tr("service.admin_desc")));
        let g = group();
        let user = util::entry("", "");
        let pw = util::password_entry("");
        let mail = util::entry("", "");
        g.add(&tr("service.admin_username"), "", &user);
        g.add(&tr("service.admin_password"), &tr("auth.passwordHint"), &pw);
        g.add(&tr("service.admin_email"), "", &mail);
        body.append(&g.grid);
        let create = util::primary(&tr("service.admin_create"));
        create.set_halign(gtk::Align::Start);
        body.append(&create);
        create.connect_clicked(move |b| {
            let body = json!({"username": user.text().trim(), "password": pw.text().to_string(), "email": mail.text().trim()});
            let b = b.clone();
            glib::spawn_future_local(async move {
                b.set_sensitive(false);
                match call("service.create_admin", body).await {
                    Ok(_) => {
                        util::toast_ok(&tr("common.saved"));
                        if let Ok(v) = call("service.get", json!({})).await {
                            ctx().set_service(v);
                        }
                    }
                    Err(e) => util::toast_error(&e.text()),
                }
                b.set_sensitive(true);
            });
        });
    }
}

// ---------- 服务器 ----------

fn page_servers() -> gtk::Box {
    let root = util::vbox(8);
    let head = util::hbox(8);
    let t = section(&tr("server.servers"));
    t.set_hexpand(true);
    head.append(&t);
    let add = util::button(Some("plus"), &tr("server.add"));
    add.connect_clicked(|_| crate::features::servers::add_server_dialog());
    head.append(&add);
    root.append(&head);
    let list = util::vbox(6);
    root.append(&list);
    let render: Rc<dyn Fn()> = {
        let list = list.clone();
        Rc::new(move || {
            util::clear_box(&list);
            for s in ctx().servers() {
                let card = util::hbox(10);
                card.add_css_class("lemi-card");
                card.append(&icons::image(if s.is_local() { "monitor" } else { "server" }, 20));
                let col = util::vbox(2);
                col.set_hexpand(true);
                col.append(&util::heading(&s.display_name()));
                let state = tr(&format!("server.state.{}", if s.state.is_empty() { "connecting" } else { &s.state }));
                let meta = [s.url.clone(), state, s.user.as_ref().map(|u| u.username.clone()).unwrap_or_default(), s.version.clone()].into_iter().filter(|x| !x.is_empty()).collect::<Vec<_>>().join(" · ");
                let m = util::muted(&meta);
                m.add_css_class("lemi-small");
                col.append(&m);
                if !s.error.is_empty() {
                    col.append(&util::message_box("error", &s.error));
                }
                card.append(&col);
                if !s.is_local() {
                    let id = s.id.clone();
                    if s.connected() {
                        let b = gtk::Button::with_label(&tr("server.logout"));
                        b.connect_clicked(move |_| crate::features::servers::logout(&id));
                        card.append(&b);
                    } else {
                        let b = gtk::Button::with_label(&tr("auth.login"));
                        let id2 = id.clone();
                        b.connect_clicked(move |_| crate::features::servers::prompt_login(&id2));
                        card.append(&b);
                    }
                    let e = util::icon_button("edit", &tr("server.edit"));
                    let id3 = s.id.clone();
                    e.connect_clicked(move |_| crate::features::servers::edit_server_dialog(&id3));
                    card.append(&e);
                    let r = util::icon_button("trash", &tr("server.remove"));
                    let id4 = s.id.clone();
                    r.connect_clicked(move |_| crate::features::servers::remove_server(&id4));
                    card.append(&r);
                }
                list.append(&card);
            }
        })
    };
    render();
    let r = render.clone();
    ctx().on(Topic::Servers, move || r());
    root
}

// ---------- 个人资料 ----------

fn me_user(server: &str) -> Value {
    ctx().server(server).map(|s| s.bootstrap.get("user").cloned().unwrap_or(Value::Null)).unwrap_or(Value::Null)
}

fn page_account() -> gtk::Box {
    let root = util::vbox(8);
    root.append(&section(&tr("settings.profile")));
    let Some((server, _, sname)) = current() else { return root };
    root.append(&util::muted(&sname));
    let u = me_user(&server);
    let g = group();
    let name = util::entry(api::s(&u, "display_name"), "");
    let email = util::entry(api::s(&u, "email"), "");
    let uname = util::label(api::s(&u, "username"));
    g.add(&tr("auth.username"), "", &uname);
    g.add(&tr("auth.displayName"), "", &name);
    g.add(&tr("auth.email"), "", &email);
    root.append(&g.grid);
    let save = util::primary(&tr("common.save"));
    save.set_halign(gtk::Align::Start);
    save.set_sensitive(server != "local" || !api::b(&u, "local_owner"));
    root.append(&save);
    save.connect_clicked(move |_| {
        let server = server.clone();
        let body = json!({"display_name": name.text().trim(), "email": email.text().trim()});
        glib::spawn_future_local(async move {
            match api::patch(&server, "/me", body).await {
                Ok(_) => {
                    util::toast_ok(&tr("common.saved"));
                    let _ = ctx().reload_servers().await;
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    });
    root
}

// ---------- 登录与安全 ----------

fn page_security() -> gtk::Box {
    let root = util::vbox(8);
    let Some((server, _, sname)) = current() else { return root };
    root.append(&section(&tr("settings.security")));
    root.append(&util::muted(&sname));
    if server == "local" {
        root.append(&util::message_box("info", &tr("client.prefs.local_owner")));
    } else {
        // 改口令
        root.append(&util::heading(&tr("settings.changePassword")));
        let g = group();
        let cur = util::password_entry("");
        let pw1 = util::password_entry("");
        let pw2 = util::password_entry("");
        g.add(&tr("auth.passwordCurrent"), "", &cur);
        g.add(&tr("auth.passwordNew"), &tr("auth.passwordHint"), &pw1);
        g.add(&tr("auth.passwordConfirm"), "", &pw2);
        root.append(&g.grid);
        let change = gtk::Button::with_label(&tr("settings.changePassword"));
        change.set_halign(gtk::Align::Start);
        root.append(&change);
        {
            let server = server.clone();
            change.connect_clicked(move |_| {
                if pw1.text() != pw2.text() {
                    util::toast_error(&tr("auth.passwordMismatch"));
                    return;
                }
                let server = server.clone();
                let body = json!({"current": cur.text().to_string(), "new": pw1.text().to_string()});
                let (cur, pw1, pw2) = (cur.clone(), pw1.clone(), pw2.clone());
                glib::spawn_future_local(async move {
                    match api::post(&server, "/me/password", body).await {
                        Ok(_) => {
                            cur.set_text("");
                            pw1.set_text("");
                            pw2.set_text("");
                            util::toast_ok(&tr("settings.passwordChanged"));
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            });
        }
        // 两步验证
        let u = me_user(&server);
        root.append(&util::heading(&tr("auth.mfaTitle")));
        let on = api::b(&u, "totp_enabled");
        root.append(&util::muted(&if on { trf!("settings.totpOn", n = api::i(&u, "recovery_left")) } else { tr("settings.totpOff") }));
        if on {
            let regen = gtk::Button::with_label(&tr("settings.regenRecovery"));
            regen.set_halign(gtk::Align::Start);
            root.append(&regen);
            let server2 = server.clone();
            regen.connect_clicked(move |_| {
                let server = server2.clone();
                glib::spawn_future_local(async move {
                    let s2 = server.clone();
                    match with_reauth(&server, move || {
                        let s = s2.clone();
                        async move { api::post(&s, "/me/totp/recovery", json!({})).await }
                    })
                    .await
                    {
                        Ok(v) => {
                            let codes: Vec<String> = api::arr(&v, "recovery_codes").iter().filter_map(|x| x.as_str().map(String::from)).collect();
                            dialogs::alert(None, &tr("auth.recoveryTitle"), &format!("{}\n\n{}", tr("auth.recoveryHint"), codes.join("\n"))).await;
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            });
        }
    }
    // 登录设备
    root.append(&section_tip(&tr("settings.sessions"), &tr("settings.sessionsHint")));
    let list = util::vbox(4);
    root.append(&list);
    let load: Rc<dyn Fn()> = {
        let list = list.clone();
        let server = server.clone();
        Rc::new(move || {
            let list = list.clone();
            let server = server.clone();
            glib::spawn_future_local(async move {
                util::clear_box(&list);
                match api::get(&server, "/me/sessions").await {
                    Ok(v) => {
                        for s in api::arr(&v, "sessions") {
                            let row = util::hbox(8);
                            let client = s.get("client").filter(|c| !c.is_null());
                            let name = match client {
                                Some(c) => format!("Lemi · {}", api::s(c, "name")),
                                None => device(api::s(s, "ua")),
                            };
                            let l = util::label(&name);
                            l.set_hexpand(true);
                            row.append(&l);
                            if api::b(s, "current") {
                                row.append(&util::badge(&tr("settings.thisDevice"), "accent"));
                            }
                            let ip = util::muted(api::s(s, "ip"));
                            ip.add_css_class("lemi-mono");
                            row.append(&ip);
                            row.append(&util::muted(&util::format_time(api::i(s, "last_seen_at"))));
                            if !api::b(s, "current") {
                                let out = gtk::Button::with_label(&tr("settings.signOut"));
                                out.add_css_class("flat");
                                let key = api::s(s, "key").to_string();
                                let server = server.clone();
                                let row2 = row.clone();
                                out.connect_clicked(move |_| {
                                    let (key, server, row2) = (key.clone(), server.clone(), row2.clone());
                                    glib::spawn_future_local(async move {
                                        match api::del(&server, &format!("/me/sessions/{}", api::enc(&key))).await {
                                            Ok(_) => row2.set_visible(false),
                                            Err(e) => util::toast_error(&e.text()),
                                        }
                                    });
                                });
                                row.append(&out);
                            }
                            list.append(&row);
                        }
                    }
                    Err(e) => list.append(&util::message_box("error", &e.text())),
                }
            });
        })
    };
    load();
    let others = gtk::Button::with_label(&tr("settings.signOutOthers"));
    others.set_halign(gtk::Align::Start);
    root.append(&others);
    others.connect_clicked(move |_| {
        let server = server.clone();
        let load = load.clone();
        glib::spawn_future_local(async move {
            match api::post(&server, "/me/sessions/revoke-others", json!({})).await {
                Ok(_) => load(),
                Err(e) => util::toast_error(&e.text()),
            }
        });
    });
    root
}

fn device(ua: &str) -> String {
    let os = if ua.contains("Windows") {
        "Windows"
    } else if ua.contains("iPhone") || ua.contains("iPad") {
        "iOS"
    } else if ua.contains("Mac OS") {
        "macOS"
    } else if ua.contains("Android") {
        "Android"
    } else if ua.contains("Linux") {
        "Linux"
    } else {
        ""
    };
    let br = if ua.contains("Edg/") {
        "Edge"
    } else if ua.contains("Chrome/") {
        "Chrome"
    } else if ua.contains("Firefox/") {
        "Firefox"
    } else if ua.contains("Safari/") {
        "Safari"
    } else {
        ""
    };
    let s = [br, os].iter().filter(|x| !x.is_empty()).copied().collect::<Vec<_>>().join(" · ");
    if s.is_empty() {
        ua.chars().take(40).collect()
    } else {
        s
    }
}

// ---------- 工作空间与成员 ----------

fn page_workspace() -> gtk::Box {
    let root = util::vbox(8);
    let Some((server, ws, sname)) = current() else { return root };
    root.append(&section(&tr("settings.wsBasic")));
    root.append(&util::muted(&sname));
    let info = ctx().server(&server).and_then(|s| s.workspaces().into_iter().find(|w| w.id == ws)).unwrap_or_default();
    let g = group();
    let name = util::entry(&info.name, "");
    let desc = util::entry(&info.description, "");
    g.add(&tr("common.name"), "", &name);
    g.add(&tr("common.description"), "", &desc);
    g.add(&tr("settings.myRole"), "", &util::label(&tr(&format!("settings.roles.{}", if info.my_role.is_empty() { "none" } else { &info.my_role }))));
    root.append(&g.grid);
    let save = util::primary(&tr("common.save"));
    save.set_halign(gtk::Align::Start);
    save.set_sensitive(info.rank() >= 3);
    root.append(&save);
    {
        let (server, ws) = (server.clone(), ws.clone());
        save.connect_clicked(move |_| {
            let body = json!({"name": name.text().trim(), "description": desc.text().trim()});
            let (server, ws) = (server.clone(), ws.clone());
            glib::spawn_future_local(async move {
                match api::patch(&server, &format!("/workspaces/{}", api::enc(&ws)), body).await {
                    Ok(_) => {
                        util::toast_ok(&tr("common.saved"));
                        let _ = ctx().reload_servers().await;
                    }
                    Err(e) => util::toast_error(&e.text()),
                }
            });
        });
    }
    root.append(&section_tip(&tr("settings.wsNew"), &tr("settings.wsNewHint")));
    let nrow = util::hbox(6);
    let nname = util::entry("", &tr("common.name"));
    nname.set_hexpand(true);
    let create = gtk::Button::with_label(&tr("common.create"));
    nrow.append(&nname);
    nrow.append(&create);
    root.append(&nrow);
    {
        let server = server.clone();
        create.connect_clicked(move |_| {
            let n = nname.text().trim().to_string();
            if n.is_empty() {
                return;
            }
            let server = server.clone();
            let nname = nname.clone();
            glib::spawn_future_local(async move {
                match api::post(&server, "/workspaces", json!({"name": n})).await {
                    Ok(_) => {
                        nname.set_text("");
                        let _ = ctx().reload_servers().await;
                        util::toast_ok(&tr("common.saved"));
                    }
                    Err(e) => util::toast_error(&e.text()),
                }
            });
        });
    }
    if info.rank() >= 4 {
        root.append(&section_tip(&tr("settings.wsDelete"), &tr("settings.wsDeleteHint")));
        let del = util::danger_button(&tr("settings.wsDelete"));
        del.set_halign(gtk::Align::Start);
        root.append(&del);
        let wname = info.name.clone();
        del.connect_clicked(move |_| {
            let (server, ws, wname) = (server.clone(), ws.clone(), wname.clone());
            glib::spawn_future_local(async move {
                let ok = dialogs::type_confirm(None, &tr("settings.wsDelete"), &tr("settings.wsDeleteHint"), &trf!("settings.wsDeleteConfirm", name = wname), &wname, "", &tr("common.delete")).await;
                if !ok {
                    return;
                }
                let s2 = server.clone();
                let path = format!("/workspaces/{}", api::enc(&ws));
                let wn = wname.clone();
                match with_reauth(&server, move || {
                    let (s, p, w) = (s2.clone(), path.clone(), wn.clone());
                    async move { api::api(&s, "DELETE", &p, None, Some(json!({"confirm_name": w}))).await }
                })
                .await
                {
                    Ok(_) => {
                        let _ = ctx().reload_servers().await;
                    }
                    Err(e) => util::toast_error(&e.text()),
                }
            });
        });
    }
    root
}

fn page_members() -> gtk::Box {
    let root = util::vbox(8);
    let Some((server, ws, sname)) = current() else { return root };
    let _ = &sname;
    root.append(&section_tip(&tr("settings.members"), &tr("settings.membersHint")));
    let my_rank = ctx().server(&server).and_then(|s| s.workspaces().into_iter().find(|w| w.id == ws)).map(|w| w.rank()).unwrap_or(0);
    let list = util::vbox(4);
    root.append(&list);
    let roles = ["viewer", "member", "admin", "owner"];
    let role_opts: Vec<(String, String)> = roles.iter().map(|r| (r.to_string(), tr(&format!("settings.roles.{r}")))).collect();
    let render: Rc<RefCell<Option<Rc<dyn Fn(Value)>>>> = Rc::new(RefCell::new(None));
    let r: Rc<dyn Fn(Value)> = {
        let list = list.clone();
        let server = server.clone();
        let ws = ws.clone();
        let role_opts = role_opts.clone();
        let render = render.clone();
        Rc::new(move |v: Value| {
            util::clear_box(&list);
            for m in api::arr(&v, "members") {
                let row = util::hbox(8);
                let name = format!("{} ({})", api::s(m, "display_name"), api::s(m, "username"));
                let l = util::label(&name);
                l.set_hexpand(true);
                row.append(&l);
                let uid = api::s(m, "user_id").to_string();
                let dd = util::dropdown(&role_opts, api::s(m, "role"));
                dd.set_sensitive(my_rank >= 3);
                {
                    let (server, ws, uid, opts, render) = (server.clone(), ws.clone(), uid.clone(), role_opts.clone(), render.clone());
                    dd.connect_selected_notify(move |dd| {
                        let role = util::dropdown_value(dd, &opts);
                        let (server, ws, uid, render) = (server.clone(), ws.clone(), uid.clone(), render.clone());
                        glib::spawn_future_local(async move {
                            match api::put(&server, &format!("/workspaces/{}/members/{}", api::enc(&ws), api::enc(&uid)), json!({"role": role})).await {
                                Ok(v) => {
                                    let f = render.borrow().clone();
                                    if let Some(f) = f {
                                        f(v);
                                    }
                                }
                                Err(e) => util::toast_error(&e.text()),
                            }
                        });
                    });
                }
                row.append(&dd);
                if my_rank >= 3 {
                    let rm = util::icon_button("trash", &trf!("settings.removeMember", name = api::s(m, "display_name")));
                    let (server, ws, uid, row2) = (server.clone(), ws.clone(), uid.clone(), row.clone());
                    let mname = api::s(m, "display_name").to_string();
                    rm.connect_clicked(move |_| {
                        let (server, ws, uid, row2, mname) = (server.clone(), ws.clone(), uid.clone(), row2.clone(), mname.clone());
                        glib::spawn_future_local(async move {
                            if !dialogs::confirm(None, &tr("settings.members"), &trf!("settings.removeMember", name = mname), &tr("common.remove"), true).await {
                                return;
                            }
                            match api::del(&server, &format!("/workspaces/{}/members/{}", api::enc(&ws), api::enc(&uid))).await {
                                Ok(_) => row2.set_visible(false),
                                Err(e) => util::toast_error(&e.text()),
                            }
                        });
                    });
                    row.append(&rm);
                }
                list.append(&row);
            }
        })
    };
    render.replace(Some(r.clone()));
    {
        let (server, ws, r) = (server.clone(), ws.clone(), r.clone());
        glib::spawn_future_local(async move {
            match api::get(&server, &format!("/workspaces/{}/members", api::enc(&ws))).await {
                Ok(v) => r(v),
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }
    if my_rank >= 3 {
        root.append(&util::heading(&tr("settings.addMember")));
        let row = util::hbox(6);
        let search = gtk::SearchEntry::new();
        search.set_placeholder_text(Some(&tr("settings.searchUser")));
        search.set_hexpand(true);
        row.append(&search);
        root.append(&row);
        let found = util::vbox(2);
        root.append(&found);
        search.connect_search_changed(move |e| {
            let q = e.text().trim().to_string();
            let (server, ws, found, r) = (server.clone(), ws.clone(), found.clone(), r.clone());
            glib::spawn_future_local(async move {
                util::clear_box(&found);
                if q.is_empty() {
                    return;
                }
                match api::get_q(&server, &format!("/workspaces/{}/user-search", api::enc(&ws)), json!({"q": q})).await {
                    Ok(v) => {
                        let users = api::arr(&v, "users");
                        if users.is_empty() {
                            found.append(&util::muted(&tr("settings.noUser")));
                        }
                        for u in users {
                            let b = gtk::Button::with_label(&format!("{} ({})", api::s(u, "display_name"), api::s(u, "username")));
                            b.add_css_class("flat");
                            let uid = api::s(u, "id").to_string();
                            let (server, ws, r) = (server.clone(), ws.clone(), r.clone());
                            b.connect_clicked(move |_| {
                                let (server, ws, uid, r) = (server.clone(), ws.clone(), uid.clone(), r.clone());
                                glib::spawn_future_local(async move {
                                    match api::put(&server, &format!("/workspaces/{}/members/{}", api::enc(&ws), api::enc(&uid)), json!({"role": "member"})).await {
                                        Ok(v) => r(v),
                                        Err(e) => util::toast_error(&e.text()),
                                    }
                                });
                            });
                            found.append(&b);
                        }
                    }
                    Err(e) => found.append(&util::message_box("error", &e.text())),
                }
            });
        });
    }
    root
}

// ---------- 关于（在线升级，§11.4） ----------

fn page_about() -> gtk::Widget {
    crate::features::about::page()
}

/// 自测：「关于」页。
pub async fn selftest_about(rep: &mut crate::app::selftest::Report, env: &crate::app::selftest::Env) {
    crate::features::about::selftest(rep, env).await;
}
