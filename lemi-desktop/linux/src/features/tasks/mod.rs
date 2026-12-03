//! 定时任务（智能体，docs/spec.md §16.8，参照网页版 modules/agent-tasks）：工作空间的「定时任务」标签。
//! 左边是任务列表（状态点、计划、是否暂停）；右边是所选任务：立即运行 / 停止、暂停 / 恢复、编辑（对话框）、删除，
//! 计划与下次 / 上次运行时间，运行记录（触发方式、状态、时长）与所选那次运行的结果、失败原因和完整对话；
//! 有运行中的记录时每 3 秒刷新一次。

mod editor;
mod schedule;

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::selftest::{self, Env, Report};
use crate::app::workbench::TabPage;
use crate::core::model::role_rank;
use crate::core::{api, icons, strings, tr};
use crate::features::health::kit::{self, Dot};
use crate::trf;
use crate::widgets::markdown::MarkdownView;
use crate::widgets::{dialogs, util};

/// 打开（或切到）某工作空间的「定时任务」标签；`task` 为选中的任务。
pub fn open_view(server: &str, ws: &str, task: Option<&str>) {
    let Some(wb) = crate::app::workbench() else { return };
    let key = format!("tasks:{server}:{ws}");
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        if let Some(t) = task.filter(|t| !t.is_empty()) {
            if let Some(p) = ex.page.as_any().downcast_ref::<TasksPage>().and_then(|p| p.me.borrow().upgrade()) {
                p.select(t);
            }
        }
        return;
    }
    let page = TasksPage::new(server, ws, task.unwrap_or(""));
    wb.open(&key, page, false, true);
}

/// 恢复上次打开的标签（kind = "tasks"）。
pub fn open_persisted(t: &Value) {
    let server = {
        let s = api::s(t, "server");
        if s.is_empty() {
            "local"
        } else {
            s
        }
    };
    let ws = api::s(t, "ws");
    if ws.is_empty() {
        return;
    }
    let task = api::s(t, "task");
    open_view(server, ws, if task.is_empty() { None } else { Some(task) });
}

fn find_page(server: &str, ws: &str) -> Option<Rc<TasksPage>> {
    let wb = crate::app::workbench()?;
    let ex = wb.find_key(&format!("tasks:{server}:{ws}"))?;
    let p = ex.page.as_any().downcast_ref::<TasksPage>()?.me.borrow().upgrade();
    p
}

/// 任务在列表里的状态点：运行中、上次的结果，没有运行过为灰色。
fn task_status(t: &Value) -> String {
    if api::b(t, "running") {
        return "running".into();
    }
    match api::s(t, "last_status") {
        "" => "unknown".into(),
        s => s.to_string(),
    }
}

fn task_sub(t: &Value) -> String {
    let mut s = schedule::describe(t.get("schedule").unwrap_or(&Value::Null));
    if !api::b(t, "enabled") {
        s.push_str(&format!(" · {}", tr("tasks.paused")));
    }
    s
}

fn status_badge_kind(st: &str) -> &'static str {
    match st {
        "done" => "success",
        "error" => "danger",
        "stopped" => "warning",
        "running" => "accent",
        _ => "",
    }
}

/// 列表里的一个任务。
struct TaskRow {
    id: String,
    row: gtk::ListBoxRow,
    dot: Dot,
    name: gtk::Label,
    sub: gtk::Label,
}

/// 运行记录里的一条。
struct RunRow {
    id: String,
    row: gtk::ListBoxRow,
}

pub struct TasksPage {
    root: gtk::Paned,
    server: String,
    ws: String,
    ws_name: String,
    admin: bool,
    me: RefCell<Weak<TasksPage>>,
    // 左边：任务列表
    list: gtk::ListBox,
    list_stack: gtk::Stack,
    tasks: RefCell<Vec<Value>>,
    rows: RefCell<Vec<TaskRow>>,
    selected: RefCell<String>,
    syncing: Cell<bool>,
    // 右边：所选任务
    detail: gtk::Stack,
    pick_label: gtk::Label,
    err_label: gtk::Label,
    title: gtk::Label,
    running_badge: gtk::Label,
    paused_badge: gtk::Label,
    run_btn: gtk::Button,
    stop_btn: gtk::Button,
    pause_btn: gtk::Button,
    facts: gtk::Box,
    task: RefCell<Value>,
    // 运行记录
    runs_list: gtk::ListBox,
    runs_stack: gtk::Stack,
    runs: RefCell<Vec<Value>>,
    run_rows: RefCell<Vec<RunRow>>,
    run_sel: RefCell<String>,
    run_syncing: Cell<bool>,
    run_stack: gtk::Stack,
    run_box: gtk::Box,
    transcript: gtk::Box,
    shown_conv: RefCell<String>,
    // 加载状态
    seq: Cell<u64>,
    tr_seq: Cell<u64>,
    list_loaded: Cell<bool>,
    task_loaded: Cell<bool>,
    runs_loaded: Cell<bool>,
    tr_loaded: Cell<bool>,
    poll: RefCell<Option<glib::SourceId>>,
    tick: RefCell<Option<glib::SourceId>>,
}

