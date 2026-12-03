//! 导入导出与表操作（与网页版 modules/dataio 一致）：导出表数据或查询结果（服务端流式生成，`api` 拿到一次性链接后
//! `file.download` 存到本机；非关系库另有 NDJSON、文档库按当前条件导出时带投影、PostgreSQL 带 catalog）、
//! CSV / TSV / Excel 导入向导（`file.upload` 预览 → 列映射 → 执行）、整库导出 SQL 文件、
//! 运行 SQL 文件（边上传边执行，进度经实时通道）、复制 SELECT / INSERT 模板、清空 / 删除表（输入表名确认）。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::Conn;
use crate::core::rpc::{call, rpc};
use crate::core::tr;
use crate::features::table::quote_ident;
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::util;

thread_local! {
    static OP_SEQ: Cell<u64> = const { Cell::new(0) };
}

fn new_op() -> String {
    OP_SEQ.with(|s| {
        s.set(s.get() + 1);
        format!("linux-op-{}", s.get())
    })
}

/// 下载一次性链接到用户选的位置，显示进度。
async fn download(server: &str, url: &str, filename: &str) {
    let Some(dest) = dialogs::save_file(None, &tr("common.download"), filename, &[]).await else { return };
    let op = new_op();
    // 取消按请求 id（desktop.md §7：带 op 的操作用 cancel 取消）
    let req = Rc::new(Cell::new(0u64));
    let progress = {
        let req = req.clone();
        util::progress_toast(&trf!("client.file.downloading", name = filename), Some(Box::new(move || rpc().cancel(req.get()))))
    };
    let sub = {
        let op = op.clone();
        let pt = progress.clone();
        rpc().on("file.progress", move |p| {
            if api::s(p, "op") == op {
                let total = api::i(p, "total");
                if total > 0 {
                    pt.set_fraction(api::i(p, "done") as f64 / total as f64);
                } else {
                    pt.pulse();
                }
            }
        })
    };
    let (id, fut) = rpc().call_with_id("file.download", json!({"server": server, "url": url, "dest": dest.to_string_lossy(), "op": op}));
    req.set(id);
    let r = fut.await;
    rpc().off(sub);
    progress.close();
    match r {
        Ok(v) => util::toast_ok(&trf!("client.file.download_done", path = api::s(&v, "path"))),
        Err(e) if e.code == "canceled" => {}
        Err(e) => util::toast_error(&e.text()),
    }
}

/// 有 catalog（PostgreSQL 的数据库）时作为查询参数带上。
fn cat_query(catalog: &str) -> Value {
    if catalog.is_empty() {
        json!({})
    } else {
        json!({"catalog": catalog})
    }
}

// ---------- 导出数据 ----------

/// 导出的对象与条件（网页版 openExport 的参数）。
#[derive(Clone, Debug, Default)]
pub struct ExportOpts {
    /// 数据库（只有 PostgreSQL 用）
    pub catalog: String,
    pub db: String,
    /// 导出这张表 / 集合 / 索引（与 `text` 二选一）
    pub table: Option<String>,
    pub where_: String,
    pub order_by: String,
    /// 导出一条查询的结果（该连接的查询语言）
    pub text: Option<String>,
    /// 文档库的投影 JSON（只取哪些字段）
    pub projection: String,
}

/// 导出表数据（可带当前筛选条件）或一条查询的结果。
pub fn export_dialog(server: &str, conn: &Conn, db: &str, table: Option<&str>, where_: &str, order_by: &str, sql: Option<&str>) {
    export_dialog_ex(server, conn, ExportOpts { db: db.to_string(), table: table.map(String::from), where_: where_.to_string(), order_by: order_by.to_string(), text: sql.map(String::from), ..Default::default() });
}

