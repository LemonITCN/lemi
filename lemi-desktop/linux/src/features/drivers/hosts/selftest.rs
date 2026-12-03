//! 通用宿主的自测（ONLY=generic）：全部用写死的数据构造，不连任何数据库——
//! /actions 预览对话框（样例计划：警告、影响数量、「不在同一事务里」、输入对象名确认）、参数表单、只显示一次的执行结果；
//! 结构标签的通用页（样例 CollectionInfo 的字段 / 索引 / 校验规则）；文档结果的表格 / JSON / 树（样例文档含 $json / $ext / $none）
//! 与文档值面板；控制台执行前的确认框（核心 lang.classify）；对象树的分组默认展开、收起记忆与「加载更多」。
//! 另有不截图的检查：节点显示名登记、加载更多的合并、驱动结构页 / 数据视图宿主的回调、ES「执行当前语句」按请求块切分。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::action::{ActionDialog, Planner};
use super::docview::DocResultView;
use super::nav;
use super::structure::{InfoLoader, StructureTab};
use crate::app::selftest::{settle, wait_until, window_titled, Env, Report};
use crate::app::workbench::TabPage;
use crate::core::model::{Conn, ResultColumn};
use crate::core::rpc::call;
use crate::core::tr;
use crate::features::drivers::{self, ActionField, DriverUi, LanguageSpec, NodeCtx};
use crate::widgets::grid::DataGrid;

/// 自测登记的假驱动（不会与真实驱动重名）。
const TEST_DRIVER: &str = "lemi-selftest";

fn sample_plan() -> Value {
    json!({
        "statements": [
            "db.getSiblingDB(\"shop\").orders.drop()",
            "db.getSiblingDB(\"shop\").orders_archive.drop()",
            "db.getSiblingDB(\"shop\").system.views.deleteOne({_id: \"shop.order_summary\"})"
        ],
        "atomic": false,
        "warnings": ["集合 orders 里有 12,480 篇文档，删除后无法恢复", "视图 order_summary 依赖这个集合，会一并失效"],
        "count": 3
    })
}

fn sample_collection() -> Value {
    json!({
        "kind": "collection", "name": "orders", "db": "shop", "sampled": 1000, "key": ["_id"],
        "fields": [
            {"name": "_id", "types": {"objectId": 1.0}, "count": 1000, "sample": {"$ext": "ObjectId", "v": "665f1c2ab7e4d2a1f0c3e9a1"}},
            {"name": "customer", "types": {"string": 1.0}, "count": 1000, "sample": "上海·陈晓"},
            {"name": "total", "types": {"double": 0.94, "int": 0.06}, "count": 1000, "sample": {"$ext": "Double", "v": "1288.5"}},
            {"name": "status", "types": {"string": 1.0}, "count": 1000, "sample": "paid"},
            {"name": "items", "types": {"array": 1.0}, "count": 998, "sample": {"$json": [{"sku": "A-102", "qty": 2}]}},
            {"name": "address.city", "types": {"string": 0.97, "null": 0.03}, "count": 970, "sample": "上海"},
            {"name": "coupon", "types": {"string": 1.0}, "count": 214, "sample": "SPRING-20"},
            {"name": "created_at", "types": {"date": 1.0}, "count": 1000, "sample": {"$ext": "Date", "v": "2024-05-01T08:00:00Z"}}
        ],
        "indexes": [
            {"name": "_id_", "keys": {"_id": 1}, "unique": true},
            {"name": "customer_1_created_at_-1", "keys": {"customer": 1, "created_at": -1}},
            {"name": "status_1", "keys": {"status": 1}, "sparse": true, "partial": {"status": {"$exists": true}}},
            {"name": "created_at_ttl", "keys": {"created_at": 1}, "ttl": 7776000}
        ],
        "validator": {"$jsonSchema": {"bsonType": "object", "required": ["customer", "total"], "properties": {"total": {"bsonType": "double", "minimum": 0}, "status": {"enum": ["new", "paid", "shipped"]}}}},
        "settings": {"capped": false, "collation": {"locale": "zh"}},
        "stats": {"count": 12480, "size": 7340032, "storage_size": 3145728, "index_size": 1048576},
        "aliases": []
    })
}

