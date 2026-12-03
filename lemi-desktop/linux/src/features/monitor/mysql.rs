//! MySQL 专门分区：进程列表（自动刷新、隐藏 Sleep、筛选、杀查询 / 杀连接）、全局状态（每 5 秒取样画曲线，
//! 关键状态值与全部状态值）、慢查询（performance_schema 语句摘要，复制或在控制台打开）。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::chart::{slot_color, Fmt, MetricChart, Series};
use super::format::{self, field, num};
use super::panes::{body_margins, fetch, interval_dropdown, limit_dropdown, loading_state, pane_bar, search_entry, watch_mapped, ErrorSlot, Pane, PaneCtx, Poll, Updated};
use super::table::{count_line, text_popover, Column, DataTable, KvTable, MenuItem};
use crate::core::api;
use crate::core::tr;
use crate::trf;
use crate::widgets::{dialogs, util};

fn s(r: &Value, k: &str) -> String {
    r.get(k).map(format::text).unwrap_or_default()
}

// ---------- 进程 ----------

pub struct ProcessesPane {
    root: gtk::Box,
    ctx: Rc<PaneCtx>,
    table: Rc<DataTable>,
    stack: gtk::Stack,
    err: ErrorSlot,
    updated: Updated,
    count: gtk::Label,
    query: Rc<RefCell<String>>,
    hide_sleep: Rc<Cell<bool>>,
    poll: Poll,
}

/// 空闲连接与后台线程（事件调度器、复制线程）的「耗时」只是存活时长，不算慢。
fn time_class(r: &Value) -> &'static str {
    let cmd = s(r, "command").to_lowercase();
    if cmd == "sleep" || cmd == "daemon" || cmd.starts_with("binlog dump") || cmd == "connect" {
        return "";
    }
    let t = field(r, "time");
    if t >= 30.0 {
        "lemi-danger lemi-bold"
    } else if t >= 5.0 {
        "lemi-warning lemi-bold"
    } else {
        ""
    }
}