/// 导出（同网页版 ExportDialog）：CSV / TSV / Excel / JSON / SQL INSERT / Markdown，由服务端流式生成一次性下载链接。
/// 非关系库没有 SQL INSERT，另有 NDJSON（每行一篇文档），默认 JSON；文档库按当前条件导出时带上投影。
pub fn export_dialog_ex(server: &str, conn: &Conn, o: ExportOpts) {
    let (server, conn) = (server.to_string(), conn.clone());
    glib::spawn_future_local(async move {
        let relational = crate::features::drivers::hosts::nav::is_relational(&server, &conn);
        let title = match (&o.table, &o.text) {
            (Some(t), None) => trf!("dataio.exportTitle", name = t),
            _ => tr("dataio.exportResultTitle"),
        };
        let d = Dialog::new(None, &title, 480);
        let grid = gtk::Grid::new();
        grid.set_row_spacing(10);
        grid.set_column_spacing(12);
        let row = Cell::new(0);
        // 一行：标签 + 控件，返回标签（按格式显示 / 隐藏时一起处理）
        let add = |label: &str, w: &gtk::Widget| -> gtk::Box {
            let r = row.get();
            let l = util::label_with_tip(label, "");
            l.set_halign(gtk::Align::End);
            l.set_valign(gtk::Align::Center);
            grid.attach(&l, 0, r, 1, 1);
            w.set_hexpand(true);
            grid.attach(w, 1, r, 1, 1);
            row.set(r + 1);
            l
        };
        let formats: &[&str] = if relational { &["csv", "tsv", "xlsx", "json", "sql", "markdown"] } else { &["csv", "tsv", "xlsx", "json", "ndjson", "markdown"] };
        let fopts: Vec<(String, String)> = formats.iter().map(|f| (f.to_string(), tr(&format!("dataio.formats.{f}")))).collect();
        let fmt = util::dropdown(&fopts, if relational { "csv" } else { "json" });
        add(&tr("dataio.format"), fmt.upcast_ref());
        let has_filter = o.text.is_none() && o.table.is_some() && (!o.where_.trim().is_empty() || !o.order_by.trim().is_empty() || !o.projection.trim().is_empty());
        let scope_opts: Vec<(String, String)> = vec![("filtered".into(), tr("dataio.scopeFiltered")), ("all".into(), tr("dataio.scopeAll"))];
        let scope = util::dropdown(&scope_opts, "filtered");
        if has_filter {
            add(&tr("dataio.scope"), scope.upcast_ref());
        }
        let header = gtk::Switch::new();
        header.set_active(true);
        header.set_halign(gtk::Align::Start);
        let header_l = add(&tr("dataio.header"), header.upcast_ref());
        let null_text = util::entry("", &tr("dataio.nullTextPh"));
        let null_l = add(&tr("dataio.nullText"), null_text.upcast_ref());
        let sql_table = util::entry(o.table.as_deref().unwrap_or(""), "");
        let sql_l = add(&tr("dataio.sqlTable"), sql_table.upcast_ref());
        let max_rows = util::entry("", &tr("dataio.maxRowsPh"));
        add(&tr("dataio.maxRows"), max_rows.upcast_ref());
        let filename = util::entry("", &tr("dataio.filenamePh"));
        add(&tr("dataio.filename"), filename.upcast_ref());
        d.content.append(&grid);
        // 按格式显示相关的项：表头只对 CSV / TSV / Excel；NULL 文字不对 JSON / SQL / NDJSON；表名只对 SQL
        let sync = {
            let (fmt, fopts) = (fmt.clone(), fopts.clone());
            let (header, header_l, null_text, null_l, sql_table, sql_l) = (header.clone(), header_l.clone(), null_text.clone(), null_l.clone(), sql_table.clone(), sql_l.clone());
            move || {
                let f = util::dropdown_value(&fmt, &fopts);
                let tabular = matches!(f.as_str(), "csv" | "tsv" | "xlsx");
                header.set_visible(tabular);
                header_l.set_visible(tabular);
                let nt = !matches!(f.as_str(), "json" | "sql" | "ndjson");
                null_text.set_visible(nt);
                null_l.set_visible(nt);
                let sq = f == "sql";
                sql_table.set_visible(sq);
                sql_l.set_visible(sq);
            }
        };
        sync();
        fmt.connect_selected_notify(move |_| sync());
        // 说明放进底部左侧的「i」
        d.footer_start.append(&util::info_tip(&tr("dataio.exportHint")));
        d.add_button(&tr("common.cancel"), "cancel", "");
        let ok = d.add_button(&tr("common.download"), "ok", "primary");
        d.set_default(&ok);
        if d.run().await.as_deref() != Some("ok") {
            d.close();
            return;
        }
        let f = util::dropdown_value(&fmt, &fopts);
        let mut body = json!({"db": o.db, "format": f, "header": header.is_active(), "null_text": null_text.text().to_string()});
        if !o.catalog.is_empty() {
            body["catalog"] = json!(o.catalog);
        }
        if let Some(q) = &o.text {
            // 查询文本字段为 text（sql 兼容旧服务器）
            body["text"] = json!(q);
            body["sql"] = json!(q);
        } else if let Some(t) = &o.table {
            body["table"] = json!(t);
            if !has_filter || util::dropdown_value(&scope, &scope_opts) == "filtered" {
                body["where"] = json!(o.where_);
                body["order_by"] = json!(o.order_by);
                if !o.projection.trim().is_empty() {
                    body["projection"] = json!(o.projection);
                }
            }
        }
        if f == "sql" {
            let st = sql_table.text().trim().to_string();
            body["sql_table"] = json!(if st.is_empty() { o.table.clone().unwrap_or_else(|| "result".into()) } else { st });
        }
        if let Ok(n) = max_rows.text().trim().parse::<i64>() {
            if n > 0 {
                body["max_rows"] = json!(n);
            }
        }
        if !filename.text().trim().is_empty() {
            body["filename"] = json!(filename.text().trim());
        }
        d.close();
        match api::post(&server, &format!("/connections/{}/export", api::enc(&conn.id)), body).await {
            Ok(v) => download(&server, api::s(&v, "url"), api::s(&v, "filename")).await,
            Err(e) => util::toast_error(&e.text()),
        }
    });
}

// ---------- 整库导出 SQL ----------

pub fn dump_dialog(server: &str, conn: &Conn, db: &str, preselect: Vec<String>) {
    dump_dialog_cat(server, conn, "", db, preselect);
}

