//! 智能体的浏览器端工具（spec §16.5.1、§24.6）：服务器经 `server.event` 发来 `client_call`，这里在主工作区执行，
//! 用 `client_result` 回传。四个工具：打开表格、在控制台执行、改视图、读视图。权限与审批在服务端先做完；
//! `visible_connections` 之外的连接一律拒绝；没有审批过的写语句在这里请用户确认（生产连接醒目提示）。

use std::rc::Rc;

use gtk::glib;
use serde_json::{json, Value};

use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::rpc::call;
use crate::core::tr;
use crate::features::console::ConsolePage;
use crate::features::table::TablePage;
use crate::trf;
use crate::widgets::dialogs;

const MAX_ROWS: usize = 100;
const SAMPLE_ROWS: usize = 20;

pub fn on_client_call(server: &str, d: Value) {
    let server = server.to_string();
    glib::spawn_future_local(async move {
        let id = api::s(&d, "id").to_string();
        let tool = api::s(&d, "tool").to_string();
        let args = d.get("args").cloned().unwrap_or_else(|| json!({}));
        let result = match tool.as_str() {
            "workspace_open_table" => open_table(&server, &args).await,
            "workspace_run_sql" => run_sql(&server, &args).await,
            "workspace_update_view" => update_view(&server, &args).await,
            "workspace_read_view" => read_view(&server, &args).await,
            _ => {
                let _ = call("client_result", json!({"server": server, "id": id, "error": format!("unknown tool {tool}")})).await;
                return;
            }
        };
        let r = match result {
            Ok(v) => v,
            Err(e) => json!({"error": e}),
        };
        let _ = call("client_result", json!({"server": server, "id": id, "result": r})).await;
    });
}

fn check_visible(conn_id: &str, args: &Value) -> Result<(), String> {
    if let Some(v) = args.get("visible_connections").and_then(Value::as_array) {
        if conn_id.is_empty() || !v.iter().any(|x| x.as_str() == Some(conn_id)) {
            return Err(tr("wstools.notVisible"));
        }
    }
    Ok(())
}

async fn conn_of(server: &str, args: &Value) -> Result<crate::core::model::Conn, String> {
    let id = api::s(args, "connection_id");
    if id.is_empty() {
        return Err(tr("wstools.badArgs"));
    }
    check_visible(id, args)?;
    ctx().conn_fetch(server, id).await.map_err(|_| trf!("wstools.noConn", id = id))
}

fn strs(v: &Value, k: &str) -> Option<Vec<String>> {
    v.get(k).and_then(Value::as_array).map(|a| a.iter().filter_map(|x| x.as_str().map(String::from)).collect())
}

fn find_tab_id(page: &Rc<dyn crate::app::workbench::TabPage>) -> String {
    crate::app::workbench().and_then(|wb| wb.tabs().into_iter().find(|t| Rc::ptr_eq(&t.page, page)).map(|t| t.id.clone())).unwrap_or_default()
}

async fn open_table(server: &str, args: &Value) -> Result<Value, String> {
    let c = conn_of(server, args).await?;
    let table = api::s(args, "table");
    if table.is_empty() {
        return Err(tr("wstools.badArgs"));
    }
    let db = {
        let d = api::s(args, "db");
        if d.is_empty() && c.driver == "sqlite" {
            "main".to_string()
        } else {
            d.to_string()
        }
    };
    let mut params = json!({});
    if let Some(w) = args.get("where").and_then(Value::as_str) {
        params["where"] = json!(w);
    }
    if let Some(o) = args.get("order_by").and_then(Value::as_str) {
        params["order_by"] = json!(o);
    }
    if let Some(cols) = args.get("columns") {
        params["columns"] = cols.clone();
    }
    // 已有标签：有未提交的修改且要改条件时拒绝
    let key = format!("table:{server}:{}:{db}:{table}", c.id);
    if let Some(ex) = crate::app::workbench().and_then(|wb| wb.find_key(&key)) {
        if let Some(p) = ex.page.as_any().downcast_ref::<TablePage>() {
            let st = ex.page.read_state(1);
            let changing = args.get("where").map(|w| w != st.get("where").unwrap_or(&Value::Null)).unwrap_or(false) || args.get("order_by").map(|o| o != st.get("order_by").unwrap_or(&Value::Null)).unwrap_or(false);
            if changing && api::i(&st, "pending_changes") > 0 {
                return Err(trf!("wstools.pending", n = api::i(&st, "pending_changes")));
            }
            let _ = p;
        }
    }
    let page = crate::features::table::open(server, &c, &db, table, &params, true).ok_or_else(|| tr("wstools.tabClosed"))?;
    page.wait_loaded().await;
    let want = strs(args, "columns");
    let mut out = page.summary(want.as_deref());
    let dyn_page: Rc<dyn crate::app::workbench::TabPage> = page.clone();
    out["tab_id"] = json!(find_tab_id(&dyn_page));
    Ok(out)
}

