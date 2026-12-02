//! 中间的多标签工作区（§9.2）：GtkNotebook，标签可拖动排序；右键关闭 / 关闭其他 / 全部关闭；
//! 有改动的标签显示圆点，AI 打开的标签带 AI 标记，生产连接的标签与工作区红色边框。

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gdk, gio, glib};
use serde_json::{json, Value};

use crate::core::{icons, tr};
use crate::widgets::{dialogs, util};

/// 一种标签页（控制台、表格、设计器、DDL、ER 图、报告……）。
pub trait TabPage {
    fn widget(&self) -> gtk::Widget;
    fn kind(&self) -> &'static str;
    fn title(&self) -> String;
    fn icon(&self) -> &'static str {
        "page"
    }
    fn server(&self) -> String;
    fn conn_id(&self) -> String {
        String::new()
    }
    fn db(&self) -> String {
        String::new()
    }
    fn table(&self) -> String {
        String::new()
    }
    fn is_prod(&self) -> bool {
        false
    }
    fn dirty(&self) -> bool {
        false
    }
    /// 有未完成的工作（未提交的事务、运行中的任务）时给出说明，关闭与退出前确认。
    fn busy_reason(&self) -> Option<String> {
        None
    }
    /// 标签被激活。
    fn on_activate(&self) {}
    /// 标签关闭（释放会话等）。
    fn on_close(&self) {}
    /// 快捷动作（save / find / refresh）；处理了返回 true。
    fn shortcut(&self, _name: &str) -> bool {
        false
    }
    /// 恢复标签用的参数。
    fn persist(&self) -> Value {
        Value::Null
    }
    /// 智能体 workspace_read_view 读取的状态。
    fn read_state(&self, _max_rows: usize) -> Value {
        json!({"kind": self.kind(), "title": self.title(), "connection_id": self.conn_id(), "db": self.db(), "table": self.table()})
    }
    fn as_any(&self) -> &dyn Any;
}

pub struct TabEntry {
    pub id: String,
    pub key: String,
    pub page: Rc<dyn TabPage>,
    pub from_ai: Cell<bool>,
    container: gtk::Box,
    label_box: gtk::Box,
    title: gtk::Label,
    dot: gtk::Box,
    ai: gtk::Label,
    icon: gtk::Image,
}

pub struct Workbench {
    pub root: gtk::Stack,
    pub notebook: gtk::Notebook,
    tabs: RefCell<Vec<Rc<TabEntry>>>,
    seq: Cell<u64>,
    on_switch: RefCell<Vec<Rc<dyn Fn()>>>,
    menu_target: RefCell<String>,
}

impl Workbench {
    pub fn new() -> Rc<Self> {
        let nb = gtk::Notebook::new();
        nb.set_scrollable(true);
        nb.set_show_border(false);
        nb.popup_disable();
        let empty = util::empty_state("database", &tr("shell.workbench"), &tr("shell.noTabs"));
        let stack = gtk::Stack::new();
        stack.add_named(&empty, Some("empty"));
        stack.add_named(&nb, Some("tabs"));
        stack.set_visible_child_name("empty");
        stack.set_hexpand(true);
        stack.set_vexpand(true);
        let wb = Rc::new(Workbench { root: stack, notebook: nb, tabs: RefCell::new(Vec::new()), seq: Cell::new(0), on_switch: RefCell::new(Vec::new()), menu_target: RefCell::new(String::new()) });
        {
            let w = Rc::downgrade(&wb);
            wb.notebook.connect_switch_page(move |_, page, _| {
                let Some(wb) = w.upgrade() else { return };
                let id = page.widget_name().to_string();
                let tab = wb.tabs.borrow().iter().find(|t| t.id == id).cloned();
                if let Some(t) = tab {
                    let page = t.page.clone();
                    glib::idle_add_local_once(move || page.on_activate());
                }
                let cbs: Vec<Rc<dyn Fn()>> = wb.on_switch.borrow().clone();
                for f in cbs {
                    glib::idle_add_local_once(move || f());
                }
            });
            let w = Rc::downgrade(&wb);
            wb.notebook.connect_page_reordered(move |_, _, _| {
                if let Some(wb) = w.upgrade() {
                    wb.sync_order();
                }
            });
        }
        wb.install_actions();
        wb
    }

    pub fn connect_switch(&self, f: impl Fn() + 'static) {
        self.on_switch.borrow_mut().push(Rc::new(f));
    }

    fn install_actions(self: &Rc<Self>) {
        let group = gio::SimpleActionGroup::new();
        for name in ["close", "close-others", "close-all"] {
            let a = gio::SimpleAction::new(name, None);
            let w = Rc::downgrade(self);
            let n = name.to_string();
            a.connect_activate(move |_, _| {
                let Some(wb) = w.upgrade() else { return };
                let id = wb.menu_target.borrow().clone();
                match n.as_str() {
                    "close" => wb.close(&id),
                    "close-others" => wb.close_others(&id),
                    _ => wb.close_all(),
                }
            });
            group.add_action(&a);
        }
        self.notebook.insert_action_group("tab", Some(&group));
    }

