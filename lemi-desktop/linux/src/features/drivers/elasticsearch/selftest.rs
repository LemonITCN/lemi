//! 自测（ONLY=elasticsearch）：
//! - 默认只用写死的样例数据（samples/*.json，照 Elasticsearch 8.17 经 Lemi 接口读出的结构、模板、文档与预览）构造页面与对话框，不联网；
//! - 设置了环境变量 `LEMI_SELFTEST_ES=主机:端口`（无认证的测试集群）时，另外在本机服务器上建一个 ES 连接，经 Lemi 的接口
//!   建模板、数据流、索引、写文档，再把读回的结构、模板、文档、预览写到输出目录的 es-live/（样例就是这样取得的），
//!   核对乐观并发（同一份 old 提交两次，第二次应报已被修改），并截一张真库的结构页。

use std::cell::{Cell, RefCell};
use std::future::Future;
use std::path::Path;
use std::pin::Pin;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::doc_editor::{self, DocTarget, Mode, Preset};
use super::{create_index, devtools, docdiff, plan, structure, template, DRIVER};
use crate::app::selftest::{err_text, settle, wait_until, window_titled, Env, Report};
use crate::core::api;
use crate::core::model::Conn;
use crate::core::tr;
use crate::features::drivers::{self, StructureCtx};
use crate::trf;

const INDEX: &str = include_str!("samples/index.json");
const ALIAS: &str = include_str!("samples/alias.json");
const DATASTREAM: &str = include_str!("samples/datastream.json");
const TEMPLATE: &str = include_str!("samples/template.json");
const DOC: &str = include_str!("samples/doc.json");
const PLAN: &str = include_str!("samples/plan.json");
const PLAN_FIELDS: &str = include_str!("samples/plan_add_fields.json");
const DOC_PREVIEW: &str = include_str!("samples/doc_preview.json");
const COMPLETION: &str = include_str!("samples/completion.json");

type LocalFuture = Pin<Box<dyn Future<Output = ()>>>;

fn sample(text: &str) -> Value {
    serde_json::from_str(text).unwrap_or(Value::Null)
}

fn sample_conn(env: &Env) -> Conn {
    Conn {
        id: "selftest-es".into(),
        workspace_id: env.ws.clone(),
        name: "es-demo".into(),
        driver: DRIVER.into(),
        env: "test".into(),
        access: "manage".into(),
        ..Default::default()
    }
}

fn sample_ctx(env: &Env, conn: &Conn, table: &str, section: &str, dirty: Rc<Cell<bool>>) -> Rc<StructureCtx> {
    Rc::new(StructureCtx {
        server: env.server.clone(),
        conn: conn.clone(),
        catalog: String::new(),
        db: "_".into(),
        table: table.into(),
        section: RefCell::new(section.into()),
        on_section: RefCell::new(None),
        set_dirty: Rc::new(move |d| dirty.set(d)),
        changed: Rc::new(|| {}),
    })
}

/// 放页面的窗口（大小接近主窗口里标签的工作区）。
fn page_window(title: &str, child: &gtk::Widget) -> gtk::Window {
    let win = gtk::Window::builder().title(title).default_width(1060).default_height(680).build();
    win.set_child(Some(child));
    win.present();
    win
}

/// 打开一个对话框（异步跑起来），等窗口出现后截图并关掉。
async fn dialog_shot(rep: &mut Report, env: &Env, name: &str, title: &str, fut: LocalFuture) {
    glib::spawn_future_local(fut);
    let t = title.to_string();
    wait_until(8, move || window_titled(&t).is_some()).await;
    match window_titled(title) {
        Some(win) => {
            settle(win.upcast_ref(), 900).await;
            rep.shot(name, &win, None).await;
            win.close();
            settle(env.main.window.upcast_ref(), 100).await;
        }
        None => rep.shot(name, &env.main.window, Some(format!("dialog {title:?} did not open"))).await,
    }
}

