//! 各分区共用的部件：分区接口、定时取数、工具栏、错误提示位；以及 MySQL / SQLite 共用的两个分区：
//! 变量（SQLite 为编译选项）与表大小排行。
//!
//! 定时取数只在分区真正显示在屏幕上时进行：标签切走、切到别的分区、窗口隐藏到托盘时控件取消映射，
//! 定时器随之停止；重新显示时立即取一次再接着定时（同网页版「标签不活动时暂停」）。

use std::cell::{Cell, RefCell};
use std::rc::Rc;
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::format::{self, field};
use super::table::{count_line, Column, DataTable, KvTable};
use crate::core::api;
use crate::core::model::Conn;
use crate::core::rpc::RpcError;
use crate::core::tr;
use crate::trf;
use crate::widgets::util;

/// 监控页的一个分区。
pub trait Pane {
    fn widget(&self) -> gtk::Widget;
    /// 手动刷新（工具栏按钮、F5）。
    fn refresh(self: Rc<Self>);
    /// 标签关闭：停掉定时器，之后不再取数。
    fn stop(&self);
    /// 第一次取数已经完成（成功或失败；自测等待用）。
    fn loaded(&self) -> bool;
    /// 曲线样本数（状态 / 指标分区；自测等待用）。
    fn samples(&self) -> usize {
        0
    }
    /// 自测用：鼠标停在第 `card` 张曲线卡片上（没有曲线时返回 false）。
    fn hover_chart(&self, _card: usize) -> bool {
        false
    }
}

/// 分区共用的连接信息。
pub struct PaneCtx {
    pub server: String,
    pub conn: Conn,
}

impl PaneCtx {
    pub fn can_manage(&self) -> bool {
        self.conn.can_manage()
    }
}

pub fn now_ms() -> i64 {
    glib::real_time() / 1000
}

/// 取一个监控分区：返回 (data, at)。
pub async fn fetch(server: &str, conn_id: &str, what: &str, query: Option<Value>) -> Result<(Value, i64), RpcError> {
    let path = format!("/connections/{}/monitor/{}", api::enc(conn_id), api::enc(what));
    let v = match query {
        Some(q) => api::get_q(server, &path, q).await?,
        None => api::get(server, &path).await?,
    };
    let at = v.get("at").and_then(Value::as_i64).unwrap_or_else(now_ms);
    Ok((v.get("data").cloned().unwrap_or(Value::Null), at))
}

/// 定时取数的状态。
#[derive(Default)]
pub struct Poll {
    timer: RefCell<Option<glib::SourceId>>,
    pub busy: Cell<bool>,
    pub stopped: Cell<bool>,
    /// 自动刷新间隔（秒），0 = 不自动刷新
    pub interval: Cell<u32>,
    pub loaded: Cell<bool>,
}

impl Poll {
    pub fn new(interval: u32) -> Self {
        let p = Poll::default();
        p.interval.set(interval);
        p
    }

    pub fn cancel(&self) {
        if let Some(id) = self.timer.borrow_mut().take() {
            id.remove();
        }
    }

    /// `interval` 秒后再取一次（分区不在屏幕上、已停止或间隔为 0 时不排）。
    pub fn after<T: 'static>(&self, root: &gtk::Widget, me: &Rc<T>, get: fn(&T) -> &Poll, run: fn(&Rc<T>)) {
        self.cancel();
        let s = self.interval.get();
        if self.stopped.get() || s == 0 || !root.is_mapped() {
            return;
        }
        let w = Rc::downgrade(me);
        let id = glib::timeout_add_local_once(Duration::from_secs(s as u64), move || {
            if let Some(me) = w.upgrade() {
                get(&me).timer.borrow_mut().take();
                run(&me);
            }
        });
        self.timer.replace(Some(id));
    }

    pub fn stop(&self) {
        self.stopped.set(true);
        self.cancel();
    }
}

