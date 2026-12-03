//! 设置 → 实例管理 → 系统邮件服务器（同网页版 SmtpPage）：找回口令、安全事件提醒与「使用系统邮件服务器」的邮件渠道都用它。
//! 保存与清空要二次验证（本机内核视为已验证）；口令只写不读，可以单独清除；可以发测试邮件（表单填了主机时按表单内容测试）。

use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::core::{api, tr};
use crate::features::health::kit;
use crate::features::settings::{self, with_reauth};
use crate::widgets::{dialogs, util};

thread_local! {
    static CURRENT: RefCell<Weak<SmtpPage>> = const { RefCell::new(Weak::new()) };
}

/// 自测：页面读到了服务器上的设置。
pub fn loaded() -> bool {
    CURRENT.with(|c| c.borrow().upgrade().map(|p| p.loaded.get()).unwrap_or(false))
}

const TLS: [&str; 3] = ["ssl", "starttls", "none"];

struct SmtpPage {
    root: gtk::Box,
    server: String,
    badge: gtk::Label,
    host: gtk::Entry,
    port: gtk::Entry,
    tls: gtk::DropDown,
    from: gtk::Entry,
    user: gtk::Entry,
    pass: gtk::PasswordEntry,
    pass_clear: gtk::Button,
    pass_set: Cell<bool>,
    cleared: Cell<bool>,
    save: gtk::Button,
    clear_all: gtk::Button,
    to: gtk::Entry,
    test: gtk::Button,
    configured: Cell<bool>,
    loaded: Cell<bool>,
}

pub fn page() -> gtk::Widget {
    let Some((server, _, _)) = settings::current() else { return util::vbox(0).upcast() };
    let root = util::vbox(10);
    let head = util::hbox(8);
    let title = settings::section(&tr("notify.smtp"));
    title.set_margin_bottom(0);
    head.append(&title);
    let badge = util::badge(&tr("notify.smtpNotSet"), "");
    head.append(&badge);
    head.append(&util::info_tip(&format!("{}\n\n{}", tr("notify.smtpIntro"), tr("notify.personal"))));
    root.append(&head);

    let g = settings::group();
    let host = util::entry("", "smtp.example.com");
    let port = util::entry("", "465");
    port.set_input_purpose(gtk::InputPurpose::Digits);
    port.set_max_width_chars(8);
    port.set_hexpand(false);
    let tls_opts: Vec<(String, String)> = TLS.iter().map(|t| (t.to_string(), tr(&format!("notify.tls.{t}")))).collect();
    let tls = util::dropdown(&tls_opts, "ssl");
    let from = util::entry("", "Lemi <noreply@example.com>");
    let user = util::entry("", "");
    let pass = util::password_entry("");
    let pass_row = util::hbox(6);
    pass.set_hexpand(true);
    pass_row.append(&pass);
    let pass_clear = gtk::Button::with_label(&tr("notify.clearSecret"));
    pass_clear.add_css_class("flat");
    pass_clear.set_visible(false);
    pass_row.append(&pass_clear);
    g.add(&tr("notify.smtpHost"), "", &host);
    let port_row = util::hbox(0);
    port_row.append(&port);
    g.add(&tr("notify.smtpPort"), "", &port_row);
    g.add(&tr("notify.smtpTls"), "", &tls);
    g.add(&tr("notify.smtpFrom"), "", &from);
    g.add(&tr("notify.smtpUser"), "", &user);
    g.add(&tr("notify.smtpPass"), "", &pass_row);
    g.grid.set_margin_bottom(6);
    root.append(&g.grid);
    let actions = util::hbox(8);
    let save = util::primary(&tr("common.save"));
    save.set_sensitive(false);
    let clear_all = gtk::Button::with_label(&tr("notify.smtpClear"));
    clear_all.add_css_class("flat");
    clear_all.set_visible(false);
    actions.append(&save);
    actions.append(&clear_all);
    root.append(&actions);

    // 测试邮件
    let tsec = util::vbox(8);
    tsec.set_margin_top(18);
    let thead = util::hbox(6);
    let tt = settings::section(&tr("notify.smtpTest"));
    tt.set_margin_bottom(0);
    thead.append(&tt);
    tsec.append(&thead);
    let trow = util::hbox(8);
    let to = util::entry("", &tr("notify.smtpTestToPh"));
    to.set_hexpand(true);
    to.set_input_purpose(gtk::InputPurpose::Email);
    let test = util::button(Some("send"), &tr("notify.smtpTest"));
    test.set_sensitive(false);
    trow.append(&to);
    trow.append(&test);
    tsec.append(&trow);
    root.append(&tsec);

    let p = Rc::new(SmtpPage {
        root: root.clone(),
        server,
        badge,
        host: host.clone(),
        port,
        tls,
        from,
        user,
        pass: pass.clone(),
        pass_clear: pass_clear.clone(),
        pass_set: Cell::new(false),
        cleared: Cell::new(false),
        save: save.clone(),
        clear_all: clear_all.clone(),
        to,
        test: test.clone(),
        configured: Cell::new(false),
        loaded: Cell::new(false),
    });
    {
        let w = Rc::downgrade(&p);
        host.connect_changed(move |_| {
            if let Some(p) = w.upgrade() {
                p.sync_buttons();
            }
        });
    }
    {
        let w = Rc::downgrade(&p);
        pass_clear.connect_clicked(move |b| {
            if let Some(p) = w.upgrade() {
                p.cleared.set(true);
                p.pass.set_text("");
                p.pass.set_property("placeholder-text", "");
                b.set_visible(false);
            }
        });
    }
    {
        let w = Rc::downgrade(&p);
        save.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.save();
            }
        });
    }
    {
        let w = Rc::downgrade(&p);
        clear_all.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.clear_all();
            }
        });
    }
    {
        let w = Rc::downgrade(&p);
        test.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.send_test();
            }
        });
    }
    CURRENT.with(|c| *c.borrow_mut() = Rc::downgrade(&p));
    kit::keep(&root, "lemi-smtp-page", p.clone());
    p.load();
    root.upcast()
}