pub async fn run(rep: &mut Report, env: &Env) {
    checks(rep);
    let index = sample(INDEX);
    if index.get("kind").is_some() {
        structure_shots(rep, env, &index).await;
        dialog_shots(rep, env, &index).await;
        dark_shots(rep, env, &index).await;
    } else {
        rep.check("elasticsearch-samples", Err("samples/index.json is empty".into()));
    }
    match std::env::var("LEMI_SELFTEST_ES") {
        Ok(addr) if !addr.trim().is_empty() => live(rep, env, addr.trim()).await,
        _ => rep.skip("elasticsearch-live", "LEMI_SELFTEST_ES not set"),
    }
}

/// 登记与语言约定（不截图）。
fn checks(rep: &mut Report) {
    let ok = match (drivers::get(DRIVER), drivers::language("es")) {
        (Some(d), Some(l)) => d.structure.is_some() && d.menu.is_some() && d.row_menu.is_some() && d.action_fields.is_some() && d.actions.contains_key("new_index") && l.browse_template.is_some() && l.danger.is_some() && l.doc_view == "table",
        _ => false,
    };
    rep.check("elasticsearch-register", if ok { Ok("structure, menu, actions.new_index, row_menu, action_fields; es: table, browse, danger".into()) } else { Err("elasticsearch driver ui or es language not registered".into()) });
    let d = devtools::danger_text("DELETE books");
    let b = devtools::browse_request("books", "status:published");
    let ok = !d.is_empty() && devtools::danger_text("GET books/_search").is_empty() && b.starts_with("GET books/_search\n{") && b.contains("query_string");
    rep.check("elasticsearch-language", if ok { Ok(d) } else { Err(format!("danger={d:?} browse={b:?}")) });
}

/// 结构页：概览、映射、设置（改了两项）、别名、别名概览、数据流概览、模板定义、追加字段。
async fn structure_shots(rep: &mut Report, env: &Env, index: &Value) {
    let conn = sample_conn(env);
    let table = api::s(index, "name").to_string();
    let (alias, ds, tpl) = (sample(ALIAS), sample(DATASTREAM), sample(TEMPLATE));
    let shots: Vec<(&str, String, &str, Value)> = vec![
        ("elasticsearch-structure-overview", table.clone(), "overview", index.clone()),
        ("elasticsearch-structure-mapping", table.clone(), "mapping", index.clone()),
        ("elasticsearch-structure-settings", table.clone(), "settings", index.clone()),
        ("elasticsearch-structure-aliases", table.clone(), "aliases", index.clone()),
        ("elasticsearch-structure-alias", api::s(&alias, "name").to_string(), "overview", alias.clone()),
        ("elasticsearch-structure-datastream", api::s(&ds, "name").to_string(), "overview", ds.clone()),
        ("elasticsearch-structure-templates", api::s(&tpl, "name").to_string(), "", tpl.clone()),
        ("elasticsearch-structure-add-fields", table.clone(), "mapping", index.clone()),
    ];
    for (name, t, section, info) in shots {
        let dirty = Rc::new(Cell::new(false));
        let ctx = sample_ctx(env, &conn, &t, section, dirty.clone());
        let (w, page) = structure::build_page(ctx.clone(), Some(info));
        let win = page_window(&t, &w);
        settle(win.upcast_ref(), 700).await;
        match name {
            "elasticsearch-structure-settings" => {
                page.selftest_edit_settings(&[("index.number_of_replicas", "1"), ("index.refresh_interval", "30s")]);
                settle(win.upcast_ref(), 300).await;
                rep.check("elasticsearch-settings-dirty", if dirty.get() { Ok("set_dirty(true)".into()) } else { Err("edits did not mark the tab dirty".into()) });
            }
            "elasticsearch-structure-add-fields" => {
                page.selftest_add_fields(&[("isbn13", "keyword", ""), ("author.birth", "date", "{\"format\": \"yyyy-MM-dd\"}"), ("reviews.helpful", "integer", "")]);
                settle(win.upcast_ref(), 300).await;
            }
            _ => {}
        }
        rep.shot(name, &win, None).await;
        if name == "elasticsearch-structure-mapping" {
            section_checks(rep, &ctx, &win).await;
        }
        win.destroy();
    }
}

