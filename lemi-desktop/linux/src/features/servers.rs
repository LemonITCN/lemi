//! 服务器管理与远程登录（docs/desktop.md §4.4、§6）：添加远程 Lemi 服务器（自签名证书核对指纹后信任）、
//! 登录（口令 → 两步验证 / 首次绑定两步验证（二维码位图）/ 必须改口令 → 保存恢复码）、注销、重连、编辑、移除。
//! 登录流程做到一半关掉了的，下次按服务器的 `stage` 接着显示对应的一步。

use std::cell::RefCell;
use std::collections::HashSet;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::Server;
use crate::core::rpc::{call, RpcError};
use crate::core::tr;
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::{qr, util};

thread_local! {
    static OPEN_LOGINS: RefCell<HashSet<String>> = RefCell::new(HashSet::new());
    /// 用户主动退出登录的服务器：状态变成需要登录时不自动弹登录框（对象树里点「登录」再登）。
    static QUIET: RefCell<HashSet<String>> = RefCell::new(HashSet::new());
}

/// 服务器进入「需要登录」时调用：会话失效自动弹登录框，主动退出登录的不弹。
pub fn auto_prompt(server_id: &str) {
    if QUIET.with(|q| q.borrow().contains(server_id)) {
        return;
    }
    prompt_login(server_id);
}

fn parent() -> Option<gtk::Window> {
    crate::app::main_window()
}

/// 证书不受信：显示证书信息与指纹，用户核对后信任。返回是否信任。
pub async fn confirm_tls(extra: &Value) -> bool {
    let changed = extra.get("changed").and_then(Value::as_bool).unwrap_or(false);
    let title = if changed { tr("tls.changed_title") } else { tr("tls.untrusted_title") };
    let d = Dialog::new(parent().as_ref(), &title, 520);
    let desc = util::label(&if changed { tr("tls.changed_desc") } else { tr("tls.untrusted_desc") });
    desc.set_wrap(true);
    d.content.append(&desc);
    let grid = util::FormGrid::new();
    let row = |label: &str, value: &str| {
        let l = gtk::Label::new(Some(value));
        l.set_xalign(0.0);
        l.set_selectable(true);
        l.set_wrap(true);
        l.set_wrap_mode(gtk::pango::WrapMode::Char);
        l.add_css_class("lemi-mono");
        grid.add(label, "", &l);
    };
    row(&tr("tls.subject"), api::s(extra, "subject"));
    row(&tr("tls.issuer"), api::s(extra, "issuer"));
    let na = api::i(extra, "not_after");
    if na > 0 {
        row(&tr("tls.not_after"), &util::format_time(na));
    }
    row(&tr("tls.fingerprint"), api::s(extra, "fingerprint"));
    if changed {
        row(&tr("tls.pinned"), api::s(extra, "pinned"));
    }
    d.content.append(&grid.grid);
    let reason = api::s(extra, "reason");
    if !reason.is_empty() {
        d.content.append(&util::muted(reason));
    }
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok = d.add_button(&tr("tls.trust"), "ok", if changed { "danger" } else { "primary" });
    d.set_default(&ok);
    let r = d.run().await;
    d.close();
    r.as_deref() == Some("ok")
}

