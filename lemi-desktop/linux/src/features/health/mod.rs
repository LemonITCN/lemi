//! 健康检查：各连接的状态、色块时间线、延迟曲线、可用率与检查设置。

use gtk::prelude::*;
use serde_json::Value;

use crate::app::selftest::{Env, Report};
/// 打开（或切到）某工作空间的「健康」标签；`conn` 为选中的连接。
pub fn open_view(_server: &str, _ws: &str, _conn: Option<&str>) {}

/// 恢复上次打开的标签（kind = "health"）。
pub fn open_persisted(_t: &Value) {}

pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("health", "not implemented");
}
