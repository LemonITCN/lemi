//! 表格标签（与网页版 TableView 一致）：打开一张表的数据，WHERE / ORDER BY 筛选（带补全）、分页、精确计数，
//! 像 Excel 一样编辑后一次提交（`grid.changeset` → `/data/apply`），提交前可以看将执行的 SQL；
//! 生产库提交前确认；外键跳转；导出、导入、设计表、DDL、在控制台打开。

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::{Conn, QueryResult};
use crate::core::rpc::call;
use crate::core::tr;
use crate::trf;
use crate::widgets::grid::DataGrid;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, util};

/// 按方言给标识符加引号（ORDER BY、模板语句用）。
pub fn quote_ident(name: &str, dialect: &str) -> String {
    if dialect == "mysql" {
        format!("`{}`", name.replace('`', "``"))
    } else {
        format!("\"{}\"", name.replace('"', "\"\""))
    }
}

pub struct TablePage {
    pub root: gtk::Box,
    server: String,
    conn: Conn,
    db: String,
    table: String,
    grid: Rc<DataGrid>,
    where_e: Rc<FragmentEntry>,
    order_e: Rc<FragmentEntry>,
    sort: RefCell<Option<(String, bool)>>,
    limit: Cell<i64>,
    offset: Cell<i64>,
    result: RefCell<Option<QueryResult>>,
    info: RefCell<Value>,
    loading: Cell<bool>,
    error: RefCell<String>,
    changes: Cell<usize>,
    total: Cell<i64>,
    seq: Cell<u64>,
    // 控件
    edit_box: gtk::Box,
    submit_btn: gtk::Button,
    status_range: gtk::Label,
    status_total: gtk::Button,
    status_dur: gtk::Label,
    status_pending: gtk::Label,
    status_reason: gtk::Label,
    prev: gtk::Button,
    next: gtk::Button,
    ro_badge: gtk::Label,
    err_box: gtk::Label,
    spinner: gtk::Spinner,
    design_btn: gtk::Button,
    import_btn: gtk::Button,
    me: RefCell<Weak<TablePage>>,
}

/// 打开表格标签；同一张表已有标签时激活它（并按给定的条件刷新）。
pub fn open(server: &str, conn: &Conn, db: &str, table: &str, params: &Value, from_ai: bool) -> Option<Rc<TablePage>> {
    let wb = crate::app::workbench()?;
    let key = format!("table:{server}:{}:{db}:{table}", conn.id);
    if let Some(ex) = wb.find_key(&key) {
        wb.open(&key, ex.page.clone(), from_ai, true);
        let page = ex.page.as_any().downcast_ref::<TablePage>().and_then(|p| p.me.borrow().upgrade())?;
        if params.get("where").is_some() || params.get("order_by").is_some() {
            let p = page.clone();
            let w = params.get("where").and_then(Value::as_str).map(String::from);
            let o = params.get("order_by").and_then(Value::as_str).map(String::from);
            glib::spawn_future_local(async move {
                let _ = p.update(w, o, None).await;
            });
        }
        return Some(page);
    }
    let page = TablePage::new(server, conn, db, table, params);
    wb.open(&key, page.clone(), from_ai, true);
    Some(page)
}