impl TasksPage {
    fn new(server: &str, ws: &str, task: &str) -> Rc<Self> {
        let admin = kit::ws_rank(server, ws) >= role_rank("admin");
        // ---------- 左边：任务列表 ----------
        let side = util::vbox(0);
        side.add_css_class("lemi-sidebar");
        side.set_size_request(250, -1);
        let head = util::hbox(4);
        head.add_css_class("lemi-toolbar");
        let title = util::heading(&tr("tasks.title"));
        title.set_margin_start(6);
        util::ellipsize(&title);
        head.append(&title);
        head.append(&util::info_tip(&tr("tasks.intro")));
        head.append(&util::spacer());
        let new_btn = util::icon_button("plus", &tr("tasks.new"));
        new_btn.set_visible(admin);
        head.append(&new_btn);
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        head.append(&refresh);
        side.append(&head);
        let list = gtk::ListBox::new();
        list.add_css_class("navigation-sidebar");
        list.set_selection_mode(gtk::SelectionMode::Single);
        let lsw = gtk::ScrolledWindow::new();
        lsw.set_hscrollbar_policy(gtk::PolicyType::Never);
        lsw.set_child(Some(&list));
        lsw.set_vexpand(true);
        let list_stack = gtk::Stack::new();
        list_stack.set_vexpand(true);
        list_stack.add_named(&lsw, Some("list"));
        let lempty = util::muted(&tr("tasks.noTasks"));
        lempty.set_xalign(0.5);
        lempty.set_valign(gtk::Align::Start);
        lempty.set_margin_top(24);
        list_stack.add_named(&lempty, Some("empty"));
        let lloading = util::spinner();
        lloading.set_valign(gtk::Align::Start);
        lloading.set_margin_top(24);
        list_stack.add_named(&lloading, Some("loading"));
        list_stack.set_visible_child_name("loading");
        side.append(&list_stack);

        // ---------- 右边：所选任务 ----------
        let body = util::vbox(12);
        let top = util::vbox(6);
        top.set_margin_top(16);
        top.set_margin_start(24);
        top.set_margin_end(24);
        let hrow = util::hbox(8);
        let title_l = util::label("");
        title_l.add_css_class("lemi-title");
        util::ellipsize(&title_l);
        hrow.append(&title_l);
        let running_badge = util::badge(&tr("tasks.status.running"), "accent");
        running_badge.set_visible(false);
        hrow.append(&running_badge);
        let paused_badge = util::badge(&tr("tasks.paused"), "");
        paused_badge.set_visible(false);
        hrow.append(&paused_badge);
        hrow.append(&util::spacer());
        let run_btn = util::button(Some("play"), &tr("tasks.runNow"));
        run_btn.add_css_class("suggested-action");
        let stop_btn = util::button(Some("stop"), &tr("tasks.stop"));
        stop_btn.set_visible(false);
        let pause_btn = gtk::Button::with_label(&tr("tasks.pause"));
        let edit_btn = util::icon_button("edit", &tr(if admin { "common.edit" } else { "tasks.settings" }));
        let del_btn = util::icon_button("trash", &tr("common.delete"));
        for b in [&run_btn, &stop_btn, &pause_btn, &del_btn] {
            b.set_visible(admin && b != &stop_btn);
        }
        hrow.append(&stop_btn);
        hrow.append(&run_btn);
        hrow.append(&pause_btn);
        hrow.append(&edit_btn);
        hrow.append(&del_btn);
        top.append(&hrow);
        let facts = util::hbox(16);
        top.append(&facts);
        body.append(&top);

        // 运行记录：左边列表，右边所选运行的详情与完整对话
        let runs_head = util::hbox(6);
        runs_head.set_margin_start(24);
        runs_head.set_margin_end(24);
        let rh = util::heading(&tr("tasks.runs"));
        runs_head.append(&rh);
        body.append(&runs_head);
        let runs_list = gtk::ListBox::new();
        runs_list.add_css_class("navigation-sidebar");
        runs_list.set_selection_mode(gtk::SelectionMode::Single);
        let rsw = gtk::ScrolledWindow::new();
        rsw.set_hscrollbar_policy(gtk::PolicyType::Never);
        rsw.set_child(Some(&runs_list));
        rsw.set_vexpand(true);
        let runs_stack = gtk::Stack::new();
        runs_stack.add_named(&rsw, Some("list"));
        let rempty = util::muted(&tr("tasks.noRuns"));
        rempty.set_xalign(0.5);
        rempty.set_valign(gtk::Align::Start);
        rempty.set_margin_top(18);
        runs_stack.add_named(&rempty, Some("empty"));
        runs_stack.set_visible_child_name("empty");
        let runs_frame = gtk::Frame::new(None);
        runs_frame.set_child(Some(&runs_stack));
        runs_frame.set_size_request(250, -1);
        runs_frame.set_margin_start(24);
        runs_frame.set_margin_bottom(16);
        let run_box = util::vbox(10);
        run_box.set_margin_start(4);
        run_box.set_margin_end(24);
        run_box.set_margin_bottom(24);
        let transcript = util::vbox(10);
        let dsw = gtk::ScrolledWindow::new();
        dsw.set_hscrollbar_policy(gtk::PolicyType::Never);
        dsw.set_child(Some(&run_box));
        dsw.set_vexpand(true);
        dsw.set_hexpand(true);
        let run_stack = gtk::Stack::new();
        run_stack.add_named(&dsw, Some("run"));
        let rnone = util::muted(&tr("tasks.pickRun"));
        rnone.set_valign(gtk::Align::Start);
        rnone.set_margin_top(18);
        run_stack.add_named(&rnone, Some("none"));
        run_stack.set_visible_child_name("none");
        let split = util::hbox(16);
        split.append(&runs_frame);
        split.append(&run_stack);
        split.set_vexpand(true);
        body.append(&split);

        let detail = gtk::Stack::new();
        detail.set_hexpand(true);
        let pick_box = util::vbox(10);
        pick_box.set_valign(gtk::Align::Center);
        pick_box.set_halign(gtk::Align::Center);
        let pick_icon = icons::image("task", 28);
        pick_icon.add_css_class("lemi-muted");
        pick_box.append(&pick_icon);
        let pick_label = util::muted(&tr("tasks.pick"));
        pick_label.set_xalign(0.5);
        pick_label.set_justify(gtk::Justification::Center);
        pick_label.set_max_width_chars(40);
        pick_box.append(&pick_label);
        let pick_new = util::button(Some("plus"), &tr("tasks.new"));
        pick_new.set_halign(gtk::Align::Center);
        pick_new.set_visible(admin);
        pick_box.append(&pick_new);
        detail.add_named(&pick_box, Some("pick"));
        detail.add_named(&body, Some("detail"));
        let err_label = util::muted("");
        err_label.set_xalign(0.5);
        err_label.set_valign(gtk::Align::Center);
        detail.add_named(&err_label, Some("error"));
        detail.set_visible_child_name("pick");

        let root = gtk::Paned::new(gtk::Orientation::Horizontal);
        root.set_start_child(Some(&side));
        root.set_end_child(Some(&detail));
        root.set_position(260);
        root.set_resize_start_child(false);
        root.set_shrink_start_child(false);
        root.set_shrink_end_child(true);
        root.set_vexpand(true);

        let page = Rc::new(TasksPage {
            root,
            server: server.to_string(),
            ws: ws.to_string(),
            ws_name: kit::ws_name(server, ws),
            admin,
            me: RefCell::new(Weak::new()),
            list: list.clone(),
            list_stack,
            tasks: RefCell::new(Vec::new()),
            rows: RefCell::new(Vec::new()),
            selected: RefCell::new(task.to_string()),
            syncing: Cell::new(false),
            detail,
            pick_label,
            err_label,
            title: title_l,
            running_badge,
            paused_badge,
            run_btn: run_btn.clone(),
            stop_btn: stop_btn.clone(),
            pause_btn: pause_btn.clone(),
            facts,
            task: RefCell::new(Value::Null),
            runs_list: runs_list.clone(),
            runs_stack,
            runs: RefCell::new(Vec::new()),
            run_rows: RefCell::new(Vec::new()),
            run_sel: RefCell::new(String::new()),
            run_syncing: Cell::new(false),
            run_stack,
            run_box,
            transcript,
            shown_conv: RefCell::new(String::new()),
            seq: Cell::new(0),
            tr_seq: Cell::new(0),
            list_loaded: Cell::new(false),
            task_loaded: Cell::new(false),
            runs_loaded: Cell::new(false),
            tr_loaded: Cell::new(false),
            poll: RefCell::new(None),
            tick: RefCell::new(None),
        });
        page.me.replace(Rc::downgrade(&page));

        {
            let w = Rc::downgrade(&page);
            list.connect_row_selected(move |_, row| {
                let (Some(me), Some(row)) = (w.upgrade(), row) else { return };
                if me.syncing.get() {
                    return;
                }
                let id = me.rows.borrow().iter().find(|r| r.row == *row).map(|r| r.id.clone());
                if let Some(id) = id {
                    if *me.selected.borrow() != id {
                        me.select(&id);
                    }
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            runs_list.connect_row_selected(move |_, row| {
                let (Some(me), Some(row)) = (w.upgrade(), row) else { return };
                if me.run_syncing.get() {
                    return;
                }
                let id = me.run_rows.borrow().iter().find(|r| r.row == *row).map(|r| r.id.clone());
                if let Some(id) = id {
                    me.select_run(&id);
                }
            });
        }
        for (b, act) in [(&refresh, "refresh"), (&new_btn, "new"), (&pick_new, "new"), (&run_btn, "run"), (&stop_btn, "stop"), (&pause_btn, "pause"), (&edit_btn, "edit"), (&del_btn, "delete")] {
            let w = Rc::downgrade(&page);
            b.connect_clicked(move |_| {
                let Some(me) = w.upgrade() else { return };
                match act {
                    "refresh" => me.reload_all(),
                    "new" => me.open_editor(true),
                    "run" => me.run_now(),
                    "stop" => me.stop(),
                    "pause" => me.toggle_enabled(),
                    "edit" => me.open_editor(false),
                    _ => me.remove(),
                }
            });
        }
        // 相对时间每 30 秒刷新一次
        {
            let w = Rc::downgrade(&page);
            let id = glib::timeout_add_local(Duration::from_secs(30), move || match w.upgrade() {
                Some(me) => {
                    me.update_header();
                    glib::ControlFlow::Continue
                }
                None => glib::ControlFlow::Break,
            });
            page.tick.replace(Some(id));
        }
        page.load_list();
        page
    }

    fn item(&self, id: &str) -> Option<Value> {
        self.tasks.borrow().iter().find(|t| api::s(t, "id") == id).cloned()
    }

    fn task_path(&self, tail: &str) -> String {
        let id = self.selected.borrow().clone();
        if tail.is_empty() {
            format!("/agent-tasks/{}", api::enc(&id))
        } else {
            format!("/agent-tasks/{}/{tail}", api::enc(&id))
        }
    }

    fn any_running(&self) -> bool {
        api::b(&self.task.borrow(), "running") || self.runs.borrow().iter().any(|r| api::s(r, "status") == "running")
    }

    /// 选中一个任务并加载它的详情与运行记录。
    pub fn select(self: &Rc<Self>, id: &str) {
        *self.selected.borrow_mut() = id.to_string();
        self.sync_selection();
        self.load_detail();
    }

    fn sync_selection(&self) {
        let sel = self.selected.borrow().clone();
        self.syncing.set(true);
        match self.rows.borrow().iter().find(|r| r.id == sel) {
            Some(r) => self.list.select_row(Some(&r.row)),
            None => self.list.unselect_all(),
        }
        self.syncing.set(false);
    }

    fn reload_all(self: &Rc<Self>) {
        self.load_list();
        if !self.selected.borrow().is_empty() {
            self.load_task();
            self.load_runs(None);
        }
    }

    // ---------- 任务列表 ----------

    fn load_list(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = format!("/workspaces/{}/agent-tasks", api::enc(&self.ws));
        glib::spawn_future_local(async move {
            let r = api::get(&server, &path).await;
            let Some(me) = w.upgrade() else { return };
            match r {
                Ok(v) => {
                    *me.tasks.borrow_mut() = api::arr(&v, "tasks").to_vec();
                    me.render_list();
                }
                Err(e) => {
                    if !me.list_loaded.get() {
                        me.list_stack.set_visible_child_name("empty");
                    }
                    util::toast_error(&e.text());
                }
            }
            me.list_loaded.set(true);
        });
    }

    fn render_list(self: &Rc<Self>) {
        // 已有的行就地更新（运行中轮询时不闪）
        let same = {
            let rows = self.rows.borrow();
            let tasks = self.tasks.borrow();
            rows.len() == tasks.len() && rows.iter().zip(tasks.iter()).all(|(r, t)| r.id == api::s(t, "id"))
        };
        if same && !self.rows.borrow().is_empty() {
            for t in self.tasks.borrow().iter() {
                if let Some(r) = self.rows.borrow().iter().find(|r| r.id == api::s(t, "id")) {
                    r.dot.set(&task_status(t));
                    r.name.set_text(api::s(t, "name"));
                    if api::b(t, "enabled") {
                        r.name.remove_css_class("lemi-muted")
                    } else {
                        r.name.add_css_class("lemi-muted")
                    }
                    r.sub.set_text(&task_sub(t));
                }
            }
        } else {
            util::clear_box_list(&self.list);
            let mut rows = Vec::new();
            for t in self.tasks.borrow().iter() {
                let bx = util::hbox(10);
                let dot = Dot::new(&task_status(t), 8);
                bx.append(&dot.area);
                let texts = util::vbox(1);
                texts.set_hexpand(true);
                let name = util::label(api::s(t, "name"));
                util::ellipsize(&name);
                if !api::b(t, "enabled") {
                    name.add_css_class("lemi-muted");
                }
                texts.append(&name);
                let sub = util::muted_line(&task_sub(t));
                sub.add_css_class("lemi-small");
                texts.append(&sub);
                bx.append(&texts);
                bx.set_margin_top(4);
                bx.set_margin_bottom(4);
                bx.set_margin_start(4);
                bx.set_margin_end(4);
                let row = gtk::ListBoxRow::new();
                row.set_child(Some(&bx));
                row.set_tooltip_text(Some(api::s(t, "name")));
                self.list.append(&row);
                rows.push(TaskRow { id: api::s(t, "id").to_string(), row, dot, name, sub });
            }
            *self.rows.borrow_mut() = rows;
        }
        let empty = self.tasks.borrow().is_empty();
        self.list_stack.set_visible_child_name(if empty { "empty" } else { "list" });
        if empty {
            self.selected.borrow_mut().clear();
            self.task.replace(Value::Null);
            self.pick_label.set_text(&tr(if self.admin { "tasks.emptyAdmin" } else { "tasks.empty" }));
            self.detail.set_visible_child_name("pick");
            self.task_loaded.set(true);
            self.runs_loaded.set(true);
            self.tr_loaded.set(true);
            return;
        }
        // 没选过、或选中的任务已经不在了（被删除）：选第一个
        let sel = self.selected.borrow().clone();
        if sel.is_empty() || self.item(&sel).is_none() {
            let first = api::s(&self.tasks.borrow()[0], "id").to_string();
            self.select(&first);
            return;
        }
        self.sync_selection();
        if self.seq.get() == 0 {
            self.load_detail();
        }
    }

    // ---------- 所选任务 ----------

    fn load_detail(self: &Rc<Self>) {
        if self.selected.borrow().is_empty() {
            self.detail.set_visible_child_name("pick");
            return;
        }
        self.seq.set(self.seq.get() + 1);
        self.task_loaded.set(false);
        self.runs_loaded.set(false);
        self.tr_loaded.set(false);
        self.task.replace(self.item(&self.selected.borrow()).unwrap_or(Value::Null));
        self.runs.borrow_mut().clear();
        self.run_sel.borrow_mut().clear();
        self.shown_conv.borrow_mut().clear();
        self.render_runs();
        self.detail.set_visible_child_name("detail");
        self.update_header();
        self.load_task();
        self.load_runs(None);
        crate::app::refresh_tabs();
    }

    fn load_task(self: &Rc<Self>) {
        let seq = self.seq.get();
        let id = self.selected.borrow().clone();
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.task_path("");
        glib::spawn_future_local(async move {
            let r = api::get(&server, &path).await;
            let Some(me) = w.upgrade() else { return };
            if me.seq.get() != seq || *me.selected.borrow() != id {
                return;
            }
            match r {
                Ok(v) => {
                    me.task.replace(v.get("task").cloned().unwrap_or(Value::Null));
                    me.detail.set_visible_child_name("detail");
                    me.update_header();
                    me.ensure_poll();
                }
                Err(e) => {
                    me.err_label.set_text(&e.text());
                    me.detail.set_visible_child_name("error");
                }
            }
            me.task_loaded.set(true);
        });
    }

    fn update_header(&self) {
        let t = self.task.borrow().clone();
        if t.is_null() {
            return;
        }
        self.title.set_text(api::s(&t, "name"));
        self.title.set_tooltip_text(Some(api::s(&t, "name")));
        let running = api::b(&t, "running");
        let enabled = api::b(&t, "enabled");
        self.running_badge.set_visible(running);
        self.paused_badge.set_visible(!running && !enabled);
        if self.admin {
            self.run_btn.set_visible(!running);
            self.stop_btn.set_visible(running);
            self.pause_btn.set_label(&tr(if enabled { "tasks.pause" } else { "tasks.resume" }));
        }
        util::clear_box(&self.facts);
        let sched = util::hbox(5);
        let ic = icons::image("clock", 13);
        ic.add_css_class("lemi-muted");
        sched.append(&ic);
        sched.append(&util::muted_line(&schedule::describe(t.get("schedule").unwrap_or(&Value::Null))));
        self.facts.append(&sched);
        let next = api::i(&t, "next_run_at");
        if enabled && next > 0 {
            self.facts.append(&util::muted_line(&trf!("tasks.nextRun", t = kit::datetime(next, false))));
        }
        let last = api::i(&t, "last_run_at");
        if last > 0 {
            let l = util::muted_line(&trf!("tasks.lastRun", t = kit::relative(last)));
            l.set_tooltip_text(Some(&kit::datetime(last, true)));
            self.facts.append(&l);
        }
        let model = api::s(&t, "model");
        let ml = util::muted_line(&format!("{} {}", tr("agent.model"), if model.is_empty() { tr("tasks.wsDefault") } else { model.rsplit('/').next().unwrap_or(model).to_string() }));
        ml.set_tooltip_text(Some(model));
        self.facts.append(&ml);
    }

    // ---------- 运行记录 ----------

    /// 读运行记录；`pick` 为要选中的运行（立即运行后）。
    fn load_runs(self: &Rc<Self>, pick: Option<String>) {
        let seq = self.seq.get();
        let id = self.selected.borrow().clone();
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.task_path("runs");
        glib::spawn_future_local(async move {
            let r = api::get_q(&server, &path, json!({"limit": "100"})).await;
            let Some(me) = w.upgrade() else { return };
            if me.seq.get() != seq || *me.selected.borrow() != id {
                return;
            }
            let was = me.selected_run().map(|r| api::s(&r, "status").to_string()).unwrap_or_default();
            match r {
                Ok(v) => *me.runs.borrow_mut() = api::arr(&v, "runs").to_vec(),
                Err(_) => me.runs.borrow_mut().clear(),
            }
            if let Some(p) = pick {
                *me.run_sel.borrow_mut() = p;
            }
            // 没选过或选中的已经不在了：选最新的一条
            let sel = me.run_sel.borrow().clone();
            if sel.is_empty() || !me.runs.borrow().iter().any(|r| api::s(r, "id") == sel) {
                let first = me.runs.borrow().first().map(|r| api::s(r, "id").to_string()).unwrap_or_default();
                *me.run_sel.borrow_mut() = first;
            }
            me.render_runs();
            let now = me.selected_run().map(|r| api::s(&r, "status").to_string()).unwrap_or_default();
            me.render_run(was == "running" || now == "running");
            me.runs_loaded.set(true);
            me.ensure_poll();
            // 运行都结束了：任务的状态与列表的状态点也要更新
            if was == "running" && now != "running" {
                me.load_task();
                me.load_list();
            }
        });
    }

    fn selected_run(&self) -> Option<Value> {
        let sel = self.run_sel.borrow().clone();
        self.runs.borrow().iter().find(|r| api::s(r, "id") == sel).cloned()
    }

    fn render_runs(&self) {
        util::clear_box_list(&self.runs_list);
        let mut rows = Vec::new();
        for r in self.runs.borrow().iter() {
            let st = api::s(r, "status");
            let bx = util::hbox(10);
            let dot = Dot::new(st, 8);
            bx.append(&dot.area);
            let texts = util::vbox(1);
            texts.set_hexpand(true);
            let when = util::label(&kit::datetime(api::i(r, "started_at"), false));
            texts.append(&when);
            let mut sub = format!("{} · {}", tr(&format!("tasks.trigger.{}", api::s(r, "trigger"))), tr(&format!("tasks.status.{st}")));
            let dur = kit::duration(api::i(r, "started_at"), api::i(r, "finished_at"));
            if !dur.is_empty() {
                sub.push_str(&format!(" · {dur}"));
            }
            let sl = util::muted_line(&sub);
            sl.add_css_class("lemi-small");
            texts.append(&sl);
            bx.append(&texts);
            bx.set_margin_top(3);
            bx.set_margin_bottom(3);
            bx.set_margin_start(2);
            bx.set_margin_end(2);
            let row = gtk::ListBoxRow::new();
            row.set_child(Some(&bx));
            self.runs_list.append(&row);
            rows.push(RunRow { id: api::s(r, "id").to_string(), row });
        }
        let empty = rows.is_empty();
        *self.run_rows.borrow_mut() = rows;
        self.runs_stack.set_visible_child_name(if empty { "empty" } else { "list" });
        let sel = self.run_sel.borrow().clone();
        self.run_syncing.set(true);
        match self.run_rows.borrow().iter().find(|r| r.id == sel) {
            Some(r) => self.runs_list.select_row(Some(&r.row)),
            None => self.runs_list.unselect_all(),
        }
        self.run_syncing.set(false);
        if empty {
            self.run_stack.set_visible_child_name("none");
        }
    }

    fn select_run(self: &Rc<Self>, id: &str) {
        if *self.run_sel.borrow() == id {
            return;
        }
        *self.run_sel.borrow_mut() = id.to_string();
        self.render_run(true);
    }

    /// 所选运行的详情：状态、时间、失败原因、结果摘要、完整对话。`reload` 为真时重读对话。
    fn render_run(self: &Rc<Self>, reload: bool) {
        let Some(run) = self.selected_run() else {
            self.run_stack.set_visible_child_name("none");
            self.tr_loaded.set(true);
            return;
        };
        self.run_stack.set_visible_child_name("run");
        // 对话区域保留（重读时才替换内容），其余重建
        util::clear_box(&self.run_box);
        let st = api::s(&run, "status").to_string();
        let head = util::hbox(8);
        head.append(&util::badge(&tr(&format!("tasks.status.{st}")), status_badge_kind(&st)));
        let started = api::i(&run, "started_at");
        let when = util::muted_line(&format!("{} · {}", kit::relative(started), tr(&format!("tasks.trigger.{}", api::s(&run, "trigger")))));
        when.set_tooltip_text(Some(&kit::datetime(started, true)));
        head.append(&when);
        let dur = kit::duration(started, api::i(&run, "finished_at"));
        if !dur.is_empty() {
            head.append(&util::muted_line(&dur));
        }
        head.append(&util::spacer());
        let report = api::s(&run, "report_id").to_string();
        if !report.is_empty() {
            let b = util::button(Some("report"), &tr("tasks.openReport"));
            b.add_css_class("flat");
            let server = self.server.clone();
            let title = api::s(&self.task.borrow(), "name").to_string();
            b.connect_clicked(move |_| crate::features::reports::open(&server, &report, &title));
            head.append(&b);
        }
        self.run_box.append(&head);
        let err = api::s(&run, "error");
        if !err.is_empty() {
            self.run_box.append(&kit::failure_note(err));
        }
        let summary = api::s(&run, "summary");
        if !summary.is_empty() && st != "running" {
            let card = kit::card(6);
            let cap = util::label(&tr("tasks.summary"));
            cap.add_css_class("lemi-section-title");
            card.append(&cap);
            let md = MarkdownView::new(&self.server);
            md.set_text(summary, false);
            card.append(&md.root);
            kit::keep(&md.root, "lemi-md", md.clone());
            self.run_box.append(&card);
        }
        let cap = util::label(&tr("tasks.transcript"));
        cap.add_css_class("lemi-section-title");
        self.run_box.append(&cap);
        self.run_box.append(&self.transcript);
        let conv = api::s(&run, "conversation_id").to_string();
        if conv.is_empty() {
            util::clear_box(&self.transcript);
            self.shown_conv.borrow_mut().clear();
            let l = util::muted(&tr(if st == "running" { "tasks.runningHint" } else { "tasks.noTranscript" }));
            self.transcript.append(&l);
            self.tr_loaded.set(true);
            return;
        }
        if !reload && *self.shown_conv.borrow() == conv {
            self.tr_loaded.set(true);
            return;
        }
        self.load_transcript(&run);
    }

    fn load_transcript(self: &Rc<Self>, run: &Value) {
        let seq = self.tr_seq.get() + 1;
        self.tr_seq.set(seq);
        self.tr_loaded.set(false);
        let run_id = api::s(run, "id").to_string();
        let conv = api::s(run, "conversation_id").to_string();
        let run_error = api::s(run, "error").to_string();
        if *self.shown_conv.borrow() != conv {
            util::clear_box(&self.transcript);
            self.transcript.append(&util::muted(&tr("common.loading")));
        }
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.task_path(&format!("runs/{}/transcript", api::enc(&run_id)));
        glib::spawn_future_local(async move {
            let r = api::get(&server, &path).await;
            let Some(me) = w.upgrade() else { return };
            if me.tr_seq.get() != seq || *me.run_sel.borrow() != run_id {
                return;
            }
            util::clear_box(&me.transcript);
            match r {
                Ok(v) => {
                    render_messages(&server, api::arr(&v, "messages"), &me.transcript, &run_error);
                    *me.shown_conv.borrow_mut() = conv;
                }
                Err(e) => {
                    me.transcript.append(&util::muted(&e.text()));
                }
            }
            me.tr_loaded.set(true);
        });
    }

    /// 有运行中的记录时每 3 秒刷新一次。
    fn ensure_poll(self: &Rc<Self>) {
        if !self.any_running() || self.poll.borrow().is_some() {
            return;
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local(Duration::from_secs(3), move || {
            let Some(me) = w.upgrade() else { return glib::ControlFlow::Break };
            if !me.any_running() {
                me.poll.borrow_mut().take();
                return glib::ControlFlow::Break;
            }
            me.load_runs(None);
            me.load_task();
            glib::ControlFlow::Continue
        });
        self.poll.replace(Some(id));
    }

    // ---------- 操作 ----------

    fn run_now(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.task_path("run");
        self.run_btn.set_sensitive(false);
        glib::spawn_future_local(async move {
            let r = api::post(&server, &path, json!({})).await;
            let Some(me) = w.upgrade() else { return };
            me.run_btn.set_sensitive(true);
            match r {
                Ok(v) => {
                    me.task.borrow_mut()["running"] = json!(true);
                    me.update_header();
                    me.load_runs(Some(api::s(&v, "run_id").to_string()));
                    me.load_list();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn stop(self: &Rc<Self>) {
        let server = self.server.clone();
        let path = self.task_path("stop");
        glib::spawn_future_local(async move {
            match api::post(&server, &path, json!({})).await {
                Ok(_) => util::toast_info(&tr("tasks.stopping")),
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn toggle_enabled(self: &Rc<Self>) {
        let t = self.task.borrow().clone();
        if t.is_null() {
            return;
        }
        let body = json!({
            "name": api::s(&t, "name"), "prompt": api::s(&t, "prompt"), "schedule": t.get("schedule").cloned().unwrap_or(Value::Null),
            "model": api::s(&t, "model"), "effort": api::s(&t, "effort"), "connections": t.get("connections").cloned().unwrap_or(json!({})),
            "channels": t.get("channels").cloned().unwrap_or(json!([])), "notify_on": api::s(&t, "notify_on"),
            "enabled": !api::b(&t, "enabled"), "owner_id": api::s(&t, "owner_id"),
        });
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.task_path("");
        glib::spawn_future_local(async move {
            let r = api::put(&server, &path, body).await;
            let Some(me) = w.upgrade() else { return };
            match r {
                Ok(v) => {
                    if let Some(nt) = v.get("task") {
                        let running = api::b(&me.task.borrow(), "running");
                        let mut nt = nt.clone();
                        nt["running"] = json!(running);
                        me.task.replace(nt);
                    }
                    me.update_header();
                    me.load_list();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn remove(self: &Rc<Self>) {
        let t = self.task.borrow().clone();
        if t.is_null() {
            return;
        }
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.task_path("");
        let parent = util::root_window(&self.root);
        glib::spawn_future_local(async move {
            if !dialogs::confirm(parent.as_ref(), &tr("tasks.deleteTitle"), &trf!("tasks.deleteConfirm", name = api::s(&t, "name")), &tr("common.delete"), true).await {
                return;
            }
            let r = api::del(&server, &path).await;
            let Some(me) = w.upgrade() else { return };
            match r {
                Ok(_) => {
                    me.selected.borrow_mut().clear();
                    me.task.replace(Value::Null);
                    me.load_list();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 新建（`new` 为真）或编辑所选任务。
    pub fn open_editor(self: &Rc<Self>, new: bool) {
        let task = if new { None } else { Some(self.task.borrow().clone()).filter(|t| !t.is_null()) };
        if !new && task.is_none() {
            return;
        }
        let w = Rc::downgrade(self);
        let (server, ws, admin) = (self.server.clone(), self.ws.clone(), self.admin);
        let parent = util::root_window(&self.root);
        glib::spawn_future_local(async move {
            let Some(saved) = editor::run(parent.as_ref(), &server, &ws, task.as_ref(), admin).await else { return };
            let Some(me) = w.upgrade() else { return };
            let id = api::s(&saved, "id").to_string();
            if new {
                *me.selected.borrow_mut() = id;
                me.seq.set(0);
                me.load_list();
            } else {
                let running = api::b(&me.task.borrow(), "running");
                let mut nt = saved.clone();
                nt["running"] = json!(running);
                me.task.replace(nt);
                me.update_header();
                me.load_list();
            }
        });
    }

    /// 自测：列表、任务、运行记录与对话都读到了。
    pub fn is_ready(&self) -> bool {
        self.list_loaded.get() && self.task_loaded.get() && self.runs_loaded.get() && self.tr_loaded.get()
    }
}

/// 运行记录的完整对话：失败的那条助手消息（模型请求失败等）不用页面错误框，
/// 与运行的失败原因相同时已在上方显示，不同时按运行记录的失败样式显示在原位置。
fn render_messages(server: &str, msgs: &[Value], into: &gtk::Box, run_error: &str) {
    let mut seg: Vec<Value> = Vec::new();
    let flush = |seg: &mut Vec<Value>| {
        if !seg.is_empty() {
            crate::features::agent::render_transcript(server, seg, into);
            seg.clear();
        }
    };
    for m in msgs {
        let parts = api::arr(m, "parts");
        let is_err = |p: &Value| api::s(p, "status") == "error" && api::s(p, "type") == "text";
        if api::s(m, "role") == "assistant" && parts.iter().any(is_err) {
            let rest: Vec<Value> = parts.iter().filter(|p| !is_err(p)).cloned().collect();
            if !rest.is_empty() {
                let mut m2 = m.clone();
                m2["parts"] = Value::Array(rest);
                seg.push(m2);
            }
            flush(&mut seg);
            for p in parts.iter().filter(|p| is_err(p)) {
                let e = p.get("data").and_then(|d| d.get("error")).and_then(Value::as_str).unwrap_or("");
                if !e.is_empty() && e != run_error {
                    into.append(&kit::failure_note(e));
                }
            }
        } else {
            seg.push(m.clone());
        }
    }
    flush(&mut seg);
    if msgs.is_empty() {
        into.append(&util::muted(&tr("tasks.noTranscript")));
    }
}

impl TabPage for TasksPage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "tasks"
    }
    fn title(&self) -> String {
        if self.ws_name.is_empty() {
            tr("tasks.title")
        } else {
            format!("{} · {}", tr("tasks.title"), self.ws_name)
        }
    }
    fn icon(&self) -> &'static str {
        "task"
    }
    fn server(&self) -> String {
        self.server.clone()
    }
    fn on_activate(&self) {
        self.update_header();
    }
    fn on_close(&self) {
        for t in [&self.poll, &self.tick] {
            if let Some(id) = t.borrow_mut().take() {
                id.remove();
            }
        }
    }
    fn shortcut(&self, name: &str) -> bool {
        if name == "refresh" {
            if let Some(me) = self.me.borrow().upgrade() {
                me.reload_all();
            }
            return true;
        }
        false
    }
    fn persist(&self) -> Value {
        json!({"kind": "tasks", "server": self.server, "ws": self.ws, "task": *self.selected.borrow()})
    }
    fn read_state(&self, _max_rows: usize) -> Value {
        let tasks: Vec<Value> = self
            .tasks
            .borrow()
            .iter()
            .map(|t| json!({"id": api::s(t, "id"), "name": api::s(t, "name"), "schedule": schedule::describe(t.get("schedule").unwrap_or(&Value::Null)), "enabled": api::b(t, "enabled"), "last_status": api::s(t, "last_status"), "running": api::b(t, "running")}))
            .collect();
        let runs: Vec<Value> =
            self.runs.borrow().iter().take(20).map(|r| json!({"id": api::s(r, "id"), "status": api::s(r, "status"), "started_at": api::i(r, "started_at"), "error": api::s(r, "error")})).collect();
        json!({"kind": "tasks", "title": self.title(), "workspace_id": self.ws, "selected": *self.selected.borrow(), "tasks": tasks, "runs": runs})
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}

// ---------- 自测 ----------

pub async fn selftest(rep: &mut Report, env: &Env) {
    let server = env.server.clone();
    let ws = env.ws.clone();
    let zh = strings::is_zh();
    let win: gtk::Widget = env.main.window.clone().upcast();
    let model_ref = api::s(&env.seed, "model_ref").to_string();
    // 通知渠道：通知模块自测建的 Webhook（单独跑时没有就不选）
    let channels: Vec<String> = match api::get(&server, &format!("/workspaces/{}/notify/channels", api::enc(&ws))).await {
        Ok(v) => api::arr(&v, "channels").iter().filter(|c| api::s(c, "kind") == "webhook").map(|c| api::s(c, "id").to_string()).take(1).collect(),
        Err(_) => Vec::new(),
    };
    let grant = json!({ env.conn.id.clone(): "read" });
    // 任务一：每天 9:00 巡检订单，用自测模型（地址是保留域名，运行会一直重试连接，运行一次后停止）
    let t1 = json!({
        "name": if zh { "每日订单巡检" } else { "Daily order check" },
        "prompt": if zh { "统计昨天各状态的订单数与金额，和前一天比较，变化超过 20% 的状态单独列出原因，最后写一份简短的报告。" } else { "Count yesterday's orders and revenue by status, compare with the day before, explain any status that changed by more than 20%, and write a short report." },
        "schedule": {"kind": "daily", "time": "09:00"},
        "model": model_ref, "effort": "", "connections": grant, "channels": channels, "notify_on": "failure", "enabled": true,
    });
    // 任务二：每月 1 日 8:30 的收入报告（已暂停），模型的供应商已经不存在：运行立即失败，用来展示失败的运行记录
    let t2 = json!({
        "name": if zh { "月度收入报告" } else { "Monthly revenue report" },
        "prompt": if zh { "汇总上个月的收入、订单数与客单价，按周画一张趋势图，写成报告。" } else { "Summarize last month's revenue, orders and average order value, chart the weekly trend and write a report." },
        "schedule": {"kind": "monthly", "day": 1, "time": "08:30"},
        "model": "retired-provider/legacy-model", "effort": "", "connections": grant, "channels": [], "notify_on": "always", "enabled": false,
    });
    let base = format!("/workspaces/{}/agent-tasks", api::enc(&ws));
    let mut ids = Vec::new();
    let mut errs = Vec::new();
    for body in [t1, t2] {
        match api::post(&server, &base, body).await {
            Ok(v) => ids.push(api::s(v.get("task").unwrap_or(&v), "id").to_string()),
            Err(e) => errs.push(selftest::err_text(e)),
        }
    }
    rep.check("tasks.create", if ids.len() == 2 { Ok(format!("{} tasks", ids.len())) } else { Err(errs.join("; ")) });
    if ids.len() != 2 {
        return;
    }
    let (id1, id2) = (ids[0].clone(), ids[1].clone());

    // 标签：选中任务一，立即运行（运行中的实时状态）
    open_view(&server, &ws, Some(&id1));
    let Some(page) = find_page(&server, &ws) else {
        rep.shot("tasks-view", &env.main.window, Some("tasks tab did not open".into())).await;
        return;
    };
    let p2 = page.clone();
    selftest::wait_until(10, move || p2.is_ready()).await;
    page.run_now();
    let p2 = page.clone();
    let running = selftest::wait_until(10, move || p2.runs.borrow().first().map(|r| api::s(r, "status") == "running").unwrap_or(false) && p2.is_ready()).await;
    selftest::settle(&win, 1500).await;
    rep.shot("tasks-view", &env.main.window, if running { None } else { Some("run did not show as running".into()) }).await;

    // 停止：运行记录变成「已停止」
    page.stop();
    let p2 = page.clone();
    let stopped = selftest::wait_until(30, move || !p2.any_running() && p2.runs.borrow().first().map(|r| api::s(r, "status") != "running").unwrap_or(false)).await;
    let st = page.runs.borrow().first().map(|r| api::s(r, "status").to_string()).unwrap_or_default();
    rep.check("tasks.run_stop", if stopped && st == "stopped" { Ok(format!("status {st}")) } else { Err(format!("stopped={stopped} status={st}")) });

    // 任务二：立即运行，模型的供应商不存在，运行失败；查看失败的运行记录与完整对话
    page.select(&id2);
    let p2 = page.clone();
    selftest::wait_until(10, move || p2.is_ready()).await;
    page.run_now();
    let p2 = page.clone();
    let failed = selftest::wait_until(20, move || !p2.any_running() && p2.runs.borrow().first().map(|r| api::s(r, "status") == "error").unwrap_or(false) && p2.is_ready()).await;
    let p2 = page.clone();
    selftest::wait_until(10, move || p2.is_ready() && !p2.shown_conv.borrow().is_empty()).await;
    selftest::settle(&win, 1500).await;
    let err = page.runs.borrow().first().map(|r| api::s(r, "error").to_string()).unwrap_or_default();
    rep.check("tasks.run_error", if failed && !err.is_empty() { Ok(err.clone()) } else { Err(format!("failed={failed} error={err}")) });
    rep.shot("tasks-run-transcript", &env.main.window, if failed { None } else { Some("run did not fail as expected".into()) }).await;

    // 编辑对话框（任务一）
    page.select(&id1);
    let p2 = page.clone();
    selftest::wait_until(10, move || p2.is_ready()).await;
    page.open_editor(false);
    let title = tr("linux.tasks.editTitle");
    let t2 = title.clone();
    if selftest::wait_until(10, move || selftest::window_titled(&t2).is_some()).await {
        if let Some(d) = selftest::window_titled(&title) {
            selftest::settle(d.upcast_ref(), 1500).await;
            rep.shot("tasks-editor", &d, None).await;
            // 下半部分：连接与档位、通知
            if let Some(sw) = selftest::find_all::<gtk::ScrolledWindow>(d.upcast_ref()).into_iter().next() {
                let adj = sw.vadjustment();
                adj.set_value(adj.upper() - adj.page_size());
                selftest::settle(d.upcast_ref(), 500).await;
                rep.shot("tasks-editor-bottom", &d, None).await;
            }
            d.close();
        }
    } else {
        rep.shot("tasks-editor", &env.main.window, Some("task editor did not open".into())).await;
    }
    selftest::settle(&win, 600).await;

    // 新建任务：计划的默认时区取 core.hello 的 timezone
    let hello_tz = api::s(&crate::core::ctx::ctx().hello.borrow(), "timezone").to_string();
    let def_tz = api::s(&schedule::default_spec(), "timezone").to_string();
    rep.check("tasks.default_timezone", if !hello_tz.is_empty() && def_tz == hello_tz { Ok(def_tz.clone()) } else { Err(format!("hello {hello_tz:?}, default {def_tz:?}")) });
    page.open_editor(true);
    let title = tr("tasks.new");
    let t2 = title.clone();
    if selftest::wait_until(10, move || selftest::window_titled(&t2).is_some()).await {
        if let Some(d) = selftest::window_titled(&title) {
            selftest::settle(d.upcast_ref(), 1500).await;
            rep.shot("tasks-editor-new", &d, None).await;
            d.close();
        }
    } else {
        rep.shot("tasks-editor-new", &env.main.window, Some("new task dialog did not open".into())).await;
    }
    selftest::settle(&win, 600).await;
}
