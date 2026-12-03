//! 监控页的自测（ONLY=monitor）：示例 SQLite 连接的各分区截图；设置了环境变量时再连测试库——
//! `LEMI_SELFTEST_MYSQL` 截 MySQL 专门页面，`LEMI_SELFTEST_PG` 截 PostgreSQL 的通用监控（按分区元数据渲染）。
//! 变量格式 `主机:端口:用户:口令`（口令里不能有冒号），没设置时这些项记为跳过。
//! 这里的连接、执行 SQL 等小工具账号页（accounts）的自测也用。

use std::cell::RefCell;
use std::collections::HashMap;
use std::rc::Rc;
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::{open_page, MonitorPage};
use crate::app::selftest::{err_text, settle, wait_until, Env, Report};
use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::Conn;

/// 测试库的地址与账号。
#[derive(Clone, Debug)]
pub struct DbSpec {
    pub host: String,
    pub port: u16,
    pub user: String,
    pub password: String,
}

/// 读环境变量 `主机:端口:用户:口令`。
pub fn spec(var: &str) -> Option<DbSpec> {
    let v = std::env::var(var).ok().filter(|v| !v.trim().is_empty())?;
    let mut it = v.trim().splitn(4, ':');
    let host = it.next()?.to_string();
    let port = it.next()?.parse().ok()?;
    let user = it.next()?.to_string();
    let password = it.next().unwrap_or("").to_string();
    Some(DbSpec { host, port, user, password })
}

thread_local! {
    static CONNS: RefCell<HashMap<String, Conn>> = RefCell::new(HashMap::new());
}

/// 在示例工作空间里建一个测试库连接（同一驱动只建一次）。
pub async fn test_conn(env: &Env, driver: &str, spec: &DbSpec) -> Result<Conn, String> {
    if let Some(c) = CONNS.with(|m| m.borrow().get(driver).cloned()) {
        return Ok(c);
    }
    let name = match driver {
        "mysql" => "MySQL 8.4",
        "postgres" => "PostgreSQL 16",
        other => other,
    };
    let mut params = json!({"host": spec.host, "port": spec.port, "user": spec.user, "password": spec.password});
    if driver == "postgres" {
        params["database"] = json!("postgres");
        params["application_name"] = json!("Lemi");
    }
    let body = json!({"name": name, "driver": driver, "params": params});
    let v = api::post(&env.server, &format!("/workspaces/{}/connections", api::enc(&env.ws)), body).await.map_err(err_text)?;
    let view = v.get("connection").cloned().unwrap_or(v);
    let c: Conn = serde_json::from_value(view).map_err(|e| e.to_string())?;
    if c.id.is_empty() {
        return Err("connection has no id".into());
    }
    ctx().invalidate_conns(&env.server);
    let _ = ctx().load_conns(&env.server, &env.ws).await;
    env.main.sidebar.explorer.reload_workspace(&env.server, &env.ws);
    CONNS.with(|m| m.borrow_mut().insert(driver.to_string(), c.clone()));
    Ok(c)
}

/// 开一个会话执行 SQL（可多条），关掉会话；任何一条出错返回错误。
pub async fn exec(server: &str, conn: &Conn, db: &str, sql: &str) -> Result<Value, String> {
    let s = api::post(server, &format!("/connections/{}/sessions", api::enc(&conn.id)), json!({"db": db})).await.map_err(err_text)?;
    let sid = api::s(&s, "id").to_string();
    let r = api::post(server, &format!("/sessions/{}/execute", api::enc(&sid)), json!({"text": sql, "max_rows": 100})).await;
    let _ = api::del(server, &format!("/sessions/{}", api::enc(&sid))).await;
    let v = r.map_err(err_text)?;
    for res in api::arr(&v, "results") {
        let e = api::s(res, "error");
        if !e.is_empty() {
            return Err(format!("{}: {e}", api::s(res, "statement").chars().take(80).collect::<String>()));
        }
    }
    Ok(v)
}

/// 在后台执行（不等结果；例如一条长时间的 SLEEP，让进程列表里有正在执行的语句）。
pub fn spawn_exec(server: &str, conn: &Conn, db: &str, sql: &str) {
    let (server, conn, db, sql) = (server.to_string(), conn.clone(), db.to_string(), sql.to_string());
    glib::spawn_future_local(async move {
        let _ = exec(&server, &conn, &db, &sql).await;
    });
}

/// 打开分区并等第一次取数完成。
async fn show(page: &Rc<MonitorPage>, env: &Env, section: &str, extra_ms: u64) -> bool {
    page.select(section);
    let p = page.clone();
    let ok = wait_until(20, move || p.current_loaded()).await;
    settle(env.main.window.upcast_ref(), 500 + extra_ms).await;
    ok
}

