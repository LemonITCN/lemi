//! 控制台（与网页版 ConsoleView 一致）：SQL 编辑器 + 服务端会话（手动事务、取消、续取）+ 多结果标签，
//! 结果用数据表格显示（单表带主键时可以直接改）。执行全部 / 当前语句 / 选中，EXPLAIN 树，查询历史与收藏，
//! 打开 / 保存 .sql 文件。生产连接上执行危险语句前确认。

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::path::PathBuf;
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::{Conn, QueryResult};
use crate::core::rpc::{call, rpc, RpcError};
use crate::core::{icons, tr};
use crate::trf;
use crate::widgets::grid::{sample_text, DataGrid};
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, util};

pub struct ConsolePage {
    pub root: gtk::Box,
    server: String,
    conn: Conn,
    db: RefCell<String>,
    title: RefCell<String>,
    editor: Rc<SqlEditor>,
    sid: RefCell<String>,
    read_only: Cell<bool>,
    in_tx: Cell<bool>,
    running: Cell<bool>,
    exec_req: Cell<u64>,
    results: RefCell<Vec<QueryResult>>,
    active: Cell<usize>,
    grid: RefCell<Option<Rc<DataGrid>>>,
    changes: Cell<usize>,
    db_list: RefCell<Vec<String>>,
    // 控件
    run_btn: gtk::Button,
    cancel_btn: gtk::Button,
    db_dd: gtk::DropDown,
    tx_box: gtk::Box,
    tabs_box: gtk::Box,
    body: gtk::Box,
    status: gtk::Box,
    file: RefCell<Option<PathBuf>>,
    me: RefCell<Weak<ConsolePage>>,
    loaded: RefCell<Option<async_channel::Receiver<()>>>,
}

/// 打开一个新的控制台标签（每次新开，会话独立）。
pub fn open(server: &str, conn: &Conn, db: &str, sql: &str, from_ai: bool) -> Option<Rc<ConsolePage>> {
    open_ex(server, conn, db, sql, from_ai, "", false)
}

pub fn open_ex(server: &str, conn: &Conn, db: &str, sql: &str, from_ai: bool, title: &str, autorun: bool) -> Option<Rc<ConsolePage>> {
    let wb = crate::app::workbench()?;
    let page = ConsolePage::new(server, conn, db, sql, title);
    wb.open("", page.clone(), from_ai, true);
    page.editor.grab_focus();
    if autorun {
        let p = page.clone();
        glib::spawn_future_local(async move {
            p.wait_ready().await;
            p.run(true, None).await;
        });
    }
    Some(page)
}

/// 「打开 SQL 文件」：选文件后在当前连接的控制台里打开。
pub fn open_sql_dialog() {
    glib::spawn_future_local(async move {
        if let Some(p) = dialogs::open_file(None, &tr("menu.open_file"), &[("SQL", &["*.sql", "*.txt"])]).await {
            open_sql_file(p);
        }
    });
}

pub fn open_sql_file(path: PathBuf) {
    let target = crate::app::workbench().and_then(|w| w.active()).and_then(|t| ctx().conn(&t.page.server(), &t.page.conn_id()).map(|c| (t.page.server(), c, t.page.db())));
    let Some((server, conn, db)) = target else {
        util::toast_info(&tr("linux.tree.pickConnection"));
        return;
    };
    glib::spawn_future_local(async move {
        match call("file.read_text", json!({"path": path.to_string_lossy()})).await {
            Ok(r) => {
                if let Some(p) = open(&server, &conn, &db, r.get("text").and_then(Value::as_str).unwrap_or(""), false) {
                    p.file.replace(Some(path.clone()));
                    p.title.replace(path.file_name().map(|n| n.to_string_lossy().to_string()).unwrap_or_default());
                    crate::app::refresh_tabs();
                }
            }
            Err(e) => util::toast_error(&e.text()),
        }
    });
}