/// 分区显示时取数（`reload` 为 true 时每次显示都重新取，否则只取第一次），隐藏时停掉定时器。
pub fn watch_mapped<T: 'static>(root: &gtk::Widget, me: &Rc<T>, get: fn(&T) -> &Poll, run: fn(&Rc<T>), reload: bool) {
    let w = Rc::downgrade(me);
    root.connect_map(move |_| {
        let Some(me) = w.upgrade() else { return };
        let p = get(&me);
        if p.stopped.get() || (!reload && p.loaded.get()) {
            return;
        }
        // 映射信号里不直接发请求：推到空闲时，避免与切换动画抢帧
        let w2 = Rc::downgrade(&me);
        glib::idle_add_local_once(move || {
            if let Some(me) = w2.upgrade() {
                run(&me);
            }
        });
    });
    let w = Rc::downgrade(me);
    root.connect_unmap(move |_| {
        if let Some(me) = w.upgrade() {
            get(&me).cancel();
        }
    });
}

/// 分区上方的工具栏。
pub fn pane_bar() -> gtk::Box {
    let b = util::hbox(8);
    b.set_margin_top(8);
    b.set_margin_bottom(8);
    b.set_margin_start(12);
    b.set_margin_end(12);
    b
}

/// 分区内容的边距（左右 12，下 12）。
pub fn body_margins(w: &impl IsA<gtk::Widget>) {
    w.set_margin_start(12);
    w.set_margin_end(12);
    w.set_margin_bottom(12);
}

/// 搜索框。
pub fn search_entry(placeholder: &str, chars: i32) -> gtk::SearchEntry {
    let e = gtk::SearchEntry::new();
    e.set_placeholder_text(Some(placeholder));
    e.set_width_chars(chars);
    e
}

/// 工具栏右侧：「更新于」时间 + 刷新按钮。
pub struct Updated {
    pub label: gtk::Label,
    pub button: gtk::Button,
}

impl Updated {
    pub fn new(bar: &gtk::Box) -> Self {
        let label = util::muted_line("");
        label.add_css_class("numeric");
        label.add_css_class("lemi-small");
        let button = util::icon_button("refresh", &tr("common.refresh"));
        bar.append(&label);
        bar.append(&button);
        Updated { label, button }
    }

    pub fn set_at(&self, at: i64) {
        self.label.set_text(&format::format_clock(at, true));
    }

    pub fn set_busy(&self, busy: bool) {
        self.button.set_sensitive(!busy);
    }
}

/// 自动刷新间隔下拉（时钟图标 + 不刷新 / 2s / 5s / 10s，另加分区自己的默认值）。
pub fn interval_dropdown(bar: &gtk::Box, extra: u32, selected: u32) -> (gtk::DropDown, Vec<(String, String)>) {
    let mut vals: Vec<u32> = vec![0, 2, 5, 10];
    if !vals.contains(&extra) {
        vals.push(extra);
    }
    vals.sort_unstable();
    let opts: Vec<(String, String)> = vals.iter().map(|v| (v.to_string(), if *v == 0 { tr("monitor.off") } else { format!("{v}s") })).collect();
    let dd = util::dropdown(&opts, &selected.to_string());
    dd.set_tooltip_text(Some(&tr("monitor.autoRefresh")));
    dd.set_valign(gtk::Align::Center);
    let icon = crate::core::icons::image("clock", 14);
    icon.add_css_class("lemi-muted");
    bar.append(&icon);
    bar.append(&dd);
    (dd, opts)
}

/// 「前 N 个」下拉。
pub fn limit_dropdown(bar: &gtk::Box, values: &[u32], selected: u32) -> (gtk::DropDown, Vec<(String, String)>) {
    let l = util::muted_line(&tr("monitor.top"));
    bar.append(&l);
    let opts: Vec<(String, String)> = values.iter().map(|v| (v.to_string(), v.to_string())).collect();
    let dd = util::dropdown(&opts, &selected.to_string());
    dd.set_valign(gtk::Align::Center);
    bar.append(&dd);
    (dd, opts)
}

