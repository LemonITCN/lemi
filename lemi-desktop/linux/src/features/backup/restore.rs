//! 还原（同网页版 RestoreWizard.vue 与 RestoresPane.vue）：
//!
//! - 向导：目标连接与读取的存储目标、还原方式、库名映射 → 预检（目标非空要输入库名确认；生产环境连接一律再输入连接名确认）
//!   → 执行（实时进度，可取消）→ 结果；
//! - Elasticsearch（docs/drivers/elasticsearch.md §11.3，同网页版 esrestore.ts）：映射按备份清单里的索引、数据流、别名逐行改名，
//!   模板只列名称、按原名还原；预检按对象列出（要确认的排在前面），已有的同名对象统一输入一次连接名确认；
//! - 还原记录：还原到哪个连接、库名映射、方式、结果；运行中显示进度，可取消；可以打开来源备份。

use std::cell::{Cell, RefCell};
use std::collections::{HashMap, HashSet};
use std::rc::Rc;
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::live::{self, ProgressView};
use super::{db_label, fmt_count, fmt_duration, fmt_time, notice, restore_method_label, status_badge, Choice, Scope};
use crate::core::model::Conn;
use crate::core::{api, icons, strings, tr};
use crate::trf;
use crate::widgets::dialogs::Dialog;
use crate::widgets::util;

/// 打开还原向导。`on_done` 在还原结束（成功或失败）后调用。
pub fn open_wizard(scope: &Scope, run: Value, targets: Vec<Value>, on_done: Option<Rc<dyn Fn()>>) -> Rc<Wizard> {
    let wz = Wizard::new(scope.clone(), run, targets, on_done);
    let w2 = wz.clone();
    glib::spawn_future_local(async move {
        w2.d.window.present();
        w2.init().await;
        let _ = w2.d.run().await;
        w2.close();
    });
    wz
}

/// 写死数据的还原向导（自测的样例页用，不调接口）：目标连接与还原方式直接给出。
pub fn open_sample(scope: &Scope, run: Value, conns: Vec<Conn>, rmethods: Vec<Value>) -> Rc<Wizard> {
    let wz = Wizard::new(scope.clone(), run, Vec::new(), None);
    wz.set_conns(conns, "");
    *wz.rmethods.borrow_mut() = rmethods;
    wz.render_methods();
    wz.render_mapping();
    let w2 = wz.clone();
    glib::spawn_future_local(async move {
        w2.d.window.present();
        let _ = w2.d.run().await;
        w2.close();
    });
    wz
}

pub struct Wizard {
    scope: Scope,
    run: Value,
    on_done: Option<Rc<dyn Fn()>>,
    pub d: Rc<Dialog>,
    steps: gtk::Box,
    stack: gtk::Stack,
    pub step: Cell<u8>,
    conns: RefCell<Vec<Conn>>,
    pub conn: Rc<Choice>,
    no_target: gtk::Label,
    source: Rc<Choice>,
    /// 还原方式：/backups/methods 里这种备份的 restore_methods（按优先顺序，不可用的置灰并写明原因）
    method: RefCell<String>,
    method_box: gtk::Box,
    rmethods: RefCell<Vec<Value>>,
    map_box: gtk::Box,
    /// 能改名的库 / 对象 → 目标名输入框（按显示顺序）
    mapping: RefCell<Vec<(String, gtk::Entry)>>,
    /// Elasticsearch 映射里的每一行：类型、名称、能否改名（模板不能）
    map_rows: RefCell<Vec<(&'static str, String, bool)>>,
    map_scroll: RefCell<Option<gtk::ScrolledWindow>>,
    check_box: gtk::Box,
    items: RefCell<Vec<Value>>,
    /// 预检列表里各对象的目标名，按显示顺序（Elasticsearch）
    check_order: RefCell<Vec<String>>,
    confirms: RefCell<HashMap<String, gtk::Entry>>,
    /// Elasticsearch：已有的同名对象统一输入一次连接名
    es_entry: RefCell<Option<gtk::Entry>>,
    prod_entry: RefCell<Option<(String, gtk::Entry)>>,
    result_box: gtk::Box,
    err: gtk::Label,
    back: gtk::Button,
    cancel: gtk::Button,
    next: gtk::Button,
    start: gtk::Button,
    stop: gtk::Button,
    done: gtk::Button,
    pub rec: RefCell<Value>,
    prog: RefCell<Option<Rc<ProgressView>>>,
    live_sub: Cell<u64>,
    closed: Cell<bool>,
}

impl Wizard {
    fn new(scope: Scope, run: Value, targets: Vec<Value>, on_done: Option<Rc<dyn Fn()>>) -> Rc<Self> {
        let d = Dialog::new(None, &tr("backup.restore.title"), 640);
        // 步骤：目标 → 预检 → 执行
        let steps = util::hbox(18);
        steps.set_margin_bottom(6);
        d.content.append(&steps);
        let stack = gtk::Stack::new();
        stack.set_vhomogeneous(false);
        stack.set_hhomogeneous(false);
        stack.set_vexpand(true);
        d.content.append(&stack);

        // 第一步
        let s1 = util::vbox(12);
        let g = util::FormGrid::new();
        let conn = Choice::new(Vec::new(), "");
        let crow = util::vbox(4);
        crow.append(&conn.dd);
        let no_target = util::label(&tr("backup.restore.noTarget"));
        no_target.add_css_class("lemi-muted");
        no_target.add_css_class("lemi-small");
        no_target.set_visible(false);
        crow.append(&no_target);
        g.add(&tr("backup.restore.target"), &tr("backup.restore.targetHelp"), &crow);
        let ok_files: Vec<&Value> = api::arr(&run, "files").iter().filter(|f| api::s(f, "status") == "ok").collect();
        let mut sopts = vec![(String::new(), tr("backup.restore.auto"))];
        sopts.extend(ok_files.iter().map(|f| {
            let id = api::s(f, "target_id");
            let name = targets.iter().find(|t| api::s(t, "id") == id).map(|t| api::s(t, "name").to_string()).unwrap_or_else(|| id.to_string());
            (id.to_string(), name)
        }));
        let source = Choice::new(sopts, "");
        let source_row = util::hbox(0);
        source_row.append(&source.dd);
        source.dd.set_hexpand(true);
        g.add(&tr("backup.restore.source"), "", &source_row);
        let method_box = util::vbox(4);
        // SQLite 文件快照怎么还原（替换整个文件、原文件保留）放进方式的说明气泡
        let mtip = if api::s(&run, "driver") == "sqlite" { tr("backup.restore.sqliteReplace") } else { String::new() };
        g.add(&tr("backup.restore.method"), &mtip, &method_box);
        s1.append(&g.grid);
        // 只有一个可读的存储目标时不用选
        if ok_files.len() <= 1 {
            source_row.set_visible(false);
            if let Some(l) = g.grid.child_at(0, 1) {
                l.set_visible(false);
            }
        }
        let map_box = util::vbox(6);
        s1.append(&map_box);
        stack.add_named(&s1, Some("1"));

        // 第二步：预检结果
        let check_box = util::vbox(8);
        stack.add_named(&check_box, Some("2"));

        // 第三步：执行与结果
        let result_box = util::vbox(10);
        stack.add_named(&result_box, Some("3"));

        let err = util::message_box("error", "");
        err.set_visible(false);
        d.content.append(&err);

        let back = gtk::Button::with_label(&tr("backup.restore.back"));
        back.add_css_class("flat");
        d.footer_start.append(&back);
        let cancel = gtk::Button::with_label(&tr("common.cancel"));
        let next = util::primary(&tr("backup.restore.precheck"));
        let start = gtk::Button::with_label(&tr("backup.restore.start"));
        start.add_css_class("destructive-action");
        let stop = util::button(Some("stop"), &tr("backup.cancel"));
        let done = util::primary(&tr("common.done"));
        for b in [&cancel, &next, &start, &stop, &done] {
            d.footer.append(b);
        }
        let wz = Rc::new(Wizard {
            scope,
            run,
            on_done,
            d,
            steps,
            stack,
            step: Cell::new(1),
            conns: RefCell::new(Vec::new()),
            conn,
            no_target,
            source,
            method: RefCell::new(String::new()),
            method_box,
            rmethods: RefCell::new(Vec::new()),
            map_box,
            mapping: RefCell::new(Vec::new()),
            map_rows: RefCell::new(Vec::new()),
            map_scroll: RefCell::new(None),
            check_box,
            items: RefCell::new(Vec::new()),
            check_order: RefCell::new(Vec::new()),
            confirms: RefCell::new(HashMap::new()),
            es_entry: RefCell::new(None),
            prod_entry: RefCell::new(None),
            result_box,
            err,
            back,
            cancel,
            next,
            start,
            stop,
            done,
            rec: RefCell::new(Value::Null),
            prog: RefCell::new(None),
            live_sub: Cell::new(0),
            closed: Cell::new(false),
        });
        wz.wire();
        wz.set_step(1);
        wz
    }

