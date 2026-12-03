//! 实例管理 → 用户（网页版 AdminUsersPage.vue）：列表、新建（临时口令只显示一次）、邀请链接、
//! 重置口令 / 两步验证、设为或取消实例管理员、停用 / 启用、删除。需要二次验证的操作走 `with_reauth`。

use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gio, glib};
use serde_json::{json, Value};

use super::common::{self, Table};
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::{icons, tr};
use crate::features::settings::{current, with_reauth};
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::util;

struct UsersPage {
    server: String,
    body: gtk::Box,
}

impl UsersPage {
    fn load(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = api::get(&me.server, "/admin/users").await;
            util::clear_box(&me.body);
            match r {
                Ok(v) => {
                    let w = Rc::downgrade(&me);
                    let reload: Rc<dyn Fn()> = Rc::new(move || {
                        if let Some(p) = w.upgrade() {
                            p.load();
                        }
                    });
                    render(&me.body, &me.server, api::arr(&v, "users"), Some(reload));
                }
                Err(e) => me.body.append(&util::message_box("error", &e.text())),
            }
        });
    }
}

pub fn page() -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, _, _)) = current() else { return root.upcast() };
    let invite = util::button(Some("link"), &tr("settings.invite"));
    let add = util::button(Some("plus"), &tr("settings.newUser"));
    add.add_css_class("suggested-action");
    root.append(&common::header(&tr("settings.users"), "", &[invite.upcast_ref(), add.upcast_ref()]));
    let body = util::vbox(0);
    body.append(&util::spinner());
    root.append(&body);
    let p = Rc::new(UsersPage { server: server.clone(), body });
    p.load();
    {
        let p = p.clone();
        add.connect_clicked(move |b| {
            let parent = util::root_window(b);
            let p = p.clone();
            glib::spawn_future_local(async move {
                if create_dialog(parent.as_ref(), &p.server).await {
                    p.load();
                }
            });
        });
    }
    invite.connect_clicked(move |b| {
        let parent = util::root_window(b);
        let server = server.clone();
        glib::spawn_future_local(async move {
            let ws = current().map(|(_, w, _)| w).unwrap_or_default();
            match api::post(&server, "/admin/invites", json!({"role": "user", "workspace_id": ws, "workspace_role": "member"})).await {
                Ok(v) => {
                    let (link, reachable) = crate::features::reports::public_link(&server, "", api::s(&v, "path"));
                    let extra = if reachable { None } else { Some(tr("linux.reports.localLinkHint")) };
                    common::show_secret(parent.as_ref(), &tr("settings.inviteLink"), &tr("settings.shownOnce"), &link, extra).await;
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    });
    root.upcast()
}

fn render(body: &gtk::Box, server: &str, users: &[Value], reload: Option<Rc<dyn Fn()>>) {
    let me = ctx().server(server).and_then(|s| s.user).map(|u| u.id).unwrap_or_default();
    let t = Table::new(&[&tr("common.user"), &tr("common.role"), &tr("auth.mfaTitle"), &tr("settings.lastLogin"), ""]);
    for u in users {
        let active = api::s(u, "status") == "active" || api::s(u, "status").is_empty();
        let name = {
            let d = api::s(u, "display_name");
            if d.is_empty() {
                api::s(u, "username").to_string()
            } else {
                d.to_string()
            }
        };
        let mut sub = format!("@{}", api::s(u, "username"));
        if !api::s(u, "email").is_empty() {
            sub.push_str(&format!(" · {}", api::s(u, "email")));
        }
        let user_cell = common::two_lines(&name, &sub, false);
        let roles = util::hbox(4);
        let admin = api::s(u, "role") == "admin";
        roles.append(&util::badge(&if admin { tr("settings.instanceAdmin") } else { tr("settings.instanceUser") }, if admin { "accent" } else { "" }));
        if api::b(u, "local_owner") {
            let b = util::badge(&tr("client.admin.local_owner"), "");
            b.set_tooltip_text(Some(&tr("client.admin.local_owner_help")));
            roles.append(&b);
        }
        if !active {
            roles.append(&util::badge(&tr("common.disabled"), "danger"));
        }
        let totp = common::muted_cell(&if api::b(u, "totp_enabled") { tr("common.enabled") } else { "—".to_string() });
        let last = {
            let at = api::i(u, "last_login_at");
            if at > 0 {
                let ip = api::s(u, "last_login_ip");
                format!("{}{}", crate::features::reports::format_relative(at), if ip.is_empty() { String::new() } else { format!(" · {ip}") })
            } else {
                "—".to_string()
            }
        };
        let last_cell = common::muted_cell(&last);
        let more = gtk::MenuButton::new();
        more.set_has_frame(false);
        more.set_child(Some(&icons::image("more", 16)));
        more.set_tooltip_text(Some(&tr("common.actions")));
        let self_row = api::s(u, "id") == me;
        let locked = self_row || api::b(u, "local_owner");
        more.set_sensitive(!locked);
        if !locked {
            attach_menu(&more, server, u, reload.clone());
        }
        let cells: Vec<gtk::Widget> = vec![user_cell, roles.upcast(), totp, last_cell, more.upcast()];
        if !active {
            for c in &cells[..4] {
                c.set_opacity(0.6);
            }
        }
        t.add(&cells);
    }
    body.append(&t.root);
}

/// 每个用户的「…」菜单。
fn attach_menu(btn: &gtk::MenuButton, server: &str, u: &Value, reload: Option<Rc<dyn Fn()>>) {
    let group = gio::SimpleActionGroup::new();
    let admin = api::s(u, "role") == "admin";
    let active = api::s(u, "status") == "active" || api::s(u, "status").is_empty();
    let menu = gio::Menu::new();
    let s1 = gio::Menu::new();
    s1.append(Some(&tr("settings.resetPassword")), Some("user.reset-password"));
    s1.append(Some(&tr("settings.resetTotp")), Some("user.reset-totp"));
    s1.append(Some(&if admin { tr("settings.makeUser") } else { tr("settings.makeAdmin") }), Some("user.role"));
    s1.append(Some(&if active { tr("settings.disable") } else { tr("settings.enable") }), Some("user.status"));
    menu.append_section(None, &s1);
    let s2 = gio::Menu::new();
    s2.append(Some(&tr("common.delete")), Some("user.delete"));
    menu.append_section(None, &s2);
    btn.set_menu_model(Some(&menu));
    for name in ["reset-password", "reset-totp", "role", "status", "delete"] {
        let a = gio::SimpleAction::new(name, None);
        let (server, u, reload, b) = (server.to_string(), u.clone(), reload.clone(), btn.downgrade());
        let n = name.to_string();
        a.connect_activate(move |_, _| {
            let parent = b.upgrade().and_then(|b| util::root_window(&b));
            let (server, u, reload, n) = (server.clone(), u.clone(), reload.clone(), n.clone());
            glib::spawn_future_local(async move {
                if run_action(parent.as_ref(), &server, &u, &n).await {
                    if let Some(f) = reload {
                        f();
                    }
                }
            });
        });
        group.add_action(&a);
    }
    btn.insert_action_group("user", Some(&group));
}

/// 执行一个用户操作；需要刷新列表时返回 true。
async fn run_action(parent: Option<&gtk::Window>, server: &str, u: &Value, action: &str) -> bool {
    let id = api::enc(api::s(u, "id"));
    let name = api::s(u, "username").to_string();
    let admin = api::s(u, "role") == "admin";
    let active = api::s(u, "status") == "active" || api::s(u, "status").is_empty();
    let s = server.to_string();
    match action {
        "reset-password" => {
            if !dialogs::confirm(parent, &tr("settings.resetPassword"), &trf!("linux.admin.resetPasswordConfirm", name = name), &tr("settings.resetPassword"), true).await {
                return false;
            }
            let path = format!("/admin/users/{id}/reset-password");
            match with_reauth(server, || {
                let (s, p) = (s.clone(), path.clone());
                async move { api::post(&s, &p, json!({})).await }
            })
            .await
            {
                Ok(v) => {
                    common::show_secret(parent, &tr("settings.tempPassword"), &tr("settings.shownOnce"), api::s(&v, "temp_password"), None).await;
                    false
                }
                Err(e) => {
                    util::toast_error(&e.text());
                    false
                }
            }
        }
        "reset-totp" => {
            if !dialogs::confirm(parent, &tr("settings.resetTotp"), &tr("settings.resetTotpHint"), &tr("settings.resetTotp"), true).await {
                return false;
            }
            let path = format!("/admin/users/{id}/reset-totp");
            match with_reauth(server, || {
                let (s, p) = (s.clone(), path.clone());
                async move { api::post(&s, &p, json!({})).await }
            })
            .await
            {
                Ok(_) => {
                    util::toast_ok(&tr("common.done"));
                    true
                }
                Err(e) => {
                    util::toast_error(&e.text());
                    false
                }
            }
        }
        "role" => {
            let msg = if admin { trf!("linux.admin.makeUserConfirm", name = name) } else { trf!("linux.admin.makeAdminConfirm", name = name) };
            if !dialogs::confirm(parent, &if admin { tr("settings.makeUser") } else { tr("settings.makeAdmin") }, &msg, &tr("common.confirm"), false).await {
                return false;
            }
            let path = format!("/admin/users/{id}");
            let role = if admin { "user" } else { "admin" };
            match with_reauth(server, || {
                let (s, p) = (s.clone(), path.clone());
                async move { api::patch(&s, &p, json!({"role": role})).await }
            })
            .await
            {
                Ok(_) => true,
                Err(e) => {
                    util::toast_error(&e.text());
                    false
                }
            }
        }
        "status" => {
            if active && !dialogs::confirm(parent, &tr("settings.disable"), &trf!("linux.admin.disableConfirm", name = name), &tr("settings.disable"), true).await {
                return false;
            }
            match api::patch(server, &format!("/admin/users/{id}"), json!({"status": if active { "disabled" } else { "active" }})).await {
                Ok(_) => true,
                Err(e) => {
                    util::toast_error(&e.text());
                    false
                }
            }
        }
        "delete" => {
            if !dialogs::confirm(parent, &tr("common.delete"), &trf!("settings.deleteUser", name = name), &tr("common.delete"), true).await {
                return false;
            }
            let path = format!("/admin/users/{id}");
            match with_reauth(server, || {
                let (s, p) = (s.clone(), path.clone());
                async move { api::del(&s, &p).await }
            })
            .await
            {
                Ok(_) => true,
                Err(e) => {
                    util::toast_error(&e.text());
                    false
                }
            }
        }
        _ => false,
    }
}

/// 新建用户：系统生成临时口令（只显示一次），首次登录必须修改；可顺便加入一个空间。
async fn create_dialog(parent: Option<&gtk::Window>, server: &str) -> bool {
    let d = Dialog::new(parent, &tr("settings.newUser"), 460);
    let g = util::FormGrid::new();
    let username = util::entry("", "");
    let display = util::entry("", "");
    let email = util::entry("", "");
    let roles: Vec<(String, String)> = vec![("user".into(), tr("settings.instanceUser")), ("admin".into(), tr("settings.instanceAdmin"))];
    let role = util::dropdown(&roles, "user");
    let mut wss: Vec<(String, String)> = vec![(String::new(), tr("common.none"))];
    if let Some(s) = ctx().server(server) {
        for w in s.workspaces() {
            wss.push((w.id.clone(), w.name.clone()));
        }
    }
    let ws = util::dropdown(&wss, "");
    g.add(&tr("auth.username"), "", &username);
    g.add(&tr("auth.displayName"), "", &display);
    g.add(&tr("auth.email"), "", &email);
    g.add(&tr("settings.instanceRole"), "", &role);
    g.add(&tr("settings.joinWorkspace"), "", &ws);
    d.content.append(&g.grid);
    let hint = util::label(&tr("settings.tempPasswordHint"));
    hint.add_css_class("lemi-muted");
    hint.add_css_class("lemi-small");
    hint.set_wrap(true);
    hint.set_max_width_chars(56);
    d.content.append(&hint);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok = d.add_button(&tr("common.create"), "ok", "primary");
    d.set_default(&ok);
    ok.set_sensitive(false);
    {
        let ok = ok.clone();
        username.connect_changed(move |e| ok.set_sensitive(!e.text().trim().is_empty()));
    }
    username.set_activates_default(true);
    loop {
        if d.run().await.as_deref() != Some("ok") {
            d.close();
            return false;
        }
        let body = json!({
            "username": username.text().trim(), "display_name": display.text().trim(), "email": email.text().trim(),
            "role": util::dropdown_value(&role, &roles), "workspace_id": util::dropdown_value(&ws, &wss), "workspace_role": "member",
        });
        ok.set_sensitive(false);
        match api::post(server, "/admin/users", body).await {
            Ok(v) => {
                d.close();
                let pw = api::s(&v, "temp_password");
                if !pw.is_empty() {
                    common::show_secret(parent, &tr("settings.tempPassword"), &tr("settings.shownOnce"), pw, None).await;
                }
                return true;
            }
            Err(e) => {
                util::toast_error(&e.text());
                ok.set_sensitive(true);
            }
        }
    }
}