/// 添加服务器。
pub fn add_server_dialog() {
    glib::spawn_future_local(async move {
        let d = Dialog::new(parent().as_ref(), &tr("server.add"), 460);
        let grid = util::FormGrid::new();
        let name = util::entry("", "");
        let url = util::entry("", &tr("server.url_placeholder"));
        url.set_activates_default(true);
        grid.add(&tr("server.url"), &tr("server.add_desc"), &url);
        grid.add(&tr("server.name"), "", &name);
        d.content.append(&grid.grid);
        let err = util::message_box("error", "");
        err.set_visible(false);
        d.content.append(&err);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let ok = d.add_button(&tr("common.add"), "ok", "primary");
        d.set_default(&ok);
        url.grab_focus();
        loop {
            let r = d.run().await;
            if r.as_deref() != Some("ok") {
                d.close();
                return;
            }
            ok.set_sensitive(false);
            err.set_visible(false);
            let params = json!({"name": name.text().trim(), "url": url.text().trim()});
            let mut res = call("servers.add", params.clone()).await;
            if let Err(e) = &res {
                if e.code == "tls_untrusted" {
                    let fp = api::s(&e.extra, "fingerprint").to_string();
                    if confirm_tls(&e.extra).await {
                        match call("servers.trust", json!({"url": url.text().trim(), "fingerprint": fp})).await {
                            Ok(_) => res = call("servers.add", params.clone()).await,
                            Err(e2) => res = Err(e2),
                        }
                    } else {
                        ok.set_sensitive(true);
                        continue;
                    }
                }
            }
            ok.set_sensitive(true);
            match res {
                Ok(v) => {
                    d.close();
                    let id = v.get("server").and_then(|s| s.get("id")).and_then(Value::as_str).unwrap_or("").to_string();
                    let _ = ctx().reload_servers().await;
                    if !id.is_empty() {
                        prompt_login(&id);
                    }
                    return;
                }
                Err(e) => {
                    let msg = if e.code.starts_with("http_3") {
                        let loc = api::s(&e.extra, "location").to_string();
                        if !loc.is_empty() {
                            // 常见：http 跳到 https。把地址换成跳转后的主机
                            if let Some(base) = base_of(&loc) {
                                url.set_text(&base);
                            }
                        }
                        format!("{} → {loc}", e.text())
                    } else {
                        e.text()
                    };
                    err.set_text(&msg);
                    err.set_visible(true);
                }
            }
        }
    });
}

/// `https://host:port/path` → `https://host:port`。
fn base_of(u: &str) -> Option<String> {
    let (scheme, rest) = u.split_once("://")?;
    let host = rest.split('/').next()?;
    Some(format!("{scheme}://{host}"))
}

/// 登录（按服务器当前的 stage 从对应的一步开始）。同一台服务器只开一个登录框。
pub fn prompt_login(server_id: &str) {
    let Some(s) = ctx().server(server_id) else { return };
    if s.is_local() {
        return;
    }
    QUIET.with(|q| q.borrow_mut().remove(server_id));
    let first = OPEN_LOGINS.with(|o| o.borrow_mut().insert(server_id.to_string()));
    if !first {
        return;
    }
    let id = server_id.to_string();
    glib::spawn_future_local(async move {
        login_flow(&s).await;
        OPEN_LOGINS.with(|o| o.borrow_mut().remove(&id));
        let _ = ctx().reload_servers().await;
    });
}

struct LoginUi {
    d: Rc<Dialog>,
    stack: gtk::Stack,
    err: gtk::Label,
    ok: gtk::Button,
}

impl LoginUi {
    fn error(&self, e: &RpcError) {
        let mut msg = e.text();
        if e.code == "too_many_attempts" {
            let s = api::i(&e.extra, "retry_after");
            if s > 0 {
                msg = format!("{msg}（{s}s）");
            }
        }
        self.err.set_text(&msg);
        self.err.set_visible(true);
    }
    fn clear(&self) {
        self.err.set_visible(false);
    }
}

