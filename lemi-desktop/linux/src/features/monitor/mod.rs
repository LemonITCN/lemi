//! 服务器监控：按驱动元数据通用渲染（GET /monitor、/monitor/action）；MySQL 与 SQLite 的专门页面。

use gtk::prelude::*;
use serde_json::Value;

use crate::app::selftest::{Env, Report};
use crate::core::model::Conn;

/// 打开（或切到）某连接的监控标签（每个连接一个，键 `monitor:<server>:<连接>`）；`section` 为首先显示的分区。
pub fn open(_server: &str, _conn: &Conn, _section: &str) {}

pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("monitor", "not implemented");
}
