//! Redis：键视图、新建键、按模式删除、清空库、大键分析与慢日志面板、库显示名。

use crate::app::selftest::{Env, Report};

/// 登记驱动界面与查询语言（启动时由 features::drivers::register_all 调用）。
pub fn register() {}

/// 自测：写死数据的样例页（不联网）。
pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("redis", "not implemented");
}
