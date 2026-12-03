//! PostgreSQL（网页版 src/drivers/postgres）。网页版 index.ts 只登记了查询语言 sql:postgres，没有 registerDriverUI：
//! 界面用得到的是 browse_template（「浏览表 / 在控制台打开」的查询）与结果区默认的表格视图；高亮、切分、分类、格式化
//! 与执行计划解析都在核心。设计器的 PG 分支（网页版 ChecksEditor 等）在本目录的 `designer_pg.rs`，
//! 作为 `features/designer.rs` 的子模块编译。
//!
//! 自测（`ONLY=postgres`）用 `samples/` 里写死的表结构：照 `samples/fixture.sql` 在 PostgreSQL 16 上建表，
//! 经 `GET /connections/{id}/databases/app/tables/{表}` 读出的 TableInfo 原样保存；预览语句是服务端对样例修改生成的。
//! 设了 `LEMI_SELFTEST_PG`（`postgres://用户:口令@主机:端口/库`，库里先执行过 fixture.sql）时另外连真库核对。

use std::rc::Rc;

use gtk::prelude::*;
use serde_json::{json, Value};

use super::{register_language, LanguageSpec};
use crate::app::selftest::{err_text, settle, wait_until, Env, Report};
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::Conn;
use crate::features::designer::{self, DesignerPage};

pub const LANGUAGE: &str = "sql:postgres";

const USERS: &str = include_str!("samples/users.json");
const ORDERS: &str = include_str!("samples/orders.json");
const EVENTS: &str = include_str!("samples/events.json");
const EVENTS_2026: &str = include_str!("samples/events_2026.json");
const OBJECTS: &str = include_str!("samples/objects.json");
const PREVIEW: &str = include_str!("samples/preview.json");

/// 登记驱动界面与查询语言（启动时由 features::drivers::register_all 调用）。
pub fn register() {
    register_language(LANGUAGE, LanguageSpec { doc_view: "table", browse_template: Some(browse), ..Default::default() });
}

/// 同网页版：`SELECT * FROM "表" [WHERE 条件] LIMIT 100;`（控制台会话已按所选模式设好 search_path）。
pub fn browse(table: &str, filter: &str) -> String {
    let w = filter.trim();
    let cond = if w.is_empty() { String::new() } else { format!(" WHERE {w}") };
    format!("SELECT * FROM {}{cond} LIMIT 100;", quote_ident(table))
}

/// 标识符总是加双引号（同网页版 quoteIdent(…, 'postgres')）。
pub fn quote_ident(name: &str) -> String {
    format!("\"{}\"", name.replace('"', "\"\""))
}

// ================= 自测 =================

fn sample(text: &str) -> Value {
    serde_json::from_str(text).unwrap_or(Value::Null)
}

/// 样例页用的连接（不在任何工作空间里，页面不访问网络）。
fn sample_conn(env: &Env) -> Conn {
    Conn {
        id: "pg-selftest".into(),
        workspace_id: env.ws.clone(),
        name: "PostgreSQL 16".into(),
        driver: "postgres".into(),
        env: "dev".into(),
        access: "manage".into(),
        ..Default::default()
    }
}

/// 表达式默认值候选里的序列（样例模式 app 里不属于 identity 列的序列）。
fn sample_sequences() -> Vec<String> {
    api::arr(&sample(OBJECTS), "sequences")
        .iter()
        .filter(|s| !api::s(s, "detail").starts_with("identity"))
        .map(|s| api::s(s, "name").to_string())
        .collect()
}

