//! 计划（同网页版 PlansPane.vue 与 PlanEditor.vue）：按连接分组列出备份计划、最近一次结果与下次运行，运行中显示实时进度；
//! 新建 / 编辑计划的对话框（连接与方式、范围、压缩与加密、存储目标、执行时间、保留、还原校验、成功 / 失败通知）。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gio, glib};
use serde_json::{json, Value};

use super::live::{self, ProgressView};
use super::schedule::{self, ScheduleFields};
use super::{backup_conns, db_label, fmt_bytes, fmt_relative, fmt_time, method_label, status_badge, status_kind, tr_or, Choice, Scope};
use crate::core::ctx::ctx;
use crate::core::model::Conn;
use crate::core::{api, icons, strings, tr};
use crate::trf;
use crate::widgets::channel_picker::ChannelPicker;
use crate::widgets::dialogs::Dialog;
use crate::widgets::util;

/// 计划列表上的动作（由页面实现）。
pub struct PlanActions {
    /// 编辑（Some(计划)）或新建（None + 预选的连接）
    pub edit: Rc<dyn Fn(Option<Value>, Option<String>)>,
    pub run: Rc<dyn Fn(Value)>,
    pub remove: Rc<dyn Fn(Value)>,
    pub open_run: Rc<dyn Fn(String)>,
    pub show_runs: Rc<dyn Fn(Value)>,
}

/// 运行中的计划在列表里的部件：进度条与「立即备份」按钮。
struct RunningRow {
    progress: Rc<ProgressView>,
    run_btn: gtk::Button,
}

pub struct PlansPane {
    pub root: gtk::Box,
    scope: Scope,
    actions: PlanActions,
    rows: RefCell<HashMap<String, RunningRow>>,
}

impl PlansPane {
    pub fn new(scope: Scope, actions: PlanActions) -> Rc<Self> {
        let root = util::vbox(14);
        Rc::new(PlansPane { root, scope, actions, rows: RefCell::new(HashMap::new()) })
    }

    /// 按连接分组渲染。管理员还能看到没有计划、但驱动支持备份的连接（方便建计划）。
    pub fn render(&self, plans: &[Value], last_runs: &HashMap<String, Value>, conns: &[Conn], conn_filter: &str, loaded: bool) {
        util::clear_box(&self.root);
        self.rows.borrow_mut().clear();
        let admin = self.scope.at_least("admin");
        let member = self.scope.at_least("member");
        let mut ids: Vec<String> = Vec::new();
        for p in plans {
            let c = api::s(p, "connection_id").to_string();
            if !ids.contains(&c) {
                ids.push(c);
            }
        }
        if admin {
            for c in conns {
                if !ids.contains(&c.id) {
                    ids.push(c.id.clone());
                }
            }
        }
        let all_conns = self.scope.conns_cached();
        let conn_of = |id: &str| -> Option<Conn> { conns.iter().find(|c| c.id == id).cloned().or_else(|| all_conns.iter().find(|c| c.id == id).cloned()) };
        let mut groups: Vec<(String, Option<Conn>, Vec<&Value>)> = ids
            .into_iter()
            .filter(|id| conn_filter.is_empty() || id == conn_filter)
            .map(|id| {
                let ps: Vec<&Value> = plans.iter().filter(|p| api::s(p, "connection_id") == id).collect();
                let c = conn_of(&id);
                (id, c, ps)
            })
            .filter(|(_, c, ps)| c.is_some() || !ps.is_empty())
            .collect();
        groups.sort_by(|a, b| {
            let an = a.1.as_ref().map(|c| c.name.to_lowercase()).unwrap_or_default();
            let bn = b.1.as_ref().map(|c| c.name.to_lowercase()).unwrap_or_default();
            an.cmp(&bn)
        });
        if !loaded {
            let sp = util::spinner();
            sp.set_halign(gtk::Align::Center);
            sp.set_margin_top(40);
            self.root.append(&sp);
            return;
        }
        if groups.is_empty() {
            let es = util::empty_state("archive", &tr("backup.noPlans"), &tr("backup.noPlansHint"));
            es.set_margin_top(48);
            if admin {
                let b = util::button(Some("plus"), &tr("backup.newPlan"));
                b.set_halign(gtk::Align::Center);
                let edit = self.actions.edit.clone();
                let c = conn_filter.to_string();
                b.connect_clicked(move |_| edit(None, if c.is_empty() { None } else { Some(c.clone()) }));
                es.append(&b);
            }
            self.root.append(&es);
            return;
        }
        for (id, conn, ps) in groups {
            let frame = gtk::Frame::new(None);
            let bx = util::vbox(0);
            // 组头：连接、健康状态点、生产标记、新建计划
            let head = util::hbox(8);
            head.set_margin_top(8);
            head.set_margin_bottom(8);
            head.set_margin_start(12);
            head.set_margin_end(8);
            let driver = conn.as_ref().map(|c| c.driver.clone()).unwrap_or_default();
            head.append(&icons::image(if driver == "sqlite" { "file" } else { "server" }, 15));
            let name = util::label(&conn.as_ref().map(|c| c.name.clone()).unwrap_or_else(|| id.clone()));
            name.add_css_class("lemi-heading");
            util::ellipsize(&name);
            head.append(&name);
            if let Some(h) = ctx().health(&self.scope.server, &id) {
                let dot = gtk::Box::new(gtk::Orientation::Horizontal, 0);
                dot.add_css_class("lemi-dot");
                let st = api::s(&h, "status");
                if !st.is_empty() {
                    dot.add_css_class(st);
                }
                dot.set_valign(gtk::Align::Center);
                dot.set_tooltip_text(Some(&tr_or(&format!("health.status.{st}"), st)));
                head.append(&dot);
            }
            if conn.as_ref().map(|c| c.is_prod()).unwrap_or(false) {
                head.append(&util::badge("PROD", "danger"));
            }
            head.append(&util::spacer());
            if admin && conn.is_some() {
                let add = util::icon_button("plus", &tr("backup.newPlan"));
                let edit = self.actions.edit.clone();
                let cid = id.clone();
                add.connect_clicked(move |_| edit(None, Some(cid.clone())));
                head.append(&add);
            }
            bx.append(&head);
            bx.append(&gtk::Separator::new(gtk::Orientation::Horizontal));
            if ps.is_empty() {
                let none = util::hbox(8);
                none.set_margin_top(10);
                none.set_margin_bottom(10);
                none.set_margin_start(12);
                let l = util::label(&tr("backup.noPlanForConn"));
                l.add_css_class("lemi-muted");
                none.append(&l);
                if admin {
                    let link = gtk::Button::with_label(&tr("backup.addPlanForConn"));
                    link.add_css_class("flat");
                    link.add_css_class("lemi-accent");
                    let edit = self.actions.edit.clone();
                    let cid = id.clone();
                    link.connect_clicked(move |_| edit(None, Some(cid.clone())));
                    none.append(&link);
                }
                bx.append(&none);
            } else {
                let list = gtk::ListBox::new();
                list.add_css_class("rich-list");
                list.set_selection_mode(gtk::SelectionMode::None);
                for p in ps {
                    let row = self.plan_row(p, last_runs.get(api::s(p, "id")), member, admin);
                    list.append(&row);
                }
                {
                    let show = self.actions.show_runs.clone();
                    let plans: Vec<Value> = plans.iter().filter(|p| api::s(p, "connection_id") == id).cloned().collect();
                    list.connect_row_activated(move |_, row| {
                        let name = row.widget_name().to_string();
                        if let Some(p) = plans.iter().find(|p| api::s(p, "id") == name) {
                            show(p.clone());
                        }
                    });
                }
                bx.append(&list);
            }
            frame.set_child(Some(&bx));
            self.root.append(&frame);
        }
    }