/// 粗分一条语句是不是只读（只用于这里的确认提示；真正的只读强制在数据库会话层）。宁可把只读误判成写入。
fn is_read_only(sql: &str) -> bool {
    let mut s = sql.trim_start();
    loop {
        if let Some(rest) = s.strip_prefix("--").or_else(|| s.strip_prefix('#')) {
            s = rest.split_once('\n').map(|x| x.1).unwrap_or("").trim_start();
            continue;
        }
        if s.starts_with("/*") && !s.starts_with("/*!") {
            s = s.split_once("*/").map(|x| x.1).unwrap_or("").trim_start();
            continue;
        }
        break;
    }
    let lower = s.to_lowercase();
    let kw: String = lower.chars().take_while(|c| c.is_ascii_alphabetic()).collect();
    let risky = lower.contains(" into outfile") || lower.contains(" into dumpfile") || lower.contains(" for update") || lower.contains("lock in share mode");
    match kw.as_str() {
        "with" => !risky && !["insert", "update", "delete", "replace", "merge"].iter().any(|w| lower.split(|c: char| !c.is_alphanumeric() && c != '_').any(|t| t == *w)),
        "select" => !risky,
        "pragma" => !lower.contains('='),
        "show" | "describe" | "desc" | "explain" | "values" | "table" | "use" | "help" => true,
        _ => false,
    }
}

async fn run_sql(server: &str, args: &Value) -> Result<Value, String> {
    let c = conn_of(server, args).await?;
    let sql = api::s(args, "sql").to_string();
    if sql.trim().is_empty() {
        return Err(tr("wstools.badArgs"));
    }
    let language = ctx().driver(server, &c.driver).map(|d| d.language()).unwrap_or_else(|| format!("sql:{}", c.driver));
    let stmts: Vec<String> = match call("lang.split", json!({"language": language, "text": sql})).await {
        Ok(v) => api::arr(&v, "statements").iter().map(|s| api::s(s, "text").to_string()).collect(),
        Err(_) => sql.split(';').map(|s| s.to_string()).filter(|s| !s.trim().is_empty()).collect(),
    };
    let writes: Vec<&String> = stmts.iter().filter(|s| !is_read_only(s)).collect();
    let approved = api::b(args, "approved") || api::b(args, "confirmed");
    if !writes.is_empty() && !approved {
        let preview = writes.iter().map(|s| s.trim()).collect::<Vec<_>>().join(";\n");
        let preview = if preview.chars().count() > 800 { format!("{}…", preview.chars().take(800).collect::<String>()) } else { preview };
        let title = if c.is_prod() { trf!("wstools.confirmProdTitle", name = c.name) } else { trf!("wstools.confirmTitle", name = c.name) };
        let ok = dialogs::confirm(None, &title, &format!("{}\n\n{preview}", trf!("wstools.confirmHint", n = writes.len())), &tr("wstools.run"), true).await;
        if !ok {
            return Err(tr("wstools.rejected"));
        }
    }
    let page: Rc<ConsolePage> = crate::features::console::open_ex(server, &c, api::s(args, "db"), &sql, true, api::s(args, "title"), false).ok_or_else(|| tr("wstools.tabClosed"))?;
    let mut out = page.tool_run(&sql).await;
    let dyn_page: Rc<dyn crate::app::workbench::TabPage> = page.clone();
    out["tab_id"] = json!(find_tab_id(&dyn_page));
    Ok(out)
}