/// 自测：写死数据的样例页（不联网）；设了 LEMI_SELFTEST_PG 时另连真库核对。
pub async fn selftest(rep: &mut Report, env: &Env) {
    language_check(rep);
    let conn = sample_conn(env);
    let seqs = sample_sequences();
    let win: gtk::Widget = env.main.window.clone().upcast();
    // 名称、表结构（None 为新建表）、分区、示例修改
    let pages: [(&str, Option<&str>, &str, &[&str]); 8] = [
        ("postgres-designer-columns", Some(USERS), "columns", &["users-columns"]),
        ("postgres-designer-identity", Some(ORDERS), "columns", &[]),
        ("postgres-designer-indexes", Some(USERS), "indexes", &["users-indexes"]),
        ("postgres-designer-constraints", Some(ORDERS), "constraints", &["orders-checks"]),
        ("postgres-designer-options", Some(USERS), "options", &[]),
        ("postgres-designer-partitioned", Some(EVENTS), "options", &[]),
        ("postgres-designer-partition-child", Some(EVENTS_2026), "options", &[]),
        ("postgres-designer-new", None, "columns", &["new-table"]),
    ];
    for (name, json, section, edits) in pages {
        let Some(page) = designer::open_sample("local", &conn, "app", json.map(sample), section, &seqs) else {
            rep.shot(name, &win, Some("designer did not open".into())).await;
            continue;
        };
        let p2 = page.clone();
        wait_until(5, move || p2.is_loaded()).await;
        for e in edits {
            page.sample_edit(e);
        }
        page.select_section(section);
        settle(&win, 700).await;
        rep.shot(name, &win, None).await;
        // 每张图只留当前这个样例标签
        close_tabs("designer-sample:");
    }

    // 列的「更多属性」气泡：orders.id 是 identity 列（序列参数 START WITH 1000 CACHE 20，只读）
    if let Some(page) = designer::open_sample("local", &conn, "app", Some(sample(ORDERS)), "columns", &seqs) {
        let p2 = page.clone();
        wait_until(5, move || p2.is_loaded()).await;
        settle(&win, 500).await;
        match page.sample_more(0) {
            Some(pop) => {
                settle(pop.upcast_ref(), 600).await;
                rep.shot("postgres-designer-column-more", &pop, None).await;
                pop.popdown();
            }
            None => rep.shot("postgres-designer-column-more", &win, Some("popover not found".into())).await,
        }
    }
    close_tabs("designer-sample:");

    // 表达式默认值的候选：常用函数与本模式序列的 nextval(…)（users.created 的默认值是 now()）
    if let Some(page) = designer::open_sample("local", &conn, "app", Some(sample(USERS)), "columns", &seqs) {
        let p2 = page.clone();
        wait_until(5, move || p2.is_loaded()).await;
        settle(&win, 500).await;
        match page.sample_default_menu(5) {
            Some(pop) => {
                settle(pop.upcast_ref(), 600).await;
                rep.shot("postgres-designer-default-menu", &pop, None).await;
                pop.popdown();
            }
            None => rep.shot("postgres-designer-default-menu", &win, Some("popover not found".into())).await,
        }
    }
    close_tabs("designer-sample:");

    // 草稿 → 请求体（不联网）：users 的三组示例修改合起来
    if let Some(page) = designer::open_sample("local", &conn, "app", Some(sample(USERS)), "columns", &seqs) {
        let p2 = page.clone();
        wait_until(5, move || p2.is_loaded()).await;
        for e in ["users-columns", "users-indexes", "users-checks"] {
            page.sample_edit(e);
        }
        rep.check("postgres-designer-payload", payload_check(&page.design_payload()));
        // 预览对话框：语句是服务端对这组修改生成的（samples/preview.json）
        let stmts: Vec<String> = api::arr(&sample(PREVIEW), "statements").iter().filter_map(|s| s.as_str().map(String::from)).collect();
        let dlg = page.sample_preview(&stmts);
        settle(dlg.upcast_ref(), 900).await;
        rep.shot("postgres-designer-preview", &dlg, if stmts.is_empty() { Some("no sample statements".into()) } else { None }).await;
        dlg.destroy();
    }
    close_tabs("designer-sample:");

    // 深色：索引页（标签、徽标、分隔线、下拉最多的一页），完了恢复原来的主题
    let theme = ctx().settings().get("theme").cloned().filter(|v| v.is_string()).unwrap_or_else(|| json!("system"));
    ctx().update_settings(json!({"theme": "dark"}));
    settle(&win, 1500).await;
    if let Some(page) = designer::open_sample("local", &conn, "app", Some(sample(USERS)), "indexes", &seqs) {
        let p2 = page.clone();
        wait_until(5, move || p2.is_loaded()).await;
        page.sample_edit("users-indexes");
        page.select_section("indexes");
        settle(&win, 700).await;
        rep.shot("postgres-designer-dark", &win, None).await;
    }
    close_tabs("designer-sample:");
    ctx().update_settings(json!({"theme": theme}));
    settle(&win, 1000).await;

    live(rep, env).await;
}

