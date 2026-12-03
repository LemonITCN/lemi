//! Elasticsearch：索引结构页（映射、设置、别名、模板）、新建索引 / 模板对话框、_source 编辑器。

use crate::app::selftest::{Env, Report};

/// 登记驱动界面与查询语言（启动时由 features::drivers::register_all 调用）。
pub fn register() {}

/// 自测：写死数据的样例页（不联网）。
pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("elasticsearch", "not implemented");
}
