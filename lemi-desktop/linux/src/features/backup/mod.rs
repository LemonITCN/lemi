//! 备份：计划、运行记录（实时进度、下载、校验、还原）、存储目标、还原记录；mysqldump 工具页。

use gtk::prelude::*;
use serde_json::Value;

use crate::app::selftest::{Env, Report};
use crate::core::model::Conn;

/// 打开（或切到）某工作空间的「备份」标签。`section`：plans / runs / targets / restores（空为默认页）；
/// `conn`：只看这个连接（对象树「备份计划」）。
pub fn open_view(_server: &str, _ws: &str, _section: &str, _conn: Option<&str>) {}

/// 对象树「立即备份」：该连接只有一个计划时直接运行并切到运行记录；多个时打开它的计划列表；
/// 没有计划时管理员打开新建计划，其他人提示没有计划。
pub fn run_now(_server: &str, _ws: &str, _conn: &Conn) {}

/// 设置 → 当前空间 → 存储目标。
pub fn targets_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

/// 设置 → 实例管理 → mysqldump 工具。
pub fn tools_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

/// 恢复上次打开的标签（`persist()` 的内容，kind = "backups"）。
pub fn open_persisted(_t: &Value) {}

pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("backup", "not implemented");
}