fn language_check(rep: &mut Report) {
    let r = match super::language(LANGUAGE) {
        Some(spec) => {
            let f = spec.browse_template;
            let a = f.map(|f| f("order \"items\"", " id > 10 ")).unwrap_or_default();
            let b = f.map(|f| f("users", "")).unwrap_or_default();
            if spec.doc_view == "table" && a == "SELECT * FROM \"order \"\"items\"\"\" WHERE id > 10 LIMIT 100;" && b == "SELECT * FROM \"users\" LIMIT 100;" {
                Ok(format!("{a} | {b}"))
            } else {
                Err(format!("doc_view={} browse={a} | {b}", spec.doc_view))
            }
        }
        None => Err(format!("{LANGUAGE} not registered")),
    };
    rep.check("postgres-language", r);
}

/// users 三组示例修改后的请求体：改名带原名、USING、新列与注释、新索引的方法 / INCLUDE / WHERE、锁定索引原样提交、
/// 检查约束（含 NOT VALID 的原文与标记）、表空间、CONCURRENTLY；serial 列按 identity 写法提交（服务端看到 nextval 默认值保持原样）。
fn payload_check(body: &Value) -> Result<String, String> {
    let d = &body["design"];
    let col = |n: &str| api::arr(d, "columns").iter().find(|c| api::s(c, "name") == n).cloned().unwrap_or(Value::Null);
    let ix = |n: &str| api::arr(d, "indexes").iter().find(|c| api::s(c, "name") == n).cloned().unwrap_or(Value::Null);
    let mut bad: Vec<&str> = Vec::new();
    let mut want = |ok: bool, what: &'static str| {
        if !ok {
            bad.push(what);
        }
    };
    want(api::s(&col("display_name"), "orig_name") == "name", "rename");
    want(api::s(&col("display_name"), "comment") == "名字", "comment kept");
    want(api::s(&col("price"), "type") == "numeric(12,2)" && api::s(&col("price"), "using") == "round(price, 2)", "using");
    want(col("nickname")["orig_name"] == json!("") && api::s(&col("nickname"), "comment") == "昵称", "new column");
    want(api::s(&col("id"), "identity") == "by default" && api::b(&col("id"), "auto_increment"), "serial id");
    want(api::s(&col("full_name"), "generated") == "stored", "generated kept");
    let n = ix("users_st_created_idx");
    want(n["include"] == json!(["email"]) && api::s(&n, "where") == "price > 0" && api::s(&n, "type") == "BTREE" && n["columns"] == json!(["st", "created"]), "new index");
    want(api::s(&ix("users_partial"), "definition").contains("INCLUDE (name)"), "locked partial index raw");
    want(api::s(&ix("users_brin"), "type") == "BRIN" && !api::s(&ix("users_brin"), "definition").is_empty(), "locked brin raw");
    want(api::s(&ix("users_hash"), "type") == "HASH" && ix("users_hash").get("definition").is_none(), "editable hash");
    let checks = api::arr(d, "checks");
    want(checks.len() == 3 && checks.iter().any(|k| api::s(k, "name") == "price_max" && api::b(k, "not_valid")), "checks");
    want(api::s(d, "tablespace") == "fast", "tablespace");
    want(api::b(d, "concurrently"), "concurrently");
    want(body.get("catalog").is_none() && api::s(body, "table") == "users", "body");
    if bad.is_empty() {
        Ok(format!("{} columns, {} indexes, {} checks", api::arr(d, "columns").len(), api::arr(d, "indexes").len(), checks.len()))
    } else {
        Err(format!("{}: {}", bad.join(", "), d))
    }
}

