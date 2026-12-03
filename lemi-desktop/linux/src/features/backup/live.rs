//! 实时进度（spec §23.5，`server.event` 里 t = "backup_progress"）：任务 ID（运行记录 / 还原记录 / 校验任务）→ 最新进度，
//! 同网页版 api.ts 的 `live`。done 之后保留 4 秒再移除，界面据此刷新。
//!
//! 只有打开着的页面或对话框登记了监听时才订阅核心事件：最后一个监听取消时一并取消订阅并清空。
//! 页面打开时用接口返回里的 `progress`（运行中的记录带当前进度）补上订阅之前的状态（`seed`）。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::Rc;
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::Value;

use super::{fmt_bytes, fmt_count, tr_or};
use crate::core::api;
use crate::core::rpc::rpc;
use crate::core::tr;
use crate::trf;
use crate::widgets::util;

type Listener = Rc<dyn Fn(&str, &Value)>;

thread_local! {
    /// "服务器/任务 ID" → 最新进度
    static LIVE: RefCell<HashMap<String, Value>> = RefCell::new(HashMap::new());
    static LISTENERS: RefCell<Vec<(u64, Listener)>> = const { RefCell::new(Vec::new()) };
    static NEXT: Cell<u64> = const { Cell::new(0) };
    /// 核心 `server.event` 的订阅（0 = 没有订阅）
    static SUB: Cell<u64> = const { Cell::new(0) };
}

fn key(server: &str, id: &str) -> String {
    format!("{server}/{id}")
}

/// 登记进度监听（参数：服务器、进度）；页面或对话框关闭时 `off`。
pub fn on(f: impl Fn(&str, &Value) + 'static) -> u64 {
    if SUB.with(|s| s.get()) == 0 {
        let sub = rpc().on("server.event", |e| {
            if api::s(e, "t") != "backup_progress" {
                return;
            }
            let server = api::s(e, "server").to_string();
            let Some(p) = e.get("d").filter(|d| d.is_object()) else { return };
            accept(&server, p);
        });
        SUB.with(|s| s.set(sub));
    }
    let id = NEXT.with(|n| {
        n.set(n.get() + 1);
        n.get()
    });
    LISTENERS.with(|l| l.borrow_mut().push((id, Rc::new(f))));
    id
}

pub fn off(id: u64) {
    if id == 0 {
        return;
    }
    let empty = LISTENERS.with(|l| {
        let mut l = l.borrow_mut();
        l.retain(|(i, _)| *i != id);
        l.is_empty()
    });
    if empty {
        let sub = SUB.with(|s| s.replace(0));
        if sub != 0 {
            rpc().off(sub);
        }
        LIVE.with(|m| m.borrow_mut().clear());
    }
}

fn accept(server: &str, p: &Value) {
    let id = api::s(p, "id").to_string();
    if id.is_empty() {
        return;
    }
    let k = key(server, &id);
    LIVE.with(|m| m.borrow_mut().insert(k.clone(), p.clone()));
    if api::b(p, "done") {
        glib::timeout_add_local_once(Duration::from_secs(4), move || {
            LIVE.with(|m| {
                let mut m = m.borrow_mut();
                if m.get(&k).map(|v| api::b(v, "done")).unwrap_or(false) {
                    m.remove(&k);
                }
            });
        });
    }
    let list: Vec<Listener> = LISTENERS.with(|l| l.borrow().iter().map(|(_, f)| f.clone()).collect());
    for f in list {
        f(server, p);
    }
}

/// 用接口返回的记录补上进度：运行记录 / 还原记录里的 `progress`（运行中才有）。
pub fn seed(server: &str, rec: &Value) {
    if let Some(p) = rec.get("progress").filter(|p| p.is_object()) {
        let id = api::s(p, "id");
        if !id.is_empty() {
            let k = key(server, id);
            LIVE.with(|m| {
                m.borrow_mut().entry(k).or_insert_with(|| p.clone());
            });
        }
    }
}

/// 某个任务的最新进度。
pub fn get(server: &str, id: &str) -> Option<Value> {
    LIVE.with(|m| m.borrow().get(&key(server, id)).cloned())
}

/// 某个计划正在运行的备份。
pub fn running_for_plan(server: &str, plan_id: &str) -> Option<Value> {
    let prefix = format!("{server}/");
    LIVE.with(|m| {
        m.borrow()
            .iter()
            .filter(|(k, _)| k.starts_with(&prefix))
            .map(|(_, v)| v)
            .find(|p| api::s(p, "kind") == "backup" && api::s(p, "plan_id") == plan_id && !api::b(p, "done"))
            .cloned()
    })
}

/// 空间里正在运行的备份数。
pub fn running_count(server: &str, ws: &str) -> usize {
    let prefix = format!("{server}/");
    LIVE.with(|m| {
        m.borrow()
            .iter()
            .filter(|(k, _)| k.starts_with(&prefix))
            .filter(|(_, p)| api::s(p, "kind") == "backup" && api::s(p, "workspace_id") == ws && !api::b(p, "done"))
            .count()
    })
}