fn doc_columns() -> Vec<ResultColumn> {
    let c = |n: &str, t: &str, k: &str| ResultColumn { name: n.into(), type_name: t.into(), kind: k.into(), ..Default::default() };
    vec![c("_id", "objectId", "other"), c("customer", "string", "string"), c("total", "double", "other"), c("tags", "array", "json"), c("address", "object", "json"), c("vip", "bool", "json"), c("coupon", "string", "string")]
}

fn doc_rows() -> Vec<Vec<Value>> {
    let oid = |s: &str| json!({"$ext": "ObjectId", "v": s});
    let dbl = |s: &str| json!({"$ext": "Double", "v": s});
    let none = json!({"$none": true});
    vec![
        vec![oid("665f1c2ab7e4d2a1f0c3e9a1"), json!("陈晓"), dbl("1288.5"), json!({"$json": ["new", "gift"]}), json!({"$json": {"city": "上海", "zip": "200001"}}), json!({"$json": true}), json!("SPRING-20")],
        vec![oid("665f1c2ab7e4d2a1f0c3e9a2"), json!("Liam Carter"), dbl("86"), json!({"$json": []}), json!({"$json": {"city": "Seattle", "zip": "98101"}}), json!({"$json": false}), none.clone()],
        vec![oid("665f1c2ab7e4d2a1f0c3e9a3"), json!("王芳"), dbl("452.25"), json!({"$json": ["repeat"]}), none.clone(), json!({"$json": null}), none.clone()],
        vec![oid("665f1c2ab7e4d2a1f0c3e9a4"), json!("Sofia Rossi"), dbl("39.9"), json!({"$json": ["new"]}), json!({"$json": {"city": "Milano", "zip": "20121"}}), none.clone(), json!("WELCOME")],
        vec![oid("665f1c2ab7e4d2a1f0c3e9a5"), json!("李强"), dbl("2010"), json!({"$json": ["vip", "repeat", "gift"]}), json!({"$json": {"city": "杭州", "zip": "310000"}}), json!({"$json": true}), none],
    ]
}

/// 对象树样例：一个文档库（集合分组默认展开、视图分组用户收起过、系统集合）与一个按前缀分组的键空间（扫描未完：「37+」与加载更多），
/// 另有 PostgreSQL 风格的分区表与物化视图分组。
fn tree_nodes() -> Vec<Value> {
    let leaf = |db: &str, group: &str, name: &str, kind: &str, icon: &str, detail: &str| {
        json!({"key": format!("{db}/{group}/{name}"), "path": [db, group, name], "kind": kind, "name": name, "icon": icon, "expandable": false, "detail": detail, "open": "data", "actions": ["data", "console", "design", "indexes", "export", "copy_name", "drop"], "ref": {"db": db, "table": name, "type": kind}})
    };
    let folder = |db: &str, group: &str, name: &str, count: i64, children: Vec<Value>| {
        json!({"key": format!("{db}/{group}"), "path": [db, group], "kind": "folder", "group": group, "name": name, "icon": "folder", "expandable": true, "count": count, "actions": ["refresh"], "ref": {"db": db, "type": group}, "children": children})
    };
    let shop = json!({
        "key": "shop", "path": ["shop"], "kind": "database", "name": "shop", "icon": "database", "expandable": true, "size_bytes": 7340032, "actions": ["console", "new_collection", "refresh", "drop_database"], "ref": {"db": "shop", "type": "database"},
        "children": [
            folder("shop", "collections", "Collections", 3, vec![leaf("shop", "collections", "customers", "collection", "collection", "1,204"), leaf("shop", "collections", "events", "collection", "collection", "88,410"), leaf("shop", "collections", "orders", "collection", "collection", "12,480")]),
            folder("shop", "views", "Views", 1, vec![leaf("shop", "views", "order_summary", "view", "view", "")]),
            folder("shop", "system", "System", 1, vec![leaf("shop", "system", "system.profile", "collection", "collection", "")])
        ]
    });
    // 嵌套太深，json! 宏展开不了：按 JSON 文本解析
    let public: Value = serde_json::from_str(PG_TREE).unwrap_or(Value::Null);
    let keys = json!({"key": "session", "path": ["0", "session"], "kind": "folder", "name": "session:", "icon": "folder", "expandable": true, "detail": "37+", "actions": ["refresh", "delete_keys"], "ref": {"db": "0", "type": "folder"}});
    vec![shop, public, keys]
}

