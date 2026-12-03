//! 登记给宿主的驱动界面（同网页版 drivers/elasticsearch/ui.ts）：对象树节点的驱动菜单（模板文件夹「新建索引模板」；
//! 索引的打开 / 关闭、刷新、落盘、强制合并、清缓存、重建、添加别名；数据流与有写索引的别名「滚动」）、接管 new_index、
//! 结果行菜单（编辑 / 查看整篇文档、复制为新文档）与通用动作对话框的参数字段。

use std::rc::Rc;

use gtk::glib;
use serde_json::{Map, Value};

use super::action_form::{self, FormSpec};
use super::doc_editor::{self, DocTarget, Mode};
use super::{create_index, plan, template};
use crate::core::api;
use crate::core::tr;
use crate::features::drivers::{ActionField, MenuItem, NodeCtx, RowCtx};

/// 节点的驱动菜单（只给有写权限的人）。
pub fn node_menu(ctx: &NodeCtx) -> Vec<MenuItem> {
    if !ctx.can_write {
        return Vec::new();
    }
    let n = &ctx.node;
    let kind = api::s(n, "kind").to_string();
    let badge = api::s(n, "badge").to_string();
    if kind == "folder" && api::s(n, "group") == "templates" {
        let c = ctx.clone();
        return vec![MenuItem::new(&tr("es.menu.newTemplate"), "plus", move || {
            let c = c.clone();
            glib::spawn_future_local(async move {
                if template::open(&c.server, &c.conn, "index_template", "", "", None).await {
                    (c.refresh)();
                }
            });
        })];
    }
    let db = if ctx.db().is_empty() { "_".to_string() } else { ctx.db() };
    let table = ctx.table();
    let display = api::s(n, "name").to_string();
    let act = |action: &'static str, fields: fn() -> Vec<FormSpec>| {
        let c = ctx.clone();
        let (db, table, display) = (db.clone(), table.clone(), display.clone());
        move || {
            let (c, db, table, display) = (c.clone(), db.clone(), table.clone(), display.clone());
            glib::spawn_future_local(async move {
                let res = action_form::run_es_action(&c.server, &c.conn, &db, &table, &display, action, fields()).await;
                if plan::touched(&res) {
                    (c.refresh)();
                }
            });
        }
    };
    let none: fn() -> Vec<FormSpec> = Vec::new;
    if kind == "index" {
        let closed = badge == "closed";
        let item = |label: &str, icon: &'static str, run: Box<dyn Fn()>, enabled: bool| {
            let mut it = MenuItem::new(label, icon, move || (*run)());
            it.sensitive = enabled;
            it
        };
        return vec![
            if closed {
                item(&tr("es.menu.open"), "unlock", Box::new(act("es_open", none)), true)
            } else {
                item(&tr("es.menu.close"), "lock", Box::new(act("es_close", none)), true)
            },
            item(&tr("es.menu.refresh"), "refresh", Box::new(act("es_refresh", none)), !closed),
            item(&tr("es.menu.flush"), "save", Box::new(act("es_flush", none)), !closed),
            item(&tr("es.menu.forcemerge"), "collapse", Box::new(act("es_forcemerge", action_form::forcemerge_fields)), !closed),
            item(&tr("es.menu.clearCache"), "filter-x", Box::new(act("es_clear_cache", none)), !closed),
            item(&tr("es.menu.reindex"), "duplicate", Box::new(act("es_reindex", action_form::reindex_fields)), !closed),
            item(&tr("es.menu.addAlias"), "link", Box::new(act("es_add_alias", action_form::alias_fields)), true),
        ];
    }
    // 数据流，以及有写索引的别名（badge「写」）可以滚动
    if kind == "datastream" || (kind == "alias" && !badge.is_empty()) {
        return vec![MenuItem::new(&tr("es.menu.rollover"), "redo", act("es_rollover", none))];
    }
    Vec::new()
}

/// 接管 new_index：模板文件夹上是新建模板，其余是新建索引；成功后刷新节点。
pub fn new_index(ctx: &NodeCtx) {
    let c = ctx.clone();
    glib::spawn_future_local(async move {
        let n = &c.node;
        let ok = if api::s(n, "kind") == "folder" && api::s(n, "group") == "templates" {
            template::open(&c.server, &c.conn, "index_template", "", "", None).await
        } else {
            create_index::open(&c.server, &c.conn, None).await
        };
        if ok {
            (c.refresh)();
        }
    });
}