/// 整库导出 SQL；`catalog` 为 PostgreSQL 的数据库（空 = 连接设置的默认数据库）。
pub fn dump_dialog_cat(server: &str, conn: &Conn, catalog: &str, db: &str, preselect: Vec<String>) {
    let (server, conn, catalog, db) = (server.to_string(), conn.clone(), catalog.to_string(), db.to_string());
    glib::spawn_future_local(async move {
        let mysql = conn.driver == "mysql";
        let d = Dialog::new(None, &trf!("dataio.dumpTitle", db = db), 560);
        d.window.set_default_height(560);
        let objs = match api::get_q(&server, &format!("/connections/{}/databases/{}/objects", api::enc(&conn.id), api::enc(&db)), cat_query(&catalog)).await {
            Ok(v) => {
                let mut list: Vec<(String, bool)> = api::arr(&v, "tables").iter().map(|t| (api::s(t, "name").to_string(), false)).collect();
                list.extend(api::arr(&v, "views").iter().map(|t| (api::s(t, "name").to_string(), true)));
                list
            }
            Err(e) => {
                util::toast_error(&e.text());
                d.close();
                return;
            }
        };
        let picked: Rc<RefCell<HashMap<String, bool>>> = Rc::new(RefCell::new(objs.iter().map(|(n, _)| (n.clone(), preselect.is_empty() || preselect.contains(n))).collect()));
        let content_opts: Vec<(String, String)> = vec![("both".into(), tr("dataio.both")), ("structure".into(), tr("dataio.structureOnly")), ("data".into(), tr("dataio.dataOnly"))];
        let content = util::dropdown(&content_opts, "both");
        let g = util::FormGrid::new();
        g.add(&tr("dataio.content"), "", &content);
        let sw = |label: &str, tip: &str, on: bool| {
            let s = gtk::Switch::new();
            s.set_active(on);
            s.set_halign(gtk::Align::Start);
            g.add(label, tip, &s);
            s
        };
        let extended = sw(&tr("dataio.extendedInsert"), &tr("dataio.extendedInsertHelp"), true);
        let drop = sw(&tr("dataio.includeDrop"), &tr("dataio.includeDropHelp"), true);
        let create_db = if mysql { Some(sw(&tr("dataio.createDatabase"), "", false)) } else { None };
        let keep_definer = if mysql { Some(sw(&tr("dataio.keepDefiner"), &tr("dataio.keepDefinerHelp"), false)) } else { None };
        let gzip = sw(&tr("dataio.gzip"), "", false);
        d.content.append(&g.grid);
        let lh = util::hbox(6);
        lh.append(&util::label_with_tip(&tr("dataio.objects"), &tr("dataio.allObjectsHint")));
        lh.append(&util::spacer());
        let all = gtk::Button::with_label(&tr("dataio.selectAll"));
        all.add_css_class("flat");
        let none = gtk::Button::with_label(&tr("dataio.selectNone"));
        none.add_css_class("flat");
        lh.append(&all);
        lh.append(&none);
        d.content.append(&lh);
        let list = util::vbox(1);
        let lsw = gtk::ScrolledWindow::new();
        lsw.set_child(Some(&list));
        lsw.set_vexpand(true);
        lsw.set_min_content_height(200);
        d.content.append(&lsw);
        let checks: Rc<RefCell<Vec<gtk::CheckButton>>> = Rc::new(RefCell::new(Vec::new()));
        for (n, view) in &objs {
            let c = gtk::CheckButton::with_label(&if *view { format!("{n}  ({})", tr("ddl.kinds.view")) } else { n.clone() });
            c.set_active(picked.borrow().get(n).copied().unwrap_or(false));
            let p = picked.clone();
            let n2 = n.clone();
            c.connect_toggled(move |c| {
                p.borrow_mut().insert(n2.clone(), c.is_active());
            });
            list.append(&c);
            checks.borrow_mut().push(c);
        }
        if objs.is_empty() {
            list.append(&util::muted(&tr("dataio.noObjects")));
        }
        {
            let cs = checks.clone();
            all.connect_clicked(move |_| cs.borrow().iter().for_each(|c| c.set_active(true)));
            let cs = checks.clone();
            none.connect_clicked(move |_| cs.borrow().iter().for_each(|c| c.set_active(false)));
        }
        d.add_button(&tr("common.cancel"), "cancel", "");
        let ok = d.add_button(&tr("common.download"), "ok", "primary");
        d.set_default(&ok);
        loop {
            if d.run().await.as_deref() != Some("ok") {
                d.close();
                return;
            }
            let sel: Vec<String> = objs.iter().filter(|(n, _)| picked.borrow().get(n).copied().unwrap_or(false)).map(|(n, _)| n.clone()).collect();
            if sel.is_empty() {
                util::toast_error(&tr("dataio.mustSelect"));
                continue;
            }
            let c = util::dropdown_value(&content, &content_opts);
            let mut body = json!({
                // SQLite 只有 main；其余（MySQL 的库、PostgreSQL 的模式）按当前库
                "databases": [if conn.driver == "sqlite" { "main".to_string() } else { db.clone() }],
                "no_data": c == "structure", "no_structure": c == "data", "no_drop": !drop.is_active(),
                "extended_insert": extended.is_active(), "gzip": gzip.is_active(),
            });
            if let Some(s) = &create_db {
                body["create_database"] = json!(s.is_active());
            }
            if let Some(s) = &keep_definer {
                body["keep_definer"] = json!(s.is_active());
            }
            if sel.len() != objs.len() {
                body["tables"] = json!(sel);
            }
            if !catalog.is_empty() {
                body["catalog"] = json!(catalog);
            }
            d.close();
            match api::post(&server, &format!("/connections/{}/dump/export", api::enc(&conn.id)), body).await {
                Ok(v) => download(&server, api::s(&v, "url"), api::s(&v, "filename")).await,
                Err(e) => util::toast_error(&e.text()),
            }
            return;
        }
    });
}

// ---------- 导入 ----------

pub fn import_dialog(server: &str, conn: &Conn, db: &str, table: &str) {
    import_dialog_cat(server, conn, "", db, table);
}