    fn plan_row(&self, p: &Value, last: Option<&Value>, member: bool, admin: bool) -> gtk::ListBoxRow {
        let row = gtk::ListBoxRow::new();
        let pid = api::s(p, "id").to_string();
        row.set_widget_name(&pid);
        row.set_activatable(true);
        let hb = util::hbox(12);
        // 名称、方式、加密、停用；执行时间、下次运行、重试、库
        let main = util::vbox(3);
        main.set_hexpand(true);
        let t1 = util::hbox(6);
        let name = util::label(api::s(p, "name"));
        name.add_css_class("lemi-bold");
        util::ellipsize(&name);
        let enabled = api::b(p, "enabled");
        if !enabled {
            name.add_css_class("lemi-muted");
        }
        t1.append(&name);
        t1.append(&util::badge(&method_label(api::s(p, "method")), ""));
        if api::b(p, "encrypt") {
            let lk = icons::image("lock", 12);
            lk.add_css_class("lemi-muted");
            lk.set_tooltip_text(Some(&tr("backup.passphraseSet")));
            t1.append(&lk);
        }
        if !enabled {
            t1.append(&util::badge(&tr("backup.disabled"), ""));
        }
        main.append(&t1);
        let t2 = util::hbox(4);
        let clock = icons::image("clock", 12);
        clock.add_css_class("lemi-muted");
        t2.append(&clock);
        let sched = p.get("schedule").cloned().unwrap_or(Value::Null);
        let mut parts: Vec<String> = Vec::new();
        parts.push(if api::s(&sched, "kind") == "manual" || sched.is_null() { tr("backup.manualOnly") } else { schedule::describe(&sched) });
        let next = api::i(p, "next_run_at");
        if enabled && next > 0 {
            parts.push(trf!("backup.nextRun", t = fmt_time(next)));
        }
        let dbs: Vec<String> = api::arr(p, "databases").iter().filter_map(|x| x.as_str().map(String::from)).collect();
        if !dbs.is_empty() {
            parts.push(dbs.join(", "));
        }
        let sub = util::muted_line(&parts.join(" · "));
        sub.add_css_class("lemi-small");
        t2.append(&sub);
        let retry = api::i(p, "retry_at");
        if retry > 0 {
            let r = util::label(&format!("· {}", trf!("backup.retryAt", n = api::i(p, "retry_attempt"), t = fmt_time(retry))));
            r.add_css_class("lemi-warning");
            r.add_css_class("lemi-small");
            t2.append(&r);
        }
        main.append(&t2);
        let progress = ProgressView::new(true);
        progress.root.set_margin_top(4);
        progress.root.set_size_request(320, -1);
        progress.root.set_halign(gtk::Align::Start);
        let running = live::running_for_plan(&self.scope.server, &pid);
        let busy = !api::s(p, "busy").is_empty();
        match &running {
            Some(r) => progress.set(r),
            None if busy => progress.waiting(),
            None => progress.root.set_visible(false),
        }
        main.append(&progress.root);
        hb.append(&main);

        // 最近一次结果
        match last {
            Some(r) => {
                let b = gtk::Button::new();
                b.add_css_class("flat");
                b.set_valign(gtk::Align::Center);
                let bx = util::hbox(6);
                bx.append(&status_badge(api::s(r, "status")));
                let mut t = fmt_relative(api::i(r, "started_at"));
                let size = api::i(r, "size");
                if size > 0 {
                    t = format!("{t} · {}", fmt_bytes(size));
                }
                let l = util::label(&t);
                l.add_css_class("lemi-small");
                bx.append(&l);
                let vs = api::s(r, "verify_status");
                if !vs.is_empty() {
                    let icon = match vs {
                        "ok" => "check",
                        "failed" => "warning",
                        _ => "clock",
                    };
                    let img = icons::image(icon, 12);
                    match status_kind(vs) {
                        "success" => img.add_css_class("lemi-success"),
                        "danger" => img.add_css_class("lemi-danger"),
                        _ => img.add_css_class("lemi-accent"),
                    }
                    img.set_tooltip_text(Some(&tr_or(&format!("backup.verify.{vs}"), vs)));
                    bx.append(&img);
                }
                b.set_child(Some(&bx));
                b.set_tooltip_text(Some(&tr("backup.run.title")));
                let open = self.actions.open_run.clone();
                let id = api::s(r, "id").to_string();
                b.connect_clicked(move |_| open(id.clone()));
                hb.append(&b);
            }
            None => {
                let l = util::label(&tr("backup.neverRun"));
                l.add_css_class("lemi-muted");
                l.add_css_class("lemi-small");
                hb.append(&l);
            }
        }

        // 立即备份、更多
        let acts = util::hbox(4);
        acts.set_valign(gtk::Align::Center);
        let run_btn = util::button(Some("play"), &tr("backup.runNow"));
        run_btn.set_visible(member);
        run_btn.set_sensitive(running.is_none() && !busy);
        {
            let run = self.actions.run.clone();
            let p = p.clone();
            run_btn.connect_clicked(move |b| {
                b.set_sensitive(false);
                run(p.clone());
            });
        }
        acts.append(&run_btn);
        let more = gtk::MenuButton::new();
        more.set_child(Some(&icons::image("more", 16)));
        more.set_has_frame(false);
        more.set_tooltip_text(Some(&tr("common.more")));
        let menu = gio::Menu::new();
        let group = gio::SimpleActionGroup::new();
        let add = |name: &str, label: &str, f: Rc<dyn Fn(Value)>, p: &Value| {
            let a = gio::SimpleAction::new(name, None);
            let p = p.clone();
            a.connect_activate(move |_, _| f(p.clone()));
            group.add_action(&a);
            menu.append(Some(label), Some(&format!("plan.{name}")));
        };
        if admin {
            let edit = self.actions.edit.clone();
            add("edit", &tr("common.edit"), Rc::new(move |p| edit(Some(p), None)), p);
        }
        add("runs", &tr("backup.viewRuns"), self.actions.show_runs.clone(), p);
        if admin {
            let rm = gio::Menu::new();
            let a = gio::SimpleAction::new("delete", None);
            {
                let f = self.actions.remove.clone();
                let p = p.clone();
                a.connect_activate(move |_, _| f(p.clone()));
            }
            group.add_action(&a);
            rm.append(Some(&tr("common.delete")), Some("plan.delete"));
            menu.append_section(None, &rm);
        }
        more.insert_action_group("plan", Some(&group));
        more.set_menu_model(Some(&menu));
        acts.append(&more);
        hb.append(&acts);
        row.set_child(Some(&hb));
        self.rows.borrow_mut().insert(pid, RunningRow { progress, run_btn });
        row
    }

