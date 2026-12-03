//! 服务器监控：按驱动元数据通用渲染（GET /monitor、/monitor/action）；MySQL 与 SQLite 的专门页面。
//!
//! 每个连接一个标签（键 `monitor:<服务器>:<连接>`）。MySQL 分进程 / 状态 / 变量 / 表大小 / 慢查询（进程与慢查询含
//! 其他会话的语句原文，只对连接管理者显示）；SQLite 分文件状态 / 编译选项 / 表大小；其他驱动先取 GET /monitor：
//! generic = true 时按分区元数据通用渲染（表格 / 键值 / 指标），false 时用专门页面。各分区第一次显示时才创建，
//! 自动刷新的分区只在显示在屏幕上时取数，标签关闭时全部停止。

pub mod cards;
pub mod format;
pub mod generic;
pub mod mysql;
pub mod panes;
pub mod selftest;
pub mod sqlite;
pub mod style;
pub mod table;

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::selftest::{Env, Report};
use crate::app::workbench::TabPage;
use crate::core::model::Conn;
use crate::core::{api, icons, tr};
use crate::widgets::util;
use generic::Section;
use panes::{Pane, PaneCtx};

/// 打开（或切到）某连接的监控标签（每个连接一个，键 `monitor:<server>:<连接>`）；`section` 为首先显示的分区。
pub fn open(server: &str, conn: &Conn, section: &str) {
    let _ = open_page(server, conn, section);
}

/// 同 `open`，返回页面（自测用）。
pub fn open_page(server: &str, conn: &Conn, section: &str) -> Option<Rc<MonitorPage>> {
    let wb = crate::app::workbench()?;
    let key = format!("monitor:{server}:{}", conn.id);
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        let page = ex.page.as_any().downcast_ref::<MonitorPage>().and_then(|p| p.me.borrow().upgrade());
        if let Some(p) = &page {
            if !section.is_empty() {
                p.select(section);
            }
        }
        return page;
    }
    let page = MonitorPage::new(server, conn, section);
    wb.open(&key, page.clone(), false, true);
    Some(page)
}

/// 分区切换（一组互斥的切换按钮，可由程序切换）。
struct SectionSwitch {
    widget: gtk::Box,
    buttons: RefCell<Vec<(String, gtk::ToggleButton)>>,
    on_change: Rc<RefCell<Option<Rc<dyn Fn(&str)>>>>,
}

impl SectionSwitch {
    fn new() -> Rc<Self> {
        let bx = util::hbox(0);
        bx.add_css_class("linked");
        bx.add_css_class("lemi-segmented");
        bx.set_valign(gtk::Align::Center);
        Rc::new(SectionSwitch { widget: bx, buttons: RefCell::new(Vec::new()), on_change: Rc::new(RefCell::new(None)) })
    }

    fn set_options(&self, opts: &[(String, String)], selected: &str) {
        util::clear_box(&self.widget);
        let mut buttons = Vec::new();
        let mut first: Option<gtk::ToggleButton> = None;
        for (v, l) in opts {
            let b = gtk::ToggleButton::with_label(l);
            b.add_css_class("flat");
            if let Some(f) = &first {
                b.set_group(Some(f));
            } else {
                first = Some(b.clone());
            }
            b.set_active(v == selected);
            let v2 = v.clone();
            let cb = self.on_change.clone();
            b.connect_toggled(move |b| {
                if b.is_active() {
                    let f = cb.borrow().clone();
                    if let Some(f) = f {
                        f(&v2);
                    }
                }
            });
            self.widget.append(&b);
            buttons.push((v.clone(), b));
        }
        self.widget.set_visible(opts.len() > 1);
        self.buttons.replace(buttons);
    }

    fn set_value(&self, v: &str) {
        for (k, b) in self.buttons.borrow().iter() {
            if k == v && !b.is_active() {
                b.set_active(true);
            }
        }
    }

    fn connect_changed(&self, f: impl Fn(&str) + 'static) {
        self.on_change.replace(Some(Rc::new(f)));
    }
}

