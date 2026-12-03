//! 运行记录（同网页版 RunsPane.vue 与 RunDetail.vue）：按连接、计划、状态筛选，倒序分页（cursor），运行中的显示实时进度；
//! 备份详情：概况、实时进度（可取消）、各存储目标上的文件、还原校验结果、警告与错误、备份清单；
//! 下载原文件 / 下载为 .sql（.db）经核心 `file.download` 存到本机（进度、可取消）、立即校验、还原、删除。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::path::PathBuf;
use std::rc::Rc;
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::live::{self, ProgressView};
use super::{fact, fmt_bytes, fmt_count, fmt_duration, fmt_time, method_label, mono_wrap, notice, status_badge, tr_or, verify_badge, Choice, Scope};
use crate::core::model::Conn;
use crate::core::rpc::{rpc, RpcError};
use crate::core::{api, icons, tr};
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::util;

pub struct RunsPane {
    pub root: gtk::Box,
    /// 连接 / 计划 / 状态筛选（页面把它放在分区切换的右边）
    pub filters: gtk::Box,
    scope: Scope,
    conn: Rc<Choice>,
    plan: Rc<Choice>,
    status: Rc<Choice>,
    plans: RefCell<Vec<Value>>,
    conns: RefCell<Vec<Conn>>,
    runs: RefCell<Vec<Value>>,
    cursor: RefCell<String>,
    loading: Cell<bool>,
    pub loaded: Cell<bool>,
    gen: Cell<u64>,
    frame: gtk::Frame,
    list: gtk::ListBox,
    empty: gtk::Label,
    more: gtk::Button,
    progress: RefCell<HashMap<String, Rc<ProgressView>>>,
    open_run: Rc<dyn Fn(String)>,
    on_filter: Rc<dyn Fn(String, String)>,
    timer: RefCell<Option<glib::SourceId>>,
}