/// 导入到表；`catalog` 为 PostgreSQL 的数据库（空 = 连接设置的默认数据库）。
/// 非关系库（同网页版 ImportDialog）：另外接受 JSON（文档数组）与 NDJSON（每行一篇），文档原样写入、不需要映射；
/// 表格文件按字段映射，字段是集合里已有的顶层字段加上文件表头；出错时停止（已导入的保留）或跳过出错的文档。
pub fn import_dialog_cat(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str) {
    let (server, conn, catalog, db, table) = (server.to_string(), conn.clone(), catalog.to_string(), db.to_string(), table.to_string());
    glib::spawn_future_local(async move {
        let relational = crate::features::drivers::hosts::nav::is_relational(&server, &conn);
        let d = Dialog::new(None, &trf!("dataio.importTitle", name = table), 640);
        d.window.set_default_height(560);
        let cols: Vec<String> = match api::get_q(&server, &format!("/connections/{}/databases/{}/tables/{}", api::enc(&conn.id), api::enc(&db), api::enc(&table)), cat_query(&catalog)).await {
            Ok(v) if relational => api::arr(&v, "columns").iter().filter(|c| api::s(c, "generated").is_empty()).map(|c| api::s(c, "name").to_string()).collect(),
            // 文档库：集合里已有的顶层字段
            Ok(v) => api::arr(&v, "fields").iter().map(|f| api::s(f, "name").to_string()).filter(|n| !n.is_empty() && !n.contains('.')).collect(),
            Err(e) if relational => {
                util::toast_error(&e.text());
                return;
            }
            // 新集合或取不到结构：按文件表头新建字段
            Err(_) => Vec::new(),
        };
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        d.content.append(&stack);
        // 第一步：选文件
        let s1 = util::vbox(10);
        let pick = util::button(Some("upload"), &tr("dataio.chooseFile"));
        let pick_row = util::hbox(6);
        pick_row.append(&pick);
        pick_row.append(&util::info_tip(&tr(if relational { "dataio.importFileTypes" } else { "dataio.importFileTypesDocs" })));
        s1.append(&pick_row);
        let file_l = util::muted("");
        s1.append(&file_l);
        stack.add_named(&s1, Some("file"));
        // 第二步：映射
        let s2 = util::vbox(8);
        let g = util::FormGrid::new();
        let sheet_dd = gtk::DropDown::from_strings(&[]);
        g.add(&tr("dataio.sheet"), "", &sheet_dd);
        let header = gtk::Switch::new();
        header.set_active(true);
        header.set_halign(gtk::Align::Start);
        g.add(&tr("dataio.hasHeader"), "", &header);
        let empty_null = gtk::Switch::new();
        empty_null.set_active(true);
        empty_null.set_halign(gtk::Align::Start);
        g.add(&tr("dataio.emptyAsNull"), "", &empty_null);
        let null_text = util::entry("", &tr("dataio.nullMarkerPh"));
        g.add(&tr("dataio.nullMarker"), "", &null_text);
        // 文档库一般不能整体撤销：出错时停止（已导入的保留）或跳过出错的文档
        let policy_opts: Vec<(String, String)> = if relational {
            vec![("rollback".into(), tr("dataio.rollbackAll")), ("skip".into(), tr("dataio.skipBadRows"))]
        } else {
            vec![("rollback".into(), tr("dataio.stopOnErrorDocs")), ("skip".into(), tr("dataio.skipBadDocs"))]
        };
        let policy = util::dropdown(&policy_opts, "rollback");
        g.add(&tr("dataio.errorPolicy"), "", &policy);
        s2.append(&g.grid);
        s2.append(&util::heading(&tr("dataio.mapping")));
        let map_box = util::vbox(4);
        let msw = gtk::ScrolledWindow::new();
        msw.set_child(Some(&map_box));
        msw.set_vexpand(true);
        msw.set_min_content_height(200);
        s2.append(&msw);
        stack.add_named(&s2, Some("map"));
        // 第三步：结果
        let s3 = util::vbox(8);
        stack.add_named(&s3, Some("done"));
        let err = util::message_box("error", "");
        err.set_visible(false);
        d.content.append(&err);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let ok = d.add_button(&tr("dataio.doImport"), "ok", "primary");
        ok.set_sensitive(false);
        let preview: Rc<RefCell<Value>> = Rc::new(RefCell::new(Value::Null));
        let file_path: Rc<RefCell<Option<std::path::PathBuf>>> = Rc::new(RefCell::new(None));
        let mapping_dds: Rc<RefCell<Vec<(String, gtk::DropDown)>>> = Rc::new(RefCell::new(Vec::new()));
        let render_map = {
            let preview = preview.clone();
            let map_box = map_box.clone();
            let header = header.clone();
            let cols = cols.clone();
            let mapping_dds = mapping_dds.clone();
            Rc::new(move || {
                util::clear_box(&map_box);
                mapping_dds.borrow_mut().clear();
                let pv = preview.borrow().clone();
                // JSON / NDJSON 文档：原样写入，不需要映射（列出文件里的字段与几篇样例）
                if matches!(api::s(&pv, "format"), "json" | "ndjson") {
                    map_box.append(&util::message_box("hint", &tr("dataio.docsAsIs")));
                    let fields: Vec<String> = api::arr(&pv, "fields").iter().filter_map(|f| f.as_str().map(String::from)).collect();
                    if !fields.is_empty() {
                        let l = util::label(&fields.join(", "));
                        l.add_css_class("lemi-mono");
                        l.add_css_class("lemi-small");
                        l.set_wrap(true);
                        l.set_max_width_chars(80);
                        map_box.append(&l);
                    }
                    for doc in api::arr(&pv, "docs").iter().take(8) {
                        let l = util::muted_line(&crate::widgets::grid::cells::compact_json(doc, 200));
                        l.add_css_class("lemi-mono");
                        l.add_css_class("lemi-small");
                        map_box.append(&l);
                    }
                    return;
                }
                let sample: Vec<Vec<String>> = api::arr(&pv, "sample").iter().map(|r| r.as_array().map(|a| a.iter().map(crate::core::model::value_text).collect()).unwrap_or_default()).collect();
                let n = sample.iter().map(|r| r.len()).max().unwrap_or(0);
                let hdr = header.is_active();
                let file_cols: Vec<String> = (0..n).map(|i| if hdr { sample.first().and_then(|r| r.get(i)).cloned().filter(|s| !s.is_empty()).unwrap_or_else(|| trf!("dataio.colN", n = i + 1)) } else { trf!("dataio.colN", n = i + 1) }).collect();
                // 文档库的映射目标：已有字段加上文件表头里的新字段
                let mut cols = cols.clone();
                if !relational && hdr {
                    for h in sample.first().into_iter().flatten() {
                        let h = h.trim();
                        if !h.is_empty() && !cols.iter().any(|c| c == h) {
                            cols.push(h.to_string());
                        }
                    }
                }
                let mut opts: Vec<(String, String)> = vec![("-1".into(), tr("dataio.skipColumn"))];
                opts.extend(file_cols.iter().enumerate().map(|(i, c)| (i.to_string(), c.clone())));
                let norm = |s: &str| s.trim().to_lowercase().replace([' ', '_', '-', '.'], "");
                let mut used: Vec<usize> = Vec::new();
                for (k, col) in cols.iter().enumerate() {
                    let auto = if hdr {
                        file_cols.iter().position(|h| h.trim().eq_ignore_ascii_case(col)).or_else(|| file_cols.iter().position(|h| norm(h) == norm(col))).filter(|i| !used.contains(i))
                    } else if k < n {
                        Some(k)
                    } else {
                        None
                    };
                    if let Some(i) = auto {
                        used.push(i);
                    }
                    let row = util::hbox(8);
                    let l = util::label(col);
                    l.add_css_class("lemi-mono");
                    l.set_size_request(180, -1);
                    row.append(&l);
                    row.append(&gtk::Label::new(Some("←")));
                    let dd = util::dropdown(&opts, &auto.map(|i| i.to_string()).unwrap_or_else(|| "-1".into()));
                    dd.set_hexpand(true);
                    row.append(&dd);
                    map_box.append(&row);
                    mapping_dds.borrow_mut().push((col.clone(), dd));
                }
            })
        };
        let upload = {
            let preview = preview.clone();
            let server = server.clone();
            let conn_id = conn.id.clone();
            let sheet_dd = sheet_dd.clone();
            let err = err.clone();
            let stack = stack.clone();
            let ok = ok.clone();
            let render_map = render_map.clone();
            let file_path = file_path.clone();
            Rc::new(move |sheet: String| {
                let Some(path) = file_path.borrow().clone() else { return };
                let (preview, server, conn_id, sheet_dd, err, stack, ok, render_map) = (preview.clone(), server.clone(), conn_id.clone(), sheet_dd.clone(), err.clone(), stack.clone(), ok.clone(), render_map.clone());
                glib::spawn_future_local(async move {
                    let mut form = Map::new();
                    if !sheet.is_empty() {
                        form.insert("sheet".into(), json!(sheet));
                    }
                    let r = call("file.upload", json!({"server": server, "path": format!("/api/v1/connections/{}/import/preview", api::enc(&conn_id)), "file": path.to_string_lossy(), "form": form})).await;
                    match r {
                        Ok(v) => {
                            err.set_visible(false);
                            let sheets: Vec<String> = api::arr(&v, "sheets").iter().filter_map(|x| x.as_str().map(String::from)).collect();
                            if !sheets.is_empty() && sheet.is_empty() {
                                let m = gtk::StringList::new(&sheets.iter().map(String::as_str).collect::<Vec<_>>());
                                sheet_dd.set_model(Some(&m));
                            }
                            sheet_dd.set_visible(!sheets.is_empty());
                            preview.replace(v);
                            render_map();
                            stack.set_visible_child_name("map");
                            ok.set_sensitive(true);
                        }
                        Err(e) => {
                            err.set_text(&e.text());
                            err.set_visible(true);
                        }
                    }
                });
            })
        };
        {
            let up = upload.clone();
            let file_l = file_l.clone();
            let file_path = file_path.clone();
            pick.connect_clicked(move |b| {
                let up = up.clone();
                let file_l = file_l.clone();
                let file_path = file_path.clone();
                let parent = util::root_window(b);
                glib::spawn_future_local(async move {
                    let docs: &[(&str, &[&str])] = &[("JSON / NDJSON / CSV / TSV / Excel", &["*.json", "*.ndjson", "*.jsonl", "*.csv", "*.tsv", "*.txt", "*.xlsx"])];
                    let tables: &[(&str, &[&str])] = &[("CSV / TSV / Excel", &["*.csv", "*.tsv", "*.txt", "*.xlsx"])];
                    if let Some(p) = dialogs::open_file(parent.as_ref(), &tr("dataio.chooseFile"), if relational { tables } else { docs }).await {
                        file_l.set_text(&p.to_string_lossy());
                        file_path.replace(Some(p));
                        up(String::new());
                    }
                });
            });
            let rm = render_map.clone();
            header.connect_active_notify(move |_| rm());
            let up = upload.clone();
            sheet_dd.connect_selected_notify(move |dd| {
                if let Some(s) = dd.selected_item().and_downcast::<gtk::StringObject>() {
                    up(s.string().to_string());
                }
            });
        }
        loop {
            let r = d.run().await;
            if r.as_deref() != Some("ok") {
                d.close();
                return;
            }
            if stack.visible_child_name().as_deref() == Some("done") {
                d.close();
                return;
            }
            let mut m = Map::new();
            for (col, dd) in mapping_dds.borrow().iter() {
                let i = dd.selected() as i64 - 1;
                if i >= 0 {
                    m.insert(col.clone(), json!(i));
                }
            }
            let pv = preview.borrow().clone();
            let doc_file = matches!(api::s(&pv, "format"), "json" | "ndjson");
            if m.is_empty() && !doc_file {
                util::toast_error(&tr("dataio.noMapping"));
                continue;
            }
            let sheet = sheet_dd.selected_item().and_downcast::<gtk::StringObject>().map(|s| s.string().to_string()).unwrap_or_default();
            ok.set_sensitive(false);
            let mut body = json!({
                "import_id": api::s(&pv, "import_id"), "db": db, "table": table, "sheet": sheet, "header": header.is_active(), "mapping": m,
                "empty_as_null": empty_null.is_active(), "null_text": null_text.text().to_string(), "skip_errors": util::dropdown_value(&policy, &policy_opts) == "skip",
            });
            if !catalog.is_empty() {
                body["catalog"] = json!(catalog);
            }
            let r = api::post(&server, &format!("/connections/{}/import/run", api::enc(&conn.id)), body).await;
            ok.set_sensitive(true);
            match r {
                Ok(v) => {
                    util::clear_box(&s3);
                    let failed = api::i(&v, "failed");
                    let msg = match (relational, failed > 0) {
                        (true, true) => trf!("dataio.importedWithFailed", n = api::i(&v, "inserted"), f = failed),
                        (true, false) => trf!("dataio.imported", n = api::i(&v, "inserted")),
                        (false, true) => trf!("dataio.importedDocsWithFailed", n = api::i(&v, "inserted"), f = failed),
                        (false, false) => trf!("dataio.importedDocs", n = api::i(&v, "inserted")),
                    };
                    s3.append(&util::message_box("ok", &msg));
                    s3.append(&util::muted(&trf!("dataio.duration", ms = api::i(&v, "duration_ms"))));
                    let errs: Vec<String> = api::arr(&v, "errors").iter().map(crate::core::model::value_text).collect();
                    if !errs.is_empty() {
                        s3.append(&util::heading(&tr("dataio.importErrors")));
                        let (sw, tv) = util::text_area(&errs.join("\n"), true, 8);
                        tv.set_editable(false);
                        s3.append(&sw);
                    }
                    stack.set_visible_child_name("done");
                    ok.set_label(&tr("common.done"));
                }
                Err(e) => {
                    err.set_text(&e.text());
                    err.set_visible(true);
                    if e.code == "import_expired" {
                        stack.set_visible_child_name("file");
                    }
                }
            }
        }
    });
}

