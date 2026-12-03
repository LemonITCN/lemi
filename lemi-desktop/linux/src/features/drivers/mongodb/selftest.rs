//! MongoDB 的自测（ONLY=mongodb）。
//!
//! 默认只跑写死数据的部分（不联网）：样例在 samples/ 里，是照真实 MongoDB 7 经 Lemi 接口读出的原文
//! （CollectionInfo、/data/cell 的整篇文档、设计器与 /actions 的预览、/data/apply 的预览），直接构造页面与对话框截图；
//! 另有不截图的检查（保序 JSON、执行前确认、浏览语句、动作字段、菜单）。
//!
//! 设置了 `LEMI_SELFTEST_MONGO=主机:端口`（不认证的测试库，例如 host.docker.internal:27117）时再连真实的库：建连接，
//! 取结构与整篇文档（原文另存为 live-*.json，样例就是这样来的）、整篇替换与冲突、设计器预览与执行、键顺序保不住时不发送。
//! 测试库里要先有 shop 库的 orders、audit_log、sessions（种子脚本见报告）。

use std::any::Any;
use std::cell::RefCell;
use std::collections::HashMap;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::create::{self, CreateDialog};
use super::doc_editor::{self, DocEditor, Mode};
use super::ojson::{self, JNode};
use super::structure::{IxFields, StructurePage};
use super::{action_fields, browse_template, coll_ref, danger, net, node_menu, row_menu};
use crate::app::selftest::{err_text, settle, wait_until, window_titled, Env, Report};
use crate::app::workbench::TabPage;
use crate::core::model::Conn;
use crate::core::{api, tr};
use crate::features::drivers::{ActionField, NodeCtx, RowCtx, StructureCtx};

const ORDERS: &str = include_str!("samples/collection_orders.json");
const AUDIT_LOG: &str = include_str!("samples/collection_audit_log.json");
const SESSIONS: &str = include_str!("samples/collection_sessions.json");
const DOCUMENT: &str = include_str!("samples/document_order.json");
const PLAN_NEW_INDEX: &str = include_str!("samples/plan_new_index.json");
const APPLY_INSERT: &str = include_str!("samples/apply_insert.json");
const PLAN_CREATE_COLLECTION: &str = include_str!("samples/plan_create_collection.json");
const PLAN_CREATE_DATABASE: &str = include_str!("samples/plan_create_database.json");

/// 样例文档的 _id（种子数据里固定的那一篇）。
const DOC_ID: &str = "65a1b2c3d4e5f60718293a4b";

pub async fn run(rep: &mut Report, env: &Env) {
    checks(rep);
    structure_pages(rep, env).await;
    doc_pages(rep, env).await;
    create_pages(rep, env).await;
    live(rep, env).await;
}

// ---------- 不截图的检查 ----------

fn check_eq(rep: &mut Report, name: &str, got: &str, want: &str) {
    rep.check(name, if got == want { Ok(got.chars().take(120).collect()) } else { Err(format!("got {got:?}, want {want:?}")) });
}