async fn update_view(server: &str, args: &Value) -> Result<Value, String> {
    let wb = crate::app::workbench().ok_or_else(|| tr("wstools.noTab"))?;
    let tab = match args.get("tab_id").and_then(Value::as_str).filter(|s| !s.is_empty()) {
        Some(id) => wb.find(id),
        None => wb.active(),
    }
    .ok_or_else(|| tr("wstools.noTab"))?;
    if tab.page.server() != server {
        return Err(tr("wstools.notVisible"));
    }
    check_visible(&tab.page.conn_id(), args)?;
    let page = tab.page.as_any().downcast_ref::<TablePage>().and_then(|p| p.rc()).ok_or_else(|| tr("wstools.notTable"))?;
    let st = tab.page.read_state(1);
    let row = args.get("goto_row").or_else(|| args.get("scroll_to_row")).and_then(Value::as_i64);
    let r = row.map(|r| (r - 1 - api::i(&st, "offset")).max(0) as usize);
    wb.activate(&tab.id);
    tab.from_ai.set(true);
    crate::app::refresh_tabs();
    let w = args.get("where").and_then(Value::as_str).map(String::from);
    let o = args.get("order_by").and_then(Value::as_str).map(String::from);
    page.update(w, o, r).await?;
    let want = strs(args, "columns");
    if let Some(cols) = &want {
        page.show_columns(cols);
    }
    let mut out = page.summary(want.as_deref());
    out["tab_id"] = json!(tab.id);
    Ok(out)
}

async fn read_view(server: &str, args: &Value) -> Result<Value, String> {
    let wb = crate::app::workbench().ok_or_else(|| tr("wstools.noTab"))?;
    let tab = match args.get("tab_id").and_then(Value::as_str).filter(|s| !s.is_empty()) {
        Some(id) => wb.find(id),
        None => wb.active(),
    };
    let Some(tab) = tab else { return Ok(json!({"tab_id": Value::Null, "kind": Value::Null, "error": tr("wstools.noTab")})) };
    let conn = tab.page.conn_id();
    let base = json!({"tab_id": tab.id, "kind": tab.page.kind(), "title": tab.page.title(), "connection_id": conn, "db": tab.page.db()});
    if tab.page.server() != server || check_visible(&conn, args).is_err() {
        let mut b = base;
        b["error"] = json!(tr("wstools.notVisible"));
        return Ok(b);
    }
    let max = args.get("max_rows").and_then(Value::as_u64).map(|n| (n as usize).clamp(1, MAX_ROWS)).unwrap_or(SAMPLE_ROWS);
    let mut st = tab.page.read_state(max);
    if let Some(o) = st.as_object_mut() {
        o.insert("tab_id".into(), json!(tab.id));
        // 选区：行号换成表格里显示的序号（从 1 开始，含翻页偏移）
        if let Some(sel) = o.get("selection").cloned() {
            let offset = o.get("offset").and_then(Value::as_i64).unwrap_or(0);
            let rows: Vec<i64> = sel.get("row_index").and_then(Value::as_array).map(|a| a.iter().filter_map(Value::as_i64).map(|r| r + offset + 1).take(max).collect()).unwrap_or_default();
            let cols: Vec<String> = strs(&sel, "columns").unwrap_or_default();
            let vals: Vec<Vec<String>> = sel.get("rows").and_then(Value::as_array).map(|a| a.iter().take(max).map(|r| r.as_array().map(|x| x.iter().map(crate::core::model::value_text).collect()).unwrap_or_default()).collect()).unwrap_or_default();
            let mut cells = Vec::new();
            for (i, r) in vals.iter().enumerate() {
                for (j, v) in r.iter().enumerate() {
                    cells.push(json!([rows.get(i), cols.get(j), v]));
                }
            }
            o.insert("selection".into(), json!({"rows": rows, "columns": cols, "cells": cells}));
        }
    }
    Ok(st)
}