// ---------- 运行 SQL 文件 ----------

pub fn run_sql_file_dialog(server: &str, conn: &Conn, db: &str) {
    run_sql_file_dialog_cat(server, conn, "", db);
}

/// 运行 SQL 文件；`catalog` 为 PostgreSQL 的数据库（空 = 连接设置的默认数据库）。
pub fn run_sql_file_dialog_cat(server: &str, conn: &Conn, catalog: &str, db: &str) {
    let (server, conn, catalog, db) = (server.to_string(), conn.clone(), catalog.to_string(), db.to_string());
    glib::spawn_future_local(async move {
        // 目标库：MySQL 的库、PostgreSQL 的模式（SQLite 只有 main）
        let has_db = conn.driver == "mysql" || conn.driver == "postgres";
        let d = Dialog::new(None, &tr("dataio.runTitle"), 520);
        let g = util::FormGrid::new();
        let file_row = util::hbox(6);
        let file_l = util::muted("");
        util::ellipsize(&file_l);
        file_l.set_hexpand(true);
        let pick = util::button(Some("upload"), &tr("dataio.chooseFile"));
        file_row.append(&file_l);
        file_row.append(&pick);
        g.add(&tr("dataio.file"), &tr("dataio.fileTypes"), &file_row);
        let target = util::entry(&db, "");
        if has_db {
            g.add(&tr("dataio.targetDb"), &tr("dataio.targetDbHelp"), &target);
        }
        let policy_opts: Vec<(String, String)> = vec![("stop".into(), tr("dataio.stopOnError")), ("continue".into(), tr("dataio.continueOnError"))];
        let policy = util::dropdown(&policy_opts, "stop");
        g.add(&tr("dataio.onError"), "", &policy);
        d.content.append(&g.grid);
        let pb = gtk::ProgressBar::new();
        pb.set_show_text(true);
        pb.set_visible(false);
        d.content.append(&pb);
        let result = util::vbox(6);
        d.content.append(&result);
        let path: Rc<RefCell<Option<std::path::PathBuf>>> = Rc::new(RefCell::new(None));
        {
            let path = path.clone();
            let file_l = file_l.clone();
            pick.connect_clicked(move |b| {
                let path = path.clone();
                let file_l = file_l.clone();
                let parent = util::root_window(b);
                glib::spawn_future_local(async move {
                    if let Some(p) = dialogs::open_file(parent.as_ref(), &tr("dataio.chooseFile"), &[("SQL", &["*.sql", "*.sql.gz", "*.gz"])]).await {
                        file_l.set_text(&p.to_string_lossy());
                        path.replace(Some(p));
                    }
                });
            });
        }
        d.add_button(&tr("common.close"), "cancel", "");
        let run = d.add_button(&tr("dataio.run"), "ok", "primary");
        loop {
            if d.run().await.as_deref() != Some("ok") {
                d.close();
                return;
            }
            let Some(p) = path.borrow().clone() else { continue };
            if conn.is_prod() && !dialogs::confirm(Some(&d.window), &tr("dataio.prodRunTitle"), &trf!("dataio.prodRunHint", name = conn.name), &tr("dataio.run"), true).await {
                continue;
            }
            run.set_sensitive(false);
            pb.set_visible(true);
            pb.set_fraction(0.0);
            util::clear_box(&result);
            let size = std::fs::metadata(&p).map(|m| m.len()).unwrap_or(0);
            let gz = p.to_string_lossy().ends_with(".gz");
            let sub = {
                let pb = pb.clone();
                let cid = conn.id.clone();
                let srv = server.clone();
                rpc().on("server.event", move |e| {
                    if api::s(e, "server") != srv || api::s(e, "t") != "dump_import_progress" {
                        return;
                    }
                    let d = e.get("d").cloned().unwrap_or(Value::Null);
                    if api::s(&d, "connection_id") != cid {
                        return;
                    }
                    let total = api::i(&d, "total").max(if gz { 0 } else { size as i64 });
                    if total > 0 {
                        pb.set_fraction((api::i(&d, "bytes") as f64 / total as f64).min(1.0));
                    } else {
                        pb.pulse();
                    }
                    let mut t = trf!("dataio.statements", n = api::i(&d, "statements"));
                    let errs = api::i(&d, "errors");
                    if errs > 0 {
                        t.push_str(&format!(" · {}", trf!("dataio.errorsN", n = errs)));
                    }
                    let table = api::s(&d, "table");
                    if !table.is_empty() {
                        t.push_str(&format!(" · {}", trf!("dataio.currentTable", t = table)));
                    }
                    pb.set_text(Some(&t));
                })
            };
            let mut form = json!({"db": if has_db { target.text().to_string() } else { String::new() }, "continue_on_error": if util::dropdown_value(&policy, &policy_opts) == "continue" { "true" } else { "false" }, "size": size.to_string()});
            if !catalog.is_empty() {
                form["catalog"] = json!(catalog);
            }
            let r = call("file.upload", json!({"server": server, "path": format!("/api/v1/connections/{}/dump/import", api::enc(&conn.id)), "file": p.to_string_lossy(), "form": form})).await;
            rpc().off(sub);
            run.set_sensitive(true);
            pb.set_fraction(1.0);
            let show = |v: &Value| {
                let g = |a: &str, b: &str| v.get(a).or_else(|| v.get(b)).cloned().unwrap_or(Value::Null);
                let n = g("statements", "Statements").as_i64().unwrap_or(0);
                let e = g("errors", "Errors").as_i64().unwrap_or(0);
                let msg = if e > 0 { trf!("dataio.doneWithErrors", n = n, e = e) } else { trf!("dataio.doneOk", n = n) };
                result.append(&util::message_box(if e > 0 { "error" } else { "ok" }, &msg));
                let list = g("error_list", "ErrorList");
                let lines: Vec<String> = list
                    .as_array()
                    .into_iter()
                    .flatten()
                    .map(|x| {
                        let gx = |a: &str, b: &str| x.get(a).or_else(|| x.get(b)).map(crate::core::model::value_text).unwrap_or_default();
                        format!("#{} L{}: {}", gx("index", "Index"), gx("line", "Line"), gx("error", "Error"))
                    })
                    .collect();
                if !lines.is_empty() {
                    let (sw, tv) = util::text_area(&lines.join("\n"), true, 6);
                    tv.set_editable(false);
                    result.append(&sw);
                }
                if !g("complete", "Complete").as_bool().unwrap_or(true) {
                    result.append(&util::message_box("error", &tr("dataio.incomplete")));
                }
            };
            match r {
                Ok(v) => show(&v),
                Err(e) => {
                    result.append(&util::message_box("error", &format!("{}：{}", tr("dataio.failed"), e.text())));
                    if !e.extra.is_null() {
                        show(&e.extra);
                    }
                }
            }
            ctx().invalidate_conns(&server);
        }
    });
}

