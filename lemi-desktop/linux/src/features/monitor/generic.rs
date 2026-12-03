//! 通用监控（MySQL / SQLite 以外的驱动，docs/drivers.md §12.9）：按 GET /monitor 返回的分区元数据渲染——
//! 表格（会话、大小排行、慢查询，可对行执行动作）、键值（设置、全部状态值）、指标曲线（按 refresh_sec 取样，
//! 计数器换算成每秒速率）。
//! 驱动在 `DriverUi.monitor_panels` 里登记了某个分区 ID 时，这个分区整个换成驱动的面板（例如 Redis 的大键分析、慢日志），
//! 通用的取数与定时刷新不再进行（面板自己负责）。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::cards::{add_card, card_grid, Fmt, MetricCard, Series};
use super::format::{self, group_charts, metric_point, MetricDef, Point, RawSample};
use super::panes::{body_margins, fetch, interval_dropdown, loading_state, pane_bar, search_entry, watch_mapped, ErrorSlot, Pane, PaneCtx, Poll, Updated};
use super::table::{count_line, row_count, text_popover, Column, DataTable, KvTable, MenuItem};
use crate::core::api;
use crate::core::tr;
use crate::features::drivers::{self, MonitorPanelCtx};
use crate::trf;
use crate::widgets::{dialogs, util};

/// 对一行的动作。
#[derive(Clone, Debug)]
pub struct Action {
    pub id: String,
    pub label: String,
    pub danger: bool,
}

/// 监控分区的元数据（MonitorSection）。
#[derive(Clone, Debug)]
pub struct Section {
    pub id: String,
    pub label: String,
    pub kind: String,
    pub refresh_sec: u32,
    pub row_key: String,
    pub actions: Vec<Action>,
    pub metrics: Vec<MetricDef>,
    pub help: String,
    /// GET /monitor 返回的原样元数据（交给驱动面板）
    pub raw: Value,
}

impl Section {
    pub fn parse(v: &Value) -> Self {
        let help = format::loc(api::s(v, "help"), api::s(v, "help_en"));
        Section {
            id: api::s(v, "id").to_string(),
            label: format::loc_of(v),
            kind: api::s(v, "kind").to_string(),
            refresh_sec: api::i(v, "refresh_sec").max(0) as u32,
            row_key: api::s(v, "row_key").to_string(),
            actions: api::arr(v, "actions").iter().map(|a| Action { id: api::s(a, "id").to_string(), label: format::loc_of(a), danger: api::b(a, "danger") }).collect(),
            metrics: api::arr(v, "metrics").iter().map(MetricDef::parse).collect(),
            help,
            raw: v.clone(),
        }
    }
}

/// 驱动登记了这个分区的专用面板（DriverUi.monitor_panels）时，把分区的内容换成驱动面板，并停掉通用的取数；
/// 返回 true 表示换过了。
fn attach_driver_panel(root: &gtk::Box, ctx: &PaneCtx, sec: &Section, poll: &Poll) -> bool {
    let Some(f) = drivers::get(&ctx.conn.driver).and_then(|d| d.monitor_panels.get(&sec.id).cloned()) else { return false };
    let mctx = std::rc::Rc::new(MonitorPanelCtx { server: ctx.server.clone(), conn: ctx.conn.clone(), section: sec.raw.clone(), can_manage: ctx.can_manage(), prod: ctx.conn.is_prod() });
    let w = f(mctx);
    util::clear_box(root);
    w.set_vexpand(true);
    w.set_hexpand(true);
    root.append(&w);
    poll.loaded.set(true);
    poll.stopped.set(true);
    true
}

// ---------- 表格分区 ----------

pub struct GenericTablePane {
    root: gtk::Box,
    ctx: Rc<PaneCtx>,
    sec: Section,
    table: Rc<DataTable>,
    stack: gtk::Stack,
    err: ErrorSlot,
    updated: Updated,
    count: gtk::Label,
    query: Rc<RefCell<String>>,
    col_keys: Rc<RefCell<Vec<String>>>,
    sig: RefCell<String>,
    poll: Poll,
}