/// 一个分区：ID、名称，通用监控还有元数据。
#[derive(Clone)]
struct SectionInfo {
    id: String,
    label: String,
    meta: Option<Section>,
}

pub struct MonitorPage {
    root: gtk::Box,
    server: String,
    conn: Conn,
    ctx: Rc<PaneCtx>,
    sqlite: bool,
    switch: Rc<SectionSwitch>,
    help: gtk::Box,
    stack: gtk::Stack,
    state: gtk::Box,
    sections: RefCell<Vec<SectionInfo>>,
    current: RefCell<String>,
    wanted: RefCell<String>,
    panes: RefCell<HashMap<String, Rc<dyn Pane>>>,
    meta_loading: Cell<bool>,
    me: RefCell<Weak<MonitorPage>>,
}

impl MonitorPage {
    fn new(server: &str, conn: &Conn, section: &str) -> Rc<Self> {
        style::ensure();
        let sqlite = conn.driver == "sqlite";
        let root = util::vbox(0);
        let bar = util::hbox(8);
        bar.add_css_class("lemi-toolbar");
        let icon = icons::image("pulse", 16);
        icon.add_css_class("lemi-muted");
        icon.set_margin_start(6);
        bar.append(&icon);
        let name = util::label(&conn.name);
        name.add_css_class("lemi-monitor-title");
        util::ellipsize(&name);
        name.set_max_width_chars(28);
        bar.append(&name);
        if conn.is_prod() {
            bar.append(&util::badge(&tr("explorer.env.prod"), "danger"));
        }
        let kind = util::label(&tr(if sqlite { "monitor.titleSqlite" } else { "monitor.title" }));
        kind.add_css_class("lemi-monitor-kind");
        bar.append(&kind);
        let sep = gtk::Separator::new(gtk::Orientation::Vertical);
        sep.set_margin_start(4);
        sep.set_margin_end(4);
        bar.append(&sep);
        let switch = SectionSwitch::new();
        bar.append(&switch.widget);
        let help = util::hbox(0);
        bar.append(&help);
        bar.append(&util::spacer());
        root.append(&bar);
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        stack.set_hhomogeneous(false);
        stack.set_vhomogeneous(false);
        let state = util::vbox(0);
        state.set_vexpand(true);
        stack.add_named(&state, Some("state"));
        root.append(&stack);
        let ctx = Rc::new(PaneCtx { server: server.to_string(), conn: conn.clone() });
        let page = Rc::new(MonitorPage {
            root,
            server: server.to_string(),
            conn: conn.clone(),
            ctx,
            sqlite,
            switch,
            help,
            stack,
            state,
            sections: RefCell::new(Vec::new()),
            current: RefCell::new(String::new()),
            wanted: RefCell::new(section.to_string()),
            panes: RefCell::new(HashMap::new()),
            meta_loading: Cell::new(false),
            me: RefCell::new(Weak::new()),
        });
        page.me.replace(Rc::downgrade(&page));
        let w = Rc::downgrade(&page);
        page.switch.connect_changed(move |v| {
            if let Some(p) = w.upgrade() {
                p.show_section(v);
            }
        });
        // MySQL / SQLite 一定是专门页面，不用先问元数据
        if matches!(conn.driver.as_str(), "mysql" | "sqlite") {
            page.set_classic();
        } else {
            page.load_meta();
        }
        page
    }

    /// 专门页面的分区（进程与慢查询只给连接管理者）。
    fn set_classic(self: &Rc<Self>) {
        let sec = |id: &str, key: &str| SectionInfo { id: id.into(), label: tr(key), meta: None };
        let list = if self.sqlite {
            vec![sec("status", "monitor.sec.file"), sec("variables", "monitor.sec.compile"), sec("tables", "monitor.sec.tables")]
        } else {
            let manage = self.conn.can_manage();
            let mut v = Vec::new();
            if manage {
                v.push(sec("processes", "monitor.sec.processes"));
            }
            v.push(sec("status", "monitor.sec.status"));
            v.push(sec("variables", "monitor.sec.variables"));
            v.push(sec("tables", "monitor.sec.tables"));
            if manage {
                v.push(sec("slow", "monitor.sec.slow"));
            }
            v
        };
        self.set_sections(list);
    }

