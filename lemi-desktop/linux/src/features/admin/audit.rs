//! 审计（网页版 AuditPage.vue + spec §5.6）：实例全局审计（`/admin/audit`，可按空间）与当前空间审计
//! （`/workspaces/{ws}/audit`）。按关键字、来源、操作、用户、连接、时间范围检索，游标翻页，点一行看详情；
//! 导出 CSV（条件同检索，`export.csv` 经核心 `file.download` 下载到用户选的位置，显示进度，可取消）。

use std::cell::{Cell, RefCell};
use std::path::Path;
use std::rc::Rc;
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::common;
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::rpc::{rpc, RpcError};
use crate::core::tr;
use crate::features::settings::current;
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::util;

const SOURCES: [&str; 7] = ["ui", "grid", "agent", "mcp", "task", "system", "cli"];
const PAGE: i64 = 100;

type Opts = Vec<(String, String)>;

pub struct AuditPage {
    server: String,
    /// 空间审计：当前空间；全局审计：None
    ws: Option<String>,
    search: gtk::SearchEntry,
    source: (gtk::DropDown, Opts),
    action: (gtk::DropDown, Opts),
    range: (gtk::DropDown, Opts),
    user: gtk::DropDown,
    user_opts: RefCell<Opts>,
    wsf: Option<(gtk::DropDown, Opts)>,
    conn: gtk::DropDown,
    conn_opts: RefCell<Opts>,
    list: gtk::ListBox,
    list_box: gtk::Stack,
    more: gtk::Button,
    count: gtk::Label,
    entries: RefCell<Vec<Value>>,
    done: Cell<bool>,
    seq: Cell<u64>,
    timer: RefCell<Option<glib::SourceId>>,
    export_btn: gtk::Button,
    progress: gtk::Box,
    pbar: gtk::ProgressBar,
    cancel_id: Cell<u64>,
    /// 程序换下拉选项时不触发检索
    quiet: Cell<bool>,
}

fn dd(opts: &Opts, sel: &str) -> gtk::DropDown {
    let d = util::dropdown(opts, sel);
    d.set_valign(gtk::Align::Center);
    d
}

fn set_opts(d: &gtk::DropDown, opts: &Opts) {
    let labels: Vec<&str> = opts.iter().map(|(_, l)| l.as_str()).collect();
    d.set_model(Some(&gtk::StringList::new(&labels)));
    d.set_selected(0);
}

pub fn page(workspace: bool) -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, ws, _)) = current() else { return root.upcast() };
    let p = AuditPage::new(&server, if workspace { Some(ws) } else { None });
    let export = p.export_btn.clone();
    root.append(&common::header(&tr(if workspace { "settings.audit" } else { "settings.auditAll" }), &tr("linux.admin.audit.tip"), &[export.upcast_ref()]));
    root.append(&p.filters());
    root.append(&p.progress);
    root.append(&p.list_box);
    let foot = util::hbox(8);
    foot.append(&p.count);
    foot.append(&util::spacer());
    foot.append(&p.more);
    root.append(&foot);
    p.load(false);
    // 页面销毁时停掉进行中的下载
    let w = Rc::downgrade(&p);
    root.connect_destroy(move |_| {
        if let Some(p) = w.upgrade() {
            if p.cancel_id.get() != 0 {
                rpc().cancel(p.cancel_id.get());
            }
        }
    });
    unsafe {
        root.set_data("lemi-audit-page", p);
    }
    root.upcast()
}

