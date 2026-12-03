//! 设置窗口里的账号、空间与实例管理页：用户、系统设置与网络策略、审计、模型供应商、MCP 与访问令牌、个人与空间 AI。
//! 页面与网页版设置一一对应（modules/settings 与 modules/agent/settings），接口用法照抄。

mod ai;
pub mod audit;
mod common;
pub mod mcp;
mod providers;
mod selftest;
mod system;
mod users;

use crate::app::selftest::{Env, Report};

/// 实例管理 → 用户。
pub fn users_page() -> gtk::Widget {
    users::page()
}

/// 实例管理 → 系统设置（含网络策略）。
pub fn system_page() -> gtk::Widget {
    system::page()
}

/// 审计：`workspace` 为 true 时是当前空间的审计（空间管理员），否则是实例全局审计。
pub fn audit_page(workspace: bool) -> gtk::Widget {
    audit::page(workspace)
}

/// 实例管理 → 模型供应商。
pub fn ai_providers_page() -> gtk::Widget {
    providers::page()
}

/// 我的账号 → 个人 AI 设置。
pub fn ai_personal_page() -> gtk::Widget {
    ai::personal_page()
}

/// 我的账号 → MCP 与访问令牌。
pub fn mcp_page() -> gtk::Widget {
    mcp::page()
}

/// 当前空间 → 空间 AI 设置。
pub fn ai_workspace_page() -> gtk::Widget {
    ai::workspace_page()
}

pub async fn selftest(rep: &mut Report, env: &Env) {
    selftest::run(rep, env).await;
}