    /// 实时进度：运行中的计划显示进度条，「立即备份」不可点。
    pub fn on_progress(&self, p: &Value) {
        let pid = api::s(p, "plan_id");
        let rows = self.rows.borrow();
        let Some(r) = rows.get(pid) else { return };
        if api::b(p, "done") {
            r.progress.root.set_visible(false);
            r.run_btn.set_sensitive(true);
        } else {
            r.progress.set(p);
            r.progress.root.set_visible(true);
            r.run_btn.set_sensitive(false);
        }
    }
}

// ---------- 新建 / 编辑计划 ----------

/// 打开计划编辑对话框。`plan` 为 None 时新建（`conn` 预选连接）；保存后调用 `on_saved`。
pub fn open_editor(scope: &Scope, plan: Option<Value>, conn: Option<String>, on_saved: Option<Rc<dyn Fn()>>) {
    let scope = scope.clone();
    glib::spawn_future_local(async move {
        let ed = PlanEditor::build(scope, plan, conn).await;
        let saved = ed.run().await;
        if saved {
            if let Some(f) = on_saved {
                f();
            }
        }
    });
}

/// 一种备份方式（GET /backups/methods）。
#[derive(Clone)]
struct Method {
    id: String,
    available: bool,
    default: bool,
    reason: String,
    warnings: Vec<String>,
}

struct PlanEditor {
    scope: Scope,
    plan: Option<Value>,
    d: Rc<Dialog>,
    save: gtk::Button,
    name: gtk::Entry,
    conn: Rc<Choice>,
    conns: Vec<Conn>,
    /// 选了连接之后才显示的部分
    body: gtk::Box,
    method_box: gtk::Box,
    methods: RefCell<Vec<Method>>,
    method: RefCell<String>,
    select_dbs: Cell<bool>,
    need_verify_conn: Cell<bool>,
    scope_box: gtk::Box,
    all_dbs: gtk::CheckButton,
    some_dbs: gtk::CheckButton,
    dbs_flow: gtk::FlowBox,
    dbs: RefCell<Vec<String>>,
    compression: Rc<Choice>,
    level: gtk::Scale,
    level_row: gtk::Box,
    encrypt: gtk::Switch,
    pass_box: gtk::Box,
    pass1: gtk::PasswordEntry,
    pass2: gtk::PasswordEntry,
    pass_err: gtk::Label,
    targets_flow: gtk::FlowBox,
    targets: RefCell<Vec<String>>,
    target_list: RefCell<Vec<Value>>,
    no_targets: gtk::Label,
    sched: Rc<ScheduleFields>,
    ret_mode: Rc<Choice>,
    ret_count: gtk::SpinButton,
    ret_days: gtk::SpinButton,
    gfs_box: gtk::Box,
    gfs: Vec<(String, gtk::SpinButton)>,
    after: gtk::Switch,
    vsched: Rc<ScheduleFields>,
    vconn_row: gtk::Box,
    vconn: Rc<Choice>,
    vconn_tip: gtk::Box,
    verify_tip: gtk::Box,
    settings: RefCell<Value>,
    vconn_orig: RefCell<String>,
    notify_ok: Rc<ChannelPicker>,
    notify_fail: Rc<ChannelPicker>,
    enabled: gtk::Switch,
    busy: Cell<bool>,
}

/// 对话框里的一节：标题（可带说明气泡）+ 内容。
fn section(title: &str, tip: &str) -> (gtk::Box, gtk::Box) {
    let bx = util::vbox(8);
    bx.set_margin_top(18);
    let h = util::hbox(2);
    let l = util::label(title);
    l.add_css_class("lemi-heading");
    h.append(&l);
    if !tip.is_empty() {
        h.append(&util::info_tip(tip));
    }
    bx.append(&h);
    let content = util::vbox(8);
    bx.append(&content);
    (bx, content)
}

