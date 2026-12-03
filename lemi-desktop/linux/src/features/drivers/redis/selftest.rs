//! Redis 的自测（ONLY=redis）：用写死的样例数据（samples/*.json，照真实 Redis Stack 7.4 经 Lemi 接口读出的响应）构造
//! 键视图、新建键 / 按模式删除 / 清空库对话框、大键分析与慢日志面板并截图，不联网；另外检查库显示名、执行前确认、
//! 引号与新建键参数等纯逻辑。设置环境变量 `LEMI_SELFTEST_REDIS=主机:端口` 时再连真实服务器：建连接、读各类型的键、
//! 预览动作、跑一次大键扫描、读慢日志（响应写到输出目录的 redis-live/，样例数据就是这样取的），并做一次写入往返。

use std::any::Any;
use std::cell::RefCell;
use std::rc::Rc;
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::actions::{DeleteKeysDialog, FlushDialog, NewKeyDialog};
use super::keyview::KeyView;
use super::model;
use super::monitor::{BigKeysPanel, SlowLogPanel};
use crate::app::selftest::{err_text, settle, wait_until, window_titled, Env, Report};
use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::Conn;
use crate::core::tr;
use crate::features::drivers::DataViewCtx;

const S_STRING: &str = include_str!("samples/keyview-string.json");
const S_IMAGE: &str = include_str!("samples/keyview-image.json");
const S_BIG: &str = include_str!("samples/keyview-big.json");
const S_HASH: &str = include_str!("samples/keyview-hash.json");
const S_LIST: &str = include_str!("samples/keyview-list.json");
const S_SET: &str = include_str!("samples/keyview-set.json");
const S_ZSET: &str = include_str!("samples/keyview-zset.json");
const S_STREAM: &str = include_str!("samples/keyview-stream.json");
const S_JSON: &str = include_str!("samples/keyview-json.json");
const S_NAV: &str = include_str!("samples/nav-root.json");
const S_NEW_KEY: &str = include_str!("samples/plan-new-key.json");
const S_DELETE_KEYS: &str = include_str!("samples/plan-delete-keys.json");
const S_FLUSH: &str = include_str!("samples/plan-flush.json");
const S_BIGKEYS: &str = include_str!("samples/monitor-bigkeys.json");
const S_SLOW: &str = include_str!("samples/monitor-slow.json");

fn sample(text: &str) -> Value {
    serde_json::from_str(text).unwrap_or(Value::Null)
}

fn sample_conn(env: &Env) -> Conn {
    Conn { id: "selftest-redis".into(), workspace_id: env.ws.clone(), name: "Redis 7.4".into(), driver: "redis".into(), access: "manage".into(), ..Default::default() }
}

/// 自测用的标签：把样例页面放进主窗口的工作区（与真实标签同样的位置与大小）。
struct SampleTab {
    root: gtk::Widget,
    title: String,
    icon: &'static str,
}

impl TabPage for SampleTab {
    fn widget(&self) -> gtk::Widget {
        self.root.clone()
    }
    fn kind(&self) -> &'static str {
        "table"
    }
    fn title(&self) -> String {
        self.title.clone()
    }
    fn icon(&self) -> &'static str {
        self.icon
    }
    fn server(&self) -> String {
        "local".into()
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}

/// 把控件作为标签打开、等排版画完后截主窗口，再关掉标签。
async fn tab_shot(rep: &mut Report, env: &Env, name: &str, title: &str, icon: &'static str, w: &gtk::Widget, ms: u64) {
    let Some(wb) = crate::app::workbench() else {
        rep.check(name, Err("no workbench".into()));
        return;
    };
    let e = wb.open(&format!("redis-selftest:{name}"), Rc::new(SampleTab { root: w.clone(), title: title.into(), icon }), false, true);
    settle(env.main.window.upcast_ref(), ms).await;
    rep.shot(name, &env.main.window, None).await;
    wb.remove(&e.id);
}