impl TablePage {
    pub fn new(server: &str, conn: &Conn, db: &str, table: &str, params: &Value) -> Rc<Self> {
        let root = util::vbox(0);
        let language = ctx().driver(server, &conn.driver).map(|d| d.language()).unwrap_or_else(|| format!("sql:{}", conn.driver));
        // 工具栏
        let bar = util::hbox(2);
        bar.add_css_class("lemi-toolbar");
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        bar.append(&refresh);
        let edit_box = util::hbox(2);
        let add = util::icon_button("row-add", &tr("grid.addRow"));
        let del = util::icon_button("row-remove", &tr("grid.deleteRows"));
        let revert = util::icon_button("undo", &tr("table.revertAll"));
        let preview = util::icon_button("code", &tr("table.previewSQL"));
        let submit_btn = util::button(Some("check"), &tr("table.submit"));
        submit_btn.set_sensitive(false);
        edit_box.append(&gtk::Separator::new(gtk::Orientation::Vertical));
        edit_box.append(&add);
        edit_box.append(&del);
        edit_box.append(&revert);
        edit_box.append(&preview);
        edit_box.append(&submit_btn);
        edit_box.set_visible(false);
        bar.append(&edit_box);
        bar.append(&util::spacer());
        let spinner = gtk::Spinner::new();
        bar.append(&spinner);
        if conn.is_prod() {
            bar.append(&util::badge(&tr("explorer.env.prod"), "danger"));
        }
        let ro_badge = util::badge(&tr("table.readOnly"), "");
        ro_badge.set_visible(false);
        bar.append(&ro_badge);
        let export = util::icon_button("download", &tr("table.export"));
        let import_btn = util::icon_button("upload", &tr("table.import"));
        let design_btn = util::icon_button("columns", &tr("table.design"));
        let ddl = util::icon_button("code", &tr("table.ddl"));
        let console = util::icon_button("terminal", &tr("table.openConsole"));
        for w in [export.upcast_ref::<gtk::Widget>(), import_btn.upcast_ref(), design_btn.upcast_ref(), ddl.upcast_ref(), console.upcast_ref()] {
            bar.append(w);
        }
        root.append(&bar);
        // 筛选
        let filters = util::hbox(8);
        filters.add_css_class("lemi-filterbar");
        let where_e = FragmentEntry::new("WHERE", &tr("table.wherePh"), server, &conn.id, db, &language, &format!("SELECT * FROM {} WHERE ", quote_ident(table, &conn.driver)));
        let order_e = FragmentEntry::new("ORDER BY", "", server, &conn.id, db, &language, &format!("SELECT * FROM {} ORDER BY ", quote_ident(table, &conn.driver)));
        where_e.root.set_hexpand(true);
        order_e.root.set_hexpand(true);
        filters.append(&where_e.root);
        filters.append(&order_e.root);
        root.append(&filters);
        // 主体
        let grid = DataGrid::new();
        let language = ctx().driver(server, &conn.driver).map(|d| d.language()).unwrap_or_else(|| format!("sql:{}", conn.driver));
        grid.set_context(&conn.driver, &language, db, table);
        let err_box = util::message_box("error", "");
        err_box.set_visible(false);
        util::margin(&err_box, 12);
        root.append(&err_box);
        root.append(&grid.root);
        // 状态栏
        let status = util::hbox(6);
        status.add_css_class("lemi-resultbar");
        let status_range = util::label("");
        let status_total = gtk::Button::with_label(&tr("table.count"));
        status_total.add_css_class("flat");
        let status_dur = util::muted_line("");
        let status_pending = util::label("");
        status_pending.add_css_class("lemi-warning");
        let status_reason = util::muted_line("");
        util::ellipsize(&status_reason);
        status.append(&status_range);
        status.append(&status_total);
        status.append(&status_dur);
        status.append(&status_pending);
        status.append(&status_reason);
        status.append(&util::spacer());
        let sizes: Vec<(String, String)> = ["100", "500", "1000", "5000"].iter().map(|s| (s.to_string(), s.to_string())).collect();
        let limit0 = params.get("limit").and_then(Value::as_i64).unwrap_or_else(|| ctx().setting_f64("grid.page_size", 500.0) as i64);
        let page_dd = util::dropdown(&sizes, &limit0.to_string());
        status.append(&page_dd);
        let prev = util::icon_button("chevron-left", &tr("table.prev"));
        let next = util::icon_button("chevron-right", &tr("table.next"));
        status.append(&prev);
        status.append(&next);
        root.append(&status);
        if conn.is_prod() {
            root.add_css_class("lemi-prod-top");
        }

        where_e.set_text(params.get("where").and_then(Value::as_str).unwrap_or(""));
        order_e.set_text(params.get("order_by").or_else(|| params.get("orderBy")).and_then(Value::as_str).unwrap_or(""));
        let page = Rc::new(TablePage {
            root,
            server: server.to_string(),
            conn: conn.clone(),
            db: db.to_string(),
            table: table.to_string(),
            grid: grid.clone(),
            where_e: where_e.clone(),
            order_e: order_e.clone(),
            sort: RefCell::new(None),
            limit: Cell::new(limit0),
            offset: Cell::new(0),
            result: RefCell::new(None),
            info: RefCell::new(Value::Null),
            loading: Cell::new(false),
            error: RefCell::new(String::new()),
            changes: Cell::new(0),
            total: Cell::new(-1),
            seq: Cell::new(0),
            edit_box,
            submit_btn: submit_btn.clone(),
            status_range,
            status_total: status_total.clone(),
            status_dur,
            status_pending,
            status_reason,
            prev: prev.clone(),
            next: next.clone(),
            ro_badge,
            err_box,
            spinner,
            design_btn: design_btn.clone(),
            import_btn: import_btn.clone(),
            me: RefCell::new(Weak::new()),
        });
        page.me.replace(Rc::downgrade(&page));
        if let Some(cols) = params.get("columns").and_then(Value::as_array) {
            let names: Vec<String> = cols.iter().filter_map(|x| x.as_str().map(String::from)).collect();
            let g = grid.clone();
            let p = Rc::downgrade(&page);
            glib::spawn_future_local(async move {
                if let Some(p) = p.upgrade() {
                    p.wait_loaded().await;
                    g.view.show_only(&names);
                }
            });
        }
        // 事件
        let w = Rc::downgrade(&page);
        let act = move |f: fn(&Rc<TablePage>)| {
            let w = w.clone();
            move || {
                if let Some(p) = w.upgrade() {
                    f(&p);
                }
            }
        };
        let f1 = act(|p| p.reload(true));
        refresh.connect_clicked(move |_| f1());
        let f2 = act(|p| p.grid.add_row());
        add.connect_clicked(move |_| f2());
        let f3 = act(|p| p.grid.delete_selected());
        del.connect_clicked(move |_| f3());
        let f4 = act(|p| p.grid.revert_all());
        revert.connect_clicked(move |_| f4());
        let f5 = act(|p| {
            let p = p.clone();
            glib::spawn_future_local(async move { p.apply(true).await });
        });
        preview.connect_clicked(move |_| f5());
        let f6 = act(|p| {
            let p = p.clone();
            glib::spawn_future_local(async move { p.apply(false).await });
        });
        submit_btn.connect_clicked(move |_| f6());
        let f7 = act(|p| {
            let p = p.clone();
            glib::spawn_future_local(async move { p.count().await });
        });
        status_total.connect_clicked(move |_| f7());
        let f8 = act(|p| p.page(-1));
        prev.connect_clicked(move |_| f8());
        let f9 = act(|p| p.page(1));
        next.connect_clicked(move |_| f9());
        let f10 = act(|p| crate::features::dataio::export_dialog(&p.server, &p.conn, &p.db, Some(&p.table), &p.where_e.text(), &p.effective_order(), None));
        export.connect_clicked(move |_| f10());
        let f11 = act(|p| {
            crate::features::dataio::import_dialog(&p.server, &p.conn, &p.db, &p.table);
        });
        import_btn.connect_clicked(move |_| f11());
        let f12 = act(|p| crate::features::designer::open(&p.server, &p.conn, &p.db, &p.table));
        design_btn.connect_clicked(move |_| f12());
        let f13 = act(|p| {
            let kind = if p.info.borrow().get("kind").and_then(Value::as_str) == Some("view") { "view" } else { "table" };
            crate::features::ddl::open(&p.server, &p.conn, &p.db, kind, &p.table);
        });
        ddl.connect_clicked(move |_| f13());
        let f14 = act(|p| {
            let w = p.where_e.text();
            let sql = format!("SELECT * FROM {}{};", quote_ident(&p.table, &p.conn.driver), if w.trim().is_empty() { String::new() } else { format!(" WHERE {w}") });
            crate::features::console::open(&p.server, &p.conn, &p.db, &sql, false);
        });
        console.connect_clicked(move |_| f14());
        {
            let w = Rc::downgrade(&page);
            page_dd.connect_selected_notify(move |dd| {
                if let Some(p) = w.upgrade() {
                    let v = [100, 500, 1000, 5000][dd.selected().min(3) as usize];
                    p.limit.set(v);
                    p.reload(false);
                }
            });
        }
        for e in [&where_e, &order_e] {
            let w = Rc::downgrade(&page);
            e.connect_activate(move || {
                if let Some(p) = w.upgrade() {
                    p.reload(false);
                }
            });
        }
        let w = Rc::downgrade(&page);
        grid.connect_changed(move |n| {
            if let Some(p) = w.upgrade() {
                p.changes.set(n);
                p.render_status();
                crate::app::refresh_tabs();
            }
        });
        let w = Rc::downgrade(&page);
        grid.connect_sort(move |col, dir| {
            if let Some(p) = w.upgrade() {
                p.order_e.set_text("");
                p.sort.replace(dir.map(|d| (col.clone(), d)));
                p.grid.set_sort(p.sort.borrow().clone());
                p.reload(false);
            }
        });
        let w = Rc::downgrade(&page);
        grid.connect_filter(move |cond| {
            if let Some(p) = w.upgrade() {
                let cur = p.where_e.text();
                let nw = if cur.trim().is_empty() { cond } else { format!("({}) AND {cond}", cur.trim()) };
                p.where_e.set_text(&nw);
                p.reload(false);
            }
        });
        let w = Rc::downgrade(&page);
        grid.connect_submit(move || {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move { p.apply(false).await });
            }
        });
        let w = Rc::downgrade(&page);
        grid.connect_open_table(move |db, table, wh| {
            if let Some(p) = w.upgrade() {
                open(&p.server, &p.conn, &db, &table, &json!({"where": wh}), false);
            }
        });
        let w = Rc::downgrade(&page);
        grid.set_load_full(Rc::new(move |r, c| {
            let w = w.clone();
            Box::pin(async move {
                let Some(p) = w.upgrade() else { return Err(crate::core::rpc::RpcError::canceled()) };
                p.load_full(r, c).await
            })
        }));
        page.reload(true);
        page
    }

    fn effective_order(&self) -> String {
        let o = self.order_e.text();
        if !o.trim().is_empty() {
            return o.trim().to_string();
        }
        match &*self.sort.borrow() {
            Some((c, desc)) => format!("{} {}", quote_ident(c, &self.conn.driver), if *desc { "DESC" } else { "ASC" }),
            None => String::new(),
        }
    }

    /// 重新加载（有未提交的修改时先确认）。`keep_offset` 保留当前页。
    pub fn reload(self: &Rc<Self>, keep_offset: bool) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            me.load(keep_offset, false).await;
        });
    }

    pub async fn load(&self, keep_offset: bool, force: bool) {
        if self.changes.get() > 0 && !force {
            let ok = dialogs::confirm(None, &tr("table.discardTitle"), &trf!("table.discardHint", n = self.changes.get()), &tr("table.discard"), true).await;
            if !ok {
                return;
            }
        }
        if !keep_offset {
            self.offset.set(0);
        }
        let seq = self.seq.get() + 1;
        self.seq.set(seq);
        self.loading.set(true);
        self.spinner.start();
        self.spinner.set_visible(true);
        let body = json!({"db": self.db, "table": self.table, "where": self.where_e.text().trim(), "order_by": self.effective_order(), "limit": self.limit.get(), "offset": self.offset.get()});
        let r = api::post(&self.server, &format!("/connections/{}/data/query", api::enc(&self.conn.id)), body).await;
        if seq != self.seq.get() {
            return;
        }
        self.loading.set(false);
        self.spinner.stop();
        self.spinner.set_visible(false);
        match r {
            Ok(v) => {
                let res: QueryResult = serde_json::from_value(v.get("result").cloned().unwrap_or(Value::Null)).unwrap_or_default();
                let info = v.get("table").cloned().unwrap_or(Value::Null);
                self.error.replace(String::new());
                self.err_box.set_visible(false);
                self.grid.root.set_visible(true);
                self.grid.set_table_info(&info);
                let key = {
                    let k = res.editable_key();
                    if k.is_empty() {
                        info.get("key").and_then(Value::as_array).map(|a| a.iter().filter_map(|x| x.as_str().map(String::from)).collect()).unwrap_or_default()
                    } else {
                        k
                    }
                };
                self.grid.set_row_offset(self.offset.get() as usize);
                self.grid.set_data(&res.columns, res.rows.clone(), res.editable_ok(), key);
                self.grid.set_sort(self.sort.borrow().clone());
                let editable = res.editable_ok();
                let is_view = info.get("kind").and_then(Value::as_str) == Some("view");
                self.edit_box.set_visible(editable);
                self.ro_badge.set_visible(!editable);
                self.ro_badge.set_tooltip_text(Some(&res.editable_reason()));
                let has_ddl = ctx().driver(&self.server, &self.conn.driver).map(|d| d.has_cap("ddl")).unwrap_or(true);
                self.design_btn.set_visible(has_ddl && !is_view);
                self.import_btn.set_visible(!is_view && self.conn.can_write());
                self.info.replace(info);
                self.result.replace(Some(res));
            }
            Err(e) => {
                self.error.replace(e.text());
                self.err_box.set_text(&e.text());
                self.err_box.set_visible(true);
                self.grid.root.set_visible(false);
            }
        }
        self.render_status();
    }

    fn render_status(&self) {
        let res = self.result.borrow();
        let n = res.as_ref().map(|r| r.rows.len()).unwrap_or(0) as i64;
        let more = res.as_ref().map(|r| r.has_more).unwrap_or(false);
        let range = if n == 0 { "0".to_string() } else { format!("{}–{}", self.offset.get() + 1, self.offset.get() + n) };
        self.status_range.set_text(&format!("{range}{} {}", if more { "+" } else { "" }, tr("table.rows")));
        if self.total.get() >= 0 {
            self.status_total.set_label(&format!("· {}", trf!("table.total", n = self.total.get())));
        } else {
            self.status_total.set_label(&tr("table.count"));
        }
        self.status_dur.set_text(&res.as_ref().map(|r| format!("· {} ms", r.duration_ms)).unwrap_or_default());
        let c = self.changes.get();
        self.status_pending.set_text(&if c > 0 { format!("· {}", trf!("table.pending", n = c)) } else { String::new() });
        self.status_pending.set_visible(c > 0);
        let reason = res.as_ref().filter(|r| !r.editable_ok()).map(|r| r.editable_reason()).unwrap_or_default();
        self.status_reason.set_text(&if reason.is_empty() { String::new() } else { format!("· {reason}") });
        self.prev.set_sensitive(self.offset.get() > 0);
        self.next.set_sensitive(more);
        self.submit_btn.set_sensitive(c > 0);
        self.submit_btn.set_label(&if c > 0 { format!("{} {c}", tr("table.submit")) } else { tr("table.submit") });
        if c > 0 {
            self.submit_btn.add_css_class("suggested-action");
        } else {
            self.submit_btn.remove_css_class("suggested-action");
        }
    }

    fn page(self: &Rc<Self>, dir: i64) {
        self.offset.set((self.offset.get() + dir * self.limit.get()).max(0));
        self.reload(true);
    }

    async fn count(&self) {
        let body = json!({"db": self.db, "table": self.table, "where": self.where_e.text().trim()});
        match api::post(&self.server, &format!("/connections/{}/data/count", api::enc(&self.conn.id)), body).await {
            Ok(v) => {
                self.total.set(api::i(&v, "count"));
                self.render_status();
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }

    /// 提交（`dry` 只看将执行的 SQL）。
    async fn apply(self: &Rc<Self>, dry: bool) {
        if self.grid.change_count() == 0 {
            return;
        }
        let mut body = match self.grid.build_changes().await {
            Ok(c) => c,
            Err(e) => {
                util::toast_error(&e.text());
                return;
            }
        };
        let n = body.get("changes").and_then(Value::as_array).map(|a| a.len()).unwrap_or(0);
        if !dry && self.conn.is_prod() {
            let ok = dialogs::confirm(None, &tr("table.prodTitle"), &trf!("table.prodHint", n = n, name = self.conn.name), &tr("table.submit"), true).await;
            if !ok {
                return;
            }
        }
        body["dry_run"] = json!(dry);
        match api::post(&self.server, &format!("/connections/{}/data/apply", api::enc(&self.conn.id)), body).await {
            Ok(v) => {
                if dry {
                    let stmts: Vec<String> = api::arr(&v, "statements").iter().filter_map(|s| s.as_str().map(String::from)).collect();
                    self.preview(stmts.join("\n")).await;
                    return;
                }
                let failed = v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
                if failed >= 0 {
                    util::toast_error(&trf!("table.applyFailed", n = failed + 1, err = api::s(&v, "error")));
                    return;
                }
                util::toast_ok(&trf!("table.applied", n = api::i(&v, "applied")));
                self.load(true, true).await;
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }

    async fn preview(self: &Rc<Self>, sql: String) {
        let d = dialogs::Dialog::new(None, &tr("table.previewSQL"), 720);
        d.window.set_default_height(420);
        let language = ctx().driver(&self.server, &self.conn.driver).map(|x| x.language()).unwrap_or_default();
        let ed = SqlEditor::new(&language, false);
        ed.set_text(&sql);
        ed.root.set_size_request(-1, 300);
        ed.root.add_css_class("lemi-code-block");
        d.content.append(&ed.root);
        d.add_button(&tr("common.close"), "close", "");
        let sub = d.add_button(&tr("table.submit"), "submit", "primary");
        d.set_default(&sub);
        let r = d.run().await;
        d.close();
        if r.as_deref() == Some("submit") {
            Box::pin(self.apply(false)).await;
        }
    }

    async fn load_full(&self, r: usize, c: usize) -> Result<Value, crate::core::rpc::RpcError> {
        let (col, key) = {
            let m = self.grid.view.model();
            let col = m.cols.get(c).map(|x| x.origin.clone()).unwrap_or_default();
            let mut key = serde_json::Map::new();
            for (k, v) in m.key_cols.iter().zip(m.key_values(r)) {
                key.insert(k.clone(), v);
            }
            (col, Value::Object(key))
        };
        let v = api::post(&self.server, &format!("/connections/{}/data/cell", api::enc(&self.conn.id)), json!({"db": self.db, "table": self.table, "column": col, "key": key})).await?;
        Ok(v.get("value").cloned().unwrap_or(Value::Null))
    }

    /// 等当前加载完成。
    pub async fn wait_loaded(&self) {
        for _ in 0..750 {
            if !self.loading.get() && (self.result.borrow().is_some() || !self.error.borrow().is_empty()) {
                return;
            }
            glib::timeout_future(Duration::from_millis(80)).await;
        }
    }

    /// 智能体改条件 / 定位到行（有未提交的修改时拒绝）。
    pub async fn update(self: &Rc<Self>, where_: Option<String>, order_by: Option<String>, scroll_to_row: Option<usize>) -> Result<(), String> {
        let changing = where_.as_ref().map(|w| *w != self.where_e.text()).unwrap_or(false) || order_by.as_ref().map(|o| *o != self.order_e.text()).unwrap_or(false);
        if changing && self.changes.get() > 0 {
            return Err(trf!("wstools.pending", n = self.changes.get()));
        }
        if let Some(w) = where_ {
            self.where_e.set_text(&w);
        }
        if let Some(o) = order_by {
            self.order_e.set_text(&o);
            self.sort.replace(None);
        }
        if changing {
            self.load(false, true).await;
        } else {
            self.wait_loaded().await;
        }
        if let Some(r) = scroll_to_row {
            self.grid.scroll_to_row(r);
        }
        Ok(())
    }

    /// workspace_open_table / update_view 的返回。
    pub fn summary(&self, want: Option<&[String]>) -> Value {
        let base = json!({"connection_id": self.conn.id, "db": self.db, "table": self.table, "where": self.where_e.text(), "order_by": self.effective_order()});
        if !self.error.borrow().is_empty() {
            let mut b = base;
            b["rows_loaded"] = json!(0);
            b["error"] = json!(*self.error.borrow());
            return b;
        }
        let (cols, rows) = self.grid.sample(20);
        let idx: Vec<usize> = match want {
            Some(w) if !w.is_empty() => {
                let i: Vec<usize> = w.iter().filter_map(|n| cols.iter().position(|c| c.eq_ignore_ascii_case(n))).collect();
                if i.is_empty() {
                    (0..cols.len()).collect()
                } else {
                    i
                }
            }
            _ => (0..cols.len()).collect(),
        };
        let mut b = base;
        b["offset"] = json!(self.offset.get());
        b["rows_loaded"] = json!(self.grid.total());
        b["has_more"] = json!(self.result.borrow().as_ref().map(|r| r.has_more).unwrap_or(false));
        b["columns"] = json!(idx.iter().map(|i| cols[*i].clone()).collect::<Vec<_>>());
        b["sample"] = json!(rows.iter().map(|r| idx.iter().map(|i| r.get(*i).cloned().unwrap_or_default()).collect::<Vec<_>>()).collect::<Vec<_>>());
        b
    }

    /// 从借用取回 Rc（异步方法需要）。
    pub fn rc(&self) -> Option<Rc<TablePage>> {
        self.me.borrow().upgrade()
    }

    /// 只看这些列（智能体的 columns 参数）。
    pub fn show_columns(&self, cols: &[String]) {
        self.grid.view.show_only(cols);
    }

    /// 数据表格（自测里做改动用）。
    pub fn grid(&self) -> Rc<DataGrid> {
        self.grid.clone()
    }
}

impl TabPage for TablePage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "table"
    }
    fn title(&self) -> String {
        self.table.clone()
    }
    fn icon(&self) -> &'static str {
        "table"
    }
    fn server(&self) -> String {
        self.server.clone()
    }
    fn conn_id(&self) -> String {
        self.conn.id.clone()
    }
    fn db(&self) -> String {
        self.db.clone()
    }
    fn table(&self) -> String {
        self.table.clone()
    }
    fn is_prod(&self) -> bool {
        self.conn.is_prod()
    }
    fn dirty(&self) -> bool {
        self.changes.get() > 0
    }
    fn on_activate(&self) {
        self.grid.focus();
    }
    fn shortcut(&self, name: &str) -> bool {
        let Some(me) = self.me.borrow().upgrade() else { return false };
        match name {
            "save" => {
                glib::spawn_future_local(async move { me.apply(false).await });
                true
            }
            "refresh" => {
                me.reload(true);
                true
            }
            _ => false,
        }
    }
    fn persist(&self) -> Value {
        json!({"kind": "table", "server": self.server, "connection_id": self.conn.id, "db": self.db, "table": self.table, "where": self.where_e.text(), "order_by": self.order_e.text(), "limit": self.limit.get()})
    }
    fn read_state(&self, max_rows: usize) -> Value {
        let (cols, rows) = self.grid.sample(max_rows);
        json!({
            "kind": "table", "title": self.table, "connection_id": self.conn.id, "db": self.db, "table": self.table,
            "where": self.where_e.text(), "order_by": self.effective_order(), "sql": Value::Null, "offset": self.offset.get(),
            "selection": self.grid.selection_info(),
            "visible_rows_sample": {"columns": cols, "rows": rows},
            "total_loaded": self.grid.total(), "has_more": self.result.borrow().as_ref().map(|r| r.has_more).unwrap_or(false),
            "pending_changes": self.changes.get(),
            "error": if self.error.borrow().is_empty() { Value::Null } else { json!(*self.error.borrow()) },
        })
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}

// ---------- 带补全的 SQL 片段输入框 ----------

/// WHERE / ORDER BY 输入框：前面是关键字标签；输入时（或 Ctrl+Space）按「SELECT * FROM 表 WHERE …」请求
/// `lang.complete`，在下拉列表里选择，Tab / 回车接受。
pub struct FragmentEntry {
    pub root: gtk::Box,
    entry: gtk::Entry,
    pop: gtk::Popover,
    list: gtk::ListBox,
    items: RefCell<Vec<(String, i64, i64)>>,
    server: String,
    conn_id: String,
    db: String,
    language: String,
    prefix: String,
    timer: RefCell<Option<glib::SourceId>>,
    activate: RefCell<Option<Rc<dyn Fn()>>>,
}

impl FragmentEntry {
    pub fn new(kw: &str, placeholder: &str, server: &str, conn_id: &str, db: &str, language: &str, prefix: &str) -> Rc<Self> {
        let root = util::hbox(0);
        root.add_css_class("linked");
        let k = gtk::Label::new(Some(kw));
        k.add_css_class("lemi-filter-kw");
        let kb = gtk::Button::new();
        kb.set_child(Some(&k));
        kb.set_can_focus(false);
        kb.add_css_class("flat");
        let entry = gtk::Entry::new();
        entry.add_css_class("lemi-mono");
        entry.set_hexpand(true);
        if !placeholder.is_empty() {
            entry.set_placeholder_text(Some(placeholder));
        }
        root.append(&kb);
        root.append(&entry);
        let pop = gtk::Popover::new();
        pop.set_parent(&entry);
        pop.set_autohide(false);
        pop.set_has_arrow(false);
        pop.set_position(gtk::PositionType::Bottom);
        pop.set_halign(gtk::Align::Start);
        let list = gtk::ListBox::new();
        list.set_selection_mode(gtk::SelectionMode::Single);
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&list));
        sw.set_max_content_height(240);
        sw.set_min_content_width(280);
        sw.set_propagate_natural_height(true);
        pop.set_child(Some(&sw));
        let fe = Rc::new(FragmentEntry {
            root,
            entry: entry.clone(),
            pop,
            list: list.clone(),
            items: RefCell::new(Vec::new()),
            server: server.to_string(),
            conn_id: conn_id.to_string(),
            db: db.to_string(),
            language: language.to_string(),
            prefix: prefix.to_string(),
            timer: RefCell::new(None),
            activate: RefCell::new(None),
        });
        {
            let w = Rc::downgrade(&fe);
            entry.connect_activate(move |_| {
                if let Some(fe) = w.upgrade() {
                    if fe.pop.is_visible() {
                        fe.accept();
                        return;
                    }
                    let cb = fe.activate.borrow().clone();
                    if let Some(f) = cb {
                        f();
                    }
                }
            });
        }
        {
            let w = Rc::downgrade(&fe);
            entry.connect_changed(move |_| {
                if let Some(fe) = w.upgrade() {
                    fe.schedule(false);
                }
            });
        }
        {
            let keys = gtk::EventControllerKey::new();
            keys.set_propagation_phase(gtk::PropagationPhase::Capture);
            let w = Rc::downgrade(&fe);
            keys.connect_key_pressed(move |_, k, _, st| {
                let Some(fe) = w.upgrade() else { return glib::Propagation::Proceed };
                let open = fe.pop.is_visible();
                if st.contains(gtk::gdk::ModifierType::CONTROL_MASK) && k == gtk::gdk::Key::space {
                    fe.schedule(true);
                    return glib::Propagation::Stop;
                }
                if !open {
                    return glib::Propagation::Proceed;
                }
                match k {
                    gtk::gdk::Key::Down | gtk::gdk::Key::Up => {
                        let n = fe.items.borrow().len() as i32;
                        let cur = fe.list.selected_row().map(|r| r.index()).unwrap_or(-1);
                        let next = if k == gtk::gdk::Key::Down { (cur + 1).min(n - 1) } else { (cur - 1).max(0) };
                        if let Some(r) = fe.list.row_at_index(next) {
                            fe.list.select_row(Some(&r));
                        }
                        glib::Propagation::Stop
                    }
                    gtk::gdk::Key::Tab => {
                        fe.accept();
                        glib::Propagation::Stop
                    }
                    gtk::gdk::Key::Escape => {
                        fe.pop.popdown();
                        glib::Propagation::Stop
                    }
                    _ => glib::Propagation::Proceed,
                }
            });
            entry.add_controller(keys);
            let focus = gtk::EventControllerFocus::new();
            let w = Rc::downgrade(&fe);
            focus.connect_leave(move |_| {
                if let Some(fe) = w.upgrade() {
                    fe.pop.popdown();
                }
            });
            entry.add_controller(focus);
        }
        {
            let w = Rc::downgrade(&fe);
            list.connect_row_activated(move |_, _| {
                if let Some(fe) = w.upgrade() {
                    fe.accept();
                }
            });
        }
        fe
    }

    pub fn text(&self) -> String {
        self.entry.text().to_string()
    }

    pub fn set_text(&self, s: &str) {
        self.entry.set_text(s);
        if let Some(id) = self.timer.borrow_mut().take() {
            id.remove();
        }
        self.pop.popdown();
    }

    pub fn connect_activate(&self, f: impl Fn() + 'static) {
        self.activate.replace(Some(Rc::new(f)));
    }

    fn schedule(self: &Rc<Self>, explicit: bool) {
        if let Some(id) = self.timer.borrow_mut().take() {
            id.remove();
        }
        if !self.entry.has_focus() && !explicit {
            return;
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local_once(Duration::from_millis(if explicit { 0 } else { 180 }), move || {
            if let Some(fe) = w.upgrade() {
                fe.timer.borrow_mut().take();
                fe.request(explicit);
            }
        });
        self.timer.replace(Some(id));
    }

    fn request(self: &Rc<Self>, explicit: bool) {
        let text = self.entry.text().to_string();
        let pos = self.entry.position().max(0) as i64;
        // 光标前一个字符不是标识符的一部分、也不是点时不自动弹出
        let before: String = text.chars().take(pos as usize).collect();
        let last = before.chars().last();
        if !explicit && !last.map(|c| c.is_alphanumeric() || c == '_' || c == '.').unwrap_or(false) {
            self.pop.popdown();
            return;
        }
        let full = format!("{}{}", self.prefix, text);
        let pre16 = self.prefix.encode_utf16().count() as i64;
        let cur16 = pre16 + before.encode_utf16().count() as i64;
        let w = Rc::downgrade(self);
        let params = json!({"server": self.server, "connection_id": self.conn_id, "db": self.db, "language": self.language, "text": full, "pos": cur16, "explicit": explicit});
        glib::spawn_future_local(async move {
            let r = call("lang.complete", params).await;
            let Some(fe) = w.upgrade() else { return };
            let Ok(v) = r else {
                fe.pop.popdown();
                return;
            };
            let from = v.get("from").and_then(Value::as_i64).unwrap_or(cur16) - pre16;
            let to = v.get("to").and_then(Value::as_i64).unwrap_or(cur16) - pre16;
            let items: Vec<(String, String, String)> = api::arr(&v, "items")
                .iter()
                .take(100)
                .map(|it| (api::s(it, "label").to_string(), api::s(it, "insert").to_string(), api::s(it, "detail").to_string()))
                .collect();
            util::clear_box_list(&fe.list);
            if items.is_empty() {
                fe.pop.popdown();
                return;
            }
            let mut stored = Vec::new();
            for (label, insert, detail) in items {
                let row = util::hbox(8);
                util::margin(&row, 2);
                let l = util::label(&label);
                l.add_css_class("lemi-mono");
                l.set_hexpand(true);
                row.append(&l);
                if !detail.is_empty() {
                    let d = util::muted(&detail);
                    d.add_css_class("lemi-small");
                    row.append(&d);
                }
                fe.list.append(&row);
                stored.push((if insert.is_empty() { label } else { insert }, from, to));
            }
            fe.items.replace(stored);
            if let Some(r) = fe.list.row_at_index(0) {
                fe.list.select_row(Some(&r));
            }
            fe.pop.popup();
        });
    }

    fn accept(&self) {
        let Some(row) = self.list.selected_row() else {
            self.pop.popdown();
            return;
        };
        let Some((insert, from, to)) = self.items.borrow().get(row.index() as usize).cloned() else { return };
        let text = self.entry.text().to_string();
        let u16: Vec<u16> = text.encode_utf16().collect();
        let cur16 = text.chars().take(self.entry.position().max(0) as usize).collect::<String>().encode_utf16().count() as i64;
        let a = from.clamp(0, u16.len() as i64) as usize;
        let b = to.max(cur16).clamp(a as i64, u16.len() as i64) as usize;
        let new = format!("{}{}{}", String::from_utf16_lossy(&u16[..a]), insert, String::from_utf16_lossy(&u16[b..]));
        let caret = String::from_utf16_lossy(&u16[..a]).chars().count() + insert.chars().count();
        self.entry.set_text(&new);
        self.entry.set_position(caret as i32);
        if let Some(id) = self.timer.borrow_mut().take() {
            id.remove();
        }
        self.pop.popdown();
    }
}
