//! 通知（参照网页版 modules/notify）：空间通知渠道（邮件、Webhook、钉钉、企业微信、飞书；新建、编辑、启停、删除、
//! 事件订阅、测试发送、发送记录）与实例的系统邮件服务器。查看渠道要空间成员，修改要空间管理员；
//! 系统邮件服务器只有实例管理员能看能改。渠道改动后通知 `channel_picker` 重新读取。

mod editor;
mod smtp;

use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::selftest::{self, Env, Report};
use crate::core::model::{role_rank, value_text};
use crate::core::{api, icons, strings, tr};
use crate::features::health::kit;
use crate::features::settings;
use crate::trf;
use crate::widgets::channel_picker::{self, kind_name};
use crate::widgets::{dialogs, util};

thread_local! {
    /// 当前显示的通知渠道页（自测用）。
    static CURRENT: RefCell<Weak<ChannelsPage>> = const { RefCell::new(Weak::new()) };
}

/// 设置 → 当前空间 → 通知渠道。
pub fn channels_page() -> gtk::Widget {
    let Some((server, ws, _)) = settings::current() else { return util::vbox(0).upcast() };
    let page = ChannelsPage::new(&server, &ws);
    let root = page.root.clone();
    CURRENT.with(|c| *c.borrow_mut() = Rc::downgrade(&page));
    kit::keep(&root, "lemi-notify-channels", page);
    root.upcast()
}

/// 设置 → 实例管理 → 系统邮件。
pub fn smtp_page() -> gtk::Widget {
    smtp::page()
}

/// 渠道类型的图标。
pub fn kind_icon(kind: &str) -> &'static str {
    match kind {
        "email" => "mail",
        "webhook" => "link",
        _ => "bell",
    }
}

/// 事件的显示名（中文界面用 name，否则 name_en）。
pub fn event_name(events: &[Value], id: &str) -> String {
    match events.iter().find(|e| api::s(e, "id") == id) {
        Some(e) => {
            let en = api::s(e, "name_en");
            if !strings::is_zh() && !en.is_empty() {
                en.to_string()
            } else {
                api::s(e, "name").to_string()
            }
        }
        None => id.to_string(),
    }
}

struct ChannelsPage {
    root: gtk::Box,
    server: String,
    ws: String,
    admin: bool,
    me: RefCell<Weak<ChannelsPage>>,
    meta: RefCell<Value>,
    channels: RefCell<Vec<Value>>,
    list: gtk::ListBox,
    list_stack: gtk::Stack,
    // 发送记录
    logs_section: gtk::Box,
    logs_list: gtk::ListBox,
    logs_stack: gtk::Stack,
    logs: RefCell<Vec<Value>>,
    cursor: RefCell<String>,
    more: gtk::Button,
    filter: gtk::DropDown,
    filter_ids: RefCell<Vec<String>>,
    filter_syncing: Cell<bool>,
    loaded: Cell<bool>,
    logs_loaded: Cell<bool>,
    logs_seq: Cell<u64>,
    testing: RefCell<String>,
}