impl ProcessesPane {
    pub fn new(ctx: Rc<PaneCtx>) -> Rc<Self> {
        let root = util::vbox(0);
        let bar = pane_bar();
        let search = search_entry(&tr("monitor.filterProc"), 30);
        bar.append(&search);
        let sw = gtk::Switch::new();
        sw.set_active(true);
        sw.set_valign(gtk::Align::Center);
        bar.append(&sw);
        bar.append(&util::label(&tr("monitor.hideSleep")));
        bar.append(&util::spacer());
        let (iv, iv_opts) = interval_dropdown(&bar, 5, 5);
        let updated = Updated::new(&bar);
        root.append(&bar);
        let err = ErrorSlot::new();
        root.append(&err.root);
        let count = count_line();
        count.set_margin_start(12);
        count.set_margin_bottom(6);
        root.append(&count);
        let cols = vec![
            Column::new("ID", 7, |r| s(r, "id")).mono().sort_num(|r| field(r, "id")),
            Column::key(&tr("monitor.user"), 14, "user").tip_text(),
            Column::key(&tr("monitor.host"), 18, "host").mono().tip_text(),
            Column::key(&tr("monitor.db"), 10, "db").tip_text(),
            Column::key(&tr("monitor.command"), 9, "command"),
            Column::new(&tr("monitor.timeSec"), 9, |r| format::format_int(r.get("time").unwrap_or(&Value::Null))).numeric().style(time_class).sort_num(|r| field(r, "time")),
            Column::key(&tr("monitor.state"), 14, "state").tip_text(),
            Column::new(&tr("monitor.statement"), 0, |r| {
                let t = s(r, "info");
                if t.is_empty() {
                    "—".into()
                } else {
                    t.split_whitespace().collect::<Vec<_>>().join(" ")
                }
            })
            .mono()
            .expand()
            .tip(|r| if s(r, "info").is_empty() { String::new() } else { tr("monitor.expand") })
            .click(|w, at, r| {
                let t = s(r, "info");
                if !t.is_empty() {
                    text_popover(w, Some(at), &t);
                }
            }),
        ];
        let table = DataTable::new(cols);
        body_margins(&table.root);
        table.sort_by(5, true);
        let stack = gtk::Stack::new();
        stack.add_named(&loading_state(), Some("loading"));
        stack.add_named(&table.root, Some("data"));
        stack.add_named(&util::vbox(0), Some("none"));
        stack.set_vexpand(true);
        root.append(&stack);
        let query = Rc::new(RefCell::new(String::new()));
        let hide_sleep = Rc::new(Cell::new(true));
        {
            let (q, hs) = (query.clone(), hide_sleep.clone());
            table.set_match(Some(Rc::new(move |r: &Value| {
                if hs.get() && s(r, "command").eq_ignore_ascii_case("sleep") {
                    return false;
                }
                let q = q.borrow();
                q.is_empty() || ["id", "user", "host", "db", "command", "state", "info"].iter().any(|k| s(r, k).to_lowercase().contains(q.as_str()))
            })));
        }
        let p = Rc::new(ProcessesPane { root, ctx, table, stack, err, updated, count, query, hide_sleep, poll: Poll::new(5) });
        p.install_menu();
        let w = Rc::downgrade(&p);
        search.connect_search_changed(move |e| {
            if let Some(p) = w.upgrade() {
                p.query.replace(e.text().trim().to_lowercase());
                p.table.refilter();
                p.update_count();
            }
        });
        let w = Rc::downgrade(&p);
        sw.connect_active_notify(move |sw| {
            if let Some(p) = w.upgrade() {
                p.hide_sleep.set(sw.is_active());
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
        watch_mapped(p.root.upcast_ref(), &p, |p| &p.poll, |p| p.load(), true);
        p
    }

    fn install_menu(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        self.table.set_menu(Some(Rc::new(move |r: &Value| {
            let Some(p) = w.upgrade() else { return Vec::new() };
            let info = s(r, "info");
            let mut items = Vec::new();
            if !info.is_empty() {
                let t = info.clone();
                items.push(MenuItem::new(&tr("monitor.copySql"), move || {
                    util::copy_text(&t);
                    util::toast_info(&tr("common.copied"));
                }));
            }
            if p.ctx.can_manage() {
                let (w1, w2) = (Rc::downgrade(&p), Rc::downgrade(&p));
                let (r1, r2) = (r.clone(), r.clone());
                items.push(
                    MenuItem::new(&tr("monitor.killQuery"), move || {
                        if let Some(p) = w1.upgrade() {
                            p.kill(r1.clone(), true);
                        }
                    })
                    .danger()
                    .enabled(!info.is_empty()),
                );
                items.push(
                    MenuItem::new(&tr("monitor.killConn"), move || {
                        if let Some(p) = w2.upgrade() {
                            p.kill(r2.clone(), false);
                        }
                    })
                    .danger(),
                );
            }
            items
        })));
    }

    fn kill(self: &Rc<Self>, r: Value, query_only: bool) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let id = s(&r, "id");
            let who = format!("{}@{}", if s(&r, "user").is_empty() { "?".into() } else { s(&r, "user") }, if s(&r, "host").is_empty() { "?".into() } else { s(&r, "host") });
            let stmt: String = s(&r, "info").chars().take(200).collect();
            let mut lines = vec![if query_only { trf!("monitor.killQueryHint", who = who) } else { trf!("monitor.killConnHint", who = who) }];
            if !stmt.is_empty() {
                lines.push(stmt);
            }
            if me.ctx.conn.is_prod() {
                lines.push(trf!("monitor.prodWarn", name = me.ctx.conn.name));
            }
            let title = if query_only { trf!("monitor.killQueryTitle", id = id) } else { trf!("monitor.killConnTitle", id = id) };
            let ok_text = tr(if query_only { "monitor.killQuery" } else { "monitor.killConn" });
            let parent = util::root_window(&me.root);
            if !dialogs::confirm(parent.as_ref(), &title, &lines.join("\n\n"), &ok_text, true).await {
                return;
            }
            let path = format!("/connections/{}/monitor/kill", api::enc(&me.ctx.conn.id));
            match api::post(&me.ctx.server, &path, json!({"id": id, "query_only": query_only})).await {
                Ok(_) => {
                    util::toast_ok(&trf!("monitor.killed", id = id));
                    me.load();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn update_count(&self) {
        let total = self.table.total();
        self.count.set_text(&if total == 0 { String::new() } else { trf!("monitor.procCount", n = self.table.visible_count(), total = total) });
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
            let r = fetch(&me.ctx.server, &me.ctx.conn.id, "processes", None).await;
            me.poll.busy.set(false);
            me.poll.loaded.set(true);
            me.updated.set_busy(false);
            if me.poll.stopped.get() {
                return;
            }
            match r {
                Ok((data, at)) => {
                    me.err.set(None, None);
                    let rows = data.as_array().cloned().unwrap_or_default();
                    me.table.set_empty_text(&if rows.is_empty() { tr("monitor.noProcesses") } else { tr("monitor.noMatch") });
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

impl Pane for ProcessesPane {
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

// ---------- 状态与曲线（MySQL 与通用指标分区共用的卡片） ----------

/// 一张曲线卡片：标题（可带说明气泡）、单值大字或两条曲线的图例、曲线。
pub struct MetricCard {
    pub root: gtk::Box,
    big: gtk::Label,
    legend_values: Vec<gtk::Label>,
    pub chart: Rc<MetricChart>,
}

impl MetricCard {
    pub fn new(title: &str, tip: &str, names: &[String]) -> Self {
        let root = util::vbox(2);
        root.add_css_class("lemi-card");
        root.set_size_request(280, -1);
        let head = util::hbox(2);
        let t = util::label(title);
        t.add_css_class("lemi-muted");
        t.add_css_class("lemi-small");
        util::ellipsize(&t);
        head.append(&t);
        if !tip.is_empty() {
            head.append(&util::info_tip(tip));
        }
        root.append(&head);
        let big = util::label("—");
        big.add_css_class("lemi-metric-big");
        big.add_css_class("numeric");
        let legend = util::hbox(16);
        let mut legend_values = Vec::new();
        if names.len() > 1 {
            for (i, n) in names.iter().enumerate() {
                let item = util::hbox(6);
                let key = gtk::DrawingArea::new();
                key.set_content_width(12);
                key.set_content_height(2);
                key.set_valign(gtk::Align::Center);
                let slot = if i == 0 { 1 } else { 2 };
                key.set_draw_func(move |_, cr, w, h| {
                    let c = slot_color(slot);
                    cr.set_source_rgba(c.red() as f64, c.green() as f64, c.blue() as f64, c.alpha() as f64);
                    cr.rectangle(0.0, 0.0, w as f64, h as f64);
                    let _ = cr.fill();
                });
                super::table::redraw_on_theme(&key);
                item.append(&key);
                let v = util::label("—");
                v.add_css_class("lemi-metric-mid");
                v.add_css_class("numeric");
                item.append(&v);
                let nl = util::label(n);
                nl.add_css_class("lemi-muted");
                nl.add_css_class("lemi-small");
                item.append(&nl);
                legend.append(&item);
                legend_values.push(v);
            }
            root.append(&legend);
        } else {
            root.append(&big);
        }
        let chart = MetricChart::new(120);
        chart.area.set_margin_top(6);
        root.append(&chart.area);
        MetricCard { root, big, legend_values, chart }
    }

    pub fn set_values(&self, values: &[String]) {
        if self.legend_values.is_empty() {
            self.big.set_text(values.first().map(String::as_str).unwrap_or("—"));
        } else {
            for (l, v) in self.legend_values.iter().zip(values) {
                l.set_text(v);
            }
        }
    }
}

/// 卡片网格（自动换行，每张至少 280 宽）。
pub fn card_grid() -> gtk::FlowBox {
    let fb = gtk::FlowBox::new();
    fb.set_selection_mode(gtk::SelectionMode::None);
    fb.set_homogeneous(true);
    fb.set_min_children_per_line(1);
    fb.set_max_children_per_line(4);
    fb.set_column_spacing(12);
    fb.set_row_spacing(12);
    fb.set_valign(gtk::Align::Start);
    fb.add_css_class("lemi-card-grid");
    fb
}

pub fn add_card(fb: &gtk::FlowBox, w: &impl IsA<gtk::Widget>) {
    let child = gtk::FlowBoxChild::new();
    child.set_child(Some(w));
    child.set_focusable(false);
    fb.insert(&child, -1);
}

const STATUS_INTERVAL: u32 = 5;
const KEEP: usize = 60;

#[derive(Clone, Copy, Default)]
struct Sample {
    at: i64,
    qps: Option<f64>,
    tps: Option<f64>,
    conn: Option<f64>,
    running: Option<f64>,
    hit: Option<f64>,
    rx: Option<f64>,
    tx: Option<f64>,
}

/// MySQL 全局状态：每 5 秒取一次 SHOW GLOBAL STATUS，按相邻两次的差值算每秒速率，保留最近 60 个点画曲线。
pub struct StatusPane {
    root: gtk::Box,
    ctx: Rc<PaneCtx>,
    stack: gtk::Stack,
    view_stack: gtk::Stack,
    err: ErrorSlot,
    updated: gtk::Label,
    cards: Vec<MetricCard>,
    keys: gtk::Grid,
    all: Rc<KvTable>,
    samples_table: Rc<DataTable>,
    samples: RefCell<Vec<Sample>>,
    prev: RefCell<Option<(i64, Map<String, Value>)>>,
    poll: Poll,
}

fn fmt_rate(v: f64) -> String {
    format::format_compact(v, 1)
}

fn fmt_axis(v: f64) -> String {
    if v.abs() < 10.0 && v.fract() != 0.0 {
        format::js((v * 1000.0).round() / 1000.0)
    } else {
        format::format_compact(v, 1)
    }
}

impl StatusPane {
    pub fn new(ctx: Rc<PaneCtx>) -> Rc<Self> {
        let root = util::vbox(0);
        let bar = pane_bar();
        let seg = util::Segmented::new(&[("chart", &tr("monitor.viewChart")), ("table", &tr("monitor.viewTable"))], "chart");
        bar.append(&seg.widget);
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
        // 图表视图：五张卡片
        let defs: [(&str, &str, Vec<String>); 5] = [
            ("monitor.qps", "monitor.qpsTip", vec!["QPS".into()]),
            ("monitor.tps", "monitor.tpsTip", vec!["TPS".into()]),
            ("monitor.connections", "", vec![tr("monitor.connected"), tr("monitor.running")]),
            ("monitor.hitRatio", "monitor.hitTip", vec![tr("monitor.hitRatio")]),
            ("monitor.network", "", vec![tr("monitor.received"), tr("monitor.sent")]),
        ];
        let grid = card_grid();
        let mut cards = Vec::new();
        for (title, tip, names) in defs.iter() {
            let c = MetricCard::new(&tr(title), &if tip.is_empty() { String::new() } else { tr(tip) }, names);
            add_card(&grid, &c.root);
            cards.push(c);
        }
        // 数据表视图：每次取样一行（新的在上）
        let opt = |k: fn(&Value) -> Option<f64>, f: fn(f64) -> String| move |r: &Value| k(r).map(f).unwrap_or_else(|| "—".into());
        let samples_table = DataTable::new(vec![
            Column::new(&tr("monitor.time"), 10, |r| format::format_clock(r.get("at").and_then(Value::as_i64).unwrap_or(0), true)).numeric(),
            Column::new("QPS", 10, opt(|r| r.get("qps").and_then(Value::as_f64), fmt_rate)).numeric(),
            Column::new("TPS", 10, opt(|r| r.get("tps").and_then(Value::as_f64), fmt_rate)).numeric(),
            Column::new(&tr("monitor.connected"), 10, opt(|r| r.get("conn").and_then(Value::as_f64), format::group_int)).numeric(),
            Column::new(&tr("monitor.running"), 10, opt(|r| r.get("running").and_then(Value::as_f64), format::group_int)).numeric(),
            Column::new(&tr("monitor.hitRatio"), 12, opt(|r| r.get("hit").and_then(Value::as_f64), format::format_pct)).numeric(),
            Column::new(&tr("monitor.received"), 12, opt(|r| r.get("rx").and_then(Value::as_f64), format::format_rate)).numeric(),
            Column::new(&tr("monitor.sent"), 12, opt(|r| r.get("tx").and_then(Value::as_f64), format::format_rate)).numeric().expand(),
        ]);
        samples_table.set_height(360);
        let view_stack = gtk::Stack::new();
        view_stack.set_vhomogeneous(false);
        view_stack.add_named(&grid, Some("chart"));
        view_stack.add_named(&samples_table.root, Some("table"));
        content.append(&view_stack);
        // 关键状态值
        let h = util::heading(&tr("monitor.keyStatus"));
        h.set_margin_top(18);
        h.set_margin_bottom(8);
        content.append(&h);
        let keys = gtk::Grid::new();
        keys.set_column_spacing(24);
        keys.set_row_spacing(0);
        keys.set_column_homogeneous(true);
        keys.add_css_class("lemi-card");
        content.append(&keys);
        // 全部状态值
        let all = KvTable::new(&tr("monitor.searchStatus"));
        all.table.set_height(360);
        let exp = gtk::Expander::new(Some(&tr("monitor.allStatus")));
        exp.set_margin_top(14);
        all.root.set_margin_top(8);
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
        let p = Rc::new(StatusPane {
            root,
            ctx,
            stack,
            view_stack,
            err,
            updated,
            cards,
            keys,
            all,
            samples_table,
            samples: RefCell::new(Vec::new()),
            prev: RefCell::new(None),
            poll: Poll::new(STATUS_INTERVAL),
        });
        let w = Rc::downgrade(&p);
        seg.connect_changed(move |v| {
            if let Some(p) = w.upgrade() {
                p.view_stack.set_visible_child_name(v);
            }
        });
        watch_mapped(p.root.upcast_ref(), &p, |p| &p.poll, |p| p.load(), true);
        p
    }

    fn ingest(&self, at: i64, s: &Map<String, Value>) {
        let g = |m: &Map<String, Value>, k: &str| m.get(k).map(num).unwrap_or(0.0);
        let mut next = Sample { at, conn: Some(g(s, "Threads_connected")), running: Some(g(s, "Threads_running")), ..Default::default() };
        let mut list = self.samples.borrow_mut();
        if let Some((pat, p)) = self.prev.borrow().as_ref() {
            // 服务器重启（Uptime 变小）时计数器归零，丢弃上一次的基准
            if at > *pat && g(s, "Uptime") >= g(p, "Uptime") {
                let dt = (at - pat) as f64 / 1000.0;
                let d = |k: &str| (g(s, k) - g(p, k)).max(0.0);
                next.qps = Some(d("Questions") / dt);
                next.tps = Some((d("Com_commit") + d("Com_rollback")) / dt);
                let req = d("Innodb_buffer_pool_read_requests");
                let rd = d("Innodb_buffer_pool_reads");
                let last = list.last().and_then(|x| x.hit);
                next.hit = if req > 0.0 { Some(((1.0 - rd / req) * 100.0).clamp(0.0, 100.0)) } else { last };
                next.rx = Some(d("Bytes_received") / dt);
                next.tx = Some(d("Bytes_sent") / dt);
                // 暂停后再取数：中间插一个空点，曲线断开而不是连成斜线
                if dt * 1000.0 > (STATUS_INTERVAL * 1000 * 3) as f64 {
                    list.push(Sample { at: pat + 1, ..Default::default() });
                }
            }
        }
        if next.hit.is_none() {
            let req = g(s, "Innodb_buffer_pool_read_requests");
            if req > 0.0 {
                next.hit = Some(((1.0 - g(s, "Innodb_buffer_pool_reads") / req) * 100.0).clamp(0.0, 100.0));
            }
        }
        list.push(next);
        let n = list.len();
        if n > KEEP {
            list.drain(0..n - KEEP);
        }
        drop(list);
        self.prev.replace(Some((at, s.clone())));
    }

    fn render(&self, latest: &Map<String, Value>) {
        let samples = self.samples.borrow();
        let series = |f: fn(&Sample) -> Option<f64>, name: &str, slot: u8| Series { name: name.to_string(), slot, data: samples.iter().map(|x| (x.at, f(x))).collect() };
        let last = |f: fn(&Sample) -> Option<f64>| samples.iter().rev().find_map(f);
        let show = |v: Option<f64>, f: fn(f64) -> String| v.map(f).unwrap_or_else(|| "—".into());
        let rate: Fmt = Rc::new(fmt_rate);
        let axis: Fmt = Rc::new(fmt_axis);
        let int_axis: Fmt = Rc::new(|v| format::format_compact(v, 0));
        // QPS
        self.cards[0].set_values(&[show(last(|x| x.qps), fmt_rate)]);
        self.cards[0].chart.set(vec![series(|x| x.qps, "QPS", 1)], rate.clone(), Some(axis.clone()), Some(0.0), None);
        // TPS
        self.cards[1].set_values(&[show(last(|x| x.tps), fmt_rate)]);
        self.cards[1].chart.set(vec![series(|x| x.tps, "TPS", 1)], rate.clone(), Some(axis), Some(0.0), None);
        // 连接
        self.cards[2].set_values(&[show(last(|x| x.conn), |v| format::format_compact(v, 0)), show(last(|x| x.running), |v| format::format_compact(v, 0))]);
        self.cards[2].chart.set(
            vec![series(|x| x.conn, &tr("monitor.connected"), 1), series(|x| x.running, &tr("monitor.running"), 2)],
            Rc::new(format::group_int),
            Some(int_axis),
            Some(0.0),
            None,
        );
        // 命中率
        self.cards[3].set_values(&[show(last(|x| x.hit), format::format_pct)]);
        self.cards[3].chart.set(
            vec![series(|x| x.hit, &tr("monitor.hitRatio"), 1)],
            Rc::new(format::format_pct),
            Some(Rc::new(|v| format!("{}%", format::fixed(v, if v.fract() != 0.0 { 1 } else { 0 })))),
            None,
            Some(100.0),
        );
        // 网络（刻度按 1024 取整；数据全为 0 时纵轴到 1 KB/s）
        self.cards[4].chart.set_bytes();
        self.cards[4].set_values(&[show(last(|x| x.rx), format::format_rate), show(last(|x| x.tx), format::format_rate)]);
        self.cards[4].chart.set(
            vec![series(|x| x.rx, &tr("monitor.received"), 1), series(|x| x.tx, &tr("monitor.sent"), 2)],
            Rc::new(format::format_rate),
            None,
            Some(0.0),
            None,
        );
        // 数据表
        let rows: Vec<Value> = samples
            .iter()
            .rev()
            .filter(|x| x.conn.is_some())
            .map(|x| json!({"at": x.at, "qps": x.qps, "tps": x.tps, "conn": x.conn, "running": x.running, "hit": x.hit, "rx": x.rx, "tx": x.tx}))
            .collect();
        self.samples_table.set_rows(rows);
        drop(samples);
        // 关键状态值
        while let Some(c) = self.keys.first_child() {
            self.keys.remove(&c);
        }
        let int = |k: &str| format::format_int(latest.get(k).unwrap_or(&Value::Null));
        let bytes = |k: &str| format::format_bytes(latest.get(k).map(num).unwrap_or(0.0));
        let mut rows: Vec<(String, String)> = vec![("Uptime".into(), latest.get("Uptime").map(|u| format::format_uptime(num(u))).unwrap_or_else(|| "—".into()))];
        for k in [
            "Threads_connected",
            "Threads_running",
            "Max_used_connections",
            "Connections",
            "Aborted_connects",
            "Aborted_clients",
            "Questions",
            "Slow_queries",
            "Com_select",
            "Com_insert",
            "Com_update",
            "Com_delete",
            "Innodb_row_lock_waits",
            "Created_tmp_disk_tables",
            "Select_full_join",
            "Open_tables",
            "Opened_tables",
            "Table_locks_waited",
        ] {
            if latest.contains_key(k) {
                rows.push((k.to_string(), int(k)));
            }
        }
        for k in ["Bytes_received", "Bytes_sent"] {
            if latest.contains_key(k) {
                rows.push((k.to_string(), bytes(k)));
            }
        }
        let ncol = 3;
        let per = rows.len().div_ceil(ncol);
        for (i, (k, v)) in rows.iter().enumerate() {
            let row = util::hbox(12);
            row.add_css_class("lemi-kv-row");
            let kl = util::label(k);
            kl.add_css_class("lemi-mono");
            kl.add_css_class("lemi-muted");
            util::ellipsize(&kl);
            kl.set_hexpand(true);
            let vl = util::label(v);
            vl.add_css_class("numeric");
            row.append(&kl);
            row.append(&vl);
            self.keys.attach(&row, (i / per) as i32, (i % per) as i32, 1, 1);
        }
        self.all.set_data(latest);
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
            let r = fetch(&me.ctx.server, &me.ctx.conn.id, "status", None).await;
            me.poll.busy.set(false);
            me.poll.loaded.set(true);
            me.updated.set_opacity(1.0);
            if me.poll.stopped.get() {
                return;
            }
            match r {
                Ok((data, at)) => {
                    me.err.set(None, None);
                    let m = data.as_object().cloned().unwrap_or_default();
                    me.ingest(at, &m);
                    me.render(&m);
                    me.updated.set_text(&format!("{} · {}", trf!("monitor.updated", time = format::format_clock(at, true)), tr("monitor.every5s")));
                    me.stack.set_visible_child_name("data");
                }
                Err(e) => {
                    me.err.set(Some(&e.text()), None);
                    if me.samples.borrow().is_empty() {
                        me.stack.set_visible_child_name("none");
                    }
                }
            }
            me.poll.after(me.root.upcast_ref(), &me, |p| &p.poll, |p| p.load());
        });
    }

    /// 自测：已经取到的样本数。
    pub fn sample_count(&self) -> usize {
        self.samples.borrow().len()
    }
}

impl Pane for StatusPane {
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
}

// ---------- 慢查询 ----------

/// 慢查询：performance_schema 按语句摘要汇总（按总耗时降序），语句可展开、复制或在控制台打开。
pub struct SlowPane {
    root: gtk::Box,
    ctx: Rc<PaneCtx>,
    table: Rc<DataTable>,
    stack: gtk::Stack,
    err: ErrorSlot,
    updated: Updated,
    limit: Cell<u32>,
    query: Rc<RefCell<String>>,
    poll: Poll,
}

/// performance_schema 返回 2026-11-26 10:20:30.123456，只保留到秒。
fn last_seen(v: &Value) -> String {
    let s = format::text(v);
    if s.is_empty() {
        return "—".into();
    }
    let s = s.replace('T', " ");
    match s.rfind('.') {
        Some(i) if s[i + 1..].chars().all(|c| c.is_ascii_digit()) => s[..i].to_string(),
        _ => s,
    }
}

impl SlowPane {
    pub fn new(ctx: Rc<PaneCtx>) -> Rc<Self> {
        let root = util::vbox(0);
        let bar = pane_bar();
        let search = search_entry(&tr("monitor.filterSlow"), 28);
        bar.append(&search);
        let (limit_dd, limit_opts) = limit_dropdown(&bar, &[50, 200, 500], 50);
        bar.append(&util::info_tip(&tr("monitor.slowTip")));
        bar.append(&util::spacer());
        let updated = Updated::new(&bar);
        root.append(&bar);
        let err = ErrorSlot::new();
        root.append(&err.root);
        let ms = |title: &str, key: &'static str| Column::new(title, 8, move |r| format::format_ms(field(r, key))).numeric().sort_num(move |r| field(r, key));
        let int = |title: &str, key: &'static str| Column::new(title, 8, move |r| format::format_int(r.get(key).unwrap_or(&Value::Null))).numeric().sort_num(move |r| field(r, key));
        let table = DataTable::new(vec![
            Column::key(&tr("monitor.db"), 10, "db").tip_text(),
            Column::new(&tr("monitor.statement"), 0, |r| s(r, "query").split_whitespace().collect::<Vec<_>>().join(" "))
                .mono()
                .expand()
                .tip(|_| tr("monitor.expand"))
                .click(|w, at, r| text_popover(w, Some(at), &s(r, "query"))),
            int(&tr("monitor.calls"), "calls"),
            ms(&tr("monitor.totalTime"), "total_ms").style(|_| "lemi-bold"),
            ms(&tr("monitor.avgTime"), "avg_ms"),
            ms(&tr("monitor.maxTime"), "max_ms"),
            int(&tr("monitor.rowsExamined"), "rows_examined"),
            int(&tr("monitor.rowsSent"), "rows_sent"),
            Column::new(&tr("monitor.lastSeen"), 18, |r| last_seen(r.get("last_seen").unwrap_or(&Value::Null))).numeric().style(|_| "lemi-muted").sort_text(|r| s(r, "last_seen")),
        ]);
        body_margins(&table.root);
        table.sort_by(3, true);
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
                q.is_empty() || format!("{} {}", s(r, "db"), s(r, "query")).to_lowercase().contains(q.as_str())
            })));
        }
        let p = Rc::new(SlowPane { root, ctx, table, stack, err, updated, limit: Cell::new(50), query, poll: Poll::new(0) });
        let w = Rc::downgrade(&p);
        p.table.set_menu(Some(Rc::new(move |r: &Value| {
            let Some(p) = w.upgrade() else { return Vec::new() };
            let sql = s(r, "query");
            let db = s(r, "db");
            let sql2 = sql.clone();
            let (server, conn) = (p.ctx.server.clone(), p.ctx.conn.clone());
            vec![
                MenuItem::new(&tr("common.copy"), move || {
                    util::copy_text(&sql);
                    util::toast_info(&tr("common.copied"));
                }),
                MenuItem::new(&tr("monitor.openConsole"), move || {
                    crate::features::console::open(&server, &conn, &db, &sql2, false);
                }),
            ]
        })));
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

    fn load(self: &Rc<Self>) {
        if self.poll.busy.get() {
            return;
        }
        self.poll.busy.set(true);
        self.updated.set_busy(true);
        self.table.root.set_opacity(0.55);
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = fetch(&me.ctx.server, &me.ctx.conn.id, "slow", Some(json!({"limit": me.limit.get().to_string()}))).await;
            me.poll.busy.set(false);
            me.poll.loaded.set(true);
            me.updated.set_busy(false);
            me.table.root.set_opacity(1.0);
            match r {
                Ok((data, at)) => {
                    me.err.set(None, None);
                    let rows = data.as_array().cloned().unwrap_or_default();
                    me.table.set_empty_text(&if rows.is_empty() { tr("monitor.noSlow") } else { tr("monitor.noMatch") });
                    me.table.set_rows(rows);
                    me.updated.set_at(at);
                }
                Err(e) => {
                    let w = Rc::downgrade(&me);
                    me.err.set(Some(&e.text()), Some(Rc::new(move || {
                        if let Some(p) = w.upgrade() {
                            p.load();
                        }
                    })));
                }
            }
            me.stack.set_visible_child_name(if me.table.total() == 0 && me.err.root.is_visible() { "none" } else { "data" });
        });
    }
}

impl Pane for SlowPane {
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

