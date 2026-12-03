//! 数据库账号与权限：AccountAdmin 通用页面（GET /accounts 元数据）与 MySQL 专门页面。

use gtk::prelude::*;
use serde_json::Value;

use crate::app::selftest::{Env, Report};
use crate::core::model::Conn;

/// 打开（或切到）某连接的账号与权限标签（每个连接一个，键 `accounts:<server>:<连接>`）。
pub fn open(_server: &str, _conn: &Conn) {}

pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("accounts", "not implemented");
}