impl ConsolePage {
    pub fn new(server: &str, conn: &Conn, db: &str, sql: &str, title: &str) -> Rc<Self> {
        let language = ctx().driver(server, &conn.driver).map(|d| d.language()).unwrap_or_else(|| format!("sql:{}", conn.driver));
        let editor = SqlEditor::new(&language, true);
        editor.set_text(sql);
        editor.set_completion_target(server, &conn.id, "", db);
        let root = util::vbox(0);
        // 工具栏
        let bar = util::hbox(2);
        bar.add_css_class("lemi-toolbar");
        let run_btn = util::button(Some("play"), &tr("console.run"));
        run_btn.add_css_class("suggested-action");
        run_btn.set_tooltip_text(Some(&tr("console.runHint")));
        let run_all = util::icon_button("play-all", &format!("{} (Ctrl+Shift+Enter)", tr("console.runAll")));
        let cancel_btn = util::icon_button("stop", &tr("console.cancel"));
        cancel_btn.set_sensitive(false);
        let explain = util::icon_button("explain", &tr("console.explain"));
        let format = util::icon_button("format", &tr("console.format"));
        let history = gtk::MenuButton::new();
        history.set_child(Some(&icons::image("history", 16)));
        history.add_css_class("flat");
        history.set_tooltip_text(Some(&tr("linux.console.history")));
        let saved = gtk::MenuButton::new();
        saved.set_child(Some(&icons::image("star", 16)));
        saved.add_css_class("flat");
        saved.set_tooltip_text(Some(&tr("linux.console.saved")));
        let open_file = util::icon_button("upload", &tr("menu.open_file"));
        let save_file = util::icon_button("save", &tr("menu.save_file"));
        let db_dd = gtk::DropDown::from_strings(&[]);
        db_dd.set_tooltip_text(Some(&tr("linux.console.database")));
        let tx_box = util::hbox(4);
        for w in [run_btn.upcast_ref::<gtk::Widget>(), run_all.upcast_ref(), cancel_btn.upcast_ref(), explain.upcast_ref(), format.upcast_ref()] {
            bar.append(w);
        }
        bar.append(&gtk::Separator::new(gtk::Orientation::Vertical));
        bar.append(&db_dd);
        bar.append(&tx_box);
        bar.append(&util::spacer());
        if conn.is_prod() {
            bar.append(&util::badge(&tr("explorer.env.prod"), "danger"));
        }
        let ro_badge = util::badge(&tr("table.readOnly"), "");
        ro_badge.set_tooltip_text(Some(&tr("console.readOnlyHint")));
        ro_badge.set_visible(false);
        bar.append(&ro_badge);
        for w in [history.upcast_ref::<gtk::Widget>(), saved.upcast_ref(), open_file.upcast_ref(), save_file.upcast_ref()] {
            bar.append(w);
        }
        root.append(&bar);
        // 编辑器 / 结果
        let paned = gtk::Paned::new(gtk::Orientation::Vertical);
        paned.set_start_child(Some(&editor.root));
        let results = util::vbox(0);
        let tabs_box = util::hbox(0);
        tabs_box.add_css_class("lemi-resulttabs");
        tabs_box.add_css_class("lemi-toolbar");
        let body = util::vbox(0);
        body.set_vexpand(true);
        let status = util::hbox(6);
        status.add_css_class("lemi-resultbar");
        results.append(&tabs_box);
        results.append(&body);
        results.append(&status);
        paned.set_end_child(Some(&results));
        paned.set_resize_start_child(true);
        paned.set_resize_end_child(true);
        paned.set_vexpand(true);
        paned.set_position(260);
        root.append(&paned);
        if conn.is_prod() {
            root.add_css_class("lemi-prod-top");
        }
        let (tx, rx) = async_channel::bounded::<()>(1);
        let page = Rc::new(ConsolePage {
            root,
            server: server.to_string(),
            conn: conn.clone(),
            db: RefCell::new(db.to_string()),
            title: RefCell::new(title.to_string()),
            editor: editor.clone(),
            sid: RefCell::new(String::new()),
            read_only: Cell::new(false),
            in_tx: Cell::new(false),
            running: Cell::new(false),
            exec_req: Cell::new(0),
            results: RefCell::new(Vec::new()),
            active: Cell::new(0),
            grid: RefCell::new(None),
            changes: Cell::new(0),
            db_list: RefCell::new(Vec::new()),
            run_btn: run_btn.clone(),
            cancel_btn: cancel_btn.clone(),
            db_dd: db_dd.clone(),
            tx_box,
            tabs_box,
            body,
            status,
            file: RefCell::new(None),
            me: RefCell::new(Weak::new()),
            loaded: RefCell::new(Some(rx)),
        });
        page.me.replace(Rc::downgrade(&page));
        page.show_empty();
        // 编辑器快捷动作
        {
            let w = Rc::downgrade(&page);
            editor.set_action("run", move || {
                if let Some(p) = w.upgrade() {
                    glib::spawn_future_local(async move {
                        p.run(false, None).await;
                    });
                }
            });
            let w = Rc::downgrade(&page);
            editor.set_action("run-all", move || {
                if let Some(p) = w.upgrade() {
                    glib::spawn_future_local(async move {
                        p.run(true, None).await;
                    });
                }
            });
            let w = Rc::downgrade(&page);
            editor.set_action("format", move || {
                if let Some(p) = w.upgrade() {
                    glib::spawn_future_local(async move { p.editor.format().await });
                }
            });
            let w = Rc::downgrade(&page);
            editor.connect_changed(move || {
                if let Some(p) = w.upgrade() {
                    let _ = p;
                }
            });
        }
        let w = Rc::downgrade(&page);
        run_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move {
                    p.run(false, None).await;
                });
            }
        });
        let w = Rc::downgrade(&page);
        run_all.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move {
                    p.run(true, None).await;
                });
            }
        });
        let w = Rc::downgrade(&page);
        cancel_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.cancel();
            }
        });
        let w = Rc::downgrade(&page);
        explain.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move { p.explain().await });
            }
        });
        let ed = editor.clone();
        format.connect_clicked(move |_| {
            let ed = ed.clone();
            glib::spawn_future_local(async move { ed.format().await });
        });
        {
            let w = Rc::downgrade(&page);
            let pop = gtk::Popover::new();
            history.set_popover(Some(&pop));
            pop.connect_show(move |pop| {
                if let Some(p) = w.upgrade() {
                    p.fill_history(pop);
                }
            });
            let w = Rc::downgrade(&page);
            let pop2 = gtk::Popover::new();
            saved.set_popover(Some(&pop2));
            pop2.connect_show(move |pop| {
                if let Some(p) = w.upgrade() {
                    p.fill_saved(pop);
                }
            });
        }
        let w = Rc::downgrade(&page);
        open_file.connect_clicked(move |b| {
            let Some(p) = w.upgrade() else { return };
            let parent = util::root_window(b);
            glib::spawn_future_local(async move {
                if let Some(path) = dialogs::open_file(parent.as_ref(), &tr("menu.open_file"), &[("SQL", &["*.sql", "*.txt"])]).await {
                    match call("file.read_text", json!({"path": path.to_string_lossy()})).await {
                        Ok(r) => {
                            p.editor.replace_all_text(r.get("text").and_then(Value::as_str).unwrap_or(""));
                            p.title.replace(path.file_name().map(|n| n.to_string_lossy().to_string()).unwrap_or_default());
                            p.file.replace(Some(path));
                            crate::app::refresh_tabs();
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                }
            });
        });
        let w = Rc::downgrade(&page);
        save_file.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.save_file(false);
            }
        });
        let w = Rc::downgrade(&page);
        db_dd.connect_selected_notify(move |dd| {
            let Some(p) = w.upgrade() else { return };
            let list = p.db_list.borrow().clone();
            let Some(name) = list.get(dd.selected() as usize).cloned() else { return };
            if name != *p.db.borrow() {
                glib::spawn_future_local(async move { p.use_db(&name).await });
            }
        });
        // 初始化：库清单与会话
        let w = Rc::downgrade(&page);
        glib::spawn_future_local(async move {
            let Some(p) = w.upgrade() else { return };
            p.load_dbs().await;
            if let Err(e) = p.open_session().await {
                p.show_message(&e.text(), true, "");
            }
            ro_badge.set_visible(p.read_only.get());
            p.render_tx();
            // 关掉通道：所有等待初始化的调用（执行、执行计划、智能体）一起放行
            drop(tx);
            p.loaded.replace(None);
        });
        page
    }

    async fn wait_ready(&self) {
        let rx = self.loaded.borrow().clone();
        if let Some(rx) = rx {
            let _ = rx.recv().await;
        }
    }

    async fn load_dbs(&self) {
        let r = api::get(&self.server, &format!("/connections/{}/databases", api::enc(&self.conn.id))).await;
        if let Ok(v) = r {
            let mut list: Vec<String> = vec![String::new()];
            list.extend(api::arr(&v, "databases").iter().map(|d| api::s(d, "name").to_string()));
            if self.db.borrow().is_empty() && self.conn.driver == "sqlite" {
                self.db.replace("main".into());
            }
            let labels: Vec<String> = list.iter().map(|d| if d.is_empty() { tr("console.noDb") } else { d.clone() }).collect();
            let model = gtk::StringList::new(&labels.iter().map(String::as_str).collect::<Vec<_>>());
            self.db_dd.set_model(Some(&model));
            let cur = self.db.borrow().clone();
            self.db_list.replace(list.clone());
            if let Some(i) = list.iter().position(|d| *d == cur) {
                self.db_dd.set_selected(i as u32);
            }
            self.db_dd.set_visible(list.len() > 2);
        }
    }

    async fn open_session(&self) -> Result<(), RpcError> {
        // 连接池满时内核会一直等空闲连接：30 秒还开不出来就报超时，不让标签一直转
        let r = api::post_timeout(&self.server, &format!("/connections/{}/sessions", api::enc(&self.conn.id)), json!({"db": *self.db.borrow()}), 30_000).await?;
        self.sid.replace(api::s(&r, "id").to_string());
        self.read_only.set(api::b(&r, "read_only"));
        self.in_tx.set(false);
        let d = api::s(&r, "database").to_string();
        if !d.is_empty() && self.db.borrow().is_empty() {
            self.db.replace(d);
        }
        self.editor.set_completion_target(&self.server, &self.conn.id, "", &self.db.borrow());
        Ok(())
    }

    /// 在会话里执行；会话失效（session_gone）时重开一次再试。
    async fn with_session(&self, path: &str, body: Value) -> Result<Value, RpcError> {
        // 等标签初始化开好的会话，不要自己再开一个（多开的会话会一直占着连接池）
        self.wait_ready().await;
        if self.sid.borrow().is_empty() {
            self.open_session().await?;
        }
        let first = self.session_call(path, body.clone()).await;
        match first {
            Err(e) if e.code == "session_gone" => {
                if self.in_tx.get() {
                    util::toast_error(&tr("console.txLost"));
                }
                self.open_session().await?;
                self.session_call(path, body).await
            }
            other => other,
        }
    }

    async fn session_call(&self, path: &str, body: Value) -> Result<Value, RpcError> {
        let sid = self.sid.borrow().clone();
        let (id, f) = api::api_cancellable(&self.server, "POST", &format!("/sessions/{}{path}", api::enc(&sid)), Some(body));
        if path == "/execute" {
            self.exec_req.set(id);
        }
        f.await
    }

    /// 执行：`all` 为全文；否则选中的文字或光标所在语句。`sql` 给定时直接执行它（智能体）。
    pub async fn run(&self, all: bool, sql: Option<String>) -> Option<Vec<QueryResult>> {
        if self.running.get() {
            return None;
        }
        let sql = match sql {
            Some(s) => s,
            None => self.editor.sql_to_run(all).await,
        };
        if sql.trim().is_empty() {
            return None;
        }
        if self.conn.is_prod() && self.is_dangerous(&sql).await {
            let ok = dialogs::confirm(None, &tr("console.prodDanger"), &trf!("console.prodDangerHint", name = self.conn.name), &tr("console.runAnyway"), true).await;
            if !ok {
                return None;
            }
        }
        self.set_running(true);
        let r = self.with_session("/execute", json!({"sql": sql, "text": sql, "max_rows": ctx().setting_f64("grid.page_size", 500.0) as i64})).await;
        self.set_running(false);
        let results: Vec<QueryResult> = match r {
            Ok(v) => {
                self.in_tx.set(api::b(&v, "in_tx"));
                let d = api::s(&v, "database").to_string();
                if !d.is_empty() && d != *self.db.borrow() {
                    self.db.replace(d.clone());
                    self.select_db_in_list(&d);
                }
                let list: Vec<QueryResult> = serde_json::from_value(v.get("results").cloned().unwrap_or(Value::Null)).unwrap_or_default();
                // DDL 成功后补全缓存作废
                if list.iter().any(|x| x.kind != "error" && x.class.get("kind").and_then(Value::as_str) == Some("ddl")) {
                    let _ = call("lang.invalidate", json!({"server": self.server, "connection_id": self.conn.id})).await;
                }
                list
            }
            Err(e) => vec![QueryResult { statement: sql.clone(), kind: "error".into(), error: e.text(), ..Default::default() }],
        };
        let first = results.iter().position(|x| x.kind == "rows" || x.kind == "error").unwrap_or(0);
        self.results.replace(results.clone());
        self.render_tx();
        self.show_result(first);
        crate::app::refresh_tabs();
        Some(results)
    }

    /// 生产库执行前的危险语句检查（核心 lang.classify：DROP、TRUNCATE、无 WHERE 的 UPDATE/DELETE、FLUSHALL 等）。
    /// 核心不可用时宁可多确认一次。
    async fn is_dangerous(&self, sql: &str) -> bool {
        match call("lang.classify", json!({"language": self.editor.language(), "text": sql})).await {
            Ok(v) => api::arr(&v, "statements").iter().any(|s| api::b(s, "dangerous") || api::b(s, "forbidden")),
            Err(_) => true,
        }
    }

    fn set_running(&self, on: bool) {
        self.running.set(on);
        self.run_btn.set_sensitive(!on);
        self.cancel_btn.set_sensitive(on);
        if on {
            util::clear_box(&self.body);
            let sp = util::spinner();
            sp.set_halign(gtk::Align::Center);
            sp.set_valign(gtk::Align::Center);
            sp.set_vexpand(true);
            sp.set_size_request(24, 24);
            self.body.append(&sp);
        }
    }

    fn cancel(&self) {
        let sid = self.sid.borrow().clone();
        if sid.is_empty() {
            return;
        }
        let server = self.server.clone();
        glib::spawn_future_local(async move {
            if let Err(e) = api::post(&server, &format!("/sessions/{}/cancel", api::enc(&sid)), json!({})).await {
                util::toast_error(&e.text());
            }
        });
    }

    pub async fn explain(&self) {
        let sql = self.editor.sql_to_run(false).await;
        if sql.trim().is_empty() {
            return;
        }
        match self.with_session("/explain", json!({"sql": sql, "text": sql})).await {
            Ok(v) => {
                // 核心把各数据库的计划统一成一棵树（§8.11）
                let language = ctx().driver(&self.server, &self.conn.driver).map(|d| d.language()).unwrap_or_else(|| format!("sql:{}", self.conn.driver));
                let parsed = call("explain.parse", json!({"language": language, "format": api::s(&v, "format"), "plan": v.get("result").cloned().unwrap_or(Value::Null)})).await;
                match parsed {
                    Ok(p) => self.show_explain(&p),
                    Err(e) => util::toast_error(&e.text()),
                }
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }

    async fn use_db(&self, db: &str) {
        self.db.replace(db.to_string());
        self.editor.set_completion_target(&self.server, &self.conn.id, "", db);
        let sid = self.sid.borrow().clone();
        if !sid.is_empty() {
            if let Err(e) = api::post(&self.server, &format!("/sessions/{}/use", api::enc(&sid)), json!({"db": db})).await {
                util::toast_error(&e.text());
            }
        }
        crate::app::refresh_tabs();
    }

    fn select_db_in_list(&self, db: &str) {
        let list = self.db_list.borrow().clone();
        if let Some(i) = list.iter().position(|d| d == db) {
            self.db_dd.set_selected(i as u32);
        }
    }

    // ---------- 事务 ----------

    fn render_tx(&self) {
        util::clear_box(&self.tx_box);
        if self.read_only.get() {
            return;
        }
        let me = self.me.borrow().clone();
        let mk = |label: &str, icon: &str, stmt: &'static str| {
            let b = util::button(Some(icon), label);
            b.add_css_class("flat");
            let me = me.clone();
            b.connect_clicked(move |_| {
                if let Some(p) = me.upgrade() {
                    glib::spawn_future_local(async move {
                        p.run(false, Some(stmt.to_string())).await;
                    });
                }
            });
            b
        };
        if self.in_tx.get() {
            self.tx_box.append(&util::badge(&tr("console.inTx"), "warning"));
            self.tx_box.append(&mk(&tr("console.commit"), "check", "COMMIT"));
            self.tx_box.append(&mk(&tr("console.rollback"), "rollback", "ROLLBACK"));
        } else {
            self.tx_box.append(&mk(&tr("console.begin"), "commit", "BEGIN"));
        }
    }

    // ---------- 结果 ----------

    fn show_empty(&self) {
        util::clear_box(&self.tabs_box);
        util::clear_box(&self.body);
        util::clear_box(&self.status);
        let e = util::empty_state("play", &tr("console.emptyHint"), "Ctrl+Enter · Ctrl+Shift+Enter");
        self.body.append(&e);
    }

    fn show_message(&self, text: &str, error: bool, stmt: &str) {
        util::clear_box(&self.body);
        let bx = util::vbox(8);
        util::margin(&bx, 12);
        if !stmt.is_empty() {
            let s = gtk::Label::new(Some(&if stmt.chars().count() > 400 { format!("{}…", stmt.chars().take(400).collect::<String>()) } else { stmt.to_string() }));
            s.add_css_class("lemi-mono");
            s.add_css_class("lemi-muted");
            s.set_xalign(0.0);
            s.set_wrap(true);
            s.set_selectable(true);
            bx.append(&s);
        }
        bx.append(&util::message_box(if error { "error" } else { "ok" }, text));
        self.body.append(&bx);
    }

    fn show_result(&self, i: usize) {
        self.active.set(i);
        let results = self.results.borrow().clone();
        // 结果标签
        util::clear_box(&self.tabs_box);
        let mut first: Option<gtk::ToggleButton> = None;
        let mut n_rows = 0;
        let mut n_exec = 0;
        for (k, r) in results.iter().enumerate() {
            let label = match r.kind.as_str() {
                "rows" | "doc" => {
                    n_rows += 1;
                    format!("{} {n_rows}", tr("console.result"))
                }
                "error" => tr("console.error"),
                _ => {
                    n_exec += 1;
                    format!("{} {n_exec}", tr("console.exec"))
                }
            };
            let b = gtk::ToggleButton::new();
            let bx = util::hbox(5);
            bx.append(&icons::image(if r.kind == "rows" { "table" } else if r.kind == "error" { "error" } else { "check" }, 13));
            bx.append(&gtk::Label::new(Some(&label)));
            b.set_child(Some(&bx));
            b.add_css_class("flat");
            if r.kind == "error" {
                b.add_css_class("lemi-danger");
            }
            if let Some(f) = &first {
                b.set_group(Some(f));
            } else {
                first = Some(b.clone());
            }
            b.set_active(k == i);
            let me = self.me.borrow().clone();
            b.connect_toggled(move |b| {
                if b.is_active() {
                    if let Some(p) = me.upgrade() {
                        p.show_body(k);
                    }
                }
            });
            self.tabs_box.append(&b);
        }
        self.show_body(i);
    }

    fn show_body(&self, i: usize) {
        self.active.set(i);
        util::clear_box(&self.body);
        util::clear_box(&self.status);
        self.grid.replace(None);
        self.changes.set(0);
        let Some(r) = self.results.borrow().get(i).cloned() else {
            self.show_empty();
            return;
        };
        match r.kind.as_str() {
            "rows" => {
                let grid = DataGrid::new();
                let language = ctx().driver(&self.server, &self.conn.driver).map(|d| d.language()).unwrap_or_else(|| format!("sql:{}", self.conn.driver));
                grid.set_context(&self.conn.driver, &language, &self.db.borrow(), r.editable.get("table").and_then(Value::as_str).unwrap_or(""));
                grid.set_data(&r.columns, r.rows.clone(), r.editable_ok(), r.editable_key());
                let me = self.me.borrow().clone();
                grid.connect_changed(move |n| {
                    if let Some(p) = me.upgrade() {
                        p.changes.set(n);
                        p.render_status();
                        crate::app::refresh_tabs();
                    }
                });
                let me = self.me.borrow().clone();
                grid.connect_submit(move || {
                    if let Some(p) = me.upgrade() {
                        glib::spawn_future_local(async move { p.submit().await });
                    }
                });
                let me = self.me.borrow().clone();
                grid.connect_open_table(move |db, table, w| {
                    if let Some(p) = me.upgrade() {
                        crate::features::table::open(&p.server, &p.conn, &db, &table, &json!({"where": w}), false);
                    }
                });
                self.body.append(&grid.root);
                self.grid.replace(Some(grid));
            }
            "doc" | "text" => {
                let text = if r.kind == "doc" { serde_json::to_string_pretty(&r.doc).unwrap_or_default() } else { r.text.clone() };
                let (sw, tv) = util::text_area(&text, true, 10);
                tv.set_editable(false);
                sw.set_vexpand(true);
                self.body.append(&sw);
            }
            "error" => self.show_message(&r.error, true, &r.statement),
            _ => {
                let mut t = trf!("console.affected", n = r.affected);
                if r.last_insert_id > 0 {
                    t.push_str(&format!(" · LAST_INSERT_ID = {}", r.last_insert_id));
                }
                self.show_message(&t, false, &r.statement);
            }
        }
        self.render_status();
    }

    fn render_status(&self) {
        util::clear_box(&self.status);
        let Some(r) = self.results.borrow().get(self.active.get()).cloned() else { return };
        if r.kind == "rows" {
            let n = self.grid.borrow().as_ref().map(|g| g.total()).unwrap_or(r.rows.len());
            self.status.append(&util::label(&format!("{n}{} {}", if r.has_more { "+" } else { "" }, tr("table.rows"))));
            if r.has_more {
                let more = gtk::Button::with_label(&tr("console.fetchMore"));
                more.add_css_class("flat");
                let me = self.me.borrow().clone();
                more.connect_clicked(move |_| {
                    if let Some(p) = me.upgrade() {
                        glib::spawn_future_local(async move { p.fetch_more().await });
                    }
                });
                self.status.append(&more);
            }
        }
        self.status.append(&util::muted_line(&format!("· {} ms", r.duration_ms)));
        if r.kind == "rows" && !r.editable_ok() && !r.editable_reason().is_empty() {
            let l = util::muted_line(&format!("· {}", r.editable_reason()));
            util::ellipsize(&l);
            self.status.append(&l);
        }
        self.status.append(&util::spacer());
        if r.kind == "rows" {
            let exp = util::icon_button("download", &tr("table.export"));
            let me = self.me.borrow().clone();
            let stmt = r.statement.clone();
            exp.connect_clicked(move |_| {
                if let Some(p) = me.upgrade() {
                    crate::features::dataio::export_dialog(&p.server, &p.conn, &p.db.borrow(), None, "", "", Some(&stmt));
                }
            });
            self.status.append(&exp);
        }
        if self.changes.get() > 0 {
            let sub = util::primary(&format!("{} {}", tr("table.submit"), self.changes.get()));
            let me = self.me.borrow().clone();
            sub.connect_clicked(move |_| {
                if let Some(p) = me.upgrade() {
                    glib::spawn_future_local(async move { p.submit().await });
                }
            });
            self.status.append(&sub);
        }
    }

    async fn fetch_more(&self) {
        match self.with_session("/fetch", json!({"n": 1000})).await {
            Ok(v) => {
                let rows: Vec<Vec<Value>> = serde_json::from_value(v.get("rows").cloned().unwrap_or(Value::Null)).unwrap_or_default();
                let more = api::b(&v, "has_more");
                {
                    let mut rs = self.results.borrow_mut();
                    if let Some(r) = rs.get_mut(self.active.get()) {
                        r.rows.extend(rows.clone());
                        r.has_more = more;
                    }
                }
                if let Some(g) = self.grid.borrow().as_ref() {
                    g.append_rows(rows);
                }
                self.render_status();
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }

    /// 提交结果表格里的改动（单表带主键的查询结果）。
    async fn submit(&self) {
        let Some(grid) = self.grid.borrow().clone() else { return };
        let Some(r) = self.results.borrow().get(self.active.get()).cloned() else { return };
        if !r.editable_ok() || grid.change_count() == 0 {
            return;
        }
        let mut body = match grid.build_changes().await {
            Ok(c) => c,
            Err(e) => {
                util::toast_error(&e.text());
                return;
            }
        };
        // 结果来自哪个库以查询结果的 editable 为准（控制台可能切换过库）
        if let Some(db) = r.editable.get("db").and_then(Value::as_str).filter(|d| !d.is_empty()) {
            body["db"] = json!(db);
        }
        body["session"] = json!(*self.sid.borrow());
        match api::post(&self.server, &format!("/connections/{}/data/apply", api::enc(&self.conn.id)), body).await {
            Ok(a) => {
                let failed = a.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
                if failed >= 0 {
                    util::toast_error(&trf!("table.applyFailed", n = failed + 1, err = api::s(&a, "error")));
                    return;
                }
                util::toast_ok(&trf!("table.applied", n = api::i(&a, "applied")));
                self.run(false, Some(r.statement.clone())).await;
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }

    /// 执行计划：树形（节点、访问方式、警告、统计）与原始内容两种视图（同网页版 ExplainTree）。
    fn show_explain(&self, v: &Value) {
        util::clear_box(&self.tabs_box);
        util::clear_box(&self.body);
        util::clear_box(&self.status);
        let nodes = api::arr(v, "nodes").to_vec();
        let raw = api::s(v, "raw").to_string();
        let seg = util::Segmented::new(&[("tree", &tr("explain.tree")), ("raw", &tr("explain.raw"))], if nodes.is_empty() { "raw" } else { "tree" });
        seg.widget.set_margin_start(8);
        seg.widget.set_margin_top(2);
        seg.widget.set_margin_bottom(2);
        let title = util::label(&tr("console.explain"));
        title.add_css_class("lemi-heading");
        title.set_margin_start(8);
        self.tabs_box.append(&title);
        self.tabs_box.append(&seg.widget);
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        // 树形
        let tree = util::vbox(0);
        tree.set_margin_top(4);
        tree.set_margin_bottom(12);
        for n in &nodes {
            let depth = api::i(n, "depth").max(0) as i32;
            let row = util::vbox(2);
            row.add_css_class("lemi-explain-row");
            row.set_margin_start(12 + depth * 18);
            row.set_margin_end(12);
            let main = util::hbox(8);
            let kind = api::s(n, "kind");
            let icon = match kind {
                "table" => "table",
                "query_block" => "code",
                "step" => "chevron-right",
                _ => "explain",
            };
            let ic = icons::image(icon, 14);
            ic.add_css_class("lemi-muted");
            main.append(&ic);
            let label = util::label(api::s(n, "label"));
            label.add_css_class("lemi-bold");
            if kind == "table" || kind == "step" {
                label.add_css_class("lemi-mono");
            }
            label.set_selectable(true);
            label.set_wrap(true);
            label.set_wrap_mode(gtk::pango::WrapMode::WordChar);
            main.append(&label);
            let access = api::s(n, "access");
            if !access.is_empty() {
                let kind = match access {
                    "ALL" => "danger",
                    "index" => "warning",
                    _ => "",
                };
                main.append(&util::badge(access, kind));
            }
            let warns: Vec<String> = n.get("warnings").and_then(Value::as_array).map(|a| a.iter().filter_map(|w| w.as_str().map(String::from)).collect()).unwrap_or_else(|| {
                let w = api::s(n, "warning");
                if w.is_empty() { vec![] } else { vec![w.to_string()] }
            });
            for w in &warns {
                main.append(&util::badge(&tr(&format!("explain.warn.{w}")), "danger"));
            }
            let mut stats: Vec<String> = Vec::new();
            for st in api::arr(n, "stats") {
                let Some(pair) = st.as_array() else { continue };
                let k = pair.first().and_then(Value::as_str).unwrap_or("");
                let val = pair.get(1).map(crate::core::model::value_text).unwrap_or_default();
                let key = format!("explain.stat.{k}");
                let name = if crate::core::strings::has(&key) { tr(&key) } else { k.to_string() };
                stats.push(format!("{name} {val}"));
            }
            if !stats.is_empty() {
                let l = util::muted_line(&stats.join("   "));
                l.add_css_class("lemi-small");
                main.append(&l);
            }
            row.append(&main);
            let detail = api::s(n, "detail");
            if !detail.is_empty() {
                let d = util::muted(detail);
                d.add_css_class("lemi-mono");
                d.add_css_class("lemi-small");
                d.set_selectable(true);
                d.set_margin_start(22);
                row.append(&d);
            }
            tree.append(&row);
        }
        if nodes.is_empty() {
            tree.append(&util::empty_state("explain", "", &tr("common.empty")));
        }
        let tsw = gtk::ScrolledWindow::new();
        tsw.set_child(Some(&tree));
        stack.add_named(&tsw, Some("tree"));
        // 原始
        let (rsw, rtv) = util::text_area(&raw, true, 10);
        rtv.set_editable(false);
        rsw.set_vexpand(true);
        stack.add_named(&rsw, Some("raw"));
        stack.set_visible_child_name(&seg.value());
        {
            let stack = stack.clone();
            seg.connect_changed(move |m| stack.set_visible_child_name(m));
        }
        self.body.append(&stack);
    }

    // ---------- 历史与收藏 ----------

    fn fill_history(self: &Rc<Self>, pop: &gtk::Popover) {
        let bx = util::vbox(6);
        util::margin(&bx, 6);
        let search = gtk::SearchEntry::new();
        bx.append(&search);
        let list = util::vbox(2);
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&list));
        sw.set_min_content_width(420);
        sw.set_min_content_height(320);
        bx.append(&sw);
        pop.set_child(Some(&bx));
        let me = Rc::downgrade(self);
        let load = {
            let list = list.clone();
            let pop = pop.clone();
            move |q: String| {
                let Some(p) = me.upgrade() else { return };
                let list = list.clone();
                let pop = pop.clone();
                glib::spawn_future_local(async move {
                    let r = api::get_q(&p.server, &format!("/connections/{}/history", api::enc(&p.conn.id)), json!({"q": q, "limit": "100"})).await;
                    util::clear_box(&list);
                    match r {
                        Ok(v) => {
                            let items = api::arr(&v, "history");
                            if items.is_empty() {
                                list.append(&util::muted(&tr("common.empty")));
                            }
                            for h in items {
                                let sql = api::s(h, "sql").to_string();
                                let b = gtk::Button::new();
                                b.add_css_class("flat");
                                let col = util::vbox(2);
                                let one: String = sql.split_whitespace().collect::<Vec<_>>().join(" ");
                                let l = util::label(&one.chars().take(200).collect::<String>());
                                l.add_css_class("lemi-mono");
                                util::ellipsize(&l);
                                col.append(&l);
                                let meta = format!(
                                    "{} · {} ms{}",
                                    util::format_time(api::i(h, "at")),
                                    api::i(h, "duration_ms"),
                                    if api::b(h, "ok") { String::new() } else { format!(" · {}", api::s(h, "error")) }
                                );
                                let m = util::muted(&meta);
                                m.add_css_class("lemi-small");
                                util::ellipsize(&m);
                                col.append(&m);
                                b.set_child(Some(&col));
                                let pp = p.clone();
                                let pop = pop.clone();
                                b.connect_clicked(move |_| {
                                    pp.insert_sql(&sql);
                                    pop.popdown();
                                });
                                list.append(&b);
                            }
                        }
                        Err(e) => list.append(&util::message_box("error", &e.text())),
                    }
                });
            }
        };
        load(String::new());
        search.connect_search_changed(move |e| load(e.text().to_string()));
    }

    fn fill_saved(self: &Rc<Self>, pop: &gtk::Popover) {
        let bx = util::vbox(6);
        util::margin(&bx, 6);
        let save_btn = util::button(Some("star"), &tr("linux.console.saveCurrent"));
        save_btn.set_halign(gtk::Align::Start);
        bx.append(&save_btn);
        let list = util::vbox(2);
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&list));
        sw.set_min_content_width(380);
        sw.set_min_content_height(280);
        bx.append(&sw);
        pop.set_child(Some(&bx));
        let ws = ctx().conn_workspace(&self.server, &self.conn.id).unwrap_or_else(|| self.conn.workspace_id.clone());
        {
            let me = Rc::downgrade(self);
            let ws = ws.clone();
            let pop = pop.clone();
            save_btn.connect_clicked(move |_| {
                let Some(p) = me.upgrade() else { return };
                let ws = ws.clone();
                pop.popdown();
                glib::spawn_future_local(async move {
                    let sql = p.editor.selected_text().unwrap_or_else(|| p.editor.text());
                    if sql.trim().is_empty() {
                        return;
                    }
                    let Some(name) = dialogs::prompt(None, &tr("linux.console.saveCurrent"), &tr("common.name"), "").await else { return };
                    let body = json!({"name": name, "sql": sql, "connection_id": p.conn.id, "folder": "", "shared": false});
                    match api::post(&p.server, &format!("/workspaces/{}/saved-queries", api::enc(&ws)), body).await {
                        Ok(_) => util::toast_ok(&tr("common.saved")),
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            });
        }
        let me = Rc::downgrade(self);
        let pop = pop.clone();
        glib::spawn_future_local(async move {
            let Some(p) = me.upgrade() else { return };
            match api::get(&p.server, &format!("/workspaces/{}/saved-queries", api::enc(&ws))).await {
                Ok(v) => {
                    let items = api::arr(&v, "queries");
                    if items.is_empty() {
                        list.append(&util::muted(&tr("common.empty")));
                    }
                    for q in items {
                        let row = util::hbox(4);
                        let b = gtk::Button::new();
                        b.add_css_class("flat");
                        b.set_hexpand(true);
                        let col = util::vbox(1);
                        col.append(&util::label(api::s(q, "name")));
                        let s = util::muted(&api::s(q, "sql").split_whitespace().collect::<Vec<_>>().join(" "));
                        s.add_css_class("lemi-small");
                        s.add_css_class("lemi-mono");
                        util::ellipsize(&s);
                        col.append(&s);
                        b.set_child(Some(&col));
                        let sql = api::s(q, "sql").to_string();
                        let pp = p.clone();
                        let pop2 = pop.clone();
                        b.connect_clicked(move |_| {
                            pp.insert_sql(&sql);
                            pop2.popdown();
                        });
                        row.append(&b);
                        let del = util::icon_button("trash", &tr("common.delete"));
                        let id = api::s(q, "id").to_string();
                        let pp = p.clone();
                        let ws2 = ws.clone();
                        let row2 = row.clone();
                        del.connect_clicked(move |_| {
                            let pp = pp.clone();
                            let id = id.clone();
                            let ws2 = ws2.clone();
                            let row2 = row2.clone();
                            glib::spawn_future_local(async move {
                                match api::del(&pp.server, &format!("/workspaces/{}/saved-queries/{}", api::enc(&ws2), api::enc(&id))).await {
                                    Ok(_) => row2.set_visible(false),
                                    Err(e) => util::toast_error(&e.text()),
                                }
                            });
                        });
                        row.append(&del);
                        list.append(&row);
                    }
                }
                Err(e) => list.append(&util::message_box("error", &e.text())),
            }
        });
    }

    fn insert_sql(&self, sql: &str) {
        let b = &self.editor.buffer;
        let mut it = b.iter_at_mark(&b.get_insert());
        if self.editor.text().trim().is_empty() {
            self.editor.replace_all_text(sql);
        } else {
            b.insert(&mut it, &format!("\n{sql}\n"));
        }
        self.editor.grab_focus();
    }

    fn save_file(self: &Rc<Self>, save_as: bool) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let current = me.file.borrow().clone();
            let path = match (current, save_as) {
                (Some(p), false) => Some(p),
                _ => dialogs::save_file(None, &tr("menu.save_as"), &format!("{}.sql", me.conn.name), &[("SQL", &["*.sql"])]).await,
            };
            let Some(path) = path else { return };
            match call("file.write_text", json!({"path": path.to_string_lossy(), "text": me.editor.text()})).await {
                Ok(_) => {
                    me.title.replace(path.file_name().map(|n| n.to_string_lossy().to_string()).unwrap_or_default());
                    me.file.replace(Some(path));
                    util::toast_ok(&tr("common.saved"));
                    crate::app::refresh_tabs();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    // ---------- 智能体 ----------

    /// workspace_run_sql：填入 SQL 并执行全部语句。
    pub async fn tool_run(self: &Rc<Self>, sql: &str) -> Value {
        self.wait_ready().await;
        self.editor.replace_all_text(sql);
        let Some(results) = self.run(true, Some(sql.to_string())).await else {
            return json!({"error": tr("wstools.busy")});
        };
        json!({
            "tab_id": "", "title": self.title(), "connection_id": self.conn.id, "db": *self.db.borrow(), "in_tx": self.in_tx.get(),
            "results": results.iter().map(|r| json!({
                "kind": r.kind, "statement": r.statement, "columns": r.columns.iter().map(|c| c.name.clone()).collect::<Vec<_>>(),
                "rows_loaded": r.rows.len(), "affected": r.affected, "error": if r.error.is_empty() { Value::Null } else { json!(r.error) },
                "duration_ms": r.duration_ms,
                "sample": r.rows.iter().take(20).map(|row| row.iter().map(|v| sample_text(Some(v))).collect::<Vec<_>>()).collect::<Vec<_>>(),
            })).collect::<Vec<_>>(),
        })
    }
}

impl TabPage for ConsolePage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "console"
    }
    fn title(&self) -> String {
        let t = self.title.borrow().clone();
        if !t.is_empty() {
            return t;
        }
        let db = self.db.borrow().clone();
        if db.is_empty() {
            self.conn.name.clone()
        } else {
            format!("{} · {db}", self.conn.name)
        }
    }
    fn icon(&self) -> &'static str {
        "terminal"
    }
    fn server(&self) -> String {
        self.server.clone()
    }
    fn conn_id(&self) -> String {
        self.conn.id.clone()
    }
    fn db(&self) -> String {
        self.db.borrow().clone()
    }
    fn is_prod(&self) -> bool {
        self.conn.is_prod()
    }
    fn dirty(&self) -> bool {
        self.changes.get() > 0
    }
    fn busy_reason(&self) -> Option<String> {
        if self.in_tx.get() {
            Some(tr("console.inTx"))
        } else if self.running.get() {
            Some(tr("agent.working"))
        } else {
            None
        }
    }
    fn on_close(&self) {
        let sid = self.sid.borrow().clone();
        if self.running.get() {
            rpc().cancel(self.exec_req.get());
        }
        if !sid.is_empty() {
            let server = self.server.clone();
            glib::spawn_future_local(async move {
                let _ = api::del(&server, &format!("/sessions/{}", api::enc(&sid))).await;
            });
        }
    }
    fn on_activate(&self) {
        self.editor.grab_focus();
    }
    fn shortcut(&self, name: &str) -> bool {
        match name {
            "save" => {
                if let Some(me) = self.me.borrow().upgrade() {
                    if self.changes.get() > 0 {
                        glib::spawn_future_local(async move { me.submit().await });
                    } else {
                        me.save_file(false);
                    }
                }
                true
            }
            _ => false,
        }
    }
    fn persist(&self) -> Value {
        json!({"kind": "console", "server": self.server, "connection_id": self.conn.id, "db": *self.db.borrow(), "sql": self.editor.text()})
    }
    fn read_state(&self, max_rows: usize) -> Value {
        let results = self.results.borrow();
        let shown = results.iter().find(|r| r.kind == "rows");
        json!({
            "kind": "console", "title": self.title(), "connection_id": self.conn.id, "db": *self.db.borrow(), "sql": self.editor.text(), "in_tx": self.in_tx.get(),
            "table": Value::Null, "where": Value::Null, "order_by": Value::Null,
            "results": results.iter().map(|r| json!({"kind": r.kind, "statement": r.statement, "columns": r.columns.iter().map(|c| c.name.clone()).collect::<Vec<_>>(), "rows_loaded": r.rows.len(), "affected": r.affected, "error": if r.error.is_empty() { Value::Null } else { json!(r.error) }})).collect::<Vec<_>>(),
            "selection": self.grid.borrow().as_ref().map(|g| g.selection_info()).unwrap_or(Value::Null),
            "visible_rows_sample": {
                "columns": shown.map(|r| r.columns.iter().map(|c| c.name.clone()).collect::<Vec<_>>()).unwrap_or_default(),
                "rows": shown.map(|r| r.rows.iter().take(max_rows).map(|row| row.iter().map(|v| sample_text(Some(v))).collect::<Vec<_>>()).collect::<Vec<_>>()).unwrap_or_default(),
            },
            "total_loaded": results.iter().map(|r| r.rows.len()).sum::<usize>(),
        })
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}