async fn login_flow(s: &Server) {
    let title = trf!("server.login_title", name = s.display_name());
    let d = Dialog::new(parent().as_ref(), &title, 420);
    let stack = gtk::Stack::new();
    stack.set_transition_type(gtk::StackTransitionType::SlideLeft);
    stack.set_vhomogeneous(false);
    d.content.append(&stack);
    if s.insecure {
        let w = util::message_box("error", &tr("server.insecure"));
        d.content.prepend(&w);
    }
    let err = util::message_box("error", "");
    err.set_visible(false);
    d.content.append(&err);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok = d.add_button(&tr("auth.login"), "ok", "primary");
    d.set_default(&ok);
    let ui = LoginUi { d: d.clone(), stack, err, ok };

    // 口令
    let pw_box = util::vbox(8);
    let user = util::entry(&s.username, "");
    user.set_activates_default(true);
    let pass = util::password_entry("");
    pass.set_activates_default(true);
    let g = util::FormGrid::new();
    g.add(&tr("auth.username"), "", &user);
    g.add(&tr("auth.password"), "", &pass);
    pw_box.append(&g.grid);
    ui.stack.add_named(&pw_box, Some("password"));
    // 两步验证
    let totp_box = util::vbox(8);
    totp_box.append(&util::heading(&tr("auth.mfaTitle")));
    totp_box.append(&util::muted(&tr("auth.mfaHint")));
    let code = util::entry("", "000000");
    code.set_activates_default(true);
    code.set_input_purpose(gtk::InputPurpose::FreeForm);
    totp_box.append(&code);
    ui.stack.add_named(&totp_box, Some("totp"));
    // 绑定两步验证
    let setup_box = util::vbox(8);
    setup_box.append(&util::heading(&tr("auth.totpTitle")));
    let setup_hint = util::muted(&tr("auth.totpRequired"));
    setup_box.append(&setup_hint);
    let qr_holder = util::vbox(0);
    qr_holder.add_css_class("lemi-qr");
    qr_holder.set_halign(gtk::Align::Center);
    setup_box.append(&qr_holder);
    let secret_exp = gtk::Expander::new(Some(&tr("auth.totpManual")));
    let secret = gtk::Label::new(None);
    secret.set_selectable(true);
    secret.add_css_class("lemi-mono");
    secret.set_wrap(true);
    secret.set_wrap_mode(gtk::pango::WrapMode::Char);
    secret_exp.set_child(Some(&secret));
    setup_box.append(&secret_exp);
    let setup_code = util::entry("", "000000");
    setup_code.set_activates_default(true);
    setup_box.append(&setup_code);
    ui.stack.add_named(&setup_box, Some("totp_setup"));
    // 恢复码
    let rec_box = util::vbox(8);
    rec_box.append(&util::heading(&tr("auth.recoveryTitle")));
    rec_box.append(&util::muted(&tr("auth.recoveryHint")));
    let codes = gtk::Label::new(None);
    codes.add_css_class("lemi-mono");
    codes.add_css_class("lemi-hintbox");
    codes.set_selectable(true);
    codes.set_xalign(0.0);
    rec_box.append(&codes);
    let copy = util::button(Some("copy"), &tr("common.copy"));
    copy.set_halign(gtk::Align::Start);
    {
        let codes = codes.clone();
        copy.connect_clicked(move |_| {
            util::copy_text(&codes.text());
            util::toast_info(&tr("common.copied"));
        });
    }
    rec_box.append(&copy);
    ui.stack.add_named(&rec_box, Some("recovery"));
    // 改口令
    let cp_box = util::vbox(8);
    cp_box.append(&util::heading(&tr("auth.changePasswordTitle")));
    cp_box.append(&util::muted(&tr("auth.mustChange")));
    let old = util::password_entry(&tr("auth.passwordCurrent"));
    let new1 = util::password_entry(&tr("auth.passwordNew"));
    let new2 = util::password_entry(&tr("auth.passwordConfirm"));
    new2.set_activates_default(true);
    cp_box.append(&old);
    let new_row = util::hbox(6);
    new1.set_hexpand(true);
    new_row.append(&new1);
    new_row.append(&util::info_tip(&tr("auth.passwordHint")));
    cp_box.append(&new_row);
    cp_box.append(&new2);
    ui.stack.add_named(&cp_box, Some("change"));

    let mut stage = s.stage.clone();
    let mut pending_password = String::new();
    let show = |ui: &LoginUi, stage: &str| {
        ui.clear();
        let (page, label) = match stage {
            "totp" => ("totp", tr("auth.verify")),
            "totp_setup" => ("totp_setup", tr("auth.totpBind")),
            "must_change_password" => ("change", tr("common.save")),
            "recovery" => ("recovery", tr("auth.recoverySaved")),
            _ => ("password", tr("auth.login")),
        };
        ui.stack.set_visible_child_name(page);
        ui.ok.set_label(&label);
    };
    show(&ui, &stage);
    if stage == "totp_setup" {
        load_setup(s, &qr_holder, &secret, &ui).await;
    }
    if stage.is_empty() {
        if s.username.is_empty() {
            user.grab_focus();
        } else {
            pass.grab_focus();
        }
    }
    loop {
        let r = ui.d.run().await;
        if r.as_deref() != Some("ok") {
            ui.d.close();
            return;
        }
        ui.ok.set_sensitive(false);
        let res: Result<Value, RpcError> = match stage.as_str() {
            "totp" => call("servers.totp", json!({"id": s.id, "code": code.text().trim()})).await,
            "totp_setup" => call("servers.totp_confirm", json!({"id": s.id, "code": setup_code.text().trim()})).await,
            "must_change_password" => {
                if new1.text() != new2.text() {
                    ui.ok.set_sensitive(true);
                    ui.err.set_text(&tr("auth.passwordMismatch"));
                    ui.err.set_visible(true);
                    continue;
                }
                let o = if old.text().is_empty() { pending_password.clone() } else { old.text().to_string() };
                call("servers.change_password", json!({"id": s.id, "old": o, "new": new1.text().to_string()})).await
            }
            "recovery" => Ok(json!({"stage": "done"})),
            _ => {
                pending_password = pass.text().to_string();
                call("servers.login", json!({"id": s.id, "username": user.text().trim(), "password": pass.text().to_string()})).await
            }
        };
        ui.ok.set_sensitive(true);
        match res {
            Err(e) => ui.error(&e),
            Ok(v) => {
                // 绑定成功：先给用户看恢复码
                if stage == "totp_setup" {
                    let list: Vec<String> = api::arr(&v, "recovery_codes").iter().filter_map(|x| x.as_str().map(String::from)).collect();
                    if !list.is_empty() {
                        codes.set_text(&list.join("\n"));
                        let next = api::s(&v, "stage").to_string();
                        stage = "recovery".into();
                        show(&ui, &stage);
                        // 恢复码页之后的阶段
                        pending_stage(&ui.d, &next);
                        continue;
                    }
                }
                let next = if stage == "recovery" { take_pending_stage(&ui.d) } else { api::s(&v, "stage").to_string() };
                if next == "done" || (next.is_empty() && !stage.is_empty()) {
                    ui.d.close();
                    util::toast_ok(&tr("server.state.connected"));
                    return;
                }
                stage = next;
                show(&ui, &stage);
                if stage == "totp_setup" {
                    load_setup(s, &qr_holder, &secret, &ui).await;
                }
                match stage.as_str() {
                    "totp" => code.grab_focus(),
                    "totp_setup" => setup_code.grab_focus(),
                    "must_change_password" => {
                        if pending_password.is_empty() {
                            old.grab_focus()
                        } else {
                            old.set_text(&pending_password);
                            new1.grab_focus()
                        }
                    }
                    _ => pass.grab_focus(),
                };
            }
        }
    }
}