impl ChannelsPage {
    fn new(server: &str, ws: &str) -> Rc<Self> {
        let admin = kit::ws_rank(server, ws) >= role_rank("admin");
        let root = util::vbox(10);
        // 渠道
        let head = util::hbox(6);
        let title = settings::section(&tr("notify.channels"));
        title.set_margin_bottom(0);
        head.append(&title);
        head.append(&util::info_tip(&format!("{}\n\n{}", tr("notify.channelsIntro"), tr("notify.personal"))));
        head.append(&util::spacer());
        let new_btn = util::button(Some("plus"), &tr("notify.new"));
        new_btn.add_css_class("suggested-action");
        new_btn.set_visible(admin);
        head.append(&new_btn);
        root.append(&head);
        let (frame, list) = kit::framed_list(true);
        let list_stack = gtk::Stack::new();
        list_stack.set_vhomogeneous(false);
        list_stack.add_named(&frame, Some("list"));
        list_stack.add_named(&kit::empty_card(&tr("notify.empty")), Some("empty"));
        let sp = util::spinner();
        sp.set_halign(gtk::Align::Start);
        list_stack.add_named(&sp, Some("loading"));
        list_stack.set_visible_child_name("loading");
        root.append(&list_stack);

        // 发送记录
        let logs_section = util::vbox(10);
        logs_section.set_margin_top(18);
        let lhead = util::hbox(6);
        let ltitle = settings::section(&tr("notify.logs"));
        ltitle.set_margin_bottom(0);
        lhead.append(&ltitle);
        lhead.append(&util::spacer());
        let filter = gtk::DropDown::from_strings(&[tr("linux.notify.allChannels").as_str()]);
        filter.set_tooltip_text(Some(&tr("notify.channels")));
        lhead.append(&filter);
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        lhead.append(&refresh);
        logs_section.append(&lhead);
        let (lframe, logs_list) = kit::framed_list(true);
        let logs_stack = gtk::Stack::new();
        logs_stack.set_vhomogeneous(false);
        logs_stack.add_named(&lframe, Some("list"));
        logs_stack.add_named(&kit::empty_card(&tr("notify.logsEmpty")), Some("empty"));
        logs_stack.set_visible_child_name("empty");
        logs_section.append(&logs_stack);
        let more = gtk::Button::with_label(&tr("health.loadMore"));
        more.add_css_class("flat");
        more.set_halign(gtk::Align::Center);
        more.set_visible(false);
        logs_section.append(&more);
        root.append(&logs_section);

        let page = Rc::new(ChannelsPage {
            root,
            server: server.to_string(),
            ws: ws.to_string(),
            admin,
            me: RefCell::new(Weak::new()),
            meta: RefCell::new(Value::Null),
            channels: RefCell::new(Vec::new()),
            list,
            list_stack,
            logs_section,
            logs_list,
            logs_stack,
            logs: RefCell::new(Vec::new()),
            cursor: RefCell::new(String::new()),
            more: more.clone(),
            filter: filter.clone(),
            filter_ids: RefCell::new(vec![String::new()]),
            filter_syncing: Cell::new(false),
            loaded: Cell::new(false),
            logs_loaded: Cell::new(false),
            logs_seq: Cell::new(0),
            testing: RefCell::new(String::new()),
        });
        page.me.replace(Rc::downgrade(&page));
        {
            let w = Rc::downgrade(&page);
            new_btn.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    me.edit(None);
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            refresh.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    me.load_logs(true);
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            more.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    me.load_logs(false);
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            filter.connect_selected_notify(move |_| {
                if let Some(me) = w.upgrade() {
                    if !me.filter_syncing.get() {
                        me.load_logs(true);
                    }
                }
            });
        }
        page.load();
        page
    }

    fn base(&self) -> String {
        format!("/workspaces/{}/notify", api::enc(&self.ws))
    }

    /// 读渠道类型、事件与渠道列表，再读发送记录。
    fn load(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        let (server, base) = (self.server.clone(), self.base());
        glib::spawn_future_local(async move {
            let k = api::get(&server, &format!("{base}/kinds")).await;
            let c = api::get(&server, &format!("{base}/channels")).await;
            let Some(me) = w.upgrade() else { return };
            match (k, c) {
                (Ok(k), Ok(c)) => {
                    me.meta.replace(k);
                    *me.channels.borrow_mut() = api::arr(&c, "channels").to_vec();
                    me.render();
                }
                (Err(e), _) | (_, Err(e)) => {
                    me.list_stack.set_visible_child_name("empty");
                    util::toast_error(&e.text());
                }
            }
            me.loaded.set(true);
            me.load_logs(true);
        });
    }

    fn events_text(&self, c: &Value) -> String {
        let evs = api::arr(c, "events");
        if evs.is_empty() {
            return tr("notify.eventsAll");
        }
        let meta = self.meta.borrow();
        let all = api::arr(&meta, "events");
        let sep = if strings::is_zh() { "、" } else { ", " };
        evs.iter().filter_map(Value::as_str).map(|id| event_name(all, id)).collect::<Vec<_>>().join(sep)
    }