impl AuditPage {
    fn new(server: &str, ws: Option<String>) -> Rc<Self> {
        let search = gtk::SearchEntry::new();
        search.set_placeholder_text(Some(&tr("common.search")));
        search.set_hexpand(true);
        let mut src: Opts = vec![(String::new(), tr("settings.allSources"))];
        src.extend(SOURCES.iter().map(|s| (s.to_string(), tr(&format!("settings.sources.{s}")))));
        let act: Opts = vec![
            (String::new(), tr("settings.allActions")),
            ("sql.".into(), "SQL".into()),
            ("auth.".into(), tr("settings.actAuth")),
            ("connection.".into(), tr("settings.actConn")),
            ("backup.".into(), tr("settings.actBackup")),
            ("user.".into(), tr("settings.actUser")),
            ("workspace.".into(), tr("settings.actWs")),
        ];
        let rng: Opts = vec![
            (String::new(), tr("linux.admin.audit.rangeAll")),
            ("1".into(), tr("linux.admin.audit.rangeDay")),
            ("7".into(), tr("linux.admin.audit.rangeWeek")),
            ("30".into(), tr("linux.admin.audit.rangeMonth")),
        ];
        let user_opts: Opts = vec![(String::new(), tr("linux.admin.audit.allUsers"))];
        let conn_opts: Opts = vec![(String::new(), tr("linux.admin.audit.allConns"))];
        let wsf = if ws.is_none() {
            let mut o: Opts = vec![(String::new(), tr("linux.admin.audit.allWorkspaces"))];
            if let Some(s) = ctx().server(server) {
                o.extend(s.workspaces().into_iter().map(|w| (w.id, w.name)));
            }
            Some((dd(&o, ""), o))
        } else {
            None
        };
        let list = gtk::ListBox::new();
        list.set_selection_mode(gtk::SelectionMode::None);
        list.set_show_separators(true);
        list.set_activate_on_single_click(true);
        let card = util::vbox(0);
        card.add_css_class("lemi-card");
        card.append(&list);
        let list_box = gtk::Stack::new();
        list_box.set_vhomogeneous(false);
        list_box.add_named(&card, Some("list"));
        list_box.add_named(&util::spinner(), Some("loading"));
        let empty = util::empty_state("history", &tr("common.empty"), "");
        empty.set_margin_top(30);
        empty.set_margin_bottom(30);
        list_box.add_named(&empty, Some("empty"));
        list_box.set_visible_child_name("loading");
        let more = gtk::Button::with_label(&tr("common.more"));
        more.set_visible(false);
        let count = util::label("");
        count.add_css_class("lemi-muted");
        count.add_css_class("lemi-small");
        let export_btn = util::button(Some("download"), &tr("linux.admin.audit.export"));
        let progress = util::hbox(8);
        progress.add_css_class("lemi-hintbox");
        let pl = util::label(&tr("linux.admin.audit.exporting"));
        progress.append(&pl);
        let pbar = gtk::ProgressBar::new();
        pbar.set_hexpand(true);
        pbar.set_valign(gtk::Align::Center);
        progress.append(&pbar);
        let pcancel = gtk::Button::with_label(&tr("common.cancel"));
        pcancel.add_css_class("flat");
        progress.append(&pcancel);
        progress.set_visible(false);
        let p = Rc::new(AuditPage {
            server: server.to_string(),
            ws,
            search,
            source: (dd(&src, ""), src),
            action: (dd(&act, ""), act),
            range: (dd(&rng, ""), rng),
            user: dd(&user_opts, ""),
            user_opts: RefCell::new(user_opts),
            wsf,
            conn: dd(&conn_opts, ""),
            conn_opts: RefCell::new(conn_opts),
            list,
            list_box,
            more,
            count,
            entries: RefCell::new(Vec::new()),
            done: Cell::new(false),
            seq: Cell::new(0),
            timer: RefCell::new(None),
            export_btn,
            progress,
            pbar,
            cancel_id: Cell::new(0),
            quiet: Cell::new(false),
        });
        p.wire(&pcancel);
        p.load_users();
        p.load_conns();
        p
    }

    fn filters(&self) -> gtk::Box {
        let bx = util::vbox(6);
        let r1 = util::hbox(6);
        r1.append(&self.search);
        r1.append(&self.source.0);
        r1.append(&self.action.0);
        bx.append(&r1);
        let r2 = util::hbox(6);
        r2.append(&self.range.0);
        r2.append(&self.user);
        if let Some((d, _)) = &self.wsf {
            r2.append(d);
        }
        r2.append(&self.conn);
        bx.append(&r2);
        bx.set_margin_bottom(4);
        bx
    }