/// PostgreSQL 风格的模式：表分组里有分区表（子分区），另有物化视图分组。
const PG_TREE: &str = r#"{
  "key": "public", "path": ["public"], "kind": "database", "name": "public", "icon": "schema", "expandable": true, "actions": ["console", "refresh"], "ref": {"db": "public", "type": "database"},
  "children": [
    {"key": "public/tables", "path": ["public", "tables"], "kind": "folder", "group": "tables", "name": "表", "icon": "folder", "expandable": true, "count": 2, "actions": ["refresh"], "ref": {"db": "public", "type": "tables"}, "children": [
      {"key": "public/tables/measurements", "path": ["public", "tables", "measurements"], "kind": "table", "name": "measurements", "icon": "table", "expandable": true, "badge": "3 个分区", "open": "data", "actions": ["data", "console", "ddl"], "ref": {"db": "public", "table": "measurements", "type": "table"}, "children": [
        {"key": "public/partitions/measurements_2024q1", "path": ["public", "partitions", "measurements_2024q1"], "kind": "partition", "name": "measurements_2024q1", "icon": "partition", "expandable": false, "detail": "FOR VALUES FROM ('2024-01-01') TO ('2024-04-01')", "open": "data", "actions": ["data", "console", "ddl", "export", "copy_name"], "ref": {"db": "public", "table": "measurements_2024q1", "type": "partition"}},
        {"key": "public/partitions/measurements_2024q2", "path": ["public", "partitions", "measurements_2024q2"], "kind": "partition", "name": "measurements_2024q2", "icon": "partition", "expandable": false, "detail": "FOR VALUES FROM ('2024-04-01') TO ('2024-07-01')", "open": "data", "actions": ["data", "console", "ddl", "export", "copy_name"], "ref": {"db": "public", "table": "measurements_2024q2", "type": "partition"}}
      ]},
      {"key": "public/tables/users", "path": ["public", "tables", "users"], "kind": "table", "name": "users", "icon": "table", "expandable": false, "detail": "1.2 万行", "open": "data", "actions": ["data"], "ref": {"db": "public", "table": "users", "type": "table"}}
    ]},
    {"key": "public/matviews", "path": ["public", "matviews"], "kind": "folder", "group": "matviews", "name": "物化视图", "icon": "folder", "expandable": true, "count": 1, "actions": ["refresh"], "ref": {"db": "public", "type": "matviews"}, "children": [
      {"key": "public/matviews/daily_sales", "path": ["public", "matviews", "daily_sales"], "kind": "matview", "name": "daily_sales", "icon": "matview", "expandable": false, "open": "data", "actions": ["data", "console", "ddl", "export", "copy_name"], "ref": {"db": "public", "table": "daily_sales", "type": "matview"}}
    ]}
  ]
}"#;

/// 一个假的连接（自测登记的假驱动），用来检查登记接口的宿主。
fn fake_conn(env: &Env, name: &str, env_tag: &str) -> Conn {
    let mut c = env.conn.clone();
    c.driver = TEST_DRIVER.into();
    c.name = name.into();
    c.env = env_tag.into();
    c
}

async fn close_window(w: &gtk::Window) {
    w.close();
    glib::timeout_future(std::time::Duration::from_millis(150)).await;
}

pub async fn run(rep: &mut Report, env: &Env) {
    let server = env.server.clone();
    register_fake();
    checks(rep, env).await;
    actions(rep, env, &server).await;
    structure(rep, env, &server).await;
    docviews(rep, env).await;
    console_confirm(rep, env).await;
    explorer(rep, env, &server).await;
}