/// 分区写回宿主、宿主切分区（标签已开着时又从对象树打开「设置」）。
async fn section_checks(rep: &mut Report, ctx: &Rc<StructureCtx>, win: &gtk::Window) {
    let s = ctx.section.borrow().clone();
    rep.check("elasticsearch-section-writeback", if s == "mapping" { Ok(s) } else { Err(format!("section={s}")) });
    let f = ctx.on_section.borrow().clone();
    if let Some(f) = f {
        f("settings");
    }
    settle(win.upcast_ref(), 200).await;
    let s = ctx.section.borrow().clone();
    rep.check("elasticsearch-on-section", if s == "settings" { Ok(s) } else { Err(format!("section={s}")) });
}

/// 对话框：新建索引、新建索引模板、文档编辑器（改了价格与库存、已预览出部分更新）、预览请求。
async fn dialog_shots(rep: &mut Report, env: &Env, index: &Value) {
    let conn = sample_conn(env);
    let table = api::s(index, "name").to_string();
    let server = env.server.clone();

    let mut known: Vec<String> = sample(COMPLETION).get("tables").and_then(Value::as_object).map(|m| m.keys().cloned().collect()).unwrap_or_default();
    known.sort();
    let (s, c) = (server.clone(), conn.clone());
    dialog_shot(rep, env, "elasticsearch-create-index", &tr("es.create.title"), Box::pin(async move {
        create_index::open(&s, &c, Some(known)).await;
    }))
    .await;

    let (s, c) = (server.clone(), conn.clone());
    dialog_shot(rep, env, "elasticsearch-template", &tr("es.template.newTitle"), Box::pin(async move {
        template::open(&s, &c, "index_template", "", "", None).await;
    }))
    .await;

    let preset = doc_preset();
    let mut key = Map::new();
    key.insert("_id".into(), json!("b-1001"));
    key.insert("_index".into(), json!(table));
    let t = DocTarget { server: server.clone(), conn: conn.clone(), db: "_".into(), table: table.clone(), catalog: String::new(), key, full_document: None };
    dialog_shot(rep, env, "elasticsearch-doc-editor", &trf!("es.doc.title", id = "b-1001"), Box::pin(async move {
        doc_editor::open(t, Mode::Edit, Some(preset)).await;
    }))
    .await;

    let title = format!("{} · {table}", tr("es.st.settings"));
    let mut req = plan::PlanReq::new(&server, &conn, &title, "/designer", json!({"db": "_", "table": table, "spec": {"settings": {"index.number_of_replicas": "1", "index.refresh_interval": "30s"}}}));
    req.preloaded = Some(sample(PLAN));
    dialog_shot(rep, env, "elasticsearch-plan", &title, Box::pin(async move {
        plan::open(req).await;
    }))
    .await;

    // 带警告的预览（追加字段）
    let title = format!("{} · {table}", tr("es.st.addFields"));
    let mut req = plan::PlanReq::new(&server, &conn, &title, "/designer", json!({"db": "_", "table": table, "spec": {"add_fields": {"properties": {"isbn13": {"type": "keyword"}}}}}));
    req.preloaded = Some(sample(PLAN_FIELDS));
    dialog_shot(rep, env, "elasticsearch-plan-fields", &title, Box::pin(async move {
        plan::open(req).await;
    }))
    .await;
}