    pub fn tabs(&self) -> Vec<Rc<TabEntry>> {
        self.tabs.borrow().clone()
    }

    pub fn find_key(&self, key: &str) -> Option<Rc<TabEntry>> {
        if key.is_empty() {
            return None;
        }
        self.tabs.borrow().iter().find(|t| t.key == key).cloned()
    }

    pub fn find(&self, id: &str) -> Option<Rc<TabEntry>> {
        self.tabs.borrow().iter().find(|t| t.id == id).cloned()
    }

    pub fn active(&self) -> Option<Rc<TabEntry>> {
        let i = self.notebook.current_page()?;
        let w = self.notebook.nth_page(Some(i))?;
        let id = w.widget_name().to_string();
        self.find(&id)
    }

    /// 打开标签；`key` 相同的已有标签直接激活。
    pub fn open(self: &Rc<Self>, key: &str, page: Rc<dyn TabPage>, from_ai: bool, activate: bool) -> Rc<TabEntry> {
        if let Some(ex) = self.find_key(key) {
            if from_ai {
                ex.from_ai.set(true);
            }
            if activate {
                self.activate(&ex.id);
            }
            self.refresh_labels();
            return ex;
        }
        let n = self.seq.get() + 1;
        self.seq.set(n);
        let id = format!("t{n}");
        let container = gtk::Box::new(gtk::Orientation::Vertical, 0);
        container.set_widget_name(&id);
        // 页面放进只横向滚动的容器：窗口变窄（或打开 AI 面板）时工作区可以缩小，页面放不下才出现横向滚动条，
        // 不会把窗口撑大，也不会被分栏裁掉左边
        let holder = gtk::ScrolledWindow::new();
        holder.set_policy(gtk::PolicyType::Automatic, gtk::PolicyType::Never);
        holder.set_min_content_width(360);
        let vp = gtk::Viewport::new(None::<&gtk::Adjustment>, None::<&gtk::Adjustment>);
        vp.set_scroll_to_focus(false);
        vp.set_child(Some(&page.widget()));
        holder.set_child(Some(&vp));
        holder.set_vexpand(true);
        container.append(&holder);
        page.widget().set_vexpand(true);
        // 标签头：图标、标题、改动圆点、AI 标记、关闭按钮
        let label_box = util::hbox(5);
        label_box.add_css_class("lemi-tab-label");
        let icon = icons::image(page.icon(), 14);
        let title = gtk::Label::new(Some(&page.title()));
        title.add_css_class("title");
        title.set_max_width_chars(28);
        util::ellipsize(&title);
        let dot = gtk::Box::new(gtk::Orientation::Horizontal, 0);
        dot.add_css_class("lemi-tab-dirty");
        dot.set_valign(gtk::Align::Center);
        dot.set_visible(false);
        let ai = gtk::Label::new(Some("AI"));
        ai.add_css_class("lemi-ai-mark");
        ai.set_tooltip_text(Some(&tr("shell.fromAI")));
        ai.set_visible(from_ai);
        let close = util::icon_button("close", &tr("shell.closeTab"));
        close.add_css_class("circular");
        label_box.append(&icon);
        label_box.append(&title);
        label_box.append(&dot);
        label_box.append(&ai);
        label_box.append(&close);
        let entry = Rc::new(TabEntry { id: id.clone(), key: key.to_string(), page: page.clone(), from_ai: Cell::new(from_ai), container: container.clone(), label_box: label_box.clone(), title, dot, ai, icon });
        {
            let w = Rc::downgrade(self);
            let id = id.clone();
            close.connect_clicked(move |_| {
                if let Some(wb) = w.upgrade() {
                    wb.close(&id);
                }
            });
        }
        // 中键关闭、右键菜单
        let click = gtk::GestureClick::new();
        click.set_button(0);
        {
            let w = Rc::downgrade(self);
            let id = id.clone();
            let lb = label_box.clone();
            click.connect_pressed(move |g, _, x, y| {
                let Some(wb) = w.upgrade() else { return };
                match g.current_button() {
                    2 => wb.close(&id),
                    3 => {
                        wb.menu_target.replace(id.clone());
                        let menu = gio::Menu::new();
                        menu.append(Some(&tr("shell.closeTab")), Some("tab.close"));
                        menu.append(Some(&tr("shell.closeOthers")), Some("tab.close-others"));
                        menu.append(Some(&tr("shell.closeAll")), Some("tab.close-all"));
                        let pop = gtk::PopoverMenu::from_model(Some(&menu));
                        pop.set_parent(&lb);
                        pop.set_has_arrow(false);
                        pop.set_pointing_to(Some(&gdk::Rectangle::new(x as i32, y as i32, 1, 1)));
                        pop.connect_closed(|p| {
                            let p = p.clone();
                            glib::idle_add_local_once(move || p.unparent());
                        });
                        pop.popup();
                    }
                    _ => {}
                }
            });
        }
        label_box.add_controller(click);
        let pos = self.notebook.current_page().map(|p| p + 1);
        let idx = self.notebook.insert_page(&container, Some(&label_box), pos);
        self.notebook.set_tab_reorderable(&container, true);
        {
            let mut tabs = self.tabs.borrow_mut();
            let at = (idx as usize).min(tabs.len());
            tabs.insert(at, entry.clone());
        }
        self.root.set_visible_child_name("tabs");
        if activate {
            self.notebook.set_current_page(Some(idx));
        }
        self.refresh_labels();
        entry
    }