/// 自测用的假驱动：节点显示名（库 0 显示为 db0）、结构页、数据视图、确认规则。
fn register_fake() {
    let mut ui = DriverUi { label: Some(Rc::new(|n: &Value| if crate::core::api::s(n, "kind") == "database" { Some(format!("db{}", crate::core::api::s(n, "name"))) } else { None })), ..Default::default() };
    ui.structure = Some(Rc::new(|ctx: Rc<drivers::StructureCtx>| {
        let l = gtk::Label::new(Some(&format!("{} · {}", ctx.table, ctx.section.borrow())));
        let c2 = ctx.clone();
        let lw = l.downgrade();
        ctx.on_section.replace(Some(Rc::new(move |s: &str| {
            c2.section.replace(s.to_string());
            if let Some(l) = lw.upgrade() {
                l.set_text(s);
            }
        })));
        (ctx.set_dirty)(true);
        l.upcast()
    }));
    ui.data_view = Some(Rc::new(|ctx: Rc<drivers::DataViewCtx>| {
        let key = ctx.table.clone();
        ctx.read_state.replace(Some(Rc::new(move |_n: usize| json!({"key": key, "key_type": "hash"}))));
        (ctx.set_title)("session:renamed");
        gtk::Label::new(Some(&ctx.table)).upcast()
    }));
    ui.action_fields = Some(Rc::new(|action: &str, _node: &Value| {
        if action == "new_index" {
            let mut f = ActionField::generic(action, &json!({}));
            if let Some(b) = f.iter_mut().find(|f| f.key == "body") {
                b.raw = true;
            }
            Some(f)
        } else {
            None
        }
    }));
    ui.monitor_panels.insert(
        "bigkeys".into(),
        Rc::new(|ctx: Rc<drivers::MonitorPanelCtx>| gtk::Label::new(Some(&format!("panel:{}", crate::core::api::s(&ctx.section, "id")))).upcast()),
    );
    drivers::register(TEST_DRIVER, ui);
    drivers::register_language("lemi-selftest", LanguageSpec { doc_view: "tree", danger: Some(|s: &str| if s.contains("DROP") { "删除整个测试空间".to_string() } else { String::new() }), ..Default::default() });
}