fn view_ctx(env: &Env, conn: &Conn, db: &str, key: &str) -> Rc<DataViewCtx> {
    Rc::new(DataViewCtx {
        server: env.server.clone(),
        conn: conn.clone(),
        catalog: String::new(),
        db: db.into(),
        table: key.into(),
        set_dirty: Rc::new(|_| {}),
        read_state: RefCell::new(None),
        set_title: Rc::new(|_| {}),
        changed: Rc::new(|_| {}),
    })
}

pub async fn run(rep: &mut Report, env: &Env) {
    checks(rep);
    let conn = sample_conn(env);
    // 键视图：七种类型
    let views: [(&str, &str, &str); 9] = [
        ("redis-keyview-string", "config:app", S_STRING),
        ("redis-keyview-string-image", "img:logo", S_IMAGE),
        ("redis-keyview-string-big", "big:text", S_BIG),
        ("redis-keyview-hash", "user:1001", S_HASH),
        ("redis-keyview-list", "queue:jobs", S_LIST),
        ("redis-keyview-set", "tags:hot", S_SET),
        ("redis-keyview-zset", "board:score", S_ZSET),
        ("redis-keyview-stream", "events:login", S_STREAM),
        ("redis-keyview-json", "doc:1", S_JSON),
    ];
    for (name, key, text) in views {
        let ctx = view_ctx(env, &conn, "0", key);
        let (root, view) = KeyView::new(ctx.clone(), true);
        view.show_response(&sample(text));
        match name {
            // 改一格：看「提交 1」与未提交提示
            "redis-keyview-hash" => view.edit_for_test(2, 1, json!("32")),
            "redis-keyview-stream" => view.expand_group_for_test("workers"),
            _ => {}
        }
        tab_shot(rep, env, name, key, "key", root.upcast_ref(), 500).await;
        if name == "redis-keyview-hash" {
            let st = ctx.read_state.borrow().clone().map(|f| f(5)).unwrap_or(Value::Null);
            let ok = api::s(&st, "key_type") == "hash" && api::i(&st, "length") > 0 && api::arr(&st, "visible_rows_sample").len() == 5 && api::i(&st, "pending_changes") == 1;
            rep.check("redis-keyview-state", if ok { Ok(format!("type {} ttl {} length {}", api::s(&st, "key_type"), api::i(&st, "ttl"), api::i(&st, "length"))) } else { Err(st.to_string()) });
        }
        drop(view);
    }
    key_dialogs(rep, env, &conn).await;
    dark(rep, env, &conn).await;
    dialogs(rep, env, &conn).await;
    panels(rep, env, &conn).await;
    match std::env::var("LEMI_SELFTEST_REDIS").ok().filter(|v| !v.trim().is_empty()) {
        Some(addr) => live(rep, env, addr.trim()).await,
        None => rep.skip("redis-live", "LEMI_SELFTEST_REDIS not set"),
    }
}