async fn wait_samples(page: &Rc<MonitorPage>, n: usize, secs: u64) -> bool {
    let p = page.clone();
    wait_until(secs, move || p.current_samples() >= n).await
}

/// 临时切到深色截一张，再恢复原来的外观设置。
async fn dark_shot(rep: &mut Report, env: &Env, name: &str) {
    let before = ctx().setting_str("theme", "system");
    ctx().update_settings(json!({"theme": "dark"}));
    settle(env.main.window.upcast_ref(), 1800).await;
    rep.shot(name, &env.main.window, None).await;
    ctx().update_settings(json!({"theme": before}));
    settle(env.main.window.upcast_ref(), 1200).await;
}

pub async fn run(rep: &mut Report, env: &Env) {
    sqlite(rep, env).await;
    match spec("LEMI_SELFTEST_MYSQL") {
        Some(s) => mysql(rep, env, &s).await,
        None => rep.skip("monitor-mysql", "LEMI_SELFTEST_MYSQL not set"),
    }
    match spec("LEMI_SELFTEST_PG") {
        Some(s) => postgres(rep, env, &s).await,
        None => rep.skip("monitor-generic", "LEMI_SELFTEST_PG not set"),
    }
}

/// 示例 SQLite 连接：文件状态、编译选项、表大小。
async fn sqlite(rep: &mut Report, env: &Env) {
    let Some(page) = open_page(&env.server, &env.conn, "status") else {
        rep.check("monitor-sqlite", Err("monitor tab did not open".into()));
        return;
    };
    let ids = page.section_ids();
    rep.check("monitor.sqlite.sections", if ids == ["status", "variables", "tables"] { Ok(ids.join(",")) } else { Err(format!("unexpected sections {ids:?}")) });
    for (sec, name) in [("status", "monitor-sqlite-file"), ("variables", "monitor-sqlite-compile"), ("tables", "monitor-sqlite-tables")] {
        let ok = show(&page, env, sec, 300).await;
        rep.shot(name, &env.main.window, if ok { None } else { Some(format!("section {sec} did not load")) }).await;
    }
    // 标签恢复参数
    let p = page.persist();
    rep.check(
        "monitor.persist",
        if api::s(&p, "kind") == "monitor" && api::s(&p, "connection_id") == env.conn.id && api::s(&p, "section") == "tables" && api::s(&p, "server") == env.server {
            Ok(p.to_string())
        } else {
            Err(p.to_string())
        },
    );
    show(&page, env, "status", 0).await;
    dark_shot(rep, env, "monitor-sqlite-file-dark").await;
}