impl RunsPane {
    pub fn new(scope: Scope, open_run: Rc<dyn Fn(String)>, on_filter: Rc<dyn Fn(String, String)>) -> Rc<Self> {
        let filters = util::hbox(6);
        let conn = Choice::new(vec![(String::new(), tr("backup.allConns"))], "");
        let plan = Choice::new(vec![(String::new(), format!("{} · {}", tr("common.all"), tr("backup.sections.plans")))], "");
        let mut sopts = vec![(String::new(), format!("{} · {}", tr("common.all"), tr("common.status")))];
        sopts.extend(["running", "success", "failed", "canceled"].iter().map(|s| (s.to_string(), tr(&format!("backup.status.{s}")))));
        let status = Choice::new(sopts, "");
        filters.append(&conn.dd);
        filters.append(&plan.dd);
        filters.append(&status.dd);
        let root = util::vbox(10);
        let frame = gtk::Frame::new(None);
        let list = gtk::ListBox::new();
        list.add_css_class("rich-list");
        list.set_selection_mode(gtk::SelectionMode::None);
        frame.set_child(Some(&list));
        root.append(&frame);
        let empty = util::label(&tr("backup.runs.empty"));
        empty.add_css_class("lemi-muted");
        empty.set_halign(gtk::Align::Center);
        empty.set_margin_top(40);
        empty.set_visible(false);
        root.append(&empty);
        let more = gtk::Button::with_label(&tr("backup.runs.loadMore"));
        more.add_css_class("flat");
        more.set_halign(gtk::Align::Center);
        more.set_visible(false);
        root.append(&more);
        let me = Rc::new(RunsPane {
            root,
            filters,
            scope,
            conn,
            plan,
            status,
            plans: RefCell::new(Vec::new()),
            conns: RefCell::new(Vec::new()),
            runs: RefCell::new(Vec::new()),
            cursor: RefCell::new(String::new()),
            loading: Cell::new(false),
            loaded: Cell::new(false),
            gen: Cell::new(0),
            frame,
            list,
            empty,
            more,
            progress: RefCell::new(HashMap::new()),
            open_run,
            on_filter,
            timer: RefCell::new(None),
        });
        {
            let w = Rc::downgrade(&me);
            me.conn.connect_changed(move |c| {
                let Some(me) = w.upgrade() else { return };
                me.refresh_plan_options("");
                (me.on_filter)(c.to_string(), String::new());
                me.load(true);
            });
        }
        for ch in [&me.plan, &me.status] {
            let w = Rc::downgrade(&me);
            ch.connect_changed(move |_| {
                if let Some(me) = w.upgrade() {
                    me.load(true);
                }
            });
        }
        {
            let w = Rc::downgrade(&me);
            me.list.connect_row_activated(move |_, row| {
                if let Some(me) = w.upgrade() {
                    (me.open_run)(row.widget_name().to_string());
                }
            });
        }
        {
            let w = Rc::downgrade(&me);
            me.more.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    me.load(false);
                }
            });
        }
        me
    }

    /// 筛选的选项：能建计划的连接、计划（按当前连接过滤）。
    pub fn set_options(&self, plans: &[Value], conns: &[Conn]) {
        *self.plans.borrow_mut() = plans.to_vec();
        *self.conns.borrow_mut() = conns.to_vec();
        let mut opts = vec![(String::new(), tr("backup.allConns"))];
        opts.extend(conns.iter().map(|c| (c.id.clone(), c.name.clone())));
        let cur = self.conn.value();
        self.conn.set_options(opts, &cur);
        let p = self.plan.value();
        self.refresh_plan_options(&p);
    }

    fn refresh_plan_options(&self, selected: &str) {
        let c = self.conn.value();
        let mut opts = vec![(String::new(), format!("{} · {}", tr("common.all"), tr("backup.sections.plans")))];
        opts.extend(self.plans.borrow().iter().filter(|p| c.is_empty() || api::s(p, "connection_id") == c).map(|p| (api::s(p, "id").to_string(), api::s(p, "name").to_string())));
        if !selected.is_empty() && !opts.iter().any(|(v, _)| v == selected) {
            opts.push((selected.to_string(), selected.to_string()));
        }
        self.plan.set_options(opts, selected);
    }

    /// 由页面设置筛选（连接、计划）；`reload` 为 true 时条件变了就重新读。
    pub fn set_filter(self: &Rc<Self>, conn: &str, plan: &str, reload: bool) {
        let changed = self.conn.value() != conn || self.plan.value() != plan;
        if !self.conns.borrow().iter().any(|c| c.id == conn) && !conn.is_empty() {
            let mut opts = vec![(String::new(), tr("backup.allConns"))];
            opts.extend(self.conns.borrow().iter().map(|c| (c.id.clone(), c.name.clone())));
            opts.push((conn.to_string(), conn.to_string()));
            self.conn.set_options(opts, conn);
        } else {
            self.conn.set_value(conn);
        }
        self.refresh_plan_options(plan);
        if reload && changed {
            self.load(true);
        }
    }

    /// 读一页（`reset` 从头读，否则接着 cursor 往后读）。
    pub fn load(self: &Rc<Self>, reset: bool) {
        let me = self.clone();
        let gen = self.gen.get() + 1;
        if reset {
            self.gen.set(gen);
        }
        glib::spawn_future_local(async move {
            me.loading.set(true);
            me.more.set_sensitive(false);
            let mut q = json!({"limit": 50});
            let (c, p, s) = (me.conn.value(), me.plan.value(), me.status.value());
            if !c.is_empty() {
                q["connection"] = json!(c);
            }
            if !p.is_empty() {
                q["plan"] = json!(p);
            }
            if !s.is_empty() {
                q["status"] = json!(s);
            }
            let cur = me.cursor.borrow().clone();
            if !reset && !cur.is_empty() {
                q["cursor"] = json!(cur);
            }
            let r = api::get_q(&me.scope.server, &me.scope.path("/runs"), q).await;
            me.loading.set(false);
            me.more.set_sensitive(true);
            if reset && me.gen.get() != gen {
                return; // 期间筛选又变了，以后来的为准
            }
            match r {
                Ok(v) => {
                    let list = api::arr(&v, "runs").to_vec();
                    for r in &list {
                        live::seed(&me.scope.server, r);
                    }
                    if reset {
                        *me.runs.borrow_mut() = list;
                    } else {
                        me.runs.borrow_mut().extend(list);
                    }
                    *me.cursor.borrow_mut() = api::s(&v, "next_cursor").to_string();
                }
                Err(e) => util::toast_error(&e.text()),
            }
            me.loaded.set(true);
            me.render();
        });
    }

    fn render(&self) {
        util::clear_box_list(&self.list);
        self.progress.borrow_mut().clear();
        let runs = self.runs.borrow();
        for r in runs.iter() {
            let row = self.run_row(r);
            self.list.append(&row);
        }
        let empty = runs.is_empty() && self.loaded.get();
        self.empty.set_visible(empty);
        self.frame.set_visible(!runs.is_empty());
        self.more.set_visible(!self.cursor.borrow().is_empty());
    }

    fn run_row(&self, r: &Value) -> gtk::ListBoxRow {
        let row = gtk::ListBoxRow::new();
        let id = api::s(r, "id").to_string();
        row.set_widget_name(&id);
        row.set_activatable(true);
        let hb = util::hbox(12);
        let st = util::hbox(0);
        st.set_size_request(72, -1);
        let badge = status_badge(api::s(r, "status"));
        badge.set_valign(gtk::Align::Start);
        badge.set_margin_top(2);
        st.append(&badge);
        hb.append(&st);
        let main = util::vbox(2);
        main.set_hexpand(true);
        let t1 = util::hbox(4);
        let cn = util::label(api::s(r, "connection_name"));
        cn.add_css_class("lemi-bold");
        util::ellipsize(&cn);
        t1.append(&cn);
        let pn = api::s(r, "plan_name");
        if !pn.is_empty() {
            let l = util::muted_line(&format!("· {pn}"));
            t1.append(&l);
        }
        main.append(&t1);
        let t2 = util::hbox(4);
        let trig = api::s(r, "trigger");
        let text = format!("{} · {} · {}", fmt_time(api::i(r, "started_at")), tr_or(&format!("backup.trigger.{trig}"), trig), method_label(api::s(r, "method")));
        let l = util::muted_line(&text);
        l.add_css_class("lemi-small");
        t2.append(&l);
        if api::b(r, "encrypted") {
            let lk = icons::image("lock", 11);
            lk.add_css_class("lemi-muted");
            t2.append(&lk);
        }
        main.append(&t2);
        let running = api::s(r, "status") == "running";
        if running {
            let pv = ProgressView::new(true);
            pv.root.set_size_request(320, -1);
            pv.root.set_halign(gtk::Align::Start);
            pv.root.set_margin_top(4);
            match live::get(&self.scope.server, &id) {
                Some(p) => pv.set(&p),
                None => pv.waiting(),
            }
            main.append(&pv.root);
            self.progress.borrow_mut().insert(id.clone(), pv);
        } else if !api::s(r, "error").is_empty() {
            let e = util::label(api::s(r, "error"));
            e.add_css_class("lemi-danger");
            e.add_css_class("lemi-small");
            util::ellipsize(&e);
            main.append(&e);
        }
        hb.append(&main);
        let meta = util::vbox(2);
        meta.set_size_request(90, -1);
        let size = util::label(if api::s(r, "status") == "success" { fmt_bytes(api::i(r, "size")) } else { String::new() }.as_str());
        size.set_halign(gtk::Align::End);
        size.add_css_class("lemi-small");
        meta.append(&size);
        let fin = api::i(r, "finished_at");
        let dur = util::label(&if fin > 0 { fmt_duration(fin - api::i(r, "started_at")) } else { String::new() });
        dur.set_halign(gtk::Align::End);
        dur.add_css_class("lemi-muted");
        dur.add_css_class("lemi-small");
        meta.append(&dur);
        hb.append(&meta);
        let vf = util::hbox(0);
        vf.set_size_request(90, -1);
        vf.set_halign(gtk::Align::End);
        let vs = api::s(r, "verify_status");
        if !vs.is_empty() {
            let b = verify_badge(vs);
            b.set_halign(gtk::Align::End);
            b.set_hexpand(true);
            vf.append(&b);
        }
        hb.append(&vf);
        let chev = icons::image("chevron-right", 14);
        chev.add_css_class("lemi-muted");
        hb.append(&chev);
        row.set_child(Some(&hb));
        row
    }

    /// 实时进度：列表里有的就地更新；结束或出现新的备份时重新读（合并成一次）。
    pub fn on_progress(self: &Rc<Self>, p: &Value) {
        if api::s(p, "kind") != "backup" {
            return;
        }
        let id = api::s(p, "id");
        let done = api::b(p, "done");
        let known = self.runs.borrow().iter().any(|r| api::s(r, "id") == id);
        if !done {
            if let Some(pv) = self.progress.borrow().get(id) {
                pv.set(p);
            }
        }
        if done || !known {
            if let Some(t) = self.timer.borrow_mut().take() {
                t.remove();
            }
            let w = Rc::downgrade(self);
            let t = glib::timeout_add_local_once(Duration::from_millis(if done { 300 } else { 0 }), move || {
                if let Some(me) = w.upgrade() {
                    me.timer.borrow_mut().take();
                    me.load(true);
                }
            });
            *self.timer.borrow_mut() = Some(t);
        }
    }

    pub fn close(&self) {
        if let Some(t) = self.timer.borrow_mut().take() {
            t.remove();
        }
    }

    /// 列表里的记录（自测用）。
    pub fn runs(&self) -> Vec<Value> {
        self.runs.borrow().clone()
    }
}