fn pending_stage(d: &Dialog, stage: &str) {
    unsafe {
        d.window.set_data("lemi-next-stage", stage.to_string());
    }
}

fn take_pending_stage(d: &Dialog) -> String {
    unsafe { d.window.steal_data::<String>("lemi-next-stage").unwrap_or_else(|| "done".into()) }
}

/// 取绑定两步验证用的密钥与二维码。
async fn load_setup(s: &Server, holder: &gtk::Box, secret: &gtk::Label, ui: &LoginUi) {
    util::clear_box(holder);
    holder.append(&util::spinner());
    match call("servers.totp_setup", json!({"id": s.id})).await {
        Ok(v) => {
            util::clear_box(holder);
            let q = v.get("qr").cloned().unwrap_or(Value::Null);
            holder.append(&qr::widget(&q, 200));
            secret.set_text(api::s(&v, "secret"));
        }
        Err(e) => {
            util::clear_box(holder);
            ui.error(&e);
        }
    }
}

pub fn logout(server: &str) {
    let id = server.to_string();
    QUIET.with(|q| q.borrow_mut().insert(id.clone()));
    glib::spawn_future_local(async move {
        if let Err(e) = call("servers.logout", json!({"id": id})).await {
            util::toast_error(&e.text());
        }
        let _ = ctx().reload_servers().await;
    });
}

