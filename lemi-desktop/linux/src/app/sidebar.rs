//! 左侧栏：顶部活动栏切换（连接、备份、健康、定时任务、报告，同网页版 RailItem），下面是对应面板。
//! 第一轮只有「连接」（服务器 → 工作空间 → 连接 → 对象树）；其余活动的面板在第二轮接入，位置已留好。

use std::rc::Rc;

use gtk::prelude::*;

use crate::core::{icons, tr};
use crate::features::explorer::Explorer;
use crate::widgets::util;

pub struct Sidebar {
    pub root: gtk::Box,
    pub explorer: Rc<Explorer>,
}

/// 活动栏项：id、图标、文案键。
pub const RAIL: [(&str, &str, &str); 5] = [
    ("explorer", "database", "explorer.title"),
    ("backups", "archive", "backup.title"),
    ("health", "pulse", "health.title"),
    ("tasks", "clock", "tasks.title"),
    ("reports", "report", "reports.title"),
];

impl Sidebar {
    pub fn new() -> Rc<Self> {
        let root = util::vbox(0);
        root.add_css_class("lemi-sidebar");
        root.set_size_request(220, -1);
        let switcher = util::hbox(2);
        switcher.add_css_class("lemi-sidebar-switcher");
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        stack.set_transition_type(gtk::StackTransitionType::None);
        // 只按当前页量尺寸（隐藏页里折行的说明文字不该撑高侧栏）
        stack.set_vhomogeneous(false);
        stack.set_hhomogeneous(false);
        let explorer = Explorer::new();
        stack.add_named(&explorer.root, Some("explorer"));
        let mut first: Option<gtk::ToggleButton> = None;
        for (id, icon, label) in RAIL {
            let b = gtk::ToggleButton::new();
            b.set_child(Some(&icons::image(icon, 16)));
            b.add_css_class("flat");
            b.set_tooltip_text(Some(&tr(label)));
            b.update_property(&[gtk::accessible::Property::Label(&tr(label))]);
            if let Some(f) = &first {
                b.set_group(Some(f));
            } else {
                first = Some(b.clone());
                b.set_active(true);
            }
            if id != "explorer" {
                stack.add_named(&placeholder(icon, label), Some(id));
            }
            let st = stack.clone();
            let id = id.to_string();
            b.connect_toggled(move |b| {
                if b.is_active() {
                    st.set_visible_child_name(&id);
                }
            });
            switcher.append(&b);
        }
        root.append(&switcher);
        root.append(&stack);
        Rc::new(Sidebar { root, explorer })
    }
}

/// 第二轮功能的面板：说明这里将提供什么，并给出在网页版中使用的入口。
fn placeholder(icon: &str, label: &str) -> gtk::ScrolledWindow {
    let bx = util::empty_state(icon, &tr(label), &tr("linux.round2.hint"));
    let open = gtk::Button::with_label(&tr("linux.round2.openWeb"));
    open.set_halign(gtk::Align::Center);
    open.add_css_class("flat");
    open.connect_clicked(|b| {
        let svc = crate::core::ctx::ctx().service();
        let url = svc.get("urls").and_then(|u| u.as_array()).and_then(|a| a.first()).and_then(|v| v.as_str()).map(String::from);
        match url {
            Some(u) => util::open_uri(util::root_window(b).as_ref(), &u),
            None => util::toast_info(&tr("linux.round2.needService")),
        }
    });
    bx.append(&open);
    util::margin(&bx, 16);
    // 放进滚动容器：侧栏很窄时说明折成多行，也不影响窗口的最小高度
    let sw = gtk::ScrolledWindow::new();
    sw.set_hscrollbar_policy(gtk::PolicyType::Never);
    sw.set_child(Some(&bx));
    sw
}