/// 不截图的检查。
async fn checks(rep: &mut Report, env: &Env) {
    let fake = fake_conn(env, "测试键值库", "");
    // 节点显示名、控制台库下拉的显示名
    let n = json!({"key": "0", "path": ["0"], "kind": "database", "name": "0"});
    let l = drivers::label_of(&fake, &n);
    let d = nav::db_label(&fake, "3");
    rep.check("generic-label-of", if l == "db0" && d == "db3" { Ok(format!("{l} / {d}")) } else { Err(format!("label_of={l} db_label={d}")) });
    // 加载更多：同键的文件夹累加对象数（还有下一页时写成 N+）
    let cur = vec![json!({"key": "a", "kind": "folder", "detail": "37+"}), json!({"key": "k1", "kind": "key"})];
    let next = vec![json!({"key": "a", "kind": "folder", "count": 5}), json!({"key": "k2", "kind": "key"}), json!({"key": "k1", "kind": "key"})];
    let (m, added) = nav::merge_nodes(&cur, &next, true);
    let ok = crate::core::api::s(&m[0], "detail") == "42+" && added.len() == 1 && crate::core::api::s(&added[0], "key") == "k2";
    let (m2, _) = nav::merge_nodes(&cur, &next, false);
    let ok2 = m2[0].get("count").and_then(Value::as_i64) == Some(42);
    rep.check("generic-nav-merge", if ok && ok2 { Ok("37+ + 5 → 42+ / 42".into()) } else { Err(format!("{m:?} {added:?} {m2:?}")) });
    // 管理动作的参数：驱动登记的字段（raw JSON 原文传值）与通用字段
    let fields = drivers::get(TEST_DRIVER).and_then(|d| d.action_fields.as_ref().and_then(|f| f("new_index", &json!({})))).unwrap_or_default();
    let mut vals = HashMap::new();
    vals.insert("name".to_string(), "age_1".to_string());
    vals.insert("body".to_string(), "{\"b\": 1, \"a\": -1}".to_string());
    let p = ActionField::params(&fields, &vals);
    rep.check("generic-action-params", match &p {
        Ok(v) if v.get("body").and_then(Value::as_str) == Some("{\"b\": 1, \"a\": -1}") => Ok(v.to_string()),
        other => Err(format!("{other:?}")),
    });
    // 驱动的结构页：宿主切分区、改动圆点
    let tab = StructureTab::new(&env.server, &fake, "", "0", "session:1", "fields", None);
    tab.show_section("indexes");
    rep.check("generic-structure-host", if tab.section() == "indexes" && tab.dirty() { Ok("on_section + set_dirty".into()) } else { Err(format!("section={} dirty={}", tab.section(), tab.dirty())) });
    // 驱动的数据视图：标题回写、读状态并进驱动登记的字段
    let view = drivers::get(TEST_DRIVER).and_then(|d| d.data_view.clone());
    match view {
        Some(v) => {
            let dv = super::dataview::DataViewTab::new(&env.server, &fake, "", "0", "session:1", v);
            let st = dv.read_state(5);
            let ok = dv.title() == "session:renamed" && st.get("key_type").and_then(Value::as_str) == Some("hash") && st.get("kind").and_then(Value::as_str) == Some("table");
            rep.check("generic-dataview-host", if ok { Ok(st.to_string()) } else { Err(st.to_string()) });
        }
        None => rep.check("generic-dataview-host", Err("data_view not registered".into())),
    }
    // 监控：驱动登记了分区面板时，通用分区换成驱动的面板、不再取数
    {
        use crate::features::monitor::panes::Pane;
        let pctx = Rc::new(crate::features::monitor::panes::PaneCtx { server: env.server.clone(), conn: fake.clone() });
        let sec = crate::features::monitor::generic::Section::parse(&json!({"id": "bigkeys", "label": "大键", "kind": "table", "refresh_sec": 5}));
        let pane = crate::features::monitor::generic::GenericTablePane::new(pctx, sec);
        let w = pane.widget();
        let text = w.first_child().and_then(|c| c.downcast::<gtk::Label>().ok()).map(|l| l.text().to_string()).unwrap_or_default();
        rep.check("generic-monitor-panel", if text == "panel:bigkeys" && pane.loaded() { Ok(text) } else { Err(format!("child={text:?} loaded={}", pane.loaded())) });
        pane.stop();
    }
    // ES 的 Dev Tools 格式：「执行当前语句」按请求块（光标在请求体里）
    let text = "GET _cat/indices?v\n\nPOST orders/_search\n{\n  \"query\": {\"match\": {\"status\": \"paid\"}}\n}\n";
    let pos = text.find("match").unwrap_or(0) as i64;
    match call("lang.statement_at", json!({"language": "es", "text": text, "pos": pos})).await {
        Ok(r) => {
            let (a, b) = (r.get("start").and_then(Value::as_i64).unwrap_or(0) as usize, r.get("end").and_then(Value::as_i64).unwrap_or(0) as usize);
            let got = text.get(a..b).unwrap_or("");
            rep.check("generic-es-statement-at", if got.starts_with("POST orders/_search") && got.trim_end().ends_with('}') { Ok(got.replace('\n', "⏎")) } else { Err(format!("got {got:?}")) });
        }
        Err(e) => rep.check("generic-es-statement-at", Err(e.text())),
    }
    // 一律禁止的语句不执行（核心分类器）
    let pg = {
        let mut c = env.conn.clone();
        c.driver = "postgres".into();
        c
    };
    match crate::features::console::precheck(None, &env.server, &pg, "sql:postgres", "COPY t FROM PROGRAM 'id'").await {
        crate::features::console::Precheck::Forbidden { reason, .. } => rep.check("generic-console-forbidden", Ok(reason)),
        _ => rep.check("generic-console-forbidden", Err("COPY … FROM PROGRAM was not forbidden".into())),
    }
}