impl PlanEditor {
    async fn build(scope: Scope, plan: Option<Value>, conn_id: Option<String>) -> Rc<Self> {
        let p = plan.clone().unwrap_or(Value::Null);
        let editing = plan.is_some();
        let title = if editing { tr("backup.editPlan") } else { tr("backup.newPlan") };
        let d = Dialog::new(None, &title, 760);
        d.window.set_default_size(760, 720);
        d.window.present();
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_vexpand(true);
        sw.set_min_content_height(420);
        let content = util::vbox(0);
        content.set_margin_end(8);
        sw.set_child(Some(&content));
        d.content.append(&sw);

        let conns = backup_conns(&scope).await;
        let admin = scope.at_least("admin");

        // 名称与连接
        let g = util::FormGrid::new();
        let name = util::entry(api::s(&p, "name"), &tr("backup.form.namePh"));
        g.add(&tr("backup.form.name"), "", &name);
        let mut conn_opts: Vec<(String, String)> = vec![(String::new(), tr("backup.form.pickConn"))];
        conn_opts.extend(conns.iter().map(|c| (c.id.clone(), if c.is_prod() { format!("{} · PROD", c.name) } else { c.name.clone() })));
        let mut cur_conn = api::s(&p, "connection_id").to_string();
        if cur_conn.is_empty() {
            cur_conn = conn_id.unwrap_or_default();
        }
        if cur_conn.is_empty() && conns.len() == 1 {
            cur_conn = conns[0].id.clone();
        }
        let conn = Choice::new(conn_opts, &cur_conn);
        conn.dd.set_sensitive(!editing);
        g.add(&tr("backup.form.connection"), "", &conn.dd);
        content.append(&g.grid);

        let body = util::vbox(0);
        content.append(&body);

        // 方式
        let (sec, method_box) = section(&tr("backup.form.method"), "");
        body.append(&sec);

        // 范围
        let (sec, scope_box) = section(&tr("backup.form.scope"), "");
        let all_dbs = gtk::CheckButton::with_label(&tr("backup.form.allDbs"));
        let some_dbs = gtk::CheckButton::with_label(&tr("backup.form.someDbs"));
        some_dbs.set_group(Some(&all_dbs));
        let dbs_flow = gtk::FlowBox::new();
        dbs_flow.set_selection_mode(gtk::SelectionMode::None);
        dbs_flow.set_max_children_per_line(4);
        dbs_flow.set_row_spacing(4);
        dbs_flow.set_column_spacing(12);
        body.append(&sec);

        // 压缩与加密
        let (sec, cbox) = section(&tr("backup.form.compression"), "");
        let comp_opts = vec![("zstd".to_string(), tr("backup.form.zstd")), ("gzip".to_string(), tr("backup.form.gzip")), ("none".to_string(), tr("backup.form.none"))];
        let comp_now = match api::s(&p, "compression") {
            "" => "zstd".to_string(),
            c => c.to_string(),
        };
        let compression = Choice::new(comp_opts, &comp_now);
        let crow = util::hbox(16);
        crow.append(&compression.dd);
        let level_row = util::hbox(8);
        level_row.set_hexpand(true);
        let ll = util::label(&tr("backup.form.level"));
        ll.add_css_class("lemi-form-label");
        level_row.append(&ll);
        let max = if comp_now == "gzip" { 9.0 } else { 19.0 };
        let level = gtk::Scale::with_range(gtk::Orientation::Horizontal, 1.0, max, 1.0);
        level.set_digits(0);
        level.set_draw_value(true);
        level.set_value_pos(gtk::PositionType::Right);
        level.set_hexpand(true);
        let lv = api::i(&p, "compression_level");
        level.set_value(if lv > 0 { lv as f64 } else if comp_now == "gzip" { 6.0 } else { 5.0 });
        level_row.append(&level);
        level_row.set_visible(comp_now != "none");
        crow.append(&level_row);
        cbox.append(&crow);
        let erow = util::hbox(8);
        let encrypt = gtk::Switch::new();
        encrypt.set_valign(gtk::Align::Center);
        encrypt.set_active(api::b(&p, "encrypt"));
        erow.append(&encrypt);
        erow.append(&util::label(&tr("backup.form.encrypt")));
        erow.append(&util::info_tip(&tr("backup.form.passphraseHelp")));
        cbox.append(&erow);
        let pass_box = util::vbox(6);
        let pg = util::FormGrid::new();
        let kept = api::b(&p, "passphrase_set") && api::b(&p, "encrypt");
        let pass1 = util::password_entry(if kept { "" } else { "" });
        if kept {
            pass1.set_property("placeholder-text", tr("backup.form.passphraseKept"));
        }
        let pass2 = util::password_entry("");
        pg.add(&tr("backup.form.passphrase"), "", &pass1);
        pg.add(&tr("backup.form.passphraseRepeat"), "", &pass2);
        pass_box.append(&pg.grid);
        let pass_err = util::label("");
        pass_err.add_css_class("lemi-danger");
        pass_err.add_css_class("lemi-small");
        pass_err.set_visible(false);
        pass_box.append(&pass_err);
        pass_box.set_visible(encrypt.is_active());
        cbox.append(&pass_box);
        body.append(&sec);

        // 存储目标
        let (sec, tbox) = section(&tr("backup.form.targets"), "");
        let targets_flow = gtk::FlowBox::new();
        targets_flow.set_selection_mode(gtk::SelectionMode::None);
        targets_flow.set_max_children_per_line(4);
        targets_flow.set_row_spacing(4);
        targets_flow.set_column_spacing(12);
        let no_targets = util::label(&tr("backup.form.noTargets"));
        no_targets.add_css_class("lemi-muted");
        tbox.append(&no_targets);
        tbox.append(&targets_flow);
        let add_target = util::button(Some("plus"), &tr("backup.form.addTarget"));
        add_target.add_css_class("flat");
        add_target.set_halign(gtk::Align::Start);
        add_target.set_visible(admin);
        tbox.append(&add_target);
        body.append(&sec);

        // 执行时间
        let (sec, sbox) = section(&tr("backup.form.schedule"), "");
        let mut spec = p.get("schedule").cloned().unwrap_or(Value::Null);
        if spec.is_null() {
            spec = json!({"kind": "daily", "time": "03:00", "timezone": schedule::default_timezone()});
        }
        let sched = ScheduleFields::new(&spec, &[], None);
        sbox.append(&sched.root);
        body.append(&sec);

        // 保留
        let (sec, rbox) = section(&tr("backup.form.retention"), &tr("backup.form.retHelp"));
        let ret = p.get("retention").cloned().unwrap_or_else(|| json!({"mode": "count", "count": 7}));
        let ret_opts: Vec<(String, String)> = ["", "count", "days", "gfs"].iter().map(|m| (m.to_string(), tr(&format!("backup.form.retMode.{m}")))).collect();
        let mode_now = if plan.is_some() { api::s(&ret, "mode").to_string() } else { "count".to_string() };
        let ret_mode = Choice::new(ret_opts, &mode_now);
        let rrow = util::hbox(10);
        rrow.append(&ret_mode.dd);
        let num = |v: i64, def: i64, min: f64, max: f64| {
            let s = gtk::SpinButton::with_range(min, max, 1.0);
            s.set_value(if v > 0 { v as f64 } else { def as f64 });
            s
        };
        let ret_count = num(api::i(&ret, "count"), 7, 1.0, 10000.0);
        ret_count.set_tooltip_text(Some(&tr("backup.form.retCount")));
        let ret_days = num(api::i(&ret, "days"), 30, 1.0, 36500.0);
        ret_days.set_tooltip_text(Some(&tr("backup.form.retDays")));
        rrow.append(&ret_count);
        rrow.append(&ret_days);
        rbox.append(&rrow);
        let gfs_box = util::hbox(12);
        let mut gfs = Vec::new();
        for (k, def) in [("hourly", 0), ("daily", 7), ("weekly", 4), ("monthly", 6), ("yearly", 1)] {
            let col = util::vbox(4);
            let l = util::label(&tr(&format!("backup.form.gfs.{k}")));
            l.add_css_class("lemi-form-label");
            col.append(&l);
            let s = gtk::SpinButton::with_range(0.0, if k == "yearly" { 100.0 } else { 1000.0 }, 1.0);
            s.set_value(ret.get(k).and_then(Value::as_i64).unwrap_or(def) as f64);
            col.append(&s);
            gfs_box.append(&col);
            gfs.push((k.to_string(), s));
        }
        rbox.append(&gfs_box);
        body.append(&sec);

        // 还原校验
        let (sec, vbox) = section(&tr("backup.form.verify"), "");
        // 标题后的说明气泡随驱动变：不需要校验连接的驱动（SQLite）说明怎么校验
        let verify_tip = util::hbox(0);
        if let Some(h) = sec.first_child().and_downcast::<gtk::Box>() {
            h.append(&verify_tip);
        }
        let vr = p.get("verify").cloned().unwrap_or(Value::Null);
        let arow = util::hbox(8);
        let after = gtk::Switch::new();
        after.set_valign(gtk::Align::Center);
        after.set_active(api::b(&vr, "after_backup"));
        arow.append(&after);
        arow.append(&util::label(&tr("backup.form.afterBackup")));
        vbox.append(&arow);
        let vl = util::label(&tr("backup.form.verifySchedule"));
        vl.add_css_class("lemi-form-label");
        vl.set_margin_top(6);
        vbox.append(&vl);
        let vspec = vr.get("schedule").cloned().filter(|v| !v.is_null()).unwrap_or_else(|| json!({"kind": "manual", "time": "04:00", "weekdays": [0]}));
        let vsched = ScheduleFields::new(&vspec, &["manual", "daily", "weekly", "monthly"], Some(&tr("backup.verifySched.none")));
        vbox.append(&vsched.root);
        let vconn_row = util::hbox(10);
        vconn_row.set_margin_top(6);
        let vconn_tip = util::hbox(0);
        let vconn = Choice::new(vec![(String::new(), tr("backup.form.verifyConnNone"))], "");
        vconn.dd.set_sensitive(admin);
        if !admin {
            vconn.dd.set_tooltip_text(Some(&tr("backup.form.verifyConnAdminOnly")));
        }
        vconn_row.append(&vconn_tip);
        vconn_row.append(&vconn.dd);
        vconn_row.set_visible(false);
        vbox.append(&vconn_row);
        body.append(&sec);

        // 通知
        let (sec, nbox) = section(&tr("backup.form.notify"), "");
        let strs = |k: &str| -> Vec<String> { api::arr(&p, k).iter().filter_map(|x| x.as_str().map(String::from)).collect() };
        let notify_ok = ChannelPicker::new(&scope.server, &scope.ws, &strs("notify_success"), false);
        let notify_fail = ChannelPicker::new(&scope.server, &scope.ws, &strs("notify_failure"), false);
        let ng = util::FormGrid::new();
        ng.add(&tr("backup.form.notifySuccess"), "", &notify_ok.root);
        ng.add(&tr("backup.form.notifyFailure"), "", &notify_fail.root);
        nbox.append(&ng.grid);
        body.append(&sec);

        // 底部：按计划执行 · 取消 · 保存
        let en_row = util::hbox(8);
        let enabled = gtk::Switch::new();
        enabled.set_valign(gtk::Align::Center);
        enabled.set_active(plan.as_ref().map(|p| api::b(p, "enabled")).unwrap_or(true));
        en_row.append(&enabled);
        en_row.append(&util::label(&tr("backup.form.enabled")));
        d.footer_start.append(&en_row);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let save = d.add_button(&tr("common.save"), "save", "primary");

        let ed = Rc::new(PlanEditor {
            scope,
            plan,
            d,
            save,
            name,
            conn,
            conns,
            body,
            method_box,
            methods: RefCell::new(Vec::new()),
            method: RefCell::new(api::s(&p, "method").to_string()),
            select_dbs: Cell::new(false),
            need_verify_conn: Cell::new(false),
            scope_box,
            all_dbs,
            some_dbs,
            dbs_flow,
            dbs: RefCell::new(api::arr(&p, "databases").iter().filter_map(|x| x.as_str().map(String::from)).collect()),
            compression,
            level,
            level_row,
            encrypt,
            pass_box,
            pass1,
            pass2,
            pass_err,
            targets_flow,
            targets: RefCell::new(api::arr(&p, "targets").iter().filter_map(|x| x.as_str().map(String::from)).collect()),
            target_list: RefCell::new(Vec::new()),
            no_targets,
            sched,
            ret_mode,
            ret_count,
            ret_days,
            gfs_box,
            gfs,
            after,
            vsched,
            vconn_row,
            vconn,
            vconn_tip,
            verify_tip,
            settings: RefCell::new(json!({})),
            vconn_orig: RefCell::new(String::new()),
            notify_ok,
            notify_fail,
            enabled,
            busy: Cell::new(false),
        });
        ed.wire(&add_target);
        ed.sync_retention();
        // 空间备份设置（校验连接）与存储目标
        match api::get(&ed.scope.server, &ed.scope.path("/settings")).await {
            Ok(v) => {
                *ed.vconn_orig.borrow_mut() = api::s(&v, "verify_connection_id").to_string();
                *ed.settings.borrow_mut() = v;
            }
            Err(e) => util::toast_error(&e.text()),
        }
        ed.load_targets(None).await;
        ed.load_conn_info(false).await;
        ed.validate();
        ed
    }

