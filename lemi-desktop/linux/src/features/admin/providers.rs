//! 实例管理 → 模型供应商（网页版 agent/settings/ProvidersPage.vue，spec §24.11）：OpenCode Go 与自定义供应商的
//! 新建 / 编辑 / 启停 / 删除、测试（不保存，可发一句话）、拉取模型列表、实例默认模型。密钥只写不读。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::common;
use crate::core::api;
use crate::core::{icons, tr};
use crate::features::settings::current;
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::util;

struct ProvidersPage {
    server: String,
    list: gtk::Box,
    adds: gtk::Box,
    default_box: gtk::Box,
}

pub fn page() -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, _, _)) = current() else { return root.upcast() };
    root.append(&common::header(&tr("agent.settings.providers"), &tr("agent.prov.desc"), &[]));
    root.append(&util::heading(&tr("agent.prov.title")));
    let list = util::vbox(8);
    list.set_margin_top(6);
    list.append(&util::spinner());
    root.append(&list);
    let adds = util::hbox(8);
    adds.set_margin_top(4);
    adds.set_margin_bottom(22);
    root.append(&adds);
    let dh = util::hbox(4);
    dh.append(&util::heading(&tr("agent.prov.default")));
    dh.append(&util::info_tip(&tr("agent.prov.defaultHint")));
    root.append(&dh);
    let default_box = util::hbox(8);
    default_box.set_margin_top(6);
    root.append(&default_box);
    let p = Rc::new(ProvidersPage { server, list, adds, default_box });
    p.load();
    unsafe {
        root.set_data("lemi-providers-page", p);
    }
    root.upcast()
}