    fn wire(self: &Rc<Self>) {
        {
            let w = self.d.window.downgrade();
            self.cancel.connect_clicked(move |_| {
                if let Some(w) = w.upgrade() {
                    w.close();
                }
            });
        }
        {
            let w = self.d.window.downgrade();
            self.done.connect_clicked(move |_| {
                if let Some(w) = w.upgrade() {
                    w.close();
                }
            });
        }
        {
            let w = Rc::downgrade(self);
            self.back.connect_clicked(move |_| {
                if let Some(wz) = w.upgrade() {
                    wz.err.set_visible(false);
                    wz.set_step(1);
                }
            });
        }
        {
            let w = Rc::downgrade(self);
            self.next.connect_clicked(move |_| {
                let Some(wz) = w.upgrade() else { return };
                glib::spawn_future_local(async move {
                    wz.precheck().await;
                });
            });
        }
        {
            let w = Rc::downgrade(self);
            self.start.connect_clicked(move |_| {
                let Some(wz) = w.upgrade() else { return };
                glib::spawn_future_local(async move {
                    wz.start().await;
                });
            });
        }
        {
            let w = Rc::downgrade(self);
            self.stop.connect_clicked(move |b| {
                let Some(wz) = w.upgrade() else { return };
                b.set_sensitive(false);
                glib::spawn_future_local(async move {
                    let id = api::s(&wz.rec.borrow(), "id").to_string();
                    if let Err(e) = api::post(&wz.scope.server, &wz.scope.path(&format!("/tasks/{}/cancel", api::enc(&id))), json!({})).await {
                        wz.show_err(&e.text());
                    }
                });
            });
        }
        {
            let w = Rc::downgrade(self);
            self.conn.connect_changed(move |_| {
                let Some(wz) = w.upgrade() else { return };
                wz.next.set_sensitive(!wz.conn.value().is_empty());
                // 还原方式能否用按目标连接算：换了连接重新读
                glib::spawn_future_local(async move { wz.load_restore_methods().await });
            });
        }
        {
            let w = Rc::downgrade(self);
            let sub = live::on(move |server, p| {
                let Some(wz) = w.upgrade() else { return };
                if server != wz.scope.server {
                    return;
                }
                wz.on_progress(p);
            });
            self.live_sub.set(sub);
        }
    }

    /// 可选的目标连接：同类型、非只读、有写权限（同网页版）。默认原连接。
    async fn init(self: &Rc<Self>) {
        let driver = self.driver();
        let list: Vec<Conn> = self.scope.conns().await.into_iter().filter(|c| c.driver == driver && !c.read_only && (c.access == "write" || c.access == "manage")).collect();
        self.set_conns(list, api::s(&self.run, "connection_id"));
        self.load_restore_methods().await;
    }

    /// 目标连接的下拉框：默认 `def`（不在列表里时选第一个）。
    fn set_conns(&self, list: Vec<Conn>, def: &str) {
        let opts: Vec<(String, String)> = list.iter().map(|c| (c.id.clone(), if c.is_prod() { format!("{} · PROD", c.name) } else { c.name.clone() })).collect();
        let sel = if list.iter().any(|c| c.id == def) { def.to_string() } else { list.first().map(|c| c.id.clone()).unwrap_or_default() };
        self.conn.set_options(opts, &sel);
        self.no_target.set_visible(list.is_empty());
        self.conn.dd.set_visible(!list.is_empty());
        *self.conns.borrow_mut() = list;
        self.next.set_sensitive(!sel.is_empty());
    }

    /// 这种备份能用的还原方式：GET /backups/methods（按目标连接，没有目标连接时按备份的源连接）里与备份方式相同的那一项的
    /// restore_methods；读不到时按备份方式给出默认的还原方式（与旧版一致）。
    async fn load_restore_methods(self: &Rc<Self>) {
        let mut conn = self.conn.value();
        if conn.is_empty() {
            conn = api::s(&self.run, "connection_id").to_string();
        }
        let bm = api::s(&self.run, "method").to_string();
        let mut list: Vec<Value> = Vec::new();
        if !conn.is_empty() {
            if let Ok(v) = api::get_q(&self.scope.server, &self.scope.path("/methods"), json!({"connection": conn})).await {
                if let Some(m) = api::arr(&v, "methods").iter().find(|m| api::s(m, "id") == bm) {
                    list = api::arr(m, "restore_methods").to_vec();
                }
            }
        }
        if list.is_empty() {
            list = method_options(&bm).into_iter().map(|id| json!({"id": id, "available": true})).collect();
        }
        *self.rmethods.borrow_mut() = list;
        self.render_methods();
        self.render_mapping();
    }

