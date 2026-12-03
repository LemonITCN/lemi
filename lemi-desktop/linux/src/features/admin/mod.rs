//! 设置窗口里的账号、空间与实例管理页：用户、系统设置与网络策略、审计、模型供应商、MCP 与访问令牌、个人与空间 AI。

use gtk::prelude::*;
use serde_json::Value;

use crate::app::selftest::{Env, Report};
/// 实例管理 → 用户。
pub fn users_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

/// 实例管理 → 系统设置（含网络策略）。
pub fn system_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

/// 审计：`workspace` 为 true 时是当前空间的审计（空间管理员），否则是实例全局审计。
pub fn audit_page(_workspace: bool) -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

/// 实例管理 → 模型供应商。
pub fn ai_providers_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

/// 我的账号 → 个人 AI 设置。
pub fn ai_personal_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

/// 我的账号 → MCP 与访问令牌。
pub fn mcp_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

/// 当前空间 → 空间 AI 设置。
pub fn ai_workspace_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("admin", "not implemented");
}