/// 文字的显示宽度（按字符计，中日韩文字算两个）。
fn text_width(s: &str) -> i32 {
    s.chars().map(|c| if c.is_ascii() { 1 } else { 2 }).sum()
}

/// 按表头与前 200 行的内容估算列宽（字符数），长文字列另有下限并占满剩余宽度。
fn column_chars(kind: &str, title: &str, key: &str, rows: &[Value]) -> i32 {
    let data = rows.iter().take(200).map(|r| text_width(&format::format_cell(kind, r.get(key).unwrap_or(&Value::Null)))).max().unwrap_or(0);
    let want = data.max(text_width(title) + 2) + 1;
    match kind {
        "text" => want.clamp(30, 60),
        "int" | "bytes" | "ms" => want.clamp(6, 14),
        "datetime" => want.clamp(10, 24),
        _ => want.clamp(5, 18),
    }
}

fn columns_for(cols: &[Value], rows: &[Value]) -> Vec<Column> {
    cols.iter()
        .map(|c| {
            let key = api::s(c, "key").to_string();
            let kind = api::s(c, "kind").to_string();
            let title = format::loc_of(c);
            let numeric = format::numeric_kind(&kind);
            let chars = column_chars(&kind, &title, &key, rows);
            let (k1, k2, k3, kd) = (key.clone(), key.clone(), key.clone(), kind.clone());
            let mut col = Column::new(&title, chars, move |r| format::format_cell(&kd, r.get(&k1).unwrap_or(&Value::Null)).split_whitespace().collect::<Vec<_>>().join(" "));
            if numeric {
                col = col.numeric().sort_num(move |r| r.get(&k2).map(format::num).unwrap_or(0.0));
            } else {
                col = col.sort_text(move |r| r.get(&k2).map(format::text).unwrap_or_default());
            }
            if kind == "text" {
                let kt = k3.clone();
                col = col.mono().expand().tip(|_| tr("monitor.expand")).click(move |w, at, r| {
                    let t = r.get(&kt).map(format::text).unwrap_or_default();
                    if !t.is_empty() {
                        text_popover(w, Some(at), &t);
                    }
                });
            } else {
                let kd = kind.clone();
                col = col.tip(move |r| {
                    let t = format::format_cell(&kd, r.get(&k3).unwrap_or(&Value::Null));
                    if t.chars().count() > 16 {
                        t
                    } else {
                        String::new()
                    }
                });
            }
            col
        })
        .collect()
}

