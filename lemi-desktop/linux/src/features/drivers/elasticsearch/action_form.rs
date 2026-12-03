//! 驱动动作（/actions 的 es_* 动作）的参数表单（同网页版 ActionFormDialog.vue 与 ui.ts 的 reindexFields / aliasFields /
//! forcemergeFields / runEsAction）：填完得到 params（数字字段转数字、JSON 字段解析），再预览执行。

use std::rc::Rc;

use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::{kit, plan};
use crate::core::model::Conn;
use crate::core::tr;
use crate::trf;
use crate::widgets::{dialogs, util};

/// 表单的一个字段。
#[derive(Clone, Debug, Default)]
pub struct FormSpec {
    pub key: String,
    pub label: String,
    /// text / number / json / select
    pub kind: &'static str,
    pub required: bool,
    pub value: String,
    pub placeholder: String,
    /// select 的选项（值、显示名）
    pub options: Vec<(String, String)>,
}

fn spec(key: &str, label_key: &str, kind: &'static str) -> FormSpec {
    FormSpec { key: key.into(), label: tr(label_key), kind, ..Default::default() }
}

/// 重建到另一个索引：目标索引、只复制匹配的文档、写入方式。
pub fn reindex_fields() -> Vec<FormSpec> {
    vec![
        FormSpec { required: true, ..spec("dest", "es.field.dest", "text") },
        FormSpec { placeholder: "{\"match_all\": {}}".into(), ..spec("query", "es.field.query", "json") },
        FormSpec {
            value: "index".into(),
            options: vec![("index".into(), tr("es.field.opIndex")), ("create".into(), tr("es.field.opCreate"))],
            ..spec("op_type", "es.field.op_type", "select")
        },
    ]
}

/// 添加别名：别名、定义（filter、routing、is_write_index）。
pub fn alias_fields() -> Vec<FormSpec> {
    vec![
        FormSpec { required: true, ..spec("name", "es.field.name", "text") },
        FormSpec { placeholder: "{\"filter\": {\"term\": {\"status\": \"active\"}}, \"is_write_index\": false}".into(), ..spec("body", "es.field.body", "json") },
    ]
}

/// 强制合并：合并后的段数。
pub fn forcemerge_fields() -> Vec<FormSpec> {
    vec![FormSpec { placeholder: "1".into(), ..spec("max_num_segments", "es.field.max_num_segments", "number") }]
}

/// 一个字段的取值方式。
enum Getter {
    Entry(gtk::Entry),
    Select(gtk::DropDown, Vec<(String, String)>),
    Json(Rc<crate::widgets::sql_editor::SqlEditor>),
}

impl Getter {
    fn text(&self) -> String {
        match self {
            Getter::Entry(e) => e.text().to_string(),
            Getter::Select(dd, opts) => util::dropdown_value(dd, opts),
            Getter::Json(ed) => ed.text(),
        }
    }
}

/// 表单转 params；出错时返回出错字段的标签。
fn params_of(fields: &[FormSpec], getters: &[Getter]) -> Result<Value, String> {
    let mut out = Map::new();
    for (f, g) in fields.iter().zip(getters) {
        let raw = g.text().trim().to_string();
        if raw.is_empty() {
            if f.required {
                return Err(f.label.clone());
            }
            continue;
        }
        let v = match f.kind {
            "number" => match raw.parse::<f64>() {
                Ok(n) if n.is_finite() => {
                    if n.fract() == 0.0 && n.abs() < 9.0e15 {
                        json!(n as i64)
                    } else {
                        json!(n)
                    }
                }
                _ => return Err(f.label.clone()),
            },
            "json" => serde_json::from_str::<Value>(&raw).map_err(|_| f.label.clone())?,
            _ => Value::String(raw),
        };
        out.insert(f.key.clone(), v);
    }
    Ok(Value::Object(out))
}

/// 表单对话框（同步建好）：对话框、每个字段的取值方式、第一个可输入的控件、错误提示。
fn build(title: &str, fields: &[FormSpec]) -> (Rc<dialogs::Dialog>, Vec<Getter>, Option<gtk::Widget>, gtk::Label) {
    kit::ensure_css();
    let d = dialogs::Dialog::new(None, title, 560);
    let mut getters = Vec::new();
    let mut first: Option<gtk::Widget> = None;
    for f in fields {
        match f.kind {
            "select" => {
                let dd = util::dropdown(&f.options, &f.value);
                d.content.append(&kit::field(&f.label, f.required, &dd));
                getters.push(Getter::Select(dd, f.options.clone()));
            }
            "json" => {
                let (w, ed) = kit::json_editor(&f.value, true, 120, &f.placeholder, false);
                d.content.append(&kit::field(&f.label, f.required, &w));
                if first.is_none() {
                    first = Some(ed.view.clone().upcast());
                }
                getters.push(Getter::Json(ed));
            }
            _ => {
                let e = util::entry(&f.value, &f.placeholder);
                e.add_css_class("lemi-mono");
                e.set_activates_default(true);
                if f.kind == "number" {
                    e.set_input_purpose(gtk::InputPurpose::Number);
                }
                d.content.append(&kit::field(&f.label, f.required, &e));
                if first.is_none() {
                    first = Some(e.clone().upcast());
                }
                getters.push(Getter::Entry(e));
            }
        }
    }
    let err = kit::error_box();
    d.content.append(&err);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok = d.add_button(&tr("explorer.actPreview"), "ok", "primary");
    d.set_default(&ok);
    (d, getters, first, err)
}

/// 打开参数表单；取消返回 None。
pub async fn open(title: &str, fields: &[FormSpec]) -> Option<Value> {
    let (d, getters, first, err) = build(title, fields);
    d.window.present();
    if let Some(w) = &first {
        w.grab_focus();
    }
    let mut out = None;
    while d.run().await.as_deref() == Some("ok") {
        match params_of(fields, &getters) {
            Ok(v) => {
                out = Some(v);
                break;
            }
            Err(label) => kit::set_error(&err, &trf!("explorer.actFieldBad", field = label)),
        }
    }
    d.close();
    out
}

/// 对象（索引、别名、数据流）上的驱动动作：有参数时先填表单，再预览执行（POST /actions）。
/// 返回执行响应（取消为 None；是否成功用 plan::succeeded / touched 判断）。
pub async fn run_es_action(server: &str, conn: &Conn, db: &str, table: &str, display: &str, action: &str, fields: Vec<FormSpec>) -> Option<Value> {
    let title = trf!(&format!("es.act.{action}"), name = if display.is_empty() { table } else { display });
    let params = if fields.is_empty() { json!({}) } else { open(&title, &fields).await? };
    let body = json!({"action": action, "db": if db.is_empty() { "_" } else { db }, "table": table, "params": params});
    let mut req = plan::PlanReq::new(server, conn, &title, "/actions", body);
    // 关闭索引后不能读写：执行按钮按危险操作显示
    req.danger = action == "es_close";
    plan::open(req).await
}