    fn sync_order(&self) {
        let mut out = Vec::new();
        let tabs = self.tabs.borrow().clone();
        for i in 0..self.notebook.n_pages() {
            if let Some(w) = self.notebook.nth_page(Some(i)) {
                let id = w.widget_name().to_string();
                if let Some(t) = tabs.iter().find(|t| t.id == id) {
                    out.push(t.clone());
                }
            }
        }
        self.tabs.replace(out);
    }

    pub fn activate(&self, id: &str) {
        if let Some(t) = self.find(id) {
            if let Some(n) = self.notebook.page_num(&t.container) {
                self.notebook.set_current_page(Some(n));
            }
        }
    }

    /// 关闭标签；有未保存的改动或进行中的工作时先确认。
    pub fn close(self: &Rc<Self>, id: &str) {
        let Some(t) = self.find(id) else { return };
        let reason = if t.page.dirty() { Some(tr("shell.unsaved")) } else { t.page.busy_reason() };
        let me = self.clone();
        let id = id.to_string();
        glib::spawn_future_local(async move {
            if let Some(r) = reason {
                let ok = dialogs::confirm(None, &tr("shell.closeTab"), &format!("{} — {}", t.page.title(), r), &tr("shell.closeTab"), true).await;
                if !ok {
                    return;
                }
            }
            me.remove(&id);
        });
    }

    /// 直接移除（不确认）。
    pub fn remove(&self, id: &str) {
        let Some(t) = self.find(id) else { return };
        if let Some(n) = self.notebook.page_num(&t.container) {
            self.notebook.remove_page(Some(n));
        }
        self.tabs.borrow_mut().retain(|x| x.id != id);
        t.page.on_close();
        if self.tabs.borrow().is_empty() {
            self.root.set_visible_child_name("empty");
        }
        super::refresh_tabs();
    }

    pub fn close_others(self: &Rc<Self>, id: &str) {
        let others: Vec<String> = self.tabs.borrow().iter().filter(|t| t.id != id).map(|t| t.id.clone()).collect();
        for o in others {
            self.close(&o);
        }
    }

    pub fn close_all(self: &Rc<Self>) {
        let all: Vec<String> = self.tabs.borrow().iter().map(|t| t.id.clone()).collect();
        for o in all {
            self.close(&o);
        }
    }

    /// 关闭某个连接的全部标签（连接被删除时）。
    pub fn close_for_connection(&self, server: &str, conn: &str) {
        let ids: Vec<String> = self.tabs.borrow().iter().filter(|t| t.page.server() == server && t.page.conn_id() == conn).map(|t| t.id.clone()).collect();
        for id in ids {
            self.remove(&id);
        }
    }

    /// 标题、改动圆点、AI 标记、生产红框。
    pub fn refresh_labels(&self) {
        for t in self.tabs.borrow().iter() {
            let title = t.page.title();
            t.title.set_text(&title);
            t.title.set_tooltip_text(Some(&title));
            // GtkNotebook 按标签头的最小宽度排布，省略号标签的最小宽度只有「…」：按标题长度给出最小字符数
            let cols: i32 = title.chars().map(|c| if c.is_ascii() { 1 } else { 2 }).sum();
            t.title.set_width_chars(cols.clamp(2, 26));
            t.dot.set_visible(t.page.dirty() || t.page.busy_reason().is_some());
            t.ai.set_visible(t.from_ai.get());
            icons::set_image(&t.icon, t.page.icon());
            if t.page.is_prod() {
                t.container.add_css_class("lemi-prod");
                t.label_box.add_css_class("prod");
            } else {
                t.container.remove_css_class("lemi-prod");
                t.label_box.remove_css_class("prod");
            }
        }
    }

    pub fn next(&self, dir: i32) {
        let n = self.notebook.n_pages();
        if n == 0 {
            return;
        }
        let cur = self.notebook.current_page().unwrap_or(0) as i32;
        let next = (cur + dir).rem_euclid(n as i32) as u32;
        self.notebook.set_current_page(Some(next));
    }
}
