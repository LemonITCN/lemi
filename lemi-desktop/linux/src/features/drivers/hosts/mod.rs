//! 驱动界面的通用宿主：/actions 动作对话框（`action`）、结构标签（`structure`）、驱动数据视图标签（`dataview`）、
//! 文档结果的表格 / JSON / 树视图（`docview`）、JSON 树与查看器（`json`）与对象树规则（`nav`）。
//! 对象树、表格页、控制台、监控按连接的驱动调用 `features::drivers` 里的登记，没有登记时走这里的通用实现；
//! 驱动负责人的页面也可以直接用这里的部件（JsonView、JsonTree、show_json_dialog、run_action、show_plan_result…）。

pub mod action;
pub mod dataview;
pub mod docview;
pub mod json;
pub mod nav;
mod selftest;
pub mod structure;
mod style;

use serde_json::Value;

use crate::app::selftest::{Env, Report};
use crate::core::model::Conn;

pub use action::{run_action, show_plan_result};
#[allow(unused_imports)] // 给驱动负责人的页面用
pub use json::{show_json_dialog, JsonTree, JsonView};

/// 打开对象的结构标签（同一对象只开一个，已开着时切到 `section`）。
pub fn open_structure(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, section: &str) {
    structure::open(server, conn, catalog, db, table, section);
}

/// 打开数据：驱动登记了数据视图时打开驱动的视图标签（例如 Redis 键视图），否则打开表格标签。
/// `params` 是表格标签的初始条件（where、order_by…，可为 Null）。
pub fn open_data(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, params: &Value) {
    if dataview::open(server, conn, catalog, db, table, false).is_some() {
        return;
    }
    let mut p = if params.is_object() { params.clone() } else { serde_json::json!({}) };
    if !catalog.is_empty() {
        p["catalog"] = serde_json::json!(catalog);
    }
    crate::features::table::open(server, conn, db, table, &p, false);
}

/// 自测：通用宿主的样例页（写死的数据，不联网）。
pub async fn selftest(rep: &mut Report, env: &Env) {
    selftest::run(rep, env).await;
}