/// 纯逻辑：库显示名、执行前确认、引号、新建键参数、提交前补全、登记。
fn checks(rep: &mut Report) {
    let nav = sample(S_NAV);
    let nodes = api::arr(&nav, "nodes");
    let l0 = nodes.first().and_then(model::db_label).unwrap_or_default();
    let l1 = nodes.get(1).and_then(model::db_label).unwrap_or_default();
    rep.check("redis-label", if l0.starts_with("db0 · 1,204") && l1.starts_with("db1 · ") { Ok(format!("{l0} / {l1}")) } else { Err(format!("{l0} / {l1}")) });
    let danger: Vec<(&str, bool)> = vec![
        ("FLUSHDB", true),
        ("flushall async", true),
        ("CONFIG SET maxmemory 1gb", true),
        ("config get *", false),
        ("DEL a b c", true),
        ("DEL a", false),
        ("UNLINK k1 k2", true),
        ("XGROUP DESTROY events:login workers", true),
        ("GET \"FLUSHDB\"", false),
        ("HGETALL user:1", false),
        ("SWAPDB 0 1", true),
    ];
    let bad: Vec<String> = danger.iter().filter(|(s, want)| model::danger_reason(s).is_empty() == *want).map(|(s, _)| s.to_string()).collect();
    rep.check("redis-danger", if bad.is_empty() { Ok(model::danger_reason("FLUSHDB")) } else { Err(bad.join(" | ")) });
    let mut errs = Vec::new();
    let mut expect = |what: &str, got: String, want: &str| {
        if got != want {
            errs.push(format!("{what}: {got} != {want}"));
        }
    };
    expect("key_arg plain", model::key_arg("user:1"), "user:1");
    expect("key_arg space", model::key_arg("a b"), "\"a b\"");
    expect("key_arg encoded", model::key_arg("\"\\xff\\x00abc\""), "\"\\xff\\x00abc\"");
    expect("browse", model::browse_template("user:1", ""), "TYPE user:1");
    expect("read zset", model::read_command("zset", "board:score"), "ZRANGE board:score 0 99 WITHSCORES");
    expect("hex", model::hex_text(&model::parse_hex("0x89 50 4e 47").unwrap_or_default()), "89 50 4E 47");
    expect("mime", model::image_mime(&[0x89, 0x50, 0x4e, 0x47, 0x0d]).to_string(), "image/png");
    expect("short", model::short_duration(86323), "23h 58m");
    expect(
        "new hash",
        model::new_key_value("hash", "", &[("b".into(), "1".into()), ("a".into(), "2".into())], "").unwrap_or_default(),
        "{\"b\":\"1\",\"a\":\"2\"}",
    );
    expect("new zset", model::new_key_value("zset", "", &[("m".into(), "2.5".into()), ("n".into(), "3".into())], "").unwrap_or_default(), "{\"m\":2.5,\"n\":3}");
    expect("new list", model::new_key_value("list", "", &[], "a\r\n\nb").unwrap_or_default(), "[\"a\",\"b\"]");
    expect("new bad", model::new_key_value("zset", "", &[("m".into(), "x".into())], "").err().unwrap_or("").to_string(), "redis.newKey.badScore");
    let cols: Vec<crate::core::model::ResultColumn> = serde_json::from_value(json!([{"name": "index", "origin": "index"}, {"name": "value", "origin": "value"}])).unwrap_or_default();
    let prep = model::prepare_changes("list", vec![json!({"op": "delete", "key": {"index": "1"}})], &cols, &[vec![json!("0"), json!("a")], vec![json!("1"), json!("b")]]);
    expect("prepare", prep.first().map(|c| c["old"]["value"].to_string()).unwrap_or_default(), "\"b\"");
    rep.check("redis-model", if errs.is_empty() { Ok("quote / hex / new_key / prepare ok".into()) } else { Err(errs.join(" | ")) });
    let ui = crate::features::drivers::get("redis");
    let reg = ui.as_ref().map(|u| {
        u.data_view.is_some()
            && u.label.is_some()
            && ["new_key", "delete_keys", "flush", "ttl"].iter().all(|a| u.actions.contains_key(*a))
            && ["bigkeys", "slow"].iter().all(|p| u.monitor_panels.contains_key(*p))
    });
    let lang = crate::features::drivers::language("redis").map(|l| l.danger.is_some() && l.browse_template.is_some() && l.doc_view == "table").unwrap_or(false);
    rep.check("redis-register", if reg == Some(true) && lang { Ok("data_view, label, actions, monitor_panels, language".into()) } else { Err(format!("ui {reg:?} lang {lang}")) });
}