/// /actions 对话框：预览（警告、影响数量、不在同一事务里、输入对象名）、参数表单、只显示一次的结果。
async fn actions(rep: &mut Report, env: &Env, server: &str) {
    let conn = fake_conn(env, "订单库", "prod");
    let node = json!({"key": "shop/collections/orders", "path": ["shop", "collections", "orders"], "kind": "collection", "name": "orders", "actions": ["drop"], "ref": {"db": "shop", "table": "orders", "type": "collection"}});
    let refreshed = Rc::new(Cell::new(false));
    let r2 = refreshed.clone();
    let ctx = NodeCtx { server: server.to_string(), conn: conn.clone(), node, can_write: true, can_manage: true, refresh: Rc::new(move || r2.set(true)) };
    let plan = sample_plan();
    let calls: Rc<RefCell<Vec<bool>>> = Rc::new(RefCell::new(Vec::new()));
    let c2 = calls.clone();
    let planner: Planner = Rc::new(move |execute: bool, _params: Value| {
        c2.borrow_mut().push(execute);
        let plan = plan.clone();
        Box::pin(async move { Ok(plan) })
    });
    // 危险动作：打开就预览，输入对象名后才能执行
    let dlg = ActionDialog::new(ctx.clone(), "drop", Vec::new(), planner.clone(), Some(&env.main.window.clone().upcast()));
    let d2 = dlg.clone();
    glib::spawn_future_local(async move {
        let _ = d2.run().await;
    });
    let d3 = dlg.clone();
    wait_until(5, move || d3.has_plan()).await;
    dlg.type_name_for_test("orders");
    dlg.dialog.window.set_default_size(620, -1);
    settle(dlg.dialog.window.upcast_ref(), 400).await;
    rep.shot("generic-actions-preview", &dlg.dialog.window, None).await;
    dlg.dialog.respond("cancel");
    glib::timeout_future(std::time::Duration::from_millis(200)).await;
    rep.check("generic-actions-flow", if calls.borrow().as_slice() == [false] && dlg.action() == "drop" { Ok("drop: preview only (execute=false)".into()) } else { Err(format!("{:?}", calls.borrow())) });

    // 有参数的动作：先填参数
    let node2 = json!({"key": "shop/collections/orders", "kind": "collection", "name": "orders", "ref": {"db": "shop", "table": "orders"}});
    let ctx2 = NodeCtx { node: node2, ..ctx.clone() };
    let fields = super::action::fields_for(&ctx2, "new_index");
    let dlg2 = ActionDialog::new(ctx2, "new_index", fields, planner, Some(&env.main.window.clone().upcast()));
    dlg2.set_input_for_test("name", "customer_1_created_at_-1");
    dlg2.set_input_for_test("body", "{\n  \"customer\": 1,\n  \"created_at\": -1\n}");
    let d4 = dlg2.clone();
    glib::spawn_future_local(async move {
        let _ = d4.run().await;
    });
    settle(dlg2.dialog.window.upcast_ref(), 400).await;
    rep.shot("generic-actions-form", &dlg2.dialog.window, None).await;
    dlg2.dialog.respond("cancel");
    glib::timeout_future(std::time::Duration::from_millis(200)).await;

    // 执行后只显示一次的结果（例如新建 API Key 的密钥）
    super::show_plan_result(Some(&env.main.window.clone().upcast()), &json!({"id": "VuaCfGcBCdbkQm-e5aOx", "name": "lemi-readonly", "api_key": "ui2lp2axTNmsyakw9tvNnw", "encoded": "VnVhQ2ZHY0JDZGJrUW0tZTVhT3g6dWkybHAyYXhUTm1zeWFrdzl0dk5udw=="}));
    let title = tr("dbusers.resultTitle");
    let t2 = title.clone();
    wait_until(3, move || window_titled(&t2).is_some()).await;
    match window_titled(&title) {
        Some(w) => {
            settle(w.upcast_ref(), 300).await;
            rep.shot("generic-actions-result", &w, None).await;
            close_window(&w).await;
        }
        None => rep.check("generic-actions-result", Err("result dialog not shown".into())),
    }
}

