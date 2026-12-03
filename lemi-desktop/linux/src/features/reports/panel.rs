//! 侧栏「报告」面板（网页版 ReportsPanel.vue）：当前工作空间的报告列表，筛选、新建、刷新；
//! 单击打开，右键打开 / 重命名 / 分享 / 删除；当前标签对应的报告高亮。可在顶部切换工作空间。

use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::prelude::*;
use gtk::{gdk, gio, glib};
use serde_json::{json, Value};

use crate::core::api;
use crate::core::ctx::{ctx, Topic};
use crate::core::{icons, tr};
use crate::trf;
use crate::widgets::{dialogs, util};

pub struct PanelView {
    pub root: gtk::Widget,
    me: RefCell<Weak<PanelView>>,
    /// 正在显示的服务器与工作空间
    key: RefCell<(String, String)>,
    list: gtk::ListBox,
    body: gtk::Stack,
    empty: gtk::Box,
    search: gtk::SearchEntry,
    add: gtk::Button,
    ws_button: gtk::MenuButton,
    ws_label: gtk::Label,
    reports: RefCell<Vec<Value>>,
    loaded_ok: Cell<bool>,
    seq: Cell<u64>,
    /// 右键菜单针对的报告
    menu_target: RefCell<Option<Value>>,
    group: gio::SimpleActionGroup,
    switch_hooked: Cell<bool>,
}

