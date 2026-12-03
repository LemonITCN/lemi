//! 表格标签（与网页版 TableView 一致）：打开一张表的数据，筛选（带补全）、分页、精确计数，
//! 像 Excel 一样编辑后一次提交（`grid.changeset` → `/data/apply`），提交前可以看将执行的语句；
//! 生产库提交前确认；外键跳转；导出、导入、设计表、DDL、在控制台打开。
//! 非关系库（docs/drivers.md §5）：筛选与排序按数据模型解释（文档：过滤器 / 排序 JSON 与投影；搜索：Query DSL 或 query string；
//! 键值：没有筛选），响应里没有 TableInfo；有 cursor 时按 cursor 翻页；Redis 键在表格上方显示键信息；修改不在同一事务里时
//! 预览与报错都会标出；文档结果可切换「表格 / JSON / 树」；行菜单追加驱动登记的项；工具栏的结构按钮打开结构标签。
//! 驱动登记了数据视图（DriverUi.data_view，例如 Redis 键视图）时 `open` 改开驱动的视图标签。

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
use crate::features::drivers::hosts::docview::{self, DocResultView};
use crate::features::drivers::hosts::{dataview, nav};
use crate::features::drivers::{self, MenuItem, RowCtx};
use crate::trf;
use crate::widgets::grid::{cells, DataGrid};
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
    /// 数据库（只有 PostgreSQL 用）
    catalog: String,
    db: String,
    table: String,
    /// relational | document | keyvalue | search
    model: String,
    language: String,
    grid: Rc<DataGrid>,
    view: Rc<DocResultView>,
    where_e: Rc<FragmentEntry>,
    order_e: Rc<FragmentEntry>,
    /// 文档库的投影（只取哪些字段）
    proj_e: Option<Rc<FragmentEntry>>,
    sort: RefCell<Option<(String, bool)>>,
    limit: Cell<i64>,
    offset: Cell<i64>,
    /// 非关系库按 cursor 翻页：当前页的 cursor、之前各页的 cursor（上一页时弹出）、下一页的 cursor
    cursor: RefCell<String>,
    cursor_stack: RefCell<Vec<String>>,
    next_cursor: RefCell<String>,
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
    key_bar: gtk::Box,
    me: RefCell<Weak<TablePage>>,
}

/// 表格标签的键（没有 catalog 时与旧版一致，智能体工具按它找已开的标签）。
pub fn table_key(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str) -> String {
    if catalog.is_empty() {
        format!("table:{server}:{}:{db}:{table}", conn.id)
    } else {
        format!("table:{server}:{}:{db}:{table}@{catalog}", conn.id)
    }
}