    /// 还原方式的名称：服务端给的 name / name_en，没有时用词条。
    fn rmethod_name(m: &Value) -> String {
        let (zh, en) = (api::s(m, "name"), api::s(m, "name_en"));
        if !strings::is_zh() && !en.is_empty() {
            en.to_string()
        } else if !zh.is_empty() {
            zh.to_string()
        } else {
            restore_method_label(api::s(m, "id"))
        }
    }

    /// 还原方式单选：不可用的置灰并写明原因；默认（或原来选的不能用时）选第一个可用的。
    fn render_methods(self: &Rc<Self>) {
        util::clear_box(&self.method_box);
        let list = self.rmethods.borrow().clone();
        let cur = self.method.borrow().clone();
        let keep = list.iter().any(|m| api::s(m, "id") == cur && api::b(m, "available"));
        let sel = if keep { cur } else { list.iter().find(|m| api::b(m, "available")).map(|m| api::s(m, "id").to_string()).unwrap_or_default() };
        *self.method.borrow_mut() = sel.clone();
        // 只有一种还原方式时没得选：直接写出来（不可用时连同原因）
        if list.len() == 1 {
            let m = &list[0];
            let l = util::label(&Self::rmethod_name(m));
            l.set_valign(gtk::Align::Center);
            if !api::b(m, "available") {
                l.add_css_class("lemi-muted");
            }
            self.method_box.append(&l);
            let reason = api::s(m, "reason");
            if !api::b(m, "available") && !reason.is_empty() {
                let r = util::label(reason);
                r.add_css_class("lemi-muted");
                r.add_css_class("lemi-small");
                r.set_wrap(true);
                r.set_max_width_chars(60);
                self.method_box.append(&r);
            }
            self.next.set_sensitive(!self.conn.value().is_empty() && !sel.is_empty());
            return;
        }
        let mut first: Option<gtk::CheckButton> = None;
        for m in &list {
            let id = api::s(m, "id").to_string();
            let ok = api::b(m, "available");
            let cb = gtk::CheckButton::with_label(&Self::rmethod_name(m));
            if let Some(f) = &first {
                cb.set_group(Some(f));
            } else {
                first = Some(cb.clone());
            }
            cb.set_active(id == sel);
            cb.set_sensitive(ok);
            let w = Rc::downgrade(self);
            let id2 = id.clone();
            cb.connect_toggled(move |b| {
                let Some(wz) = w.upgrade() else { return };
                if b.is_active() {
                    *wz.method.borrow_mut() = id2.clone();
                    wz.render_mapping();
                }
            });
            self.method_box.append(&cb);
            let reason = api::s(m, "reason");
            if !ok && !reason.is_empty() {
                let l = util::label(reason);
                l.add_css_class("lemi-muted");
                l.add_css_class("lemi-small");
                l.set_wrap(true);
                l.set_max_width_chars(60);
                l.set_margin_start(26);
                self.method_box.append(&l);
            }
        }
        self.next.set_sensitive(!self.conn.value().is_empty() && !sel.is_empty());
    }

    fn is_pg(&self) -> bool {
        api::s(&self.run, "driver") == "postgres"
    }

    fn driver(&self) -> String {
        api::s(&self.run, "driver").to_string()
    }

    fn is_es(&self) -> bool {
        api::s(&self.run, "driver") == "elasticsearch"
    }

    /// 能否按库名映射改名还原：服务端在 /backups/methods 的 restore_methods 里按各驱动的声明给出所选还原方式的 rename；
    /// 取不到时按内置规则（MySQL 的库、MongoDB 的库、Redis 的逻辑库号、Elasticsearch 的索引 / 数据流 / 别名，
    /// PostgreSQL 的模式只有自研导入器能改名）。
    fn can_map(&self) -> bool {
        let method = self.method.borrow().clone();
        if let Some(r) = self.rmethods.borrow().iter().find(|m| api::s(m, "id") == method).and_then(|m| m.get("rename")).and_then(Value::as_bool) {
            return r;
        }
        matches!(self.driver().as_str(), "mysql" | "mongodb" | "redis" | "elasticsearch") || (self.is_pg() && method == "lemi")
    }

    /// 预检结果里显示库名（按库区分的驱动），其他（SQLite）显示连接名。
    fn named(&self) -> bool {
        matches!(self.driver().as_str(), "mysql" | "postgres" | "mongodb" | "redis")
    }

    /// 名称映射（换了还原方式或目标连接时重画，已经填的目标名保留）。
    fn render_mapping(&self) {
        let prev: HashMap<String, String> = self.mapping.borrow().iter().map(|(k, e)| (k.clone(), e.text().to_string())).collect();
        util::clear_box(&self.map_box);
        self.mapping.borrow_mut().clear();
        self.map_rows.borrow_mut().clear();
        *self.map_scroll.borrow_mut() = None;
        if !self.can_map() {
            return;
        }
        if self.is_es() {
            self.render_mapping_es(&prev);
            return;
        }
        let (title, tip) = if self.is_pg() {
            (tr("backup.restore.mappingPg"), tr("backup.restore.mappingHelpPg"))
        } else {
            (tr("backup.restore.mapping"), tr("backup.restore.mappingHelp"))
        };
        self.map_box.append(&util::label_with_tip(&title, &tip));
        let g = gtk::Grid::new();
        g.set_row_spacing(6);
        g.set_column_spacing(10);
        for (i, db) in api::arr(&self.run, "databases").iter().filter_map(Value::as_str).enumerate() {
            let r = i as i32;
            let l = util::label(&db_label(&self.driver(), db));
            l.add_css_class("lemi-mono");
            util::ellipsize(&l);
            l.set_hexpand(true);
            g.attach(&l, 0, r, 1, 1);
            let ar = icons::image("arrow-right", 14);
            ar.add_css_class("lemi-muted");
            g.attach(&ar, 1, r, 1, 1);
            let e = util::entry(prev.get(db).map(String::as_str).unwrap_or(db), "");
            e.add_css_class("lemi-mono");
            e.set_hexpand(true);
            g.attach(&e, 2, r, 1, 1);
            self.mapping.borrow_mut().push((db.to_string(), e));
        }
        self.map_box.append(&g);
    }

