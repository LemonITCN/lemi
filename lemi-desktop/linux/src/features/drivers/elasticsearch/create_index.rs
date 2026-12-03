//! 新建索引（同网页版 CreateIndexDialog.vue，docs/drivers/elasticsearch.md §8.1）：名称、主分片与副本、映射（可从已有索引复制）、
//! 别名、其他设置 → POST /designer {db: "_", table: "", spec: {kind: "index", name, mappings, settings, aliases}} 先预览再执行。

use std::cell::RefCell;
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::{forms, kit, plan};
use crate::core::api;
use crate::core::model::Conn;
use crate::core::tr;
use crate::trf;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, util};

const MAPPING_SKELETON: &str = "{\n  \"properties\": {\n  }\n}";

struct CreateUi {
    server: String,
    conn: Conn,
    d: Rc<dialogs::Dialog>,
    name: gtk::Entry,
    shards: gtk::Entry,
    replicas: gtk::Entry,
    mappings: Rc<SqlEditor>,
    aliases: gtk::Entry,
    settings: Rc<SqlEditor>,
    choices: gtk::StringList,
    /// 「复制映射自」的已有索引（下拉第 0 项是「不复制」）
    names: RefCell<Vec<String>>,
    err: gtk::Label,
    ok: gtk::Button,
    me: RefCell<Weak<CreateUi>>,
}

impl CreateUi {
    fn build(server: &str, conn: &Conn) -> Rc<CreateUi> {
        kit::ensure_css();
        let d = dialogs::Dialog::new(None, &tr("es.create.title"), 640);
        d.window.set_default_size(640, 720);
        let name = util::entry("", "logs-2026.12");
        name.add_css_class("lemi-mono");
        name.set_activates_default(true);
        d.content.append(&kit::field(&tr("es.create.name"), true, &name));

        let counts = util::hbox(12);
        counts.set_homogeneous(true);
        let shards = util::entry("1", "");
        shards.add_css_class("lemi-mono");
        shards.set_input_purpose(gtk::InputPurpose::Digits);
        let replicas = util::entry("1", "");
        replicas.add_css_class("lemi-mono");
        replicas.set_input_purpose(gtk::InputPurpose::Digits);
        counts.append(&kit::field(&tr("es.create.shards"), false, &shards));
        counts.append(&kit::field(&tr("es.create.replicas"), false, &replicas));
        d.content.append(&counts);

        // 映射：标签行右侧是「复制映射自」
        let map_box = util::vbox(5);
        let head = util::hbox(8);
        let ml = util::label(&tr("es.create.mappings"));
        ml.add_css_class("lemi-form-label");
        head.append(&ml);
        head.append(&util::spacer());
        head.append(&util::muted_line(&tr("es.create.copyFrom")));
        let none = tr("es.create.copyNone");
        let choices = gtk::StringList::new(&[none.as_str()]);
        let copy_from = gtk::DropDown::new(Some(choices.clone()), None::<gtk::Expression>);
        copy_from.set_size_request(200, -1);
        head.append(&copy_from);
        map_box.append(&head);
        let (mw, mappings) = kit::json_editor(MAPPING_SKELETON, true, 200, "", true);
        map_box.append(&mw);
        d.content.append(&map_box);

        let aliases = util::entry("", "logs-read, logs-current");
        aliases.add_css_class("lemi-mono");
        d.content.append(&kit::field(&tr("es.create.aliases"), false, &aliases));
        let (sw, settings) = kit::json_editor("", true, 96, "{\"index.refresh_interval\": \"30s\"}", false);
        d.content.append(&kit::field(&tr("es.create.settings"), false, &sw));
        let err = kit::error_box();
        d.content.append(&err);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let ok = d.add_button(&tr("explorer.actPreview"), "ok", "primary");
        d.set_default(&ok);
        let ui = Rc::new(CreateUi {
            server: server.to_string(),
            conn: conn.clone(),
            d,
            name,
            shards,
            replicas,
            mappings,
            aliases,
            settings,
            choices,
            names: RefCell::new(Vec::new()),
            err,
            ok,
            me: RefCell::new(Weak::new()),
        });
        ui.me.replace(Rc::downgrade(&ui));
        let w = Rc::downgrade(&ui);
        copy_from.connect_selected_notify(move |dd| {
            if let Some(ui) = w.upgrade() {
                ui.copy_mapping(dd.selected());
            }
        });
        ui
    }

