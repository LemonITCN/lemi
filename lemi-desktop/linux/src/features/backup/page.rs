//! 「备份」标签（同网页版 BackupView.vue）：标题行（说明气泡、新建、刷新）、概览统计（计划数、运行中、24 小时成功 / 失败、
//! 存储占用）、分区切换（计划 / 运行记录 / 存储目标 / 还原记录）与各分区的筛选；内容区按分区各自滚动。
//! 一个工作空间一个标签（键 `backups:<服务器>:<空间>`），再次打开时切到要求的分区与连接筛选。

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::{Rc, Weak};
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::plans::{PlanActions, PlansPane};
use super::restore::RestoresPane;
use super::runs::RunsPane;
use super::targets::TargetsPane;
use super::{backup_conns, fetch, fetched, fmt_bytes, live, plans, runs, Choice, Scope, Switcher};
use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::ctx::{ctx, Topic};
use crate::core::model::Conn;
use crate::core::{icons, tr};
use crate::trf;
use crate::widgets::{dialogs, util};

const SECTIONS: [&str; 4] = ["plans", "runs", "targets", "restores"];

/// 打开（或切到）「备份」标签。
pub fn open(server: &str, ws: &str, section: &str, conn: Option<&str>) {
    let Some(wb) = crate::app::workbench() else { return };
    let key = format!("backups:{server}:{ws}");
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        if let Some(p) = ex.page.as_any().downcast_ref::<BackupPage>() {
            p.apply(section, conn);
        }
        return;
    }
    let page = BackupPage::new(Scope::new(server, ws), section, conn);
    wb.open(&key, page, false, true);
}

/// 已打开的「备份」标签（自测用）。
pub fn find(server: &str, ws: &str) -> Option<Rc<BackupPage>> {
    let wb = crate::app::workbench()?;
    let ex = wb.find_key(&format!("backups:{server}:{ws}"))?;
    let p = ex.page.as_any().downcast_ref::<BackupPage>()?;
    let rc = p.me.borrow().upgrade();
    rc
}

/// 页面的数据（计划、存储目标、目标类型、最近 200 条运行记录、能建计划的连接）。
#[derive(Default)]
pub struct Data {
    pub plans: Vec<Value>,
    pub targets: Vec<Value>,
    pub kinds: Vec<Value>,
    pub recent: Vec<Value>,
    pub conns: Vec<Conn>,
}

struct Stat {
    value: gtk::Label,
    sub: gtk::Label,
}

pub struct BackupPage {
    me: RefCell<Weak<BackupPage>>,
    pub scope: Scope,
    root: gtk::Box,
    stack: gtk::Stack,
    switcher: Rc<Switcher>,
    filters: gtk::Stack,
    plans_conn: Rc<Choice>,
    new_btn: gtk::Button,
    new_label: gtk::Label,
    stats: Vec<Stat>,
    section: RefCell<String>,
    conn_filter: RefCell<String>,
    pub data: RefCell<Data>,
    pub plans: Rc<PlansPane>,
    pub runs: Rc<RunsPane>,
    pub targets: Rc<TargetsPane>,
    pub restores: Rc<RestoresPane>,
    live_sub: Cell<u64>,
    conns_sub: Cell<u64>,
    reload_timer: RefCell<Option<glib::SourceId>>,
    loading: Cell<bool>,
    again: Cell<bool>,
    pub loaded: Cell<bool>,
    runs_loaded: Cell<bool>,
    restores_loaded: Cell<bool>,
}

fn section_or_default(s: &str) -> String {
    if SECTIONS.contains(&s) {
        s.to_string()
    } else {
        "plans".to_string()
    }
}

/// 概览里的一格：小号说明 + 数值（+ 附注）。
fn stat_tile(key: &str) -> (gtk::Box, Stat) {
    let bx = util::vbox(2);
    bx.add_css_class("lemi-card");
    bx.set_hexpand(true);
    let k = util::muted_line(key);
    k.add_css_class("lemi-small");
    bx.append(&k);
    let line = util::hbox(8);
    let value = util::label("—");
    value.add_css_class("lemi-title");
    line.append(&value);
    let sub = util::muted_line("");
    sub.add_css_class("lemi-small");
    sub.set_valign(gtk::Align::Baseline);
    value.set_valign(gtk::Align::Baseline);
    line.append(&sub);
    bx.append(&line);
    (bx, Stat { value, sub })
}