    /// Elasticsearch：备份清单里的索引、数据流、别名逐行改名（三者共用一个命名空间，映射的键就是备份里的名称）；
    /// 模板列在后面，按原名还原、不能改名，也不进映射。行多时在框里滚动。
    fn render_mapping_es(&self, prev: &HashMap<String, String>) {
        let manifest = self.run.get("manifest").cloned().unwrap_or(Value::Null);
        let objs = es_objects(&manifest, &ES_MAPPABLE);
        if objs.is_empty() {
            return;
        }
        let tpls = es_objects(&manifest, &ES_TEMPLATES);
        self.map_box.append(&util::label_with_tip(&tr("backup.restore.mappingEs"), &tr("backup.restore.mappingHelpEs")));
        let g = gtk::Grid::new();
        g.set_row_spacing(6);
        g.set_column_spacing(10);
        // 竖向滚动条浮在右边，别压住输入框
        g.set_margin_end(8);
        for (i, o) in objs.iter().chain(tpls.iter()).enumerate() {
            let r = i as i32;
            let editable = ES_MAPPABLE.contains(&o.kind);
            let src = util::hbox(6);
            src.set_hexpand(true);
            src.append(&util::badge(&es_kind_label(o.kind), ""));
            let l = util::label(&o.name);
            l.add_css_class("lemi-mono");
            util::ellipsize(&l);
            l.set_tooltip_text(Some(&o.name));
            src.append(&l);
            g.attach(&src, 0, r, 1, 1);
            let ar = icons::image("arrow-right", 14);
            ar.add_css_class("lemi-muted");
            g.attach(&ar, 1, r, 1, 1);
            let text = if editable { prev.get(&o.name).cloned().unwrap_or_else(|| o.name.clone()) } else { o.name.clone() };
            let e = util::entry(&text, "");
            e.add_css_class("lemi-mono");
            e.set_hexpand(true);
            g.attach(&e, 2, r, 1, 1);
            if editable {
                self.mapping.borrow_mut().push((o.name.clone(), e));
            } else {
                e.set_sensitive(false);
            }
            self.map_rows.borrow_mut().push((o.kind, o.name.clone(), editable));
        }
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_propagate_natural_height(true);
        sw.set_child(Some(&g));
        self.map_box.append(&sw);
        fit_list(&sw, 600, 300);
        *self.map_scroll.borrow_mut() = Some(sw);
    }

    fn set_step(&self, n: u8) {
        self.step.set(n);
        self.stack.set_visible_child_name(&n.to_string());
        util::clear_box(&self.steps);
        for i in 1..=3u8 {
            let bx = util::hbox(6);
            let num = util::badge(&i.to_string(), if i == n { "accent" } else if i < n { "success" } else { "" });
            bx.append(&num);
            let l = util::label(&tr(&format!("backup.restore.step.{i}")));
            if i == n {
                l.add_css_class("lemi-bold");
            } else {
                l.add_css_class("lemi-muted");
            }
            bx.append(&l);
            self.steps.append(&bx);
        }
        self.back.set_visible(n == 2);
        self.cancel.set_visible(n < 3);
        self.next.set_visible(n == 1);
        self.start.set_visible(n == 2);
        let finished = n == 3 && self.finished();
        self.stop.set_visible(n == 3 && !finished);
        self.done.set_visible(n == 3 && finished);
        // 焦点放在这一步要操作的地方（也免得可选中的文字被整段选中）
        match n {
            1 => {
                self.d.set_default(&self.next);
                self.next.grab_focus();
            }
            2 => {
                let first = self
                    .es_entry
                    .borrow()
                    .clone()
                    .or_else(|| self.confirms.borrow().values().next().cloned())
                    .or_else(|| self.prod_entry.borrow().as_ref().map(|(_, e)| e.clone()));
                match first {
                    Some(e) => {
                        e.grab_focus();
                    }
                    None => {
                        self.back.grab_focus();
                    }
                }
            }
            _ => {
                if finished {
                    self.d.set_default(&self.done);
                    self.done.grab_focus();
                } else {
                    self.stop.grab_focus();
                }
            }
        }
    }

    fn finished(&self) -> bool {
        let r = self.rec.borrow();
        !r.is_null() && api::s(&r, "status") != "running"
    }

    fn show_err(&self, t: &str) {
        self.err.set_text(t);
        self.err.set_visible(!t.is_empty());
    }

    fn body(&self) -> Value {
        let mut map = Map::new();
        if self.can_map() {
            for (db, e) in self.mapping.borrow().iter() {
                map.insert(db.clone(), json!(e.text().trim()));
            }
        }
        let mut confirm = Map::new();
        for (k, e) in self.confirms.borrow().iter() {
            confirm.insert(k.clone(), json!(e.text().trim()));
        }
        // Elasticsearch：每个要确认的对象（目标名）都对应同一个输入
        if let Some(e) = self.es_entry.borrow().as_ref() {
            let typed = e.text().trim().to_string();
            for it in self.items.borrow().iter().filter(|it| api::b(it, "need_confirm")) {
                confirm.insert(api::s(it, "target").to_string(), json!(typed));
            }
        }
        json!({"connection_id": self.conn.value(), "database_map": map, "method": self.method.borrow().clone(), "target_id": self.source.value(), "confirm": confirm})
    }

    fn target_conn(&self) -> Option<Conn> {
        let id = self.conn.value();
        self.conns.borrow().iter().find(|c| c.id == id).cloned()
    }

    /// 预检：目标是否存在、是否为空（非空要输入库名 / 连接名确认）。
    pub async fn precheck(self: &Rc<Self>) -> bool {
        self.show_err("");
        self.next.set_sensitive(false);
        self.confirms.borrow_mut().clear();
        *self.es_entry.borrow_mut() = None;
        let path = self.scope.path(&format!("/runs/{}/restore/precheck", api::enc(api::s(&self.run, "id"))));
        let r = api::post(&self.scope.server, &path, self.body()).await;
        self.next.set_sensitive(true);
        match r {
            Ok(v) => {
                *self.items.borrow_mut() = api::arr(&v, "items").to_vec();
                self.render_check();
                self.set_step(2);
                let me = api::s(&v, "method_error");
                if !me.is_empty() {
                    self.show_err(me);
                }
                true
            }
            Err(e) => {
                self.show_err(&e.text());
                false
            }
        }
    }