// ---------- 备份详情 ----------

/// 打开一次备份的详情。`targets` 为空时自己读存储目标；有改动（校验、删除、还原）时调用 `on_changed`。
pub fn open_detail(scope: &Scope, run_id: &str, targets: Vec<Value>, on_changed: Option<Rc<dyn Fn()>>) -> Rc<RunDetail> {
    let rd = RunDetail::new(scope.clone(), run_id, targets, on_changed);
    let r2 = rd.clone();
    glib::spawn_future_local(async move {
        r2.d.window.present();
        r2.load().await;
        let _ = r2.d.run().await;
        r2.close();
    });
    rd
}

pub struct RunDetail {
    scope: Scope,
    run_id: String,
    pub d: Rc<Dialog>,
    body: gtk::Box,
    pub run: RefCell<Value>,
    targets: RefCell<Vec<Value>>,
    verify_task: RefCell<String>,
    live_sub: Cell<u64>,
    on_changed: Option<Rc<dyn Fn()>>,
    prog: RefCell<Option<Rc<ProgressView>>>,
    vprog: RefCell<Option<Rc<ProgressView>>>,
    src: Rc<Choice>,
    dl_raw: gtk::Button,
    dl_sql: gtk::Button,
    verify_btn: gtk::Button,
    restore_btn: gtk::Button,
    delete_btn: gtk::Button,
    dl_row: gtk::Box,
    dl_bar: gtk::ProgressBar,
    dl_cancel: gtk::Button,
    dl_req: Cell<u64>,
    /// 这种备份方式产出文件的扩展名（/backups/methods 的 ext；读不到时从文件名推断）
    ext: RefCell<String>,
    pub loaded: Cell<bool>,
    closed: Cell<bool>,
}