/// 深色主题下的设置页与文档编辑器（颜色全部取颜色表；截完恢复原来的外观设置）。
async fn dark_shots(rep: &mut Report, env: &Env, index: &Value) {
    let c = crate::core::ctx::ctx();
    let before = c.setting_str("theme", "system");
    c.update_settings(json!({"theme": "dark"}));
    settle(env.main.window.upcast_ref(), 1500).await;
    let conn = sample_conn(env);
    let table = api::s(index, "name").to_string();
    let ctx = sample_ctx(env, &conn, &table, "settings", Rc::new(Cell::new(false)));
    let (w, page) = structure::build_page(ctx, Some(index.clone()));
    let win = page_window(&table, &w);
    settle(win.upcast_ref(), 700).await;
    page.selftest_edit_settings(&[("index.number_of_replicas", "1")]);
    settle(win.upcast_ref(), 300).await;
    rep.shot("elasticsearch-dark-settings", &win, None).await;
    win.destroy();
    let preset = doc_preset();
    let mut key = Map::new();
    key.insert("_id".into(), json!("b-1001"));
    key.insert("_index".into(), json!(table));
    let t = DocTarget { server: env.server.clone(), conn, db: "_".into(), table, catalog: String::new(), key, full_document: None };
    dialog_shot(rep, env, "elasticsearch-dark-doc-editor", &trf!("es.doc.title", id = "b-1001"), Box::pin(async move {
        doc_editor::open(t, Mode::Edit, Some(preset)).await;
    }))
    .await;
    c.update_settings(json!({ "theme": before }));
    settle(env.main.window.upcast_ref(), 1500).await;
}

/// 文档编辑器的预置：样例文档，改了价格与库存，预览出的请求取自真库的 dry_run。
fn doc_preset() -> Preset {
    let src = sample(DOC).as_object().cloned().unwrap_or_default();
    let mut next = src.clone();
    next.insert("price".into(), json!(79.0));
    next.insert("stock".into(), json!(40));
    let text = serde_json::to_string_pretty(&Value::Object(next)).unwrap_or_default();
    let statements = api::arr(&sample(DOC_PREVIEW), "statements").iter().filter_map(|s| s.as_str().map(String::from)).collect();
    Preset { source: src, text: Some(text), statements }
}

// ================= 连真库 =================

/// 测试集群里要建的对象（Dev Tools 写法，经控制台会话执行）：组件模板、索引模板、数据流（写四篇、滚动三次）。
/// 不用 logs 这个名字：ES 8 自带受管的 logs 模板（logs-*-*），同名的会被它的模板注册器改回去。
const LIVE_SETUP: &str = r#"PUT _component_template/applogs-mappings
{"template": {"mappings": {"properties": {"host": {"properties": {"name": {"type": "keyword"}, "ip": {"type": "ip"}}}, "service": {"type": "keyword"}}}}, "_meta": {"description": "日志的主机与服务字段"}}

PUT _index_template/applogs
{"index_patterns": ["applogs-*"], "priority": 200, "composed_of": ["applogs-mappings"], "data_stream": {}, "_meta": {"description": "应用日志", "owner": "platform"},
 "template": {"settings": {"index.number_of_shards": 1, "index.number_of_replicas": 0, "index.refresh_interval": "5s"},
  "mappings": {"properties": {"@timestamp": {"type": "date"}, "message": {"type": "match_only_text"}, "level": {"type": "keyword"}, "duration_ms": {"type": "long"}}}}}

POST applogs-web/_doc
{"@timestamp": "2026-11-01T08:00:00Z", "message": "service started", "level": "info", "service": "api", "host": {"name": "web-1", "ip": "10.0.0.11"}, "duration_ms": 12}

POST applogs-web/_rollover

POST applogs-web/_doc
{"@timestamp": "2026-11-08T09:30:00Z", "message": "upstream timeout", "level": "warn", "service": "api", "host": {"name": "web-2", "ip": "10.0.0.12"}, "duration_ms": 30012}

POST applogs-web/_rollover

POST applogs-web/_doc
{"@timestamp": "2026-11-15T10:12:00Z", "message": "cache warmed", "level": "info", "service": "worker", "host": {"name": "job-1", "ip": "10.0.1.21"}, "duration_ms": 845}

POST applogs-web/_rollover

POST applogs-web/_doc
{"@timestamp": "2026-11-22T22:45:00Z", "message": "payment callback retried", "level": "error", "service": "pay", "host": {"name": "web-1", "ip": "10.0.0.11"}, "duration_ms": 1503}

POST applogs-web/_refresh
"#;