// ---------- 模板与危险操作 ----------

const RESERVED: &str = "add all alter and as asc between by case check column constraint create cross current_date current_time current_timestamp database default delete desc distinct drop else end exists false for foreign from full group having in index inner insert interval into is join key left like limit match natural not null on or order outer primary references right rowid select set table then to true union unique update using values when where with abort action after analyze attach autoincrement before begin cascade cast collate commit conflict deferrable deferred detach each escape except exclusive explain fail glob if ignore immediate indexed initially instead intersect isnull notnull of offset plan pragma query raise recursive regexp reindex release rename replace restrict rollback row savepoint temp temporary transaction trigger vacuum view virtual change condition div dual fulltext keys kill lock long modify mod option outfile range read regexp rlike schema separator show spatial sql ssl status usage use utc_date write xor year zerofill";

/// 只在需要时加引号：普通标识符原样输出（与网页版 maybeQuote 一致）。
fn maybe_quote(name: &str, d: &str) -> String {
    let plain = !name.is_empty() && name.chars().next().map(|c| c.is_ascii_alphabetic() || c == '_').unwrap_or(false) && name.chars().all(|c| c.is_ascii_alphanumeric() || c == '_');
    if plain && !RESERVED.split(' ').any(|w| w.eq_ignore_ascii_case(name)) {
        name.to_string()
    } else {
        quote_ident(name, d)
    }
}