    fn wire(self: &Rc<Self>, pcancel: &gtk::Button) {
        let w = Rc::downgrade(self);
        self.search.connect_search_changed(move |_| {
            if let Some(p) = w.upgrade() {
                p.schedule();
            }
        });
        let mut dds: Vec<gtk::DropDown> = vec![self.source.0.clone(), self.action.0.clone(), self.range.0.clone(), self.user.clone(), self.conn.clone()];
        if let Some((d, _)) = &self.wsf {
            dds.push(d.clone());
            let w = Rc::downgrade(self);
            d.connect_selected_notify(move |_| {
                if let Some(p) = w.upgrade() {
                    p.load_conns();
                }
            });
        }
        for d in dds {
            let w = Rc::downgrade(self);
            d.connect_selected_notify(move |_| {
                if let Some(p) = w.upgrade() {
                    if !p.quiet.get() {
                        p.load(false);
                    }
                }
            });
        }
        let w = Rc::downgrade(self);
        self.more.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.load(true);
            }
        });
        let w = Rc::downgrade(self);
        self.list.connect_row_activated(move |_, row| {
            let Some(p) = w.upgrade() else { return };
            let e = p.entries.borrow().get(row.index().max(0) as usize).cloned();
            if let Some(e) = e {
                let parent = util::root_window(row);
                let p2 = p.clone();
                glib::spawn_future_local(async move {
                    p2.detail(parent.as_ref(), &e).await;
                });
            }
        });
        let w = Rc::downgrade(self);
        self.export_btn.connect_clicked(move |b| {
            let Some(p) = w.upgrade() else { return };
            let parent = util::root_window(b);
            glib::spawn_future_local(async move {
                p.export(parent.as_ref()).await;
            });
        });
        let w = Rc::downgrade(self);
        pcancel.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                if p.cancel_id.get() != 0 {
                    rpc().cancel(p.cancel_id.get());
                }
            }
        });
    }

    fn schedule(self: &Rc<Self>) {
        if let Some(id) = self.timer.borrow_mut().take() {
            id.remove();
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local_once(Duration::from_millis(300), move || {
            if let Some(p) = w.upgrade() {
                p.timer.borrow_mut().take();
                p.load(false);
            }
        });
        self.timer.replace(Some(id));
    }

    /// 用户筛选：全局审计列实例的全部用户，空间审计列空间成员。
    fn load_users(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        let (server, ws) = (self.server.clone(), self.ws.clone());
        glib::spawn_future_local(async move {
            let list: Vec<(String, String)> = match &ws {
                Some(ws) => match api::get(&server, &format!("/workspaces/{}/members", api::enc(ws))).await {
                    Ok(v) => api::arr(&v, "members").iter().map(|m| (api::s(m, "user_id").to_string(), user_label(api::s(m, "display_name"), api::s(m, "username")))).collect(),
                    Err(_) => Vec::new(),
                },
                None => match api::get(&server, "/admin/users").await {
                    Ok(v) => api::arr(&v, "users").iter().map(|u| (api::s(u, "id").to_string(), user_label(api::s(u, "display_name"), api::s(u, "username")))).collect(),
                    Err(_) => Vec::new(),
                },
            };
            let Some(p) = w.upgrade() else { return };
            let mut o: Opts = vec![(String::new(), tr("linux.admin.audit.allUsers"))];
            o.extend(list);
            p.user_opts.replace(o.clone());
            p.quiet.set(true);
            set_opts(&p.user, &o);
            p.quiet.set(false);
        });
    }

    fn filter_ws(&self) -> String {
        match (&self.ws, &self.wsf) {
            (Some(w), _) => w.clone(),
            (None, Some((d, o))) => util::dropdown_value(d, o),
            _ => String::new(),
        }
    }

    /// 连接筛选：当前选定的空间里的连接（全局审计没选空间时不可用）。
    fn load_conns(self: &Rc<Self>) {
        let ws = self.filter_ws();
        let o: Opts = vec![(String::new(), tr("linux.admin.audit.allConns"))];
        self.conn_opts.replace(o.clone());
        self.quiet.set(true);
        set_opts(&self.conn, &o);
        self.quiet.set(false);
        self.conn.set_sensitive(!ws.is_empty());
        if ws.is_empty() {
            return;
        }
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        glib::spawn_future_local(async move {
            let list = match ctx().conns_cached(&server, &ws) {
                Some(l) => Ok(l),
                None => ctx().load_conns(&server, &ws).await,
            };
            let Some(p) = w.upgrade() else { return };
            if p.filter_ws() != ws {
                return;
            }
            if let Ok(l) = list {
                let mut o: Opts = vec![(String::new(), tr("linux.admin.audit.allConns"))];
                o.extend(l.conns.iter().map(|c| (c.id.clone(), c.name.clone())));
                p.conn_opts.replace(o.clone());
                p.quiet.set(true);
                set_opts(&p.conn, &o);
                p.quiet.set(false);
            }
        });
    }

    /// 检索条件（导出与检索相同，导出时不带 limit / before）。
    pub fn query(&self) -> Vec<(String, String)> {
        let mut q: Vec<(String, String)> = Vec::new();
        let text = self.search.text().trim().to_string();
        if !text.is_empty() {
            q.push(("q".into(), text));
        }
        for (k, (d, o)) in [("source", &self.source), ("action", &self.action)] {
            let v = util::dropdown_value(d, o);
            if !v.is_empty() {
                q.push((k.into(), v));
            }
        }
        let u = util::dropdown_value(&self.user, &self.user_opts.borrow());
        if !u.is_empty() {
            q.push(("user_id".into(), u));
        }
        let c = util::dropdown_value(&self.conn, &self.conn_opts.borrow());
        if !c.is_empty() {
            q.push(("connection_id".into(), c));
        }
        if let Some((d, o)) = &self.wsf {
            let w = util::dropdown_value(d, o);
            if !w.is_empty() {
                q.push(("workspace_id".into(), w));
            }
        }
        let days: i64 = util::dropdown_value(&self.range.0, &self.range.1).parse().unwrap_or(0);
        if days > 0 {
            let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_millis() as i64).unwrap_or(0);
            q.push(("since".into(), (now - days * 86_400_000).to_string()));
        }
        q
    }

    fn path(&self) -> String {
        match &self.ws {
            Some(w) => format!("/workspaces/{}/audit", api::enc(w)),
            None => "/admin/audit".into(),
        }
    }

    pub fn load(self: &Rc<Self>, more: bool) {
        let seq = self.seq.get() + 1;
        self.seq.set(seq);
        let mut m = Map::new();
        for (k, v) in self.query() {
            m.insert(k, json!(v));
        }
        m.insert("limit".into(), json!(PAGE.to_string()));
        if more {
            if let Some(last) = self.entries.borrow().last() {
                m.insert("before".into(), json!(api::i(last, "id").to_string()));
            }
        } else if self.entries.borrow().is_empty() {
            self.list_box.set_visible_child_name("loading");
        }
        self.more.set_sensitive(false);
        let w = Rc::downgrade(self);
        let (server, path) = (self.server.clone(), self.path());
        glib::spawn_future_local(async move {
            let r = api::get_q(&server, &path, Value::Object(m)).await;
            let Some(p) = w.upgrade() else { return };
            if p.seq.get() != seq {
                return;
            }
            p.more.set_sensitive(true);
            match r {
                Ok(v) => {
                    let got: Vec<Value> = api::arr(&v, "entries").to_vec();
                    p.done.set((got.len() as i64) < PAGE);
                    if more {
                        p.entries.borrow_mut().extend(got.iter().cloned());
                        for e in &got {
                            p.list.append(&row(&p.server, e));
                        }
                    } else {
                        util::clear_box_list(&p.list);
                        for e in &got {
                            p.list.append(&row(&p.server, e));
                        }
                        p.entries.replace(got);
                    }
                    let n = p.entries.borrow().len();
                    p.list_box.set_visible_child_name(if n == 0 { "empty" } else { "list" });
                    p.count.set_text(&if n > 0 { trf!("linux.admin.audit.loaded", n = n) } else { String::new() });
                    p.more.set_visible(!p.done.get());
                }
                Err(e) => {
                    util::toast_error(&e.text());
                    if p.entries.borrow().is_empty() {
                        p.list_box.set_visible_child_name("empty");
                    }
                }
            }
        });
    }

    async fn detail(&self, parent: Option<&gtk::Window>, e: &Value) {
        let d = Dialog::new(parent, &format!("{} · {}", tr("settings.audit"), api::s(e, "action")), 560);
        let g = util::FormGrid::new();
        // 单行（放不下省略，完整内容在悬停提示里）：网格里的折行文字会把对话框撑得很高
        let val = |s: &str, mono: bool| {
            let text = if s.is_empty() { "—" } else { s };
            let l = util::label(text);
            util::ellipsize(&l);
            l.set_max_width_chars(56);
            l.set_tooltip_text(Some(text));
            if mono {
                l.add_css_class("lemi-mono");
            }
            l
        };
        g.add(&tr("common.time"), "", &val(&util::format_time(api::i(e, "at")), false));
        let user = if api::s(e, "user_id").is_empty() { api::s(e, "username").to_string() } else { format!("{} ({})", api::s(e, "username"), api::s(e, "user_id")) };
        g.add(&tr("common.user"), "", &val(&user, false));
        let wsid = api::s(e, "workspace_id");
        if !wsid.is_empty() {
            let name = ctx().server(&self.server).and_then(|s| s.workspaces().into_iter().find(|w| w.id == wsid)).map(|w| format!("{} ({wsid})", w.name)).unwrap_or_else(|| wsid.to_string());
            g.add(&tr("agent.mcp.workspace"), "", &val(&name, false));
        }
        let cid = api::s(e, "connection_id");
        if !cid.is_empty() {
            let name = ctx().conn(&self.server, cid).map(|c| format!("{} ({cid})", c.name)).unwrap_or_else(|| cid.to_string());
            g.add(&tr("linux.admin.audit.connection"), "", &val(&name, false));
        }
        g.add(&tr("linux.admin.audit.source"), "", &val(&source_label(api::s(e, "source")), false));
        g.add(&tr("linux.admin.audit.action"), "", &val(api::s(e, "action"), true));
        g.add(&tr("linux.admin.audit.target"), "", &val(api::s(e, "target"), false));
        let res = if api::b(e, "ok") { tr("linux.admin.audit.ok") } else { tr("linux.admin.audit.failed") };
        let rl = val(&res, false);
        rl.add_css_class(if api::b(e, "ok") { "lemi-success" } else { "lemi-danger" });
        g.add(&tr("common.status"), "", &rl);
        if api::i(e, "duration_ms") > 0 {
            g.add(&tr("linux.admin.audit.duration"), "", &val(&format!("{} ms", api::i(e, "duration_ms")), false));
        }
        g.add("IP", "", &val(api::s(e, "ip"), true));
        d.content.append(&g.grid);
        if !api::s(e, "error").is_empty() {
            d.content.append(&util::heading(&tr("linux.admin.audit.error")));
            let el = util::label(api::s(e, "error"));
            el.add_css_class("lemi-danger");
            el.set_wrap(true);
            el.set_wrap_mode(gtk::pango::WrapMode::WordChar);
            el.set_max_width_chars(64);
            el.set_selectable(true);
            d.content.append(&el);
        }
        let detail = pretty_detail(api::s(e, "detail"));
        if !detail.is_empty() {
            d.content.append(&util::heading(&tr("linux.admin.audit.detail")));
            let (sw, tv) = util::text_area(&detail, true, 6);
            tv.set_editable(false);
            tv.set_cursor_visible(false);
            sw.set_max_content_height(260);
            sw.set_propagate_natural_height(true);
            d.content.append(&sw);
        }
        let copy = d.add_button(&tr("common.copy"), "copy", "");
        let _ = copy;
        let ok = d.add_button(&tr("common.close"), "close", "primary");
        d.set_default(&ok);
        loop {
            match d.run().await.as_deref() {
                Some("copy") => {
                    util::copy_text(&serde_json::to_string_pretty(e).unwrap_or_default());
                    util::toast_info(&tr("common.copied"));
                }
                _ => break,
            }
        }
        d.close();
    }

    async fn export(self: &Rc<Self>, parent: Option<&gtk::Window>) {
        let name = format!("lemi-audit-{}.csv", glib::DateTime::now_local().ok().and_then(|d| d.format("%Y%m%d-%H%M%S").ok()).map(|s| s.to_string()).unwrap_or_default());
        let Some(dest) = dialogs::save_file(parent, &tr("linux.admin.audit.export"), &name, &[("CSV", &["*.csv"])]).await else { return };
        self.export_btn.set_sensitive(false);
        self.progress.set_visible(true);
        self.pbar.set_fraction(0.0);
        let pbar = self.pbar.clone();
        let me = Rc::downgrade(self);
        let r = export_csv(&self.server, self.ws.as_deref(), &self.query(), &dest, move |id| {
            if let Some(p) = me.upgrade() {
                p.cancel_id.set(id);
            }
        }, move |done, total| {
            if total > 0 {
                pbar.set_fraction(done as f64 / total as f64);
            } else {
                pbar.pulse();
            }
            pbar.set_text(Some(&util::format_bytes(done as f64)));
            pbar.set_show_text(true);
        })
        .await;
        self.cancel_id.set(0);
        self.progress.set_visible(false);
        self.export_btn.set_sensitive(true);
        match r {
            Ok(v) => util::toast_ok(&trf!("client.file.download_done", path = api::s(&v, "path"))),
            Err(e) if e.code == "canceled" => {}
            Err(e) => util::toast_error(&e.text()),
        }
    }
}