    fn render(self: &Rc<Self>) {
        util::clear_box_list(&self.list);
        let channels = self.channels.borrow().clone();
        let kinds = api::arr(&self.meta.borrow(), "kinds").to_vec();
        for c in &channels {
            let id = api::s(c, "id").to_string();
            let enabled = c.get("enabled").and_then(Value::as_bool).unwrap_or(true);
            let bx = util::hbox(10);
            let ic = icons::image(kind_icon(api::s(c, "kind")), 16);
            ic.add_css_class("lemi-muted");
            bx.append(&ic);
            let texts = util::vbox(2);
            texts.set_hexpand(true);
            let name_row = util::hbox(6);
            let name = util::label(api::s(c, "name"));
            name.add_css_class("lemi-heading");
            util::ellipsize(&name);
            if !enabled {
                name.add_css_class("lemi-muted");
            }
            name_row.append(&name);
            if !enabled && !self.admin {
                name_row.append(&util::badge(&tr("common.disabled"), ""));
            }
            texts.append(&name_row);
            let mut sub = kind_name(&kinds, api::s(c, "kind"));
            let host = api::s(c, "url_host");
            if !host.is_empty() {
                sub.push_str(&format!(" · {host}"));
            }
            sub.push_str(&format!(" · {}", self.events_text(c)));
            let sl = util::muted_line(&sub);
            sl.add_css_class("lemi-small");
            sl.set_tooltip_text(Some(&sub));
            texts.append(&sl);
            bx.append(&texts);
            if self.admin {
                let sw = gtk::Switch::new();
                sw.set_active(enabled);
                sw.set_valign(gtk::Align::Center);
                sw.set_tooltip_text(Some(&tr("common.enabled")));
                {
                    let w = Rc::downgrade(self);
                    let c2 = c.clone();
                    sw.connect_state_set(move |sw, on| {
                        if let Some(me) = w.upgrade() {
                            me.toggle(&c2, on, sw);
                        }
                        glib::Propagation::Proceed
                    });
                }
                bx.append(&sw);
                let test = gtk::Button::with_label(&tr("notify.test"));
                test.add_css_class("flat");
                test.add_css_class("lemi-flat");
                test.set_valign(gtk::Align::Center);
                {
                    let w = Rc::downgrade(self);
                    let id = id.clone();
                    test.connect_clicked(move |b| {
                        if let Some(me) = w.upgrade() {
                            me.test(&id, b);
                        }
                    });
                }
                bx.append(&test);
                let edit = util::icon_button("edit", &tr("common.edit"));
                {
                    let w = Rc::downgrade(self);
                    let c2 = c.clone();
                    edit.connect_clicked(move |_| {
                        if let Some(me) = w.upgrade() {
                            me.edit(Some(c2.clone()));
                        }
                    });
                }
                bx.append(&edit);
                let del = util::icon_button("trash", &tr("common.delete"));
                {
                    let w = Rc::downgrade(self);
                    let c2 = c.clone();
                    del.connect_clicked(move |_| {
                        if let Some(me) = w.upgrade() {
                            me.remove(&c2);
                        }
                    });
                }
                bx.append(&del);
            }
            self.list.append(&kit::list_row(&bx));
        }
        self.list_stack.set_visible_child_name(if channels.is_empty() { "empty" } else { "list" });
        // 发送记录的渠道筛选
        let cur = self.filter_ids.borrow().get(self.filter.selected() as usize).cloned().unwrap_or_default();
        let mut ids = vec![String::new()];
        let mut names = vec![tr("linux.notify.allChannels")];
        for c in &channels {
            ids.push(api::s(c, "id").to_string());
            names.push(api::s(c, "name").to_string());
        }
        let refs: Vec<&str> = names.iter().map(String::as_str).collect();
        self.filter_syncing.set(true);
        self.filter.set_model(Some(&gtk::StringList::new(&refs)));
        self.filter.set_selected(ids.iter().position(|x| *x == cur).unwrap_or(0) as u32);
        self.filter_syncing.set(false);
        *self.filter_ids.borrow_mut() = ids;
    }