impl SmtpPage {
    fn load(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        glib::spawn_future_local(async move {
            let r = api::get(&server, "/admin/smtp").await;
            let Some(p) = w.upgrade() else { return };
            match r {
                Ok(v) => p.fill(&v),
                Err(e) => util::toast_error(&e.text()),
            }
            p.loaded.set(true);
        });
    }

    fn fill(&self, v: &Value) {
        let configured = api::b(v, "configured");
        self.configured.set(configured);
        self.badge.set_text(&tr(if configured { "common.enabled" } else { "notify.smtpNotSet" }));
        if configured {
            self.badge.add_css_class("success");
        } else {
            self.badge.remove_css_class("success");
        }
        self.host.set_text(api::s(v, "host"));
        let port = api::i(v, "port");
        self.port.set_text(&if port > 0 { port.to_string() } else { String::new() });
        let tls = {
            let t = api::s(v, "tls");
            if t.is_empty() {
                "ssl"
            } else {
                t
            }
        };
        self.tls.set_selected(TLS.iter().position(|x| *x == tls).unwrap_or(0) as u32);
        self.from.set_text(api::s(v, "from"));
        self.user.set_text(api::s(v, "username"));
        let set = api::arr(v, "secrets_set").iter().any(|x| x == "password");
        self.pass_set.set(set);
        self.cleared.set(false);
        self.pass.set_text("");
        self.pass.set_property("placeholder-text", if set { tr("notify.secretKept") } else { String::new() });
        self.pass_clear.set_visible(set);
        self.clear_all.set_visible(configured);
        self.sync_buttons();
    }

    fn sync_buttons(&self) {
        let has_host = !self.host.text().trim().is_empty();
        self.save.set_sensitive(has_host);
        self.test.set_sensitive(has_host || self.configured.get());
    }

    fn body(&self) -> Value {
        let mut b = json!({
            "host": self.host.text().trim(),
            "port": self.port.text().trim().parse::<i64>().unwrap_or(0),
            "tls": TLS.get(self.tls.selected() as usize).copied().unwrap_or("ssl"),
            "username": self.user.text().trim(),
            "password": self.pass.text().to_string(),
            "from": self.from.text().trim(),
        });
        if self.cleared.get() && self.pass.text().is_empty() {
            b["clear"] = json!(["password"]);
        }
        b
    }

    fn save(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let body = self.body();
        self.save.set_sensitive(false);
        glib::spawn_future_local(async move {
            let s2 = server.clone();
            let r = with_reauth(&server, move || {
                let (s, b) = (s2.clone(), body.clone());
                async move { api::put(&s, "/admin/smtp", b).await }
            })
            .await;
            let Some(p) = w.upgrade() else { return };
            p.sync_buttons();
            match r {
                Ok(v) => {
                    p.fill(&v);
                    util::toast_ok(&tr("common.saved"));
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn clear_all(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let parent = util::root_window(&self.root);
        glib::spawn_future_local(async move {
            if !dialogs::confirm(parent.as_ref(), &tr("notify.smtpClear"), &tr("notify.smtpClearConfirm"), &tr("notify.smtpClear"), true).await {
                return;
            }
            let s2 = server.clone();
            let r = with_reauth(&server, move || {
                let s = s2.clone();
                async move { api::put(&s, "/admin/smtp", json!({"host": ""})).await }
            })
            .await;
            let Some(p) = w.upgrade() else { return };
            match r {
                Ok(v) => p.fill(&v),
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn send_test(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        // 表单填了主机时按表单内容测试（口令留空沿用已保存的）
        let mut body = json!({"to": self.to.text().trim()});
        if !self.host.text().trim().is_empty() {
            body["config"] = self.body();
        }
        self.test.set_sensitive(false);
        glib::spawn_future_local(async move {
            let r = api::post(&server, "/admin/smtp/test", body).await;
            let Some(p) = w.upgrade() else { return };
            p.sync_buttons();
            match r {
                Ok(_) => util::toast_ok(&tr("notify.smtpSent")),
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }
}