const LIVE_CLEANUP: &str = "DELETE _data_stream/applogs-web\n\nDELETE books\n\nDELETE books-archive-2025\n\nDELETE _index_template/applogs\n\nDELETE _component_template/applogs-mappings";

/// 设计器建的两个索引（与新建索引对话框发的 spec 一样）。
const LIVE_INDICES: &str = r#"[
 {"kind": "index", "name": "books",
  "mappings": {"dynamic": "strict", "properties": {
    "title": {"type": "text", "analyzer": "standard", "fields": {"keyword": {"type": "keyword", "ignore_above": 256}}},
    "isbn": {"type": "keyword"},
    "price": {"type": "scaled_float", "scaling_factor": 100},
    "published": {"type": "date", "format": "yyyy-MM-dd"},
    "status": {"type": "keyword"},
    "tags": {"type": "keyword"},
    "stock": {"type": "integer"},
    "author": {"properties": {"name": {"type": "text", "fields": {"raw": {"type": "keyword"}}}, "country": {"type": "keyword"}}},
    "reviews": {"type": "nested", "properties": {"user": {"type": "keyword"}, "rating": {"type": "byte"}, "body": {"type": "text", "index_options": "offsets"}}}}},
  "settings": {"index.number_of_shards": 1, "index.number_of_replicas": 0, "index.max_result_window": 20000, "index.refresh_interval": "1s",
    "index.mapping.total_fields.limit": 2000, "analysis": {"analyzer": {"title_std": {"type": "standard", "stopwords": "_english_"}}}},
  "aliases": {"books-read": {"filter": {"term": {"status": "published"}}}, "books-write": {"is_write_index": true}}},
 {"kind": "index", "name": "books-archive-2025",
  "mappings": {"properties": {"title": {"type": "text"}, "isbn": {"type": "keyword"}, "price": {"type": "scaled_float", "scaling_factor": 100}}},
  "settings": {"index.number_of_shards": 1, "index.number_of_replicas": 0},
  "aliases": {"books-read": {"index_routing": "r1", "search_routing": "r1"}}}
]"#;

/// 经 /data/apply 的 insert 写入的文档（同「复制为新文档」）。
const LIVE_DOCS: &str = r#"[
 {"_id": "b-1001", "title": "深入理解 Elasticsearch", "isbn": "978-7-111-62000-1", "price": 89.5, "published": "2025-06-01", "status": "published",
  "tags": ["search", "database"], "stock": 42, "author": {"name": "张三", "country": "CN"},
  "reviews": [{"user": "li", "rating": 5, "body": "讲得很清楚"}, {"user": "wang", "rating": 4, "body": "例子多"}]},
 {"_id": "b-1002", "title": "Relevant Search", "isbn": "978-1-61729-277-0", "price": 59.99, "published": "2016-06-01", "status": "published",
  "tags": ["search", "ranking"], "stock": 7, "author": {"name": "Doug Turnbull", "country": "US"}, "reviews": []},
 {"_id": "b-1003", "title": "数据密集型应用系统设计", "isbn": "978-7-5198-2003-7", "price": 128.0, "published": "2018-09-01", "status": "draft",
  "tags": ["database", "distributed"], "stock": 0, "author": {"name": "Martin Kleppmann", "country": "GB"}, "reviews": [{"user": "zhao", "rating": 5, "body": "必读"}]}
]"#;

/// 在一个控制台会话里执行一段 Dev Tools 请求；任何一条出错时返回错误（`ignore_errors` 时不管）。
async fn exec(server: &str, conn: &Conn, text: &str, ignore_errors: bool) -> Result<Value, String> {
    let s = api::post(server, &format!("/connections/{}/sessions", api::enc(&conn.id)), json!({"db": "_"})).await.map_err(err_text)?;
    let sid = api::s(&s, "id").to_string();
    let r = api::post(server, &format!("/sessions/{}/execute", api::enc(&sid)), json!({"text": text, "max_rows": 100})).await;
    let _ = api::del(server, &format!("/sessions/{}", api::enc(&sid))).await;
    let v = r.map_err(err_text)?;
    if !ignore_errors {
        if let Some(res) = api::arr(&v, "results").iter().find(|r| !api::s(r, "error").is_empty()) {
            return Err(format!("{}: {}", api::s(res, "statement").lines().next().unwrap_or(""), api::s(res, "error")));
        }
    }
    Ok(v)
}