impl RunDetail {
    fn new(scope: Scope, run_id: &str, targets: Vec<Value>, on_changed: Option<Rc<dyn Fn()>>) -> Rc<Self> {
        let d = Dialog::new(None, &tr("backup.run.title"), 780);
        d.window.set_default_size(780, 660);
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_vexpand(true);
        sw.set_min_content_height(400);
        let body = util::vbox(14);
        body.set_margin_end(8);
        sw.set_child(Some(&body));
        d.content.append(&sw);
        // 下载进度（下载时显示在底部按钮上方）
        let dl_row = util::hbox(10);
        let dl_bar = gtk::ProgressBar::new();
        dl_bar.set_show_text(true);
        dl_bar.set_hexpand(true);
        dl_bar.set_valign(gtk::Align::Center);
        let dl_cancel = gtk::Button::with_label(&tr("client.file.cancel"));
        dl_row.append(&dl_bar);
        dl_row.append(&dl_cancel);
        dl_row.set_visible(false);
        d.content.append(&dl_row);
        // 底部：下载来源、下载原文件、下载为 .sql；校验、还原、删除
        let src = Choice::new(Vec::new(), "");
        src.dd.set_tooltip_text(Some(&tr("backup.run.downloadFrom")));
        let dl_raw = util::button(Some("download"), &tr("backup.run.downloadRaw"));
        let dl_sql = util::button(Some("download"), &tr("backup.run.downloadSql"));
        d.footer_start.append(&src.dd);
        d.footer_start.append(&dl_raw);
        d.footer_start.append(&dl_sql);
        let verify_btn = util::button(Some("check"), &tr("backup.run.verifyNow"));
        let restore_btn = util::button(Some("history"), &tr("backup.run.restore"));
        restore_btn.add_css_class("suggested-action");
        let delete_btn = util::button(Some("trash"), &tr("common.delete"));
        delete_btn.add_css_class("flat");
        d.footer.append(&verify_btn);
        d.footer.append(&restore_btn);
        d.footer.append(&delete_btn);
        for w in [src.dd.upcast_ref::<gtk::Widget>(), dl_raw.upcast_ref(), dl_sql.upcast_ref(), verify_btn.upcast_ref(), restore_btn.upcast_ref(), delete_btn.upcast_ref()] {
            w.set_visible(false);
        }
        let me = Rc::new(RunDetail {
            scope,
            run_id: run_id.to_string(),
            d,
            body,
            run: RefCell::new(Value::Null),
            targets: RefCell::new(targets),
            verify_task: RefCell::new(String::new()),
            live_sub: Cell::new(0),
            on_changed,
            prog: RefCell::new(None),
            vprog: RefCell::new(None),
            src,
            dl_raw,
            dl_sql,
            verify_btn,
            restore_btn,
            delete_btn,
            dl_row,
            dl_bar,
            dl_cancel,
            dl_req: Cell::new(0),
            ext: RefCell::new(String::new()),
            loaded: Cell::new(false),
            closed: Cell::new(false),
        });
        me.body.append(&util::spinner());
        {
            let w = Rc::downgrade(&me);
            let sub = live::on(move |server, p| {
                let Some(me) = w.upgrade() else { return };
                if server != me.scope.server {
                    return;
                }
                me.on_progress(p);
            });
            me.live_sub.set(sub);
        }
        me.wire();
        me
    }