fn checks(rep: &mut Report) {
    // 保序 JSON：字段顺序（含像整数的字段名）与数字原文不变；不合法时给出行列
    // 字符串里的 \u 转义也原样保留（转义写在普通字符串里，再替换进去）
    let esc = "\\u4e2d";
    let src = r#"{"b": 1, "2023": {"$numberLong": "9007199254740993"}, "a": [1.50, -0, 1e3], "s": "ESC\"", "n": null}"#.replace("ESC", esc);
    match ojson::parse(&src) {
        Ok(n) => {
            let want = r#"{"b":1,"2023":{"$numberLong":"9007199254740993"},"a":[1.50,-0,1e3],"s":"ESC\"","n":null}"#.replace("ESC", esc);
            check_eq(rep, "mongodb.ojson.compact", &n.compact(), &want);
            check_eq(
                rep,
                "mongodb.ojson.pretty",
                &n.print("  "),
                "{\n  \"b\": 1,\n  \"2023\": {\n    \"$numberLong\": \"9007199254740993\"\n  },\n  \"a\": [1.50, -0, 1e3],\n  \"s\": \"\\u4e2d\\\"\",\n  \"n\": null\n}",
            );
        }
        Err(e) => rep.check("mongodb.ojson.compact", Err(e.text())),
    }
    let errs = [("{\n  \"a\": 1,\n  b: 2\n}", Some((3, 3))), ("{\"a\": 1} x", None), ("{\"a\": 01}", None), ("{\"a\": ObjectId(\"x\")}", None), ("{\"a\": \"\n\"}", None)];
    let mut bad = Vec::new();
    for (text, at) in errs {
        match ojson::parse(text) {
            Ok(_) => bad.push(format!("accepted {text:?}")),
            Err(e) => {
                if let Some((l, c)) = at {
                    if (e.line, e.col) != (l, c) {
                        bad.push(format!("{text:?} at {}:{}", e.line, e.col));
                    }
                }
            }
        }
    }
    rep.check("mongodb.ojson.errors", if bad.is_empty() { Ok(format!("{} cases", errs.len())) } else { Err(bad.join("; ")) });

    // 执行前要确认的语句（同网页版 mongodb.test.ts）
    let cases = [
        ("db.dropDatabase()", "dropDatabase"),
        ("db.getSiblingDB(\"x\").dropDatabase()", "dropDatabase"),
        ("db.users.drop()", "drop"),
        ("db.getCollection(\"a b\").drop()", "drop"),
        ("db.users.dropIndex(\"age_1\")", "dropIndex"),
        ("db.users.dropIndexes()", "dropIndex"),
        ("db.users.deleteMany({})", "deleteAll"),
        ("db.users.deleteMany()", "deleteAll"),
        ("db.users.remove({ })", "deleteAll"),
        ("db.users.updateMany({}, { $set: { a: 1 } })", "updateAll"),
        ("db.dropUser(\"u\")", "dropUser"),
        ("db.dropAllRoles()", "dropRole"),
        ("db.killOp(123)", "killOp"),
        ("rs.stepDown(60)", "stepDown"),
        ("db.fsyncLock()", "fsyncLock"),
        ("db.a.renameCollection(\"b\", true)", "renameDrop"),
        ("db.runCommand({ dropDatabase: 1 })", "dropDatabase"),
        ("db.adminCommand({ \"replSetStepDown\": 60 })", "stepDown"),
        ("db.runCommand({ drop: \"users\" })", "drop"),
        ("db.users.find({ drop: 1 })", ""),
        ("db.users.deleteMany({ age: { $lt: 18 } })", ""),
        ("db.users.updateMany({ a: 1 }, { $set: { b: 2 } })", ""),
        ("db.users.insertOne({ s: \"db.dropDatabase()\" })", ""),
        ("db.users.find() // db.users.drop()", ""),
        ("db.a.renameCollection(\"b\")", ""),
        ("db.runCommand({ ping: 1 })", ""),
        ("db.users.aggregate([{ $match: {} }])", ""),
        ("show dbs", ""),
        ("db.a.find({n: /a;b\\/c/i, d: 10 / 2})", ""),
    ];
    let wrong: Vec<String> = cases.iter().filter(|(s, w)| danger::danger_of(s) != *w).map(|(s, w)| format!("{s} → {:?} (want {w:?})", danger::danger_of(s))).collect();
    rep.check("mongodb.danger", if wrong.is_empty() { Ok(format!("{} statements", cases.len())) } else { Err(wrong.join("; ")) });
    let reason = crate::features::drivers::language("mongo").and_then(|l| l.danger).map(|f| f("db.dropDatabase()")).unwrap_or_default();
    check_eq(rep, "mongodb.language.danger", &reason, &tr("mongodb.danger.dropDatabase"));

    // 浏览语句与集合写法
    let got = [browse_template("users", "{ age: { $gt: 18 } }"), browse_template("order items", ""), coll_ref("stats"), coll_ref("$x")].join(" | ");
    check_eq(rep, "mongodb.browse", &got, "db.users.find({ age: { $gt: 18 } }) | db.getCollection(\"order items\").find({}) | db.getCollection(\"stats\") | db.$x");
    let lang = crate::features::drivers::language("mongo");
    rep.check(
        "mongodb.language",
        match lang {
            Some(l) if l.doc_view == "json" && l.browse_template.is_some() => Ok("doc_view json".into()),
            _ => Err("language mongo not registered".into()),
        },
    );

    // 管理动作字段：新建库要第一个集合；新建索引的键按原文传（复合索引的键顺序不丢）
    let node = json!({"key": "k", "path": ["app"], "kind": "database", "name": "app", "ref": {"db": "app"}});
    let r = (|| -> Result<String, String> {
        let db = action_fields("create_database", &node).ok_or("create_database")?;
        let keys: Vec<&str> = db.iter().map(|f| f.key.as_str()).collect();
        if keys != ["name", "collection"] {
            return Err(format!("create_database fields {keys:?}"));
        }
        let ix = action_fields("new_index", &node).ok_or("new_index")?;
        let mut vals = HashMap::new();
        vals.insert("body".to_string(), r#"{"b": 1, "a": -1}"#.to_string());
        vals.insert("name".to_string(), String::new());
        let p = ActionField::params(&ix, &vals)?;
        if p != json!({"body": r#"{"b": 1, "a": -1}"#}) {
            return Err(format!("new_index params {p}"));
        }
        vals.insert("body".to_string(), "{bad".to_string());
        if ActionField::params(&ix, &vals) != Err("body".to_string()) {
            return Err("bad JSON accepted".into());
        }
        if action_fields("drop", &node).is_some() {
            return Err("drop should use the generic fields".into());
        }
        Ok("create_database, new_collection, new_index".into())
    })();
    rep.check("mongodb.actionFields", r);

    // 菜单
    let conn = sample_conn("manage");
    let row = |table: &str, id: Value, editable: bool| RowCtx {
        server: "local".into(),
        conn: conn.clone(),
        catalog: String::new(),
        db: "app".into(),
        table: table.into(),
        row: json!({"_id": id, "name": "a"}).as_object().cloned().unwrap_or_default(),
        key_cols: vec!["_id".into()],
        editable,
        full_document: Rc::new(|| Box::pin(async { None })),
        reload: Rc::new(|| {}),
    };
    let oid = json!({"$ext": "ObjectId", "v": "000000000000000000000001"});
    let labels = |v: Vec<crate::features::drivers::MenuItem>| v.into_iter().map(|m| m.label).collect::<Vec<_>>().join(",");
    let got = [
        labels(row_menu(&row("users", oid.clone(), true))),
        labels(row_menu(&row("users", oid.clone(), false))),
        labels(row_menu(&row("", oid.clone(), true))),
        labels(row_menu(&row("users", json!({"$none": true}), true))),
    ]
    .join(" | ");
    let (e, c, v) = (tr("mongodb.doc.edit"), tr("mongodb.doc.copy"), tr("mongodb.doc.view"));
    check_eq(rep, "mongodb.rowMenu", &got, &format!("{e},{c} | {v} | {v} | {v}"));
    let coll = json!({"key": "k", "path": ["app", "collections", "users"], "kind": "collection", "name": "users", "ref": {"db": "app", "table": "users"}});
    let nctx = |node: Value, can_write: bool| NodeCtx { server: "local".into(), conn: conn.clone(), node, can_write, can_manage: true, refresh: Rc::new(|| {}) };
    let view = json!({"kind": "view", "name": "v", "ref": {"db": "app", "table": "v"}});
    let got = [labels(node_menu(&nctx(coll.clone(), true))), labels(node_menu(&nctx(coll, false))), labels(node_menu(&nctx(view, true)))].join(" | ");
    check_eq(rep, "mongodb.nodeMenu", &got, &format!("{} |  | ", tr("mongodb.doc.insert")));

    // 登记
    let ui = crate::features::drivers::get(super::DRIVER);
    rep.check(
        "mongodb.registry",
        match ui {
            Some(u) if u.structure.is_some() && u.menu.is_some() && u.row_menu.is_some() && u.action_fields.is_some() && u.actions.contains_key("create_database") && u.actions.contains_key("new_collection") => {
                Ok("structure, menu, row_menu, action_fields, actions".into())
            }
            _ => Err("driver UI not registered".into()),
        },
    );

    // 发送时键顺序能不能保住（serde_json 是否开了 preserve_order）：不判对错，只记录，结构页据此决定能不能发设计器请求
    let sorted = ojson::parse(r#"{"status": 1, "total": -1}"#).map(|k| net::order_survives(&k)).unwrap_or(false);
    let unsorted = ojson::parse(r#"{"user": 1, "created": -1}"#).map(|k| net::order_survives(&k)).unwrap_or(false);
    rep.check("mongodb.orderOnSend", if sorted { Ok(format!("sorted keys kept; unsorted keys kept: {unsorted}")) } else { Err("sorted keys reordered".into()) });
}

// ---------- 样例页 ----------

fn sample_conn(access: &str) -> Conn {
    Conn { id: "selftest-mongo".into(), name: "mongo-dev".into(), driver: super::DRIVER.into(), env: "dev".into(), access: access.into(), ..Default::default() }
}

fn structure_ctx(server: &str, conn: &Conn, db: &str, table: &str, section: &str) -> Rc<StructureCtx> {
    Rc::new(StructureCtx {
        server: server.into(),
        conn: conn.clone(),
        catalog: String::new(),
        db: db.into(),
        table: table.into(),
        section: RefCell::new(section.into()),
        on_section: RefCell::new(None),
        set_dirty: Rc::new(|_| {}),
        changed: Rc::new(|| {}),
    })
}

/// 自测里放结构页的标签（真正的结构标签由通用宿主提供）。
struct SampleTab {
    widget: gtk::Widget,
    title: String,
}

impl TabPage for SampleTab {
    fn widget(&self) -> gtk::Widget {
        self.widget.clone()
    }
    fn kind(&self) -> &'static str {
        "structure"
    }
    fn title(&self) -> String {
        self.title.clone()
    }
    fn icon(&self) -> &'static str {
        "collection"
    }
    fn server(&self) -> String {
        "local".into()
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}

/// 把结构页放进主窗口的一个标签；返回标签 id。
fn open_tab(page: &Rc<StructurePage>, key: &str, title: &str) -> Option<String> {
    let wb = crate::app::workbench()?;
    let e = wb.open(key, Rc::new(SampleTab { widget: page.root.clone().upcast(), title: title.into() }), false, true);
    Some(e.id.clone())
}

fn close_tab(id: Option<String>) {
    if let (Some(wb), Some(id)) = (crate::app::workbench(), id) {
        wb.remove(&id);
    }
}

/// 等某个标题的窗口出现并画好，截图后关掉。
async fn shot_window(rep: &mut Report, name: &str, title: &str) {
    let t = title.to_string();
    if !wait_until(6, move || window_titled(&t).is_some()).await {
        rep.check(name, Err(format!("window {title:?} did not open")));
        return;
    }
    if let Some(win) = window_titled(title) {
        settle(win.upcast_ref(), 700).await;
        rep.shot(name, &win, None).await;
        win.close();
        settle(win.upcast_ref(), 100).await;
    }
}

fn plan_parts(text: &str) -> (Vec<String>, Vec<String>) {
    let v: Value = serde_json::from_str(text).unwrap_or(Value::Null);
    let strs = |k: &str| api::arr(&v, k).iter().filter_map(|x| x.as_str().map(String::from)).collect::<Vec<_>>();
    (strs("statements"), strs("warnings"))
}

/// 自测里新增的那个索引（地址里的城市 + 下单时间）。
fn new_index() -> IxFields {
    IxFields { name: "city_created".into(), keys: r#"{"address.city": 1, "created": -1}"#.into(), ..Default::default() }
}

async fn structure_pages(rep: &mut Report, env: &Env) {
    let win = env.main.window.clone();
    let conn = sample_conn("manage");
    let page = StructurePage::new(structure_ctx(&env.server, &conn, "shop", "orders", "indexes"), Some(ORDERS));
    let tab = open_tab(&page, "selftest:mongodb:orders", "orders");
    settle(win.upcast_ref(), 900).await;
    rep.shot("mongodb-structure-indexes", &win, None).await;
    page.goto("fields");
    settle(win.upcast_ref(), 500).await;
    rep.shot("mongodb-structure-fields", &win, None).await;
    page.goto("validator");
    settle(win.upcast_ref(), 700).await;
    rep.shot("mongodb-structure-validator", &win, None).await;

    // 新增索引：对话框，再加到待执行的修改里预览命令
    page.goto("indexes");
    {
        let p = page.clone();
        glib::spawn_future_local(async move { p.edit_index(None, Some(new_index())).await });
    }
    shot_window(rep, "mongodb-index-editor", &tr("mongodb.st.addIndex")).await;
    page.add_index_row(new_index());
    settle(win.upcast_ref(), 400).await;
    rep.shot("mongodb-structure-pending", &win, None).await;
    let (stmts, warnings) = plan_parts(PLAN_NEW_INDEX);
    match page.spec() {
        Ok(spec) => {
            let p = page.clone();
            glib::spawn_future_local(async move { p.show_plan(spec, stmts, warnings).await });
            shot_window(rep, "mongodb-index-new", &tr("table.previewCmd")).await;
        }
        Err(e) => rep.check("mongodb-index-new", Err(e)),
    }
    // 再标记删除一个、改一个 TTL：表格里的「将删除」「已修改」
    page.tweak_index("status_paid", true, |_| {});
    page.tweak_index("created_ttl", false, |f| f.ttl = "2592000".into());
    settle(win.upcast_ref(), 400).await;
    rep.shot("mongodb-structure-changes", &win, None).await;
    // 同一页的深色外观（标签、删除线、按钮的颜色都取颜色表）
    let before = crate::core::ctx::ctx().setting_str("theme", "system");
    crate::core::ctx::ctx().update_settings(json!({"theme": "dark"}));
    settle(win.upcast_ref(), 1800).await;
    rep.shot("mongodb-structure-changes-dark", &win, None).await;
    crate::core::ctx::ctx().update_settings(json!({"theme": before}));
    settle(win.upcast_ref(), 1200).await;
    close_tab(tab);

    // 键名不按字母顺序的复合索引：发送时顺序保不住（serde_json 没开 preserve_order）就不发，提示改用控制台
    let keeps = ojson::parse(r#"{"user": 1, "created": -1}"#).map(|k| net::order_survives(&k)).unwrap_or(false);
    if keeps {
        rep.skip("mongodb-structure-ordergate", "serde_json keeps object order: requests are sent as is");
    } else {
        let page4 = StructurePage::new(structure_ctx(&env.server, &conn, "shop", "sessions", "indexes"), Some(SESSIONS));
        let tab4 = open_tab(&page4, "selftest:mongodb:sessions", "sessions");
        page4.add_index_row(IxFields { name: "ip_1".into(), keys: r#"{"ip": 1}"#.into(), ..Default::default() });
        page4.preview().await;
        settle(win.upcast_ref(), 600).await;
        rep.shot("mongodb-structure-ordergate", &win, None).await;
        close_tab(tab4);
    }

    // 集合选项：固定集合（带排序规则与变更流前后镜像）
    let page2 = StructurePage::new(structure_ctx(&env.server, &conn, "shop", "audit_log", "settings"), Some(AUDIT_LOG));
    let tab2 = open_tab(&page2, "selftest:mongodb:audit_log", "audit_log");
    settle(win.upcast_ref(), 900).await;
    rep.shot("mongodb-structure-options", &win, None).await;
    close_tab(tab2);

    // 只读连接：只能查看
    let ro = sample_conn("read");
    let page3 = StructurePage::new(structure_ctx(&env.server, &ro, "shop", "orders", "options"), Some(ORDERS));
    let tab3 = open_tab(&page3, "selftest:mongodb:orders-ro", "orders");
    settle(win.upcast_ref(), 700).await;
    rep.shot("mongodb-structure-readonly", &win, None).await;
    close_tab(tab3);
}

async fn doc_pages(rep: &mut Report, env: &Env) {
    let t = doc_editor::Target { server: env.server.clone(), conn: sample_conn("manage"), catalog: String::new(), db: "shop".into(), table: "orders".into() };
    let key = json!({"_id": {"$ext": "ObjectId", "v": DOC_ID}});
    let ed = DocEditor::new(t.clone(), Mode::Edit, Some(key.clone()), None);
    ed.start(Some(DOCUMENT.to_string()));
    settle(ed.dialog.window.upcast_ref(), 900).await;
    rep.shot("mongodb-doc-editor", &ed.dialog.window, None).await;
    ed.close();

    let ed = DocEditor::new(t, Mode::Copy, Some(key), None);
    ed.start(Some(DOCUMENT.to_string()));
    let (stmts, _) = plan_parts(APPLY_INSERT);
    ed.show_statements(&stmts);
    settle(ed.dialog.window.upcast_ref(), 900).await;
    rep.shot("mongodb-doc-new", &ed.dialog.window, None).await;
    ed.close();
}

async fn create_pages(rep: &mut Report, env: &Env) {
    let t = create::Target { server: env.server.clone(), conn: sample_conn("manage"), catalog: String::new(), db: "shop".into() };
    let d = CreateDialog::new(t.clone(), "new_collection");
    let plan: Value = serde_json::from_str(PLAN_CREATE_COLLECTION).unwrap_or(Value::Null);
    d.fill("events", "{\n  \"capped\": true,\n  \"size\": 1048576,\n  \"max\": 10000\n}", &plan);
    d.dialog.window.present();
    settle(d.dialog.window.upcast_ref(), 900).await;
    rep.shot("mongodb-create-collection", &d.dialog.window, None).await;
    d.dialog.close();

    let d = CreateDialog::new(t, "create_database");
    let plan: Value = serde_json::from_str(PLAN_CREATE_DATABASE).unwrap_or(Value::Null);
    d.fill("reporting", "daily", &plan);
    d.dialog.window.present();
    settle(d.dialog.window.upcast_ref(), 800).await;
    rep.shot("mongodb-create-database", &d.dialog.window, None).await;
    d.dialog.close();
}

// ---------- 连真实的 MongoDB ----------

fn save_live(rep: &Report, name: &str, text: &str) {
    let _ = std::fs::write(rep.out.join(name), text);
}

async fn live_conn(env: &Env, addr: &str) -> Result<Conn, String> {
    let (host, port) = addr.trim().rsplit_once(':').ok_or("LEMI_SELFTEST_MONGO should be host:port")?;
    let port: u16 = port.parse().map_err(|_| "bad port".to_string())?;
    let body = json!({"name": "MongoDB 7", "driver": "mongodb", "params": {"mode": "host", "host": host, "port": port, "database": "shop"}});
    let v = api::post(&env.server, &format!("/workspaces/{}/connections", api::enc(&env.ws)), body).await.map_err(err_text)?;
    let c: Conn = serde_json::from_value(v.get("connection").cloned().unwrap_or(v)).map_err(|e| e.to_string())?;
    crate::core::ctx::ctx().invalidate_conns(&env.server);
    let _ = crate::core::ctx::ctx().load_conns(&env.server, &env.ws).await;
    env.main.sidebar.explorer.reload_workspace(&env.server, &env.ws);
    Ok(c)
}

async fn live(rep: &mut Report, env: &Env) {
    let Some(addr) = std::env::var("LEMI_SELFTEST_MONGO").ok().filter(|v| !v.trim().is_empty()) else {
        rep.skip("mongodb-live", "LEMI_SELFTEST_MONGO not set");
        return;
    };
    let conn = match live_conn(env, &addr).await {
        Ok(c) => c,
        Err(e) => {
            rep.check("mongodb.live.connection", Err(e));
            return;
        }
    };
    rep.check("mongodb.live.connection", Ok(conn.id.clone()));
    let s = env.server.clone();
    let cid = api::enc(&conn.id);
    let info_path = |coll: &str| format!("/connections/{cid}/databases/shop/tables/{coll}");

    // 结构：原文保序（复合索引的键顺序与库里一致）
    let mut orders_raw = String::new();
    for coll in ["orders", "audit_log", "sessions"] {
        match net::fetch_raw(&s, "GET", &info_path(coll), None).await {
            Ok(text) => {
                save_live(rep, &format!("live-collection-{coll}.json"), &text);
                if coll == "orders" {
                    orders_raw = text;
                }
            }
            Err(e) => rep.check(&format!("mongodb.live.collection.{coll}"), Err(err_text(e))),
        }
    }
    let keys = ojson::parse(&orders_raw).ok().and_then(|i| {
        i.get("indexes").map(JNode::items).unwrap_or(&[]).iter().find(|x| x.str_of("name") == "status_1_total_-1").and_then(|x| x.get("keys")).map(JNode::inline)
    });
    check_eq(rep, "mongodb.live.collection", &keys.unwrap_or_default(), r#"{"status": 1, "total": -1}"#);

    // 整篇文档：原文保序
    let key = json!({"_id": {"$ext": "ObjectId", "v": DOC_ID}});
    let body = json!({"db": "shop", "table": "orders", "column": "", "key": key});
    match net::fetch_raw(&s, "POST", &format!("/connections/{cid}/data/cell"), Some(body)).await {
        Ok(text) => {
            save_live(rep, "live-document.json", &text);
            let order = ojson::parse(&text).ok().and_then(|r| r.get("value").and_then(|v| v.get("$json")).map(|d| d.fields().iter().map(|f| f.1.clone()).collect::<Vec<_>>().join(",")));
            check_eq(rep, "mongodb.live.document", &order.unwrap_or_default(), "_id,user,status,total,items,address,created,views,email,flags,vip,2023");
        }
        Err(e) => rep.check("mongodb.live.document", Err(err_text(e))),
    }

    // 文档编辑器：取回后原样保存（整篇比较通过），库里被别人改过后保存报冲突
    let t = doc_editor::Target { server: s.clone(), conn: conn.clone(), catalog: String::new(), db: "shop".into(), table: "orders".into() };
    let ed = DocEditor::new(t.clone(), Mode::Edit, Some(key.clone()), None);
    ed.start(None);
    let e2 = ed.clone();
    wait_until(10, move || e2.is_loaded()).await;
    settle(ed.dialog.window.upcast_ref(), 600).await;
    rep.shot("mongodb-live-doc-editor", &ed.dialog.window, None).await;
    let ok = ed.save().await;
    rep.check("mongodb.live.replace", if ok { Ok("saved unchanged document".into()) } else { Err(ed.error_text()) });
    ed.close();
    let ed = DocEditor::new(t.clone(), Mode::Edit, Some(key.clone()), None);
    ed.start(None);
    let e2 = ed.clone();
    wait_until(10, move || e2.is_loaded()).await;
    let set = |v: bool| format!("db.orders.updateOne({{ _id: ObjectId(\"{DOC_ID}\") }}, {{ $set: {{ vip: {v} }} }})");
    let r = crate::features::monitor::selftest::exec(&s, &conn, "shop", &set(false)).await;
    let ok = ed.save().await;
    let msg = ed.error_text();
    rep.check("mongodb.live.conflict", if r.is_ok() && !ok && !msg.is_empty() { Ok(msg) } else { Err(format!("exec {r:?}, saved {ok}, error {msg:?}")) });
    ed.close();
    let _ = crate::features::monitor::selftest::exec(&s, &conn, "shop", &set(true)).await;

    // 复制为新文档的预览（不执行）
    let ed = DocEditor::new(t, Mode::Copy, Some(key), None);
    ed.start(None);
    let e2 = ed.clone();
    wait_until(10, move || e2.is_loaded()).await;
    match ed.change_for_selftest() {
        Some(ch) => {
            let body = json!({"db": "shop", "table": "orders", "changes": [ch], "dry_run": true});
            match api::post(&s, &format!("/connections/{cid}/data/apply"), body).await {
                Ok(v) => {
                    save_live(rep, "live-apply-insert.json", &serde_json::to_string_pretty(&v).unwrap_or_default());
                    let st = api::arr(&v, "statements").first().and_then(Value::as_str).unwrap_or("").to_string();
                    // 复制时去掉了 _id：服务端预览里是新生成的 ObjectId，不能是原文档的
                    rep.check("mongodb.live.insertPreview", if st.contains("insertOne") && !st.contains(DOC_ID) { Ok(st.chars().take(100).collect()) } else { Err(st) });
                }
                Err(e) => rep.check("mongodb.live.insertPreview", Err(err_text(e))),
            }
        }
        None => rep.check("mongodb.live.insertPreview", Err(ed.error_text())),
    }
    ed.close();

    // 设计器：新增一个复合索引的预览只有一条 createIndex（现有索引原样回填，不产生任何命令）
    let win = env.main.window.clone();
    let page = StructurePage::new(structure_ctx(&s, &conn, "shop", "orders", "indexes"), None);
    let tab = open_tab(&page, "selftest:mongodb:live-orders", "orders");
    let p2 = page.clone();
    wait_until(15, move || p2.is_loaded()).await;
    page.add_index_row(new_index());
    settle(win.upcast_ref(), 700).await;
    rep.shot("mongodb-live-structure", &win, None).await;
    match page.spec() {
        Ok(spec) => {
            let lost = StructurePage::order_lost(&spec);
            match api::post(&s, &format!("/connections/{cid}/designer"), page.body(false, &spec)).await {
                Ok(v) => {
                    save_live(rep, "live-plan-new-index.json", &serde_json::to_string_pretty(&v).unwrap_or_default());
                    let st: Vec<String> = api::arr(&v, "statements").iter().filter_map(|x| x.as_str().map(String::from)).collect();
                    let ok = lost.is_empty() && st.len() == 1 && st[0].contains("createIndex") && !st.iter().any(|x| x.contains("dropIndex"));
                    rep.check("mongodb.live.designerPreview", if ok { Ok(st.join(" ; ")) } else { Err(format!("lost {lost:?} statements {st:?}")) });
                }
                Err(e) => rep.check("mongodb.live.designerPreview", Err(err_text(e))),
            }
        }
        Err(e) => rep.check("mongodb.live.designerPreview", Err(e)),
    }
    close_tab(tab);

    // 键名不按字母顺序的复合索引：经过 serde_json 会乱，不发送（开了 preserve_order 时可以发送）
    if let Ok(text) = net::fetch_raw(&s, "GET", &info_path("sessions"), None).await {
        let page = StructurePage::new(structure_ctx(&s, &conn, "shop", "sessions", "indexes"), Some(&text));
        page.add_index_row(IxFields { keys: r#"{"ip": 1}"#.into(), ..Default::default() });
        let lost = page.spec().map(|sp| StructurePage::order_lost(&sp)).unwrap_or_default();
        let keeps = ojson::parse(r#"{"user": 1, "created": -1}"#).map(|k| net::order_survives(&k)).unwrap_or(false);
        let ok = if keeps { lost.is_empty() } else { lost == vec!["user_1_created_-1".to_string()] };
        rep.check("mongodb.live.orderGate", if ok { Ok(format!("serde keeps order: {keeps}; blocked: {lost:?}")) } else { Err(format!("blocked {lost:?}")) });
    }

    // 设计器执行：临时集合上建一个索引，核对后删掉集合
    let act = |action: &str, table: &str, params: Value, execute: bool| json!({"action": action, "db": "shop", "table": table, "params": params, "execute": execute});
    let tmp = "lemi_selftest_tmp";
    let _ = api::post(&s, &format!("/connections/{cid}/actions"), act("drop", tmp, json!({}), true)).await;
    let r = async {
        let v = api::post(&s, &format!("/connections/{cid}/actions"), act("new_collection", "", json!({"name": tmp}), true)).await.map_err(err_text)?;
        if v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1) >= 0 {
            return Err(format!("create: {v}"));
        }
        let text = net::fetch_raw(&s, "GET", &info_path(tmp), None).await.map_err(err_text)?;
        let page = StructurePage::new(structure_ctx(&s, &conn, "shop", tmp, "indexes"), Some(&text));
        page.add_index_row(IxFields { keys: r#"{"k": 1, "t": -1}"#.into(), ttl: String::new(), ..Default::default() });
        let spec = page.spec()?;
        let v = api::post(&s, &format!("/connections/{cid}/designer"), page.body(true, &spec)).await.map_err(err_text)?;
        if v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1) >= 0 {
            return Err(format!("execute: {v}"));
        }
        let text = net::fetch_raw(&s, "GET", &info_path(tmp), None).await.map_err(err_text)?;
        let info = ojson::parse(&text).map_err(|e| e.text())?;
        let found = info.get("indexes").map(JNode::items).unwrap_or(&[]).iter().any(|x| x.get("keys").map(JNode::inline).as_deref() == Some(r#"{"k": 1, "t": -1}"#));
        if found {
            Ok(format!("{} statements", api::arr(&v, "statements").len()))
        } else {
            Err(format!("index not found: {text}"))
        }
    }
    .await;
    rep.check("mongodb.live.designerExecute", r);
    let _ = api::post(&s, &format!("/connections/{cid}/actions"), act("drop", tmp, json!({}), true)).await;

    // 新建集合、新建库的预览（样例）
    let opts = "{\n  \"capped\": true,\n  \"size\": 1048576,\n  \"max\": 10000\n}";
    for (file, action, params) in [
        ("live-plan-create-collection.json", "new_collection", json!({"name": "events", "options": opts})),
        ("live-plan-create-database.json", "create_database", json!({"name": "reporting", "collection": "daily"})),
    ] {
        match api::post(&s, &format!("/connections/{cid}/actions"), act(action, "", params, false)).await {
            Ok(v) => {
                save_live(rep, file, &serde_json::to_string_pretty(&v).unwrap_or_default());
                rep.check(&format!("mongodb.live.{action}"), Ok(api::arr(&v, "statements").iter().filter_map(Value::as_str).collect::<Vec<_>>().join(" ; ")));
            }
            Err(e) => rep.check(&format!("mongodb.live.{action}"), Err(err_text(e))),
        }
    }
}
