//! 个人 AI 设置（网页版 agent/settings/PersonalPage.vue：给智能体的个人指令）与空间 AI 设置
//! （WorkspacePage.vue：启用哪些模型、空间默认模型、空间约定；查看所有人可见，修改要空间管理员）。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::common;
use crate::core::api;
use crate::core::tr;
use crate::features::settings::current;
use crate::widgets::util;

const MAX_INSTRUCTIONS: usize = 8000;

/// 多行输入（空白时显示占位示例）+「n / 8000」计数（超出时计数变红、保存按钮不可用）。
fn instructions_box(text: &str, placeholder: &str, save: Option<&gtk::Button>) -> (gtk::Box, gtk::TextView) {
    let bx = util::vbox(6);
    let (sw, tv) = util::text_area(text, false, 8);
    sw.set_min_content_height(170);
    bx.append(&common::with_placeholder(&sw, &tv, placeholder, false));
    let foot = util::hbox(8);
    let count = util::label("");
    count.add_css_class("lemi-small");
    count.add_css_class("lemi-muted");
    foot.append(&count);
    foot.append(&util::spacer());
    if let Some(b) = save {
        foot.append(b);
    }
    bx.append(&foot);
    let update = {
        let (count, save) = (count.clone(), save.cloned());
        move |tv: &gtk::TextView| {
            let n = util::text_of(tv).chars().count();
            count.set_text(&format!("{n} / {MAX_INSTRUCTIONS}"));
            if n > MAX_INSTRUCTIONS {
                count.add_css_class("lemi-danger");
            } else {
                count.remove_css_class("lemi-danger");
            }
            if let Some(b) = &save {
                b.set_sensitive(n <= MAX_INSTRUCTIONS);
            }
        }
    };
    update(&tv);
    tv.buffer().connect_changed({
        let tv = tv.clone();
        move |_| update(&tv)
    });
    (bx, tv)
}

// ---------- 个人 ----------

pub fn personal_page() -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, _, _)) = current() else { return root.upcast() };
    root.append(&common::header(&tr("agent.settings.me"), "", &[]));
    let h = util::hbox(4);
    h.append(&util::heading(&tr("agent.me.instructions")));
    h.append(&util::info_tip(&tr("agent.me.instructionsDesc")));
    h.set_margin_bottom(6);
    root.append(&h);
    let body = util::vbox(0);
    body.append(&util::spinner());
    root.append(&body);
    glib::spawn_future_local(async move {
        let r = api::get(&server, "/me/ai").await;
        util::clear_box(&body);
        let text = match r {
            Ok(v) => api::s(&v, "instructions").to_string(),
            Err(e) => {
                body.append(&util::message_box("error", &e.text()));
                return;
            }
        };
        let save = util::primary(&tr("common.save"));
        let (bx, tv) = instructions_box(&text, &tr("agent.me.placeholder"), Some(&save));
        body.append(&bx);
        save.connect_clicked(move |b| {
            let (server, text, b) = (server.clone(), util::text_of(&tv), b.clone());
            glib::spawn_future_local(async move {
                b.set_sensitive(false);
                match api::put(&server, "/me/ai", json!({"instructions": text})).await {
                    Ok(_) => util::toast_ok(&tr("common.saved")),
                    Err(e) => util::toast_error(&e.text()),
                }
                b.set_sensitive(true);
            });
        });
    });
    root.upcast()
}

// ---------- 空间 ----------

pub fn workspace_page() -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, ws, _)) = current() else { return root.upcast() };
    root.append(&common::header(&tr("agent.settings.workspace"), "", &[]));
    let body = util::vbox(0);
    body.append(&util::spinner());
    root.append(&body);
    let can_edit = crate::features::reports::ws_rank(&server, &ws) >= 3;
    glib::spawn_future_local(async move {
        let s = api::get(&server, &format!("/workspaces/{}/ai/settings", api::enc(&ws))).await;
        let m = api::get_q(&server, &format!("/workspaces/{}/ai/models", api::enc(&ws)), json!({"all": "1"})).await;
        util::clear_box(&body);
        let (s, m) = match (s, m) {
            (Ok(s), Ok(m)) => (s, m),
            (Err(e), _) | (_, Err(e)) => {
                body.append(&util::message_box("error", &e.text()));
                return;
            }
        };
        workspace_form(&body, &server, &ws, &s, &m, can_edit);
    });
    root.upcast()
}