impl ProvidersPage {
    fn load(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = api::get(&me.server, "/admin/ai").await;
            util::clear_box(&me.list);
            match r {
                Ok(v) => me.render(&v).await,
                Err(e) => me.list.append(&util::message_box("error", &e.text())),
            }
        });
    }

    async fn render(self: &Rc<Self>, v: &Value) {
        let providers: Vec<Value> = api::arr(v, "providers").to_vec();
        let protocols: Vec<String> = api::arr(v, "protocols").iter().filter_map(|x| x.as_str().map(String::from)).collect();
        let protocols = if protocols.is_empty() { vec!["chat-completions".into(), "messages".into(), "responses".into()] } else { protocols };
        if providers.is_empty() {
            let c = util::vbox(0);
            c.add_css_class("lemi-card");
            let e = util::empty_state("sparkle", &tr("agent.prov.none"), "");
            e.set_margin_top(12);
            e.set_margin_bottom(12);
            c.append(&e);
            self.list.append(&c);
        }
        for p in &providers {
            self.list.append(&self.card(p, &protocols));
        }
        util::clear_box(&self.adds);
        if !providers.iter().any(|p| api::s(p, "kind") == "opencode-go") {
            let b = util::button(Some("plus"), &tr("agent.prov.addOpenCode"));
            let (me, protocols) = (self.clone(), protocols.clone());
            b.connect_clicked(move |b| {
                let parent = util::root_window(b);
                let (me, protocols) = (me.clone(), protocols.clone());
                glib::spawn_future_local(async move {
                    if edit_dialog(parent.as_ref(), &me.server, None, "opencode-go", &protocols).await {
                        me.load();
                    }
                });
            });
            self.adds.append(&b);
        }
        let b = util::button(Some("plus"), &tr("agent.prov.addCustom"));
        {
            let (me, protocols) = (self.clone(), protocols.clone());
            b.connect_clicked(move |b| {
                let parent = util::root_window(b);
                let (me, protocols) = (me.clone(), protocols.clone());
                glib::spawn_future_local(async move {
                    if edit_dialog(parent.as_ref(), &me.server, None, "custom", &protocols).await {
                        me.load();
                    }
                });
            });
        }
        self.adds.append(&b);
        // 实例默认模型：启用的供应商的全部对话模型
        let mut models: Vec<(String, String)> = vec![(String::new(), tr("agent.prov.autoPick"))];
        for p in providers.iter().filter(|p| api::b(p, "enabled")) {
            let pid = api::s(p, "id");
            if let Ok(m) = api::get(&self.server, &format!("/admin/ai/providers/{}/models", api::enc(pid))).await {
                for x in api::arr(&m, "models").iter().filter(|x| api::s(x, "type") != "embedding") {
                    let name = if api::s(x, "name").is_empty() { api::s(x, "id") } else { api::s(x, "name") };
                    models.push((format!("{pid}/{}", api::s(x, "id")), format!("{} · {name}", api::s(p, "name"))));
                }
            }
        }
        let cur = api::s(v, "default_model").to_string();
        if !cur.is_empty() && !models.iter().any(|(r, _)| *r == cur) {
            models.push((cur.clone(), cur.clone()));
        }
        util::clear_box(&self.default_box);
        let dd = util::dropdown(&models, &cur);
        dd.set_hexpand(true);
        let save = util::primary(&tr("common.save"));
        self.default_box.append(&dd);
        self.default_box.append(&save);
        let server = self.server.clone();
        save.connect_clicked(move |_| {
            let value = util::dropdown_value(&dd, &models);
            let server = server.clone();
            glib::spawn_future_local(async move {
                match api::put(&server, "/admin/ai/settings", json!({"default_model": value})).await {
                    Ok(_) => util::toast_ok(&tr("common.saved")),
                    Err(e) => util::toast_error(&e.text()),
                }
            });
        });
    }

    fn card(self: &Rc<Self>, p: &Value, protocols: &[String]) -> gtk::Box {
        let card = util::hbox(10);
        card.add_css_class("lemi-card");
        let opencode = api::s(p, "kind") == "opencode-go";
        let ic = icons::image(if opencode { "cloud" } else { "server" }, 20);
        card.append(&ic);
        let info = util::vbox(2);
        info.set_hexpand(true);
        let top = util::hbox(6);
        let n = util::label(api::s(p, "name"));
        n.add_css_class("lemi-heading");
        util::ellipsize(&n);
        top.append(&n);
        let proto = api::s(p, "protocol").replace('-', "_");
        top.append(&util::badge(&if opencode { "OpenCode Go".to_string() } else { tr(&format!("agent.prov.proto.{proto}")) }, ""));
        info.append(&top);
        let sub = if opencode {
            if p.get("api_key").map(|k| api::b(k, "set")).unwrap_or(false) {
                tr("agent.prov.keySet")
            } else {
                tr("agent.prov.keyMissing")
            }
        } else {
            let models = if api::b(p, "auto_models") { tr("agent.prov.autoModels") } else { trf!("agent.prov.modelsN", n = api::arr(p, "models").len()) };
            format!("{} · {models}", api::s(p, "base_url"))
        };
        let s = util::muted_line(&sub);
        s.add_css_class("lemi-small");
        info.append(&s);
        card.append(&info);
        if !api::b(p, "enabled") {
            info.set_opacity(0.6);
            ic.set_opacity(0.6);
        }
        let sw = gtk::Switch::new();
        sw.set_active(api::b(p, "enabled"));
        sw.set_valign(gtk::Align::Center);
        sw.set_tooltip_text(Some(&if api::b(p, "enabled") { tr("common.enabled") } else { tr("common.disabled") }));
        card.append(&sw);
        let edit = util::icon_button("edit", &tr("common.edit"));
        let del = util::icon_button("trash", &tr("common.delete"));
        card.append(&edit);
        card.append(&del);
        {
            let (me, p) = (self.clone(), p.clone());
            sw.connect_state_set(move |_, on| {
                let (me, p) = (me.clone(), p.clone());
                glib::spawn_future_local(async move {
                    let mut body = input_of(&p);
                    body["enabled"] = json!(on);
                    match api::put(&me.server, &format!("/admin/ai/providers/{}", api::enc(api::s(&p, "id"))), body).await {
                        Ok(_) => me.load(),
                        Err(e) => {
                            util::toast_error(&e.text());
                            me.load();
                        }
                    }
                });
                glib::Propagation::Proceed
            });
        }
        {
            let (me, p, protocols) = (self.clone(), p.clone(), protocols.to_vec());
            edit.connect_clicked(move |b| {
                let parent = util::root_window(b);
                let (me, p, protocols) = (me.clone(), p.clone(), protocols.clone());
                glib::spawn_future_local(async move {
                    if edit_dialog(parent.as_ref(), &me.server, Some(&p), api::s(&p, "kind"), &protocols).await {
                        me.load();
                    }
                });
            });
        }
        {
            let (me, p) = (self.clone(), p.clone());
            del.connect_clicked(move |b| {
                let parent = util::root_window(b);
                let (me, p) = (me.clone(), p.clone());
                glib::spawn_future_local(async move {
                    if !dialogs::confirm(parent.as_ref(), &tr("agent.prov.deleteTitle"), &trf!("agent.prov.deleteConfirm", name = api::s(&p, "name")), &tr("common.delete"), true).await {
                        return;
                    }
                    match api::del(&me.server, &format!("/admin/ai/providers/{}", api::enc(api::s(&p, "id")))).await {
                        Ok(_) => me.load(),
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            });
        }
        card
    }
}

/// 已保存的供应商 → 修改用的输入（密钥留空 = 不变）。
fn input_of(p: &Value) -> Value {
    json!({"kind": api::s(p, "kind"), "name": api::s(p, "name"), "base_url": api::s(p, "base_url"), "api_key": "", "protocol": api::s(p, "protocol"),
        "models": p.get("models").cloned().unwrap_or_else(|| json!([])), "auto_models": api::b(p, "auto_models"), "enabled": api::b(p, "enabled")})
}

/// 模型表里的一行（保留模型对象里界面不编辑的字段，例如 efforts）。
struct ModelRow {
    orig: Value,
    id: gtk::Entry,
    name: gtk::Entry,
    ctx: gtk::SpinButton,
    vision: gtk::CheckButton,
    widgets: Vec<gtk::Widget>,
}

struct Models {
    grid: gtk::Grid,
    rows: RefCell<Vec<Rc<ModelRow>>>,
    empty: gtk::Label,
}

impl Models {
    fn new() -> Rc<Self> {
        let grid = gtk::Grid::new();
        grid.set_column_spacing(6);
        grid.set_row_spacing(4);
        for (c, h) in [tr("agent.prov.modelId"), tr("common.name"), tr("agent.prov.ctx"), tr("agent.prov.vision")].iter().enumerate() {
            let l = util::label(h);
            l.add_css_class("lemi-form-label");
            l.add_css_class("lemi-small");
            grid.attach(&l, c as i32, 0, 1, 1);
        }
        let empty = util::muted(&tr("linux.admin.prov.noModels"));
        empty.add_css_class("lemi-small");
        Rc::new(Models { grid, rows: RefCell::new(Vec::new()), empty })
    }

    fn add(self: &Rc<Self>, m: &Value) {
        let id = util::entry(api::s(m, "id"), "");
        id.add_css_class("lemi-mono");
        id.set_hexpand(true);
        let name = util::entry(api::s(m, "name"), "");
        name.set_hexpand(true);
        let ctx = gtk::SpinButton::with_range(0.0, 10_000_000.0, 1000.0);
        ctx.set_value(m.get("context").and_then(Value::as_f64).unwrap_or(128_000.0));
        ctx.set_width_chars(8);
        let vision = gtk::CheckButton::new();
        vision.set_active(api::b(m, "vision"));
        vision.set_halign(gtk::Align::Center);
        let rm = util::icon_button("close", &tr("common.remove"));
        let widgets: Vec<gtk::Widget> = vec![id.clone().upcast(), name.clone().upcast(), ctx.clone().upcast(), vision.clone().upcast(), rm.clone().upcast()];
        let r = (self.rows.borrow().len() + 1) as i32;
        for (c, w) in widgets.iter().enumerate() {
            self.grid.attach(w, c as i32, r, 1, 1);
        }
        let row = Rc::new(ModelRow { orig: m.clone(), id, name, ctx, vision, widgets });
        self.rows.borrow_mut().push(row.clone());
        let me = Rc::downgrade(self);
        let rw = Rc::downgrade(&row);
        rm.connect_clicked(move |_| {
            let (Some(me), Some(row)) = (me.upgrade(), rw.upgrade()) else { return };
            for w in &row.widgets {
                me.grid.remove(w);
            }
            me.rows.borrow_mut().retain(|x| !Rc::ptr_eq(x, &row));
            me.sync_empty();
        });
        self.sync_empty();
    }

    fn sync_empty(&self) {
        self.empty.set_visible(self.rows.borrow().is_empty());
    }

    fn ids(&self) -> Vec<String> {
        self.rows.borrow().iter().map(|r| r.id.text().trim().to_string()).collect()
    }

    fn values(&self) -> Vec<Value> {
        self.rows
            .borrow()
            .iter()
            .filter(|r| !r.id.text().trim().is_empty())
            .map(|r| {
                let mut m = if r.orig.is_object() { r.orig.clone() } else { json!({}) };
                m["id"] = json!(r.id.text().trim());
                m["name"] = json!(r.name.text().trim());
                m["context"] = json!(r.ctx.value() as i64);
                if m.get("max_output").and_then(Value::as_i64).unwrap_or(0) == 0 {
                    m["max_output"] = json!(16000);
                }
                m["vision"] = json!(r.vision.is_active());
                m
            })
            .collect()
    }
}

/// 新建 / 编辑供应商；保存成功返回 true。
async fn edit_dialog(parent: Option<&gtk::Window>, server: &str, p: Option<&Value>, kind: &str, protocols: &[String]) -> bool {
    let editing = p.is_some();
    let custom = kind != "opencode-go";
    let title = if editing {
        tr("agent.prov.edit")
    } else if custom {
        tr("agent.prov.addCustom")
    } else {
        tr("agent.prov.addOpenCode")
    };
    let d = Dialog::new(parent, &title, 660);
    let empty = json!({});
    let p = p.unwrap_or(&empty);
    let pid = api::s(p, "id").to_string();
    let g = util::FormGrid::new();
    let name = util::entry(if editing { api::s(p, "name") } else if custom { "" } else { "OpenCode Go" }, "");
    g.add(&tr("common.name"), "", &name);
    let key_set = p.get("api_key").map(|k| api::b(k, "set")).unwrap_or(false);
    let key = util::password_entry(&if key_set { tr("agent.prov.keyKeep") } else { String::new() });
    g.add(&tr("agent.prov.key"), &tr("agent.prov.keyHint"), &key);
    let base = util::entry(api::s(p, "base_url"), if custom { "https://api.example.com/v1" } else { "https://opencode.ai/zen/go/v1/models" });
    base.add_css_class("lemi-mono");
    g.add(&if custom { tr("agent.prov.baseUrl") } else { tr("agent.prov.modelsUrl") }, "", &base);
    let popts: Vec<(String, String)> = protocols.iter().map(|x| (x.clone(), tr(&format!("agent.prov.proto.{}", x.replace('-', "_"))))).collect();
    let proto = util::dropdown(&popts, if api::s(p, "protocol").is_empty() { "chat-completions" } else { api::s(p, "protocol") });
    let auto = gtk::Switch::new();
    auto.set_active(api::b(p, "auto_models"));
    auto.set_halign(gtk::Align::Start);
    if custom {
        g.add(&tr("agent.prov.protocol"), "", &proto);
        g.add(&tr("agent.prov.autoModels"), &tr("agent.prov.autoModelsHint"), &auto);
    }
    d.content.append(&g.grid);

    let models = Models::new();
    let fetch_btn = util::button(Some("download"), &tr("linux.admin.prov.fetch"));
    fetch_btn.add_css_class("flat");
    if custom {
        let mh = util::hbox(6);
        let ml = util::heading(&tr("agent.prov.models"));
        ml.set_hexpand(true);
        mh.append(&ml);
        mh.append(&fetch_btn);
        let add = util::button(Some("plus"), &tr("common.add"));
        add.add_css_class("flat");
        mh.append(&add);
        mh.set_margin_top(8);
        d.content.append(&mh);
        for m in api::arr(p, "models") {
            models.add(m);
        }
        let ms = models.clone();
        add.connect_clicked(move |_| ms.add(&json!({"id": "", "name": "", "context": 128000, "max_output": 16000, "vision": false})));
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        let mb = util::vbox(4);
        mb.append(&models.grid);
        mb.append(&models.empty);
        sw.set_child(Some(&mb));
        sw.set_min_content_height(120);
        sw.set_max_content_height(220);
        sw.set_propagate_natural_height(true);
        d.content.append(&sw);
    }
    // 测试：模型 ID 可选（填了再发一句话），说明在「i」里
    let trow = util::hbox(8);
    trow.set_margin_top(8);
    let test_model = util::entry("", &tr("agent.prov.modelId"));
    test_model.add_css_class("lemi-mono");
    test_model.set_width_chars(22);
    let test_btn = util::button(Some("play"), &tr("common.test"));
    let result = util::label("");
    result.set_wrap(true);
    result.set_max_width_chars(40);
    result.set_hexpand(true);
    result.set_selectable(true);
    trow.append(&test_model);
    trow.append(&test_btn);
    trow.append(&util::info_tip(&tr("agent.prov.testModel")));
    trow.append(&result);
    d.content.append(&trow);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let save = d.add_button(&tr("common.save"), "save", "primary");
    d.set_default(&save);

    let payload = {
        let (name, key, base, proto, popts, auto, models, kind) = (name.clone(), key.clone(), base.clone(), proto.clone(), popts.clone(), auto.clone(), models.clone(), kind.to_string());
        let enabled = if editing { api::b(p, "enabled") } else { true };
        move || -> Value {
            json!({"kind": kind, "name": name.text().trim(), "base_url": base.text().trim(), "api_key": key.text().to_string(),
                "protocol": util::dropdown_value(&proto, &popts), "auto_models": auto.is_active(), "enabled": enabled, "models": models.values()})
        }
    };
    let payload = Rc::new(payload);
    {
        let (payload, server, pid, result, models, test_model, auto) = (payload.clone(), server.to_string(), pid.clone(), result.clone(), models.clone(), test_model.clone(), auto.clone());
        test_btn.connect_clicked(move |b| {
            let mut body = payload();
            body["provider_id"] = json!(pid);
            body["model"] = json!(test_model.text().trim());
            let (server, result, models, b, auto, custom) = (server.clone(), result.clone(), models.clone(), b.clone(), auto.clone(), custom);
            glib::spawn_future_local(async move {
                b.set_sensitive(false);
                result.set_text(&tr("common.loading"));
                result.remove_css_class("lemi-danger");
                result.remove_css_class("lemi-success");
                let r = api::post(&server, "/admin/ai/providers/test", body).await;
                b.set_sensitive(true);
                match r {
                    Ok(v) if api::b(&v, "ok") => {
                        let n = api::arr(&v, "models").len();
                        let reply = api::s(&v, "reply");
                        result.set_text(&if reply.is_empty() { trf!("agent.prov.testModels", n = n) } else { trf!("agent.prov.testReply", n = n, reply = reply) });
                        result.add_css_class("lemi-success");
                        // 自定义供应商还没有模型：用拉到的列表填上（同网页版）
                        if custom && models.rows.borrow().is_empty() && !auto.is_active() {
                            for m in api::arr(&v, "models").iter().take(50) {
                                models.add(m);
                            }
                        }
                    }
                    Ok(v) => {
                        result.set_text(api::s(&v, "error"));
                        result.add_css_class("lemi-danger");
                    }
                    Err(e) => {
                        result.set_text(&e.text());
                        result.add_css_class("lemi-danger");
                    }
                }
            });
        });
    }
    {
        let (payload, server, pid, models, base, key) = (payload.clone(), server.to_string(), pid.clone(), models.clone(), base.clone(), key.clone());
        let orig_base = api::s(p, "base_url").to_string();
        fetch_btn.connect_clicked(move |b| {
            let (payload, server, pid, models, b) = (payload.clone(), server.clone(), pid.clone(), models.clone(), b.clone());
            // 已保存且地址、密钥没改：用服务端保存的配置现拉；否则用当前填写的内容测试拉取
            let saved = !pid.is_empty() && base.text().trim() == orig_base && key.text().is_empty();
            glib::spawn_future_local(async move {
                b.set_sensitive(false);
                let r = if saved {
                    api::get_q(&server, &format!("/admin/ai/providers/{}/models", api::enc(&pid)), json!({"fetch": "1"})).await
                } else {
                    let mut body = payload();
                    body["provider_id"] = json!(pid);
                    api::post(&server, "/admin/ai/providers/test", body).await.and_then(|v| {
                        if api::b(&v, "ok") {
                            Ok(v)
                        } else {
                            Err(crate::core::rpc::RpcError::new("fetch_failed", api::s(&v, "error")))
                        }
                    })
                };
                b.set_sensitive(true);
                match r {
                    Ok(v) => {
                        let have = models.ids();
                        let all = api::arr(&v, "models");
                        let mut added = 0;
                        for m in all.iter().filter(|m| api::s(m, "type") != "embedding") {
                            if !have.iter().any(|h| h == api::s(m, "id")) {
                                models.add(m);
                                added += 1;
                            }
                        }
                        util::toast_info(&trf!("linux.admin.prov.fetched", n = added, total = all.len()));
                    }
                    Err(e) => util::toast_error(&e.text()),
                }
            });
        });
    }
    loop {
        if d.run().await.as_deref() != Some("save") {
            d.close();
            return false;
        }
        save.set_sensitive(false);
        let body = payload();
        let r = if editing {
            api::put(server, &format!("/admin/ai/providers/{}", api::enc(&pid)), body).await
        } else {
            api::post(server, "/admin/ai/providers", body).await
        };
        save.set_sensitive(true);
        match r {
            Ok(_) => {
                d.close();
                util::toast_ok(&tr("common.saved"));
                return true;
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }
}
