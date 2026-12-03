//! 定时任务（智能体）：任务列表、编辑、运行记录与完整对话。

use gtk::prelude::*;
use serde_json::Value;

use crate::app::selftest::{Env, Report};
/// 打开（或切到）某工作空间的「定时任务」标签；`task` 为选中的任务。
pub fn open_view(_server: &str, _ws: &str, _task: Option<&str>) {}

/// 恢复上次打开的标签（kind = "tasks"）。
pub fn open_persisted(_t: &Value) {}

pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("tasks", "not implemented");
}