pub fn copy_template(server: &str, conn: &Conn, db: &str, table: &str, insert: bool) {
    copy_template_cat(server, conn, "", db, table, insert);
}

/// 复制 SELECT / INSERT 模板；`catalog` 为 PostgreSQL 的数据库。
pub fn copy_template_cat(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, insert: bool) {
    let (server, conn, catalog, db, table) = (server.to_string(), conn.clone(), catalog.to_string(), db.to_string(), table.to_string());
    glib::spawn_future_local(async move {
        match api::get_q(&server, &format!("/connections/{}/databases/{}/tables/{}", api::enc(&conn.id), api::enc(&db), api::enc(&table)), cat_query(&catalog)).await {
            Ok(v) => {
                let d = conn.driver.as_str();
                let cols = api::arr(&v, "columns");
                let text = if insert {
                    let use_: Vec<&Value> = cols.iter().filter(|c| !api::b(c, "auto_increment") && api::s(c, "generated").is_empty()).collect();
                    format!(
                        "INSERT INTO {} ({})\nVALUES ({});",
                        maybe_quote(&table, d),
                        use_.iter().map(|c| maybe_quote(api::s(c, "name"), d)).collect::<Vec<_>>().join(", "),
                        use_.iter().map(|_| "?").collect::<Vec<_>>().join(", ")
                    )
                } else {
                    let list = if cols.is_empty() { "*".to_string() } else { cols.iter().map(|c| maybe_quote(api::s(c, "name"), d)).collect::<Vec<_>>().join(", ") };
                    format!("SELECT {list}\nFROM {};", maybe_quote(&table, d))
                };
                util::copy_text(&text);
                util::toast_info(&tr("dataio.copiedTemplate"));
            }
            Err(e) => util::toast_error(&e.text()),
        }
    });
}