fn workspace_form(body: &gtk::Box, server: &str, ws: &str, s: &Value, m: &Value, can_edit: bool) {
    let all: Vec<Value> = api::arr(m, "models").to_vec();
    let enabled: Rc<RefCell<Vec<String>>> = Rc::new(RefCell::new(api::arr(s, "models").iter().filter_map(|x| x.as_str().map(String::from)).collect()));
    if !can_edit {
        let h = util::message_box("hint", &tr("linux.admin.wsAiReadonly"));
        h.set_margin_bottom(8);
        body.append(&h);
    }
    // 可用模型
    let mh = util::hbox(4);
    mh.append(&util::heading(&tr("agent.ws.models")));
    mh.append(&util::info_tip(&tr("agent.ws.modelsHint")));
    body.append(&mh);
    let restrict = gtk::CheckButton::with_label(&tr("agent.ws.restrict"));
    restrict.set_active(!enabled.borrow().is_empty());
    restrict.set_sensitive(can_edit);
    restrict.set_margin_top(4);
    let sec = util::vbox(6);
    sec.set_margin_bottom(18);
    sec.append(&restrict);
    body.append(&sec);
    let list = util::vbox(0);
    list.add_css_class("lemi-card");
    if all.is_empty() {
        let e = util::muted(&tr("agent.noModels"));
        e.set_margin_top(6);
        e.set_margin_bottom(6);
        list.append(&e);
    }
    for (i, x) in all.iter().enumerate() {
        if i > 0 {
            list.append(&gtk::Separator::new(gtk::Orientation::Horizontal));
        }
        let row = util::hbox(8);
        row.set_margin_top(3);
        row.set_margin_bottom(3);
        let r = api::s(x, "ref").to_string();
        let cb = gtk::CheckButton::with_label(api::s(x, "name"));
        cb.set_active(enabled.borrow().contains(&r));
        cb.set_sensitive(can_edit);
        cb.set_hexpand(true);
        row.append(&cb);
        let pv = util::label(api::s(x, "provider_name"));
        pv.add_css_class("lemi-muted");
        pv.add_css_class("lemi-small");
        row.append(&pv);
        if api::i(x, "context") > 0 {
            let c = util::label(&format!("{}K", api::i(x, "context") / 1000));
            c.add_css_class("lemi-muted");
            c.add_css_class("lemi-small");
            c.set_width_chars(6);
            c.set_xalign(1.0);
            row.append(&c);
        }
        list.append(&row);
        let enabled = enabled.clone();
        cb.connect_toggled(move |b| {
            let mut e = enabled.borrow_mut();
            e.retain(|x| *x != r);
            if b.is_active() {
                e.push(r.clone());
            }
        });
    }
    list.set_visible(restrict.is_active());
    sec.append(&list);
    {
        let list = list.clone();
        restrict.connect_toggled(move |b| list.set_visible(b.is_active()));
    }
    // 空间默认模型
    body.append(&util::heading(&tr("agent.ws.default")));
    let mut opts: Vec<(String, String)> = vec![(String::new(), tr("agent.ws.followInstance"))];
    opts.extend(all.iter().map(|x| (api::s(x, "ref").to_string(), format!("{} · {}", api::s(x, "provider_name"), api::s(x, "name")))));
    let cur = api::s(s, "default_model").to_string();
    if !cur.is_empty() && !opts.iter().any(|(r, _)| *r == cur) {
        opts.push((cur.clone(), cur.clone()));
    }
    let def = util::dropdown(&opts, &cur);
    def.set_sensitive(can_edit);
    def.set_halign(gtk::Align::Start);
    def.set_margin_top(6);
    def.set_margin_bottom(18);
    body.append(&def);
    // 空间约定
    let ih = util::hbox(4);
    ih.append(&util::heading(&tr("agent.ws.instructions")));
    ih.append(&util::info_tip(&tr("agent.ws.instructionsDesc")));
    body.append(&ih);
    let save = util::primary(&tr("common.save"));
    let (bx, tv) = instructions_box(api::s(s, "instructions"), &tr("agent.ws.placeholder"), if can_edit { Some(&save) } else { None });
    bx.set_margin_top(6);
    tv.set_editable(can_edit);
    body.append(&bx);
    if !can_edit {
        return;
    }
    let (server, ws) = (server.to_string(), ws.to_string());
    save.connect_clicked(move |b| {
        let models: Vec<String> = if restrict.is_active() { enabled.borrow().clone() } else { Vec::new() };
        let body = json!({"models": models, "default_model": util::dropdown_value(&def, &opts), "instructions": util::text_of(&tv)});
        let (server, ws, b) = (server.clone(), ws.clone(), b.clone());
        glib::spawn_future_local(async move {
            b.set_sensitive(false);
            match api::put(&server, &format!("/workspaces/{}/ai/settings", api::enc(&ws)), body).await {
                Ok(_) => util::toast_ok(&tr("common.saved")),
                Err(e) => util::toast_error(&e.text()),
            }
            b.set_sensitive(true);
        });
    });
}