/// MySQL 专门页面：进程、状态曲线、变量、表大小、慢查询。
async fn mysql(rep: &mut Report, env: &Env, spec: &DbSpec) {
    let conn = match test_conn(env, "mysql", spec).await {
        Ok(c) => c,
        Err(e) => {
            rep.check("monitor-mysql.connection", Err(e));
            return;
        }
    };
    // 一条长时间运行的语句（进程列表里能看到耗时与颜色），之后用它测试「杀查询」
    spawn_exec(&env.server, &conn, "", "SELECT SLEEP(90) AS lemi_selftest_sleep");
    let seed = "DROP DATABASE IF EXISTS lemi_demo;\n\
        CREATE DATABASE lemi_demo;\n\
        CREATE TABLE lemi_demo.customers (id INT PRIMARY KEY AUTO_INCREMENT, name VARCHAR(64) NOT NULL, city VARCHAR(32), created_at DATETIME DEFAULT CURRENT_TIMESTAMP, KEY idx_city (city));\n\
        CREATE TABLE lemi_demo.orders (id INT PRIMARY KEY AUTO_INCREMENT, customer_id INT NOT NULL, status VARCHAR(16) NOT NULL, total DECIMAL(10,2) NOT NULL, note TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, KEY idx_customer (customer_id), KEY idx_status (status));\n\
        SET SESSION cte_max_recursion_depth = 100000;\n\
        INSERT INTO lemi_demo.customers (name, city) WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 3000) SELECT CONCAT('Customer ', n), ELT(1 + n % 5, 'Beijing', 'Shanghai', 'Shenzhen', 'Hangzhou', 'Chengdu') FROM seq;\n\
        INSERT INTO lemi_demo.orders (customer_id, status, total, note) WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM seq WHERE n < 40000) SELECT 1 + n % 3000, ELT(1 + n % 4, 'paid', 'shipped', 'pending', 'refunded'), (n % 997) * 1.25, REPEAT('lemi ', 40) FROM seq;\n\
        ANALYZE TABLE lemi_demo.customers, lemi_demo.orders;\n\
        SELECT c.city, COUNT(*) AS orders, SUM(o.total) AS revenue FROM lemi_demo.orders o JOIN lemi_demo.customers c ON c.id = o.customer_id GROUP BY c.city ORDER BY revenue DESC;\n\
        SELECT status, AVG(total) FROM lemi_demo.orders GROUP BY status;";
    let r = exec(&env.server, &conn, "", seed).await;
    rep.check("monitor-mysql.seed", r.map(|_| "lemi_demo".to_string()));
    let Some(page) = open_page(&env.server, &conn, "processes") else {
        rep.check("monitor-mysql", Err("monitor tab did not open".into()));
        return;
    };
    let ids = page.section_ids();
    rep.check("monitor.mysql.sections", if ids == ["processes", "status", "variables", "tables", "slow"] { Ok(ids.join(",")) } else { Err(format!("unexpected sections {ids:?}")) });
    // 等 SLEEP 跑过 5 秒（耗时列显示警示色），期间进程列表自动刷新
    let ok = show(&page, env, "processes", 6500).await;
    rep.shot("monitor-mysql-processes", &env.main.window, if ok { None } else { Some("processes did not load".into()) }).await;
    // 杀查询（与界面菜单走同一个接口）
    let r = match api::get(&env.server, &format!("/connections/{}/monitor/processes", api::enc(&conn.id))).await {
        Ok(v) => match api::arr(&v, "data").iter().find(|p| api::s(p, "info").contains("lemi_selftest_sleep") && !api::s(p, "info").contains("PROCESSLIST")) {
            Some(p) => {
                let id = super::format::text(p.get("id").unwrap_or(&Value::Null));
                api::post(&env.server, &format!("/connections/{}/monitor/kill", api::enc(&conn.id)), json!({"id": id, "query_only": true})).await.map(|_| format!("killed query {id}")).map_err(err_text)
            }
            None => Err("the SLEEP query is not in the process list".into()),
        },
        Err(e) => Err(err_text(e)),
    };
    rep.check("monitor.kill", r);
    // 状态：等 4 次取样（每 5 秒一次），期间造一些查询
    page.select("status");
    for _ in 0..3 {
        spawn_exec(&env.server, &conn, "lemi_demo", &"SELECT COUNT(*) FROM orders WHERE customer_id = 7;\n".repeat(40));
        glib::timeout_future(Duration::from_millis(3000)).await;
    }
    let ok = wait_samples(&page, 4, 30).await;
    settle(env.main.window.upcast_ref(), 600).await;
    rep.shot("monitor-mysql-status", &env.main.window, if ok { None } else { Some(format!("only {} samples", page.current_samples())) }).await;
    // 深色（在悬停之前截：模拟的悬停没有办法撤掉，之后的截图里会一直留着提示框）
    dark_shot(rep, env, "monitor-mysql-status-dark").await;
    // 悬停：网络流量卡片上的竖直指示线与两条曲线的提示
    let hovered = page.hover_chart(4);
    settle(env.main.window.upcast_ref(), 400).await;
    rep.shot("monitor-mysql-status-hover", &env.main.window, if hovered { None } else { Some("the chart has no axis tips to hover".into()) }).await;
    // 同一组样本的数据表视图
    let toggle = |label: &str| crate::app::selftest::find_all::<gtk::ToggleButton>(env.main.window.upcast_ref()).into_iter().find(|b| b.is_mapped() && b.label().as_deref() == Some(label));
    if let Some(b) = toggle(&crate::core::tr("monitor.viewTable")) {
        b.set_active(true);
        settle(env.main.window.upcast_ref(), 500).await;
        rep.shot("monitor-mysql-status-table", &env.main.window, None).await;
        if let Some(c) = toggle(&crate::core::tr("monitor.viewChart")) {
            c.set_active(true);
        }
    } else {
        rep.check("monitor-mysql-status-table", Err("view switch not found".into()));
    }
    for (sec, name) in [("variables", "monitor-mysql-variables"), ("tables", "monitor-mysql-sizes"), ("slow", "monitor-mysql-slow")] {
        let ok = show(&page, env, sec, 300).await;
        rep.shot(name, &env.main.window, if ok { None } else { Some(format!("section {sec} did not load")) }).await;
    }
}