/// 结构标签的通用页：字段、索引、校验规则（写死的 CollectionInfo）。
async fn structure(rep: &mut Report, env: &Env, server: &str) {
    let Some(wb) = crate::app::workbench() else { return };
    let info = sample_collection();
    let loader: InfoLoader = Rc::new(move || {
        let info = info.clone();
        Box::pin(async move { Ok(info) })
    });
    let tab = StructureTab::new(server, &env.conn, "", "shop", "orders", "fields", Some(loader));
    let entry = wb.open("selftest-structure", tab.clone(), false, true);
    let t2 = tab.clone();
    wait_until(5, move || t2.generic().map(|g| g.section.borrow().clone()).is_some()).await;
    settle(env.main.window.upcast_ref(), 700).await;
    rep.shot("generic-structure-fields", &env.main.window, None).await;
    tab.show_section("indexes");
    settle(env.main.window.upcast_ref(), 500).await;
    rep.shot("generic-structure-indexes", &env.main.window, None).await;
    tab.show_section("validator");
    settle(env.main.window.upcast_ref(), 500).await;
    rep.shot("generic-structure-validator", &env.main.window, None).await;
    let p = tab.persist();
    rep.check("generic-structure-persist", if crate::core::api::s(&p, "kind") == "structure" && crate::core::api::s(&p, "section") == "validator" { Ok(p.to_string()) } else { Err(p.to_string()) });
    wb.remove(&entry.id);
}

/// 文档结果的三种视图（样例文档含 $json / $ext / $none）与文档的值面板。
async fn docviews(rep: &mut Report, _env: &Env) {
    let grid = DataGrid::new();
    grid.set_context("lemi-selftest", "mongo", "shop", "orders");
    grid.set_data_model("document");
    grid.set_data(&doc_columns(), doc_rows(), true, vec!["_id".into()]);
    let view = DocResultView::new(grid.clone(), "table");
    view.set_document(true);
    let win = gtk::Window::builder().title("Lemi · documents").default_width(1040).default_height(460).build();
    win.set_child(Some(&view.root));
    win.present();
    settle(win.upcast_ref(), 700).await;
    rep.shot("generic-docview-table", &win, None).await;
    view.set_mode("json");
    settle(win.upcast_ref(), 800).await;
    rep.shot("generic-docview-json", &win, None).await;
    view.set_mode("tree");
    if let Some(t) = view.tree() {
        t.toggle_path("/0");
        t.toggle_path("/0/address");
        t.toggle_path("/2");
    }
    settle(win.upcast_ref(), 500).await;
    rep.shot("generic-docview-tree", &win, None).await;
    // 深色：树的颜色跟着颜色表
    let before = crate::core::ctx::ctx().setting_str("theme", "system");
    crate::core::ctx::ctx().update_settings(json!({"theme": "dark"}));
    settle(win.upcast_ref(), 1500).await;
    rep.shot("generic-docview-tree-dark", &win, None).await;
    crate::core::ctx::ctx().update_settings(json!({"theme": before}));
    settle(win.upcast_ref(), 1000).await;
    let docs = view.docs();
    let ok = docs.len() == 5 && docs[1].get("coupon").is_none() && docs[0].get("_id") == Some(&json!({"$oid": "665f1c2ab7e4d2a1f0c3e9a1"})) && docs[0].get("vip") == Some(&json!(true));
    rep.check("generic-docview-docs", if ok { Ok(docs[0].to_string()) } else { Err(Value::Array(docs).to_string()) });
    // 文档的值面板：特殊类型只改文本、带「没有这个字段」
    view.set_mode("table");
    settle(win.upcast_ref(), 300).await;
    grid.open_value(1, 2);
    let title = "total · double";
    wait_until(3, move || window_titled(title).is_some()).await;
    match window_titled(title) {
        Some(w) => {
            settle(w.upcast_ref(), 400).await;
            rep.shot("generic-value-ext", &w, None).await;
            close_window(&w).await;
        }
        None => rep.check("generic-value-ext", Err("value panel not shown".into())),
    }
    win.close();
    drop(view);
}