/// 进度百分比：有表数按表，否则按字节（备份看已处理的原始字节，还原、校验看读到的字节），算不出为 None。
pub fn percent(p: &Value) -> Option<i64> {
    let tables_total = api::i(p, "tables_total");
    if tables_total > 0 {
        return Some((api::i(p, "tables_done") as f64 / tables_total as f64 * 100.0).round().min(100.0) as i64);
    }
    let total = api::i(p, "total");
    if total > 0 {
        let done = if api::s(p, "kind") == "backup" { api::i(p, "bytes") } else { api::i(p, "written") };
        return Some((done as f64 / total as f64 * 100.0).round().min(100.0) as i64);
    }
    None
}

/// 阶段的说明（运行中的还原 / 校验各有自己的说法）。
pub fn phase_text(p: &Value) -> String {
    let phase = api::s(p, "phase");
    let kind = api::s(p, "kind");
    let k = if phase == "running" && kind != "backup" { format!("running_{kind}") } else { phase.to_string() };
    tr_or(&format!("backup.phase.{k}"), phase)
}

/// 运行中的任务进度（同网页版 ProgressBar.vue）：阶段与百分比、已处理字节、行数、语句数、速度、当前表；
/// 算得出百分比时是进度条，否则是来回移动的进度条。
pub struct ProgressView {
    pub root: gtk::Box,
    bar: gtk::ProgressBar,
    phase: gtk::Label,
    detail: gtk::Label,
    table: gtk::Label,
    compact: bool,
    pulsing: Rc<Cell<bool>>,
}

impl ProgressView {
    pub fn new(compact: bool) -> Rc<Self> {
        let root = util::vbox(4);
        let bar = gtk::ProgressBar::new();
        bar.set_pulse_step(0.12);
        root.append(&bar);
        let line = util::hbox(10);
        let phase = util::label("");
        phase.add_css_class("lemi-accent");
        phase.add_css_class("lemi-small");
        let detail = util::muted_line("");
        detail.add_css_class("lemi-small");
        detail.set_hexpand(true);
        line.append(&phase);
        line.append(&detail);
        root.append(&line);
        let table = util::muted_line("");
        table.add_css_class("lemi-small");
        table.set_visible(false);
        root.append(&table);
        Rc::new(ProgressView { root, bar, phase, detail, table, compact, pulsing: Rc::new(Cell::new(false)) })
    }

    pub fn set(&self, p: &Value) {
        let pct = percent(p);
        let mut ph = phase_text(p);
        if let Some(n) = pct {
            ph = format!("{ph} {n}%");
        }
        self.phase.set_text(&ph);
        let mut parts: Vec<String> = Vec::new();
        let bytes = if api::s(p, "kind") == "backup" {
            api::i(p, "bytes")
        } else {
            let w = api::i(p, "written");
            if w > 0 {
                w
            } else {
                api::i(p, "bytes")
            }
        };
        if bytes > 0 {
            parts.push(fmt_bytes(bytes));
        }
        let rows = api::i(p, "rows");
        if rows > 0 {
            parts.push(trf!("backup.run.rowsN", n = fmt_count(rows)));
        }
        let st = api::i(p, "statements");
        if st > 0 {
            parts.push(trf!("backup.restore.statements", n = fmt_count(st)));
        }
        let speed = api::i(p, "speed");
        if speed > 0 {
            parts.push(trf!("backup.run.speed", v = fmt_bytes(speed)));
        }
        self.detail.set_text(&parts.join(" · "));
        let table = api::s(p, "table");
        if !self.compact && !table.is_empty() {
            let db = api::s(p, "database");
            let t = if db.is_empty() { table.to_string() } else { format!("{db}.{table}") };
            self.table.set_text(&trf!("backup.run.tableAt", t = t));
            self.table.set_visible(true);
        } else {
            self.table.set_visible(false);
        }
        match pct {
            Some(n) => {
                self.pulsing.set(false);
                self.bar.set_fraction(n as f64 / 100.0);
            }
            None => self.start_pulse(),
        }
    }

    /// 算不出百分比：进度条来回移动，直到控件销毁或改为确定的百分比。
    fn start_pulse(&self) {
        if self.pulsing.replace(true) {
            return;
        }
        let bar = self.bar.downgrade();
        let flag = self.pulsing.clone();
        glib::timeout_add_local(Duration::from_millis(120), move || {
            let Some(bar) = bar.upgrade() else { return glib::ControlFlow::Break };
            if !flag.get() {
                return glib::ControlFlow::Break;
            }
            if bar.is_mapped() {
                bar.pulse();
            }
            glib::ControlFlow::Continue
        });
    }

    /// 还没有收到进度时（刚开始、排队中）。
    pub fn waiting(&self) {
        self.phase.set_text(&tr("backup.phase.queued"));
        self.detail.set_text("");
        self.table.set_visible(false);
        self.start_pulse();
    }
}