fn user_label(display: &str, username: &str) -> String {
    if display.is_empty() || display == username {
        username.to_string()
    } else {
        format!("{display} ({username})")
    }
}

fn source_label(s: &str) -> String {
    if SOURCES.contains(&s) {
        tr(&format!("settings.sources.{s}"))
    } else {
        s.to_string()
    }
}

/// 详情：SQL 原样，其他 JSON 美化。
fn pretty_detail(d: &str) -> String {
    if d.trim().is_empty() {
        return String::new();
    }
    match serde_json::from_str::<Value>(d) {
        Ok(v) => {
            if let Some(sql) = v.get("sql").and_then(Value::as_str) {
                let mut out = sql.to_string();
                if let Some(m) = v.as_object() {
                    let rest: Map<String, Value> = m.iter().filter(|(k, _)| k.as_str() != "sql").map(|(k, v)| (k.clone(), v.clone())).collect();
                    if !rest.is_empty() {
                        out.push_str("\n\n");
                        out.push_str(&serde_json::to_string_pretty(&Value::Object(rest)).unwrap_or_default());
                    }
                }
                out
            } else if v.as_object().map(|m| m.is_empty()).unwrap_or(false) {
                String::new()
            } else {
                serde_json::to_string_pretty(&v).unwrap_or_else(|_| d.to_string())
            }
        }
        Err(_) => d.to_string(),
    }
}

