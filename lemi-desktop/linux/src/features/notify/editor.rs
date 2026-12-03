//! 新建 / 编辑通知渠道（同网页版 ChannelEditor）：先选类型，再填名称、按类型渲染的配置（`FormRenderer`，
//! 密钥只写不读、可选密钥可以清除）、订阅的事件；保存前可以先测试发送（编辑时沿用已保存的密钥）。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::prelude::*;
use serde_json::{json, Value};

use super::{event_name, kind_icon};
use crate::core::model::FormField;
use crate::core::{api, icons, tr};
use crate::features::health::kit;
use crate::trf;
use crate::widgets::channel_picker::{self, kind_name};
use crate::widgets::dialogs::Dialog;
use crate::widgets::form::FormRenderer;
use crate::widgets::util;

/// 选了类型以后的表单。
struct FormState {
    kind: String,
    name: gtk::Entry,
    enabled: gtk::Switch,
    form: Rc<FormRenderer>,
    events: Vec<(String, gtk::CheckButton)>,
}

impl FormState {
    fn body(&self) -> Value {
        let events: Vec<String> = self.events.iter().filter(|(_, c)| c.is_active()).map(|(id, _)| id.clone()).collect();
        json!({
            "name": self.name.text().trim(),
            "kind": self.kind,
            "enabled": self.enabled.is_active(),
            "config": self.form.values(),
            "clear": self.form.cleared(),
            "events": events,
        })
    }
}

/// 构造某种类型的表单（`channel` 为编辑的渠道）。
fn build_form(holder: &gtk::Box, meta: &Value, kind: &str, channel: Option<&Value>, save: &gtk::Button) -> Option<FormState> {
    util::clear_box(holder);
    let kinds = api::arr(meta, "kinds");
    let info = kinds.iter().find(|k| api::s(k, "id") == kind)?;
    let fields: Vec<FormField> = serde_json::from_value(info.get("fields").cloned().unwrap_or(Value::Null)).unwrap_or_default();
    // 头部：类型、说明、启用
    let head = util::hbox(6);
    head.append(&icons::image(kind_icon(kind), 16));
    head.append(&util::badge(&kind_name(kinds, kind), ""));
    let help = api::s(info, "help");
    if !help.is_empty() {
        head.append(&util::info_tip(help));
    }
    head.append(&util::spacer());
    let enabled = gtk::Switch::new();
    enabled.set_active(channel.and_then(|c| c.get("enabled")).and_then(Value::as_bool).unwrap_or(true));
    enabled.set_valign(gtk::Align::Center);
    head.append(&enabled);
    head.append(&util::label(&tr("common.enabled")));
    holder.append(&head);
    // 名称 + 按类型渲染的配置
    let values = channel.and_then(|c| c.get("config")).cloned().unwrap_or_else(|| json!({}));
    let secrets: Vec<String> = channel.map(|c| api::arr(c, "secrets_set").iter().filter_map(|v| v.as_str().map(String::from)).collect()).unwrap_or_default();
    let form = FormRenderer::new(&fields, &values, &secrets, None, None);
    let name = util::entry(channel.map(|c| api::s(c, "name")).unwrap_or(""), "");
    if name.text().is_empty() {
        name.set_text(&kind_name(kinds, kind));
    }
    name.set_hexpand(true);
    form.root.insert_row(0);
    let nl = util::label_with_tip(&tr("common.name"), "");
    nl.set_halign(gtk::Align::End);
    nl.set_valign(gtk::Align::Center);
    form.root.attach(&nl, 0, 0, 1, 1);
    form.root.attach(&name, 1, 0, 1, 1);
    holder.append(&form.root);
    // 系统邮件服务器没配置：一行状态，影响放进说明气泡
    if kind == "email" && !api::b(meta, "system_smtp") {
        let warn = util::hbox(6);
        let ic = icons::image("warning", 14);
        ic.add_css_class("lemi-warning");
        warn.append(&ic);
        let l = util::label(&tr("linux.notify.systemSmtpUnset"));
        l.add_css_class("lemi-warning");
        warn.append(&l);
        warn.append(&util::info_tip(&tr("linux.notify.noSystemSmtp")));
        holder.append(&warn);
    }
    // 订阅的事件（测试消息总是接收，不列出来）
    let ev_box = util::vbox(6);
    ev_box.set_margin_top(6);
    ev_box.append(&util::label_with_tip(&tr("notify.events"), &tr("notify.eventsHelp")));
    let flow = gtk::FlowBox::new();
    flow.set_selection_mode(gtk::SelectionMode::None);
    flow.set_max_children_per_line(4);
    flow.set_min_children_per_line(3);
    flow.set_column_spacing(6);
    flow.set_row_spacing(2);
    flow.set_homogeneous(true);
    let chosen: Vec<String> = channel.map(|c| api::arr(c, "events").iter().filter_map(|v| v.as_str().map(String::from)).collect()).unwrap_or_default();
    let all_events = api::arr(meta, "events");
    let mut events = Vec::new();
    for e in all_events.iter().filter(|e| api::s(e, "id") != "test") {
        let id = api::s(e, "id").to_string();
        let cb = gtk::CheckButton::with_label(&event_name(all_events, &id));
        cb.set_active(chosen.contains(&id));
        flow.insert(&cb, -1);
        events.push((id, cb));
    }
    ev_box.append(&flow);
    let all = util::muted_line(&tr("notify.eventsAll"));
    all.add_css_class("lemi-small");
    ev_box.append(&all);
    let refresh_all = {
        let all = all.clone();
        let cbs: Vec<gtk::CheckButton> = events.iter().map(|(_, c)| c.clone()).collect();
        move || all.set_visible(!cbs.iter().any(|c| c.is_active()))
    };
    refresh_all();
    let refresh_all = Rc::new(refresh_all);
    for (_, cb) in &events {
        let f = refresh_all.clone();
        cb.connect_toggled(move |_| f());
    }
    holder.append(&ev_box);
    // 名称为空时不能保存
    save.set_sensitive(!name.text().trim().is_empty());
    {
        let save = save.clone();
        name.connect_changed(move |e| save.set_sensitive(!e.text().trim().is_empty()));
    }
    Some(FormState { kind: kind.to_string(), name, enabled, form, events })
}