/// 键视图里键操作的对话框：设置过期时间、添加 Stream 条目、新建消费组。
async fn key_dialogs(rep: &mut Report, env: &Env, conn: &Conn) {
    let Some(wb) = crate::app::workbench() else { return };
    let shots: [(&str, &str, &str, &str, &str); 3] = [
        ("redis-keyview-ttl", "user:1001", S_HASH, "ttl", "redis.key.setTtl"),
        ("redis-keyview-add-entry", "events:login", S_STREAM, "entry", "redis.table.addEntry"),
        ("redis-keyview-new-group", "events:login", S_STREAM, "group", "redis.groups.create"),
    ];
    for (name, key, text, which, title) in shots {
        let (root, view) = KeyView::new(view_ctx(env, conn, "0", key), true);
        view.show_response(&sample(text));
        let e = wb.open(&format!("redis-selftest:{name}"), Rc::new(SampleTab { root: root.upcast(), title: key.into(), icon: "key" }), false, true);
        settle(env.main.window.upcast_ref(), 300).await;
        view.open_dialog_for_test(which);
        let t = tr(title);
        let t2 = t.clone();
        wait_until(5, move || window_titled(&t2).is_some()).await;
        match window_titled(&t) {
            Some(w) => {
                settle(w.upcast_ref(), 400).await;
                rep.shot(name, &w, None).await;
                w.close();
            }
            None => rep.check(name, Err("dialog did not open".into())),
        }
        glib::timeout_future(Duration::from_millis(150)).await;
        wb.remove(&e.id);
        drop(view);
    }
}

/// 深色：ReJSON 树与 Stream（消费组侧栏）。
async fn dark(rep: &mut Report, env: &Env, conn: &Conn) {
    let before = ctx().setting_str("theme", "system");
    ctx().update_settings(json!({"theme": "dark"}));
    settle(env.main.window.upcast_ref(), 1500).await;
    for (name, key, text) in [("redis-keyview-json-dark", "doc:1", S_JSON), ("redis-keyview-stream-dark", "events:login", S_STREAM)] {
        let (root, view) = KeyView::new(view_ctx(env, conn, "0", key), true);
        view.show_response(&sample(text));
        if key == "events:login" {
            view.expand_group_for_test("workers");
        }
        tab_shot(rep, env, name, key, "key", root.upcast_ref(), 600).await;
        drop(view);
    }
    ctx().update_settings(json!({"theme": before}));
    settle(env.main.window.upcast_ref(), 1200).await;
}

async fn dialogs(rep: &mut Report, env: &Env, conn: &Conn) {
    let nav = sample(S_NAV);
    let nodes = api::arr(&nav, "nodes").to_vec();
    let db0 = nodes.first().cloned().unwrap_or(Value::Null);
    let db1 = nodes.get(1).cloned().unwrap_or(Value::Null);
    let folder = json!({"key": "0/user:", "path": ["0", "user:"], "kind": "folder", "name": "user", "icon": "folder", "expandable": true, "count": 4,
        "actions": ["refresh", "new_key", "delete_keys", "copy_name"], "ref": {"db": "0", "table": "user:*", "type": "folder"}});
    // 新建键：表单与预览两步
    let d = NewKeyDialog::new(&env.server, conn, &folder);
    d.prefill("user:1005", "hash", &[("name", "erin"), ("email", "erin@example.com"), ("plan", "pro")], "3600");
    d.d.window.present();
    settle(d.d.window.upcast_ref(), 400).await;
    rep.shot("redis-new-key", &d.d.window, None).await;
    d.show_plan(&sample(S_NEW_KEY));
    settle(d.d.window.upcast_ref(), 400).await;
    rep.shot("redis-new-key-preview", &d.d.window, None).await;
    d.d.close();
    // 按模式删除：统计后输入数量
    let d = DeleteKeysDialog::new(&env.server, conn, &db0);
    let plan = sample(S_DELETE_KEYS);
    d.show_plan("session:*", &plan);
    d.d.window.present();
    let d2 = d.clone();
    glib::idle_add_local_once(move || d2.type_count());
    settle(d.d.window.upcast_ref(), 400).await;
    rep.shot("redis-delete-keys", &d.d.window, None).await;
    d.d.close();
    // 清空库：键数与 FLUSHDB，输入 db1
    let d = FlushDialog::new(&env.server, conn, &db1);
    d.d.window.present();
    d.show_plan(&sample(S_FLUSH));
    d.type_name();
    settle(d.d.window.upcast_ref(), 400).await;
    rep.shot("redis-flush", &d.d.window, None).await;
    d.d.close();
    glib::timeout_future(Duration::from_millis(100)).await;
}

