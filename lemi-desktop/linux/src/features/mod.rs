//! 各功能页：服务器与登录、对象树、连接、控制台、表格、设计器、DDL、ER 图、导入导出、AI 面板、设置，
//! 以及备份、健康、通知、定时任务、监控、数据库账号、报告与设置窗口里的账号、空间、实例管理页。

pub mod about;
pub mod accounts;
pub mod admin;
pub mod agent;
pub mod backup;
pub mod connection;
pub mod console;
pub mod dataio;
pub mod ddl;
pub mod designer;
pub mod drivers;
pub mod erd;
pub mod explorer;
pub mod health;
pub mod monitor;
pub mod notify;
pub mod reports;
pub mod servers;
pub mod settings;
pub mod table;
pub mod tasks;

use gtk::glib;
use serde_json::Value;

use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::Conn;
use crate::core::tr;
use crate::widgets::util;

/// 恢复上次打开的标签（`persist()` 的内容）。
pub fn open_persisted(t: &Value) {
    let kind = api::s(t, "kind").to_string();
    // 不属于某个连接的标签由各模块自己恢复
    match kind.as_str() {
        "backups" => return backup::open_persisted(t),
        "health" => return health::open_persisted(t),
        "tasks" => return tasks::open_persisted(t),
        "report" => return reports::open_persisted(t),
        _ => {}
    }
    let server = t.get("server").and_then(Value::as_str).unwrap_or("local").to_string();
    let conn_id = api::s(t, "connection_id").to_string();
    let t = t.clone();
    glib::spawn_future_local(async move {
        // 连接所在的工作空间可能还没加载：按 ID 取
        let Ok(conn) = ctx().conn_fetch(&server, &conn_id).await else { return };
        let db = api::s(&t, "db").to_string();
        match kind.as_str() {
            "console" => {
                console::open(&server, &conn, &db, api::s(&t, "sql"), false);
            }
            "table" => {
                table::open(&server, &conn, &db, api::s(&t, "table"), &t, false);
            }
            "designer" => designer::open(&server, &conn, &db, api::s(&t, "table")),
            "ddl" => ddl::open(&server, &conn, &db, api::s(&t, "object_kind"), api::s(&t, "name")),
            "erd" => erd::open(&server, &conn, &db),
            "monitor" => monitor::open(&server, &conn, api::s(&t, "section")),
            "accounts" => accounts::open(&server, &conn),
            _ => {}
        }
    });
}

/// 对象树节点（/nav）上的动作（docs/drivers.md §3 的 actions 词表）。
pub fn nav_action(server: &str, conn: &Conn, node: &Value, verb: &str, parent: Option<&gtk::Window>) {
    let r = node.get("ref").cloned().unwrap_or(Value::Null);
    let db = api::s(&r, "db").to_string();
    let table = api::s(&r, "table").to_string();
    let typ = {
        let t = api::s(&r, "type");
        if t.is_empty() {
            api::s(node, "kind").to_string()
        } else {
            t.to_string()
        }
    };
    let name = if table.is_empty() { api::s(node, "name").to_string() } else { table.clone() };
    match verb {
        "data" => {
            table::open(server, conn, &db, &name, &Value::Null, false);
        }
        "console" => {
            console::open(server, conn, &db, "", false);
        }
        "design" => designer::open(server, conn, &db, &name),
        "new_table" => designer::open(server, conn, &db, ""),
        "ddl" => ddl::open(server, conn, &db, &typ, &name),
        "erd" => erd::open(server, conn, &db),
        "export" => dataio::export_dialog(server, conn, &db, Some(&name), "", "", None),
        "import" => dataio::import_dialog(server, conn, &db, &name),
        "dump" => {
            let tables = if matches!(typ.as_str(), "table" | "view") { vec![name.clone()] } else { vec![] };
            dataio::dump_dialog(server, conn, &db, tables);
        }
        "run_sql_file" => dataio::run_sql_file_dialog(server, conn, &db),
        "truncate" => dataio::danger_table_op(server, conn, &db, &name, "truncate"),
        "drop" => dataio::danger_table_op(server, conn, &db, &name, "drop"),
        "copy_name" => {
            util::copy_text(&name);
            util::toast_info(&tr("common.copied"));
        }
        "copy_select" | "copy_insert" => dataio::copy_template(server, conn, &db, &name, verb == "copy_insert"),
        "monitor" => monitor::open(server, conn, ""),
        "users" => accounts::open(server, conn),
        "backup" => backup::open_view(server, &conn.workspace_id, "plans", Some(&conn.id)),
        _ => {
            // 新数据库的专属视图（结构、映射等）与管理动作另行接入
            let _ = parent;
        }
    }
}