pub fn reconnect(server: &str) {
    let id = server.to_string();
    glib::spawn_future_local(async move {
        if let Err(e) = call("servers.reconnect", json!({"id": id})).await {
            util::toast_error(&e.text());
        }
    });
}

/// 服务器出错时的处理：证书 → 核对指纹；版本太旧 → 说明；其他 → 编辑地址。
pub fn fix_error(server: &str) {
    let Some(s) = ctx().server(server) else { return };
    match s.error_code.as_str() {
        "tls_untrusted" => {
            let id = s.id.clone();
            let url = s.url.clone();
            let extra = s.error_extra.clone();
            glib::spawn_future_local(async move {
                if confirm_tls(&extra).await {
                    let fp = api::s(&extra, "fingerprint");
                    match call("servers.trust", json!({"id": id, "url": url, "fingerprint": fp})).await {
                        Ok(_) => {
                            let _ = call("servers.reconnect", json!({"id": id})).await;
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                }
            });
        }
        "version_unsupported" => {
            let msg = if s.error.is_empty() { tr("errors.version_unsupported") } else { s.error.clone() };
            glib::spawn_future_local(async move {
                dialogs::alert(None, &tr("server.state.error"), &msg).await;
            });
        }
        _ => edit_server_dialog(server),
    }
}

/// 编辑服务器：名称、地址、颜色（改地址会清除登录状态与受信指纹）。
pub fn edit_server_dialog(server: &str) {
    let Some(s) = ctx().server(server) else { return };
    if s.is_local() {
        return;
    }
    glib::spawn_future_local(async move {
        let d = Dialog::new(parent().as_ref(), &tr("server.edit"), 460);
        let g = util::FormGrid::new();
        let name = util::entry(&s.name, "");
        let url = util::entry(&s.url, &tr("server.url_placeholder"));
        let colors = ["", "#d44c47", "#d9730d", "#cb912f", "#448361", "#337ea9", "#9065b0", "#c14c8a"];
        let opts: Vec<(String, String)> = colors.iter().map(|c| (c.to_string(), if c.is_empty() { tr("common.none") } else { c.to_string() })).collect();
        let color = util::dropdown(&opts, &s.color);
        g.add(&tr("server.name"), "", &name);
        g.add(&tr("server.url"), "", &url);
        g.add(&tr("server.color"), "", &color);
        d.content.append(&g.grid);
        let err = util::message_box("error", "");
        err.set_visible(false);
        d.content.append(&err);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let ok = d.add_button(&tr("common.save"), "ok", "primary");
        d.set_default(&ok);
        loop {
            if d.run().await.as_deref() != Some("ok") {
                d.close();
                return;
            }
            let mut p = json!({"id": s.id, "name": name.text().trim(), "color": util::dropdown_value(&color, &opts)});
            if url.text().trim() != s.url {
                p["url"] = json!(url.text().trim());
            }
            match call("servers.update", p).await {
                Ok(_) => {
                    d.close();
                    let _ = ctx().reload_servers().await;
                    return;
                }
                Err(e) => {
                    err.set_text(&e.text());
                    err.set_visible(true);
                }
            }
        }
    });
}

pub fn remove_server(server: &str) {
    let Some(s) = ctx().server(server) else { return };
    glib::spawn_future_local(async move {
        if !dialogs::confirm(parent().as_ref(), &tr("server.remove"), &trf!("server.remove_confirm", name = s.display_name()), &tr("server.remove"), true).await {
            return;
        }
        match call("servers.remove", json!({"id": s.id})).await {
            Ok(_) => {
                ctx().invalidate_conns(&s.id);
                let _ = ctx().reload_servers().await;
            }
            Err(e) => util::toast_error(&e.text()),
        }
    });
}