    fn reload_channels(self: &Rc<Self>) {
        channel_picker::invalidate(&self.server, &self.ws);
        let w = Rc::downgrade(self);
        let (server, base) = (self.server.clone(), self.base());
        glib::spawn_future_local(async move {
            let r = api::get(&server, &format!("{base}/channels")).await;
            let Some(me) = w.upgrade() else { return };
            match r {
                Ok(c) => {
                    *me.channels.borrow_mut() = api::arr(&c, "channels").to_vec();
                    me.render();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn toggle(self: &Rc<Self>, c: &Value, on: bool, sw: &gtk::Switch) {
        if c.get("enabled").and_then(Value::as_bool).unwrap_or(true) == on {
            return;
        }
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = format!("{}/channels/{}", self.base(), api::enc(api::s(c, "id")));
        let body = json!({"name": api::s(c, "name"), "kind": api::s(c, "kind"), "enabled": on, "config": c.get("config").cloned().unwrap_or(json!({}))});
        let sw = sw.clone();
        glib::spawn_future_local(async move {
            let r = api::put(&server, &path, body).await;
            let Some(me) = w.upgrade() else { return };
            match r {
                Ok(_) => me.reload_channels(),
                Err(e) => {
                    util::toast_error(&e.text());
                    sw.set_active(!on);
                }
            }
        });
    }

    fn test(self: &Rc<Self>, id: &str, b: &gtk::Button) {
        if !self.testing.borrow().is_empty() {
            return;
        }
        *self.testing.borrow_mut() = id.to_string();
        b.set_sensitive(false);
        b.set_label(&tr("notify.testing"));
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = format!("{}/channels/{}/test", self.base(), api::enc(id));
        let b = b.clone();
        glib::spawn_future_local(async move {
            let r = api::post(&server, &path, json!({})).await;
            b.set_sensitive(true);
            b.set_label(&tr("notify.test"));
            let Some(me) = w.upgrade() else { return };
            me.testing.borrow_mut().clear();
            match r {
                Ok(v) => util::toast_ok(&trf!("notify.testOk", ms = api::i(&v, "latency_ms"))),
                Err(e) => util::toast_error(&trf!("notify.testFailed", e = e.text())),
            }
            me.load_logs(true);
        });
    }

    fn remove(self: &Rc<Self>, c: &Value) {
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = format!("{}/channels/{}", self.base(), api::enc(api::s(c, "id")));
        let name = api::s(c, "name").to_string();
        let parent = util::root_window(&self.root);
        glib::spawn_future_local(async move {
            if !dialogs::confirm(parent.as_ref(), &tr("common.delete"), &trf!("notify.deleteConfirm", name = name), &tr("common.delete"), true).await {
                return;
            }
            let r = api::del(&server, &path).await;
            let Some(me) = w.upgrade() else { return };
            match r {
                Ok(_) => me.reload_channels(),
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 新建（`c` 为 None）或编辑渠道。
    fn edit(self: &Rc<Self>, c: Option<Value>) {
        let w = Rc::downgrade(self);
        let (server, ws) = (self.server.clone(), self.ws.clone());
        let meta = self.meta.borrow().clone();
        let parent = util::root_window(&self.root);
        glib::spawn_future_local(async move {
            if editor::run(parent.as_ref(), &server, &ws, &meta, c.as_ref()).await {
                if let Some(me) = w.upgrade() {
                    me.reload_channels();
                    me.load_logs(true);
                }
            }
        });
    }

    fn load_logs(self: &Rc<Self>, reset: bool) {
        let mut q = json!({"limit": "30"});
        let ch = self.filter_ids.borrow().get(self.filter.selected() as usize).cloned().unwrap_or_default();
        if !ch.is_empty() {
            q["channel"] = json!(ch);
        }
        if !reset {
            let c = self.cursor.borrow().clone();
            if c.is_empty() {
                return;
            }
            q["cursor"] = json!(c);
        }
        let seq = self.logs_seq.get() + 1;
        self.logs_seq.set(seq);
        self.more.set_sensitive(false);
        let w = Rc::downgrade(self);
        let (server, path) = (self.server.clone(), format!("{}/logs", self.base()));
        glib::spawn_future_local(async move {
            let r = api::get_q(&server, &path, q).await;
            let Some(me) = w.upgrade() else { return };
            me.more.set_sensitive(true);
            if me.logs_seq.get() != seq {
                return;
            }
            match r {
                Ok(v) => {
                    let list = api::arr(&v, "logs").to_vec();
                    {
                        let mut cur = me.logs.borrow_mut();
                        if reset {
                            *cur = list;
                        } else {
                            cur.extend(list);
                        }
                    }
                    *me.cursor.borrow_mut() = value_text(v.get("next_cursor").unwrap_or(&Value::Null));
                    me.render_logs();
                }
                Err(e) => util::toast_error(&e.text()),
            }
            me.logs_loaded.set(true);
        });
    }

    fn render_logs(&self) {
        util::clear_box_list(&self.logs_list);
        let logs = self.logs.borrow();
        for l in logs.iter() {
            let st = api::s(l, "status");
            let bx = util::hbox(10);
            let kind = match st {
                "ok" => "success",
                "failed" => "danger",
                _ => "accent",
            };
            let b = util::badge(&tr(&format!("notify.logStatus.{st}")), kind);
            b.set_valign(gtk::Align::Start);
            b.set_margin_top(2);
            bx.append(&b);
            let texts = util::vbox(2);
            texts.set_hexpand(true);
            let title = util::label(api::s(l, "title"));
            util::ellipsize(&title);
            title.set_tooltip_text(Some(api::s(l, "message")).filter(|m| !m.is_empty()));
            texts.append(&title);
            let mut sub = format!("{} · {}", api::s(l, "channel_name"), kit::datetime(api::i(l, "created_at"), true));
            let n = api::i(l, "attempts");
            if n > 1 {
                sub.push_str(&format!(" · {}", trf!("notify.attempts", n = n)));
            }
            let sl = util::muted_line(&sub);
            sl.add_css_class("lemi-small");
            texts.append(&sl);
            let err = api::s(l, "error");
            if !err.is_empty() {
                let e = gtk::Label::new(Some(err));
                e.set_xalign(0.0);
                e.set_wrap(true);
                e.set_wrap_mode(gtk::pango::WrapMode::WordChar);
                e.set_max_width_chars(90);
                e.set_selectable(true);
                e.add_css_class("lemi-danger");
                e.add_css_class("lemi-small");
                texts.append(&e);
            }
            bx.append(&texts);
            self.logs_list.append(&kit::list_row(&bx));
        }
        self.logs_stack.set_visible_child_name(if logs.is_empty() { "empty" } else { "list" });
        self.more.set_visible(!self.cursor.borrow().is_empty() && !logs.is_empty());
    }

    /// 自测：把发送记录滚到可见区域顶部。
    fn scroll_to_logs(&self) {
        let Some(sw) = self.root.ancestor(gtk::ScrolledWindow::static_type()).and_downcast::<gtk::ScrolledWindow>() else { return };
        let Some(child) = sw.child() else { return };
        let adj = sw.vadjustment();
        if let Some(p) = self.logs_section.compute_point(&child, &gtk::graphene::Point::new(0.0, 0.0)) {
            adj.set_value((p.y() as f64 + adj.value() - 8.0).max(0.0));
        }
    }
}

// ---------- 自测 ----------

pub async fn selftest(rep: &mut Report, env: &Env) {
    let server = env.server.clone();
    let ws = env.ws.clone();
    let zh = strings::is_zh();
    let base = format!("/workspaces/{}/notify", api::enc(&ws));

    // 系统邮件服务器（保留域名，不会真的发出）
    let smtp = json!({"host": "smtp.example.invalid", "port": 465, "tls": "ssl", "username": "lemi@example.com", "password": "selftest-only", "from": "Lemi <lemi@example.com>"});
    let r = api::put(&server, "/admin/smtp", smtp).await;
    rep.check(
        "notify.smtp",
        r.map_err(selftest::err_text).and_then(|v| {
            if api::b(&v, "configured") && api::arr(&v, "secrets_set").iter().any(|x| x == "password") {
                Ok(format!("{} configured, password kept", api::s(&v, "host")))
            } else {
                Err(v.to_string())
            }
        }),
    );

    // 两个渠道：Webhook（只订阅三种事件）与使用系统邮件服务器的邮件渠道（全部事件）
    let webhook = json!({"name": if zh { "运维群 Webhook" } else { "Ops webhook" }, "kind": "webhook", "enabled": true,
        "config": {"url": "https://hooks.example.invalid/lemi?token=selftest", "method": "POST", "content_type": "application/json"},
        "events": ["backup_failed", "conn_down", "task_result"]});
    let email = json!({"name": if zh { "值班邮箱" } else { "On-call email" }, "kind": "email", "enabled": true,
        "config": {"recipients": ["ops@example.com", "dba@example.com"], "use_system": true}, "events": []});
    let mut ids = Vec::new();
    let mut errs = Vec::new();
    for body in [webhook, email] {
        match api::post(&server, &format!("{base}/channels"), body).await {
            Ok(v) => ids.push(api::s(&v, "id").to_string()),
            Err(e) => errs.push(selftest::err_text(e)),
        }
    }
    channel_picker::invalidate(&server, &ws);
    rep.check("notify.channels", if errs.is_empty() && ids.len() == 2 { Ok(format!("{} channels", ids.len())) } else { Err(errs.join("; ")) });

    // 测试发送：两个地址都是保留域名，发送必然失败（预期之内），结果写进发送记录
    for id in &ids {
        let r = api::post(&server, &format!("{base}/channels/{}/test", api::enc(id)), json!({})).await;
        rep.check(
            "notify.test",
            Ok(match r {
                Err(e) => format!("expected failure: {}", e.text()),
                Ok(v) => format!("sent in {} ms", api::i(&v, "latency_ms")),
            }),
        );
    }
    // 编辑器里保存前的测试（未保存的飞书机器人），记录里显示为「（未保存）」
    let draft = json!({"name": if zh { "飞书群机器人" } else { "Feishu bot" }, "kind": "feishu", "enabled": true,
        "config": {"url": "https://open.feishu.example.invalid/open-apis/bot/v2/hook/selftest"}, "events": []});
    let r = api::post(&server, &format!("{base}/channels/test"), draft).await;
    rep.check(
        "notify.test_draft",
        Ok(match r {
            Err(e) => format!("expected failure: {}", e.text()),
            Ok(v) => format!("sent in {} ms", api::i(&v, "latency_ms")),
        }),
    );
    let r = api::get_q(&server, &format!("{base}/logs"), json!({"limit": "10"})).await;
    rep.check(
        "notify.logs",
        r.map_err(selftest::err_text).and_then(|v| {
            let n = api::arr(&v, "logs").len();
            if n > ids.len() {
                Ok(format!("{n} log entries"))
            } else {
                Err(format!("only {n} log entries"))
            }
        }),
    );

    let Some((win, stack)) = settings::window_for_selftest() else {
        rep.check("settings-notify-channels", Err("settings window did not open".into()));
        return;
    };
    win.set_default_size(980, 700);
    stack.set_visible_child_name("notify-channels");
    let ok = selftest::wait_until(10, || CURRENT.with(|c| c.borrow().upgrade().map(|p| p.loaded.get() && p.logs_loaded.get()).unwrap_or(false))).await;
    selftest::settle(win.upcast_ref(), 1200).await;
    rep.shot("settings-notify-channels", &win, if ok { None } else { Some("channels page did not load".into()) }).await;

    // 发送记录：按渠道筛选（只看 Webhook 的记录）
    if let Some(p) = CURRENT.with(|c| c.borrow().upgrade()) {
        let total = p.logs.borrow().len();
        let wid = p.channels.borrow().iter().find(|c| api::s(c, "kind") == "webhook").map(|c| api::s(c, "id").to_string()).unwrap_or_default();
        let idx = p.filter_ids.borrow().iter().position(|x| *x == wid);
        let err = match idx {
            Some(i) if !wid.is_empty() => {
                p.filter.set_selected(i as u32);
                let (p2, w2) = (p.clone(), wid.clone());
                let filtered = selftest::wait_until(8, move || {
                    let logs = p2.logs.borrow();
                    !logs.is_empty() && logs.iter().all(|l| api::s(l, "channel_id") == w2)
                })
                .await;
                if filtered {
                    None
                } else {
                    Some(format!("log filter by channel did not apply ({total} entries before)"))
                }
            }
            _ => Some("webhook channel missing from the log filter".to_string()),
        };
        p.scroll_to_logs();
        selftest::settle(win.upcast_ref(), 600).await;
        rep.shot("notify-send-log", &win, err).await;
        p.filter.set_selected(0);
        // 编辑渠道对话框（Webhook：地址是密钥，显示「已设置」）
        let ch = p.channels.borrow().iter().find(|c| api::s(c, "kind") == "webhook").cloned();
        match ch {
            Some(c) => {
                p.edit(Some(c));
                let title = tr("notify.edit");
                let t2 = title.clone();
                if selftest::wait_until(8, move || selftest::window_titled(&t2).is_some()).await {
                    if let Some(d) = selftest::window_titled(&title) {
                        selftest::settle(d.upcast_ref(), 1000).await;
                        rep.shot("notify-channel-editor", &d, None).await;
                        d.close();
                    }
                } else {
                    rep.shot("notify-channel-editor", &win, Some("channel editor did not open".into())).await;
                }
            }
            None => rep.shot("notify-channel-editor", &win, Some("webhook channel not listed".into())).await,
        }
        // 新建渠道：第一步选择类型（等上一个编辑器收尾，同一种对话框同时只开一个）
        selftest::settle(win.upcast_ref(), 400).await;
        p.edit(None);
        let title = tr("notify.new");
        let t2 = title.clone();
        if selftest::wait_until(8, move || selftest::window_titled(&t2).is_some()).await {
            if let Some(d) = selftest::window_titled(&title) {
                selftest::settle(d.upcast_ref(), 800).await;
                rep.shot("notify-channel-new", &d, None).await;
                d.close();
            }
        } else {
            rep.shot("notify-channel-new", &win, Some("new channel dialog did not open".into())).await;
        }
    }

    // 系统邮件服务器
    stack.set_visible_child_name("smtp");
    let ok = selftest::wait_until(10, smtp::loaded).await;
    selftest::settle(win.upcast_ref(), 1000).await;
    rep.shot("settings-smtp", &win, if ok { None } else { Some("smtp page did not load".into()) }).await;
    win.close();
}