/// 错误提示位（错误框 + 可选的重试按钮）。
pub struct ErrorSlot {
    pub root: gtk::Box,
}

impl ErrorSlot {
    pub fn new() -> Self {
        let root = util::vbox(6);
        root.set_margin_start(12);
        root.set_margin_end(12);
        root.set_margin_bottom(8);
        root.set_visible(false);
        ErrorSlot { root }
    }

    pub fn set(&self, err: Option<&str>, retry: Option<Rc<dyn Fn()>>) {
        util::clear_box(&self.root);
        let Some(e) = err.filter(|e| !e.is_empty()) else {
            self.root.set_visible(false);
            return;
        };
        self.root.append(&util::message_box("error", e));
        if let Some(f) = retry {
            let b = util::button(Some("refresh"), &tr("common.retry"));
            b.set_halign(gtk::Align::Start);
            b.connect_clicked(move |_| f());
            self.root.append(&b);
        }
        self.root.set_visible(true);
    }
}

impl Default for ErrorSlot {
    fn default() -> Self {
        Self::new()
    }
}

/// 加载中（第一次取数前）的占位。
pub fn loading_state() -> gtk::Box {
    let bx = util::vbox(10);
    bx.set_valign(gtk::Align::Center);
    bx.set_halign(gtk::Align::Center);
    bx.set_vexpand(true);
    bx.append(&util::spinner());
    bx.append(&util::muted_line(&tr("common.loading")));
    bx
}

// ---------- 变量 / 编译选项 ----------

/// 全局变量（MySQL SHOW GLOBAL VARIABLES）/ 编译选项（SQLite PRAGMA compile_options）：可搜索的键值表，手动刷新。
pub struct VarsPane {
    root: gtk::Box,
    ctx: Rc<PaneCtx>,
    kv: Rc<KvTable>,
    stack: gtk::Stack,
    err: ErrorSlot,
    updated: Updated,
    poll: Poll,
}

impl VarsPane {
    pub fn new(ctx: Rc<PaneCtx>, placeholder: &str) -> Rc<Self> {
        let root = util::vbox(0);
        let kv = KvTable::new(placeholder);
        let updated = Updated::new(&kv.tools);
        kv.root.set_margin_top(8);
        body_margins(&kv.root);
        let err = ErrorSlot::new();
        err.root.set_margin_top(8);
        let stack = gtk::Stack::new();
        stack.add_named(&loading_state(), Some("loading"));
        stack.add_named(&kv.root, Some("data"));
        stack.add_named(&util::vbox(0), Some("none"));
        stack.set_vexpand(true);
        root.append(&err.root);
        root.append(&stack);
        let p = Rc::new(VarsPane { root, ctx, kv, stack, err, updated, poll: Poll::new(0) });
        let w = Rc::downgrade(&p);
        p.updated.button.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.load();
            }
        });
        watch_mapped(p.root.upcast_ref(), &p, |p| &p.poll, |p| p.load(), false);
        p
    }

    fn load(self: &Rc<Self>) {
        if self.poll.busy.get() {
            return;
        }
        self.poll.busy.set(true);
        self.updated.set_busy(true);
        self.kv.table.root.set_opacity(0.55);
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = fetch(&me.ctx.server, &me.ctx.conn.id, "variables", None).await;
            me.poll.busy.set(false);
            me.poll.loaded.set(true);
            me.updated.set_busy(false);
            me.kv.table.root.set_opacity(1.0);
            match r {
                Ok((data, at)) => {
                    me.err.set(None, None);
                    me.kv.set_data(data.as_object().unwrap_or(&serde_json::Map::new()));
                    me.updated.set_at(at);
                    me.stack.set_visible_child_name("data");
                }
                Err(e) => {
                    let w = Rc::downgrade(&me);
                    me.err.set(Some(&e.text()), Some(Rc::new(move || {
                        if let Some(p) = w.upgrade() {
                            p.load();
                        }
                    })));
                    if me.kv.total() == 0 {
                        me.stack.set_visible_child_name("none");
                    }
                }
            }
        });
    }
}

