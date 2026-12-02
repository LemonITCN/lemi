//! 表结构设计器（与网页版 DesignerTab 一致）：读表结构成草稿，分区编辑列 / 索引 / 外键 / 表选项；
//! 后端按差异生成 DDL（`/designer`），执行前预览；生产连接执行前再确认。新建表时从一列自增主键 id 开始。

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};

use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::{Conn, QueryResult};
use crate::core::tr;
use crate::trf;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, util};

const MYSQL_TYPES: &[&str] = &[
    "int", "int unsigned", "bigint", "bigint unsigned", "tinyint", "tinyint(1)", "smallint", "mediumint", "decimal(10,2)", "float", "double", "bit(1)",
    "varchar(255)", "varchar(64)", "char(36)", "text", "mediumtext", "longtext", "json", "enum('a','b')", "set('a','b')",
    "date", "datetime", "datetime(3)", "timestamp", "time", "year", "blob", "mediumblob", "longblob", "binary(16)", "varbinary(255)", "geometry", "point",
];
const SQLITE_TYPES: &[&str] = &["INTEGER", "TEXT", "REAL", "NUMERIC", "BLOB", "BOOLEAN", "DATE", "DATETIME", "VARCHAR(255)", "DECIMAL(10,2)"];
const MYSQL_ENGINES: &[&str] = &["InnoDB", "MyISAM", "MEMORY", "ARCHIVE", "CSV", "Aria"];
const MYSQL_CHARSETS: &[&str] = &["utf8mb4", "utf8mb3", "utf8", "latin1", "ascii", "binary", "gbk", "gb18030", "big5"];

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
struct ColDraft {
    orig_name: String,
    name: String,
    #[serde(rename = "type")]
    type_: String,
    nullable: bool,
    def_mode: String,
    def_value: String,
    auto_increment: bool,
    primary_key: bool,
    comment: String,
    charset: String,
    collation: String,
    on_update: String,
    invisible: bool,
    generated: String,
    generation_expr: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
struct IdxDraft {
    orig_name: String,
    name: String,
    kind: String,
    columns: String,
    comment: String,
    orig_type: String,
    locked: String,
    raw: Value,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
struct FkDraft {
    orig_name: String,
    name: String,
    ref_database: String,
    ref_table: String,
    columns: String,
    ref_columns: String,
    on_delete: String,
    on_update: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
struct Opts {
    name: String,
    comment: String,
    engine: String,
    charset: String,
    collation: String,
    auto_increment: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
struct Draft {
    cols: Vec<ColDraft>,
    idx: Vec<IdxDraft>,
    fks: Vec<FkDraft>,
    opts: Opts,
    pk_order: Vec<String>,
}

fn s(v: &Value, k: &str) -> String {
    match v.get(k) {
        Some(Value::String(x)) => x.clone(),
        Some(Value::Number(n)) => n.to_string(),
        _ => String::new(),
    }
}

fn strs(v: &Value, k: &str) -> Vec<String> {
    v.get(k).and_then(Value::as_array).map(|a| a.iter().map(crate::core::model::value_text).collect()).unwrap_or_default()
}

fn draft_from(info: &Value, dialect: &str) -> Draft {
    let cols = api::arr(info, "columns")
        .iter()
        .map(|c| {
            let def = c.get("default");
            let (mode, val) = match def {
                None | Some(Value::Null) => ("none".to_string(), String::new()),
                Some(d) => {
                    let t = crate::core::model::value_text(d);
                    if api::b(c, "default_is_expr") {
                        ("expr".into(), t)
                    } else if t.eq_ignore_ascii_case("NULL") {
                        ("null".into(), String::new())
                    } else {
                        ("value".into(), t)
                    }
                }
            };
            ColDraft {
                orig_name: s(c, "name"),
                name: s(c, "name"),
                type_: s(c, "type"),
                nullable: api::b(c, "nullable"),
                def_mode: mode,
                def_value: val,
                auto_increment: api::b(c, "auto_increment"),
                primary_key: api::b(c, "primary_key"),
                comment: s(c, "comment"),
                charset: s(c, "charset"),
                collation: s(c, "collation"),
                on_update: s(c, "on_update"),
                invisible: api::b(c, "invisible"),
                generated: s(c, "generated"),
                generation_expr: s(c, "generation_expr"),
            }
        })
        .collect::<Vec<_>>();
    let indexes = api::arr(info, "indexes");
    let pk = indexes.iter().find(|i| api::b(i, "primary"));
    let idx = indexes
        .iter()
        .filter(|i| !api::b(i, "primary"))
        .map(|i| {
            let t = s(i, "type").to_uppercase();
            let kind = if t == "FULLTEXT" { "fulltext" } else if t == "SPATIAL" { "spatial" } else if api::b(i, "unique") { "unique" } else { "index" };
            let name = s(i, "name");
            let cols = strs(i, "columns");
            let lens = i.get("lengths").and_then(Value::as_array).cloned().unwrap_or_default();
            let locked = if dialect == "sqlite" && name.starts_with("sqlite_autoindex_") {
                "auto"
            } else if cols.iter().any(|c| c == "(表达式)") {
                "expr"
            } else {
                ""
            };
            let col_text = cols
                .iter()
                .enumerate()
                .map(|(k, c)| match lens.get(k).and_then(Value::as_i64) {
                    Some(l) if l > 0 => format!("{c}({l})"),
                    _ => c.clone(),
                })
                .collect::<Vec<_>>()
                .join(", ");
            IdxDraft { orig_name: name.clone(), name, kind: kind.into(), columns: col_text, comment: s(i, "comment"), orig_type: s(i, "type"), locked: locked.into(), raw: if locked.is_empty() { Value::Null } else { i.clone() } }
        })
        .collect();
    let fks = api::arr(info, "foreign_keys")
        .iter()
        .map(|f| FkDraft {
            orig_name: s(f, "name"),
            name: s(f, "name"),
            ref_database: s(f, "ref_database"),
            ref_table: s(f, "ref_table"),
            columns: strs(f, "columns").join(", "),
            ref_columns: strs(f, "ref_columns").join(", "),
            on_delete: s(f, "on_delete").to_uppercase(),
            on_update: s(f, "on_update").to_uppercase(),
        })
        .collect();
    let pk_order = match pk {
        Some(p) => strs(p, "columns"),
        None => cols.iter().filter(|c| c.primary_key).map(|c| c.name.clone()).collect(),
    };
    Draft {
        cols,
        idx,
        fks,
        opts: Opts {
            name: s(info, "name"),
            comment: s(info, "comment"),
            engine: s(info, "engine"),
            charset: s(info, "charset"),
            collation: s(info, "collation"),
            auto_increment: { let a = api::i(info, "auto_increment"); if a > 0 { a.to_string() } else { String::new() } },
        },
        pk_order,
    }
}

fn new_draft(dialect: &str) -> Draft {
    let my = dialect == "mysql";
    Draft {
        cols: vec![ColDraft {
            name: "id".into(),
            type_: if my { "bigint unsigned".into() } else { "INTEGER".into() },
            nullable: false,
            def_mode: "none".into(),
            auto_increment: true,
            primary_key: true,
            ..Default::default()
        }],
        opts: Opts { engine: if my { "InnoDB".into() } else { String::new() }, charset: if my { "utf8mb4".into() } else { String::new() }, ..Default::default() },
        ..Default::default()
    }
}

fn is_text_type(t: &str) -> bool {
    let l = t.trim().to_lowercase();
    l.starts_with("char") || l.starts_with("varchar") || l.starts_with("national") || l.contains("text") || l.starts_with("enum") || l.starts_with("set(")
}

fn split_list(s: &str) -> Vec<String> {
    s.split(',').map(|x| x.trim().to_string()).filter(|x| !x.is_empty()).collect()
}

/// 草稿 → TableDesign（与网页版 designFromDraft 一致）。
fn design_from(d: &Draft, dialect: &str, orig_auto: &str) -> Value {
    let my = dialect == "mysql";
    // 主键列：原主键顺序在前，新加入的按列顺序在后
    let mut pk: Vec<String> = Vec::new();
    for o in &d.pk_order {
        if let Some(c) = d.cols.iter().find(|c| c.orig_name == *o && c.primary_key) {
            pk.push(c.name.clone());
        }
    }
    for c in &d.cols {
        if c.primary_key && !pk.contains(&c.name) {
            pk.push(c.name.clone());
        }
    }
    let mut indexes = Vec::new();
    if !pk.is_empty() {
        indexes.push(json!({"name": "PRIMARY", "columns": pk, "unique": true, "primary": true}));
    }
    for ix in &d.idx {
        if ix.locked == "auto" {
            continue;
        }
        if ix.locked == "expr" {
            indexes.push(ix.raw.clone());
            continue;
        }
        let mut cols = Vec::new();
        let mut lens = Vec::new();
        for part in split_list(&ix.columns) {
            match part.split_once('(') {
                Some((c, l)) if my => {
                    cols.push(c.trim().to_string());
                    lens.push(l.trim_end_matches(')').trim().parse::<i64>().unwrap_or(0));
                }
                _ => {
                    cols.push(part.clone());
                    lens.push(0);
                }
            }
        }
        let o = ix.orig_type.to_uppercase();
        let typ = match ix.kind.as_str() {
            "fulltext" => "FULLTEXT".to_string(),
            "spatial" => "SPATIAL".to_string(),
            _ if o == "FULLTEXT" || o == "SPATIAL" => "BTREE".to_string(),
            _ => ix.orig_type.clone(),
        };
        indexes.push(json!({"name": ix.name.trim(), "columns": cols, "lengths": lens, "unique": ix.kind == "unique", "primary": false, "type": typ, "comment": if my { ix.comment.clone() } else { String::new() }}));
    }
    let auto = d.opts.auto_increment.trim();
    json!({
        "name": d.opts.name.trim(),
        "comment": d.opts.comment,
        "engine": if my { d.opts.engine.trim() } else { "" },
        "charset": if my { d.opts.charset.trim() } else { "" },
        "collation": if my { d.opts.collation.trim() } else { "" },
        "auto_increment": if !auto.is_empty() && auto != orig_auto { auto.parse::<i64>().unwrap_or(0).max(0) } else { 0 },
        "columns": d.cols.iter().map(|c| {
            let (def, expr) = match c.def_mode.as_str() {
                "null" => (json!("NULL"), false),
                "value" => (json!(c.def_value), false),
                "expr" => (json!(c.def_value.trim()), true),
                _ => (Value::Null, false),
            };
            let text = my && is_text_type(&c.type_);
            json!({
                "orig_name": c.orig_name, "name": c.name.trim(), "type": c.type_.trim(), "nullable": if c.primary_key { false } else { c.nullable },
                "default": def, "default_is_expr": expr, "auto_increment": c.auto_increment, "comment": if my { c.comment.clone() } else { String::new() },
                "charset": if text { c.charset.trim().to_string() } else { String::new() }, "collation": if text { c.collation.trim().to_string() } else { String::new() },
                "primary_key": c.primary_key, "on_update": if my { c.on_update.trim().to_string() } else { String::new() }, "invisible": my && c.invisible,
                "generated": c.generated, "generation_expr": c.generation_expr,
            })
        }).collect::<Vec<_>>(),
        "indexes": indexes,
        "foreign_keys": d.fks.iter().map(|f| json!({
            "name": f.name.trim(), "table": "", "columns": split_list(&f.columns), "ref_database": f.ref_database, "ref_table": f.ref_table,
            "ref_columns": split_list(&f.ref_columns), "on_delete": f.on_delete, "on_update": f.on_update,
        })).collect::<Vec<_>>(),
    })
}

/// 提交前的本地检查（后端还会再检查一遍），返回第一处问题的说明与分区。
fn validate(d: &Draft, dialect: &str) -> Option<(String, &'static str)> {
    if d.opts.name.trim().is_empty() {
        return Some((tr("designer.err.tableName"), "options"));
    }
    if d.cols.is_empty() {
        return Some((tr("designer.err.noColumns"), "columns"));
    }
    let mut seen = std::collections::HashSet::new();
    for (i, c) in d.cols.iter().enumerate() {
        let n = c.name.trim();
        if n.is_empty() {
            return Some((trf!("designer.err.colName", n = i + 1), "columns"));
        }
        if !seen.insert(n.to_lowercase()) {
            return Some((trf!("designer.err.colDup", name = n), "columns"));
        }
        if dialect == "mysql" && c.type_.trim().is_empty() {
            return Some((trf!("designer.err.colType", name = n), "columns"));
        }
        if c.def_mode == "expr" && c.def_value.trim().is_empty() {
            return Some((trf!("designer.err.colExpr", name = n), "columns"));
        }
    }
    let names: std::collections::HashSet<String> = d.cols.iter().map(|c| c.name.trim().to_string()).collect();
    let mut ixs = std::collections::HashSet::new();
    for (i, ix) in d.idx.iter().enumerate() {
        if !ix.locked.is_empty() {
            continue;
        }
        let n = ix.name.trim();
        if n.is_empty() {
            return Some((trf!("designer.err.idxName", n = i + 1), "indexes"));
        }
        if !ixs.insert(n.to_lowercase()) {
            return Some((trf!("designer.err.idxDup", name = n), "indexes"));
        }
        let cols = split_list(&ix.columns);
        if cols.is_empty() {
            return Some((trf!("designer.err.idxCols", name = n), "indexes"));
        }
        for c in cols {
            let c = c.split('(').next().unwrap_or("").trim().to_string();
            if !names.contains(&c) {
                return Some((trf!("designer.err.idxMissing", name = n, col = c), "indexes"));
            }
        }
    }
    for (i, f) in d.fks.iter().enumerate() {
        let n = if f.name.trim().is_empty() { (i + 1).to_string() } else { f.name.trim().to_string() };
        if dialect == "mysql" && f.name.trim().is_empty() {
            return Some((trf!("designer.err.fkName", n = i + 1), "fks"));
        }
        if f.ref_table.trim().is_empty() {
            return Some((trf!("designer.err.fkRef", name = n), "fks"));
        }
        let a = split_list(&f.columns);
        let b = split_list(&f.ref_columns);
        if a.is_empty() || a.len() != b.len() {
            return Some((trf!("designer.err.fkCols", name = n), "fks"));
        }
        for c in a {
            if !names.contains(&c) {
                return Some((trf!("designer.err.fkMissing", name = n, col = c), "fks"));
            }
        }
    }
    None
}

pub struct DesignerPage {
    root: gtk::Box,
    server: String,
    conn: Conn,
    db: String,
    table: RefCell<String>,
    draft: RefCell<Draft>,
    snapshot: RefCell<Draft>,
    orig_auto: RefCell<String>,
    stack: gtk::Stack,
    cols_box: gtk::Box,
    idx_box: gtk::Box,
    fk_box: gtk::Box,
    opts_box: gtk::Box,
    err: gtk::Label,
    dirty: Cell<bool>,
    me: RefCell<Weak<DesignerPage>>,
}

pub fn open(server: &str, conn: &Conn, db: &str, table: &str) {
    let Some(wb) = crate::app::workbench() else { return };
    let key = if table.is_empty() { String::new() } else { format!("designer:{server}:{}:{db}:{table}", conn.id) };
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        return;
    }
    let page = DesignerPage::new(server, conn, db, table);
    wb.open(&key, page, false, true);
}

impl DesignerPage {
    fn new(server: &str, conn: &Conn, db: &str, table: &str) -> Rc<Self> {
        let root = util::vbox(0);
        let bar = util::hbox(4);
        bar.add_css_class("lemi-toolbar");
        let sec = util::Segmented::new(&[("columns", &tr("designer.sec.columns")), ("indexes", &tr("designer.sec.indexes")), ("fks", &tr("designer.sec.fks")), ("options", &tr("designer.sec.options"))], "columns");
        bar.append(&sec.widget);
        let add = util::button(Some("plus"), &tr("designer.addColumn"));
        add.add_css_class("flat");
        bar.append(&add);
        bar.append(&util::spacer());
        if conn.is_prod() {
            bar.append(&util::badge(&tr("explorer.env.prod"), "danger"));
        }
        let reload = util::icon_button("refresh", &tr("common.refresh"));
        let reset = util::icon_button("undo", &tr("designer.resetChanges"));
        let preview = util::button(Some("code"), &tr("designer.previewSql"));
        preview.add_css_class("flat");
        let exec = util::primary(&tr("designer.execute"));
        exec.set_sensitive(conn.can_write());
        for w in [reload.upcast_ref::<gtk::Widget>(), reset.upcast_ref(), preview.upcast_ref(), exec.upcast_ref()] {
            bar.append(w);
        }
        root.append(&bar);
        let err = util::message_box("error", "");
        err.set_visible(false);
        util::margin(&err, 8);
        root.append(&err);
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        let mk = |name: &str| {
            let b = util::vbox(6);
            util::margin(&b, 10);
            let sw = gtk::ScrolledWindow::new();
            sw.set_child(Some(&b));
            stack.add_named(&sw, Some(name));
            b
        };
        let cols_box = mk("columns");
        let idx_box = mk("indexes");
        let fk_box = mk("fks");
        let opts_box = mk("options");
        root.append(&stack);
        if conn.is_prod() {
            root.add_css_class("lemi-prod-top");
        }
        let page = Rc::new(DesignerPage {
            root,
            server: server.into(),
            conn: conn.clone(),
            db: db.into(),
            table: RefCell::new(table.into()),
            draft: RefCell::new(Draft::default()),
            snapshot: RefCell::new(Draft::default()),
            orig_auto: RefCell::new(String::new()),
            stack: stack.clone(),
            cols_box,
            idx_box,
            fk_box,
            opts_box,
            err,
            dirty: Cell::new(false),
            me: RefCell::new(Weak::new()),
        });
        page.me.replace(Rc::downgrade(&page));
        {
            let stack = stack.clone();
            let add = add.clone();
            sec.connect_changed(move |v| {
                stack.set_visible_child_name(v);
                let label = match v {
                    "columns" => tr("designer.addColumn"),
                    "indexes" => tr("designer.addIndex"),
                    "fks" => tr("designer.addFk"),
                    _ => String::new(),
                };
                add.set_visible(!label.is_empty());
                if let Some(bx) = add.child().and_downcast::<gtk::Box>() {
                    if let Some(l) = bx.last_child().and_downcast::<gtk::Label>() {
                        l.set_text(&label);
                    }
                }
            });
        }
        let w = Rc::downgrade(&page);
        let st = stack.clone();
        add.connect_clicked(move |_| {
            let Some(p) = w.upgrade() else { return };
            {
                let mut d = p.draft.borrow_mut();
                match st.visible_child_name().as_deref() {
                    Some("indexes") => d.idx.push(IdxDraft { kind: "index".into(), ..Default::default() }),
                    Some("fks") => d.fks.push(FkDraft { ref_database: p.db.clone(), ..Default::default() }),
                    _ => d.cols.push(ColDraft {
                        type_: if p.conn.driver == "mysql" { "varchar(255)".into() } else { "TEXT".into() },
                        nullable: true,
                        def_mode: "none".into(),
                        ..Default::default()
                    }),
                }
            }
            p.changed();
            p.render();
        });
        let w = Rc::downgrade(&page);
        reload.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move {
                    if p.dirty.get() && !dialogs::confirm(None, &tr("designer.discardTitle"), &tr("designer.discardHint"), &tr("designer.discard"), true).await {
                        return;
                    }
                    p.load().await;
                });
            }
        });
        let w = Rc::downgrade(&page);
        reset.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move {
                    if !dialogs::confirm(None, &tr("designer.discardTitle"), &tr("designer.discardHint"), &tr("designer.discard"), true).await {
                        return;
                    }
                    let snap = p.snapshot.borrow().clone();
                    p.draft.replace(snap);
                    p.changed();
                    p.render();
                });
            }
        });
        let w = Rc::downgrade(&page);
        preview.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move { p.preview(false).await });
            }
        });
        let w = Rc::downgrade(&page);
        exec.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move { p.preview(true).await });
            }
        });
        let w = Rc::downgrade(&page);
        glib::spawn_future_local(async move {
            if let Some(p) = w.upgrade() {
                p.load().await;
            }
        });
        page
    }

    fn dialect(&self) -> &str {
        &self.conn.driver
    }

    async fn load(&self) {
        let table = self.table.borrow().clone();
        if table.is_empty() {
            let d = new_draft(self.dialect());
            self.snapshot.replace(d.clone());
            self.draft.replace(d);
        } else {
            match api::get(&self.server, &format!("/connections/{}/databases/{}/tables/{}", api::enc(&self.conn.id), api::enc(&self.db), api::enc(&table))).await {
                Ok(info) => {
                    if info.get("kind").and_then(Value::as_str) == Some("view") {
                        self.err.set_text(&tr("designer.isView"));
                        self.err.set_visible(true);
                    }
                    let d = draft_from(&info, self.dialect());
                    self.orig_auto.replace(d.opts.auto_increment.clone());
                    self.snapshot.replace(d.clone());
                    self.draft.replace(d);
                }
                Err(e) => {
                    self.err.set_text(&e.text());
                    self.err.set_visible(true);
                }
            }
        }
        self.dirty.set(false);
        self.render();
        crate::app::refresh_tabs();
    }

    fn changed(&self) {
        let d = *self.draft.borrow() != *self.snapshot.borrow();
        if d != self.dirty.get() {
            self.dirty.set(d);
            crate::app::refresh_tabs();
        }
    }

    // ---------- 渲染各分区 ----------

    fn render(&self) {
        self.render_cols();
        self.render_idx();
        self.render_fks();
        self.render_opts();
    }

    /// 绑定一个输入框到草稿字段。
    fn bind_entry(&self, e: &gtk::Entry, set: impl Fn(&mut Draft, String) + 'static) {
        let w = self.me.borrow().clone();
        e.connect_changed(move |e| {
            if let Some(p) = w.upgrade() {
                set(&mut p.draft.borrow_mut(), e.text().to_string());
                p.changed();
            }
        });
    }

    fn bind_check(&self, c: &gtk::CheckButton, set: impl Fn(&mut Draft, bool) + 'static) {
        let w = self.me.borrow().clone();
        c.connect_toggled(move |c| {
            if let Some(p) = w.upgrade() {
                set(&mut p.draft.borrow_mut(), c.is_active());
                p.changed();
            }
        });
    }

    fn row_buttons(&self, row: &gtk::Box, list: &'static str, i: usize, n: usize) {
        let w = self.me.borrow().clone();
        let mk = |icon: &str, tip: &str, op: i32| {
            let b = util::icon_button(icon, tip);
            let w = w.clone();
            b.connect_clicked(move |_| {
                let Some(p) = w.upgrade() else { return };
                {
                    let mut d = p.draft.borrow_mut();
                    macro_rules! apply {
                        ($v:expr) => {{
                            let v = $v;
                            match op {
                                -1 if i > 0 => v.swap(i, i - 1),
                                1 if i + 1 < v.len() => v.swap(i, i + 1),
                                0 if i < v.len() => {
                                    v.remove(i);
                                }
                                _ => {}
                            }
                        }};
                    }
                    match list {
                        "cols" => apply!(&mut d.cols),
                        "idx" => apply!(&mut d.idx),
                        _ => apply!(&mut d.fks),
                    }
                }
                p.changed();
                p.render();
            });
            b
        };
        if list == "cols" {
            let up = mk("arrow-up", &tr("designer.moveUp"), -1);
            up.set_sensitive(i > 0);
            let down = mk("arrow-down", &tr("designer.moveDown"), 1);
            down.set_sensitive(i + 1 < n);
            row.append(&up);
            row.append(&down);
        }
        row.append(&mk("trash", &tr("common.delete"), 0));
    }

    fn render_cols(&self) {
        util::clear_box(&self.cols_box);
        let my = self.dialect() == "mysql";
        let types: Vec<&str> = if my { MYSQL_TYPES.to_vec() } else { SQLITE_TYPES.to_vec() };
        // 表头与各行放进同一个网格，列对齐
        let grid = gtk::Grid::new();
        grid.set_column_spacing(8);
        grid.set_row_spacing(4);
        let mut heads: Vec<(String, bool)> = vec![
            ("#".into(), true),
            (tr("designer.col.name"), false),
            (tr("designer.col.type"), false),
            (tr("designer.col.nullable"), true),
            (tr("designer.col.default"), false),
            (tr("designer.col.autoInc"), true),
            (tr("designer.col.pk"), true),
        ];
        if my {
            heads.push((tr("designer.col.comment"), false));
        }
        let act_col = heads.len() as i32;
        for (ci, (t, center)) in heads.iter().enumerate() {
            let l = util::label(t);
            l.add_css_class("lemi-form-label");
            if *center {
                l.set_xalign(0.5);
            }
            if ci == 5 && !my {
                let hb = util::hbox(2);
                hb.set_halign(gtk::Align::Center);
                hb.append(&l);
                hb.append(&util::info_tip(&tr("designer.sqliteAutoIncTip")));
                grid.attach(&hb, ci as i32, 0, 1, 1);
            } else {
                grid.attach(&l, ci as i32, 0, 1, 1);
            }
        }
        let cols = self.draft.borrow().cols.clone();
        let n = cols.len();
        for (i, c) in cols.iter().enumerate() {
            let r = (i + 1) as i32;
            let acts = util::hbox(2);
            let num = util::muted(&(i + 1).to_string());
            num.set_xalign(0.5);
            num.add_css_class("lemi-small");
            let name = util::entry(&c.name, "");
            name.set_size_request(160, -1);
            self.bind_entry(&name, move |d, v| {
                if let Some(c) = d.cols.get_mut(i) {
                    // 改列名时同步更新索引与外键里的引用
                    let old = c.name.clone();
                    c.name = v.clone();
                    for ix in d.idx.iter_mut() {
                        let cols: Vec<String> = split_list(&ix.columns).into_iter().map(|x| if x == old { v.clone() } else { x }).collect();
                        ix.columns = cols.join(", ");
                    }
                    for f in d.fks.iter_mut() {
                        let cols: Vec<String> = split_list(&f.columns).into_iter().map(|x| if x == old { v.clone() } else { x }).collect();
                        f.columns = cols.join(", ");
                    }
                }
            });
            let typ = util::entry(&c.type_, "");
            typ.set_size_request(120, -1);
            typ.add_css_class("lemi-mono");
            self.bind_entry(&typ, move |d, v| {
                if let Some(c) = d.cols.get_mut(i) {
                    c.type_ = v;
                }
            });
            let tbox = util::hbox(0);
            tbox.add_css_class("linked");
            tbox.append(&typ);
            let tm = gtk::MenuButton::new();
            let pop = gtk::Popover::new();
            let lb = gtk::ListBox::new();
            for t in &types {
                let l = util::label(t);
                l.add_css_class("lemi-mono");
                util::margin(&l, 3);
                lb.append(&l);
            }
            {
                let typ = typ.clone();
                let pop = pop.clone();
                let types: Vec<String> = types.iter().map(|x| x.to_string()).collect();
                lb.connect_row_activated(move |_, r| {
                    if let Some(t) = types.get(r.index() as usize) {
                        typ.set_text(t);
                    }
                    pop.popdown();
                });
            }
            let sw = gtk::ScrolledWindow::new();
            sw.set_child(Some(&lb));
            sw.set_max_content_height(300);
            sw.set_propagate_natural_height(true);
            pop.set_child(Some(&sw));
            tm.set_popover(Some(&pop));
            tbox.append(&tm);
            let nullable = gtk::CheckButton::new();
            nullable.set_active(c.nullable && !c.primary_key);
            nullable.set_sensitive(!c.primary_key);
            nullable.set_halign(gtk::Align::Center);
            self.bind_check(&nullable, move |d, v| {
                if let Some(c) = d.cols.get_mut(i) {
                    c.nullable = v;
                }
            });
            let def_opts: Vec<(String, String)> = vec![("none".into(), tr("designer.def.none")), ("null".into(), "NULL".into()), ("value".into(), tr("designer.def.value")), ("expr".into(), tr("designer.def.expr"))];
            let def_mode = util::dropdown(&def_opts, if c.def_mode.is_empty() { "none" } else { &c.def_mode });
            let def_val = util::entry(&c.def_value, "");
            def_val.set_size_request(140, -1);
            def_val.set_visible(c.def_mode == "value" || c.def_mode == "expr");
            if c.def_mode == "expr" {
                def_val.add_css_class("lemi-mono");
                def_val.set_placeholder_text(Some("CURRENT_TIMESTAMP"));
            }
            {
                let w = self.me.borrow().clone();
                let dv = def_val.clone();
                let opts = def_opts.clone();
                def_mode.connect_selected_notify(move |dd| {
                    if let Some(p) = w.upgrade() {
                        let m = util::dropdown_value(dd, &opts);
                        dv.set_visible(m == "value" || m == "expr");
                        if let Some(c) = p.draft.borrow_mut().cols.get_mut(i) {
                            c.def_mode = m;
                        }
                        p.changed();
                    }
                });
            }
            self.bind_entry(&def_val, move |d, v| {
                if let Some(c) = d.cols.get_mut(i) {
                    c.def_value = v;
                }
            });
            let dbox = util::hbox(4);
            dbox.append(&def_mode);
            dbox.append(&def_val);
            let ai = gtk::CheckButton::new();
            ai.set_active(c.auto_increment);
            ai.set_halign(gtk::Align::Center);
            self.bind_check(&ai, move |d, v| {
                if let Some(c) = d.cols.get_mut(i) {
                    c.auto_increment = v;
                }
            });
            let pk = gtk::CheckButton::new();
            pk.set_active(c.primary_key);
            pk.set_halign(gtk::Align::Center);
            self.bind_check(&pk, move |d, v| {
                if let Some(c) = d.cols.get_mut(i) {
                    c.primary_key = v;
                }
            });
            grid.attach(&num, 0, r, 1, 1);
            grid.attach(&name, 1, r, 1, 1);
            grid.attach(&tbox, 2, r, 1, 1);
            grid.attach(&nullable, 3, r, 1, 1);
            grid.attach(&dbox, 4, r, 1, 1);
            grid.attach(&ai, 5, r, 1, 1);
            grid.attach(&pk, 6, r, 1, 1);
            if my {
                let comment = util::entry(&c.comment, "");
                comment.set_hexpand(true);
                self.bind_entry(&comment, move |d, v| {
                    if let Some(c) = d.cols.get_mut(i) {
                        c.comment = v;
                    }
                });
                grid.attach(&comment, 7, r, 1, 1);
            }
            // 更多属性（MySQL）：字符集、排序规则、ON UPDATE、不可见列
            if my {
                let more = gtk::MenuButton::new();
                more.set_child(Some(&crate::core::icons::image("more", 16)));
                more.add_css_class("flat");
                more.set_tooltip_text(Some(&tr("designer.details")));
                let mp = gtk::Popover::new();
                let g = util::FormGrid::new();
                util::margin(&g.grid, 8);
                let cs = util::entry(&c.charset, "utf8mb4");
                self.bind_entry(&cs, move |d, v| {
                    if let Some(c) = d.cols.get_mut(i) {
                        c.charset = v;
                    }
                });
                let co = util::entry(&c.collation, "");
                self.bind_entry(&co, move |d, v| {
                    if let Some(c) = d.cols.get_mut(i) {
                        c.collation = v;
                    }
                });
                let ou = util::entry(&c.on_update, "CURRENT_TIMESTAMP");
                self.bind_entry(&ou, move |d, v| {
                    if let Some(c) = d.cols.get_mut(i) {
                        c.on_update = v;
                    }
                });
                let inv = gtk::CheckButton::new();
                inv.set_active(c.invisible);
                self.bind_check(&inv, move |d, v| {
                    if let Some(c) = d.cols.get_mut(i) {
                        c.invisible = v;
                    }
                });
                g.add(&tr("designer.col.charset"), "", &cs);
                g.add(&tr("designer.col.collation"), &tr("designer.collationTip"), &co);
                g.add("ON UPDATE", &tr("designer.onUpdateTip"), &ou);
                g.add(&tr("designer.col.invisible"), &tr("designer.invisibleTip"), &inv);
                if !c.generated.is_empty() {
                    let ge = util::label(&format!("{} {}", c.generated, c.generation_expr));
                    ge.add_css_class("lemi-mono");
                    g.add(&tr("designer.generated"), "", &ge);
                }
                mp.set_child(Some(&g.grid));
                more.set_popover(Some(&mp));
                acts.append(&more);
            }
            self.row_buttons(&acts, "cols", i, n);
            if !c.orig_name.is_empty() && c.orig_name != c.name {
                name.set_tooltip_text(Some(&trf!("designer.renamedFrom", name = c.orig_name)));
            }
            grid.attach(&acts, act_col, r, 1, 1);
        }
        self.cols_box.append(&grid);
    }

    fn render_idx(&self) {
        util::clear_box(&self.idx_box);
        let my = self.dialect() == "mysql";
        let list = self.draft.borrow().idx.clone();
        if list.is_empty() {
            self.idx_box.append(&util::muted(&tr("designer.noIndexes")));
        }
        let n = list.len();
        let kinds: Vec<(String, String)> = ["index", "unique", "fulltext", "spatial"].iter().filter(|k| my || **k == "index" || **k == "unique").map(|k| (k.to_string(), tr(&format!("designer.idxKind.{k}")))).collect();
        for (i, ix) in list.iter().enumerate() {
            let row = util::hbox(6);
            let name = util::entry(&ix.name, &tr("designer.idxName"));
            name.set_size_request(180, -1);
            self.bind_entry(&name, move |d, v| {
                if let Some(x) = d.idx.get_mut(i) {
                    x.name = v;
                }
            });
            let kind = util::dropdown(&kinds, &ix.kind);
            {
                let w = self.me.borrow().clone();
                let kinds = kinds.clone();
                kind.connect_selected_notify(move |dd| {
                    if let Some(p) = w.upgrade() {
                        if let Some(x) = p.draft.borrow_mut().idx.get_mut(i) {
                            x.kind = util::dropdown_value(dd, &kinds);
                        }
                        p.changed();
                    }
                });
            }
            let cols = util::entry(&ix.columns, "col1, col2(10)");
            cols.set_hexpand(true);
            cols.add_css_class("lemi-mono");
            self.bind_entry(&cols, move |d, v| {
                if let Some(x) = d.idx.get_mut(i) {
                    x.columns = v;
                }
            });
            row.append(&name);
            row.append(&kind);
            row.append(&cols);
            if my {
                let cm = util::entry(&ix.comment, &tr("designer.col.comment"));
                self.bind_entry(&cm, move |d, v| {
                    if let Some(x) = d.idx.get_mut(i) {
                        x.comment = v;
                    }
                });
                row.append(&cm);
            }
            if !ix.locked.is_empty() {
                for w in [name.upcast_ref::<gtk::Widget>(), kind.upcast_ref(), cols.upcast_ref()] {
                    w.set_sensitive(false);
                }
                row.append(&util::info_tip(&tr(if ix.locked == "auto" { "designer.idxAutoTip" } else { "designer.idxExprTip" })));
            }
            if ix.locked != "auto" {
                self.row_buttons(&row, "idx", i, n);
            }
            self.idx_box.append(&row);
        }
    }

    fn render_fks(&self) {
        util::clear_box(&self.fk_box);
        let list = self.draft.borrow().fks.clone();
        if list.is_empty() {
            self.fk_box.append(&util::muted(&tr("designer.noFks")));
        }
        let actions: Vec<(String, String)> = std::iter::once(("".to_string(), tr("designer.fkDefault")))
            .chain(
                if self.dialect() == "mysql" { vec!["RESTRICT", "CASCADE", "SET NULL", "NO ACTION"] } else { vec!["NO ACTION", "RESTRICT", "CASCADE", "SET NULL", "SET DEFAULT"] }
                    .into_iter()
                    .map(|a| (a.to_string(), a.to_string())),
            )
            .collect();
        let n = list.len();
        for (i, f) in list.iter().enumerate() {
            let card = util::vbox(6);
            card.add_css_class("lemi-card");
            let g = util::FormGrid::new();
            let name = util::entry(&f.name, "");
            self.bind_entry(&name, move |d, v| {
                if let Some(x) = d.fks.get_mut(i) {
                    x.name = v;
                }
            });
            let rt = util::entry(&f.ref_table, &tr("designer.pickTable"));
            self.bind_entry(&rt, move |d, v| {
                if let Some(x) = d.fks.get_mut(i) {
                    x.ref_table = v;
                }
            });
            let cols = util::entry(&f.columns, "col1, col2");
            cols.add_css_class("lemi-mono");
            self.bind_entry(&cols, move |d, v| {
                if let Some(x) = d.fks.get_mut(i) {
                    x.columns = v;
                }
            });
            let rcols = util::entry(&f.ref_columns, "id");
            rcols.add_css_class("lemi-mono");
            self.bind_entry(&rcols, move |d, v| {
                if let Some(x) = d.fks.get_mut(i) {
                    x.ref_columns = v;
                }
            });
            let od = util::dropdown(&actions, &f.on_delete);
            let ou = util::dropdown(&actions, &f.on_update);
            for (dd, del) in [(&od, true), (&ou, false)] {
                let w = self.me.borrow().clone();
                let a = actions.clone();
                dd.connect_selected_notify(move |dd| {
                    if let Some(p) = w.upgrade() {
                        if let Some(x) = p.draft.borrow_mut().fks.get_mut(i) {
                            if del {
                                x.on_delete = util::dropdown_value(dd, &a);
                            } else {
                                x.on_update = util::dropdown_value(dd, &a);
                            }
                        }
                        p.changed();
                    }
                });
            }
            g.add(&tr("designer.fkName"), "", &name);
            g.add(&tr("designer.refTable"), "", &rt);
            g.add(&tr("designer.fkColumn"), "", &cols);
            g.add(&tr("designer.refColumn"), "", &rcols);
            g.add("ON DELETE", "", &od);
            g.add("ON UPDATE", "", &ou);
            card.append(&g.grid);
            let row = util::hbox(4);
            row.set_halign(gtk::Align::End);
            self.row_buttons(&row, "fks", i, n);
            card.append(&row);
            self.fk_box.append(&card);
        }
    }

    fn render_opts(&self) {
        util::clear_box(&self.opts_box);
        let my = self.dialect() == "mysql";
        let o = self.draft.borrow().opts.clone();
        let g = util::FormGrid::new();
        let name = util::entry(&o.name, "");
        self.bind_entry(&name, |d, v| d.opts.name = v);
        g.add(&tr("designer.opt.name"), "", &name);
        if my {
            let engines: Vec<(String, String)> = MYSQL_ENGINES.iter().map(|e| (e.to_string(), e.to_string())).collect();
            let engine = util::dropdown(&engines, &o.engine);
            {
                let w = self.me.borrow().clone();
                engine.connect_selected_notify(move |dd| {
                    if let Some(p) = w.upgrade() {
                        p.draft.borrow_mut().opts.engine = util::dropdown_value(dd, &engines);
                        p.changed();
                    }
                });
            }
            g.add(&tr("designer.opt.engine"), "", &engine);
            let cs = util::entry(&o.charset, MYSQL_CHARSETS[0]);
            self.bind_entry(&cs, |d, v| d.opts.charset = v);
            g.add(&tr("designer.opt.charset"), "", &cs);
            let co = util::entry(&o.collation, "");
            self.bind_entry(&co, |d, v| d.opts.collation = v);
            g.add(&tr("designer.opt.collation"), &tr("designer.collationTip"), &co);
            let cm = util::entry(&o.comment, "");
            self.bind_entry(&cm, |d, v| d.opts.comment = v);
            g.add(&tr("designer.opt.comment"), "", &cm);
            let ai = util::entry(&o.auto_increment, "");
            self.bind_entry(&ai, |d, v| d.opts.auto_increment = v);
            g.add(&tr("designer.opt.autoInc"), &tr("designer.autoIncTip"), &ai);
        }
        self.opts_box.append(&g.grid);
        if !my {
            self.opts_box.append(&util::muted(&tr("designer.sqliteOptions")));
        }
    }

    // ---------- 预览与执行 ----------

    async fn preview(self: &Rc<Self>, for_exec: bool) {
        let d = self.draft.borrow().clone();
        if let Some((msg, sec)) = validate(&d, self.dialect()) {
            self.err.set_text(&msg);
            self.err.set_visible(true);
            self.stack.set_visible_child_name(sec);
            return;
        }
        self.err.set_visible(false);
        let design = design_from(&d, self.dialect(), &self.orig_auto.borrow());
        let body = json!({"db": self.db, "table": *self.table.borrow(), "design": design, "execute": false});
        let r = api::post(&self.server, &format!("/connections/{}/designer", api::enc(&self.conn.id)), body.clone()).await;
        let stmts: Vec<String> = match r {
            Ok(v) => api::arr(&v, "statements").iter().filter_map(|x| x.as_str().map(String::from)).collect(),
            Err(e) => {
                util::toast_error(&e.text());
                return;
            }
        };
        if for_exec && stmts.is_empty() {
            util::toast_info(&tr("designer.noChanges"));
            return;
        }
        let sql = stmts.iter().map(|s| format!("{};", s.trim().trim_end_matches(';'))).collect::<Vec<_>>().join("\n\n");
        let dlg = dialogs::Dialog::new(None, &if for_exec { tr("designer.confirmExec") } else { tr("designer.previewSql") }, 720);
        dlg.window.set_default_height(440);
        let language = ctx().driver(&self.server, &self.conn.driver).map(|x| x.language()).unwrap_or_default();
        let ed = SqlEditor::new(&language, false);
        ed.set_text(&sql);
        ed.root.set_size_request(-1, 280);
        ed.root.add_css_class("lemi-code-block");
        dlg.content.append(&ed.root);
        if self.dialect() == "sqlite" && sql.to_uppercase().contains("RENAME TO") && sql.to_uppercase().contains("INSERT INTO") {
            dlg.content.append(&util::message_box("info", &tr("designer.rebuildHint")));
        }
        let err = util::message_box("error", "");
        err.set_visible(false);
        dlg.content.append(&err);
        let copy = util::button(Some("copy"), &tr("common.copy"));
        copy.add_css_class("flat");
        {
            let sql = sql.clone();
            copy.connect_clicked(move |_| {
                util::copy_text(&sql);
                util::toast_info(&tr("common.copied"));
            });
        }
        dlg.footer_start.append(&copy);
        let to_console = util::button(Some("terminal"), &tr("designer.toConsole"));
        to_console.add_css_class("flat");
        dlg.footer_start.append(&to_console);
        {
            let me = self.clone();
            let sql = sql.clone();
            let dd = dlg.clone();
            to_console.connect_clicked(move |_| {
                crate::features::console::open(&me.server, &me.conn, &me.db, &sql, false);
                dd.respond("cancel");
            });
        }
        dlg.add_button(&tr("common.close"), "cancel", "");
        let exec = dlg.add_button(&tr("designer.execute"), "exec", "danger");
        exec.set_sensitive(self.conn.can_write() && !stmts.is_empty());
        loop {
            let r = dlg.run().await;
            if r.as_deref() != Some("exec") {
                dlg.close();
                return;
            }
            if self.conn.is_prod() && !dialogs::confirm(Some(&dlg.window), &tr("designer.prodTitle"), &trf!("designer.prodHint", name = self.conn.name), &tr("designer.execute"), true).await {
                continue;
            }
            exec.set_sensitive(false);
            let mut b = body.clone();
            b["execute"] = json!(true);
            let res = api::post(&self.server, &format!("/connections/{}/designer", api::enc(&self.conn.id)), b).await;
            exec.set_sensitive(true);
            match res {
                Ok(v) => {
                    let results: Vec<QueryResult> = serde_json::from_value(v.get("results").cloned().unwrap_or(Value::Null)).unwrap_or_default();
                    if let Some(i) = results.iter().position(|x| x.kind == "error") {
                        err.set_text(&trf!("designer.execFailed", n = i + 1, error = results[i].error));
                        err.set_visible(true);
                        continue;
                    }
                    dlg.close();
                    util::toast_ok(&tr("designer.execOk"));
                    let _ = crate::core::rpc::call("lang.invalidate", json!({"server": self.server, "connection_id": self.conn.id})).await;
                    let new_name = d.opts.name.trim().to_string();
                    if !new_name.is_empty() && new_name != *self.table.borrow() {
                        self.table.replace(new_name);
                    }
                    self.load().await;
                    if let Some(m) = crate::app::main() {
                        let ws = ctx().conn_workspace(&self.server, &self.conn.id).unwrap_or_default();
                        m.sidebar.explorer.reload_workspace(&self.server, &ws);
                    }
                    return;
                }
                Err(e) => {
                    err.set_text(&e.text());
                    err.set_visible(true);
                }
            }
        }
    }
}

impl TabPage for DesignerPage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "designer"
    }
    fn title(&self) -> String {
        let t = self.table.borrow().clone();
        if t.is_empty() {
            tr("designer.newTable")
        } else {
            format!("{t} · {}", tr("designer.design"))
        }
    }
    fn icon(&self) -> &'static str {
        "columns"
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
        self.table.borrow().clone()
    }
    fn is_prod(&self) -> bool {
        self.conn.is_prod()
    }
    fn dirty(&self) -> bool {
        self.dirty.get()
    }
    fn persist(&self) -> Value {
        if self.table.borrow().is_empty() {
            return Value::Null;
        }
        json!({"kind": "designer", "server": self.server, "connection_id": self.conn.id, "db": self.db, "table": *self.table.borrow()})
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}
