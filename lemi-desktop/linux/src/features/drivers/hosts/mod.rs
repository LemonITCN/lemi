//! 驱动界面的通用宿主：/actions 动作对话框、结构标签、驱动数据视图标签、文档结果的表格 / JSON / 树视图。

use crate::app::selftest::{Env, Report};

/// 自测：通用宿主的样例页。
pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("generic", "not implemented");
}