async fn panels(rep: &mut Report, env: &Env, conn: &Conn) {
    let (root, p) = BigKeysPanel::new(&env.server, conn, true);
    p.set_dbs(vec!["0".into(), "1".into()]);
    p.show_data(sample(S_BIGKEYS).get("data").cloned().unwrap_or(Value::Null));
    tab_shot(rep, env, "redis-bigkeys", "Redis 7.4", "pulse", root.upcast_ref(), 500).await;
    drop(p);
    let s = sample(S_SLOW);
    let section = json!({"id": "slow", "label": "慢日志", "label_en": "Slow log", "kind": "table", "manage": true, "row_key": "id",
        "actions": [{"id": "reset", "label": "清空慢日志", "label_en": "Reset slow log", "danger": true}]});
    let (root, p) = SlowLogPanel::new(&env.server, conn, &section, true, false, true);
    p.show_data(s.get("data").unwrap_or(&Value::Null), api::i(&s, "at"));
    p.expand(0);
    tab_shot(rep, env, "redis-slowlog", "Redis 7.4", "pulse", root.upcast_ref(), 500).await;
    drop(p);
}

// ---------- 真实服务器（LEMI_SELFTEST_REDIS=主机:端口） ----------

fn dump(rep: &Report, name: &str, v: &Value) {
    let dir = rep.out.join("redis-live");
    let _ = std::fs::create_dir_all(&dir);
    let _ = std::fs::write(dir.join(format!("{name}.json")), serde_json::to_vec_pretty(v).unwrap_or_default());
}

