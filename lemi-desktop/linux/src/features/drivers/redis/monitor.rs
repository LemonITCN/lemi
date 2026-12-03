//! 监控页的 Redis 专用面板（DriverUi.monitor_panels，docs/drivers/redis.md §11）：
//! - 大键分析（分区 bigkeys，同网页版 BigKeysPanel.vue）：选库、类型、键模式、前 N 个与采样数，服务端后台 SCAN + MEMORY USAGE，
//!   开始 / 取消，扫描中每 1.5 秒取一次进度（只在面板显示时），结果按内存降序，点键名打开键视图；按类型汇总。
//! - 慢日志（分区 slow，同网页版 SlowLogPanel.vue）：SLOWLOG GET 的记录，点一条展开完整命令；连接管理者可以清空整个慢日志。

use std::cell::{Cell, RefCell};
use std::collections::HashSet;
use std::rc::Rc;
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::model;
use super::parts;
use crate::core::api;
use crate::core::model::Conn;
use crate::core::tr;
use crate::features::drivers::MonitorPanelCtx;
use crate::features::monitor::format::{self, format_cell, format_clock, format_ms};
use crate::features::monitor::panes::{fetch, now_ms};
use crate::features::monitor::table::{Column, DataTable};
use crate::trf;
use crate::widgets::{dialogs, util};

const TYPES: [&str; 8] = ["", "string", "hash", "list", "set", "zset", "stream", "ReJSON-RL"];

// ---------- 大键分析 ----------

pub struct BigKeysPanel {
    root: glib::WeakRef<gtk::Box>,
    server: String,
    conn: Conn,
    offline: bool,
    dbs: RefCell<Vec<String>>,
    db_dd: gtk::DropDown,
    db_entry: gtk::Entry,
    type_dd: gtk::DropDown,
    pattern: gtk::Entry,
    top: gtk::SpinButton,
    samples: gtk::SpinButton,
    go_btn: gtk::Button,
    err: gtk::Label,
    prog: gtk::Box,
    state_l: gtk::Label,
    bar: gtk::ProgressBar,
    scanned_l: gtk::Label,
    db_l: gtk::Label,
    started_l: gtk::Label,
    verr: gtk::Label,
    types_card: gtk::Box,
    types_flow: gtk::FlowBox,
    table: Rc<DataTable>,
    has_node: Cell<bool>,
    empty: gtk::Label,
    data: RefCell<Value>,
    busy: Cell<bool>,
    timer: RefCell<Option<glib::SourceId>>,
}

fn opt_label(text: &str, tip: &str, w: &impl IsA<gtk::Widget>) -> gtk::Box {
    let bx = util::vbox(4);
    let head = util::hbox(2);
    let l = util::label(text);
    l.add_css_class("lemi-rd-opt-label");
    head.append(&l);
    if !tip.is_empty() {
        head.append(&util::info_tip(tip));
    }
    bx.append(&head);
    bx.append(w);
    bx
}

fn big_columns(conn: &Conn, server: &str, node: bool) -> Vec<Column> {
    let mut cols = vec![
        Column::new("#", 4, |r: &Value| api::i(r, "_i").to_string()).numeric(),
        {
            let (server, conn) = (server.to_string(), conn.clone());
            Column::new(&tr("redis.bigkeys.key"), 36, |r: &Value| format::text(r.get("key").unwrap_or(&Value::Null)))
                .mono()
                .expand()
                .style(|_| "lemi-accent")
                .tip_text()
                .click(move |_, _, r| {
                    let key = format::text(r.get("key").unwrap_or(&Value::Null));
                    let db = format::text(r.get("db").unwrap_or(&Value::Null));
                    if !key.is_empty() && !server.is_empty() {
                        crate::features::table::open(&server, &conn, &db, &key, &json!({}), false);
                    }
                })
        },
        Column::new(&tr("redis.bigkeys.type"), 12, |r: &Value| model::type_label(api::s(r, "type"))).sort_text(|r| api::s(r, "type").to_string()),
        Column::new(&tr("redis.bigkeys.bytes"), 10, |r: &Value| match r.get("bytes").and_then(format::opt_num) {
            Some(b) => format::format_bytes(b),
            None => "—".into(),
        })
        .numeric()
        .sort_num(|r| r.get("bytes").map(format::num).unwrap_or(0.0)),
        Column::new(&tr("redis.bigkeys.length"), 10, |r: &Value| format::format_int(r.get("length").unwrap_or(&Value::Null))).numeric().sort_num(|r| r.get("length").map(format::num).unwrap_or(0.0)),
        Column::new("TTL", 10, |r: &Value| {
            let t = r.get("ttl").map(format::num).unwrap_or(-1.0);
            if t < 0.0 {
                "—".into()
            } else {
                format::group_int(t)
            }
        })
        .numeric()
        .sort_num(|r| r.get("ttl").map(format::num).unwrap_or(-1.0)),
    ];
    if node {
        cols.push(Column::key(&tr("redis.bigkeys.node"), 20, "node").mono());
    }
    cols
}

