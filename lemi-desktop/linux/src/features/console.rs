//! 控制台（与网页版 ConsoleView 一致）：编辑器 + 服务端会话（手动事务、取消、续取）+ 多结果标签，
//! 结果用数据表格显示（单表带主键时可以直接改）。执行全部 / 当前语句 / 选中，EXPLAIN 树，查询历史与收藏，
//! 打开 / 保存 .sql 文件。语言按连接驱动的查询语言（SQL、mongo、redis、es…），「执行当前语句」按核心的 lang.statement_at
//! 切分（ES 的 Dev Tools 格式按请求块）。
//! 执行前按核心 lang.classify 分类：禁止的语句一律不执行（结果区写明原因）；需要确认的语句非 SQL 语言在任何环境都确认
//! （连同查询语言登记的 danger 原因），SQL 只在生产库确认危险语句。
//! 文档类结果（model = document）可切换「表格 / JSON / 树」，命令结果（kind = doc）用 JSON 查看器；非关系库的行菜单有
//! 「查看整篇文档」与驱动登记的行菜单。PostgreSQL 连接开了「显示全部数据库」时工具栏有数据库下拉（换数据库开新会话）。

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
use crate::features::drivers::hosts::docview::{self, DocResultView};
use crate::features::drivers::hosts::{json::JsonView, nav};
use crate::features::drivers::{self, MenuItem, RowCtx};
use crate::trf;
use crate::widgets::grid::{cells, sample_text, DataGrid};
use crate::widgets::sql_editor::{SqlEditor, Utf16Map};
use crate::widgets::{dialogs, util};