/// 清空或删除表：输入表名确认，生产库再确认一次，经临时会话执行。
pub fn danger_table_op(server: &str, conn: &Conn, db: &str, table: &str, op: &str) {
    danger_table_op_cat(server, conn, "", db, table, op);
}

/// 清空或删除表；`catalog` 为 PostgreSQL 的数据库（会话开在这个数据库上）。
pub fn danger_table_op_cat(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, op: &str) {
    let (server, conn, catalog, db, table, op) = (server.to_string(), conn.clone(), catalog.to_string(), db.to_string(), table.to_string(), op.to_string());
    glib::spawn_future_local(async move {
        let d = conn.driver.as_str();
        let name = if d == "mysql" && !db.is_empty() { format!("{}.{}", quote_ident(&db, d), quote_ident(&table, d)) } else { quote_ident(&table, d) };
        let sql = if op == "drop" {
            format!("DROP TABLE {name}")
        } else if d == "sqlite" {
            format!("DELETE FROM {name}")
        } else {
            format!("TRUNCATE TABLE {name}")
        };
        let drop = op == "drop";
        let ok_text = tr(if drop { "dataio.drop" } else { "dataio.truncate" }).trim_end_matches('…').to_string();
        let ok = dialogs::type_confirm(
            None,
            &trf!(if drop { "dataio.dropTitle" } else { "dataio.truncateTitle" }, name = table),
            &tr(if drop { "dataio.dropHint" } else { "dataio.truncateHint" }),
            &trf!("dataio.typeToConfirm", name = table),
            &table,
            &sql,
            &ok_text,
        )
        .await;
        if !ok {
            return;
        }
        if conn.is_prod() && !dialogs::confirm(None, &tr("dataio.prodDangerTitle"), &trf!("dataio.prodDangerHint", conn = conn.name, sql = sql), &tr("common.confirm"), true).await {
            return;
        }
        let mut sbody = json!({"db": db});
        if !catalog.is_empty() {
            sbody["catalog"] = json!(catalog);
        }
        let sid = match api::post(&server, &format!("/connections/{}/sessions", api::enc(&conn.id)), sbody).await {
            Ok(v) => api::s(&v, "id").to_string(),
            Err(e) => {
                util::toast_error(&e.text());
                return;
            }
        };
        let r = api::post(&server, &format!("/sessions/{}/execute", api::enc(&sid)), json!({"sql": sql, "text": sql})).await;
        let _ = api::del(&server, &format!("/sessions/{}", api::enc(&sid))).await;
        match r {
            Ok(v) => {
                if let Some(bad) = api::arr(&v, "results").iter().find(|x| api::s(x, "kind") == "error") {
                    util::toast_error(api::s(bad, "error"));
                    return;
                }
                util::toast_ok(&trf!(if drop { "dataio.dropped" } else { "dataio.truncated" }, name = table));
                if drop {
                    if let Some(wb) = crate::app::workbench() {
                        for t in wb.tabs() {
                            if t.page.server() == server && t.page.conn_id() == conn.id && t.page.db() == db && t.page.table() == table && matches!(t.page.kind(), "table" | "designer") {
                                wb.remove(&t.id);
                            }
                        }
                    }
                }
                let _ = call("lang.invalidate", json!({"server": server, "connection_id": conn.id})).await;
                if let Some(m) = crate::app::main() {
                    let ws = ctx().conn_workspace(&server, &conn.id).unwrap_or_default();
                    m.sidebar.explorer.reload_workspace(&server, &ws);
                }
            }
            Err(e) => util::toast_error(&e.text()),
        }
    });
}