    fn render_check(self: &Rc<Self>) {
        util::clear_box(&self.check_box);
        self.confirms.borrow_mut().clear();
        self.check_order.borrow_mut().clear();
        *self.es_entry.borrow_mut() = None;
        *self.prod_entry.borrow_mut() = None;
        let conn = self.target_conn();
        // Elasticsearch 要确认时输入的就是目标连接名：生产环境连接不用再输一次
        let typed_conn = if self.is_es() {
            self.render_check_es()
        } else {
            self.render_check_dbs(conn.as_ref());
            None
        };
        // 生产环境连接：不管目标是否为空，都要再输入连接名确认
        if let Some(c) = conn.filter(|c| c.is_prod() && typed_conn.as_deref() != Some(c.name.as_str())) {
            let card = util::vbox(8);
            card.add_css_class("lemi-card");
            card.add_css_class("prod");
            let h = util::hbox(8);
            let img = icons::image("shield", 15);
            img.add_css_class("lemi-danger");
            h.append(&img);
            h.append(&util::badge("PROD", "danger"));
            let t = util::label(&c.name);
            t.add_css_class("lemi-bold");
            h.append(&t);
            card.append(&h);
            let m = util::label(&trf!("linux.backup.restore.prodConfirm", name = c.name));
            m.set_wrap(true);
            m.set_max_width_chars(70);
            m.add_css_class("lemi-small");
            card.append(&m);
            let e = util::entry("", &trf!("backup.restore.confirmPh", name = c.name));
            let w = Rc::downgrade(self);
            e.connect_changed(move |_| {
                if let Some(wz) = w.upgrade() {
                    wz.sync_start();
                }
            });
            card.append(&e);
            self.check_box.append(&card);
            *self.prod_entry.borrow_mut() = Some((c.name.clone(), e));
        }
        self.sync_start();
    }

    /// 按库的预检：每个目标库一张卡片，目标非空的要输入库名（SQLite 为连接名）确认。
    fn render_check_dbs(self: &Rc<Self>, conn: Option<&Conn>) {
        let cname = conn.map(|c| c.name.clone()).unwrap_or_default();
        let named = self.named();
        let driver = self.driver();
        for it in self.items.borrow().iter() {
            let need = api::b(it, "need_confirm");
            let card = util::vbox(8);
            card.add_css_class("lemi-card");
            let h = util::hbox(8);
            let img = icons::image(if need { "warning" } else { "success" }, 15);
            img.add_css_class(if need { "lemi-warning" } else { "lemi-success" });
            h.append(&img);
            let t = util::label(&if named { db_label(&driver, api::s(it, "target")) } else { cname.clone() });
            t.add_css_class("lemi-mono");
            h.append(&t);
            let state = if !api::b(it, "exists") {
                tr("backup.restore.notExists")
            } else if api::i(it, "tables") > 0 {
                trf!("backup.restore.tables", n = api::i(it, "tables"))
            } else {
                tr("backup.restore.empty")
            };
            h.append(&util::muted_line(&state));
            card.append(&h);
            if need {
                let text = api::s(it, "confirm_text").to_string();
                let msg = if named { trf!("backup.restore.needConfirm", name = text) } else { trf!("backup.restore.sqliteConfirm", name = text) };
                let m = util::label(&msg);
                m.set_wrap(true);
                m.set_max_width_chars(70);
                m.add_css_class("lemi-small");
                card.append(&m);
                let e = util::entry("", &trf!("backup.restore.confirmPh", name = text));
                e.add_css_class("lemi-mono");
                let w = Rc::downgrade(self);
                e.connect_changed(move |_| {
                    if let Some(wz) = w.upgrade() {
                        wz.sync_start();
                    }
                });
                card.append(&e);
                self.confirms.borrow_mut().insert(api::s(it, "target").to_string(), e);
            }
            self.check_box.append(&card);
        }
    }

    /// Elasticsearch 的预检：备份里的每个对象一行（类型、目标名，改了名的附原名，目标上现有的文档数或是否已存在），
    /// 要确认的排在前面，行多时滚动；已有的同名对象统一输入一次连接名。返回要输入的文字（没有要确认的对象时为 None）。
    fn render_check_es(self: &Rc<Self>) -> Option<String> {
        let manifest = self.run.get("manifest").cloned().unwrap_or(Value::Null);
        let kinds: HashMap<String, &'static str> = es_objects(&manifest, &ES_MAPPABLE).into_iter().map(|o| (o.name, o.kind)).collect();
        let items = es_sorted(&self.items.borrow());
        let list = util::vbox(0);
        let mut order = Vec::new();
        for (i, it) in items.iter().enumerate() {
            if i > 0 {
                list.append(&gtk::Separator::new(gtk::Orientation::Horizontal));
            }
            let need = api::b(it, "need_confirm");
            let (src, tgt) = (api::s(it, "source"), api::s(it, "target"));
            let row = util::hbox(8);
            row.set_margin_top(6);
            row.set_margin_bottom(6);
            row.set_margin_start(10);
            row.set_margin_end(10);
            let img = icons::image(if need { "warning" } else { "success" }, 14);
            img.add_css_class(if need { "lemi-warning" } else { "lemi-success" });
            row.append(&img);
            row.append(&util::badge(&es_kind_label(es_item_of(src, &kinds).0), ""));
            let name = es_item_of(tgt, &kinds).1;
            let mut markup = glib::markup_escape_text(name).to_string();
            let mut tip = name.to_string();
            if src != tgt {
                markup.push_str(&format!("<span fgalpha=\"55%\"> ← {}</span>", glib::markup_escape_text(src)));
                tip = format!("{name} ← {src}");
            }
            let nm = gtk::Label::new(None);
            nm.set_markup(&markup);
            nm.set_xalign(0.0);
            nm.add_css_class("lemi-mono");
            util::ellipsize(&nm);
            nm.set_hexpand(true);
            nm.set_tooltip_text(Some(&tip));
            row.append(&nm);
            let state = if !api::b(it, "exists") {
                tr("backup.restore.notExists")
            } else if api::i(it, "tables") > 0 {
                trf!("backup.restore.docs", n = fmt_count(api::i(it, "tables")))
            } else {
                tr("backup.restore.exists")
            };
            let st = util::label(&state);
            st.add_css_class("lemi-muted");
            row.append(&st);
            list.append(&row);
            order.push(tgt.to_string());
        }
        *self.check_order.borrow_mut() = order;
        let frame = gtk::Frame::new(None);
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_propagate_natural_height(true);
        sw.set_child(Some(&list));
        frame.set_child(Some(&sw));
        self.check_box.append(&frame);
        fit_list(&sw, 600, 340);
        let pending: Vec<&Value> = items.iter().filter(|it| api::b(it, "need_confirm")).collect();
        let first = pending.first()?;
        let text = api::s(first, "confirm_text").to_string();
        let m = util::label(&trf!("backup.restore.esConfirm", n = pending.len(), name = text));
        m.set_wrap(true);
        m.set_max_width_chars(70);
        m.add_css_class("lemi-small");
        self.check_box.append(&m);
        let e = util::entry("", &trf!("backup.restore.confirmPh", name = text));
        e.add_css_class("lemi-mono");
        let w = Rc::downgrade(self);
        e.connect_changed(move |_| {
            if let Some(wz) = w.upgrade() {
                wz.sync_start();
            }
        });
        self.check_box.append(&e);
        *self.es_entry.borrow_mut() = Some(e);
        Some(text)
    }

