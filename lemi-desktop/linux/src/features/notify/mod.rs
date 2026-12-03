//! 通知：空间通知渠道（事件订阅、测试发送、发送记录）与实例的系统邮件服务器。

use gtk::prelude::*;
use serde_json::Value;

use crate::app::selftest::{Env, Report};
/// 设置 → 当前空间 → 通知渠道。
pub fn channels_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

/// 设置 → 实例管理 → 系统邮件。
pub fn smtp_page() -> gtk::Widget {
    let l = gtk::Label::new(None);
    l.upcast()
}

pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("notify", "not implemented");
}