async fn live(rep: &mut Report, env: &Env, addr: &str) {
    let (host, port) = addr.rsplit_once(':').map(|(h, p)| (h.to_string(), p.parse::<u16>().unwrap_or(6379))).unwrap_or((addr.to_string(), 6379));
    let body = json!({"name": "Redis 7.4", "driver": "redis", "params": {"mode": "standalone", "host": host, "port": port, "database": 0}});
    let conn: Conn = match api::post(&env.server, &format!("/workspaces/{}/connections", api::enc(&env.ws)), body).await {
        Ok(v) => serde_json::from_value(v.get("connection").cloned().unwrap_or(v)).unwrap_or_default(),
        Err(e) => {
            rep.check("redis-live-connect", Err(err_text(e)));
            return;
        }
    };
    if conn.id.is_empty() {
        rep.check("redis-live-connect", Err("connection has no id".into()));
        return;
    }
    ctx().invalidate_conns(&env.server);
    let _ = ctx().load_conns(&env.server, &env.ws).await;
    rep.check("redis-live-connect", Ok(conn.id.clone()));
    let cid = api::enc(&conn.id);
    // 根层与各类型的键
    match api::get_q(&env.server, &format!("/connections/{cid}/nav"), json!({"path": "[]", "limit": "500"})).await {
        Ok(v) => {
            dump(rep, "nav-root", &v);
            let l = api::arr(&v, "nodes").first().and_then(model::db_label).unwrap_or_default();
            rep.check("redis-live-nav", Ok(l));
        }
        Err(e) => rep.check("redis-live-nav", Err(err_text(e))),
    }
    let keys = [
        ("keyview-string", "config:app"),
        ("keyview-image", "img:logo"),
        ("keyview-big", "big:text"),
        ("keyview-hash", "user:1001"),
        ("keyview-list", "queue:jobs"),
        ("keyview-set", "tags:hot"),
        ("keyview-zset", "board:score"),
        ("keyview-stream", "events:login"),
        ("keyview-json", "doc:1"),
    ];
    let mut bad = Vec::new();
    for (name, key) in keys {
        match api::post(&env.server, &format!("/connections/{cid}/data/query"), json!({"db": "0", "table": key, "limit": 500, "offset": 0})).await {
            Ok(v) => dump(rep, name, &v),
            Err(e) => bad.push(format!("{key}: {}", err_text(e))),
        }
    }
    rep.check("redis-live-query", if bad.is_empty() { Ok(format!("{} keys", keys.len())) } else { Err(bad.join(" | ")) });
    // 动作预览（不执行）
    let plans = [
        ("plan-new-key", json!({"action": "new_key", "db": "0", "table": "user:*", "params": {"name": "user:1005", "type": "hash", "value": "{\"name\":\"erin\",\"email\":\"erin@example.com\",\"plan\":\"pro\"}", "ttl": 3600}, "execute": false})),
        ("plan-delete-keys", json!({"action": "delete_keys", "db": "0", "table": "", "params": {"pattern": "session:*"}, "execute": false})),
        ("plan-flush", json!({"action": "flush", "db": "1", "table": "", "execute": false})),
        ("plan-ttl", json!({"action": "ttl", "db": "0", "table": "user:1001", "params": {"ttl": 3600}, "execute": false})),
    ];
    let mut bad = Vec::new();
    for (name, b) in plans {
        match api::post(&env.server, &format!("/connections/{cid}/actions"), b).await {
            Ok(v) => dump(rep, name, &v),
            Err(e) => bad.push(format!("{name}: {}", err_text(e))),
        }
    }
    rep.check("redis-live-actions", if bad.is_empty() { Ok("new_key / delete_keys / flush / ttl previews".into()) } else { Err(bad.join(" | ")) });
    // 写入往返：新建 → 改值（预览 + 提交）→ TTL → 改名 → 删除
    rep.check("redis-live-apply", roundtrip(&env.server, &cid).await);
    // 大键分析与慢日志
    let path = format!("/connections/{cid}/monitor/bigkeys");
    let started = api::get_q(&env.server, &path, json!({"op": "start", "db": "0", "limit": "100", "samples": "5"})).await;
    let mut last = Value::Null;
    if started.is_ok() {
        for _ in 0..50 {
            glib::timeout_future(Duration::from_millis(300)).await;
            if let Ok(v) = api::get(&env.server, &path).await {
                let state = v.get("data").and_then(|d| d.get("values")).map(|x| api::s(x, "state").to_string()).unwrap_or_default();
                last = v;
                if state != "running" {
                    break;
                }
            }
        }
    }
    dump(rep, "monitor-bigkeys", &last);
    let n = last.get("data").map(|d| api::arr(d, "rows").len()).unwrap_or(0);
    rep.check("redis-live-bigkeys", if n > 0 { Ok(format!("{n} rows")) } else { Err(format!("{started:?} {last}")) });
    match api::get(&env.server, &format!("/connections/{cid}/monitor/slow")).await {
        Ok(v) => {
            dump(rep, "monitor-slow", &v);
            rep.check("redis-live-slow", Ok(format!("{} rows", v.get("data").map(|d| api::arr(d, "rows").len()).unwrap_or(0))));
        }
        Err(e) => rep.check("redis-live-slow", Err(err_text(e))),
    }
    // 经键视图的提交路径改数据
    rep.check("redis-live-ui-apply", ui_apply(env, &conn, &cid).await);
    // 真实数据的键视图
    for (name, key) in [("redis-live-keyview-hash", "user:1001"), ("redis-live-keyview-stream", "events:login")] {
        let ctx = view_ctx(env, &conn, "0", key);
        let (root, view) = KeyView::new(ctx, false);
        let v2 = view.clone();
        wait_until(15, move || !v2.kind().is_empty()).await;
        tab_shot(rep, env, name, key, "key", root.upcast_ref(), 600).await;
        drop(view);
    }
    let _ = api::del(&env.server, &format!("/connections/{cid}")).await;
}