/// PostgreSQL：通用监控（会话、状态指标、设置、表大小、慢查询）。
async fn postgres(rep: &mut Report, env: &Env, spec: &DbSpec) {
    let conn = match test_conn(env, "postgres", spec).await {
        Ok(c) => c,
        Err(e) => {
            rep.check("monitor-generic.connection", Err(e));
            return;
        }
    };
    spawn_exec(&env.server, &conn, "", "SELECT pg_sleep(90) AS lemi_selftest_sleep");
    let seed = "DROP TABLE IF EXISTS demo_orders;\n\
        DROP TABLE IF EXISTS demo_customers;\n\
        CREATE TABLE demo_customers (id int PRIMARY KEY, name text NOT NULL, city text);\n\
        CREATE TABLE demo_orders (id bigint PRIMARY KEY, customer_id int NOT NULL REFERENCES demo_customers(id), status text NOT NULL, total numeric(10,2) NOT NULL, note text, created_at timestamptz DEFAULT now());\n\
        INSERT INTO demo_customers SELECT g, 'Customer ' || g, (ARRAY['Beijing','Shanghai','Shenzhen','Hangzhou','Chengdu'])[1 + g % 5] FROM generate_series(1, 3000) g;\n\
        INSERT INTO demo_orders (id, customer_id, status, total, note) SELECT g, 1 + g % 3000, (ARRAY['paid','shipped','pending','refunded'])[1 + g % 4], (g % 997) * 1.25, repeat('lemi ', 40) FROM generate_series(1, 40000) g;\n\
        CREATE INDEX demo_orders_customer ON demo_orders (customer_id);\n\
        ANALYZE demo_customers;\n\
        ANALYZE demo_orders;\n\
        SELECT c.city, count(*), sum(o.total) FROM demo_orders o JOIN demo_customers c ON c.id = o.customer_id GROUP BY c.city ORDER BY 3 DESC;";
    let r = exec(&env.server, &conn, "", seed).await;
    rep.check("monitor-generic.seed", r.map(|_| "demo_orders".to_string()));
    // 慢查询需要 pg_stat_statements（测试库启动时加载并在 postgres 库里建好扩展）
    let stmts = exec(&env.server, &conn, "", "SELECT count(*) FROM pg_stat_statements").await.is_ok();
    let Some(page) = open_page(&env.server, &conn, "") else {
        rep.check("monitor-generic", Err("monitor tab did not open".into()));
        return;
    };
    let p = page.clone();
    wait_until(15, move || !p.section_ids().is_empty()).await;
    let ids = page.section_ids();
    rep.check("monitor.generic.sections", if ids.len() >= 4 && ids.contains(&"processes".to_string()) { Ok(ids.join(",")) } else { Err(format!("unexpected sections {ids:?}")) });
    let ok = show(&page, env, "processes", 2000).await;
    rep.shot("monitor-generic-processes", &env.main.window, if ok { None } else { Some("processes did not load".into()) }).await;
    // 取消查询（行动作）
    let r = match api::get(&env.server, &format!("/connections/{}/monitor/processes", api::enc(&conn.id))).await {
        Ok(v) => {
            let rows = v.get("data").map(|d| api::arr(d, "rows").to_vec()).unwrap_or_default();
            match rows.iter().find(|p| api::s(p, "info").contains("lemi_selftest_sleep") && !api::s(p, "info").contains("pg_stat_activity")) {
                Some(p) => {
                    let id = super::format::text(p.get("id").unwrap_or(&Value::Null));
                    api::post(&env.server, &format!("/connections/{}/monitor/action", api::enc(&conn.id)), json!({"section": "processes", "action": "cancel", "id": id}))
                        .await
                        .map(|_| format!("canceled {id}"))
                        .map_err(err_text)
                }
                None => Err("pg_sleep is not in the session list".into()),
            }
        }
        Err(e) => Err(err_text(e)),
    };
    rep.check("monitor.action", r);
    page.select("status");
    for _ in 0..3 {
        spawn_exec(&env.server, &conn, "", &"SELECT count(*) FROM demo_orders WHERE customer_id = 7;\n".repeat(40));
        glib::timeout_future(Duration::from_millis(3000)).await;
    }
    let ok = wait_samples(&page, 4, 30).await;
    settle(env.main.window.upcast_ref(), 600).await;
    rep.shot("monitor-generic-status", &env.main.window, if ok { None } else { Some(format!("only {} samples", page.current_samples())) }).await;
    let hovered = page.hover_chart(0);
    settle(env.main.window.upcast_ref(), 400).await;
    rep.shot("monitor-generic-status-hover", &env.main.window, if hovered { None } else { Some("the chart has no axis tips to hover".into()) }).await;
    for (sec, name) in [("variables", "monitor-generic-variables"), ("sizes", "monitor-generic-sizes"), ("slow", "monitor-generic-slow")] {
        if !ids.iter().any(|i| i == sec) {
            rep.skip(name, "section not offered");
            continue;
        }
        if sec == "slow" && !stmts {
            rep.skip(name, "pg_stat_statements is not available on the test server");
            continue;
        }
        let ok = show(&page, env, sec, 300).await;
        rep.shot(name, &env.main.window, if ok { None } else { Some(format!("section {sec} did not load")) }).await;
    }
}