    fn set_sections(self: &Rc<Self>, list: Vec<SectionInfo>) {
        let wanted = self.wanted.borrow().clone();
        let initial = if list.iter().any(|s| s.id == wanted) { wanted } else { list.first().map(|s| s.id.clone()).unwrap_or_default() };
        let opts: Vec<(String, String)> = list.iter().map(|s| (s.id.clone(), s.label.clone())).collect();
        self.sections.replace(list);
        self.switch.set_options(&opts, &initial);
        if initial.is_empty() {
            self.show_state(Some("pulse"), &tr("monitor.noSections"), None);
            return;
        }
        self.show_section(&initial);
    }

    /// 通用监控的分区元数据。
    fn load_meta(self: &Rc<Self>) {
        if self.meta_loading.get() {
            return;
        }
        self.meta_loading.set(true);
        self.show_loading();
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = api::get(&me.server, &format!("/connections/{}/monitor", api::enc(&me.conn.id))).await;
            me.meta_loading.set(false);
            match r {
                Ok(v) => {
                    if v.get("generic").and_then(Value::as_bool).unwrap_or(false) {
                        let list = api::arr(&v, "sections")
                            .iter()
                            .map(|s| {
                                let meta = Section::parse(s);
                                SectionInfo { id: meta.id.clone(), label: meta.label.clone(), meta: Some(meta) }
                            })
                            .collect();
                        me.set_sections(list);
                    } else {
                        me.set_classic();
                    }
                }
                Err(e) => {
                    let w = Rc::downgrade(&me);
                    me.show_state(
                        None,
                        &e.text(),
                        Some(Rc::new(move || {
                            if let Some(p) = w.upgrade() {
                                p.load_meta();
                            }
                        })),
                    );
                }
            }
        });
    }

    fn show_loading(&self) {
        util::clear_box(&self.state);
        let bx = panes::loading_state();
        self.state.append(&bx);
        self.stack.set_visible_child_name("state");
    }

    /// 页面级状态：图标 + 文字（无图标时按错误显示）+ 可选的重试。
    fn show_state(&self, icon: Option<&str>, text: &str, retry: Option<Rc<dyn Fn()>>) {
        util::clear_box(&self.state);
        let bx = match icon {
            Some(i) => util::empty_state(i, "", text),
            None => {
                let bx = util::vbox(10);
                bx.set_valign(gtk::Align::Center);
                bx.set_halign(gtk::Align::Center);
                bx.set_vexpand(true);
                let m = util::message_box("error", text);
                m.set_max_width_chars(60);
                bx.append(&m);
                bx
            }
        };
        if let Some(f) = retry {
            let b = util::button(Some("refresh"), &tr("common.retry"));
            b.set_halign(gtk::Align::Center);
            b.connect_clicked(move |_| f());
            bx.append(&b);
        }
        self.state.append(&bx);
        self.stack.set_visible_child_name("state");
    }

    fn make_pane(&self, s: &SectionInfo) -> Rc<dyn Pane> {
        let ctx = self.ctx.clone();
        if let Some(meta) = &s.meta {
            return match meta.kind.as_str() {
                "table" => generic::GenericTablePane::new(ctx, meta.clone()),
                "metrics" => generic::GenericMetricsPane::new(ctx, meta.clone()),
                _ => generic::GenericKvPane::new(ctx, meta.clone()),
            };
        }
        match (self.sqlite, s.id.as_str()) {
            (true, "status") => sqlite::SqliteStatusPane::new(ctx),
            (true, "variables") => panes::VarsPane::new(ctx, &tr("monitor.searchCompile")),
            (_, "tables") => panes::SizesPane::new(ctx, self.sqlite),
            (false, "processes") => mysql::ProcessesPane::new(ctx),
            (false, "status") => mysql::StatusPane::new(ctx),
            (false, "slow") => mysql::SlowPane::new(ctx),
            _ => panes::VarsPane::new(ctx, &tr("monitor.searchVars")),
        }
    }

    /// 切到某个分区（第一次显示时创建）。
    fn show_section(self: &Rc<Self>, id: &str) {
        let Some(s) = self.sections.borrow().iter().find(|s| s.id == id).cloned() else { return };
        if *self.current.borrow() == id && self.stack.visible_child_name().as_deref() == Some(id) {
            return;
        }
        self.current.replace(id.to_string());
        self.wanted.replace(id.to_string());
        if !self.panes.borrow().contains_key(id) {
            let pane = self.make_pane(&s);
            self.stack.add_named(&pane.widget(), Some(id));
            self.panes.borrow_mut().insert(id.to_string(), pane);
        }
        self.stack.set_visible_child_name(id);
        self.switch.set_value(id);
        util::clear_box(&self.help);
        if let Some(h) = s.meta.as_ref().map(|m| m.help.clone()).filter(|h| !h.is_empty()) {
            self.help.append(&util::info_tip(&h));
        }
    }

    /// 由外部切换分区（打开已有标签时带了分区）。
    pub fn select(self: &Rc<Self>, section: &str) {
        self.wanted.replace(section.to_string());
        if self.sections.borrow().iter().any(|s| s.id == section) {
            self.show_section(section);
        }
    }

    /// 当前分区的第一次取数已完成（自测用）。
    pub fn current_loaded(&self) -> bool {
        let cur = self.current.borrow().clone();
        self.panes.borrow().get(&cur).map(|p| p.loaded()).unwrap_or(false)
    }

    /// 分区 ID 列表（自测用）。
    pub fn section_ids(&self) -> Vec<String> {
        self.sections.borrow().iter().map(|s| s.id.clone()).collect()
    }

    /// 当前分区的曲线样本数（状态 / 指标分区；自测用）。
    pub fn current_samples(&self) -> usize {
        let cur = self.current.borrow().clone();
        self.panes.borrow().get(&cur).map(|p| p.samples()).unwrap_or(0)
    }

    /// 自测用：鼠标停在当前分区第 `card` 张曲线卡片上。
    pub fn hover_chart(&self, card: usize) -> bool {
        let cur = self.current.borrow().clone();
        self.panes.borrow().get(&cur).map(|p| p.hover_chart(card)).unwrap_or(false)
    }
}