impl BigKeysPanel {
    pub fn new(server: &str, conn: &Conn, offline: bool) -> (gtk::Box, Rc<BigKeysPanel>) {
        super::style::ensure();
        let root = util::vbox(12);
        root.set_margin_top(10);
        root.set_margin_start(12);
        root.set_margin_end(12);
        root.set_margin_bottom(12);
        root.set_vexpand(true);
        // 参数
        let opts = util::hbox(10);
        opts.set_valign(gtk::Align::End);
        let db_dd = gtk::DropDown::from_strings(&[]);
        db_dd.set_size_request(120, -1);
        let db_entry = util::entry("0", "");
        db_entry.add_css_class("lemi-mono");
        db_entry.set_width_chars(6);
        db_entry.set_visible(false);
        let db_box = util::hbox(0);
        db_box.append(&db_dd);
        db_box.append(&db_entry);
        opts.append(&opt_label(&tr("redis.bigkeys.db"), "", &db_box));
        let type_labels: Vec<String> = TYPES.iter().map(|t| if t.is_empty() { tr("redis.bigkeys.allTypes") } else { t.to_string() }).collect();
        let refs: Vec<&str> = type_labels.iter().map(String::as_str).collect();
        let type_dd = gtk::DropDown::from_strings(&refs);
        type_dd.set_size_request(130, -1);
        opts.append(&opt_label(&tr("redis.bigkeys.type"), "", &type_dd));
        let pattern = util::entry("", "*");
        pattern.add_css_class("lemi-mono");
        let pf = opt_label(&tr("redis.bigkeys.pattern"), "", &pattern);
        pf.set_hexpand(true);
        opts.append(&pf);
        let top = gtk::SpinButton::with_range(1.0, 1000.0, 10.0);
        top.set_value(100.0);
        top.set_numeric(true);
        opts.append(&opt_label(&tr("redis.bigkeys.top"), "", &top));
        let samples = gtk::SpinButton::with_range(0.0, 1000.0, 1.0);
        samples.set_value(5.0);
        samples.set_numeric(true);
        opts.append(&opt_label(&tr("redis.bigkeys.samples"), &tr("redis.bigkeys.samplesHelp"), &samples));
        let go_btn = util::button(Some("play"), &tr("redis.bigkeys.start"));
        go_btn.add_css_class("suggested-action");
        go_btn.set_valign(gtk::Align::End);
        opts.append(&go_btn);
        root.append(&opts);
        let err = util::message_box("error", "");
        err.set_visible(false);
        root.append(&err);
        // 进度
        let prog = util::hbox(10);
        let state_l = util::label("");
        state_l.add_css_class("lemi-rd-state");
        prog.append(&state_l);
        let bar = gtk::ProgressBar::new();
        bar.set_size_request(200, -1);
        bar.set_valign(gtk::Align::Center);
        prog.append(&bar);
        let scanned_l = util::muted_line("");
        scanned_l.add_css_class("numeric");
        prog.append(&scanned_l);
        let db_l = util::muted_line("");
        prog.append(&db_l);
        let started_l = util::muted_line("");
        started_l.add_css_class("numeric");
        prog.append(&started_l);
        prog.append(&util::spacer());
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        prog.append(&refresh);
        prog.set_visible(false);
        root.append(&prog);
        let verr = util::label("");
        verr.add_css_class("lemi-warning");
        verr.set_wrap(true);
        verr.set_visible(false);
        root.append(&verr);
        // 按类型汇总
        let types_card = util::vbox(6);
        types_card.add_css_class("lemi-rd-type-card");
        let th = util::label(&tr("redis.bigkeys.byType"));
        th.add_css_class("lemi-muted");
        th.add_css_class("lemi-small");
        types_card.append(&th);
        let types_flow = gtk::FlowBox::new();
        types_flow.set_selection_mode(gtk::SelectionMode::None);
        types_flow.set_homogeneous(true);
        types_flow.set_max_children_per_line(4);
        types_flow.set_min_children_per_line(2);
        types_flow.set_column_spacing(14);
        types_flow.set_row_spacing(4);
        types_card.append(&types_flow);
        types_card.set_visible(false);
        root.append(&types_card);
        // 结果
        let table = DataTable::new(big_columns(conn, if offline { "" } else { server }, false));
        table.root.set_vexpand(true);
        root.append(&table.root);
        let empty = util::empty_state("chart", "", "");
        empty.set_visible(false);
        let empty_l = util::muted_line("");
        empty_l.set_visible(false);
        let p = Rc::new(BigKeysPanel {
            root: root.downgrade(),
            server: server.to_string(),
            conn: conn.clone(),
            offline,
            dbs: RefCell::new(Vec::new()),
            db_dd,
            db_entry,
            type_dd,
            pattern,
            top,
            samples,
            go_btn: go_btn.clone(),
            err,
            prog,
            state_l,
            bar,
            scanned_l,
            db_l,
            started_l,
            verr,
            types_card,
            types_flow,
            table,
            has_node: Cell::new(false),
            empty: empty_l,
            data: RefCell::new(Value::Null),
            busy: Cell::new(false),
            timer: RefCell::new(None),
        });
        root.append(&p.empty);
        parts::keep(&root, "lemi-rd-bigkeys", p.clone());
        let w = Rc::downgrade(&p);
        go_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                let running = p.state() == "running";
                p.call(if running { "cancel" } else { "start" });
            }
        });
        let w = Rc::downgrade(&p);
        refresh.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.call("");
            }
        });
        // 显示时取一次状态并接着定时；隐藏时停掉
        let w = Rc::downgrade(&p);
        root.connect_map(move |_| {
            if let Some(p) = w.upgrade() {
                if !p.offline {
                    glib::idle_add_local_once(move || p.call(""));
                }
            }
        });
        let w = Rc::downgrade(&p);
        root.connect_unmap(move |_| {
            if let Some(p) = w.upgrade() {
                p.cancel_timer();
            }
        });
        if !offline {
            p.load_dbs();
        }
        (root, p)
    }

    fn values(&self) -> Value {
        self.data.borrow().get("values").cloned().unwrap_or(Value::Null)
    }

    fn state(&self) -> String {
        let s = api::s(&self.values(), "state").to_string();
        if s.is_empty() {
            "idle".into()
        } else {
            s
        }
    }

    fn db(&self) -> String {
        let list = self.dbs.borrow();
        if list.is_empty() {
            let t = self.db_entry.text().trim().to_string();
            if t.is_empty() {
                "0".into()
            } else {
                t
            }
        } else {
            list.get(self.db_dd.selected() as usize).cloned().unwrap_or_else(|| "0".into())
        }
    }

    /// 库清单：对象树根层的库节点（取不到时只能手填库号）。
    fn load_dbs(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = api::get_q(&me.server, &format!("/connections/{}/nav", api::enc(&me.conn.id)), json!({"path": "[]", "limit": "500"})).await;
            let dbs: Vec<String> = match r {
                Ok(v) => api::arr(&v, "nodes").iter().filter(|n| api::s(n, "kind") == "database").map(super::actions::node_db).collect(),
                Err(_) => Vec::new(),
            };
            me.set_dbs(dbs);
        });
    }

    /// 换库清单（自测直接给）。
    pub fn set_dbs(&self, dbs: Vec<String>) {
        let cur = self.db();
        let labels: Vec<String> = dbs.iter().map(|d| model::db_name(d)).collect();
        let refs: Vec<&str> = labels.iter().map(String::as_str).collect();
        let model_ = gtk::StringList::new(&refs);
        self.db_dd.set_model(Some(&model_));
        if let Some(i) = dbs.iter().position(|d| *d == cur) {
            self.db_dd.set_selected(i as u32);
        }
        self.db_dd.set_visible(!dbs.is_empty());
        self.db_entry.set_visible(dbs.is_empty());
        self.dbs.replace(dbs);
    }

    fn cancel_timer(&self) {
        if let Some(id) = self.timer.borrow_mut().take() {
            id.remove();
        }
    }

    /// 取状态（op 为空）、开始扫描或取消。
    fn call(self: &Rc<Self>, op: &str) {
        if self.offline {
            return;
        }
        self.cancel_timer();
        let mut q = json!({});
        if !op.is_empty() {
            q["op"] = json!(op);
        }
        if op == "start" {
            q["db"] = json!(self.db());
            q["limit"] = json!((self.top.value() as i64).to_string());
            q["samples"] = json!((self.samples.value() as i64).to_string());
            let t = TYPES.get(self.type_dd.selected() as usize).copied().unwrap_or("");
            if !t.is_empty() {
                q["type"] = json!(t);
            }
            let p = self.pattern.text().trim().to_string();
            if !p.is_empty() {
                q["pattern"] = json!(p);
            }
        }
        self.busy.set(!op.is_empty());
        self.go_btn.set_sensitive(!self.busy.get());
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = fetch(&me.server, &me.conn.id, "bigkeys", Some(q)).await;
            me.busy.set(false);
            me.go_btn.set_sensitive(true);
            match r {
                Ok((data, _)) => {
                    me.err.set_visible(false);
                    me.show_data(data);
                }
                Err(e) => {
                    me.err.set_text(&e.text());
                    me.err.set_visible(true);
                }
            }
            me.schedule();
        });
    }

    /// 扫描进行中且面板在屏幕上时每 1.5 秒取一次进度。
    fn schedule(self: &Rc<Self>) {
        self.cancel_timer();
        let mapped = self.root.upgrade().map(|r| r.is_mapped()).unwrap_or(false);
        if self.offline || !mapped || self.state() != "running" {
            return;
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local_once(Duration::from_millis(1500), move || {
            if let Some(p) = w.upgrade() {
                p.timer.borrow_mut().take();
                p.call("");
            }
        });
        self.timer.replace(Some(id));
    }

    /// 装入 GET /monitor/bigkeys 的 data（{columns, rows, values}）并重画；自测直接调用。
    pub fn show_data(&self, data: Value) {
        self.data.replace(data);
        let v = self.values();
        let state = self.state();
        let running = state == "running";
        // 参数在扫描中不能改
        for w in [self.db_dd.upcast_ref::<gtk::Widget>(), self.db_entry.upcast_ref(), self.type_dd.upcast_ref(), self.pattern.upcast_ref(), self.top.upcast_ref(), self.samples.upcast_ref()] {
            w.set_sensitive(!running);
        }
        let (icon, label) = if running {
            ("stop", tr("redis.bigkeys.cancel"))
        } else if state == "idle" {
            ("play", tr("redis.bigkeys.start"))
        } else {
            ("play", tr("redis.bigkeys.rescan"))
        };
        if let Some(bx) = self.go_btn.child().and_downcast::<gtk::Box>() {
            if let Some(img) = bx.first_child().and_downcast::<gtk::Image>() {
                crate::core::icons::set_image(&img, icon);
            }
            if let Some(l) = bx.last_child().and_downcast::<gtk::Label>() {
                l.set_text(&label);
            }
        }
        if running {
            self.go_btn.remove_css_class("suggested-action");
        } else {
            self.go_btn.add_css_class("suggested-action");
        }
        // 进度
        let scanned = api::i(&v, "scanned");
        let total = api::i(&v, "total");
        self.prog.set_visible(!self.data.borrow().is_null());
        self.state_l.set_text(&tr(&format!("redis.bigkeys.state.{state}")));
        for c in ["running", "done", "canceled", "error", "idle"] {
            self.state_l.remove_css_class(c);
        }
        self.state_l.add_css_class(&state);
        let active = state != "idle";
        self.bar.set_visible(active);
        let frac = if state == "done" { 1.0 } else if total > 0 { (scanned as f64 / total as f64).min(1.0) } else { 0.0 };
        self.bar.set_fraction(frac);
        self.scanned_l.set_visible(active);
        self.scanned_l.set_text(&trf!("redis.bigkeys.scanned", n = model::int(scanned), total = if total > 0 { model::int(total) } else { "—".into() }));
        let db = api::s(&v, "db");
        self.db_l.set_visible(active && !db.is_empty());
        self.db_l.set_text(&model::db_name(db));
        let started = api::i(&v, "started_at");
        self.started_l.set_visible(active && started > 0);
        self.started_l.set_text(&format::format_datetime(started));
        let ve = api::s(&v, "error");
        self.verr.set_text(ve);
        self.verr.set_visible(!ve.is_empty());
        // 按类型汇总
        while let Some(c) = self.types_flow.first_child() {
            self.types_flow.remove(&c);
        }
        let by = by_type(api::s(&v, "by_type"));
        for (t, count, bytes) in &by {
            let item = util::hbox(8);
            item.append(&util::badge(t, ""));
            let n = util::label(&trf!("redis.bigkeys.keysN", n = model::int(*count)));
            n.add_css_class("numeric");
            item.append(&n);
            if *bytes > 0 {
                let b = util::muted_line(&util::format_bytes(*bytes as f64));
                b.add_css_class("numeric");
                item.append(&b);
            }
            self.types_flow.insert(&item, -1);
        }
        self.types_card.set_visible(!by.is_empty());
        // 结果
        let rows: Vec<Value> = api::arr(&self.data.borrow(), "rows")
            .iter()
            .enumerate()
            .map(|(i, r)| {
                let mut r = r.clone();
                r["_i"] = json!(i + 1);
                r
            })
            .collect();
        let node = rows.iter().any(|r| !api::s(r, "node").is_empty());
        if node != self.has_node.get() {
            self.has_node.set(node);
            self.table.set_columns(big_columns(&self.conn, if self.offline { "" } else { &self.server }, node));
        }
        let n = rows.len();
        self.table.set_rows(rows);
        self.table.root.set_visible(n > 0);
        let empty = if n > 0 || running || self.data.borrow().is_null() {
            String::new()
        } else if state == "idle" {
            tr("redis.bigkeys.state.idle")
        } else {
            tr("redis.bigkeys.empty")
        };
        self.empty.set_text(&empty);
        self.empty.set_visible(!empty.is_empty());
    }
}