/// 一行摘要（同网页版：SQL 或 JSON 详情放在第二行）。
fn summary_detail(d: &str) -> String {
    match serde_json::from_str::<Value>(d) {
        Ok(v) => {
            if let Some(sql) = v.get("sql").and_then(Value::as_str) {
                sql.split_whitespace().collect::<Vec<_>>().join(" ")
            } else if v.as_object().map(|m| !m.is_empty()).unwrap_or(false) {
                v.to_string()
            } else {
                String::new()
            }
        }
        Err(_) => String::new(),
    }
}

fn row(server: &str, e: &Value) -> gtk::ListBoxRow {
    let r = gtk::ListBoxRow::new();
    let col = util::vbox(3);
    col.set_margin_top(6);
    col.set_margin_bottom(6);
    col.set_margin_start(4);
    col.set_margin_end(4);
    let top = util::hbox(8);
    let t = util::label(&util::format_time(api::i(e, "at")));
    t.add_css_class("lemi-muted");
    t.add_css_class("lemi-small");
    t.add_css_class("lemi-mono");
    top.append(&t);
    top.append(&util::badge(&source_label(api::s(e, "source")), ""));
    let a = util::label(api::s(e, "action"));
    a.add_css_class("lemi-bold");
    top.append(&a);
    if !api::b(e, "ok") {
        top.append(&util::badge(&tr("linux.admin.audit.failed"), "danger"));
    }
    let target = {
        let tg = api::s(e, "target");
        let cid = api::s(e, "connection_id");
        if tg.is_empty() && !cid.is_empty() {
            ctx().conn(server, cid).map(|c| c.name).unwrap_or_default()
        } else {
            tg.to_string()
        }
    };
    let tl = util::label(&target);
    util::ellipsize(&tl);
    tl.set_hexpand(true);
    top.append(&tl);
    let u = util::label(if api::s(e, "username").is_empty() { "—" } else { api::s(e, "username") });
    u.add_css_class("lemi-muted");
    u.add_css_class("lemi-small");
    top.append(&u);
    let ip = util::label(api::s(e, "ip"));
    ip.add_css_class("lemi-muted");
    ip.add_css_class("lemi-small");
    ip.add_css_class("lemi-mono");
    top.append(&ip);
    col.append(&top);
    let d = summary_detail(api::s(e, "detail"));
    if !d.is_empty() {
        let dl = util::muted_line(&d);
        dl.add_css_class("lemi-mono");
        dl.add_css_class("lemi-small");
        col.append(&dl);
    }
    if !api::s(e, "error").is_empty() {
        let el = util::label(api::s(e, "error"));
        el.add_css_class("lemi-danger");
        el.add_css_class("lemi-small");
        util::ellipsize(&el);
        col.append(&el);
    }
    r.set_child(Some(&col));
    r.set_tooltip_text(Some(&tr("linux.admin.audit.clickDetail")));
    r
}