    fn fill_known(&self, list: Vec<String>) {
        for n in &list {
            self.choices.append(n);
        }
        self.names.replace(list);
    }

    /// 取已有索引的清单（复制映射用）；取不到就只有「不复制」。
    fn load_known(&self) {
        let Some(ui) = self.me.borrow().upgrade() else { return };
        glib::spawn_future_local(async move {
            if let Ok(r) = api::get(&ui.server, &format!("/connections/{}/databases/_/completion", api::enc(&ui.conn.id))).await {
                let mut list: Vec<String> = r.get("tables").and_then(Value::as_object).map(|m| m.keys().cloned().collect()).unwrap_or_default();
                list.sort();
                ui.fill_known(list);
            }
        });
    }

    /// 选了「复制映射自」的某个索引：取它的映射填进编辑器。
    fn copy_mapping(&self, selected: u32) {
        let i = selected as usize;
        if i == 0 || selected == gtk::INVALID_LIST_POSITION {
            return;
        }
        let Some(from) = self.names.borrow().get(i - 1).cloned() else { return };
        let Some(ui) = self.me.borrow().upgrade() else { return };
        glib::spawn_future_local(async move {
            kit::set_error(&ui.err, "");
            match api::get(&ui.server, &format!("/connections/{}/databases/_/tables/{}", api::enc(&ui.conn.id), api::enc(&from))).await {
                Ok(ci) => {
                    let m = ci.get("mapping").filter(|m| m.is_object()).cloned().unwrap_or_else(|| json!({"properties": {}}));
                    ui.mappings.set_text(&serde_json::to_string_pretty(&m).unwrap_or_default());
                }
                Err(e) => kit::set_error(&ui.err, &trf!("es.create.loadMapping", err = e.text())),
            }
        });
    }

    /// 校验并生成设计器的 spec；不合法时显示错误并返回 None。
    fn spec(&self) -> Option<(String, Value)> {
        kit::set_error(&self.err, "");
        let n = self.name.text().trim().to_string();
        if !forms::index_name_ok(&n) {
            kit::set_error(&self.err, &tr("es.create.nameBad"));
            return None;
        }
        let Ok(m) = forms::parse_object(&self.mappings.text(), true) else {
            kit::set_error(&self.err, &trf!("es.create.jsonBad", field = tr("es.create.mappings")));
            return None;
        };
        let Ok(extra) = forms::parse_object(&self.settings.text(), true) else {
            kit::set_error(&self.err, &trf!("es.create.jsonBad", field = tr("es.create.settings")));
            return None;
        };
        let mut s: Map<String, Value> = extra.unwrap_or_default();
        if let Ok(sh) = self.shards.text().trim().parse::<i64>() {
            if sh > 0 {
                s.insert("index.number_of_shards".into(), json!(sh));
            }
        }
        if let Ok(rp) = self.replicas.text().trim().parse::<i64>() {
            if rp >= 0 {
                s.insert("index.number_of_replicas".into(), json!(rp));
            }
        }
        let mut spec = json!({"kind": "index", "name": n, "mappings": Value::Object(m.unwrap_or_default()), "settings": Value::Object(s)});
        let al = forms::split_names(&self.aliases.text());
        if !al.is_empty() {
            let o: Map<String, Value> = al.into_iter().map(|a| (a, json!({}))).collect();
            spec["aliases"] = Value::Object(o);
        }
        Some((n, spec))
    }
}

/// 新建索引；成功返回 true。`known` 不为 None 时不再去取已有索引的清单（自测用）。
pub async fn open(server: &str, conn: &Conn, known: Option<Vec<String>>) -> bool {
    let ui = CreateUi::build(server, conn);
    match known {
        Some(list) => ui.fill_known(list),
        None => ui.load_known(),
    }
    ui.d.window.present();
    ui.name.grab_focus();
    let mut ok = false;
    while ui.d.run().await.as_deref() == Some("ok") {
        let Some((n, spec)) = ui.spec() else { continue };
        ui.ok.set_sensitive(false);
        let req = plan::PlanReq::new(server, conn, &format!("{} · {n}", tr("es.create.title")), "/designer", json!({"db": "_", "table": "", "spec": spec}));
        let res = plan::open(req).await;
        ui.ok.set_sensitive(true);
        if plan::succeeded(&res) {
            ok = true;
            break;
        }
    }
    ui.d.close();
    ok
}