impl PanelView {
    pub fn new() -> Rc<Self> {
        let root = util::vbox(0);
        let head = util::hbox(4);
        head.set_margin_start(8);
        head.set_margin_end(4);
        head.set_margin_top(4);
        let title = util::label(&tr("reports.title"));
        title.add_css_class("lemi-section-title");
        title.set_hexpand(true);
        head.append(&title);
        let add = util::icon_button("plus", &tr("reports.new"));
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        head.append(&add);
        head.append(&refresh);
        root.append(&head);

        // 工作空间切换
        let ws_button = gtk::MenuButton::new();
        ws_button.set_has_frame(false);
        let wsb = util::hbox(6);
        let ws_icon = icons::image("folder", 14);
        ws_icon.add_css_class("lemi-muted");
        wsb.append(&ws_icon);
        let ws_label = util::label("");
        ws_label.add_css_class("lemi-small");
        ws_label.add_css_class("lemi-muted");
        util::ellipsize(&ws_label);
        ws_label.set_max_width_chars(26);
        wsb.append(&ws_label);
        let chev = icons::image("chevron-down", 12);
        chev.add_css_class("lemi-muted");
        wsb.append(&chev);
        ws_button.set_child(Some(&wsb));
        ws_button.set_tooltip_text(Some(&tr("shell.workspaces")));
        ws_button.set_halign(gtk::Align::Start);
        ws_button.set_margin_start(2);
        ws_button.set_margin_end(4);
        root.append(&ws_button);

        let search = gtk::SearchEntry::new();
        search.set_placeholder_text(Some(&tr("reports.filter")));
        search.set_margin_start(8);
        search.set_margin_end(8);
        search.set_margin_top(2);
        search.set_margin_bottom(4);
        root.append(&search);

        let list = gtk::ListBox::new();
        list.add_css_class("navigation-sidebar");
        list.set_selection_mode(gtk::SelectionMode::Single);
        list.set_activate_on_single_click(true);
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_child(Some(&list));
        sw.set_vexpand(true);
        let empty = util::vbox(0);
        let body = gtk::Stack::new();
        body.set_vhomogeneous(false);
        body.add_named(&sw, Some("list"));
        body.add_named(&empty, Some("empty"));
        body.add_named(&util::spinner(), Some("loading"));
        body.set_vexpand(true);
        root.append(&body);

        let group = gio::SimpleActionGroup::new();
        let p = Rc::new(PanelView {
            root: root.clone().upcast(),
            me: RefCell::new(Weak::new()),
            key: RefCell::new((String::new(), String::new())),
            list,
            body,
            empty,
            search,
            add,
            ws_button,
            ws_label,
            reports: RefCell::new(Vec::new()),
            loaded_ok: Cell::new(false),
            seq: Cell::new(0),
            menu_target: RefCell::new(None),
            group,
            switch_hooked: Cell::new(false),
        });
        p.me.replace(Rc::downgrade(&p));
        p.install_actions();
        {
            let w = Rc::downgrade(&p);
            refresh.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.reload();
                }
            });
            let w = Rc::downgrade(&p);
            p.add.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.create();
                }
            });
            let w = Rc::downgrade(&p);
            p.search.connect_search_changed(move |_| {
                if let Some(p) = w.upgrade() {
                    p.render();
                }
            });
            let w = Rc::downgrade(&p);
            p.list.connect_row_activated(move |_, row| {
                let Some(p) = w.upgrade() else { return };
                if let Some(r) = p.row_report(row) {
                    let (server, _) = p.key.borrow().clone();
                    super::open(&server, api::s(&r, "id"), api::s(&r, "title"));
                }
            });
            // 右键菜单
            let click = gtk::GestureClick::new();
            click.set_button(gdk::BUTTON_SECONDARY);
            let w = Rc::downgrade(&p);
            click.connect_pressed(move |_, _, x, y| {
                let Some(p) = w.upgrade() else { return };
                if let Some(row) = p.list.row_at_y(y as i32) {
                    if let Some(r) = p.row_report(&row) {
                        p.popup_menu(r, x, y);
                    }
                }
            });
            p.list.add_controller(click);
        }
        // 当前工作空间变化、登录状态变化、报告变化
        {
            let w = Rc::downgrade(&p);
            ctx().on(Topic::Current, move || {
                if let Some(p) = w.upgrade() {
                    p.sync_workspace(false);
                }
            });
            let w = Rc::downgrade(&p);
            ctx().on(Topic::Servers, move || {
                if let Some(p) = w.upgrade() {
                    p.sync_workspace(false);
                }
            });
            let w = Rc::downgrade(&p);
            super::on_changed(move |server, _| {
                let Some(p) = w.upgrade() else { return };
                if p.key.borrow().0 == server {
                    p.reload();
                }
            });
        }
        // 第一次显示时加载，并挂上「标签切换 → 高亮当前报告」
        {
            let w = Rc::downgrade(&p);
            root.connect_map(move |_| {
                let Some(p) = w.upgrade() else { return };
                p.hook_workbench();
                p.sync_workspace(false);
            });
        }
        p
    }

    /// 标签切换时高亮对应的报告（工作区在侧栏之后才建好，所以第一次显示时再挂）。
    fn hook_workbench(&self) {
        if self.switch_hooked.get() {
            return;
        }
        let Some(wb) = crate::app::workbench() else { return };
        self.switch_hooked.set(true);
        let w = self.me.borrow().clone();
        wb.connect_switch(move || {
            if let Some(p) = w.upgrade() {
                p.highlight_active();
            }
        });
    }

    fn active_report_id(&self) -> String {
        let Some(wb) = crate::app::workbench() else { return String::new() };
        let Some(t) = wb.active() else { return String::new() };
        if t.page.kind() != "report" {
            return String::new();
        }
        t.page.as_any().downcast_ref::<super::ReportPage>().map(|p| p.report_id().to_string()).unwrap_or_default()
    }

    fn highlight_active(&self) {
        let id = self.active_report_id();
        let mut i = 0;
        let mut found = None;
        while let Some(row) = self.list.row_at_index(i) {
            if !id.is_empty() && row.widget_name() == id.as_str() {
                found = Some(row);
                break;
            }
            i += 1;
        }
        match found {
            Some(r) => self.list.select_row(Some(&r)),
            None => self.list.unselect_all(),
        }
    }

    /// 工作空间切换按钮的文字与菜单；当前空间变了重新加载。
    fn sync_workspace(&self, force: bool) {
        let cur = ctx().current_workspace();
        let key = cur.as_ref().map(|(s, w)| (s.id.clone(), w.id.clone())).unwrap_or_default();
        let label = match &cur {
            Some((s, w)) if !s.is_local() => format!("{} · {}", s.display_name(), w.name),
            Some((_, w)) => w.name.clone(),
            None => tr("linux.tree.noWorkspace"),
        };
        self.ws_label.set_text(&label);
        self.ws_button.set_tooltip_text(Some(&label));
        self.ws_button.set_popover(Some(&self.workspace_popover()));
        let rank = cur.as_ref().map(|(_, w)| w.rank()).unwrap_or(0);
        self.add.set_visible(rank >= 2);
        if !self.root.is_mapped() && !force {
            // 没显示时只记下，显示时再加载
            if *self.key.borrow() != key {
                self.loaded_ok.set(false);
            }
            return;
        }
        if *self.key.borrow() != key || !self.loaded_ok.get() || force {
            self.key.replace(key);
            self.reload();
        }
    }

    fn workspace_popover(&self) -> gtk::Popover {
        let pop = gtk::Popover::new();
        let list = gtk::ListBox::new();
        list.set_selection_mode(gtk::SelectionMode::None);
        list.add_css_class("navigation-sidebar");
        let (cur_s, cur_w) = ctx().current();
        let mut entries: Vec<(String, String)> = Vec::new();
        for s in ctx().servers() {
            let wss = s.workspaces();
            if wss.is_empty() {
                continue;
            }
            for w in wss {
                let row = gtk::ListBoxRow::new();
                let bx = util::hbox(8);
                let name = if s.is_local() { w.name.clone() } else { format!("{} · {}", s.display_name(), w.name) };
                let l = util::label(&name);
                l.set_hexpand(true);
                util::ellipsize(&l);
                l.set_max_width_chars(36);
                bx.append(&l);
                if s.id == cur_s && w.id == cur_w {
                    bx.append(&icons::image("check", 14));
                }
                row.set_child(Some(&bx));
                list.append(&row);
                entries.push((s.id.clone(), w.id.clone()));
            }
        }
        {
            let pop = pop.downgrade();
            list.connect_row_activated(move |_, row| {
                if let Some((s, w)) = entries.get(row.index().max(0) as usize) {
                    ctx().set_current(s, w);
                }
                if let Some(p) = pop.upgrade() {
                    p.popdown();
                }
            });
        }
        pop.set_child(Some(&list));
        pop
    }

    pub fn reload(&self) {
        let (server, ws) = self.key.borrow().clone();
        if server.is_empty() || ws.is_empty() {
            self.reports.borrow_mut().clear();
            self.render();
            return;
        }
        let seq = self.seq.get() + 1;
        self.seq.set(seq);
        if self.reports.borrow().is_empty() {
            self.body.set_visible_child_name("loading");
        }
        let w = self.me.borrow().clone();
        glib::spawn_future_local(async move {
            let r = api::get(&server, &format!("/workspaces/{}/reports", api::enc(&ws))).await;
            let Some(p) = w.upgrade() else { return };
            if p.seq.get() != seq {
                return;
            }
            match r {
                Ok(v) => {
                    p.loaded_ok.set(true);
                    p.reports.replace(api::arr(&v, "reports").to_vec());
                    p.render();
                }
                Err(e) => {
                    p.loaded_ok.set(false);
                    p.reports.borrow_mut().clear();
                    p.show_empty(&e.text());
                }
            }
        });
    }

    fn show_empty(&self, text: &str) {
        util::clear_box(&self.empty);
        let e = util::empty_state("report", "", text);
        e.set_margin_top(24);
        e.set_valign(gtk::Align::Start);
        self.empty.append(&e);
        self.body.set_visible_child_name("empty");
    }

    fn render(&self) {
        util::clear_box_list(&self.list);
        let q = self.search.text().trim().to_lowercase();
        let all = self.reports.borrow().clone();
        let shown: Vec<&Value> = all.iter().filter(|r| q.is_empty() || api::s(r, "title").to_lowercase().contains(&q)).collect();
        if self.key.borrow().0.is_empty() {
            self.show_empty(&tr("linux.tree.noWorkspace"));
            return;
        }
        if shown.is_empty() {
            self.show_empty(&tr("reports.empty"));
            return;
        }
        for r in shown {
            let row = gtk::ListBoxRow::new();
            row.set_widget_name(api::s(r, "id"));
            let bx = util::hbox(8);
            bx.set_margin_top(3);
            bx.set_margin_bottom(3);
            bx.append(&icons::image("report", 15));
            let t = util::label(api::s(r, "title"));
            util::ellipsize(&t);
            t.set_hexpand(true);
            bx.append(&t);
            if api::b(r, "shared") {
                let l = icons::image("link", 12);
                l.add_css_class("lemi-muted");
                l.set_tooltip_text(Some(&tr("reports.shared")));
                bx.append(&l);
            }
            let d = util::label(&super::format_relative(api::i(r, "updated_at")));
            d.add_css_class("lemi-muted");
            d.add_css_class("lemi-small");
            bx.append(&d);
            row.set_child(Some(&bx));
            row.set_tooltip_text(Some(&format!("{}\n{}", api::s(r, "title"), trf!("reports.updatedAt", t = util::format_time(api::i(r, "updated_at"))))));
            self.list.append(&row);
        }
        self.body.set_visible_child_name("list");
        self.highlight_active();
    }

    fn row_report(&self, row: &gtk::ListBoxRow) -> Option<Value> {
        let id = row.widget_name().to_string();
        self.reports.borrow().iter().find(|r| api::s(r, "id") == id).cloned()
    }

    // ---------- 新建 ----------

    fn create(&self) {
        let (server, ws) = self.key.borrow().clone();
        if ws.is_empty() {
            return;
        }
        let parent = util::root_window(&self.root);
        let w = self.me.borrow().clone();
        glib::spawn_future_local(async move {
            let Some(title) = dialogs::prompt(parent.as_ref(), &tr("reports.new"), &tr("reports.titleLabel"), "").await else { return };
            let title = title.trim().to_string();
            if title.is_empty() {
                return;
            }
            match api::post(&server, &format!("/workspaces/{}/reports", api::enc(&ws)), json!({"title": title, "body": ""})).await {
                Ok(v) => {
                    let rp = v.get("report").cloned().unwrap_or(Value::Null);
                    if let Some(p) = w.upgrade() {
                        p.reload();
                    }
                    // 新报告是空的：直接进入编辑
                    super::page::open(&server, api::s(&rp, "id"), api::s(&rp, "title"), true);
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    // ---------- 右键菜单 ----------

    /// 右键菜单的动作（在 `me` 设好之后调用）。
    fn install_actions(&self) {
        for name in ["open", "rename", "share", "delete"] {
            let a = gio::SimpleAction::new(name, None);
            let w = self.me.borrow().clone();
            let n = name.to_string();
            a.connect_activate(move |_, _| {
                let Some(p) = w.upgrade() else { return };
                let target = p.menu_target.borrow().clone();
                if let Some(r) = target {
                    p.run_action(&n, r);
                }
            });
            self.group.add_action(&a);
        }
        self.list.insert_action_group("rp", Some(&self.group));
    }

    fn set_action_enabled(&self, name: &str, on: bool) {
        if let Some(a) = self.group.lookup_action(name).and_downcast::<gio::SimpleAction>() {
            a.set_enabled(on);
        }
    }

    fn popup_menu(&self, r: Value, x: f64, y: f64) {
        let (server, ws) = self.key.borrow().clone();
        let rank = super::ws_rank(&server, &ws);
        let mut full = r.clone();
        full["workspace_id"] = json!(ws);
        self.set_action_enabled("rename", rank >= 2);
        self.set_action_enabled("share", super::can_manage(&server, &full));
        self.set_action_enabled("delete", rank >= 2 && super::can_manage(&server, &full));
        self.menu_target.replace(Some(full));
        let menu = gio::Menu::new();
        let s1 = gio::Menu::new();
        s1.append(Some(&tr("reports.open")), Some("rp.open"));
        s1.append(Some(&tr("common.rename")), Some("rp.rename"));
        s1.append(Some(&tr("reports.share")), Some("rp.share"));
        menu.append_section(None, &s1);
        let s2 = gio::Menu::new();
        s2.append(Some(&tr("common.delete")), Some("rp.delete"));
        menu.append_section(None, &s2);
        let pop = gtk::PopoverMenu::from_model(Some(&menu));
        pop.set_parent(&self.list);
        pop.set_has_arrow(false);
        pop.set_halign(gtk::Align::Start);
        pop.set_pointing_to(Some(&gdk::Rectangle::new(x as i32, y as i32, 1, 1)));
        pop.connect_closed(|p| {
            let p = p.clone();
            glib::idle_add_local_once(move || p.unparent());
        });
        pop.popup();
    }

    fn run_action(&self, name: &str, r: Value) {
        let (server, _) = self.key.borrow().clone();
        let id = api::s(&r, "id").to_string();
        let title = api::s(&r, "title").to_string();
        let parent = util::root_window(&self.root);
        match name {
            "open" => super::open(&server, &id, &title),
            "rename" => {
                let w = self.me.borrow().clone();
                glib::spawn_future_local(async move {
                    let Some(t) = dialogs::prompt(parent.as_ref(), &tr("common.rename"), &tr("reports.titleLabel"), &title).await else { return };
                    let t = t.trim().to_string();
                    if t.is_empty() || t == title {
                        return;
                    }
                    match api::put(&server, &format!("/reports/{}", api::enc(&id)), json!({"title": t})).await {
                        Ok(_) => {
                            super::notify_changed(&server, &id);
                            if let Some(p) = w.upgrade() {
                                p.reload();
                            }
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            }
            "share" => {
                glib::spawn_future_local(async move {
                    match api::get(&server, &format!("/reports/{}", api::enc(&id))).await {
                        Ok(v) => {
                            let rp = v.get("report").cloned().unwrap_or(Value::Null);
                            super::share::run(parent.as_ref(), &server, &rp).await;
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            }
            "delete" => {
                glib::spawn_future_local(async move {
                    super::page::delete_report(parent.as_ref(), &server, &id, &title).await;
                });
            }
            _ => {}
        }
    }
}