pub struct ConsolePage {
    pub root: gtk::Box,
    server: String,
    conn: Conn,
    /// 数据库（只有 PostgreSQL 有 catalog 层；空 = 连接设置的默认数据库）
    catalog: RefCell<String>,
    /// 会话所在的数据库（catalog 为空时由服务端给出默认数据库的名字）
    session_catalog: RefCell<String>,
    catalogs: RefCell<Vec<String>>,
    cat_dd: gtk::DropDown,
    /// 查询语言（sql:mysql、mongo、redis、es…）
    language: String,
    relational: bool,
    /// 文档类结果的视图：table / json / tree（标签记住用户的选择）
    doc_view: RefCell<String>,
    view: RefCell<Option<Rc<DocResultView>>>,
    json_views: RefCell<Vec<Rc<JsonView>>>,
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
    /// 正在换下拉的选项（set_model 会把选中项改成第一项并发通知，这时不算用户切换）
    filling: Cell<bool>,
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

/// 在某个数据库（catalog，只有 PostgreSQL 用）里打开控制台。
pub fn open_cat(server: &str, conn: &Conn, catalog: &str, db: &str, sql: &str, from_ai: bool) -> Option<Rc<ConsolePage>> {
    open_full(server, conn, catalog, db, sql, from_ai, "", false, "")
}

/// 恢复上次打开的控制台（`persist()` 的内容）。
pub fn open_persisted(server: &str, conn: &Conn, t: &Value) -> Option<Rc<ConsolePage>> {
    open_full(server, conn, api::s(t, "catalog"), api::s(t, "db"), api::s(t, "sql"), false, "", false, api::s(t, "doc_view"))
}

pub fn open_ex(server: &str, conn: &Conn, db: &str, sql: &str, from_ai: bool, title: &str, autorun: bool) -> Option<Rc<ConsolePage>> {
    open_full(server, conn, "", db, sql, from_ai, title, autorun, "")
}

#[allow(clippy::too_many_arguments)]
fn open_full(server: &str, conn: &Conn, catalog: &str, db: &str, sql: &str, from_ai: bool, title: &str, autorun: bool, doc_view: &str) -> Option<Rc<ConsolePage>> {
    let wb = crate::app::workbench()?;
    // 有 catalog 层的驱动（PostgreSQL）里连接设置的 database 是数据库而不是模式：误当作库传进来时清掉
    let db = if nav::has_catalogs(server, conn) && catalog.is_empty() && !db.is_empty() && db == conn.default_db() { "" } else { db };
    let page = ConsolePage::new(server, conn, catalog, db, sql, title);
    if !doc_view.is_empty() {
        page.doc_view.replace(doc_view.to_string());
    }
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
    pub fn new(server: &str, conn: &Conn, catalog: &str, db: &str, sql: &str, title: &str) -> Rc<Self> {
        let language = nav::language_of(server, conn);
        let relational = nav::is_relational(server, conn);
        let editor = SqlEditor::new(&language, true);
        editor.set_text(sql);
        editor.set_completion_target(server, &conn.id, catalog, db);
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
        db_dd.set_visible(false);
        // 数据库（catalog）下拉：PostgreSQL 设置了「显示全部数据库」时，换数据库会开新的会话
        let cat_dd = gtk::DropDown::from_strings(&[]);
        cat_dd.set_tooltip_text(Some(&tr("console.catalog")));
        cat_dd.set_visible(false);
        let tx_box = util::hbox(4);
        // 驱动描述里的控制台能力：没有执行计划 / 事务的语言不显示对应按钮
        let console_info = ctx().driver(server, &conn.driver).and_then(|d| d.console);
        explain.set_visible(console_info.as_ref().map(|c| c.explain).unwrap_or(true));
        tx_box.set_visible(console_info.as_ref().map(|c| c.transactions).unwrap_or(true));
        for w in [run_btn.upcast_ref::<gtk::Widget>(), run_all.upcast_ref(), cancel_btn.upcast_ref(), explain.upcast_ref(), format.upcast_ref()] {
            bar.append(w);
        }
        bar.append(&gtk::Separator::new(gtk::Orientation::Vertical));
        bar.append(&cat_dd);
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
            catalog: RefCell::new(catalog.to_string()),
            session_catalog: RefCell::new(String::new()),
            catalogs: RefCell::new(Vec::new()),
            cat_dd: cat_dd.clone(),
            language: language.clone(),
            relational,
            doc_view: RefCell::new(docview::default_view(&language)),
            view: RefCell::new(None),
            json_views: RefCell::new(Vec::new()),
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
            filling: Cell::new(false),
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
            if p.filling.get() {
                return;
            }
            let list = p.db_list.borrow().clone();
            let Some(name) = list.get(dd.selected() as usize).cloned() else { return };
            if name != *p.db.borrow() {
                glib::spawn_future_local(async move { p.use_db(&name).await });
            }
        });
        let w = Rc::downgrade(&page);
        cat_dd.connect_selected_notify(move |dd| {
            let Some(p) = w.upgrade() else { return };
            if p.filling.get() {
                return;
            }
            let list = p.catalogs.borrow().clone();
            let Some(cat) = list.get(dd.selected() as usize).cloned() else { return };
            if cat != p.current_catalog() {
                glib::spawn_future_local(async move { p.switch_catalog(&cat).await });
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

    /// 库下拉：关系库取 /databases（PostgreSQL 是当前数据库里的模式），其他按对象树根层的库；
    /// 有 catalog 层且连接设置了「显示全部数据库」时另有数据库下拉（对象树根层的 catalog 节点）。
    async fn load_dbs(&self) {
        let catalog = self.catalog.borrow().clone();
        let mut q = json!({});
        if !catalog.is_empty() {
            q["catalog"] = json!(catalog);
        }
        let names: Option<Vec<String>> = if self.relational {
            api::get_q(&self.server, &format!("/connections/{}/databases", api::enc(&self.conn.id)), q.clone())
                .await
                .ok()
                .map(|v| api::arr(&v, "databases").iter().map(|d| api::s(d, "name").to_string()).collect())
        } else {
            let mut nq = json!({"path": "[]"});
            if !catalog.is_empty() {
                nq["catalog"] = json!(catalog);
            }
            api::get_q(&self.server, &format!("/connections/{}/nav", api::enc(&self.conn.id)), nq)
                .await
                .ok()
                .map(|v| api::arr(&v, "nodes").iter().filter(|n| api::s(n, "kind") == "database").map(|n| { let d = nav::ref_of(n, "db"); if d.is_empty() { api::s(n, "name").to_string() } else { d } }).collect())
        };
        if let Some(found) = names {
            let mut list: Vec<String> = vec![String::new()];
            list.extend(found);
            if self.db.borrow().is_empty() && self.conn.driver == "sqlite" {
                self.db.replace("main".into());
            }
            let labels: Vec<String> = list.iter().map(|d| if d.is_empty() { tr("console.noDb") } else { nav::db_label(&self.conn, d) }).collect();
            let model = gtk::StringList::new(&labels.iter().map(String::as_str).collect::<Vec<_>>());
            self.filling.set(true);
            self.db_list.replace(list.clone());
            self.db_dd.set_model(Some(&model));
            let cur = self.db.borrow().clone();
            if let Some(i) = list.iter().position(|d| *d == cur) {
                self.db_dd.set_selected(i as u32);
            }
            self.filling.set(false);
            self.db_dd.set_visible(list.len() > 2);
        }
        if self.relational && nav::has_catalogs(&self.server, &self.conn) && self.conn.params.get("show_all_databases").and_then(Value::as_bool).unwrap_or(false) {
            let r = api::get_q(&self.server, &format!("/connections/{}/nav", api::enc(&self.conn.id)), json!({"path": "[]"})).await;
            let cats: Vec<String> = r
                .map(|v| api::arr(&v, "nodes").iter().filter(|n| api::s(n, "kind") == "catalog").map(|n| { let c = nav::ref_of(n, "catalog"); if c.is_empty() { api::s(n, "name").to_string() } else { c } }).collect())
                .unwrap_or_default();
            let cur = self.current_catalog();
            let model = gtk::StringList::new(&cats.iter().map(String::as_str).collect::<Vec<_>>());
            self.filling.set(true);
            self.catalogs.replace(cats.clone());
            self.cat_dd.set_model(Some(&model));
            if let Some(i) = cats.iter().position(|c| *c == cur) {
                self.cat_dd.set_selected(i as u32);
            }
            self.filling.set(false);
            self.cat_dd.set_visible(cats.len() > 1);
        }
    }

    /// 当前的数据库（catalog）：标签指定的，否则会话所在的默认数据库。
    fn current_catalog(&self) -> String {
        let c = self.catalog.borrow().clone();
        if !c.is_empty() {
            return c;
        }
        let s = self.session_catalog.borrow().clone();
        if !s.is_empty() {
            return s;
        }
        self.conn.params.get("database").and_then(Value::as_str).unwrap_or("").to_string()
    }

    /// 换数据库（catalog）：结束当前会话（未提交的事务先确认，结束会话会回滚），之后的语句在新数据库的会话里执行。
    async fn switch_catalog(&self, cat: &str) {
        if self.in_tx.get() && !dialogs::confirm(None, &tr("console.switchCatalogTitle"), &tr("console.switchCatalogHint"), &tr("common.confirm"), true).await {
            // 下拉退回原来的数据库
            let cur = self.current_catalog();
            if let Some(i) = self.catalogs.borrow().iter().position(|c| *c == cur) {
                self.cat_dd.set_selected(i as u32);
            }
            return;
        }
        let sid = self.sid.borrow().clone();
        if !sid.is_empty() {
            let server = self.server.clone();
            glib::spawn_future_local(async move {
                let _ = api::del(&server, &format!("/sessions/{}", api::enc(&sid))).await;
            });
        }
        self.sid.replace(String::new());
        self.in_tx.set(false);
        self.render_tx();
        self.catalog.replace(cat.to_string());
        self.session_catalog.replace(String::new());
        self.db.replace(String::new());
        self.editor.set_completion_target(&self.server, &self.conn.id, cat, "");
        self.load_dbs().await;
        crate::app::refresh_tabs();
    }

    async fn open_session(&self) -> Result<(), RpcError> {
        // 连接池满时内核会一直等空闲连接：30 秒还开不出来就报超时，不让标签一直转
        let mut body = json!({"db": *self.db.borrow()});
        let catalog = self.catalog.borrow().clone();
        if !catalog.is_empty() {
            body["catalog"] = json!(catalog);
        }
        let r = api::post_timeout(&self.server, &format!("/connections/{}/sessions", api::enc(&self.conn.id)), body, 30_000).await?;
        self.sid.replace(api::s(&r, "id").to_string());
        self.read_only.set(api::b(&r, "read_only"));
        self.in_tx.set(false);
        self.session_catalog.replace(api::s(&r, "catalog").to_string());
        let d = api::s(&r, "database").to_string();
        if !d.is_empty() && self.db.borrow().is_empty() {
            self.db.replace(d.clone());
            self.select_db_in_list(&d);
        }
        self.editor.set_completion_target(&self.server, &self.conn.id, &catalog, &self.db.borrow());
        crate::app::refresh_tabs();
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
        let parent = util::root_window(&self.root);
        match precheck(parent.as_ref(), &self.server, &self.conn, &self.editor.language(), &sql).await {
            Precheck::Cancel => return None,
            Precheck::Forbidden { statement, reason } => {
                // 不发给服务器（服务端也会拒绝）：结果区写明原因
                let results = vec![QueryResult { statement, kind: "error".into(), error: trf!("linux.drivers.forbidden", reason = reason), ..Default::default() }];
                self.results.replace(results.clone());
                self.show_result(0);
                return Some(results);
            }
            Precheck::Go => {}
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
        let first = results.iter().position(|x| matches!(x.kind.as_str(), "rows" | "error" | "doc" | "text")).unwrap_or(0);
        self.results.replace(results.clone());
        self.render_tx();
        self.show_result(first);
        crate::app::refresh_tabs();
        Some(results)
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
                let parsed = call("explain.parse", json!({"language": self.language, "format": api::s(&v, "format"), "plan": v.get("result").cloned().unwrap_or(Value::Null)})).await;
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
        self.editor.set_completion_target(&self.server, &self.conn.id, &self.catalog.borrow(), db);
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
                "rows" | "doc" | "text" => {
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
            let icon = match r.kind.as_str() {
                "rows" => "table",
                "error" => "error",
                "doc" => "code",
                "text" => "text",
                _ => "check",
            };
            bx.append(&icons::image(icon, 13));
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
        self.view.replace(None);
        self.json_views.borrow_mut().clear();
        self.changes.set(0);
        let Some(r) = self.results.borrow().get(i).cloned() else {
            self.show_empty();
            return;
        };
        match r.kind.as_str() {
            "rows" => {
                let grid = DataGrid::new();
                grid.set_context(&self.conn.driver, &self.language, &self.db.borrow(), r.editable.get("table").and_then(Value::as_str).unwrap_or(""));
                // 数据模型：结果带的优先（文档结果），否则按连接的驱动
                let model = if !r.model.is_empty() { r.model.clone() } else if self.relational { String::new() } else { nav::model_of(&self.server, &self.conn) };
                grid.set_data_model(&model);
                grid.set_data(&r.columns, r.rows.clone(), r.editable_ok(), r.editable_key());
                if !self.relational {
                    let me = self.me.borrow().clone();
                    grid.set_extra_menu(Rc::new(move |row| me.upgrade().map(|p| p.row_menu(i, row)).unwrap_or_default()));
                }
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
                        let mut params = json!({"where": w});
                        let cat = p.catalog.borrow().clone();
                        if !cat.is_empty() {
                            params["catalog"] = json!(cat);
                        }
                        crate::features::table::open(&p.server, &p.conn, &db, &table, &params, false);
                    }
                });
                // 文档结果：表格 / JSON / 树（默认视图按查询语言，用户的选择按标签记住）
                let view = DocResultView::new(grid.clone(), &self.doc_view.borrow());
                view.set_document(r.model == "document");
                let me = self.me.borrow().clone();
                view.connect_mode_changed(move |m| {
                    if let Some(p) = me.upgrade() {
                        p.doc_view.replace(m.to_string());
                    }
                });
                self.body.append(&view.root);
                self.grid.replace(Some(grid));
                self.view.replace(Some(view));
            }
            "doc" => {
                // 命令返回的 JSON（Mongo 命令结果、ES 响应、Redis 复杂回复）
                let v = JsonView::new(r.doc.clone(), "tree", 1);
                v.root.set_vexpand(true);
                self.body.append(&v.root);
                self.json_views.borrow_mut().push(v);
            }
            "text" => {
                let (sw, tv) = util::text_area(&r.text, true, 10);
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
                    let o = crate::features::dataio::ExportOpts { catalog: p.catalog.borrow().clone(), db: p.db.borrow().clone(), text: Some(stmt.clone()), ..Default::default() };
                    crate::features::dataio::export_dialog_ex(&p.server, &p.conn, o);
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
                if let Some(v) = self.view.borrow().as_ref() {
                    v.data_changed();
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
        let catalog = self.catalog.borrow().clone();
        if !catalog.is_empty() {
            body["catalog"] = json!(catalog);
        }
        match api::post(&self.server, &format!("/connections/{}/data/apply", api::enc(&self.conn.id)), body).await {
            Ok(a) => {
                let failed = a.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
                if failed >= 0 {
                    // 非关系库不能保证事务时 atomic = false：前面几处已经生效、不会撤销，重新执行显示真实数据
                    let atomic = a.get("atomic").and_then(Value::as_bool).unwrap_or(true);
                    let applied = api::i(&a, "applied");
                    if !atomic && applied > 0 {
                        util::toast_error(&trf!("table.applyFailedPartial", n = failed + 1, applied = applied, err = api::s(&a, "error")));
                        self.run(false, Some(r.statement.clone())).await;
                    } else {
                        util::toast_error(&trf!(if atomic { "table.applyFailed" } else { "table.applyFailedNone" }, n = failed + 1, err = api::s(&a, "error")));
                    }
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

impl ConsolePage {
    /// 最后一个返回行的结果（服务端的整篇文档只认当前结果集）。
    fn last_rows_result(&self) -> Option<usize> {
        self.results.borrow().iter().rposition(|r| r.kind == "rows")
    }

    /// 非关系库结果行的右键追加项：查看整篇文档、驱动登记的行菜单（RowCtx）。
    fn row_menu(self: &Rc<Self>, idx: usize, row: usize) -> Vec<MenuItem> {
        let Some(r) = self.results.borrow().get(idx).cloned() else { return Vec::new() };
        if r.kind != "rows" || row >= r.rows.len() {
            return Vec::new();
        }
        let mut items = Vec::new();
        let current = self.last_rows_result() == Some(idx);
        if r.model == "document" && current {
            let w = Rc::downgrade(self);
            items.push(MenuItem::new(&tr("console.viewDocument"), "code", move || {
                if let Some(p) = w.upgrade() {
                    glib::spawn_future_local(async move { p.show_document(row).await });
                }
            }));
        }
        let Some(hook) = drivers::get(&self.conn.driver).and_then(|d| d.row_menu.clone()) else { return items };
        let cells_map: serde_json::Map<String, Value> = r.columns.iter().enumerate().map(|(i, c)| (c.name.clone(), r.rows[row].get(i).cloned().unwrap_or(Value::Null))).collect();
        let db = r.editable.get("db").and_then(Value::as_str).filter(|d| !d.is_empty()).map(String::from).unwrap_or_else(|| self.db.borrow().clone());
        let me = Rc::downgrade(self);
        let full_document: Rc<dyn Fn() -> drivers::DocFuture> = {
            let me = me.clone();
            Rc::new(move || {
                let me = me.clone();
                Box::pin(async move {
                    let p = me.upgrade()?;
                    if !current {
                        return None;
                    }
                    p.fetch_document(row).await.ok()
                })
            })
        };
        let stmt = r.statement.clone();
        let reload: Rc<dyn Fn()> = Rc::new(move || {
            if let Some(p) = me.upgrade() {
                let stmt = stmt.clone();
                glib::spawn_future_local(async move {
                    p.run(false, Some(stmt)).await;
                });
            }
        });
        let ctx = RowCtx {
            server: self.server.clone(),
            conn: self.conn.clone(),
            catalog: self.catalog.borrow().clone(),
            db,
            table: r.editable.get("table").and_then(Value::as_str).unwrap_or("").to_string(),
            row: cells_map,
            key_cols: r.editable_key(),
            editable: r.editable_ok() && !self.read_only.get(),
            full_document,
            reload,
        };
        items.extend(hook(&ctx));
        items
    }

    /// 当前结果集第 row 行的整篇文档（GET /sessions/{sid}/document，还原成普通 JSON）。
    async fn fetch_document(&self, row: usize) -> Result<Value, RpcError> {
        let sid = self.sid.borrow().clone();
        let v = api::get_q(&self.server, &format!("/sessions/{}/document", api::enc(&sid)), json!({"row": row.to_string()})).await?;
        Ok(cells::cells_to_doc(v.get("document").unwrap_or(&Value::Null)))
    }

    async fn show_document(&self, row: usize) {
        match self.fetch_document(row).await {
            Ok(doc) => {
                let parent = util::root_window(&self.root);
                crate::features::drivers::hosts::show_json_dialog(parent.as_ref(), &tr("console.document"), doc, 2);
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }
}

/// 执行前检查的结论。
pub enum Precheck {
    /// 可以执行
    Go,
    /// 用户在确认框里取消了
    Cancel,
    /// 有一律禁止的语句：不执行
    Forbidden { statement: String, reason: String },
}

/// 执行前按核心 lang.classify 分类（docs/desktop.md §8.8）：禁止的语句一律不执行；危险或必须确认的语句——SQL 只在生产库确认，
/// 其他语言（删库、删集合、删索引、FLUSHALL…）在任何环境都确认，查询语言登记的 danger 原因也合进来（两边的清单不完全一致时宁可多问一次）。
/// 核心分不了类时生产库照样确认。
pub async fn precheck(parent: Option<&gtk::Window>, _server: &str, conn: &Conn, language: &str, text: &str) -> Precheck {
    let sql_lang = nav::is_sql(language);
    let cl = call("lang.classify", json!({"language": language, "text": text, "lang": if crate::core::strings::is_zh() { "zh-CN" } else { "en" }})).await;
    let stmts: Vec<Value> = match cl {
        Ok(v) => api::arr(&v, "statements").to_vec(),
        Err(_) => {
            if conn.is_prod() && !dialogs::confirm(parent, &tr("console.prodDanger"), &trf!("console.prodDangerHint", name = conn.name), &tr("console.runAnyway"), true).await {
                return Precheck::Cancel;
            }
            return Precheck::Go;
        }
    };
    let map = Utf16Map::new(text);
    let slice = |s: &Value| -> String {
        let a = map.to_char(api::i(s, "start")).max(0) as usize;
        let b = map.to_char(s.get("end").and_then(Value::as_i64).unwrap_or(text.encode_utf16().count() as i64)).max(0) as usize;
        text.chars().skip(a).take(b.saturating_sub(a)).collect()
    };
    if let Some(bad) = stmts.iter().find(|s| api::b(s, "forbidden")) {
        let reason = api::s(bad, "reason");
        return Precheck::Forbidden { statement: slice(bad), reason: if reason.is_empty() { api::s(bad, "keyword").to_string() } else { reason.to_string() } };
    }
    let mut reasons: Vec<String> = Vec::new();
    let mut dangerous = false;
    for s in &stmts {
        if api::b(s, "dangerous") || api::b(s, "confirm") {
            dangerous = true;
            let r = api::s(s, "reason");
            reasons.push(if r.is_empty() { api::s(s, "keyword").to_string() } else { r.to_string() });
        }
    }
    // 查询语言登记的确认规则（网页版 LanguageSpec.danger）：核心没标、驱动要确认的也确认
    if !sql_lang {
        if let Some(hook) = drivers::language(language).and_then(|l| l.danger) {
            if stmts.is_empty() {
                let why = hook(text.trim());
                if !why.is_empty() {
                    reasons.push(why);
                }
            }
            for s in &stmts {
                let why = hook(&slice(s));
                if !why.is_empty() {
                    reasons.push(why);
                }
            }
        }
    }
    reasons.retain(|r| !r.is_empty());
    let mut uniq: Vec<String> = Vec::new();
    for r in reasons {
        if !uniq.contains(&r) {
            uniq.push(r);
        }
    }
    if !dangerous && uniq.is_empty() {
        return Precheck::Go;
    }
    let sep = if crate::core::strings::is_zh() { "；" } else { "; " };
    let joined = uniq.join(sep);
    let ok = if sql_lang {
        if !conn.is_prod() {
            return Precheck::Go;
        }
        let msg = if joined.is_empty() { trf!("console.prodDangerHint", name = conn.name) } else { format!("{}\n\n{joined}", trf!("console.prodDangerHint", name = conn.name)) };
        dialogs::confirm(parent, &tr("console.prodDanger"), &msg, &tr("console.runAnyway"), true).await
    } else {
        dialogs::confirm(parent, &tr("console.dangerTitle"), &trf!("console.dangerHint", name = conn.name, reasons = joined), &tr("console.runAnyway"), true).await
    };
    if ok {
        Precheck::Go
    } else {
        Precheck::Cancel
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
        nav::console_title(&self.server, &self.conn, &self.catalog.borrow(), &self.db.borrow())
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
        json!({"kind": "console", "server": self.server, "connection_id": self.conn.id, "catalog": *self.catalog.borrow(), "db": *self.db.borrow(), "sql": self.editor.text(), "doc_view": *self.doc_view.borrow()})
    }
    fn read_state(&self, max_rows: usize) -> Value {
        let results = self.results.borrow();
        let shown = results.iter().find(|r| r.kind == "rows");
        let mut st = json!({
            "kind": "console", "title": self.title(), "connection_id": self.conn.id, "db": *self.db.borrow(), "sql": self.editor.text(), "in_tx": self.in_tx.get(),
            "table": Value::Null, "where": Value::Null, "order_by": Value::Null,
            "results": results.iter().map(|r| {
                let mut x = json!({"kind": r.kind, "statement": r.statement, "columns": r.columns.iter().map(|c| c.name.clone()).collect::<Vec<_>>(), "rows_loaded": r.rows.len(), "affected": r.affected, "error": if r.error.is_empty() { Value::Null } else { json!(r.error) }});
                if r.kind == "text" {
                    x["text"] = json!(r.text);
                }
                if r.kind == "doc" {
                    x["doc"] = json!(cells::compact_json(&r.doc, 4000));
                }
                x
            }).collect::<Vec<_>>(),
            "selection": self.grid.borrow().as_ref().map(|g| g.selection_info()).unwrap_or(Value::Null),
            "visible_rows_sample": {
                "columns": shown.map(|r| r.columns.iter().map(|c| c.name.clone()).collect::<Vec<_>>()).unwrap_or_default(),
                "rows": shown.map(|r| r.rows.iter().take(max_rows).map(|row| row.iter().map(|v| sample_text(Some(v))).collect::<Vec<_>>()).collect::<Vec<_>>()).unwrap_or_default(),
            },
            "total_loaded": results.iter().map(|r| r.rows.len()).sum::<usize>(),
        });
        if !self.relational {
            st["language"] = json!(self.language);
            if !self.catalog.borrow().is_empty() {
                st["catalog"] = json!(*self.catalog.borrow());
            }
        }
        st
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}