/// by_type（JSON 文本）：{类型: {count, bytes}} 或 [{type, count, bytes}]，按内存、键数降序。
fn by_type(text: &str) -> Vec<(String, i64, i64)> {
    let Ok(raw) = serde_json::from_str::<Value>(text) else { return Vec::new() };
    let mut out: Vec<(String, i64, i64)> = match &raw {
        Value::Object(m) => m.iter().map(|(k, x)| (k.clone(), api::i(x, "count"), api::i(x, "bytes"))).collect(),
        Value::Array(a) => a.iter().map(|x| (api::s(x, "type").to_string(), api::i(x, "count"), api::i(x, "bytes"))).collect(),
        _ => Vec::new(),
    };
    out.sort_by(|a, b| b.2.cmp(&a.2).then(b.1.cmp(&a.1)));
    out
}

pub fn bigkeys_panel(ctx: Rc<MonitorPanelCtx>) -> gtk::Widget {
    let (root, _) = BigKeysPanel::new(&ctx.server, &ctx.conn, false);
    root.upcast()
}

// ---------- 慢日志 ----------

pub struct SlowLogPanel {
    root: glib::WeakRef<gtk::Box>,
    server: String,
    conn: Conn,
    prod: bool,
    offline: bool,
    search: gtk::SearchEntry,
    updated: gtk::Label,
    reset_btn: gtk::Button,
    refresh_btn: gtk::Button,
    err: gtk::Label,
    list: gtk::ListBox,
    scroll: gtk::ScrolledWindow,
    state_l: gtk::Label,
    rows: RefCell<Vec<Value>>,
    open: RefCell<HashSet<String>>,
    loaded: Cell<bool>,
    loading: Cell<bool>,
}