/// 打开表格标签；同一张表已有标签时激活它（并按给定的条件刷新）。`params` 里可带 catalog、where、order_by、projection、limit、columns。
/// 连接的驱动登记了数据视图（例如 Redis 键视图）时改开驱动的视图标签，返回 None。
pub fn open(server: &str, conn: &Conn, db: &str, table: &str, params: &Value, from_ai: bool) -> Option<Rc<TablePage>> {
    let catalog = api::s(params, "catalog").to_string();
    if dataview::has_view(conn) {
        dataview::open(server, conn, &catalog, db, table, from_ai);
        return None;
    }
    let wb = crate::app::workbench()?;
    let key = table_key(server, conn, &catalog, db, table);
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

/// 筛选输入框的标签与占位（按数据模型；示例里的花括号不能写进词条，作为参数传入）。
fn filter_ui(model: &str) -> (String, String, String, String) {
    match model {
        "document" => (tr("table.kw.filter"), tr("table.kw.sort"), trf!("table.examplePh", example = r#"{"age": {"$gt": 18}}"#), trf!("table.exampleShort", example = r#"{"age": -1}"#)),
        "search" => (tr("table.kw.query"), tr("table.kw.sort"), trf!("table.esWherePh", example = "status:paid AND amount:>100"), trf!("table.exampleShort", example = "created_at:desc")),
        _ => ("WHERE".into(), "ORDER BY".into(), tr("table.wherePh"), String::new()),
    }
}

impl TablePage {
    pub fn new(server: &str, conn: &Conn, db: &str, table: &str, params: &Value) -> Rc<Self> {
        let root = util::vbox(0);
        let catalog = api::s(params, "catalog").to_string();
        let language = nav::language_of(server, conn);
        let model = nav::model_of(server, conn);
        let relational = model == "relational";
        // 工具栏
        let bar = util::hbox(2);
        bar.add_css_class("lemi-toolbar");
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        bar.append(&refresh);
        let edit_box = util::hbox(2);
        let add = util::icon_button("row-add", &tr("grid.addRow"));
        let del = util::icon_button("row-remove", &tr("grid.deleteRows"));
        let revert = util::icon_button("undo", &tr("table.revertAll"));
        let preview = util::icon_button("code", &tr(if relational { "table.previewSQL" } else { "table.previewCmd" }));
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
        let structure = util::icon_button("columns", &tr("structure.title"));
        let console = util::icon_button("terminal", &tr("table.openConsole"));
        for w in [export.upcast_ref::<gtk::Widget>(), import_btn.upcast_ref(), design_btn.upcast_ref(), ddl.upcast_ref(), structure.upcast_ref(), console.upcast_ref()] {
            bar.append(w);
        }
        // 关系库：设计表与 DDL；非关系库：结构标签
        ddl.set_visible(relational);
        design_btn.set_visible(relational);
        structure.set_visible(!relational);
        import_btn.set_visible(model != "keyvalue" && conn.can_write());
        root.append(&bar);
        // 筛选（键值库没有）
        let filters = util::hbox(8);
        filters.add_css_class("lemi-filterbar");
        let (wkw, okw, wph, oph) = filter_ui(&model);
        // 补全只对 SQL：按「SELECT * FROM 表 WHERE …」请求 lang.complete
        let comp_lang = if relational { language.clone() } else { String::new() };
        let where_e = FragmentEntry::new(&wkw, &wph, server, &conn.id, db, &comp_lang, &format!("SELECT * FROM {} WHERE ", quote_ident(table, &conn.driver)));
        let order_e = FragmentEntry::new(&okw, &oph, server, &conn.id, db, &comp_lang, &format!("SELECT * FROM {} ORDER BY ", quote_ident(table, &conn.driver)));
        where_e.root.set_hexpand(true);
        order_e.root.set_hexpand(true);
        filters.append(&where_e.root);
        filters.append(&order_e.root);
        let proj_e = if model == "document" {
            let e = FragmentEntry::new(&tr("table.kw.projection"), &trf!("table.exampleShort", example = r#"{"name": 1, "age": 1}"#), server, &conn.id, db, "", "");
            e.root.set_hexpand(true);
            filters.append(&e.root);
            e.set_text(api::s(params, "projection"));
            Some(e)
        } else {
            None
        };
        filters.set_visible(model != "keyvalue");
        root.append(&filters);
        // 键信息条（Redis 键在表格上方显示类型、TTL、编码、内存、长度）
        let key_bar = util::hbox(14);
        key_bar.add_css_class("lemi-keybar");
        key_bar.set_visible(false);
        root.append(&key_bar);
        // 主体：数据表格（文档结果可切换 JSON / 树）
        let grid = DataGrid::new();
        grid.set_context(&conn.driver, &language, db, table);
        grid.set_data_model(&model);
        let doc_mode0 = match api::s(params, "doc_view") {
            "" => docview::default_view(&language),
            m => m.to_string(),
        };
        let view = DocResultView::new(grid.clone(), &doc_mode0);
        let err_box = util::message_box("error", "");
        err_box.set_visible(false);
        util::margin(&err_box, 12);
        root.append(&err_box);
        root.append(&view.root);
        // 状态栏
        let status = util::hbox(6);
        status.add_css_class("lemi-resultbar");
        let status_range = util::label("");
        let status_total = gtk::Button::with_label(&tr("table.count"));
        status_total.add_css_class("flat");
        status_total.set_visible(model != "keyvalue");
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
            catalog,
            db: db.to_string(),
            table: table.to_string(),
            model: model.clone(),
            language,
            grid: grid.clone(),
            view: view.clone(),
            where_e: where_e.clone(),
            order_e: order_e.clone(),
            proj_e: proj_e.clone(),
            sort: RefCell::new(None),
            limit: Cell::new(limit0),
            offset: Cell::new(0),
            cursor: RefCell::new(String::new()),
            cursor_stack: RefCell::new(Vec::new()),
            next_cursor: RefCell::new(String::new()),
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
            key_bar,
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
        let f10 = act(|p| {
            let o = crate::features::dataio::ExportOpts {
                catalog: p.catalog.clone(),
                db: p.db.clone(),
                table: Some(p.table.clone()),
                where_: p.where_e.text(),
                order_by: p.effective_order(),
                projection: p.projection(),
                ..Default::default()
            };
            crate::features::dataio::export_dialog_ex(&p.server, &p.conn, o);
        });
        export.connect_clicked(move |_| f10());
        let f11 = act(|p| {
            crate::features::dataio::import_dialog_cat(&p.server, &p.conn, &p.catalog, &p.db, &p.table);
        });
        import_btn.connect_clicked(move |_| f11());
        let f12 = act(|p| crate::features::designer::open(&p.server, &p.conn, &p.db, &p.table));
        design_btn.connect_clicked(move |_| f12());
        let f13 = act(|p| {
            let kind = if p.info.borrow().get("kind").and_then(Value::as_str) == Some("view") { "view" } else { "table" };
            crate::features::ddl::open(&p.server, &p.conn, &p.db, kind, &p.table);
        });
        ddl.connect_clicked(move |_| f13());
        let f15 = act(|p| crate::features::drivers::hosts::open_structure(&p.server, &p.conn, &p.catalog, &p.db, &p.table, ""));
        structure.connect_clicked(move |_| f15());
        let f14 = act(|p| p.open_console());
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
        let mut entries = vec![where_e.clone(), order_e.clone()];
        if let Some(e) = &proj_e {
            entries.push(e.clone());
        }
        for e in entries {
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
        // 键值库（Redis 键视图）没有排序与筛选
        if model != "keyvalue" {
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
                    let nw = cells::merge_filter(&p.model, &p.where_e.text(), &cond);
                    p.where_e.set_text(&nw);
                    p.reload(false);
                }
            });
        }
        let w = Rc::downgrade(&page);
        grid.connect_submit(move || {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move { p.apply(false).await });
            }
        });
        if relational {
            let w = Rc::downgrade(&page);
            grid.connect_open_table(move |db, table, wh| {
                if let Some(p) = w.upgrade() {
                    let mut params = json!({"where": wh});
                    if !p.catalog.is_empty() {
                        params["catalog"] = json!(p.catalog);
                    }
                    open(&p.server, &p.conn, &db, &table, &params, false);
                }
            });
        } else {
            let w = Rc::downgrade(&page);
            grid.set_extra_menu(Rc::new(move |row| w.upgrade().map(|p| p.row_menu(row)).unwrap_or_default()));
        }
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

    fn relational(&self) -> bool {
        self.model == "relational"
    }

    fn projection(&self) -> String {
        if self.model == "document" {
            self.proj_e.as_ref().map(|e| e.text()).unwrap_or_default()
        } else {
            String::new()
        }
    }

    /// 表头点排序生成的排序条件：关系库为 SQL，文档库为排序 JSON，搜索库为 字段:asc。
    fn sort_text(&self) -> String {
        let Some((c, desc)) = self.sort.borrow().clone() else { return String::new() };
        match self.model.as_str() {
            "relational" => format!("{} {}", quote_ident(&c, &self.conn.driver), if desc { "DESC" } else { "ASC" }),
            "document" => {
                let mut m = serde_json::Map::new();
                m.insert(c, json!(if desc { -1 } else { 1 }));
                Value::Object(m).to_string()
            }
            _ => format!("{c}:{}", if desc { "desc" } else { "asc" }),
        }
    }

    fn effective_order(&self) -> String {
        let o = self.order_e.text();
        if !o.trim().is_empty() {
            return o.trim().to_string();
        }
        self.sort_text()
    }

    /// 在控制台打开：关系库生成 SELECT；非关系库用查询语言登记的浏览模板，没有时打开空白控制台。
    fn open_console(&self) {
        let w = self.where_e.text();
        let sql = if self.relational() {
            format!("SELECT * FROM {}{};", quote_ident(&self.table, &self.conn.driver), if w.trim().is_empty() { String::new() } else { format!(" WHERE {w}") })
        } else {
            drivers::language(&self.language).and_then(|l| l.browse_template).map(|f| f(&self.table, w.trim())).unwrap_or_default()
        };
        crate::features::console::open_cat(&self.server, &self.conn, &self.catalog, &self.db, &sql, false);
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
            self.cursor.replace(String::new());
            self.cursor_stack.borrow_mut().clear();
        }
        let seq = self.seq.get() + 1;
        self.seq.set(seq);
        self.loading.set(true);
        self.spinner.start();
        self.spinner.set_visible(true);
        let mut body = json!({"db": self.db, "table": self.table, "where": self.where_e.text().trim(), "order_by": self.effective_order(), "limit": self.limit.get(), "offset": self.offset.get()});
        if !self.catalog.is_empty() {
            body["catalog"] = json!(self.catalog);
        }
        if !self.relational() {
            let proj = self.projection();
            if !proj.trim().is_empty() {
                body["projection"] = json!(proj.trim());
            }
            let cur = self.cursor.borrow().clone();
            if !cur.is_empty() {
                body["cursor"] = json!(cur);
            }
        }
        let r = api::post(&self.server, &format!("/connections/{}/data/query", api::enc(&self.conn.id)), body).await;
        if seq != self.seq.get() {
            return;
        }
        self.loading.set(false);
        self.spinner.stop();
        self.spinner.set_visible(false);
        match r {
            Ok(v) => self.apply_response(&v),
            Err(e) => {
                self.error.replace(e.text());
                self.err_box.set_text(&e.text());
                self.err_box.set_visible(true);
                self.view.root.set_visible(false);
            }
        }
        self.render_status();
    }

    /// 装入 /data/query 的响应（自测直接喂写死的响应）。
    pub fn apply_response(&self, v: &Value) {
        let res: QueryResult = serde_json::from_value(v.get("result").cloned().unwrap_or(Value::Null)).unwrap_or_default();
        let info = v.get("table").cloned().unwrap_or(Value::Null);
        self.next_cursor.replace(v.get("result").map(|r| api::s(r, "cursor").to_string()).unwrap_or_default());
        self.error.replace(String::new());
        self.err_box.set_visible(false);
        self.view.root.set_visible(true);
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
        self.view.set_document(res.model == "document" || self.model == "document");
        let editable = res.editable_ok();
        let is_view = info.get("kind").and_then(Value::as_str) == Some("view");
        self.edit_box.set_visible(editable);
        self.ro_badge.set_visible(!editable);
        self.ro_badge.set_tooltip_text(Some(&res.editable_reason()));
        if self.relational() {
            let has_ddl = ctx().driver(&self.server, &self.conn.driver).map(|d| d.has_cap("ddl")).unwrap_or(true);
            self.design_btn.set_visible(has_ddl && !is_view);
            self.import_btn.set_visible(!is_view && self.conn.can_write());
        }
        self.render_key_info(v.get("key_info"));
        self.info.replace(info);
        self.result.replace(Some(res));
        self.render_status();
    }

    /// 键信息条（Redis 键）：类型、TTL、编码、内存、长度与驱动给的其他信息。
    fn render_key_info(&self, k: Option<&Value>) {
        util::clear_box(&self.key_bar);
        let Some(k) = k.filter(|k| k.is_object()) else {
            self.key_bar.set_visible(false);
            return;
        };
        self.key_bar.set_visible(true);
        self.key_bar.append(&util::badge(api::s(k, "type"), "accent"));
        let ttl = k.get("ttl").and_then(Value::as_i64).unwrap_or(-1);
        let mut facts: Vec<(String, String)> = vec![(tr("table.key.ttl"), if ttl < 0 { tr("table.key.noExpire") } else { trf!("table.key.seconds", n = ttl) })];
        let enc = api::s(k, "encoding");
        if !enc.is_empty() {
            facts.push((tr("table.key.encoding"), enc.to_string()));
        }
        if let Some(m) = k.get("memory").and_then(Value::as_f64).filter(|m| *m > 0.0) {
            facts.push((tr("table.key.memory"), util::format_bytes(m)));
        }
        facts.push((tr("table.key.length"), crate::core::model::value_text(k.get("length").unwrap_or(&json!(0)))));
        if let Some(o) = k.get("extra").and_then(Value::as_object) {
            for (n, v) in o {
                facts.push((n.clone(), match v { Value::String(s) => s.clone(), other => cells::compact_json(other, 120) }));
            }
        }
        for (n, v) in facts {
            let bx = util::hbox(4);
            bx.append(&util::muted_line(&n));
            let l = util::label(&v);
            l.add_css_class("lemi-mono");
            bx.append(&l);
            self.key_bar.append(&bx);
        }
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
        self.prev.set_sensitive(self.offset.get() > 0 || !self.cursor.borrow().is_empty());
        self.next.set_sensitive(more);
        self.submit_btn.set_sensitive(c > 0);
        self.submit_btn.set_label(&if c > 0 { format!("{} {c}", tr("table.submit")) } else { tr("table.submit") });
        if c > 0 {
            self.submit_btn.add_css_class("suggested-action");
        } else {
            self.submit_btn.remove_css_class("suggested-action");
        }
    }

    /// 翻页：非关系库有 cursor 时按 cursor 续取（ES 超过 1 万条后的 search_after），上一页弹出之前的 cursor。
    fn page(self: &Rc<Self>, dir: i64) {
        if !self.relational() {
            let next = self.next_cursor.borrow().clone();
            if dir > 0 && !next.is_empty() {
                let cur = self.cursor.borrow().clone();
                self.cursor_stack.borrow_mut().push(cur);
                self.cursor.replace(next);
            } else if dir < 0 {
                let prev = self.cursor_stack.borrow_mut().pop().unwrap_or_default();
                self.cursor.replace(prev);
            }
        }
        self.offset.set((self.offset.get() + dir * self.limit.get()).max(0));
        self.reload(true);
    }

    async fn count(&self) {
        let mut body = json!({"db": self.db, "table": self.table, "where": self.where_e.text().trim()});
        if !self.catalog.is_empty() {
            body["catalog"] = json!(self.catalog);
        }
        match api::post(&self.server, &format!("/connections/{}/data/count", api::enc(&self.conn.id)), body).await {
            Ok(v) => {
                self.total.set(api::i(&v, "count"));
                self.render_status();
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }

    /// 提交（`dry` 只看将执行的语句）。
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
        if !self.catalog.is_empty() {
            body["catalog"] = json!(self.catalog);
        }
        match api::post(&self.server, &format!("/connections/{}/data/apply", api::enc(&self.conn.id)), body).await {
            Ok(v) => {
                // 关系库的变更集总在一个事务里；非关系库不能保证时 atomic = false
                let atomic = v.get("atomic").and_then(Value::as_bool).unwrap_or(true);
                if dry {
                    let stmts: Vec<String> = api::arr(&v, "statements").iter().filter_map(|s| s.as_str().map(String::from)).collect();
                    self.preview(stmts, atomic).await;
                    return;
                }
                let failed = v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
                if failed >= 0 {
                    let applied = api::i(&v, "applied");
                    if !atomic && applied > 0 {
                        // 前面几处已经生效、不会撤销：重新加载显示真实数据
                        util::toast_error(&trf!("table.applyFailedPartial", n = failed + 1, applied = applied, err = api::s(&v, "error")));
                        self.load(true, true).await;
                    } else {
                        util::toast_error(&trf!(if atomic { "table.applyFailed" } else { "table.applyFailedNone" }, n = failed + 1, err = api::s(&v, "error")));
                    }
                    return;
                }
                util::toast_ok(&trf!("table.applied", n = api::i(&v, "applied")));
                self.load(true, true).await;
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }

    async fn preview(self: &Rc<Self>, stmts: Vec<String>, atomic: bool) {
        let title = tr(if self.relational() { "table.previewSQL" } else { "table.previewCmd" });
        let d = dialogs::Dialog::new(None, &title, 720);
        d.window.set_default_height(420);
        if !atomic && stmts.len() > 1 {
            let row = util::hbox(6);
            let ic = crate::core::icons::image("warning", 14);
            ic.add_css_class("lemi-warning");
            row.append(&ic);
            let l = util::label(&tr("table.nonAtomic"));
            l.add_css_class("lemi-warning");
            l.set_wrap(true);
            l.set_max_width_chars(80);
            row.append(&l);
            d.content.append(&row);
        }
        let ed = SqlEditor::new(&self.language, false);
        ed.set_text(&stmts.join("\n"));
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
        let mut body = json!({"db": self.db, "table": self.table, "column": col, "key": key});
        if !self.catalog.is_empty() {
            body["catalog"] = json!(self.catalog);
        }
        let v = api::post(&self.server, &format!("/connections/{}/data/cell", api::enc(&self.conn.id)), body).await?;
        Ok(v.get("value").cloned().unwrap_or(Value::Null))
    }

    /// 非关系库行菜单的追加项：驱动登记的行菜单（RowCtx：整篇文档按单元格拼回）。
    fn row_menu(self: &Rc<Self>, row: usize) -> Vec<MenuItem> {
        let Some(hook) = drivers::get(&self.conn.driver).and_then(|d| d.row_menu.clone()) else { return Vec::new() };
        let (cols, rows) = self.grid.data_snapshot();
        let Some(cells_row) = rows.get(row).cloned() else { return Vec::new() };
        let map: serde_json::Map<String, Value> = cols.iter().enumerate().map(|(i, c)| (c.name.clone(), cells_row.get(i).cloned().unwrap_or(Value::Null))).collect();
        // 整篇文档：按单元格拼回；有截断的值时拼不完整，交给驱动自己取
        let doc_cells = Value::Object(map.clone());
        let truncated = map.values().any(|v| v.get("$trunc").is_some() || (v.get("$bin").is_some() && v.get("len").and_then(Value::as_u64).map(|n| (gtk::glib::base64_decode(api::s(v, "$bin")).len() as u64) < n).unwrap_or(false)));
        let full_document: Rc<dyn Fn() -> drivers::DocFuture> = Rc::new(move || {
            let doc = if truncated { None } else { Some(cells::cells_to_doc(&doc_cells)) };
            Box::pin(async move { doc })
        });
        let w = Rc::downgrade(self);
        let reload: Rc<dyn Fn()> = Rc::new(move || {
            if let Some(p) = w.upgrade() {
                let p2 = p.clone();
                glib::spawn_future_local(async move { p2.load(true, true).await });
            }
        });
        let ctx = RowCtx {
            server: self.server.clone(),
            conn: self.conn.clone(),
            catalog: self.catalog.clone(),
            db: self.db.clone(),
            table: self.table.clone(),
            row: map,
            key_cols: self.grid.view.model().key_cols.clone(),
            editable: self.grid.view.model().editable,
            full_document,
            reload,
        };
        hook(&ctx)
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
        if self.model == "keyvalue" {
            "key"
        } else {
            "table"
        }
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
        let mut v = json!({"kind": "table", "server": self.server, "connection_id": self.conn.id, "db": self.db, "table": self.table, "where": self.where_e.text(), "order_by": self.order_e.text(), "limit": self.limit.get()});
        if !self.catalog.is_empty() {
            v["catalog"] = json!(self.catalog);
        }
        if self.model == "document" {
            v["projection"] = json!(self.projection());
            v["doc_view"] = json!(self.view.mode());
        }
        v
    }
    fn read_state(&self, max_rows: usize) -> Value {
        let (cols, rows) = self.grid.sample(max_rows);
        let mut st = json!({
            "kind": "table", "title": self.table, "connection_id": self.conn.id, "db": self.db, "table": self.table,
            "where": self.where_e.text(), "order_by": self.effective_order(), "sql": Value::Null, "offset": self.offset.get(),
            "selection": self.grid.selection_info(),
            "visible_rows_sample": {"columns": cols, "rows": rows},
            "total_loaded": self.grid.total(), "has_more": self.result.borrow().as_ref().map(|r| r.has_more).unwrap_or(false),
            "pending_changes": self.changes.get(),
            "error": if self.error.borrow().is_empty() { Value::Null } else { json!(*self.error.borrow()) },
        });
        if !self.relational() {
            st["model"] = json!(self.model);
            if !self.catalog.is_empty() {
                st["catalog"] = json!(self.catalog);
            }
        }
        st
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
        // 没有语言（非关系库的过滤器 / 排序 / 投影）时不补全
        if self.language.is_empty() {
            return;
        }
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