/// POST 一个接口；返回里 failed_at ≥ 0 也算错。
async fn post_ok(server: &str, path: &str, body: Value) -> Result<Value, String> {
    let v = api::post(server, path, body).await.map_err(err_text)?;
    if v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1) >= 0 {
        return Err(api::s(&v, "error").to_string());
    }
    Ok(v)
}

/// 在示例工作空间里建 ES 连接。
async fn live_conn(env: &Env, addr: &str) -> Result<Conn, String> {
    let body = json!({"name": "Elasticsearch 8", "driver": DRIVER, "params": {"hosts": format!("http://{addr}"), "auth": "none"}});
    let v = api::post(&env.server, &format!("/workspaces/{}/connections", api::enc(&env.ws)), body).await.map_err(err_text)?;
    let c: Conn = serde_json::from_value(v.get("connection").cloned().unwrap_or(v)).map_err(|e| e.to_string())?;
    if c.id.is_empty() {
        return Err("connection has no id".into());
    }
    crate::core::ctx::ctx().invalidate_conns(&env.server);
    let _ = crate::core::ctx::ctx().load_conns(&env.server, &env.ws).await;
    Ok(c)
}

/// 建测试数据：模板与数据流（控制台），两个索引（设计器），三篇文档（/data/apply insert）。
async fn live_setup(server: &str, conn: &Conn) -> Result<String, String> {
    let _ = exec(server, conn, LIVE_CLEANUP, true).await;
    exec(server, conn, LIVE_SETUP, false).await?;
    let designer = format!("/connections/{}/designer", api::enc(&conn.id));
    let specs = sample(LIVE_INDICES).as_array().cloned().unwrap_or_default();
    for spec in specs {
        let name = api::s(&spec, "name").to_string();
        post_ok(server, &designer, json!({"db": "_", "table": "", "spec": spec, "execute": true})).await.map_err(|e| format!("create {name}: {e}"))?;
    }
    let changes: Vec<Value> = sample(LIVE_DOCS)
        .as_array()
        .into_iter()
        .flatten()
        .filter_map(Value::as_object)
        .map(|d| {
            let mut src = d.clone();
            let id = src.remove("_id").and_then(|v| v.as_str().map(String::from)).unwrap_or_default();
            json!({"op": "insert", "values": docdiff::insert_values(&src, "books", &id, "")})
        })
        .collect();
    post_ok(server, &format!("/connections/{}/data/apply", api::enc(&conn.id)), json!({"db": "_", "table": "books", "changes": changes})).await.map_err(|e| format!("insert: {e}"))?;
    Ok("templates, data stream, 2 indices, 3 documents".into())
}

fn save(dir: &Path, name: &str, v: &Value) {
    let _ = std::fs::write(dir.join(format!("{name}.json")), serde_json::to_vec_pretty(v).unwrap_or_default());
}

