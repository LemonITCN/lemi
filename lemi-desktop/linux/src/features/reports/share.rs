//! 公开链接（网页版 ShareDialog.vue）：访问密码（可选）、有效期；生成后可复制，可撤销。重新生成会让旧链接失效。
//! 实例管理员关闭了公开分享时只显示说明。

use std::rc::Rc;

use gtk::prelude::*;
use serde_json::{json, Value};

use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::{icons, tr};
use crate::trf;
use crate::widgets::dialogs::Dialog;
use crate::widgets::util;

/// 实例是否允许公开分享（bootstrap.system.allow_public_share，没有这个字段按允许）。
fn allowed(server: &str) -> bool {
    ctx().server(server).and_then(|s| s.bootstrap.get("system").and_then(|x| x.get("allow_public_share")).and_then(Value::as_bool)).unwrap_or(true)
}

/// 打开对话框直到关闭（自测可以经 `respond` 驱动：「create」生成、「revoke」撤销、「close」关闭）。
pub async fn run(parent: Option<&gtk::Window>, server: &str, report: &Value) {
    let d = Dialog::new(parent, &tr("reports.shareTitle"), 520);
    let mut report = report.clone();
    let id = api::s(&report, "id").to_string();
    if !allowed(server) {
        d.content.append(&util::muted(&tr("reports.shareDisabled")));
        let ok = d.add_button(&tr("common.close"), "close", "primary");
        d.set_default(&ok);
        let _ = d.run().await;
        d.close();
        return;
    }
    let status = util::hbox(6);
    d.content.append(&status);
    let link_box = util::vbox(6);
    d.content.append(&link_box);
    let g = util::FormGrid::new();
    let pw = util::password_entry(&tr("reports.passwordPh"));
    pw.set_hexpand(true);
    g.add(&tr("reports.password"), "", &pw);
    let days: Vec<(String, String)> = vec![
        ("1".into(), trf!("agent.mcp.days", n = 1)),
        ("7".into(), trf!("agent.mcp.days", n = 7)),
        ("30".into(), trf!("agent.mcp.days", n = 30)),
        ("0".into(), tr("reports.noExpiry")),
    ];
    let validity = util::dropdown(&days, "30");
    validity.set_halign(gtk::Align::Start);
    g.add(&tr("reports.validity"), "", &validity);
    g.grid.set_margin_top(6);
    d.content.append(&g.grid);
    let revoke = gtk::Button::with_label(&tr("reports.revoke"));
    revoke.add_css_class("flat");
    revoke.add_css_class("lemi-danger");
    {
        let d2 = Rc::downgrade(&d);
        revoke.connect_clicked(move |_| {
            if let Some(d) = d2.upgrade() {
                d.respond("revoke");
            }
        });
    }
    d.footer_start.append(&revoke);
    d.add_button(&tr("common.close"), "close", "");
    let create = d.add_button("", "create", "primary");
    d.set_default(&create);

    let render_status = |report: &Value| {
        util::clear_box(&status);
        let share = report.get("share").filter(|s| !s.is_null());
        revoke.set_visible(share.is_some());
        create.set_label(&if share.is_some() { tr("reports.regenerate") } else { tr("reports.createLink") });
        let Some(sh) = share else {
            status.set_visible(false);
            return;
        };
        status.set_visible(true);
        let ic = icons::image("link", 14);
        status.append(&ic);
        status.append(&util::label(&tr("reports.shareActive")));
        if api::b(sh, "has_password") {
            status.append(&util::badge(&tr("reports.hasPassword"), ""));
        }
        let exp = api::i(sh, "expires_at");
        let e = if exp > 0 { trf!("reports.expiresAt", t = super::format_date(exp)) } else { tr("reports.noExpiry") };
        status.append(&util::badge(&e, ""));
    };
    render_status(&report);

    loop {
        match d.run().await.as_deref() {
            Some("create") => {
                create.set_sensitive(false);
                let body = json!({"password": pw.text().to_string(), "expires_days": util::dropdown_value(&validity, &days).parse::<i64>().unwrap_or(30)});
                match api::post(server, &format!("/reports/{}/share", api::enc(&id)), body).await {
                    Ok(v) => {
                        pw.set_text("");
                        let (link, reachable) = super::public_link(server, api::s(&v, "url"), api::s(&v, "path"));
                        show_link(&link_box, &link, reachable);
                        report["share"] = json!({"enabled": true, "has_password": api::b(&v, "has_password"), "expires_at": api::i(&v, "expires_at")});
                        render_status(&report);
                        super::notify_changed(server, &id);
                    }
                    Err(e) => util::toast_error(&e.text()),
                }
                create.set_sensitive(true);
            }
            Some("revoke") => {
                revoke.set_sensitive(false);
                match api::del(server, &format!("/reports/{}/share", api::enc(&id))).await {
                    Ok(_) => {
                        util::clear_box(&link_box);
                        report["share"] = Value::Null;
                        render_status(&report);
                        util::toast_ok(&tr("reports.revoked"));
                        super::notify_changed(server, &id);
                    }
                    Err(e) => util::toast_error(&e.text()),
                }
                revoke.set_sensitive(true);
            }
            _ => break,
        }
    }
    d.close();
}

/// 生成后的链接：可选中、可复制；只在这里显示一次。
fn show_link(bx: &gtk::Box, link: &str, reachable: bool) {
    util::clear_box(bx);
    let row = util::hbox(6);
    row.add_css_class("lemi-hintbox");
    let l = util::label(link);
    l.add_css_class("lemi-mono");
    l.set_selectable(true);
    l.set_wrap(true);
    l.set_wrap_mode(gtk::pango::WrapMode::Char);
    l.set_hexpand(true);
    l.set_max_width_chars(52);
    row.append(&l);
    let copy = util::icon_button("copy", &tr("common.copy"));
    let link2 = link.to_string();
    copy.connect_clicked(move |_| {
        util::copy_text(&link2);
        util::toast_info(&tr("common.copied"));
    });
    row.append(&copy);
    bx.append(&row);
    let hint = util::label(&tr("reports.linkOnce"));
    hint.add_css_class("lemi-muted");
    hint.add_css_class("lemi-small");
    hint.set_wrap(true);
    hint.set_max_width_chars(60);
    bx.append(&hint);
    if !reachable {
        let h2 = util::label(&tr("linux.reports.localLinkHint"));
        h2.add_css_class("lemi-warning");
        h2.add_css_class("lemi-small");
        h2.set_wrap(true);
        h2.set_max_width_chars(60);
        bx.append(&h2);
    }
}