impl GenericTablePane {
    pub fn new(ctx: Rc<PaneCtx>, sec: Section) -> Rc<Self> {
        let root = util::vbox(0);
        let bar = pane_bar();
        let search = search_entry(&tr("common.search"), 28);
        bar.append(&search);
        bar.append(&util::spacer());
        let (iv, iv_opts) = interval_dropdown(&bar, sec.refresh_sec, sec.refresh_sec);
        let updated = Updated::new(&bar);
        root.append(&bar);
        let err = ErrorSlot::new();
        root.append(&err.root);
        let count = count_line();
        count.set_margin_start(12);
        count.set_margin_bottom(6);
        root.append(&count);
        let table = DataTable::new(Vec::new());
        body_margins(&table.root);
        let stack = gtk::Stack::new();
        stack.add_named(&loading_state(), Some("loading"));
        stack.add_named(&table.root, Some("data"));
        stack.add_named(&util::vbox(0), Some("none"));
        stack.set_vexpand(true);
        root.append(&stack);
        let query = Rc::new(RefCell::new(String::new()));
        let col_keys: Rc<RefCell<Vec<String>>> = Rc::new(RefCell::new(Vec::new()));
        {
            let (q, keys) = (query.clone(), col_keys.clone());
            table.set_match(Some(Rc::new(move |r: &Value| {
                let q = q.borrow();
                q.is_empty() || keys.borrow().iter().any(|k| r.get(k).map(format::text).unwrap_or_default().to_lowercase().contains(q.as_str()))
            })));
        }
        let interval = sec.refresh_sec;
        let p = Rc::new(GenericTablePane { root, ctx, sec, table, stack, err, updated, count, query, col_keys, sig: RefCell::new(String::new()), poll: Poll::new(interval) });
        if p.ctx.can_manage() && !p.sec.actions.is_empty() {
            let w = Rc::downgrade(&p);
            p.table.set_menu(Some(Rc::new(move |r: &Value| {
                let Some(p) = w.upgrade() else { return Vec::new() };
                p.sec
                    .actions
                    .iter()
                    .map(|a| {
                        let (w, a2, r2) = (Rc::downgrade(&p), a.clone(), r.clone());
                        let item = MenuItem::new(&a.label, move || {
                            if let Some(p) = w.upgrade() {
                                p.act(r2.clone(), a2.clone());
                            }
                        });
                        if a.danger {
                            item.danger()
                        } else {
                            item
                        }
                    })
                    .collect()
            })));
        }
        let w = Rc::downgrade(&p);
        search.connect_search_changed(move |e| {
            if let Some(p) = w.upgrade() {
                p.query.replace(e.text().trim().to_lowercase());
                p.table.refilter();
                p.update_count();
            }
        });
        let w = Rc::downgrade(&p);
        iv.connect_selected_notify(move |dd| {
            if let Some(p) = w.upgrade() {
                p.poll.interval.set(util::dropdown_value(dd, &iv_opts).parse().unwrap_or(0));
                p.poll.after(p.root.upcast_ref(), &p, |p| &p.poll, |p| p.load());
            }
        });
        let w = Rc::downgrade(&p);
        p.updated.button.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.load();
            }
        });
        if attach_driver_panel(&p.root, &p.ctx, &p.sec, &p.poll) {
            return p;
        }
        watch_mapped(p.root.upcast_ref(), &p, |p| &p.poll, |p| p.load(), true);
        p
    }

    fn row_id(&self, r: &Value) -> String {
        r.get(&self.sec.row_key).map(format::text).unwrap_or_default()
    }

    fn act(self: &Rc<Self>, r: Value, a: Action) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let id = me.row_id(&r);
            let mut lines = vec![trf!("monitor.actionHint", action = a.label, id = id)];
            if me.ctx.conn.is_prod() {
                lines.push(trf!("monitor.prodWarn", name = me.ctx.conn.name));
            }
            let parent = util::root_window(&me.root);
            if !dialogs::confirm(parent.as_ref(), &trf!("monitor.actionTitle", action = a.label, id = id), &lines.join("\n\n"), &a.label, a.danger).await {
                return;
            }
            let path = format!("/connections/{}/monitor/action", api::enc(&me.ctx.conn.id));
            match api::post(&me.ctx.server, &path, json!({"section": me.sec.id, "action": a.id, "id": id})).await {
                Ok(_) => {
                    util::toast_ok(&trf!("monitor.actionDone", action = a.label, id = id));
                    me.load();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn update_count(&self) {
        let total = self.table.total();
        self.count.set_text(&if total == 0 { String::new() } else { row_count(self.table.visible_count(), total) });
    }

    fn load(self: &Rc<Self>) {
        self.poll.cancel();
        if self.poll.busy.get() || self.poll.stopped.get() {
            return;
        }
        self.poll.busy.set(true);
        self.updated.set_busy(true);
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = fetch(&me.ctx.server, &me.ctx.conn.id, &me.sec.id, None).await;
            me.poll.busy.set(false);
            me.poll.loaded.set(true);
            me.updated.set_busy(false);
            if me.poll.stopped.get() {
                return;
            }
            match r {
                Ok((data, at)) => {
                    me.err.set(None, None);
                    let cols = api::arr(&data, "columns").to_vec();
                    // 列变了才重建（自动刷新时保留列宽与排序）
                    let sig = serde_json::to_string(&cols).unwrap_or_default();
                    if *me.sig.borrow() != sig {
                        me.table.set_columns(columns_for(&cols, api::arr(&data, "rows")));
                        me.col_keys.replace(cols.iter().map(|c| api::s(c, "key").to_string()).collect());
                        me.sig.replace(sig);
                    }
                    let rows = api::arr(&data, "rows").to_vec();
                    me.table.set_empty_text(&if rows.is_empty() { tr("common.empty") } else { tr("monitor.noMatch") });
                    me.table.set_rows(rows);
                    me.updated.set_at(at);
                    me.update_count();
                }
                Err(e) => me.err.set(Some(&e.text()), None),
            }
            me.stack.set_visible_child_name(if me.table.total() == 0 && me.err.root.is_visible() { "none" } else { "data" });
            me.poll.after(me.root.upcast_ref(), &me, |p| &p.poll, |p| p.load());
        });
    }
}

