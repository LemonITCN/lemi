//! 左侧栏：顶部活动栏（同网页版 RailItem，顺序也一样）。「连接」「报告」在侧栏里显示面板；
//! 「定时任务」「备份」「健康」是整页，点了在工作区打开（或切到）当前工作空间的对应标签。

use std::rc::Rc;

use gtk::prelude::*;

use crate::core::ctx::ctx;
use crate::core::{icons, tr};
use crate::features::explorer::Explorer;
use crate::features::reports;
use crate::widgets::util;

pub struct Sidebar {
    pub root: gtk::Box,
    pub explorer: Rc<Explorer>,
    pub reports: Rc<reports::Panel>,
    stack: gtk::Stack,
    toggles: Vec<(String, gtk::ToggleButton)>,
}

/// 活动栏项：id、图标、文案键、是否侧栏面板（否则打开标签页）。
pub const RAIL: [(&str, &str, &str, bool); 5] = [
    ("explorer", "database", "explorer.title", true),
    ("reports", "report", "reports.title", true),
    ("tasks", "task", "tasks.title", false),
    ("backups", "archive", "backup.title", false),
    ("health", "pulse", "health.title", false),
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
        // 只按当前页量尺寸（隐藏页里折行的文字不该撑高侧栏）
        stack.set_vhomogeneous(false);
        stack.set_hhomogeneous(false);
        let explorer = Explorer::new();
        stack.add_named(&explorer.root, Some("explorer"));
        let reports = reports::Panel::new();
        stack.add_named(&reports.root, Some("reports"));
        let mut first: Option<gtk::ToggleButton> = None;
        let mut toggles = Vec::new();
        for (id, icon, label, panel) in RAIL {
            let text = tr(label);
            if panel {
                let b = gtk::ToggleButton::new();
                b.set_child(Some(&icons::image(icon, 16)));
                b.add_css_class("flat");
                b.set_tooltip_text(Some(&text));
                b.update_property(&[gtk::accessible::Property::Label(&text)]);
                if let Some(f) = &first {
                    b.set_group(Some(f));
                } else {
                    first = Some(b.clone());
                    b.set_active(true);
                }
                let st = stack.clone();
                let page = id.to_string();
                b.connect_toggled(move |b| {
                    if b.is_active() {
                        st.set_visible_child_name(&page);
                    }
                });
                switcher.append(&b);
                toggles.push((id.to_string(), b));
            } else {
                let b = gtk::Button::new();
                b.set_child(Some(&icons::image(icon, 16)));
                b.add_css_class("flat");
                b.set_tooltip_text(Some(&text));
                b.update_property(&[gtk::accessible::Property::Label(&text)]);
                let page = id.to_string();
                b.connect_clicked(move |_| open_page(&page));
                switcher.append(&b);
            }
        }
        root.append(&switcher);
        root.append(&stack);
        Rc::new(Sidebar { root, explorer, reports, stack, toggles })
    }

    /// 切到某个侧栏面板（explorer / reports）。
    pub fn show_panel(&self, id: &str) {
        if let Some((_, b)) = self.toggles.iter().find(|(i, _)| i == id) {
            b.set_active(true);
        }
        self.stack.set_visible_child_name(id);
    }
}

/// 活动栏里的整页：在当前工作空间打开（或切到）对应标签。
pub fn open_page(id: &str) {
    let Some((s, w)) = ctx().current_workspace() else {
        util::toast_info(&tr("linux.rail.no_workspace"));
        return;
    };
    match id {
        "tasks" => crate::features::tasks::open_view(&s.id, &w.id, None),
        "backups" => crate::features::backup::open_view(&s.id, &w.id, "", None),
        "health" => crate::features::health::open_view(&s.id, &w.id, None),
        _ => {}
    }
}