/// 行的键：_id、_index、_routing（单元格是文本时才带上）；没有 _id 时为 None。
pub fn row_key(row: &Map<String, Value>, key_cols: &[String]) -> Option<Map<String, Value>> {
    let defaults = ["_id".to_string(), "_index".to_string()];
    let cols: &[String] = if key_cols.is_empty() { &defaults } else { key_cols };
    let mut key = Map::new();
    for k in cols {
        if let Some(Value::String(s)) = row.get(k) {
            key.insert(k.clone(), Value::String(s.clone()));
        }
    }
    if key.get("_id").and_then(Value::as_str).map(|s| !s.is_empty()).unwrap_or(false) {
        Some(key)
    } else {
        None
    }
}

/// 表格与控制台结果的行菜单：编辑（只读时查看）整篇文档；可编辑时另有「复制为新文档」。保存后重新加载结果。
pub fn row_menu(ctx: &RowCtx) -> Vec<MenuItem> {
    if ctx.table.is_empty() || !ctx.row.contains_key("_id") {
        return Vec::new();
    }
    let Some(key) = row_key(&ctx.row, &ctx.key_cols) else { return Vec::new() };
    let target = DocTarget {
        server: ctx.server.clone(),
        conn: ctx.conn.clone(),
        db: if ctx.db.is_empty() { "_".into() } else { ctx.db.clone() },
        table: ctx.table.clone(),
        catalog: ctx.catalog.clone(),
        key,
        full_document: Some(ctx.full_document.clone()),
    };
    let open = |mode: Mode| {
        let (t, reload) = (target.clone(), ctx.reload.clone());
        move || {
            let (t, reload) = (t.clone(), reload.clone());
            glib::spawn_future_local(async move {
                if doc_editor::open(t, mode, None).await {
                    reload();
                }
            });
        }
    };
    let mut items = vec![MenuItem::new(&tr(if ctx.editable { "es.menu.editDoc" } else { "es.menu.viewDoc" }), "code", open(if ctx.editable { Mode::Edit } else { Mode::View }))];
    if ctx.editable {
        items.push(MenuItem::new(&tr("linux.es.menu.copyDoc"), "duplicate", open(Mode::Copy)));
    }
    items
}

/// 通用管理动作对话框（POST /actions）用的参数字段：es_* 动作与 new_index（参数约定见 docs/drivers/elasticsearch.md §8.2）。
/// 对象树与结构页上的这些动作走自己的表单（带选项名与 JSON 编辑器）；这里保证别处经通用入口调用时字段也对。
pub fn action_fields(action: &str, _node: &Value) -> Option<Vec<ActionField>> {
    let f = |key: &str, kind: &str, required: bool, label: &str, placeholder: &str| ActionField {
        key: key.into(),
        kind: kind.into(),
        required,
        label: label.into(),
        placeholder: placeholder.into(),
        ..Default::default()
    };
    Some(match action {
        "new_index" => vec![
            f("name", "text", true, "", ""),
            f("body", "json", false, "", "{\"settings\": {\"index.number_of_shards\": 1}, \"mappings\": {\"properties\": {}}, \"aliases\": {}}"),
        ],
        "es_reindex" => vec![
            f("dest", "text", true, "es.field.dest", ""),
            f("query", "json", false, "es.field.query", "{\"match_all\": {}}"),
            ActionField { options: vec!["index".into(), "create".into()], value: "index".into(), ..f("op_type", "select", false, "es.field.op_type", "") },
        ],
        "es_add_alias" => vec![f("name", "text", true, "es.field.name", ""), f("body", "json", false, "es.field.body", "{\"filter\": {\"term\": {\"status\": \"active\"}}}")],
        "es_remove_alias" => vec![f("name", "text", true, "es.field.name", "")],
        "es_forcemerge" => vec![f("max_num_segments", "number", false, "es.field.max_num_segments", "1")],
        "es_open" | "es_close" | "es_refresh" | "es_flush" | "es_clear_cache" | "es_rollover" => Vec::new(),
        _ => return None,
    })
}

/// 新建索引的入口（宿主接管 new_index 时用）。
pub fn actions() -> std::collections::HashMap<String, Rc<dyn Fn(&NodeCtx)>> {
    let mut m: std::collections::HashMap<String, Rc<dyn Fn(&NodeCtx)>> = std::collections::HashMap::new();
    m.insert("new_index".into(), Rc::new(new_index));
    m
}