impl SlowLogPanel {
    pub fn new(server: &str, conn: &Conn, section: &Value, can_manage: bool, prod: bool, offline: bool) -> (gtk::Box, Rc<SlowLogPanel>) {
        super::style::ensure();
        let root = util::vbox(10);
        root.set_margin_top(10);
        root.set_margin_start(12);
        root.set_margin_end(12);
        root.set_margin_bottom(12);
        root.set_vexpand(true);
        let bar = util::hbox(10);
        let search = gtk::SearchEntry::new();
        search.set_placeholder_text(Some(&tr("common.search")));
        search.set_width_chars(30);
        bar.append(&search);
        bar.append(&util::spacer());
        let updated = util::muted_line("");
        updated.add_css_class("numeric");
        updated.add_css_class("lemi-small");
        bar.append(&updated);
        let reset_btn = util::button(Some("trash"), &tr("redis.slow.reset"));
        reset_btn.add_css_class("flat");
        let can_reset = can_manage && api::arr(section, "actions").iter().any(|a| api::s(a, "id") == "reset");
        reset_btn.set_visible(can_reset);
        bar.append(&reset_btn);
        let refresh_btn = util::icon_button("refresh", &tr("common.refresh"));
        bar.append(&refresh_btn);
        root.append(&bar);
        let err = util::message_box("error", "");
        err.set_visible(false);
        root.append(&err);
        let list = gtk::ListBox::new();
        list.set_selection_mode(gtk::SelectionMode::None);
        list.add_css_class("lemi-rd-slow-list");
        list.set_activate_on_single_click(true);
        let scroll = gtk::ScrolledWindow::new();
        scroll.set_child(Some(&list));
        scroll.set_has_frame(true);
        scroll.set_vexpand(true);
        scroll.set_hscrollbar_policy(gtk::PolicyType::Never);
        root.append(&scroll);
        let state_l = util::muted_line(&tr("common.loading"));
        state_l.set_halign(gtk::Align::Center);
        state_l.set_margin_top(24);
        root.append(&state_l);
        let p = Rc::new(SlowLogPanel {
            root: root.downgrade(),
            server: server.to_string(),
            conn: conn.clone(),
            prod,
            offline,
            search: search.clone(),
            updated,
            reset_btn: reset_btn.clone(),
            refresh_btn: refresh_btn.clone(),
            err,
            list: list.clone(),
            scroll,
            state_l,
            rows: RefCell::new(Vec::new()),
            open: RefCell::new(HashSet::new()),
            loaded: Cell::new(false),
            loading: Cell::new(false),
        });
        parts::keep(&root, "lemi-rd-slowlog", p.clone());
        let w = Rc::downgrade(&p);
        search.connect_search_changed(move |_| {
            if let Some(p) = w.upgrade() {
                p.render();
            }
        });
        let w = Rc::downgrade(&p);
        refresh_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.load();
            }
        });
        let w = Rc::downgrade(&p);
        reset_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.reset();
            }
        });
        let w = Rc::downgrade(&p);
        list.connect_row_activated(move |_, row| {
            let Some(p) = w.upgrade() else { return };
            let id = row.widget_name().to_string();
            {
                let mut o = p.open.borrow_mut();
                if !o.remove(&id) {
                    o.insert(id);
                }
            }
            p.render();
        });
        // 显示时取一次
        let w = Rc::downgrade(&p);
        root.connect_map(move |_| {
            if let Some(p) = w.upgrade() {
                glib::idle_add_local_once(move || p.load());
            }
        });
        (root, p)
    }

    fn load(self: &Rc<Self>) {
        if self.offline || self.loading.get() {
            return;
        }
        self.loading.set(true);
        self.refresh_btn.set_sensitive(false);
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = fetch(&me.server, &me.conn.id, "slow", None).await;
            me.loading.set(false);
            me.refresh_btn.set_sensitive(true);
            match r {
                Ok((data, at)) => {
                    me.err.set_visible(false);
                    me.show_data(&data, at);
                }
                Err(e) => {
                    me.err.set_text(&e.text());
                    me.err.set_visible(true);
                    me.state_l.set_visible(false);
                }
            }
        });
    }

    /// 装入 GET /monitor/slow 的 data（{rows}）并重画；自测直接调用。
    pub fn show_data(&self, data: &Value, at: i64) {
        self.rows.replace(api::arr(data, "rows").to_vec());
        self.loaded.set(true);
        self.updated.set_text(&format_clock(if at > 0 { at } else { now_ms() }, true));
        self.render();
    }

    /// 自测：展开第 i 条的完整命令。
    pub fn expand(&self, i: usize) {
        let id = self.rows.borrow().get(i).map(|r| row_id(r, i));
        if let Some(id) = id {
            self.open.borrow_mut().insert(id);
            self.render();
        }
    }

    fn render(&self) {
        util::clear_box_list(&self.list);
        let rows = self.rows.borrow().clone();
        self.reset_btn.set_sensitive(!rows.is_empty());
        let q = self.search.text().trim().to_lowercase();
        let has_node = rows.iter().any(|r| !api::s(r, "node").is_empty());
        let shown: Vec<(usize, &Value)> = rows
            .iter()
            .enumerate()
            .filter(|(_, r)| q.is_empty() || ["command", "client", "client_name", "node"].iter().any(|k| format::text(r.get(*k).unwrap_or(&Value::Null)).to_lowercase().contains(&q)))
            .collect();
        for (i, r) in &shown {
            let id = row_id(r, *i);
            let open = self.open.borrow().contains(&id);
            let bx = util::vbox(3);
            let meta = util::hbox(10);
            let dur = util::label(&format_ms(r.get("duration").map(format::num).unwrap_or(0.0)));
            dur.add_css_class("lemi-rd-dur");
            dur.add_css_class("numeric");
            dur.set_width_chars(8);
            meta.append(&dur);
            let when = util::muted_line(&format_cell("datetime", r.get("time").unwrap_or(&Value::Null)));
            when.add_css_class("numeric");
            meta.append(&when);
            let client = api::s(r, "client");
            if !client.is_empty() {
                let c = util::muted_line(client);
                c.add_css_class("lemi-mono");
                meta.append(&c);
            }
            let cname = api::s(r, "client_name");
            if !cname.is_empty() {
                meta.append(&util::badge(cname, ""));
            }
            if has_node {
                let n = util::muted_line(api::s(r, "node"));
                n.add_css_class("lemi-mono");
                meta.append(&n);
            }
            meta.append(&util::spacer());
            let idl = util::muted_line(&format!("#{}", format::text(r.get("id").unwrap_or(&Value::Null))));
            idl.add_css_class("lemi-small");
            meta.append(&idl);
            bx.append(&meta);
            let cmd = util::label(api::s(r, "command"));
            cmd.add_css_class("lemi-rd-cmd");
            if open {
                cmd.set_wrap(true);
                cmd.set_wrap_mode(gtk::pango::WrapMode::Char);
                cmd.set_selectable(true);
                cmd.set_max_width_chars(120);
            } else {
                util::ellipsize(&cmd);
            }
            bx.append(&cmd);
            let row = gtk::ListBoxRow::new();
            row.set_widget_name(&id);
            row.set_child(Some(&bx));
            self.list.append(&row);
        }
        let text = if !self.loaded.get() {
            tr("common.loading")
        } else if rows.is_empty() {
            tr("redis.slow.empty")
        } else if shown.is_empty() {
            tr("monitor.noMatch")
        } else {
            String::new()
        };
        self.state_l.set_text(&text);
        self.state_l.set_visible(!text.is_empty());
        self.scroll.set_visible(!shown.is_empty());
    }

    fn reset(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let mut lines = vec![tr("redis.slow.resetHint")];
            if me.prod {
                lines.push(trf!("monitor.prodWarn", name = me.conn.name));
            }
            let parent = me.root.upgrade().and_then(|r| util::root_window(&r));
            if !dialogs::confirm(parent.as_ref(), &tr("redis.slow.resetTitle"), &lines.join("\n\n"), &tr("redis.slow.reset"), true).await {
                return;
            }
            let path = format!("/connections/{}/monitor/action", api::enc(&me.conn.id));
            match api::post(&me.server, &path, json!({"section": "slow", "action": "reset", "id": "*"})).await {
                Ok(_) => {
                    util::toast_ok(&tr("redis.slow.resetDone"));
                    me.load();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }
}

fn row_id(r: &Value, i: usize) -> String {
    format!("{}/{}", api::s(r, "node"), r.get("id").map(format::text).filter(|s| !s.is_empty()).unwrap_or_else(|| i.to_string()))
}

pub fn slowlog_panel(ctx: Rc<MonitorPanelCtx>) -> gtk::Widget {
    let (root, _) = SlowLogPanel::new(&ctx.server, &ctx.conn, &ctx.section, ctx.can_manage, ctx.prod, false);
    root.upcast()
}