    /// 连接各控件的改动。
    fn wire(self: &Rc<Self>, add_target: &gtk::Button) {
        let w = Rc::downgrade(self);
        let revalidate = move || {
            if let Some(ed) = w.upgrade() {
                ed.validate();
            }
        };
        let rv = Rc::new(revalidate);
        {
            let rv = rv.clone();
            self.name.connect_changed(move |_| rv());
        }
        {
            let w = Rc::downgrade(self);
            self.conn.connect_changed(move |_| {
                let Some(ed) = w.upgrade() else { return };
                glib::spawn_future_local(async move {
                    ed.load_conn_info(true).await;
                    ed.validate();
                });
            });
        }
        {
            let w = Rc::downgrade(self);
            self.compression.connect_changed(move |c| {
                let Some(ed) = w.upgrade() else { return };
                ed.level.set_range(1.0, if c == "gzip" { 9.0 } else { 19.0 });
                ed.level.set_value(if c == "gzip" { 6.0 } else { 5.0 });
                ed.level_row.set_visible(c != "none");
            });
        }
        {
            let w = Rc::downgrade(self);
            self.encrypt.connect_active_notify(move |s| {
                let Some(ed) = w.upgrade() else { return };
                ed.pass_box.set_visible(s.is_active());
                ed.validate();
            });
        }
        for e in [&self.pass1, &self.pass2] {
            let rv = rv.clone();
            e.connect_changed(move |_| rv());
        }
        {
            let rv = rv.clone();
            self.all_dbs.connect_toggled(move |_| rv());
        }
        {
            let w = Rc::downgrade(self);
            self.some_dbs.connect_toggled(move |b| {
                let Some(ed) = w.upgrade() else { return };
                ed.dbs_flow.set_visible(b.is_active());
                ed.validate();
            });
        }
        {
            let w = Rc::downgrade(self);
            self.ret_mode.connect_changed(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.sync_retention();
                }
            });
        }
        {
            let rv = rv.clone();
            self.sched.connect_changed(move || rv());
        }
        {
            let rv = rv.clone();
            self.vsched.connect_changed(move || rv());
        }
        {
            let w = Rc::downgrade(self);
            add_target.connect_clicked(move |_| {
                let Some(ed) = w.upgrade() else { return };
                let w2 = Rc::downgrade(&ed);
                super::targets::open_editor(
                    &ed.scope,
                    None,
                    Vec::new(),
                    Rc::new(move |t: Value| {
                        let Some(ed) = w2.upgrade() else { return };
                        let id = api::s(&t, "id").to_string();
                        glib::spawn_future_local(async move {
                            ed.load_targets(Some(id)).await;
                            ed.validate();
                        });
                    }),
                );
            });
        }
    }

    fn sync_retention(&self) {
        let m = self.ret_mode.value();
        self.ret_count.set_visible(m == "count");
        self.ret_days.set_visible(m == "days");
        self.gfs_box.set_visible(m == "gfs");
    }

    /// 读存储目标并渲染勾选框（`select` 为新建的目标，自动勾上）。
    async fn load_targets(self: &Rc<Self>, select: Option<String>) {
        let list = match api::get(&self.scope.server, &self.scope.path("/targets")).await {
            Ok(v) => api::arr(&v, "targets").to_vec(),
            Err(e) => {
                util::toast_error(&e.text());
                Vec::new()
            }
        };
        {
            let mut sel = self.targets.borrow_mut();
            if let Some(id) = select {
                if !sel.contains(&id) {
                    sel.push(id);
                }
            } else if self.plan.is_none() && sel.is_empty() && list.len() == 1 {
                sel.push(api::s(&list[0], "id").to_string());
            }
        }
        while let Some(c) = self.targets_flow.first_child() {
            self.targets_flow.remove(&c);
        }
        for t in &list {
            let id = api::s(t, "id").to_string();
            let cb = gtk::CheckButton::with_label(api::s(t, "name"));
            cb.set_active(self.targets.borrow().contains(&id));
            let w = Rc::downgrade(self);
            cb.connect_toggled(move |b| {
                let Some(ed) = w.upgrade() else { return };
                {
                    let mut sel = ed.targets.borrow_mut();
                    sel.retain(|x| *x != id);
                    if b.is_active() {
                        sel.push(id.clone());
                    }
                }
                ed.validate();
            });
            self.targets_flow.insert(&cb, -1);
        }
        self.no_targets.set_visible(list.is_empty());
        *self.target_list.borrow_mut() = list;
    }

    /// 连接变了：读这个连接可用的方式、能否选库与校验连接（同网页版 loadConnInfo）。
    async fn load_conn_info(self: &Rc<Self>, changed: bool) {
        let cid = self.conn.value();
        self.body.set_visible(!cid.is_empty());
        util::clear_box(&self.method_box);
        if changed {
            self.method.borrow_mut().clear();
            self.dbs.borrow_mut().clear();
        }
        if cid.is_empty() {
            return;
        }
        let sp = util::spinner();
        sp.set_halign(gtk::Align::Start);
        self.method_box.append(&sp);
        let r = api::get_q(&self.scope.server, &self.scope.path("/methods"), json!({"connection": cid})).await;
        util::clear_box(&self.method_box);
        let conn = self.conns.iter().find(|c| c.id == cid).cloned();
        match r {
            Ok(v) => {
                let methods: Vec<Method> = api::arr(&v, "methods")
                    .iter()
                    .map(|m| Method {
                        id: api::s(m, "id").to_string(),
                        available: api::b(m, "available"),
                        default: api::b(m, "default"),
                        reason: api::s(m, "reason").to_string(),
                        warnings: api::arr(m, "warnings").iter().filter_map(|x| x.as_str().map(String::from)).collect(),
                    })
                    .collect();
                self.select_dbs.set(api::b(&v, "select_databases"));
                self.need_verify_conn.set(api::b(&v, "verify_connection"));
                if self.method.borrow().is_empty() {
                    let m = methods.iter().find(|m| m.default && m.available).or_else(|| methods.iter().find(|m| m.available)).map(|m| m.id.clone()).unwrap_or_default();
                    *self.method.borrow_mut() = m;
                }
                *self.methods.borrow_mut() = methods;
            }
            Err(e) => {
                self.methods.borrow_mut().clear();
                self.method_box.append(&util::message_box("error", &e.text()));
            }
        }
        self.render_methods();
        // 范围：MySQL 选库，PostgreSQL 选模式，SQLite 整个文件
        util::clear_box(&self.scope_box);
        if !self.select_dbs.get() {
            let l = util::label(&tr("backup.form.sqliteScope"));
            l.add_css_class("lemi-muted");
            self.scope_box.append(&l);
        } else {
            let mysql = conn.as_ref().map(|c| c.driver == "mysql").unwrap_or(false);
            let word = conn.as_ref().and_then(|c| ctx().driver(&self.scope.server, &c.driver)).map(|d| {
                let lv = if strings::is_zh() { d.levels } else { d.levels_en };
                api::s(&lv, "db").to_string()
            });
            let word = word.unwrap_or_default();
            if mysql || word.is_empty() {
                self.all_dbs.set_label(Some(&tr("backup.form.allDbs")));
                self.some_dbs.set_label(Some(&tr("backup.form.someDbs")));
            } else {
                self.all_dbs.set_label(Some(&trf!("backup.form.allOf", what = word)));
                self.some_dbs.set_label(Some(&trf!("backup.form.someOf", what = word)));
            }
            let row = util::hbox(16);
            row.append(&self.all_dbs);
            row.append(&self.some_dbs);
            self.scope_box.append(&row);
            let some = !self.dbs.borrow().is_empty();
            if some {
                self.some_dbs.set_active(true);
            } else {
                self.all_dbs.set_active(true);
            }
            self.dbs_flow.set_visible(some);
            self.scope_box.append(&self.dbs_flow);
            while let Some(c) = self.dbs_flow.first_child() {
                self.dbs_flow.remove(&c);
            }
            let loading = util::muted_line(&tr("backup.form.loadingDbs"));
            self.dbs_flow.insert(&loading, -1);
            let driver = conn.as_ref().map(|c| c.driver.clone()).unwrap_or_default();
            let relational = ctx().driver(&self.scope.server, &driver).map(|d| d.model.is_empty() || d.model == "relational").unwrap_or(true);
            let r = if relational {
                api::get(&self.scope.server, &format!("/connections/{}/databases", api::enc(&cid))).await.map(|v| {
                    api::arr(&v, "databases").iter().filter(|d| !api::b(d, "system")).map(|d| api::s(d, "name").to_string()).collect::<Vec<String>>()
                })
            } else {
                // 非关系库没有 /databases：取对象树根层的库（同网页版）
                api::get(&self.scope.server, &format!("/connections/{}/nav", api::enc(&cid))).await.map(|v| {
                    api::arr(&v, "nodes")
                        .iter()
                        .filter(|n| api::s(n, "kind") == "database" && !api::b(n, "system"))
                        .map(|n| {
                            let db = n.get("ref").map(|r| api::s(r, "db").to_string()).unwrap_or_default();
                            if db.is_empty() {
                                api::s(n, "name").to_string()
                            } else {
                                db
                            }
                        })
                        .collect::<Vec<String>>()
                })
            };
            while let Some(c) = self.dbs_flow.first_child() {
                self.dbs_flow.remove(&c);
            }
            match r {
                Ok(names) => {
                    if names.is_empty() {
                        self.dbs_flow.insert(&util::muted_line(&tr("backup.form.noDbs")), -1);
                    }
                    for n in names {
                        let cb = gtk::CheckButton::with_label(&db_label(&driver, &n));
                        cb.set_active(self.dbs.borrow().contains(&n));
                        let w = Rc::downgrade(self);
                        cb.connect_toggled(move |b| {
                            let Some(ed) = w.upgrade() else { return };
                            {
                                let mut dbs = ed.dbs.borrow_mut();
                                dbs.retain(|x| *x != n);
                                if b.is_active() {
                                    dbs.push(n.clone());
                                }
                            }
                            ed.validate();
                        });
                        self.dbs_flow.insert(&cb, -1);
                    }
                }
                Err(e) => util::toast_error(&e.text()),
            }
        }
        // 校验连接（MySQL 用旧字段 verify_connection_id，其他驱动按驱动取）
        let need = self.need_verify_conn.get();
        self.vconn_row.set_visible(need);
        util::clear_box(&self.verify_tip);
        if !need {
            self.verify_tip.append(&util::info_tip(&tr("backup.form.sqliteVerify")));
        }
        if need {
            let driver = conn.as_ref().map(|c| c.driver.clone()).unwrap_or_default();
            let mysql = driver == "mysql";
            let s = self.settings.borrow().clone();
            let cur = if mysql {
                api::s(&s, "verify_connection_id").to_string()
            } else {
                s.get("verify_connections").map(|m| api::s(m, &driver).to_string()).unwrap_or_default()
            };
            *self.vconn_orig.borrow_mut() = cur.clone();
            let mut opts = vec![(String::new(), tr("backup.form.verifyConnNone"))];
            let all = self.scope.conns().await;
            opts.extend(all.iter().filter(|c| c.driver == driver && !c.read_only).map(|c| (c.id.clone(), c.name.clone())));
            self.vconn.set_options(opts, &cur);
            util::clear_box(&self.vconn_tip);
            let tip = match driver.as_str() {
                "mysql" => tr("backup.form.verifyConnHelp"),
                "mongodb" => tr("backup.form.verifyConnHelpMongo"),
                "redis" => tr("backup.form.verifyConnHelpRedis"),
                _ => tr("backup.form.verifyConnHelpPg"),
            };
            self.vconn_tip.append(&util::label_with_tip(&tr("backup.form.verifyConn"), &tip));
        }
    }

    /// 方式：单选，不可用的置灰并写明原因，警告逐条列出。
    fn render_methods(self: &Rc<Self>) {
        util::clear_box(&self.method_box);
        let cid = self.conn.value();
        let driver = self.conns.iter().find(|c| c.id == cid).map(|c| c.driver.clone()).unwrap_or_default();
        let methods = self.methods.borrow().clone();
        let cur = self.method.borrow().clone();
        let mut first: Option<gtk::CheckButton> = None;
        for m in &methods {
            let col = util::vbox(2);
            let row = util::hbox(6);
            let cb = gtk::CheckButton::with_label(&method_label(&m.id));
            if let Some(f) = &first {
                cb.set_group(Some(f));
            } else {
                first = Some(cb.clone());
            }
            cb.set_active(m.id == cur);
            cb.set_sensitive(m.available);
            row.append(&cb);
            if m.available {
                let special = format!("backup.methodHelp.{}_{}", m.id, driver);
                let help = if strings::has(&special) { tr(&special) } else { tr_or(&format!("backup.methodHelp.{}", m.id), "") };
                if !help.is_empty() {
                    row.append(&util::info_tip(&help));
                }
            } else {
                row.append(&util::badge(&tr("backup.unavailable"), ""));
            }
            col.append(&row);
            if !m.available && !m.reason.is_empty() {
                let l = util::muted(&m.reason);
                l.add_css_class("lemi-small");
                l.set_max_width_chars(80);
                l.set_margin_start(28);
                col.append(&l);
            }
            for wn in &m.warnings {
                let l = util::label(wn);
                l.add_css_class("lemi-warning");
                l.add_css_class("lemi-small");
                l.set_wrap(true);
                l.set_max_width_chars(80);
                l.set_margin_start(28);
                col.append(&l);
            }
            let w = Rc::downgrade(self);
            let id = m.id.clone();
            cb.connect_toggled(move |b| {
                let Some(ed) = w.upgrade() else { return };
                if b.is_active() {
                    *ed.method.borrow_mut() = id.clone();
                    ed.validate();
                }
            });
            self.method_box.append(&col);
        }
    }

    /// 备份密码的问题（同网页版 passError）。
    fn pass_error(&self) -> String {
        if !self.encrypt.is_active() {
            return String::new();
        }
        let p1 = self.pass1.text().to_string();
        let p2 = self.pass2.text().to_string();
        let plan = self.plan.as_ref();
        let need = !plan.map(|p| api::b(p, "passphrase_set")).unwrap_or(false) || plan.map(|p| !api::b(p, "encrypt")).unwrap_or(true);
        if p1.is_empty() && !need {
            return String::new();
        }
        if p1.chars().count() < 12 {
            return tr("backup.form.passphraseShort");
        }
        if p1 != p2 {
            return tr("backup.form.passphraseMismatch");
        }
        String::new()
    }

    fn validate(&self) -> bool {
        let perr = self.pass_error();
        let typed = !self.pass1.text().is_empty() || !self.pass2.text().is_empty();
        self.pass_err.set_text(&perr);
        self.pass_err.set_visible(!perr.is_empty() && typed);
        let method = self.method.borrow().clone();
        let avail = self.methods.borrow().iter().find(|m| m.id == method).map(|m| m.available).unwrap_or(false);
        let dbs_ok = self.all_dbs.is_active() || !self.select_dbs.get() || !self.dbs.borrow().is_empty();
        let ok = !self.name.text().trim().is_empty()
            && !self.conn.value().is_empty()
            && !method.is_empty()
            && avail
            && !self.targets.borrow().is_empty()
            && dbs_ok
            && perr.is_empty()
            && self.sched.valid()
            && self.vsched.valid()
            && !self.busy.get();
        self.save.set_sensitive(ok);
        ok
    }

    fn retention(&self) -> Value {
        match self.ret_mode.value().as_str() {
            "count" => json!({"mode": "count", "count": self.ret_count.value_as_int()}),
            "days" => json!({"mode": "days", "days": self.ret_days.value_as_int()}),
            "gfs" => {
                let mut v = json!({"mode": "gfs"});
                for (k, s) in &self.gfs {
                    v[k.as_str()] = json!(s.value_as_int());
                }
                v
            }
            _ => json!({"mode": ""}),
        }
    }

    /// 等对话框结束：保存成功返回 true。
    async fn run(self: &Rc<Self>) -> bool {
        loop {
            match self.d.run().await.as_deref() {
                Some("save") => {
                    if !self.validate() {
                        continue;
                    }
                    if self.save_plan().await {
                        self.d.close();
                        return true;
                    }
                }
                _ => {
                    self.d.close();
                    return false;
                }
            }
        }
    }

    async fn save_plan(self: &Rc<Self>) -> bool {
        self.busy.set(true);
        self.save.set_sensitive(false);
        let r = self.do_save().await;
        self.busy.set(false);
        self.validate();
        match r {
            Ok(_) => {
                util::toast_ok(&tr("common.saved"));
                true
            }
            Err(e) => {
                util::toast_error(&e.text());
                false
            }
        }
    }

    async fn do_save(&self) -> Result<Value, crate::core::rpc::RpcError> {
        let sc = &self.scope;
        let cid = self.conn.value();
        // 校验连接（空间管理员才能改）：设置是部分更新，只发这个驱动的这一项（空串表示清除），返回保存后的完整设置
        if self.need_verify_conn.get() && sc.at_least("admin") {
            let v = self.vconn.value();
            if v != *self.vconn_orig.borrow() {
                let driver = self.conns.iter().find(|c| c.id == cid).map(|c| c.driver.clone()).unwrap_or_default();
                let body = if driver == "mysql" { json!({"verify_connection_id": v}) } else { json!({"verify_connections": {driver.as_str(): v}}) };
                let saved = api::put(&sc.server, &sc.path("/settings"), body).await?;
                if saved.is_object() {
                    *self.settings.borrow_mut() = saved;
                }
                *self.vconn_orig.borrow_mut() = v;
            }
        }
        let comp = self.compression.value();
        let vs = if self.vsched.kind() == "manual" { Value::Null } else { self.vsched.value() };
        let dbs: Vec<String> = if self.select_dbs.get() && !self.all_dbs.is_active() { self.dbs.borrow().clone() } else { Vec::new() };
        let mut body = json!({
            "connection_id": cid, "name": self.name.text().trim(), "enabled": self.enabled.is_active(), "method": self.method.borrow().clone(),
            "databases": dbs, "compression": comp, "compression_level": if comp == "none" { 0 } else { self.level.value() as i64 },
            "encrypt": self.encrypt.is_active(), "targets": self.targets.borrow().clone(), "schedule": self.sched.value(),
            "retention": self.retention(), "verify": {"after_backup": self.after.is_active(), "schedule": vs},
            "notify_success": self.notify_ok.selected(), "notify_failure": self.notify_fail.selected(),
        });
        let pass = self.pass1.text().to_string();
        if self.encrypt.is_active() && !pass.is_empty() {
            body["passphrase"] = json!(pass);
        }
        match &self.plan {
            Some(p) => api::put(&sc.server, &sc.path(&format!("/plans/{}", api::enc(api::s(p, "id")))), body).await,
            None => api::post(&sc.server, &sc.path("/plans"), body).await,
        }
    }
}
