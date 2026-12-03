//! MongoDB：整篇文档编辑、集合结构页（索引、校验规则、集合选项）、新建库 / 集合对话框、动作字段。

use crate::app::selftest::{Env, Report};

/// 登记驱动界面与查询语言（启动时由 features::drivers::register_all 调用）。
pub fn register() {}

/// 自测：写死数据的样例页（不联网）。
pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("mongodb", "not implemented");
}