    fn wire(self: &Rc<Self>) {
        for (b, fmt) in [(&self.dl_raw, "raw"), (&self.dl_sql, "sql")] {
            let w = Rc::downgrade(self);
            b.connect_clicked(move |_| {
                let Some(me) = w.upgrade() else { return };
                glib::spawn_future_local(async move {
                    let _ = me.download(fmt, None).await;
                });
            });
        }
        {
            let w = Rc::downgrade(self);
            self.dl_cancel.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    rpc().cancel(me.dl_req.get());
                }
            });
        }
        {
            let w = Rc::downgrade(self);
            self.verify_btn.connect_clicked(move |_| {
                let Some(me) = w.upgrade() else { return };
                glib::spawn_future_local(async move {
                    let _ = me.verify().await;
                });
            });
        }
        {
            let w = Rc::downgrade(self);
            self.restore_btn.connect_clicked(move |_| {
                let Some(me) = w.upgrade() else { return };
                me.open_restore();
            });
        }
        {
            let w = Rc::downgrade(self);
            self.delete_btn.connect_clicked(move |_| {
                let Some(me) = w.upgrade() else { return };
                glib::spawn_future_local(async move { me.remove().await });
            });
        }
    }

    fn base(&self) -> String {
        self.scope.path(&format!("/runs/{}", api::enc(&self.run_id)))
    }

    pub async fn load(self: &Rc<Self>) {
        if self.targets.borrow().is_empty() {
            if let Ok(v) = api::get(&self.scope.server, &self.scope.path("/targets")).await {
                *self.targets.borrow_mut() = api::arr(&v, "targets").to_vec();
            }
        }
        match api::get(&self.scope.server, &self.base()).await {
            Ok(v) => {
                live::seed(&self.scope.server, &v);
                if self.ext.borrow().is_empty() {
                    let ext = method_ext(&self.scope, &v).await;
                    *self.ext.borrow_mut() = ext;
                }
                *self.run.borrow_mut() = v;
                self.render();
            }
            Err(e) => {
                util::clear_box(&self.body);
                let es = util::empty_state("warning", &e.text(), "");
                self.body.append(&es);
            }
        }
        self.loaded.set(true);
    }

    fn target_name(&self, id: &str) -> String {
        self.targets.borrow().iter().find(|t| api::s(t, "id") == id).map(|t| api::s(t, "name").to_string()).unwrap_or_else(|| id.to_string())
    }

    fn ok_files(&self) -> Vec<Value> {
        api::arr(&self.run.borrow(), "files").iter().filter(|f| api::s(f, "status") == "ok").cloned().collect()
    }

    fn render(self: &Rc<Self>) {
        let run = self.run.borrow().clone();
        let b = &self.body;
        util::clear_box(b);
        *self.prog.borrow_mut() = None;
        *self.vprog.borrow_mut() = None;
        let status = api::s(&run, "status").to_string();
        // 顶部：状态、校验状态、连接 · 计划
        let top = util::hbox(8);
        top.append(&status_badge(&status));
        let vs = api::s(&run, "verify_status");
        if !vs.is_empty() {
            top.append(&verify_badge(vs));
        }
        let mut name = api::s(&run, "connection_name").to_string();
        let pn = api::s(&run, "plan_name");
        if !pn.is_empty() {
            name = format!("{name} · {pn}");
        }
        let nl = util::label(&name);
        nl.add_css_class("lemi-heading");
        util::ellipsize(&nl);
        top.append(&nl);
        b.append(&top);
        let member = self.scope.at_least("member");
        // 实时进度（运行中的备份可以取消）
        if status == "running" {
            let bx = util::hbox(12);
            bx.add_css_class("lemi-hintbox");
            let pv = ProgressView::new(false);
            pv.root.set_hexpand(true);
            match live::get(&self.scope.server, &self.run_id) {
                Some(p) => pv.set(&p),
                None => pv.waiting(),
            }
            bx.append(&pv.root);
            if member {
                let c = util::button(Some("stop"), &tr("backup.cancel"));
                c.set_valign(gtk::Align::Center);
                let w = Rc::downgrade(self);
                c.connect_clicked(move |btn| {
                    let Some(me) = w.upgrade() else { return };
                    btn.set_sensitive(false);
                    glib::spawn_future_local(async move {
                        match api::post(&me.scope.server, &format!("{}/cancel", me.base()), json!({})).await {
                            Ok(_) => util::toast_info(&tr("backup.canceling")),
                            Err(e) => util::toast_error(&e.text()),
                        }
                    });
                });
                bx.append(&c);
            }
            b.append(&bx);
            *self.prog.borrow_mut() = Some(pv);
        }
        let vt = self.verify_task.borrow().clone();
        if !vt.is_empty() || vs == "running" {
            let pv = ProgressView::new(false);
            pv.root.add_css_class("lemi-hintbox");
            match live::get(&self.scope.server, &vt) {
                Some(p) => pv.set(&p),
                None => pv.waiting(),
            }
            b.append(&pv.root);
            *self.vprog.borrow_mut() = Some(pv);
        }
        // 概况
        let g = gtk::Grid::new();
        g.set_row_spacing(12);
        g.set_column_spacing(24);
        g.set_column_homogeneous(true);
        let file = api::s(&run, "file_name");
        g.attach(&fact(&tr("backup.run.file"), &mono_wrap(if file.is_empty() { "—" } else { file })), 0, 0, 2, 1);
        let mut method = method_label(api::s(&run, "method"));
        let tool = api::s(&run, "tool");
        if !tool.is_empty() {
            method = format!("{method} · {tool}");
        }
        let val = |t: &str| {
            let l = util::label(if t.is_empty() { "—" } else { t });
            l.set_wrap(true);
            l.set_wrap_mode(gtk::pango::WrapMode::WordChar);
            l.set_selectable(true);
            l
        };
        let dbs: Vec<String> = api::arr(&run, "databases").iter().filter_map(|x| x.as_str().map(String::from)).collect();
        let size = format!("{} · {} {}", fmt_bytes(api::i(&run, "size")), tr("backup.run.rawSize"), fmt_bytes(api::i(&run, "raw_size")));
        let mut comp = api::s(&run, "compression").to_string();
        if api::b(&run, "encrypted") {
            comp = format!("{comp} · {}", tr("backup.passphraseSet"));
        }
        let fin = api::i(&run, "finished_at");
        let dur = if fin > 0 { fmt_duration(fin - api::i(&run, "started_at")) } else { "—".into() };
        let trig = api::s(&run, "trigger");
        let mut trigger = tr_or(&format!("backup.trigger.{trig}"), trig);
        let attempt = api::i(&run, "attempt");
        if attempt > 0 {
            trigger = format!("{trigger} #{attempt}");
        }
        let facts: Vec<(String, String)> = vec![
            (tr("backup.run.method"), method),
            (tr("backup.run.server"), api::s(&run, "server_version").to_string()),
            (tr("backup.run.databases"), dbs.join(", ")),
            (tr("backup.run.size"), size),
            (tr("backup.run.compression"), comp),
            (tr("backup.run.started"), fmt_time(api::i(&run, "started_at"))),
            (tr("backup.run.duration"), dur),
            (tr("backup.run.trigger"), trigger),
        ];
        for (i, (k, v)) in facts.iter().enumerate() {
            let i = i as i32;
            g.attach(&fact(k, &val(v)), i % 2, 1 + i / 2, 1, 1);
        }
        let sha = api::s(&run, "sha256");
        if !sha.is_empty() {
            g.attach(&fact(&tr("backup.run.sha256"), &mono_wrap(sha)), 0, 6, 2, 1);
        }
        b.append(&g);
        // 错误、警告
        let err = api::s(&run, "error");
        if !err.is_empty() {
            b.append(&notice("danger", "error", err));
        }
        let warns: Vec<String> = api::arr(&run, "warnings").iter().filter_map(|x| x.as_str().map(String::from)).collect();
        if !warns.is_empty() {
            b.append(&notice("warning", "warning", &warns.iter().map(|w| format!("• {w}")).collect::<Vec<_>>().join("\n")));
        }
        // 各存储目标上的文件
        let files = api::arr(&run, "files");
        if !files.is_empty() {
            b.append(&util::heading(&tr("backup.run.files")));
            let frame = gtk::Frame::new(None);
            let list = util::vbox(0);
            for (i, f) in files.iter().enumerate() {
                if i > 0 {
                    list.append(&gtk::Separator::new(gtk::Orientation::Horizontal));
                }
                let col = util::vbox(2);
                util::margin(&col, 8);
                col.set_margin_start(10);
                let row = util::hbox(8);
                let fs = api::s(f, "status");
                row.append(&util::badge(&tr_or(&format!("backup.run.fileStatus.{fs}"), fs), super::status_kind(fs)));
                let tn = util::label(&self.target_name(api::s(f, "target_id")));
                tn.add_css_class("lemi-bold");
                row.append(&tn);
                let path = util::muted_line(api::s(f, "path"));
                path.set_ellipsize(gtk::pango::EllipsizeMode::Middle);
                path.add_css_class("lemi-mono");
                path.add_css_class("lemi-small");
                path.set_hexpand(true);
                path.set_selectable(true);
                path.set_tooltip_text(Some(api::s(f, "path")));
                row.append(&path);
                col.append(&row);
                let fe = api::s(f, "error");
                if !fe.is_empty() {
                    let l = util::label(fe);
                    l.add_css_class("lemi-danger");
                    l.add_css_class("lemi-small");
                    l.set_wrap(true);
                    col.append(&l);
                }
                list.append(&col);
            }
            frame.set_child(Some(&list));
            b.append(&frame);
        }
        // 还原校验结果
        if let Some(v) = run.get("verify").filter(|v| v.is_object()) {
            b.append(&util::heading(&tr("backup.run.verifyResult")));
            b.append(&verify_box(v));
        }
        // 备份清单
        let mut tables: Vec<(String, i64, String)> = Vec::new();
        if let Some(m) = run.get("manifest") {
            for db in api::arr(m, "databases") {
                for t in api::arr(db, "Tables") {
                    tables.push((format!("{}.{}", api::s(db, "Name"), api::s(t, "Name")), api::i(t, "Rows"), api::s(t, "Hash").to_string()));
                }
            }
        }
        if !tables.is_empty() {
            let exp = gtk::Expander::new(Some(&format!("{} · {}", tr("backup.run.manifest"), tables.len())));
            let sw = gtk::ScrolledWindow::new();
            sw.set_hscrollbar_policy(gtk::PolicyType::Never);
            sw.set_max_content_height(260);
            sw.set_propagate_natural_height(true);
            sw.set_has_frame(true);
            let tg = gtk::Grid::new();
            tg.set_column_spacing(24);
            tg.set_row_spacing(4);
            util::margin(&tg, 8);
            for (c, h) in [tr("backup.run.tables"), tr("backup.run.rows"), tr("backup.run.hash")].iter().enumerate() {
                let l = util::label(h);
                l.add_css_class("lemi-muted");
                l.add_css_class("lemi-small");
                if c == 1 {
                    l.set_xalign(1.0);
                }
                tg.attach(&l, c as i32, 0, 1, 1);
            }
            for (i, (n, rows, hash)) in tables.iter().enumerate() {
                let r = i as i32 + 1;
                let nl = util::label(n);
                nl.add_css_class("lemi-mono");
                nl.set_hexpand(true);
                tg.attach(&nl, 0, r, 1, 1);
                let rl = util::label(&fmt_count(*rows));
                rl.set_xalign(1.0);
                tg.attach(&rl, 1, r, 1, 1);
                let hl = util::label(if hash.is_empty() { "—" } else { hash });
                hl.add_css_class("lemi-mono");
                hl.add_css_class("lemi-muted");
                hl.set_selectable(true);
                tg.attach(&hl, 2, r, 1, 1);
            }
            sw.set_child(Some(&tg));
            exp.set_child(Some(&sw));
            b.append(&exp);
        }
        // 底部按钮
        let success = status == "success";
        let admin = self.scope.at_least("admin");
        let ok = self.ok_files();
        let opts: Vec<(String, String)> = ok.iter().map(|f| (api::s(f, "target_id").to_string(), self.target_name(api::s(f, "target_id")))).collect();
        let cur = self.src.value();
        self.src.set_options(opts, &cur);
        self.src.dd.set_visible(success && ok.len() > 1);
        self.dl_raw.set_visible(success);
        self.dl_sql.set_visible(success);
        if let Some(l) = self.dl_sql.child().and_then(|c| c.last_child()).and_downcast::<gtk::Label>() {
            // 「下载为原始格式」：SQLite 文件快照为 .db 文件，其他按方式的扩展名（.sql、.archive、.lemimongo…）
            let ext = self.ext.borrow().clone();
            l.set_text(&if api::s(&run, "method") == "sqlite_file" {
                tr("backup.run.downloadDb")
            } else if ext.is_empty() {
                tr("backup.run.downloadSql")
            } else {
                trf!("backup.run.downloadPlain", ext = ext)
            });
        }
        self.verify_btn.set_visible(success && member);
        self.verify_btn.set_sensitive(api::s(&run, "verify_status") != "running" && self.verify_task.borrow().is_empty());
        self.restore_btn.set_visible(success && member);
        self.delete_btn.set_visible(admin && status != "running");
    }

    fn on_progress(self: &Rc<Self>, p: &Value) {
        let id = api::s(p, "id");
        let vt = self.verify_task.borrow().clone();
        let done = api::b(p, "done");
        if id == self.run_id {
            if done {
                let me = self.clone();
                glib::spawn_future_local(async move {
                    me.load().await;
                    if let Some(f) = &me.on_changed {
                        f();
                    }
                });
            } else if let Some(pv) = self.prog.borrow().as_ref() {
                pv.set(p);
            }
        } else if !vt.is_empty() && id == vt {
            if done {
                self.verify_task.borrow_mut().clear();
                let me = self.clone();
                glib::spawn_future_local(async move {
                    me.load().await;
                    if let Some(f) = &me.on_changed {
                        f();
                    }
                });
            } else if let Some(pv) = self.vprog.borrow().as_ref() {
                pv.set(p);
            }
        }
    }

    /// 立即校验：返回校验任务 ID。
    pub async fn verify(self: &Rc<Self>) -> Result<String, RpcError> {
        self.verify_btn.set_sensitive(false);
        match api::post(&self.scope.server, &format!("{}/verify", self.base()), json!({})).await {
            Ok(v) => {
                let task = api::s(&v, "task_id").to_string();
                *self.verify_task.borrow_mut() = task.clone();
                self.run.borrow_mut()["verify_status"] = json!("running");
                self.render();
                util::toast_info(&tr("backup.run.verifyStarted"));
                // 校验很快时，结束的消息可能在接口返回之前就到了
                if let Some(p) = live::get(&self.scope.server, &task).filter(|p| api::b(p, "done")) {
                    self.on_progress(&p);
                }
                Ok(task)
            }
            Err(e) => {
                self.verify_btn.set_sensitive(true);
                util::toast_error(&e.text());
                Err(e)
            }
        }
    }

    /// 下载（`format`：raw 原文件 / sql 解密解压后的 .sql 或 .db）。`dest` 为空时让用户选保存位置。
    /// 经核心 `file.download` 写到本机，底部显示进度，可取消。返回 `file.download` 的结果。
    pub async fn download(self: &Rc<Self>, format: &str, dest: Option<PathBuf>) -> Result<Value, RpcError> {
        // 先选保存位置再要一次性链接（链接 5 分钟有效，不能在保存对话框里耗掉）
        let (raw, plain) = self.download_names();
        let suggested = if format == "raw" { raw } else { plain };
        let dest = match dest {
            Some(p) => p,
            None => match dialogs::save_file(Some(&self.d.window), &tr("common.download"), &suggested, &[]).await {
                Some(p) => p,
                None => return Err(RpcError::canceled()),
            },
        };
        let body = json!({"format": format, "target_id": self.src.value()});
        let r = match api::post(&self.scope.server, &format!("{}/download", self.base()), body).await {
            Ok(v) => v,
            Err(e) => {
                util::toast_error(&e.text());
                return Err(e);
            }
        };
        let url = api::s(&r, "url").to_string();
        let filename = dest.file_name().map(|n| n.to_string_lossy().to_string()).unwrap_or(suggested);
        let op = format!("backup-dl-{}-{}", self.run_id, glib::monotonic_time());
        self.dl_bar.set_fraction(0.0);
        self.dl_bar.set_text(Some(&trf!("client.file.downloading", name = filename)));
        self.dl_row.set_visible(true);
        self.dl_raw.set_sensitive(false);
        self.dl_sql.set_sensitive(false);
        let sub = {
            let op = op.clone();
            let bar = self.dl_bar.downgrade();
            rpc().on("file.progress", move |p| {
                if api::s(p, "op") != op {
                    return;
                }
                let Some(bar) = bar.upgrade() else { return };
                let total = api::i(p, "total");
                if total > 0 {
                    bar.set_fraction((api::i(p, "done") as f64 / total as f64).clamp(0.0, 1.0));
                } else {
                    bar.pulse();
                }
            })
        };
        let (req, fut) = rpc().call_with_id("file.download", json!({"server": self.scope.server, "url": url, "dest": dest.to_string_lossy(), "op": op}));
        self.dl_req.set(req);
        let res = fut.await;
        rpc().off(sub);
        self.dl_req.set(0);
        self.dl_row.set_visible(false);
        self.dl_raw.set_sensitive(true);
        self.dl_sql.set_sensitive(true);
        match &res {
            Ok(v) => util::toast_ok(&trf!("client.file.download_done", path = api::s(v, "path"))),
            Err(e) if e.code == "canceled" => util::toast_info(&tr("errors.canceled")),
            Err(e) => util::toast_error(&e.text()),
        }
        res
    }

    /// 下载的默认文件名：原文件 = 名字 + 扩展名 + 压缩后缀（.zst / .gz）+ 加密后缀（.lemienc）；「下载为」= 名字 + 扩展名。
    pub fn download_names(&self) -> (String, String) {
        download_names(&self.run.borrow(), &self.ext.borrow())
    }

    fn open_restore(self: &Rc<Self>) {
        let run = self.run.borrow().clone();
        let targets = self.targets.borrow().clone();
        let on_done = self.on_changed.clone();
        super::restore::open_wizard(&self.scope, run, targets, Some(Rc::new(move || {
            if let Some(f) = &on_done {
                f();
            }
        })));
    }

    async fn remove(self: &Rc<Self>) {
        let ok = dialogs::confirm(Some(&self.d.window), &tr("backup.run.deleteRun"), &tr("backup.run.deleteConfirm"), &tr("common.delete"), true).await;
        if !ok {
            return;
        }
        match api::del(&self.scope.server, &self.base()).await {
            Ok(_) => {
                util::toast_ok(&tr("backup.run.deleted"));
                if let Some(f) = &self.on_changed {
                    f();
                }
                self.d.window.close();
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }

    fn close(&self) {
        if self.closed.replace(true) {
            return;
        }
        live::off(self.live_sub.replace(0));
        if self.dl_req.get() != 0 {
            rpc().cancel(self.dl_req.get());
        }
        self.d.close();
    }
}

/// 备份方式产出文件的扩展名：GET /backups/methods（按备份的连接）里这种方式的 ext；连接已删除或读不到时从文件名推断。
async fn method_ext(scope: &Scope, run: &Value) -> String {
    let conn = api::s(run, "connection_id");
    let method = api::s(run, "method");
    if !conn.is_empty() {
        if let Ok(v) = api::get_q(&scope.server, &scope.path("/methods"), json!({"connection": conn})).await {
            if let Some(m) = api::arr(&v, "methods").iter().find(|m| api::s(m, "id") == method) {
                let ext = api::s(m, "ext");
                if !ext.is_empty() {
                    return ext.to_string();
                }
            }
        }
    }
    let (stem, _, _) = strip_suffixes(run);
    match stem.rfind('.') {
        Some(i) if stem[i + 1..].chars().all(|c| c.is_ascii_alphanumeric()) && i + 1 < stem.len() => stem[i..].to_string(),
        _ => String::new(),
    }
}

/// 文件名去掉加密与压缩后缀：返回（剩下的部分，压缩后缀，加密后缀）。后缀按记录的压缩方式与是否加密给出。
fn strip_suffixes(run: &Value) -> (String, &'static str, &'static str) {
    let comp = match api::s(run, "compression") {
        "zstd" => ".zst",
        "gzip" => ".gz",
        _ => "",
    };
    let enc = if api::b(run, "encrypted") { ".lemienc" } else { "" };
    let mut stem = api::s(run, "file_name").to_string();
    for sfx in [".lemienc", ".zst", ".gz"] {
        if let Some(x) = stem.strip_suffix(sfx) {
            stem = x.to_string();
        }
    }
    (stem, comp, enc)
}

/// 下载的默认文件名（原文件，「下载为」）。
fn download_names(run: &Value, ext: &str) -> (String, String) {
    let (mut stem, comp, enc) = strip_suffixes(run);
    if !ext.is_empty() {
        if let Some(x) = stem.strip_suffix(ext) {
            stem = x.to_string();
        }
    }
    if stem.is_empty() {
        stem = format!("{}-{}", api::s(run, "connection_name"), api::s(run, "id"));
    }
    (format!("{stem}{ext}{comp}{enc}"), format!("{stem}{ext}"))
}

/// 还原校验结果：比对了多少表与行、是否比对内容哈希、完整性检查、临时库、错误与不一致的表。
fn verify_box(v: &Value) -> gtk::Widget {
    let ok = api::b(v, "ok");
    let bx = util::hbox(8);
    bx.add_css_class(if ok { "lemi-okbox" } else { "lemi-hintbox" });
    let img = icons::image(if ok { "success" } else { "error" }, 14);
    img.set_valign(gtk::Align::Start);
    img.add_css_class(if ok { "lemi-success" } else { "lemi-danger" });
    bx.append(&img);
    let col = util::vbox(4);
    col.set_hexpand(true);
    let mut line = trf!("backup.run.tablesChecked", n = api::i(v, "tables_checked"), r = fmt_count(api::i(v, "rows_checked")));
    line = format!("{line} · {}", if api::b(v, "hash_checked") { tr("backup.run.hashChecked") } else { tr("backup.run.countOnly") });
    let l = util::label(&line);
    l.set_wrap(true);
    col.append(&l);
    let integ = api::s(v, "integrity");
    if !integ.is_empty() {
        let l = util::muted(&format!("{}：{integ}", tr("backup.run.integrity")));
        l.add_css_class("lemi-small");
        col.append(&l);
    }
    let temps: Vec<String> = api::arr(v, "temp_databases").iter().filter_map(|x| x.as_str().map(String::from)).collect();
    if !temps.is_empty() {
        let errs: Vec<String> = api::arr(v, "temp_drop_errors").iter().filter_map(|x| x.as_str().map(String::from)).collect();
        let st = if api::b(v, "temp_db_dropped") { tr("backup.run.tempDropped") } else { trf!("backup.run.tempLeft", e = errs.join("；")) };
        let l = util::muted(&format!("{}：{} · {st}", tr("backup.run.tempDb"), temps.join(", ")));
        l.add_css_class("lemi-small");
        col.append(&l);
    }
    let e = api::s(v, "error");
    if !e.is_empty() {
        let l = util::label(e);
        l.add_css_class("lemi-danger");
        l.set_wrap(true);
        l.set_selectable(true);
        col.append(&l);
    }
    let mm = api::arr(v, "mismatches");
    if !mm.is_empty() {
        let g = gtk::Grid::new();
        g.set_column_spacing(18);
        g.set_row_spacing(3);
        g.set_margin_top(4);
        for (c, h) in [tr("backup.run.tables"), tr("backup.run.expected"), tr("backup.run.got"), String::new()].iter().enumerate() {
            let l = util::label(h);
            l.add_css_class("lemi-muted");
            l.add_css_class("lemi-small");
            g.attach(&l, c as i32, 0, 1, 1);
        }
        for (i, m) in mm.iter().enumerate() {
            let r = i as i32 + 1;
            let n = util::label(&format!("{}.{}", api::s(m, "database"), api::s(m, "table")));
            n.add_css_class("lemi-mono");
            g.attach(&n, 0, r, 1, 1);
            g.attach(&util::label(&api::i(m, "expected_rows").to_string()), 1, r, 1, 1);
            g.attach(&util::label(&api::i(m, "got_rows").to_string()), 2, r, 1, 1);
            let me = api::s(m, "error");
            let why = if !me.is_empty() {
                me.to_string()
            } else if api::s(m, "expected_hash") != api::s(m, "got_hash") {
                tr("backup.run.hash")
            } else {
                String::new()
            };
            let w = util::label(&why);
            w.add_css_class("lemi-danger");
            g.attach(&w, 3, r, 1, 1);
        }
        col.append(&g);
    }
    bx.append(&col);
    bx.upcast()
}