impl Pane for GenericTablePane {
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

// ---------- 键值分区 ----------

pub struct GenericKvPane {
    root: gtk::Box,
    ctx: Rc<PaneCtx>,
    sec: Section,
    kv: Rc<KvTable>,
    stack: gtk::Stack,
    err: ErrorSlot,
    updated: Updated,
    poll: Poll,
}

impl GenericKvPane {
    pub fn new(ctx: Rc<PaneCtx>, sec: Section) -> Rc<Self> {
        let root = util::vbox(0);
        let kv = KvTable::new("");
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
        let p = Rc::new(GenericKvPane { root, ctx, sec, kv, stack, err, updated, poll: Poll::new(0) });
        let w = Rc::downgrade(&p);
        p.updated.button.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.load();
            }
        });
        if attach_driver_panel(&p.root, &p.ctx, &p.sec, &p.poll) {
            return p;
        }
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
            let r = fetch(&me.ctx.server, &me.ctx.conn.id, &me.sec.id, None).await;
            me.poll.busy.set(false);
            me.poll.loaded.set(true);
            me.updated.set_busy(false);
            me.kv.table.root.set_opacity(1.0);
            match r {
                Ok((data, at)) => {
                    me.err.set(None, None);
                    me.kv.set_data(data.get("values").and_then(Value::as_object).unwrap_or(&Map::new()));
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

impl Pane for GenericKvPane {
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

// ---------- 指标分区 ----------

const KEEP: usize = 60;

pub struct GenericMetricsPane {
    root: gtk::Box,
    ctx: Rc<PaneCtx>,
    sec: Section,
    stack: gtk::Stack,
    err: ErrorSlot,
    updated: gtk::Label,
    groups: Vec<Vec<usize>>,
    cards: Vec<Rc<MetricCard>>,
    all: Rc<KvTable>,
    points: RefCell<Vec<Point>>,
    prev: RefCell<Option<RawSample>>,
    poll: Poll,
}

impl GenericMetricsPane {
    pub fn new(ctx: Rc<PaneCtx>, sec: Section) -> Rc<Self> {
        let root = util::vbox(0);
        let bar = pane_bar();
        bar.append(&util::spacer());
        let updated = util::muted_line("");
        updated.add_css_class("lemi-small");
        updated.add_css_class("numeric");
        bar.append(&updated);
        root.append(&bar);
        let err = ErrorSlot::new();
        root.append(&err.root);
        let content = util::vbox(0);
        body_margins(&content);
        let groups = group_charts(&sec.metrics);
        let grid = card_grid();
        let mut cards = Vec::new();
        for g in &groups {
            let names: Vec<String> = g.iter().map(|i| sec.metrics[*i].label.clone()).collect();
            let c = MetricCard::new(&names.join(" / "), "", &names);
            add_card(&grid, &c.root);
            cards.push(c);
        }
        if !groups.is_empty() {
            content.append(&grid);
        }
        let all = KvTable::new("");
        all.table.set_height(360);
        all.root.set_margin_top(8);
        let exp = gtk::Expander::new(Some(&tr("monitor.allValues")));
        exp.set_margin_top(14);
        exp.set_child(Some(&all.root));
        content.append(&exp);
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_child(Some(&content));
        sw.set_vexpand(true);
        let stack = gtk::Stack::new();
        stack.add_named(&loading_state(), Some("loading"));
        stack.add_named(&sw, Some("data"));
        stack.add_named(&util::vbox(0), Some("none"));
        stack.set_vexpand(true);
        root.append(&stack);
        let interval = sec.refresh_sec.max(1);
        let interval = if sec.refresh_sec == 0 { 5 } else { interval };
        let p = Rc::new(GenericMetricsPane { root, ctx, sec, stack, err, updated, groups, cards, all, points: RefCell::new(Vec::new()), prev: RefCell::new(None), poll: Poll::new(interval) });
        if attach_driver_panel(&p.root, &p.ctx, &p.sec, &p.poll) {
            return p;
        }
        watch_mapped(p.root.upcast_ref(), &p, |p| &p.poll, |p| p.load(), true);
        p
    }

    fn ingest(&self, s: RawSample) {
        let defs = &self.sec.metrics;
        let mut list = self.points.borrow_mut();
        let prev = self.prev.borrow().clone();
        // 暂停后再取数：中间插一个空点，曲线断开而不是连成斜线
        if let Some(p) = &prev {
            if s.at - p.at > (self.poll.interval.get() as i64) * 1000 * 3 {
                list.push(Point { at: p.at + 1, values: vec![None; defs.len()] });
            }
        }
        list.push(metric_point(prev.as_ref(), &s, defs));
        let n = list.len();
        if n > KEEP {
            list.drain(0..n - KEEP);
        }
        drop(list);
        self.prev.replace(Some(s));
    }

    fn render(&self) {
        let points = self.points.borrow();
        let defs = &self.sec.metrics;
        let last = |i: usize| points.iter().rev().find_map(|p| p.values.get(i).copied().flatten());
        for (g, card) in self.groups.iter().zip(&self.cards) {
            let series: Vec<Series> = g
                .iter()
                .map(|i| Series { name: defs[*i].label.clone(), data: points.iter().map(|p| (p.at, p.values.get(*i).copied().flatten())).collect() })
                .collect();
            card.set_values(&g.iter().map(|i| defs[*i].format(last(*i))).collect::<Vec<_>>());
            // 同一张图里的曲线按第一条的单位格式化（同 chart 名的指标单位相同）
            let first = &defs[g[0]];
            let max = if first.unit == "percent" { Some(100.0) } else { None };
            card.set_series(series, Fmt::from_unit(&first.unit, first.rate), max);
        }
    }

    fn load(self: &Rc<Self>) {
        self.poll.cancel();
        if self.poll.busy.get() || self.poll.stopped.get() {
            return;
        }
        self.poll.busy.set(true);
        self.updated.set_opacity(0.6);
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = fetch(&me.ctx.server, &me.ctx.conn.id, &me.sec.id, None).await;
            me.poll.busy.set(false);
            me.poll.loaded.set(true);
            me.updated.set_opacity(1.0);
            if me.poll.stopped.get() {
                return;
            }
            match r {
                Ok((data, at)) => {
                    me.err.set(None, None);
                    let values = data.get("values").and_then(Value::as_object).cloned().unwrap_or_default();
                    me.all.set_data(&values);
                    me.ingest(RawSample { at, values });
                    me.render();
                    me.updated.set_text(&format!("{} · {}", trf!("monitor.updated", time = format::format_clock(at, true)), trf!("monitor.everyN", n = me.poll.interval.get())));
                    me.stack.set_visible_child_name("data");
                }
                Err(e) => {
                    me.err.set(Some(&e.text()), None);
                    if me.points.borrow().is_empty() {
                        me.stack.set_visible_child_name("none");
                    }
                }
            }
            me.poll.after(me.root.upcast_ref(), &me, |p| &p.poll, |p| p.load());
        });
    }

    /// 自测：已经取到的样本数。
    pub fn sample_count(&self) -> usize {
        self.points.borrow().len()
    }
}

impl Pane for GenericMetricsPane {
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
    fn samples(&self) -> usize {
        self.sample_count()
    }
    fn hover_chart(&self, card: usize) -> bool {
        self.cards.get(card).map(|c| c.hover_recent()).unwrap_or(false)
    }
}