/// 控制台执行前的确认（非 SQL 语言在任何环境都确认，原因来自核心分类器与查询语言登记的规则）。
async fn console_confirm(rep: &mut Report, env: &Env) {
    let conn = fake_conn(env, "缓存 Redis", "test");
    let title = tr("console.dangerTitle");
    // 先试核心的 Redis 分类器（FLUSHALL 必须确认）；分类器没有时用自测登记的语言规则
    for (lang, text) in [("redis", "FLUSHALL"), ("lemi-selftest", "DROP EVERYTHING")] {
        let result: Rc<RefCell<Option<bool>>> = Rc::new(RefCell::new(None));
        let r2 = result.clone();
        let c2 = conn.clone();
        let server = env.server.clone();
        let (l2, t2) = (lang.to_string(), text.to_string());
        glib::spawn_future_local(async move {
            let parent = crate::app::main_window();
            let out = crate::features::console::precheck(parent.as_ref(), &server, &c2, &l2, &t2).await;
            r2.replace(Some(matches!(out, crate::features::console::Precheck::Go)));
        });
        let tt = title.clone();
        let r3 = result.clone();
        wait_until(4, move || window_titled(&tt).is_some() || r3.borrow().is_some()).await;
        if let Some(w) = window_titled(&title) {
            settle(w.upcast_ref(), 300).await;
            rep.shot("generic-console-confirm", &w, None).await;
            close_window(&w).await;
            let r4 = result.clone();
            wait_until(2, move || r4.borrow().is_some()).await;
            rep.check("generic-console-confirm-cancel", if *result.borrow() == Some(false) { Ok(format!("{lang}: {text}")) } else { Err(format!("{:?}", result.borrow())) });
            return;
        }
    }
    rep.check("generic-console-confirm", Err("no confirm dialog".into()));
}

/// 对象树：分组默认展开、用户收起过的保持收起、PostgreSQL 的分区表与物化视图、键前缀文件夹的「37+」与「加载更多」。
async fn explorer(rep: &mut Report, env: &Env, server: &str) {
    let ex = crate::features::explorer::Explorer::for_selftest(server, &env.ws, &env.conn, &tree_nodes(), "cursor-2");
    // 视图分组是用户收起过的
    let remembered = ex.mark_collapsed_for_selftest(&env.conn.id, "shop/views", server);
    let win = gtk::Window::builder().title("Lemi · explorer").default_width(380).default_height(640).build();
    win.set_child(Some(&ex.root));
    win.present();
    settle(win.upcast_ref(), 500).await;
    for _ in 0..3 {
        ex.expand_kinds_for_selftest(&["database", "table"]);
        settle(win.upcast_ref(), 400).await;
    }
    rep.shot("generic-explorer", &win, None).await;
    let saved = crate::core::ctx::ctx().setting("ui.linux_tree.collapsed");
    let key = format!("{server}/{}/shop/views", env.conn.id);
    let ok = remembered && saved.as_array().map(|a| a.iter().any(|x| x.as_str() == Some(key.as_str()))).unwrap_or(false);
    rep.check("generic-explorer-collapsed", if ok { Ok(saved.to_string()) } else { Err(saved.to_string()) });
    // 收起再展开上级：默认展开的分组跟着展开（行被销毁时的通知不算用户收起），用户收起过的仍收起
    ex.row_expanded_for_selftest("shop", Some(false));
    settle(win.upcast_ref(), 300).await;
    ex.row_expanded_for_selftest("shop", Some(true));
    settle(win.upcast_ref(), 700).await;
    let coll = ex.row_expanded_for_selftest("shop/collections", None);
    let views = ex.row_expanded_for_selftest("shop/views", None);
    let saved2 = crate::core::ctx::ctx().setting("ui.linux_tree.collapsed");
    let polluted = saved2.as_array().map(|a| a.iter().any(|x| x.as_str().map(|s| s.ends_with("/shop/collections")).unwrap_or(false))).unwrap_or(false);
    rep.check(
        "generic-explorer-reexpand",
        if coll == Some(true) && views == Some(false) && !polluted { Ok("collections expanded, views collapsed".into()) } else { Err(format!("collections={coll:?} views={views:?} saved={saved2}")) },
    );
    // 名称过滤（这个样例连接是关系库：本地过滤，命中的祖先保留）
    let before = ex.visible_rows();
    ex.set_filter_for_selftest("daily");
    settle(win.upcast_ref(), 500).await;
    let after = ex.visible_rows();
    rep.check("generic-explorer-filter", if after > 0 && after < before { Ok(format!("{before} → {after} rows")) } else { Err(format!("{before} → {after} rows")) });
    ex.set_filter_for_selftest("");
    win.close();
    // 清掉自测写进客户端设置的收起记录
    crate::core::ctx::ctx().update_settings(json!({"ui": {"linux_tree": {"collapsed": []}}}));
}