    /// 「开始还原」：需要确认的都输对了才能点（Elasticsearch 是同一个输入对照每个要确认的对象）。
    fn sync_start(&self) {
        let items = self.items.borrow();
        let confirms = self.confirms.borrow();
        let es = self.es_entry.borrow();
        let mut ok = items.iter().all(|it| {
            if !api::b(it, "need_confirm") {
                return true;
            }
            let typed = match es.as_ref() {
                Some(e) => Some(e.text()),
                None => confirms.get(api::s(it, "target")).map(|e| e.text()),
            };
            typed.map(|t| t.trim() == api::s(it, "confirm_text")).unwrap_or(false)
        });
        if let Some((name, e)) = self.prod_entry.borrow().as_ref() {
            ok = ok && e.text().trim() == name.as_str();
        }
        self.start.set_sensitive(ok);
    }

    /// 开始还原（异步执行，结果看实时进度与还原记录）。
    pub async fn start(self: &Rc<Self>) -> bool {
        self.show_err("");
        self.start.set_sensitive(false);
        let path = self.scope.path(&format!("/runs/{}/restore", api::enc(api::s(&self.run, "id"))));
        match api::post(&self.scope.server, &path, self.body()).await {
            Ok(rec) => {
                live::seed(&self.scope.server, &rec);
                let id = api::s(&rec, "id").to_string();
                *self.rec.borrow_mut() = rec;
                self.render_result();
                self.set_step(3);
                // 结束的消息可能在接口返回之前就到了
                if live::get(&self.scope.server, &id).map(|p| api::b(&p, "done")).unwrap_or(false) {
                    self.finish(id);
                }
                true
            }
            Err(e) => {
                if e.code == "restore_confirm_required" {
                    if let Some(a) = e.extra.as_array() {
                        *self.items.borrow_mut() = a.clone();
                        self.render_check();
                    }
                }
                self.sync_start();
                self.show_err(&e.text());
                false
            }
        }
    }

    fn render_result(&self) {
        util::clear_box(&self.result_box);
        *self.prog.borrow_mut() = None;
        let rec = self.rec.borrow().clone();
        if api::s(&rec, "status") == "running" {
            let id = api::s(&rec, "id");
            let pv = ProgressView::new(false);
            match live::get(&self.scope.server, id) {
                Some(p) => pv.set(&p),
                None => pv.waiting(),
            }
            self.result_box.append(&pv.root);
            let l = util::muted_line(&tr("backup.restore.running"));
            self.result_box.append(&l);
            *self.prog.borrow_mut() = Some(pv);
            return;
        }
        let ok = api::s(&rec, "status") == "success";
        let mut lines: Vec<String> = Vec::new();
        lines.push(if ok { tr("backup.restore.done") } else { tr("backup.restore.failed") });
        if let Some(imp) = rec.get("result").and_then(|r| r.get("import")) {
            let n = imp.get("Statements").or_else(|| imp.get("statements")).and_then(Value::as_i64).unwrap_or(0);
            let errs = imp.get("Errors").or_else(|| imp.get("errors")).and_then(Value::as_i64).unwrap_or(0);
            let mut t = trf!("backup.restore.statements", n = fmt_count(n));
            if errs > 0 {
                t = format!("{t} · {}", trf!("backup.restore.errors", n = errs));
            }
            lines.push(t);
        }
        let prev = rec.get("result").map(|r| api::s(r, "previous_file").to_string()).unwrap_or_default();
        if !prev.is_empty() {
            lines.push(trf!("backup.restore.previous", f = prev));
        }
        if ok {
            self.result_box.append(&notice("success", "success", &lines.join("\n")));
        } else {
            let mut t = lines.join("\n");
            let e = api::s(&rec, "error");
            if !e.is_empty() {
                t = format!("{t}\n{e}");
            }
            self.result_box.append(&notice("danger", "error", &t));
        }
    }

    fn on_progress(self: &Rc<Self>, p: &Value) {
        let id = api::s(&self.rec.borrow(), "id").to_string();
        if id.is_empty() || api::s(p, "id") != id {
            return;
        }
        if !api::b(p, "done") {
            if let Some(pv) = self.prog.borrow().as_ref() {
                pv.set(p);
            }
            return;
        }
        self.finish(id);
    }

    /// 还原结束：读还原记录，显示结果。
    fn finish(self: &Rc<Self>, id: String) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let path = me.scope.path(&format!("/restores/{}", api::enc(&id)));
            match api::get(&me.scope.server, &path).await {
                Ok(v) => *me.rec.borrow_mut() = v,
                Err(_) => {
                    // 读不到记录时用进度里的最终状态
                    let mut r = me.rec.borrow().clone();
                    r["status"] = json!(api::s(&live::get(&me.scope.server, &id).unwrap_or(Value::Null), "status"));
                    *me.rec.borrow_mut() = r;
                }
            }
            me.render_result();
            me.set_step(3);
            if let Some(f) = &me.on_done {
                f();
            }
        });
    }

    /// 选中的还原方式（还原方式读到之前为空；自测用）。
    pub fn selected_method(&self) -> String {
        self.method.borrow().clone()
    }

    /// 还原是否已经结束（自测用）。
    pub fn is_finished(&self) -> bool {
        self.finished()
    }

    /// 把需要输入的确认文字都填上（自测用）。
    pub fn fill_confirmations(&self) {
        let items = self.items.borrow().clone();
        for it in &items {
            if let Some(e) = self.confirms.borrow().get(api::s(it, "target")) {
                e.set_text(api::s(it, "confirm_text"));
            }
        }
        if let (Some(e), Some(it)) = (self.es_entry.borrow().as_ref(), items.iter().find(|it| api::b(it, "need_confirm"))) {
            e.set_text(api::s(it, "confirm_text"));
        }
        if let Some((name, e)) = self.prod_entry.borrow().as_ref() {
            e.set_text(name);
        }
        self.sync_start();
    }

    /// 改某个库 / 对象的目标名（同在输入框里改；自测用）。没有这一行（或它不能改名）时返回 false。
    pub fn set_mapping(&self, name: &str, to: &str) -> bool {
        match self.mapping.borrow().iter().find(|(k, _)| k == name) {
            Some((_, e)) => {
                e.set_text(to);
                true
            }
            None => false,
        }
    }

    /// Elasticsearch 映射里的行：类型、名称、能否改名（自测用）。
    pub fn mapping_rows(&self) -> Vec<(&'static str, String, bool)> {
        self.map_rows.borrow().clone()
    }

    /// 名称映射滚到最后（自测截图用）。
    pub fn scroll_mapping_to_end(&self) {
        if let Some(sw) = self.map_scroll.borrow().as_ref() {
            let adj = sw.vadjustment();
            adj.set_value(adj.upper() - adj.page_size());
        }
    }

    /// 发给预检 / 还原接口的请求体（自测用）。
    pub fn request_body(&self) -> Value {
        self.body()
    }

    /// 直接显示一份预检结果（自测的样例页用，不调接口）。
    pub fn show_precheck(self: &Rc<Self>, items: Vec<Value>) {
        self.show_err("");
        *self.items.borrow_mut() = items;
        self.render_check();
        self.set_step(2);
    }

    /// Elasticsearch 预检列表里各对象的目标名，按显示顺序（自测用）。
    pub fn precheck_rows(&self) -> Vec<String> {
        self.check_order.borrow().clone()
    }

    /// 「开始还原」能不能点（自测用）。
    pub fn can_start(&self) -> bool {
        self.start.is_sensitive()
    }

    /// 回到第一步（同「上一步」按钮）。
    pub fn back_to_target(&self) {
        self.show_err("");
        self.set_step(1);
    }

    fn close(&self) {
        if self.closed.replace(true) {
            return;
        }
        live::off(self.live_sub.replace(0));
        self.d.close();
    }
}

