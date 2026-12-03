//! 报告：侧栏报告列表、报告标签（阅读与编辑、引用块、公开链接、导出 HTML / PDF / Markdown）。

use gtk::prelude::*;
use serde_json::Value;

use crate::app::selftest::{Env, Report};
use std::rc::Rc;

/// 侧栏「报告」面板：当前工作空间的报告列表（跟随 `Topic::Current` 切换）。
pub struct Panel {
    pub root: gtk::Widget,
}

impl Panel {
    pub fn new() -> Rc<Self> {
        Rc::new(Panel { root: gtk::Label::new(None).upcast() })
    }
}

/// 打开（或切到）报告标签（键 `report:<server>:<id>`）。
pub fn open(_server: &str, _id: &str, _title: &str) {}

/// 恢复上次打开的标签（kind = "report"）。
pub fn open_persisted(_t: &Value) {}

pub async fn selftest(rep: &mut Report, _env: &Env) {
    rep.skip("reports", "not implemented");
}