/// 读回结构、模板、文档、补全快照与两个预览，写到 es-live/。返回读到的项。
async fn live_capture(server: &str, conn: &Conn, dir: &Path) -> Vec<String> {
    let mut got = Vec::new();
    let base = format!("/connections/{}/databases/_", api::enc(&conn.id));
    for (name, obj) in [("index", "books"), ("alias", "books-read"), ("datastream", "applogs-web"), ("template", "_index_template/applogs")] {
        if let Ok(v) = api::get(server, &format!("{base}/tables/{}", api::enc(obj))).await {
            save(dir, name, &v);
            got.push(name.to_string());
        }
    }
    if let Ok(v) = api::get(server, &format!("{base}/completion")).await {
        save(dir, "completion", &v);
        got.push("completion".into());
    }
    let cell = api::post(server, &format!("/connections/{}/data/cell", api::enc(&conn.id)), json!({"db": "_", "table": "books", "column": "_source", "key": {"_id": "b-1001", "_index": "books"}})).await;
    if let Some(src) = cell.ok().and_then(|v| v.get("value").and_then(|x| x.get("$json")).cloned()) {
        save(dir, "doc", &src);
        got.push("doc".into());
    }
    let designer = format!("/connections/{}/designer", api::enc(&conn.id));
    if let Ok(v) = post_ok(server, &designer, json!({"db": "_", "table": "books", "spec": {"settings": {"index.number_of_replicas": "1", "index.refresh_interval": "30s"}}, "execute": false})).await {
        save(dir, "plan", &v);
        got.push("plan".into());
    }
    if let Ok(v) = post_ok(server, &designer, json!({"db": "_", "table": "books", "spec": {"add_fields": {"properties": {"isbn13": {"type": "keyword"}}}}, "execute": false})).await {
        save(dir, "plan_add_fields", &v);
    }
    got
}

/// 整篇文档编辑的部分更新：预览（dry_run，存成 doc_preview），真提交一次，再用同一份 old 提交：第二次应报已被修改。
async fn live_occ(rep: &mut Report, server: &str, conn: &Conn, dir: &Path) {
    let src = sample(&std::fs::read_to_string(dir.join("doc.json")).unwrap_or_default()).as_object().cloned().unwrap_or_default();
    let mut next = src.clone();
    next.insert("price".into(), json!(79.0));
    next.insert("stock".into(), json!(40));
    let Some((set, old)) = docdiff::doc_changes(&src, &next) else {
        rep.check("elasticsearch-live-occ", Err("no document".into()));
        return;
    };
    let ch = json!({"op": "update", "key": {"_id": "b-1001", "_index": "books"}, "set": set, "old": old});
    let url = format!("/connections/{}/data/apply", api::enc(&conn.id));
    match api::post(server, &url, json!({"db": "_", "table": "books", "changes": [ch], "dry_run": true})).await {
        Ok(v) => save(dir, "doc_preview", &v),
        Err(e) => rep.check("elasticsearch-live-doc-preview", Err(err_text(e))),
    }
    let first = post_ok(server, &url, json!({"db": "_", "table": "books", "changes": [ch]})).await;
    let second = api::post(server, &url, json!({"db": "_", "table": "books", "changes": [ch]})).await.map_err(err_text);
    let r = match (first, second) {
        (Ok(_), Ok(b)) if b.get("failed_at").and_then(Value::as_i64) == Some(0) => Ok(api::s(&b, "error").to_string()),
        (a, b) => Err(format!("first={a:?} second={b:?}")),
    };
    rep.check("elasticsearch-live-occ", r);
}

async fn live(rep: &mut Report, env: &Env, addr: &str) {
    let conn = match live_conn(env, addr).await {
        Ok(c) => c,
        Err(e) => {
            rep.check("elasticsearch-live-conn", Err(e));
            return;
        }
    };
    rep.check("elasticsearch-live-conn", Ok(conn.id.clone()));
    let setup = live_setup(&env.server, &conn).await;
    let ok = setup.is_ok();
    rep.check("elasticsearch-live-setup", setup);
    if !ok {
        return;
    }
    let dir = rep.out.join("es-live");
    let _ = std::fs::create_dir_all(&dir);
    let got = live_capture(&env.server, &conn, &dir).await;
    rep.check("elasticsearch-live-capture", if got.len() >= 7 { Ok(got.join(", ")) } else { Err(format!("only {}", got.join(", "))) });
    live_occ(rep, &env.server, &conn, &dir).await;

    // 真库的结构页（经接口读取）
    let ctx = sample_ctx(env, &conn, "books", "mapping", Rc::new(Cell::new(false)));
    let (w, page) = structure::build_page(ctx, None);
    let win = page_window("books", &w);
    let p2 = page.clone();
    wait_until(10, move || p2.settled()).await;
    settle(win.upcast_ref(), 800).await;
    rep.shot("elasticsearch-live-structure", &win, None).await;
    win.destroy();
}
