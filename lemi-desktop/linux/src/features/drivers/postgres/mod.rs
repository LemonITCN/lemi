//! PostgreSQL：查询语言 sql:postgres 的界面约定（browse_template）；设计器的 PG 字段在 features/designer.rs。

use crate::app::selftest::{Env, Report};

/// 登记驱动界面与查询语言（启动时由 features::drivers::register_all 调用）。
pub fn register() {}

/// 自测：写死数据的样例页（不联网）。
pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("postgres", "not implemented");
}