/// 移除键以 `prefix` 开头的标签（不确认）。
fn close_tabs(prefix: &str) {
    let Some(wb) = crate::app::workbench() else { return };
    for t in wb.tabs() {
        if t.key.starts_with(prefix) {
            wb.remove(&t.id);
        }
    }
}

/// LEMI_SELFTEST_PG：`postgres://用户:口令@主机:端口/库`（或 `主机:端口`，此时用户 postgres、口令取 LEMI_SELFTEST_PG_PASSWORD、库 app）。
fn live_params() -> Option<Value> {
    let spec = std::env::var("LEMI_SELFTEST_PG").ok().filter(|s| !s.trim().is_empty())?;
    let rest = spec.trim().trim_start_matches("postgres://").trim_start_matches("postgresql://");
    let (auth, rest) = match rest.rsplit_once('@') {
        Some((a, r)) => (Some(a), r),
        None => (None, rest),
    };
    let (hostport, db) = rest.split_once('/').unwrap_or((rest, "app"));
    let (host, port) = hostport.rsplit_once(':').unwrap_or((hostport, "5432"));
    let (user, password) = match auth {
        Some(a) => {
            let (u, p) = a.split_once(':').unwrap_or((a, ""));
            (u.to_string(), p.to_string())
        }
        None => ("postgres".to_string(), std::env::var("LEMI_SELFTEST_PG_PASSWORD").unwrap_or_default()),
    };
    Some(json!({"host": host, "port": port.parse::<i64>().unwrap_or(5432), "user": user, "password": password, "database": if db.is_empty() { "app" } else { db }}))
}