/// 键视图里改一格并提交、再经同一个提交函数设 TTL，读回核对（只动 lemi:selftest:ui）。
async fn ui_apply(env: &Env, conn: &Conn, cid: &str) -> Result<String, String> {
    let k = "lemi:selftest:ui";
    let act = |b: Value| async move { api::post(&env.server, &format!("/connections/{cid}/actions"), b).await.map_err(err_text) };
    let _ = act(json!({"action": "drop", "db": "0", "table": k, "execute": true})).await;
    act(json!({"action": "new_key", "db": "0", "table": "", "params": {"name": k, "type": "hash", "value": "{\"a\":\"1\",\"b\":\"2\"}"}, "execute": true})).await?;
    let (_root, view) = KeyView::new(view_ctx(env, conn, "0", k), false);
    let v2 = view.clone();
    wait_until(15, move || !v2.kind().is_empty()).await;
    let (_, rows, _) = view.snapshot_for_test();
    let Some(ri) = rows.iter().position(|r| r.first().and_then(Value::as_str) == Some("a")) else { return Err(format!("rows {rows:?}")) };
    view.edit_for_test(ri, 1, json!("10"));
    let pending = view.snapshot_for_test().2;
    view.submit_for_test().await;
    let (_, rows, left) = view.snapshot_for_test();
    let got = rows.iter().find(|r| r.first().and_then(Value::as_str) == Some("a")).and_then(|r| r.get(1)).and_then(Value::as_str).unwrap_or("").to_string();
    if pending != 1 || left != 0 || got != "10" {
        return Err(format!("pending {pending} left {left} a={got}"));
    }
    if !view.apply_for_test(vec![json!({"op": "expire", "args": {"ttl": 900}})]).await {
        return Err("expire failed".into());
    }
    let ttl = api::i(&view.snapshot_for_test().0, "ttl");
    let _ = act(json!({"action": "drop", "db": "0", "table": k, "execute": true})).await;
    if ttl <= 0 || ttl > 900 {
        return Err(format!("ttl {ttl}"));
    }
    Ok(format!("grid edit submitted (a=10), expire → ttl {ttl}"))
}

/// 一次真实的写入往返（只动 lemi:selftest:* 这几个键）。
async fn roundtrip(server: &str, cid: &str) -> Result<String, String> {
    let act = |b: Value| async move { api::post(server, &format!("/connections/{cid}/actions"), b).await.map_err(err_text) };
    let apply = |table: &str, changes: Value, dry: bool| {
        let body = json!({"db": "0", "table": table, "changes": changes, "dry_run": dry});
        async move { api::post(server, &format!("/connections/{cid}/data/apply"), body).await.map_err(err_text) }
    };
    let k = "lemi:selftest:hash";
    let _ = act(json!({"action": "drop", "db": "0", "table": k, "execute": true})).await;
    let _ = act(json!({"action": "drop", "db": "0", "table": "lemi:selftest:renamed", "execute": true})).await;
    let r = act(json!({"action": "new_key", "db": "0", "table": "", "params": {"name": k, "type": "hash", "value": "{\"a\":\"1\"}"}, "execute": true})).await?;
    if r.get("failed_at").and_then(Value::as_i64).unwrap_or(-1) >= 0 {
        return Err(format!("new_key: {r}"));
    }
    let ch = json!([{"op": "hset", "args": {"field": "b", "value": "2"}}, {"op": "expire", "args": {"ttl": 600}}]);
    let dry = apply(k, ch.clone(), true).await?;
    let stmts = api::arr(&dry, "statements").len();
    let done = apply(k, ch, false).await?;
    if api::i(&done, "applied") != 2 {
        return Err(format!("apply: {done}"));
    }
    let q = api::post(server, &format!("/connections/{cid}/data/query"), json!({"db": "0", "table": k, "limit": 100})).await.map_err(err_text)?;
    let ttl = q.get("key_info").map(|i| api::i(i, "ttl")).unwrap_or(0);
    let rows = q.get("result").map(|r| api::arr(r, "rows").len()).unwrap_or(0);
    let p = apply(k, json!([{"op": "persist"}, {"op": "rename", "args": {"new_name": "lemi:selftest:renamed"}}]), false).await?;
    if api::i(&p, "applied") != 2 {
        return Err(format!("rename: {p}"));
    }
    let _ = act(json!({"action": "drop", "db": "0", "table": "lemi:selftest:renamed", "execute": true})).await?;
    if stmts != 2 || rows != 2 || ttl <= 0 {
        return Err(format!("statements {stmts} rows {rows} ttl {ttl}"));
    }
    Ok(format!("dry-run {stmts} statements, ttl {ttl}, rename + drop ok"))
}