/// 这种备份可用的还原方式（第一个为默认）。
fn method_options(m: &str) -> Vec<&'static str> {
    match m {
        "mysqldump" => vec!["mysql", "lemi"],
        "pg_dump" => vec!["psql", "lemi"],
        "mongodump" => vec!["mongorestore", "lemi"],
        "commands" => vec!["commands"],
        "sqlite_file" => vec!["sqlite_file"],
        _ => vec!["lemi"],
    }
}

/// 滚动区按内容的自然高度撑开（最多 `max`，多了滚动）：窗口已经显示时也跟着长高，内容少时不留空白。
fn fit_list(sw: &gtk::ScrolledWindow, width: i32, max: i32) {
    let Some(child) = sw.child() else { return };
    let w = if sw.width() > 0 { sw.width() } else { width };
    let (_, nat, _, _) = child.measure(gtk::Orientation::Vertical, w);
    sw.set_max_content_height(max);
    sw.set_min_content_height(nat.min(max));
}

// ---------- Elasticsearch 的对象（docs/drivers/elasticsearch.md §11.2–11.3，同网页版 esrestore.ts） ----------

/// 备份清单里的库 → 对象类型：库 `_` 是索引，其余各是一类对象（模板只列名称）。
const ES_DBS: [(&str, &str); 6] = [
    ("_", "index"),
    ("_data_stream", "data_stream"),
    ("_alias", "alias"),
    ("_component_template", "component_template"),
    ("_index_template", "index_template"),
    ("_template", "template"),
];
/// 能改名的对象：索引、数据流、别名（共用一个命名空间）。
const ES_MAPPABLE: [&str; 3] = ["index", "data_stream", "alias"];
/// 模板：按原名还原，预检条目里写成 `_<类型>/<名称>`。
const ES_TEMPLATES: [&str; 3] = ["component_template", "index_template", "template"];

struct EsObject {
    kind: &'static str,
    name: String,
}

/// 备份清单里某几类对象，按 `kinds` 的顺序排列（早期的清单只有库 `_`，数据流也当索引）。
/// 能改名的对象同名只取第一个；模板按类型区分（不同类型的模板可以同名）。
fn es_objects(manifest: &Value, kinds: &[&'static str]) -> Vec<EsObject> {
    let mut out = Vec::new();
    let mut seen = HashSet::new();
    for &kind in kinds {
        for d in api::arr(manifest, "databases") {
            if ES_DBS.iter().find(|(db, _)| *db == api::s(d, "Name")).map(|(_, k)| *k) != Some(kind) {
                continue;
            }
            for t in api::arr(d, "Tables") {
                let Some(name) = t.get("Name").and_then(Value::as_str) else { continue };
                let key = if ES_MAPPABLE.contains(&kind) { name.to_string() } else { format!("_{kind}/{name}") };
                if seen.insert(key) {
                    out.push(EsObject { kind, name: name.to_string() });
                }
            }
        }
    }
    out
}

/// 预检条目里的对象：模板写成 `_<类型>/<名称>`；其他按清单里的类型（找不到的当索引，例如改了名的目标名）。
fn es_item_of<'a>(key: &'a str, kinds: &HashMap<String, &'static str>) -> (&'static str, &'a str) {
    for k in ES_TEMPLATES {
        if let Some(name) = key.strip_prefix('_').and_then(|r| r.strip_prefix(k)).and_then(|r| r.strip_prefix('/')) {
            return (k, name);
        }
    }
    (kinds.get(key).copied().unwrap_or("index"), key)
}

/// 对象类型的名称（同网页版 esKindLabel）。
fn es_kind_label(kind: &str) -> String {
    match kind {
        "index" => tr("es.st.kind.index"),
        "data_stream" => tr("es.st.kind.datastream"),
        "alias" => tr("es.st.kind.alias"),
        "component_template" => tr("es.template.component_template"),
        "index_template" => tr("es.template.index_template"),
        "template" => tr("es.template.legacy_template"),
        other => other.to_string(),
    }
}

/// 预检条目的显示顺序：要确认的排在前面，其余保持服务端给的顺序（索引、数据流、别名、模板）。
fn es_sorted(items: &[Value]) -> Vec<Value> {
    let mut v = items.to_vec();
    v.sort_by_key(|it| !api::b(it, "need_confirm"));
    v
}

// ---------- 还原记录 ----------

pub struct RestoresPane {
    pub root: gtk::Box,
    scope: Scope,
    list: gtk::ListBox,
    frame: gtk::Frame,
    empty: gtk::Label,
    more: gtk::Button,
    recs: RefCell<Vec<Value>>,
    cursor: RefCell<String>,
    pub loaded: Cell<bool>,
    progress: RefCell<HashMap<String, Rc<ProgressView>>>,
    open_run: Rc<dyn Fn(String)>,
    timer: RefCell<Option<glib::SourceId>>,
}