/// 分区内容的滚动外壳（左右留白，内容顶端对齐）。
fn scroller(child: &impl IsA<gtk::Widget>) -> gtk::ScrolledWindow {
    let sw = gtk::ScrolledWindow::new();
    sw.set_hscrollbar_policy(gtk::PolicyType::Never);
    sw.set_vexpand(true);
    let bx = util::vbox(0);
    bx.set_margin_start(20);
    bx.set_margin_end(20);
    bx.set_margin_top(14);
    bx.set_margin_bottom(20);
    bx.append(child);
    sw.set_child(Some(&bx));
    sw
}

impl BackupPage {
    fn new(scope: Scope, section: &str, conn: Option<&str>) -> Rc<Self> {
        let section = section_or_default(section);
        let root = util::vbox(0);
        let head = util::vbox(12);
        head.set_margin_top(14);
        head.set_margin_start(20);
        head.set_margin_end(20);
        head.set_margin_bottom(12);

        // 标题行
        let title_row = util::hbox(6);
        let title = util::label(&tr("backup.title"));
        title.add_css_class("lemi-title");
        title_row.append(&title);
        title_row.append(&util::info_tip(&tr("backup.intro")));
        title_row.append(&util::spacer());
        let new_btn = gtk::Button::new();
        let nb = util::hbox(6);
        nb.append(&icons::image("plus", 16));
        let new_label = util::label("");
        nb.append(&new_label);
        new_btn.set_child(Some(&nb));
        new_btn.add_css_class("suggested-action");
        title_row.append(&new_btn);
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        title_row.append(&refresh);
        head.append(&title_row);

        // 概览
        let stats_row = gtk::Box::new(gtk::Orientation::Horizontal, 10);
        stats_row.set_homogeneous(true);
        let mut stats = Vec::new();
        for k in ["backup.summary.plans", "backup.summary.running", "backup.summary.ok24", "backup.summary.fail24", "backup.summary.storage"] {
            let (w, s) = stat_tile(&tr(k));
            stats_row.append(&w);
            stats.push(s);
        }
        head.append(&stats_row);

        // 分区切换 + 筛选
        let bar = util::hbox(10);
        let opts: Vec<(String, String)> = SECTIONS.iter().map(|s| (s.to_string(), tr(&format!("backup.sections.{s}")))).collect();
        let switcher = Switcher::new(&opts, &section);
        bar.append(&switcher.widget);
        bar.append(&util::spacer());
        let filters = gtk::Stack::new();
        filters.set_hhomogeneous(false);
        filters.set_vhomogeneous(false);
        filters.set_halign(gtk::Align::End);
        let plans_conn = Choice::new(vec![(String::new(), tr("backup.allConns"))], "");
        plans_conn.dd.set_tooltip_text(Some(&tr("backup.filterConn")));
        filters.add_named(&plans_conn.dd, Some("plans"));
        bar.append(&filters);
        head.append(&bar);
        root.append(&head);
        root.append(&gtk::Separator::new(gtk::Orientation::Horizontal));

        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        stack.set_hhomogeneous(false);
        stack.set_vhomogeneous(false);
        root.append(&stack);

        let me: Rc<BackupPage> = Rc::new_cyclic(|weak: &Weak<BackupPage>| {
            let actions = PlanActions {
                edit: {
                    let w = weak.clone();
                    Rc::new(move |plan: Option<Value>, conn: Option<String>| {
                        if let Some(p) = w.upgrade() {
                            p.edit_plan(plan, conn);
                        }
                    })
                },
                run: {
                    let w = weak.clone();
                    Rc::new(move |plan: Value| {
                        if let Some(p) = w.upgrade() {
                            p.run_plan(plan);
                        }
                    })
                },
                remove: {
                    let w = weak.clone();
                    Rc::new(move |plan: Value| {
                        if let Some(p) = w.upgrade() {
                            p.remove_plan(plan);
                        }
                    })
                },
                open_run: {
                    let w = weak.clone();
                    Rc::new(move |id: String| {
                        if let Some(p) = w.upgrade() {
                            p.open_run(&id);
                        }
                    })
                },
                show_runs: {
                    let w = weak.clone();
                    Rc::new(move |plan: Value| {
                        if let Some(p) = w.upgrade() {
                            p.show_runs(&plan);
                        }
                    })
                },
            };
            let plans = PlansPane::new(scope.clone(), actions);
            let open_run: Rc<dyn Fn(String)> = {
                let w = weak.clone();
                Rc::new(move |id: String| {
                    if let Some(p) = w.upgrade() {
                        p.open_run(&id);
                    }
                })
            };
            let on_filter: Rc<dyn Fn(String, String)> = {
                let w = weak.clone();
                Rc::new(move |conn: String, _plan: String| {
                    if let Some(p) = w.upgrade() {
                        *p.conn_filter.borrow_mut() = conn.clone();
                        p.plans_conn.set_value(&conn);
                        p.render_plans();
                    }
                })
            };
            let runs = RunsPane::new(scope.clone(), open_run.clone(), on_filter);
            let changed: Rc<dyn Fn()> = {
                let w = weak.clone();
                Rc::new(move || {
                    if let Some(p) = w.upgrade() {
                        p.schedule_reload(0);
                    }
                })
            };
            let targets = TargetsPane::new(scope.clone(), changed);
            let restores = RestoresPane::new(scope.clone(), open_run);
            BackupPage {
                me: RefCell::new(weak.clone()),
                scope: scope.clone(),
                root,
                stack,
                switcher,
                filters,
                plans_conn,
                new_btn,
                new_label,
                stats,
                section: RefCell::new(section.clone()),
                conn_filter: RefCell::new(conn.unwrap_or("").to_string()),
                data: RefCell::new(Data::default()),
                plans,
                runs,
                targets,
                restores,
                live_sub: Cell::new(0),
                conns_sub: Cell::new(0),
                reload_timer: RefCell::new(None),
                loading: Cell::new(false),
                again: Cell::new(false),
                loaded: Cell::new(false),
                runs_loaded: Cell::new(false),
                restores_loaded: Cell::new(false),
            }
        });

        me.stack.add_named(&scroller(&me.plans.root), Some("plans"));
        me.stack.add_named(&scroller(&me.runs.root), Some("runs"));
        me.stack.add_named(&scroller(&me.targets.root), Some("targets"));
        me.stack.add_named(&scroller(&me.restores.root), Some("restores"));
        me.filters.add_named(&me.runs.filters, Some("runs"));
        let empty = util::hbox(0);
        me.filters.add_named(&empty, Some("none"));
        me.runs.set_filter(&me.conn_filter.borrow(), "", false);

        {
            let w = Rc::downgrade(&me);
            me.switcher.connect_changed(move |s| {
                if let Some(p) = w.upgrade() {
                    p.set_section(s);
                }
            });
        }
        {
            let w = Rc::downgrade(&me);
            me.plans_conn.connect_changed(move |c| {
                if let Some(p) = w.upgrade() {
                    *p.conn_filter.borrow_mut() = c.to_string();
                    p.runs.set_filter(c, "", p.runs_loaded.get());
                    p.render_plans();
                }
            });
        }
        {
            let w = Rc::downgrade(&me);
            refresh.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.refresh_all();
                }
            });
        }
        {
            let w = Rc::downgrade(&me);
            me.new_btn.connect_clicked(move |_| {
                let Some(p) = w.upgrade() else { return };
                if p.section.borrow().as_str() == "targets" {
                    p.targets.open_editor(None);
                } else {
                    let c = p.conn_filter.borrow().clone();
                    p.edit_plan(None, if c.is_empty() { None } else { Some(c) });
                }
            });
        }
        // 实时进度：运行中的计划与记录跟着走，备份或校验结束后重新读取
        {
            let w = Rc::downgrade(&me);
            let sub = live::on(move |server, p| {
                let Some(page) = w.upgrade() else { return };
                if server != page.scope.server || api::s(p, "workspace_id") != page.scope.ws {
                    return;
                }
                page.on_progress(p);
            });
            me.live_sub.set(sub);
        }
        {
            let w = Rc::downgrade(&me);
            let sub = ctx().on(Topic::Conns, move || {
                if let Some(p) = w.upgrade() {
                    if p.loaded.get() {
                        p.schedule_reload(200);
                    }
                }
            });
            me.conns_sub.set(sub);
        }
        me.set_section(&section);
        me.render_plans();
        me.schedule_reload(0);
        me
    }

    fn rc(&self) -> Option<Rc<BackupPage>> {
        self.me.borrow().upgrade()
    }

    /// 再次打开：切到要求的分区与连接筛选（空分区保持当前分区，没给连接表示看全部）。
    pub fn apply(&self, section: &str, conn: Option<&str>) {
        let c = conn.unwrap_or("").to_string();
        *self.conn_filter.borrow_mut() = c.clone();
        self.plans_conn.set_value(&c);
        self.runs.set_filter(&c, "", self.runs_loaded.get());
        self.render_plans();
        if !section.is_empty() {
            self.set_section(&section_or_default(section));
        }
        crate::app::refresh_tabs();
    }

    /// 正在读取或马上要读取（自测等它读完再截图）。
    pub fn busy(&self) -> bool {
        self.loading.get() || self.reload_timer.borrow().is_some()
    }

    pub fn section(&self) -> String {
        self.section.borrow().clone()
    }

    pub fn set_section(&self, s: &str) {
        let s = section_or_default(s);
        *self.section.borrow_mut() = s.clone();
        self.switcher.select(&s);
        self.stack.set_visible_child_name(&s);
        self.filters.set_visible_child_name(match s.as_str() {
            "plans" => "plans",
            "runs" => "runs",
            _ => "none",
        });
        let admin = self.scope.at_least("admin");
        match s.as_str() {
            "plans" => self.new_label.set_text(&tr("backup.newPlan")),
            "targets" => self.new_label.set_text(&tr("backup.targets.new")),
            _ => {}
        }
        self.new_btn.set_visible(admin && (s == "plans" || s == "targets"));
        if s == "runs" && !self.runs_loaded.replace(true) {
            self.runs.load(true);
        }
        if s == "restores" && !self.restores_loaded.replace(true) {
            self.restores.load(true);
        }
        crate::app::refresh_tabs();
    }

    /// 稍后重新读取（多次触发合并成一次）。
    pub fn schedule_reload(&self, ms: u64) {
        if let Some(id) = self.reload_timer.borrow_mut().take() {
            id.remove();
        }
        let w = self.me.borrow().clone();
        let id = glib::timeout_add_local_once(Duration::from_millis(ms), move || {
            let Some(p) = w.upgrade() else { return };
            p.reload_timer.borrow_mut().take();
            glib::spawn_future_local(async move { p.reload().await });
        });
        *self.reload_timer.borrow_mut() = Some(id);
    }

    /// 读计划、存储目标、目标类型、最近的运行记录与连接，刷新概览与各分区。
    pub async fn reload(self: &Rc<Self>) {
        if self.loading.replace(true) {
            self.again.set(true);
            return;
        }
        let sc = self.scope.clone();
        let need_kinds = self.data.borrow().kinds.is_empty();
        let hp = fetch(&sc.server, sc.path("/plans"), None);
        let ht = fetch(&sc.server, sc.path("/targets"), None);
        let hr = fetch(&sc.server, sc.path("/runs"), Some(json!({"limit": 200})));
        let hk = if need_kinds { Some(fetch(&sc.server, sc.path("/kinds"), None)) } else { None };
        let conns = backup_conns(&sc).await;
        let mut err: Option<String> = None;
        let mut take = |r: crate::core::rpc::RpcResult, key: &str| -> Option<Vec<Value>> {
            match r {
                Ok(v) => Some(api::arr(&v, key).to_vec()),
                Err(e) => {
                    if err.is_none() {
                        err = Some(e.text());
                    }
                    None
                }
            }
        };
        let plans = take(fetched(hp).await, "plans");
        let targets = take(fetched(ht).await, "targets");
        let recent = take(fetched(hr).await, "runs");
        let kinds = match hk {
            Some(h) => take(fetched(h).await, "kinds"),
            None => None,
        };
        {
            let mut d = self.data.borrow_mut();
            if let Some(v) = plans {
                d.plans = v;
            }
            if let Some(v) = targets {
                d.targets = v;
            }
            if let Some(v) = recent {
                for r in &v {
                    live::seed(&sc.server, r);
                }
                d.recent = v;
            }
            if let Some(v) = kinds {
                d.kinds = v;
            }
            d.conns = conns;
        }
        if let Some(e) = err {
            util::toast_error(&e);
        }
        self.loaded.set(true);
        self.render();
        self.loading.set(false);
        if self.again.replace(false) {
            let me = self.clone();
            glib::spawn_future_local(async move { me.reload().await });
        }
    }

    /// 刷新按钮：页面数据与当前分区的列表。
    fn refresh_all(self: &Rc<Self>) {
        self.schedule_reload(0);
        if self.runs_loaded.get() {
            self.runs.load(true);
        }
        if self.restores_loaded.get() {
            self.restores.load(true);
        }
    }

    fn render(&self) {
        let d = self.data.borrow();
        // 连接筛选：有备份方式的连接
        let mut opts = vec![(String::new(), tr("backup.allConns"))];
        opts.extend(d.conns.iter().map(|c| (c.id.clone(), c.name.clone())));
        self.plans_conn.set_options(opts, &self.conn_filter.borrow());
        self.runs.set_options(&d.plans, &d.conns);
        self.targets.set_data(&d.targets, &d.kinds, &d.plans, self.loaded.get());
        drop(d);
        self.render_stats();
        self.render_plans();
    }

    fn render_stats(&self) {
        let d = self.data.borrow();
        let day = glib::real_time() / 1000 - 86_400_000;
        let last: Vec<&Value> = d.recent.iter().filter(|r| api::i(r, "started_at") >= day).collect();
        let ok = last.iter().filter(|r| api::s(r, "status") == "success").count();
        let fail = last.iter().filter(|r| api::s(r, "status") == "failed").count();
        let running = live::running_count(&self.scope.server, &self.scope.ws);
        let usage = |k: &str| -> i64 { d.targets.iter().map(|t| t.get("usage").map(|u| api::i(u, k)).unwrap_or(0)).sum() };
        let set = |i: usize, v: String, class: Option<&str>| {
            let l = &self.stats[i].value;
            l.set_text(&v);
            for c in ["lemi-success", "lemi-danger", "lemi-accent"] {
                l.remove_css_class(c);
            }
            if let Some(c) = class {
                l.add_css_class(c);
            }
        };
        set(0, d.plans.len().to_string(), None);
        set(1, running.to_string(), if running > 0 { Some("lemi-accent") } else { None });
        set(2, ok.to_string(), Some("lemi-success"));
        set(3, fail.to_string(), if fail > 0 { Some("lemi-danger") } else { None });
        set(4, fmt_bytes(usage("bytes")), None);
        self.stats[4].sub.set_text(&trf!("backup.summary.files", n = usage("files")));
    }

    fn render_plans(&self) {
        let d = self.data.borrow();
        // 每个计划最近一次运行（列表按时间倒序）
        let mut last: HashMap<String, Value> = HashMap::new();
        for r in &d.recent {
            let pid = api::s(r, "plan_id");
            if !pid.is_empty() && !last.contains_key(pid) {
                last.insert(pid.to_string(), r.clone());
            }
        }
        self.plans.render(&d.plans, &last, &d.conns, &self.conn_filter.borrow(), self.loaded.get());
    }

    fn on_progress(&self, p: &Value) {
        let kind = api::s(p, "kind");
        let done = api::b(p, "done");
        if kind == "backup" {
            self.render_stats();
            self.plans.on_progress(p);
        }
        if self.runs_loaded.get() {
            self.runs.on_progress(p);
        }
        if self.restores_loaded.get() {
            self.restores.on_progress(p);
        }
        if done && (kind == "backup" || kind == "verify") {
            self.schedule_reload(400);
        }
    }

    // ---------- 计划的动作 ----------

    fn edit_plan(&self, plan: Option<Value>, conn: Option<String>) {
        let w = self.me.borrow().clone();
        let on_saved: Rc<dyn Fn()> = Rc::new(move || {
            if let Some(p) = w.upgrade() {
                p.schedule_reload(0);
            }
        });
        plans::open_editor(&self.scope, plan, conn, Some(on_saved));
    }

    fn run_plan(&self, plan: Value) {
        let Some(me) = self.rc() else { return };
        glib::spawn_future_local(async move {
            let id = api::s(&plan, "id").to_string();
            match api::post(&me.scope.server, &me.scope.path(&format!("/plans/{}/run", api::enc(&id))), json!({})).await {
                Ok(run) => {
                    live::seed(&me.scope.server, &run);
                    util::toast_ok(&tr("backup.started"));
                    {
                        let mut d = me.data.borrow_mut();
                        if let Some(p) = d.plans.iter_mut().find(|p| api::s(p, "id") == id) {
                            p["busy"] = json!(api::s(&run, "id"));
                        }
                        d.recent.insert(0, run);
                    }
                    me.render_plans();
                    me.render_stats();
                    if me.runs_loaded.get() {
                        me.runs.load(true);
                    }
                }
                Err(e) => {
                    util::toast_error(&e.text());
                    // 按钮点了以后先置灰：没运行起来（例如连接正忙）要恢复
                    me.render_plans();
                }
            }
        });
    }

    fn remove_plan(&self, plan: Value) {
        let Some(me) = self.rc() else { return };
        glib::spawn_future_local(async move {
            let parent = super::parent_of(&me.root);
            let msg = trf!("backup.deletePlanConfirm", name = api::s(&plan, "name"));
            if !dialogs::confirm(parent.as_ref(), &tr("backup.deletePlan"), &msg, &tr("common.delete"), true).await {
                return;
            }
            let id = api::s(&plan, "id").to_string();
            match api::del(&me.scope.server, &me.scope.path(&format!("/plans/{}", api::enc(&id)))).await {
                Ok(_) => me.schedule_reload(0),
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    pub fn open_run(&self, id: &str) {
        let w = self.me.borrow().clone();
        let changed: Rc<dyn Fn()> = Rc::new(move || {
            if let Some(p) = w.upgrade() {
                p.schedule_reload(0);
                if p.runs_loaded.get() {
                    p.runs.load(true);
                }
                if p.restores_loaded.get() {
                    p.restores.load(true);
                }
            }
        });
        let targets = self.data.borrow().targets.clone();
        runs::open_detail(&self.scope, id, targets, Some(changed));
    }

    /// 某个计划的运行记录：切到运行记录并按连接与计划筛选。
    fn show_runs(&self, plan: &Value) {
        let conn = api::s(plan, "connection_id").to_string();
        *self.conn_filter.borrow_mut() = conn.clone();
        self.plans_conn.set_value(&conn);
        self.runs.set_filter(&conn, api::s(plan, "id"), self.runs_loaded.get());
        self.set_section("runs");
    }
}

impl TabPage for BackupPage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "backups"
    }
    fn title(&self) -> String {
        let multi = ctx().server(&self.scope.server).map(|s| s.workspaces().len() > 1 || !s.is_local()).unwrap_or(false);
        let name = self.scope.ws_name();
        if multi && !name.is_empty() {
            format!("{} · {name}", tr("backup.title"))
        } else {
            tr("backup.title")
        }
    }
    fn icon(&self) -> &'static str {
        "archive"
    }
    fn server(&self) -> String {
        self.scope.server.clone()
    }
    fn on_close(&self) {
        live::off(self.live_sub.replace(0));
        let c = self.conns_sub.replace(0);
        if c != 0 {
            ctx().off(c);
        }
        if let Some(id) = self.reload_timer.borrow_mut().take() {
            id.remove();
        }
        self.runs.close();
        self.restores.close();
    }
    fn shortcut(&self, name: &str) -> bool {
        if name == "refresh" {
            if let Some(me) = self.rc() {
                me.refresh_all();
            }
            return true;
        }
        false
    }
    fn persist(&self) -> Value {
        json!({"kind": "backups", "server": self.scope.server, "ws": self.scope.ws, "section": self.section.borrow().clone()})
    }
    fn read_state(&self, _max_rows: usize) -> Value {
        let d = self.data.borrow();
        json!({"kind": "backups", "title": self.title(), "workspace_id": self.scope.ws, "section": self.section.borrow().clone(),
            "plans": d.plans.len(), "targets": d.targets.len()})
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}