/// 连真库核对（开发时用）：读样例表的 TableInfo 存进输出目录（更新 samples 用）；没改动的草稿生成零条语句；
/// 示例修改生成的语句与 samples/preview.json 一致；identity、校验约束、新建表各生成预期的语句。
async fn live(rep: &mut Report, env: &Env) {
    let Some(params) = live_params() else {
        rep.skip("postgres-live", "LEMI_SELFTEST_PG not set");
        return;
    };
    let server = env.server.clone();
    let body = json!({"name": "PostgreSQL 16 自测", "driver": "postgres", "params": params});
    let id = match api::post(&server, &format!("/workspaces/{}/connections", api::enc(&env.ws)), body).await {
        Ok(v) => api::s(v.get("connection").unwrap_or(&v), "id").to_string(),
        Err(e) => {
            rep.check("postgres-live-connect", Err(err_text(e)));
            return;
        }
    };
    ctx().invalidate_conns(&server);
    let conn = match ctx().conn_fetch(&server, &id).await {
        Ok(c) => c,
        Err(e) => {
            rep.check("postgres-live-connect", Err(err_text(e)));
            return;
        }
    };
    rep.check("postgres-live-connect", Ok(id.clone()));
    let win: gtk::Widget = env.main.window.clone().upcast();
    for t in ["users", "orders", "events", "events_2026", "events_2027"] {
        let path = format!("/connections/{}/databases/app/tables/{t}", api::enc(&id));
        match api::get(&server, &path).await {
            Ok(v) => {
                let _ = std::fs::write(rep.out.join(format!("pg-live-{t}.json")), serde_json::to_vec_pretty(&v).unwrap_or_default());
            }
            Err(e) => {
                rep.check(&format!("postgres-live-table-{t}"), Err(err_text(e)));
                continue;
            }
        }
        let Some(page) = open_live(&server, &conn, t).await else { continue };
        let r = page.preview_statements().await.and_then(|s| if s.is_empty() { Ok("no statements".into()) } else { Err(s.join("; ")) });
        rep.check(&format!("postgres-live-noop-{t}"), r);
    }
    close_conn_tabs(&id);
    // users：示例修改 → 与 samples/preview.json 相同的语句
    if let Some(page) = open_live(&server, &conn, "users").await {
        for e in ["users-columns", "users-indexes", "users-checks"] {
            page.sample_edit(e);
        }
        let want: Vec<String> = api::arr(&sample(PREVIEW), "statements").iter().filter_map(|s| s.as_str().map(String::from)).collect();
        let r = match page.preview_statements().await {
            Ok(s) => {
                let _ = std::fs::write(rep.out.join("pg-live-preview.json"), serde_json::to_vec_pretty(&json!({"table": "users", "statements": s})).unwrap_or_default());
                if s == want {
                    Ok(format!("{} statements", s.len()))
                } else {
                    Err(s.join("\n"))
                }
            }
            Err(e) => Err(e),
        };
        rep.check("postgres-live-preview", r);
        page.select_section("columns");
        settle(&win, 800).await;
        rep.shot("postgres-designer-live", &win, None).await;
    }
    // orders：identity 方式互换与自增起点、校验 NOT VALID 的约束、新增检查约束
    if let Some(page) = open_live(&server, &conn, "orders").await {
        for e in ["orders-identity", "orders-validate", "orders-checks"] {
            page.sample_edit(e);
        }
        let r = page.preview_statements().await.and_then(|s| {
            let all = s.join("\n");
            let need = [
                "ALTER COLUMN \"id\" SET GENERATED ALWAYS",
                "ALTER COLUMN \"ref_no\" SET GENERATED BY DEFAULT",
                "VALIDATE CONSTRAINT \"total_cap\"",
                "ADD CONSTRAINT \"total_scale\" CHECK (scale(total) <= 2)",
                "RESTART WITH 5000",
            ];
            let miss: Vec<&str> = need.iter().copied().filter(|n| !all.contains(n)).collect();
            if miss.is_empty() && !all.contains("DROP CONSTRAINT") {
                Ok(format!("{} statements", s.len()))
            } else {
                Err(format!("missing {miss:?} in: {all}"))
            }
        });
        rep.check("postgres-live-orders", r);
    }
    // 新建表：identity ALWAYS、检查约束、序列默认值
    if let Some(page) = designer::open_page(&server, &conn, "", "app", "") {
        let p2 = page.clone();
        wait_until(10, move || p2.is_loaded()).await;
        page.sample_edit("new-table");
        let r = page.preview_statements().await.and_then(|s| {
            let all = s.join("\n");
            if all.contains("CREATE TABLE \"app\".\"invoices\"")
                && all.contains("GENERATED ALWAYS AS IDENTITY")
                && all.contains("CONSTRAINT \"amount_pos\" CHECK (amount >= 0)")
                && all.contains("nextval('app.counter'::regclass)")
            {
                Ok(format!("{} statements", s.len()))
            } else {
                Err(all)
            }
        });
        rep.check("postgres-live-new", r);
    }
    close_conn_tabs(&id);
    let _ = api::del(&server, &format!("/connections/{}", api::enc(&id))).await;
    ctx().invalidate_conns(&server);
}

/// 移除某个连接的全部标签（不确认）。
fn close_conn_tabs(conn_id: &str) {
    let Some(wb) = crate::app::workbench() else { return };
    for t in wb.tabs() {
        if t.page.conn_id() == conn_id {
            wb.remove(&t.id);
        }
    }
}

async fn open_live(server: &str, conn: &Conn, table: &str) -> Option<Rc<DesignerPage>> {
    let page = designer::open_page(server, conn, "", "app", table)?;
    let p2 = page.clone();
    wait_until(15, move || p2.is_loaded()).await;
    Some(page)
}