/// 导出 CSV：`export.csv`（条件同检索）经核心 `file.download` 写到 `dest`；`on_id` 拿到请求 ID（取消用），
/// `on_progress(已下载, 总数)` 显示进度（总数未知为 -1）。
pub async fn export_csv(
    server: &str,
    ws: Option<&str>,
    query: &[(String, String)],
    dest: &Path,
    on_id: impl Fn(u64),
    on_progress: impl Fn(i64, i64) + 'static,
) -> Result<Value, RpcError> {
    let base = match ws {
        Some(w) => format!("/api/v1/workspaces/{}/audit/export.csv", api::enc(w)),
        None => "/api/v1/admin/audit/export.csv".to_string(),
    };
    let qs: Vec<String> = query.iter().map(|(k, v)| format!("{}={}", api::enc(k), api::enc(v))).collect();
    let url = if qs.is_empty() { base } else { format!("{base}?{}", qs.join("&")) };
    let op = format!("linux-audit-{}", glib::monotonic_time());
    let sub = {
        let op = op.clone();
        rpc().on("file.progress", move |p| {
            if api::s(p, "op") == op {
                on_progress(api::i(p, "done"), p.get("total").and_then(Value::as_i64).unwrap_or(-1));
            }
        })
    };
    let (id, fut) = rpc().call_with_id("file.download", json!({"server": server, "url": url, "dest": dest, "op": op}));
    on_id(id);
    let r = fut.await;
    rpc().off(sub);
    r
}