impl TabPage for MonitorPage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "monitor"
    }
    fn title(&self) -> String {
        format!("{} · {}", self.conn.name, tr(if self.sqlite { "monitor.titleSqlite" } else { "monitor.title" }))
    }
    fn icon(&self) -> &'static str {
        "pulse"
    }
    fn server(&self) -> String {
        self.server.clone()
    }
    fn conn_id(&self) -> String {
        self.conn.id.clone()
    }
    fn is_prod(&self) -> bool {
        self.conn.is_prod()
    }
    fn on_close(&self) {
        for p in self.panes.borrow().values() {
            p.stop();
        }
    }
    fn shortcut(&self, name: &str) -> bool {
        if name != "refresh" {
            return false;
        }
        let cur = self.current.borrow().clone();
        let pane = self.panes.borrow().get(&cur).cloned();
        match pane {
            Some(p) => {
                p.refresh();
                true
            }
            None => false,
        }
    }
    fn persist(&self) -> Value {
        json!({"kind": "monitor", "server": self.server, "connection_id": self.conn.id, "section": self.current.borrow().clone()})
    }
    fn read_state(&self, _max_rows: usize) -> Value {
        json!({"kind": "monitor", "title": self.title(), "connection_id": self.conn.id, "section": self.current.borrow().clone(), "sections": self.section_ids()})
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}

pub async fn selftest(rep: &mut Report, env: &Env) {
    selftest::run(rep, env).await;
}