thread_local! {
    static OPEN: Cell<bool> = const { Cell::new(false) };
}

/// 打开编辑器；保存成功返回 true。`meta` 是 `GET /workspaces/{ws}/notify/kinds` 的返回。已经开着一个时直接返回 false。
pub async fn run(parent: Option<&gtk::Window>, server: &str, ws: &str, meta: &Value, channel: Option<&Value>) -> bool {
    let Some(_open) = kit::open_once(&OPEN) else { return false };
    let editing = channel.is_some();
    let d = Dialog::new(parent, &tr(if editing { "notify.edit" } else { "notify.new" }), 600);
    let stack = gtk::Stack::new();
    stack.set_vhomogeneous(false);
    stack.set_hhomogeneous(false);
    // 第一步：选择类型
    let kinds_page = util::vbox(10);
    kinds_page.append(&util::heading(&tr("notify.chooseKind")));
    let flow = gtk::FlowBox::new();
    flow.set_selection_mode(gtk::SelectionMode::None);
    flow.set_homogeneous(true);
    flow.set_max_children_per_line(5);
    flow.set_min_children_per_line(3);
    flow.set_column_spacing(8);
    flow.set_row_spacing(8);
    kinds_page.append(&flow);
    stack.add_named(&kinds_page, Some("kinds"));
    // 第二步：表单（选了类型后构造）
    let holder = util::vbox(12);
    stack.add_named(&holder, Some("form"));
    d.content.append(&stack);
    let (rb, ric, rl) = kit::result_line();
    d.content.append(&rb);

    let back = gtk::Button::with_label(&tr("common.back"));
    back.add_css_class("flat");
    d.footer_start.append(&back);
    let test = d.add_button(&tr("notify.test"), "test", "");
    let save = d.add_button(&tr("common.save"), "save", "primary");
    d.set_default(&save);
    let state: Rc<RefCell<Option<FormState>>> = Rc::new(RefCell::new(None));
    let show_form = {
        let (back, test, save, stack) = (back.clone(), test.clone(), save.clone(), stack.clone());
        move |on: bool| {
            stack.set_visible_child_name(if on { "form" } else { "kinds" });
            back.set_visible(on && !editing);
            test.set_visible(on);
            save.set_visible(on);
        }
    };
    let show_form = Rc::new(show_form);
    {
        let dw = Rc::downgrade(&d);
        back.connect_clicked(move |_| {
            if let Some(d) = dw.upgrade() {
                d.respond("back");
            }
        });
    }
    for k in api::arr(meta, "kinds") {
        let id = api::s(k, "id").to_string();
        let b = gtk::Button::new();
        let inner = util::vbox(8);
        inner.set_margin_top(10);
        inner.set_margin_bottom(10);
        inner.append(&icons::image(kind_icon(&id), 20));
        let l = gtk::Label::new(Some(&kind_name(api::arr(meta, "kinds"), &id)));
        l.set_wrap(true);
        l.set_justify(gtk::Justification::Center);
        l.set_max_width_chars(12);
        inner.append(&l);
        b.set_child(Some(&inner));
        let (holder, meta, state, show_form, save, rb) = (holder.clone(), meta.clone(), state.clone(), show_form.clone(), save.clone(), rb.clone());
        b.connect_clicked(move |_| {
            rb.set_visible(false);
            let st = build_form(&holder, &meta, &id, None, &save);
            let ok = st.is_some();
            *state.borrow_mut() = st;
            show_form(ok);
        });
        flow.insert(&b, -1);
    }
    match channel {
        Some(c) => {
            let st = build_form(&holder, meta, api::s(c, "kind"), Some(c), &save);
            let ok = st.is_some();
            *state.borrow_mut() = st;
            show_form(ok);
        }
        None => show_form(false),
    }
    let base = format!("/workspaces/{}/notify/channels", api::enc(ws));
    let mut saved = false;
    loop {
        let r = d.run().await;
        match r.as_deref() {
            Some("back") => {
                rb.set_visible(false);
                show_form(false);
            }
            Some("test") => {
                let Some(mut body) = state.borrow().as_ref().map(FormState::body) else { continue };
                if let Some(c) = channel {
                    body["id"] = json!(api::s(c, "id"));
                }
                test.set_sensitive(false);
                kit::show_result(&rb, &ric, &rl, true, &tr("notify.testing"));
                let r = api::post(server, &format!("{base}/test"), body).await;
                test.set_sensitive(true);
                match r {
                    Ok(v) => kit::show_result(&rb, &ric, &rl, true, &trf!("notify.testOk", ms = api::i(&v, "latency_ms"))),
                    Err(e) => kit::show_result(&rb, &ric, &rl, false, &trf!("notify.testFailed", e = e.text())),
                }
            }
            Some("save") => {
                let Some(body) = state.borrow().as_ref().map(FormState::body) else { continue };
                if api::s(&body, "name").is_empty() {
                    continue;
                }
                save.set_sensitive(false);
                let r = match channel {
                    Some(c) => api::put(server, &format!("{base}/{}", api::enc(api::s(c, "id"))), body).await,
                    None => api::post(server, &base, body).await,
                };
                save.set_sensitive(true);
                match r {
                    Ok(_) => {
                        channel_picker::invalidate(server, ws);
                        util::toast_ok(&tr("common.saved"));
                        saved = true;
                        break;
                    }
                    Err(e) => kit::show_result(&rb, &ric, &rl, false, &e.text()),
                }
            }
            _ => break,
        }
    }
    d.close();
    saved
}