impl Pane for VarsPane {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn refresh(self: Rc<Self>) {
        self.load();
    }
    fn stop(&self) {
        self.poll.stop();
    }
    fn loaded(&self) -> bool {
        self.poll.loaded.get()
    }
}

// ---------- 表大小 ----------

/// 表大小排行：MySQL 来自 information_schema.TABLES（库、表、引擎、行数估计、数据、索引、碎片、合计）；
/// SQLite 来自 dbstat（表与索引分别统计，只有大小）。可筛选、按列排序、取前 50 / 200 / 1000。
pub struct SizesPane {
    root: gtk::Box,
    ctx: Rc<PaneCtx>,
    table: Rc<DataTable>,
    stack: gtk::Stack,
    err: ErrorSlot,
    updated: Updated,
    sum: gtk::Label,
    limit: Cell<u32>,
    query: Rc<RefCell<String>>,
    max_total: Rc<Cell<f64>>,
    poll: Poll,
}

impl SizesPane {
    pub fn new(ctx: Rc<PaneCtx>, sqlite: bool) -> Rc<Self> {
        let root = util::vbox(0);
        let bar = pane_bar();
        let search = search_entry(&tr("monitor.filterTables"), 28);
        bar.append(&search);
        let (limit_dd, limit_opts) = limit_dropdown(&bar, &[50, 200, 1000], 50);
        bar.append(&util::spacer());
        let updated = Updated::new(&bar);
        root.append(&bar);
        let err = ErrorSlot::new();
        root.append(&err.root);
        let sum = count_line();
        sum.set_margin_start(12);
        sum.set_margin_bottom(6);
        root.append(&sum);
        let max_total = Rc::new(Cell::new(1.0));
        let table = DataTable::new(Self::columns(sqlite, max_total.clone()));
        body_margins(&table.root);
        let stack = gtk::Stack::new();
        stack.add_named(&loading_state(), Some("loading"));
        stack.add_named(&table.root, Some("data"));
        stack.add_named(&util::vbox(0), Some("none"));
        stack.set_vexpand(true);
        root.append(&stack);
        let query = Rc::new(RefCell::new(String::new()));
        {
            let q = query.clone();
            table.set_match(Some(Rc::new(move |r: &Value| {
                let q = q.borrow();
                q.is_empty() || format!("{}.{}", format::text(r.get("db").unwrap_or(&Value::Null)), format::text(r.get("name").unwrap_or(&Value::Null))).to_lowercase().contains(q.as_str())
            })));
        }
        // 默认按合计降序
        table.sort_by(if sqlite { 1 } else { 7 }, true);
        let p = Rc::new(SizesPane { root, ctx, table, stack, err, updated, sum, limit: Cell::new(50), query, max_total, poll: Poll::new(0) });
        let w = Rc::downgrade(&p);
        search.connect_search_changed(move |e| {
            if let Some(p) = w.upgrade() {
                p.query.replace(e.text().trim().to_lowercase());
                p.table.refilter();
            }
        });
        let w = Rc::downgrade(&p);
        limit_dd.connect_selected_notify(move |dd| {
            if let Some(p) = w.upgrade() {
                p.limit.set(util::dropdown_value(dd, &limit_opts).parse().unwrap_or(50));
                p.load();
            }
        });
        let w = Rc::downgrade(&p);
        p.updated.button.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.load();
            }
        });
        watch_mapped(p.root.upcast_ref(), &p, |p| &p.poll, |p| p.load(), false);
        p
    }

    fn columns(sqlite: bool, max_total: Rc<Cell<f64>>) -> Vec<Column> {
        let bytes = |title: &str, key: &'static str| {
            Column::new(title, 10, move |r| format::format_bytes(field(r, key))).numeric().sort_num(move |r| field(r, key))
        };
        let meter = {
            let m = max_total.clone();
            Column::new("", 12, |_| String::new()).meter(move |r| (field(r, "total_bytes") / m.get().max(1.0)).max(0.005))
        };
        if sqlite {
            return vec![
                Column::key(&tr("monitor.object"), 0, "name").mono().expand().tip_text(),
                bytes(&tr("monitor.size"), "total_bytes").style(|_| "lemi-bold"),
                meter,
            ];
        }
        let frag = |r: &Value| {
            let total = field(r, "data_bytes") + field(r, "index_bytes") + field(r, "free_bytes");
            if total > 0.0 {
                field(r, "free_bytes") / total * 100.0
            } else {
                0.0
            }
        };
        vec![
            Column::key(&tr("monitor.db"), 14, "db").tip_text(),
            Column::key(&tr("monitor.table"), 0, "name").mono().expand().tip_text(),
            Column::key(&tr("monitor.engine"), 8, "engine").style(|_| "lemi-muted"),
            Column::new(&tr("monitor.rowsEst"), 10, |r| format::format_int(r.get("rows_est").unwrap_or(&Value::Null))).numeric().sort_num(|r| field(r, "rows_est")),
            bytes(&tr("monitor.data"), "data_bytes"),
            bytes(&tr("monitor.index"), "index_bytes"),
            bytes(&tr("monitor.free"), "free_bytes")
                .style(move |r| if frag(r) >= 20.0 && field(r, "free_bytes") > 64.0 * 1024.0 * 1024.0 { "lemi-warning" } else { "" })
                .tip(move |r| format!("{:.1}%", frag(r))),
            bytes(&tr("monitor.total"), "total_bytes").style(|_| "lemi-bold"),
            meter,
        ]
    }

    fn load(self: &Rc<Self>) {
        if self.poll.busy.get() {
            return;
        }
        self.poll.busy.set(true);
        self.updated.set_busy(true);
        self.table.root.set_opacity(0.55);
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = fetch(&me.ctx.server, &me.ctx.conn.id, "tables", Some(json!({"limit": me.limit.get().to_string()}))).await;
            me.poll.busy.set(false);
            me.poll.loaded.set(true);
            me.updated.set_busy(false);
            me.table.root.set_opacity(1.0);
            match r {
                Ok((data, at)) => {
                    me.err.set(None, None);
                    let rows: Vec<Value> = data.as_array().cloned().unwrap_or_default();
                    let total: f64 = rows.iter().map(|r| field(r, "total_bytes")).sum();
                    me.max_total.set(rows.iter().map(|r| field(r, "total_bytes")).fold(1.0, f64::max));
                    me.sum.set_text(&trf!("monitor.sizeSum", n = rows.len(), size = format::format_bytes(total)));
                    me.table.set_empty_text(&if rows.is_empty() { tr("monitor.noTables") } else { tr("monitor.noMatch") });
                    me.table.set_rows(rows);
                    me.updated.set_at(at);
                    me.stack.set_visible_child_name("data");
                }
                Err(e) => {
                    let w = Rc::downgrade(&me);
                    me.err.set(Some(&e.text()), Some(Rc::new(move || {
                        if let Some(p) = w.upgrade() {
                            p.load();
                        }
                    })));
                    if me.table.total() == 0 {
                        me.stack.set_visible_child_name("none");
                    }
                }
            }
        });
    }
}

impl Pane for SizesPane {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn refresh(self: Rc<Self>) {
        self.load();
    }
    fn stop(&self) {
        self.poll.stop();
    }
    fn loaded(&self) -> bool {
        self.poll.loaded.get()
    }
}