impl RestoresPane {
    pub fn new(scope: Scope, open_run: Rc<dyn Fn(String)>) -> Rc<Self> {
        let root = util::vbox(10);
        let frame = gtk::Frame::new(None);
        let list = gtk::ListBox::new();
        list.add_css_class("rich-list");
        list.set_selection_mode(gtk::SelectionMode::None);
        frame.set_child(Some(&list));
        frame.set_visible(false);
        root.append(&frame);
        let empty = util::label(&tr("backup.restores.empty"));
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
        let me = Rc::new(RestoresPane {
            root,
            scope,
            list,
            frame,
            empty,
            more,
            recs: RefCell::new(Vec::new()),
            cursor: RefCell::new(String::new()),
            loaded: Cell::new(false),
            progress: RefCell::new(HashMap::new()),
            open_run,
            timer: RefCell::new(None),
        });
        let w = Rc::downgrade(&me);
        me.more.connect_clicked(move |_| {
            if let Some(me) = w.upgrade() {
                me.load(false);
            }
        });
        me
    }

    pub fn load(self: &Rc<Self>, reset: bool) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let mut q = json!({"limit": 50});
            let cur = me.cursor.borrow().clone();
            if !reset && !cur.is_empty() {
                q["cursor"] = json!(cur);
            }
            match api::get_q(&me.scope.server, &me.scope.path("/restores"), q).await {
                Ok(v) => {
                    let list = api::arr(&v, "restores").to_vec();
                    for r in &list {
                        live::seed(&me.scope.server, r);
                    }
                    if reset {
                        *me.recs.borrow_mut() = list;
                    } else {
                        me.recs.borrow_mut().extend(list);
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
        let recs = self.recs.borrow();
        let member = self.scope.at_least("member");
        for r in recs.iter() {
            let row = gtk::ListBoxRow::new();
            row.set_activatable(false);
            let hb = util::hbox(12);
            let st = status_badge(api::s(r, "status"));
            st.set_valign(gtk::Align::Start);
            st.set_margin_top(2);
            hb.append(&st);
            let main = util::vbox(2);
            main.set_hexpand(true);
            let t1 = util::hbox(4);
            let ar = icons::image("arrow-right", 12);
            ar.add_css_class("lemi-muted");
            t1.append(&ar);
            let cn = util::label(api::s(r, "connection_name"));
            cn.add_css_class("lemi-bold");
            t1.append(&cn);
            let mt = map_text(r.get("database_map"));
            if !mt.is_empty() {
                let l = util::muted_line(&format!("· {mt}"));
                l.add_css_class("lemi-mono");
                t1.append(&l);
            }
            main.append(&t1);
            let fin = api::i(r, "finished_at");
            let mut t = format!("{} · {}", fmt_time(api::i(r, "started_at")), restore_method_label(api::s(r, "method")));
            if fin > 0 {
                t = format!("{t} · {}", fmt_duration(fin - api::i(r, "started_at")));
            }
            let l = util::muted_line(&t);
            l.add_css_class("lemi-small");
            main.append(&l);
            let id = api::s(r, "id").to_string();
            let running = api::s(r, "status") == "running";
            if running {
                let pv = ProgressView::new(true);
                pv.root.set_size_request(320, -1);
                pv.root.set_halign(gtk::Align::Start);
                match live::get(&self.scope.server, &id) {
                    Some(p) => pv.set(&p),
                    None => pv.waiting(),
                }
                main.append(&pv.root);
                self.progress.borrow_mut().insert(id.clone(), pv);
            }
            let e = api::s(r, "error");
            if !e.is_empty() {
                let l = util::label(e);
                l.add_css_class("lemi-danger");
                l.add_css_class("lemi-small");
                l.set_wrap(true);
                l.set_selectable(true);
                main.append(&l);
            }
            let prev = r.get("result").map(|x| api::s(x, "previous_file").to_string()).unwrap_or_default();
            if !prev.is_empty() {
                let l = util::muted_line(&trf!("backup.restore.previous", f = prev));
                l.add_css_class("lemi-small");
                main.append(&l);
            }
            hb.append(&main);
            if running && member {
                let c = util::button(Some("stop"), &tr("backup.cancel"));
                c.set_valign(gtk::Align::Center);
                let (sc, id2) = (self.scope.clone(), id.clone());
                c.connect_clicked(move |b| {
                    b.set_sensitive(false);
                    let (sc, id) = (sc.clone(), id2.clone());
                    glib::spawn_future_local(async move {
                        if let Err(e) = api::post(&sc.server, &sc.path(&format!("/tasks/{}/cancel", api::enc(&id))), json!({})).await {
                            util::toast_error(&e.text());
                        }
                    });
                });
                hb.append(&c);
            }
            let from = gtk::Button::with_label(&tr("backup.restores.from"));
            from.add_css_class("flat");
            from.set_valign(gtk::Align::Center);
            let open = self.open_run.clone();
            let rid = api::s(r, "run_id").to_string();
            from.connect_clicked(move |_| open(rid.clone()));
            hb.append(&from);
            row.set_child(Some(&hb));
            self.list.append(&row);
        }
        self.frame.set_visible(!recs.is_empty());
        self.empty.set_visible(recs.is_empty() && self.loaded.get());
        self.more.set_visible(!self.cursor.borrow().is_empty());
    }

    pub fn on_progress(self: &Rc<Self>, p: &Value) {
        if api::s(p, "kind") != "restore" {
            return;
        }
        if !api::b(p, "done") {
            if let Some(pv) = self.progress.borrow().get(api::s(p, "id")) {
                pv.set(p);
            }
            let known = self.recs.borrow().iter().any(|r| api::s(r, "id") == api::s(p, "id"));
            if known {
                return;
            }
        }
        if let Some(t) = self.timer.borrow_mut().take() {
            t.remove();
        }
        let w = Rc::downgrade(self);
        let t = glib::timeout_add_local_once(Duration::from_millis(300), move || {
            if let Some(me) = w.upgrade() {
                me.timer.borrow_mut().take();
                me.load(true);
            }
        });
        *self.timer.borrow_mut() = Some(t);
    }

    pub fn close(&self) {
        if let Some(t) = self.timer.borrow_mut().take() {
            t.remove();
        }
    }

    /// 列表里的记录（自测用）。
    pub fn records(&self) -> Vec<Value> {
        self.recs.borrow().clone()
    }
}

/// 库名映射的文字（同名的只写一次）。
fn map_text(m: Option<&Value>) -> String {
    let Some(o) = m.and_then(Value::as_object) else { return String::new() };
    o.iter()
        .map(|(a, b)| {
            let b = b.as_str().unwrap_or("");
            if a == b {
                a.clone()
            } else {
                format!("{a} → {b}")
            }
        })
        .collect::<Vec<_>>()
        .join(", ")
}
