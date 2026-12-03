//! 新建或编辑模板（同网页版 TemplateDialog.vue，docs/drivers/elasticsearch.md §8.1）：类型（索引模板 / 组件模板）、名称、定义 JSON →
//! POST /designer {db: "_", table: ""（新建）或 "_index_template/<名>" 等, spec: {kind, name, template}} 先预览再执行。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::prelude::*;
use serde_json::{json, Value};

use super::{forms, kit, plan};
use crate::core::model::Conn;
use crate::core::tr;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, util};

/// 新建时的定义骨架（与网页版的 SKELETON 相同，键的顺序也相同）。
fn skeleton(kind: &str) -> &'static str {
    match kind {
        "index_template" => {
            "{\n  \"index_patterns\": [\n    \"logs-*\"\n  ],\n  \"priority\": 100,\n  \"template\": {\n    \"settings\": {\n      \"index.number_of_shards\": 1\n    },\n    \"mappings\": {\n      \"properties\": {}\n    },\n    \"aliases\": {}\n  }\n}"
        }
        "component_template" => "{\n  \"template\": {\n    \"settings\": {},\n    \"mappings\": {\n      \"properties\": {}\n    }\n  }\n}",
        _ => "{}",
    }
}

struct TemplateUi {
    editing: bool,
    d: Rc<dialogs::Dialog>,
    kinds: Vec<(String, String)>,
    kind: gtk::DropDown,
    name: gtk::Entry,
    body: Rc<SqlEditor>,
    err: gtk::Label,
    ok: gtk::Button,
}

impl TemplateUi {
    fn build(kind: &str, name: &str, template: Option<Value>) -> Rc<TemplateUi> {
        kit::ensure_css();
        let editing = !name.is_empty();
        let d = dialogs::Dialog::new(None, &tr(if editing { "es.template.editTitle" } else { "es.template.newTitle" }), 680);
        d.window.set_default_size(680, 620);
        let mut kinds = vec![("index_template".to_string(), tr("es.template.index_template")), ("component_template".to_string(), tr("es.template.component_template"))];
        if editing && kind == "legacy_template" {
            kinds.push(("legacy_template".into(), tr("es.template.legacy_template")));
        }
        let kind_dd = util::dropdown(&kinds, kind);
        kind_dd.set_sensitive(!editing);
        let name_e = util::entry(name, "");
        name_e.add_css_class("lemi-mono");
        name_e.set_sensitive(!editing);
        name_e.set_activates_default(true);
        let top = util::hbox(12);
        let kf = kit::field(&tr("es.template.kind"), false, &kind_dd);
        kf.set_size_request(200, -1);
        top.append(&kf);
        let nf = kit::field(&tr("es.template.name"), true, &name_e);
        nf.set_hexpand(true);
        top.append(&nf);
        d.content.append(&top);
        let initial = match &template {
            Some(t) => serde_json::to_string_pretty(t).unwrap_or_default(),
            None => skeleton(kind).to_string(),
        };
        let (bw, body) = kit::json_editor(&initial, true, 380, "", true);
        d.content.append(&kit::field(&tr("es.template.body"), false, &bw));
        let err = kit::error_box();
        d.content.append(&err);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let ok = d.add_button(&tr("es.template.save"), "ok", "primary");
        let ui = Rc::new(TemplateUi { editing, d, kinds, kind: kind_dd, name: name_e, body, err, ok });
        if !editing {
            // 换类型：定义还没改过时换成新类型的骨架（改过的不动）
            let current = RefCell::new(initial);
            let w = Rc::downgrade(&ui);
            ui.kind.connect_selected_notify(move |dd| {
                let Some(ui) = w.upgrade() else { return };
                let next = skeleton(&util::dropdown_value(dd, &ui.kinds)).to_string();
                if ui.body.text().trim() == current.borrow().trim() {
                    ui.body.set_text(&next);
                }
                current.replace(next);
            });
        }
        ui
    }

    /// 校验并生成 spec；不合法时显示错误并返回 None。
    fn spec(&self) -> Option<(String, Value)> {
        kit::set_error(&self.err, "");
        let n = self.name.text().trim().to_string();
        if n.is_empty() {
            kit::set_error(&self.err, &tr("es.template.nameBad"));
            return None;
        }
        let Ok(Some(tpl)) = forms::parse_object(&self.body.text(), false) else {
            kit::set_error(&self.err, &tr("es.template.bodyBad"));
            return None;
        };
        let k = util::dropdown_value(&self.kind, &self.kinds);
        Some((n.clone(), json!({"kind": k, "name": n, "template": Value::Object(tpl)})))
    }
}

/// 新建（`name` 为空）或编辑模板；`table` 为编辑时的对象名（_index_template/<名> 等），`template` 为现有定义。成功返回 true。
pub async fn open(server: &str, conn: &Conn, kind: &str, name: &str, table: &str, template: Option<Value>) -> bool {
    let ui = TemplateUi::build(if kind.is_empty() { "index_template" } else { kind }, name, template);
    ui.d.window.present();
    if ui.editing {
        ui.body.grab_focus();
    } else {
        ui.name.grab_focus();
    }
    let mut ok = false;
    while ui.d.run().await.as_deref() == Some("ok") {
        let Some((n, spec)) = ui.spec() else { continue };
        let title = format!("{} · {n}", tr(if ui.editing { "es.template.editTitle" } else { "es.template.newTitle" }));
        ui.ok.set_sensitive(false);
        let res = plan::open(plan::PlanReq::new(server, conn, &title, "/designer", json!({"db": "_", "table": table, "spec": spec}))).await;
        ui.ok.set_sensitive(true);
        if plan::succeeded(&res) {
            ok = true;
            break;
        }
    }
    ui.d.close();
    ok
}
