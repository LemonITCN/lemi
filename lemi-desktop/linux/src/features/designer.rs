//! 表结构设计器（与网页版 DesignerTab 一致）：读表结构成草稿，分区编辑列 / 索引 / 外键 / 表选项；
//! 后端按差异生成 DDL（`/designer`），执行前预览；生产连接执行前再确认。新建表时从一列自增主键 id 开始。
//! PostgreSQL 另有「约束」分区与专属字段（identity、USING、检查约束、索引方法 / INCLUDE / 部分索引、表空间，
//! 只读的存储参数、分区与行级安全），界面在 `drivers/postgres/designer_pg.rs`（本模块的子模块 `pg`）。

// PostgreSQL 分支放在驱动目录里，但作为设计器的子模块编译：直接读写草稿与页面的私有字段
#[path = "drivers/postgres/designer_pg.rs"]
mod pg;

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
    /// PostgreSQL：identity 方式（by default / always，自增且为空时按 by default）
    identity: String,
    /// PostgreSQL：改类型时的 USING 表达式（空 = "列"::新类型）
    using: String,
    /// PostgreSQL：serial 列拥有的序列（模式.序列，只读）
    sequence: String,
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
    /// PostgreSQL：索引方法（BTREE / HASH / GIN / GIST / SPGIST / BRIN，同 IndexInfo.type）
    method: String,
    /// PostgreSQL：INCLUDE 列（逗号分隔，同 columns）
    include: String,
    /// PostgreSQL：部分索引条件（WHERE 后面的部分）
    cond: String,
}

/// PostgreSQL 检查约束（网页版 CheckDraft）；inherited 为从父表继承来的（只读、不提交）。
#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
struct CheckDraft {
    orig_name: String,
    name: String,
    expr: String,
    not_valid: bool,
    inherited: bool,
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
    /// PostgreSQL：表空间（空 = 不改 / 默认）
    tablespace: String,
}

#[derive(Clone, Debug, Default, Serialize, Deserialize, PartialEq)]
struct Draft {
    cols: Vec<ColDraft>,
    idx: Vec<IdxDraft>,
    fks: Vec<FkDraft>,
    opts: Opts,
    pk_order: Vec<String>,
    /// PostgreSQL 检查约束
    checks: Vec<CheckDraft>,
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
    let pg = dialect == "postgres";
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
                identity: if pg { s(c, "identity") } else { String::new() },
                using: String::new(),
                sequence: if pg { s(c, "sequence") } else { String::new() },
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
            } else if cols.iter().any(|c| c == "(表达式)") || (pg && pg::locked(i)) {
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
            let mut d = IdxDraft { orig_name: name.clone(), name, kind: kind.into(), columns: col_text, comment: s(i, "comment"), orig_type: s(i, "type"), locked: locked.into(), raw: if locked.is_empty() { Value::Null } else { i.clone() }, ..Default::default() };
            if pg {
                d.method = if t.is_empty() { "BTREE".into() } else { t.clone() };
                d.include = strs(i, "include").join(", ");
                d.cond = s(i, "where");
            }
            d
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
            tablespace: if pg { s(info, "tablespace") } else { String::new() },
        },
        pk_order,
        checks: if pg {
            api::arr(info, "checks")
                .iter()
                .map(|k| CheckDraft { orig_name: s(k, "name"), name: s(k, "name"), expr: s(k, "expr"), not_valid: api::b(k, "not_valid"), inherited: api::b(k, "inherited") })
                .collect()
        } else {
            Vec::new()
        },
    }
}

fn new_draft(dialect: &str) -> Draft {
    let my = dialect == "mysql";
    Draft {
        cols: vec![ColDraft {
            name: "id".into(),
            type_: if my { "bigint unsigned".into() } else if dialect == "postgres" { "bigint".into() } else { "INTEGER".into() },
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
    let pg = dialect == "postgres";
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
        if pg {
            indexes.push(pg::index_design(ix));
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
    let mut out = json!({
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
            // PostgreSQL：排序规则只对字符串类型有效，改成数值等类型后不再带上原来的排序规则（同网页版）
            let pg_text = pg && pg::is_text_type(&c.type_);
            let mut o = json!({
                "orig_name": c.orig_name, "name": c.name.trim(), "type": c.type_.trim(), "nullable": if c.primary_key { false } else { c.nullable },
                "default": def, "default_is_expr": expr, "auto_increment": c.auto_increment, "comment": if my || pg { c.comment.clone() } else { String::new() },
                "charset": if text { c.charset.trim().to_string() } else { String::new() },
                "collation": if text || pg_text { c.collation.trim().to_string() } else { String::new() },
                "primary_key": c.primary_key, "on_update": if my { c.on_update.trim().to_string() } else { String::new() }, "invisible": my && c.invisible,
                "generated": c.generated, "generation_expr": c.generation_expr,
            });
            if pg {
                o["identity"] = json!(if c.auto_increment { if c.identity.is_empty() { "by default" } else { c.identity.as_str() } } else { "" });
                o["using"] = json!(c.using.trim());
            }
            o
        }).collect::<Vec<_>>(),
        "indexes": indexes,
        "foreign_keys": d.fks.iter().map(|f| json!({
            "name": f.name.trim(), "table": "", "columns": split_list(&f.columns), "ref_database": f.ref_database, "ref_table": f.ref_table,
            "ref_columns": split_list(&f.ref_columns), "on_delete": f.on_delete, "on_update": f.on_update,
        })).collect::<Vec<_>>(),
    });
    if pg {
        // 同网页版：检查约束总是带上（空数组表示删掉全部），继承来的不提交；原文与 not_valid 标记原样提交，服务端取并集
        out["tablespace"] = json!(d.opts.tablespace.trim());
        out["checks"] = json!(d
            .checks
            .iter()
            .filter(|k| !k.inherited)
            .map(|k| json!({"name": k.name.trim(), "expr": k.expr.trim(), "not_valid": k.not_valid}))
            .collect::<Vec<_>>());
    }
    out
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
        if (dialect == "mysql" || dialect == "postgres") && c.type_.trim().is_empty() {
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
        if dialect == "postgres" {
            if let Some(msg) = pg::validate_index(ix, n, &names) {
                return Some((msg, "indexes"));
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
    for k in &d.checks {
        if !k.inherited && k.expr.trim().is_empty() {
            let name = if k.name.trim().is_empty() { "?".to_string() } else { k.name.trim().to_string() };
            return Some((trf!("postgres.designer.checkExpr", name = name), "constraints"));
        }
    }
    None
}

pub struct DesignerPage {
    root: gtk::Box,
    server: String,
    conn: Conn,
    /// PostgreSQL：表所在的数据库（catalog），空为连接设置里的默认库
    catalog: String,
    db: String,
    table: RefCell<String>,
    draft: RefCell<Draft>,
    snapshot: RefCell<Draft>,
    orig_auto: RefCell<String>,
    stack: gtk::Stack,
    sec: Rc<util::Segmented>,
    /// 分段按钮的顺序（切换分区时按位置找按钮）
    sections: Vec<&'static str>,
    cols_box: gtk::Box,
    idx_box: gtk::Box,
    fk_box: gtk::Box,
    /// PostgreSQL「约束」分区：检查约束（可编辑）与排除约束（只读）
    cons_box: gtk::Box,
    opts_box: gtk::Box,
    /// 工具栏里分区按钮后面的标记（PostgreSQL 分区表、分区子表）
    marks: gtk::Box,
    err: gtk::Label,
    dirty: Cell<bool>,
    /// 至少载入过一次（自测等待用）
    loaded: Cell<bool>,
    /// PostgreSQL：载入时的表结构原样（只读展示：存储参数、分区、行级安全、排除约束、identity 序列参数）
    info: RefCell<Value>,
    /// PostgreSQL：本模式里的序列（表达式默认值的候选 nextval(…)）
    sequences: RefCell<Vec<String>>,
    /// PostgreSQL：索引用 CONCURRENTLY 创建与删除（执行选项，不算草稿改动；新建表时不用）
    concurrently: Cell<bool>,
    /// 自测样例：写死的表结构（Some(Null) 为新建表），不访问网络
    sample: Option<Value>,
    me: RefCell<Weak<DesignerPage>>,
}

pub fn open(server: &str, conn: &Conn, db: &str, table: &str) {
    open_in(server, conn, "", db, table);
}

/// 打开设计器；`catalog` 只有 PostgreSQL 用（表所在的数据库，空为连接设置里的默认库）。
pub fn open_in(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str) {
    let _ = open_page(server, conn, catalog, db, table);
}

/// 同 `open_in`，返回设计器页（已经开着时为那一页）。
pub fn open_page(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str) -> Option<Rc<DesignerPage>> {
    let wb = crate::app::workbench()?;
    let key = tab_key(server, &conn.id, catalog, db, table);
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        return ex.page.as_any().downcast_ref::<DesignerPage>().and_then(|p| p.me.borrow().upgrade());
    }
    let page = DesignerPage::new(server, conn, catalog, db, table, None);
    wb.open(&key, page.clone(), false, true);
    Some(page)
}

/// 标签键（新建表为空：每次都开新标签）；没有 catalog 时与以前一样。
fn tab_key(server: &str, conn_id: &str, catalog: &str, db: &str, table: &str) -> String {
    if table.is_empty() {
        String::new()
    } else if catalog.is_empty() {
        format!("designer:{server}:{conn_id}:{db}:{table}")
    } else {
        format!("designer:{server}:{conn_id}:{catalog}:{db}:{table}")
    }
}

/// 自测：用写死的表结构（`info` 为 None 时是新建表）在工作区里打开设计器的样例标签，不访问网络。
/// `sequences` 是表达式默认值候选里的序列（PostgreSQL）。
pub fn open_sample(server: &str, conn: &Conn, db: &str, info: Option<Value>, section: &str, sequences: &[String]) -> Option<Rc<DesignerPage>> {
    let wb = crate::app::workbench()?;
    let table = info.as_ref().map(|v| api::s(v, "name").to_string()).unwrap_or_default();
    let page = DesignerPage::new(server, conn, "", db, &table, Some(info.unwrap_or(Value::Null)));
    page.sequences.replace(sequences.to_vec());
    wb.open(&format!("designer-sample:{}:{table}:{section}", conn.id), page.clone(), false, true);
    page.show_section(section);
    Some(page)
}

impl DesignerPage {
    fn new(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, sample: Option<Value>) -> Rc<Self> {
        let pg = conn.driver == "postgres";
        let root = util::vbox(0);
        let bar = util::hbox(4);
        bar.add_css_class("lemi-toolbar");
        let mut sections: Vec<&'static str> = vec!["columns", "indexes", "fks"];
        if pg {
            sections.push("constraints");
        }
        sections.push("options");
        let sec_labels: Vec<(String, String)> = sections
            .iter()
            .map(|s| {
                let l = match *s {
                    "columns" => tr("designer.sec.columns"),
                    "indexes" => tr("designer.sec.indexes"),
                    "fks" => tr("designer.sec.fks"),
                    "constraints" => tr("linux.pg.constraints"),
                    _ => tr("designer.sec.options"),
                };
                (s.to_string(), l)
            })
            .collect();
        let sec_opts: Vec<(&str, &str)> = sec_labels.iter().map(|(v, l)| (v.as_str(), l.as_str())).collect();
        let sec = util::Segmented::new(&sec_opts, "columns");
        bar.append(&sec.widget);
        let add = util::button(Some("plus"), &tr("designer.addColumn"));
        add.add_css_class("flat");
        bar.append(&add);
        // 没有标记时隐藏（不占工具栏的间距，其他方言的工具栏保持原样）
        let marks = util::hbox(4);
        marks.set_visible(false);
        bar.append(&marks);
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
        // PostgreSQL 才有「约束」分区；其他方言不放进 Stack
        let cons_box = if pg { mk("constraints") } else { util::vbox(6) };
        let opts_box = mk("options");
        root.append(&stack);
        if conn.is_prod() {
            root.add_css_class("lemi-prod-top");
        }
        let page = Rc::new(DesignerPage {
            root,
            server: server.into(),
            conn: conn.clone(),
            catalog: catalog.into(),
            db: db.into(),
            table: RefCell::new(table.into()),
            draft: RefCell::new(Draft::default()),
            snapshot: RefCell::new(Draft::default()),
            orig_auto: RefCell::new(String::new()),
            stack: stack.clone(),
            sec: sec.clone(),
            sections,
            cols_box,
            idx_box,
            fk_box,
            cons_box,
            opts_box,
            marks,
            err,
            dirty: Cell::new(false),
            loaded: Cell::new(false),
            info: RefCell::new(Value::Null),
            sequences: RefCell::new(Vec::new()),
            concurrently: Cell::new(false),
            sample,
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
                    "constraints" => tr("postgres.designer.addCheck"),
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
                let pg = p.conn.driver == "postgres";
                match st.visible_child_name().as_deref() {
                    Some("indexes") => d.idx.push(IdxDraft { kind: "index".into(), method: if pg { "BTREE".into() } else { String::new() }, ..Default::default() }),
                    Some("fks") => d.fks.push(FkDraft { ref_database: p.db.clone(), ..Default::default() }),
                    Some("constraints") => d.checks.push(CheckDraft::default()),
                    _ => {
                        let name = if pg { pg::unique_column_name(&d) } else { String::new() };
                        d.cols.push(ColDraft {
                            name,
                            type_: if p.conn.driver == "mysql" { "varchar(255)".into() } else if pg { "text".into() } else { "TEXT".into() },
                            nullable: true,
                            def_mode: "none".into(),
                            ..Default::default()
                        })
                    }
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

    fn is_pg(&self) -> bool {
        self.conn.driver == "postgres"
    }

    /// 带上 catalog 的查询参数（PostgreSQL 的表在 catalog 下，不带时是连接默认库里同名模式的表）。
    fn catalog_query(&self) -> Option<Value> {
        if self.catalog.is_empty() {
            None
        } else {
            Some(json!({"catalog": self.catalog}))
        }
    }

    async fn load(&self) {
        let table = self.table.borrow().clone();
        self.err.set_visible(false);
        if table.is_empty() {
            let d = new_draft(self.dialect());
            self.info.replace(Value::Null);
            self.snapshot.replace(d.clone());
            self.draft.replace(d);
        } else {
            let path = format!("/connections/{}/databases/{}/tables/{}", api::enc(&self.conn.id), api::enc(&self.db), api::enc(&table));
            let res = match (&self.sample, self.catalog_query()) {
                (Some(v), _) => Ok(v.clone()),
                (None, Some(q)) => api::get_q(&self.server, &path, q).await,
                (None, None) => api::get(&self.server, &path).await,
            };
            match res {
                Ok(info) => {
                    if info.get("kind").and_then(Value::as_str) == Some("view") {
                        self.err.set_text(&tr("designer.isView"));
                        self.err.set_visible(true);
                    }
                    let d = draft_from(&info, self.dialect());
                    self.orig_auto.replace(d.opts.auto_increment.clone());
                    self.snapshot.replace(d.clone());
                    self.draft.replace(d);
                    self.info.replace(info);
                }
                Err(e) => {
                    self.err.set_text(&e.text());
                    self.err.set_visible(true);
                }
            }
        }
        self.dirty.set(false);
        if self.is_pg() {
            pg::render_marks(self);
            if self.sample.is_none() {
                self.load_sequences();
            }
        }
        self.render();
        self.loaded.set(true);
        crate::app::refresh_tabs();
    }

    /// PostgreSQL：取本模式里的序列（表达式默认值候选 nextval(…)），取不到时只是没有候选。
    fn load_sequences(&self) {
        let w = self.me.borrow().clone();
        let path = format!("/connections/{}/databases/{}/objects", api::enc(&self.conn.id), api::enc(&self.db));
        let (server, q) = (self.server.clone(), self.catalog_query());
        glib::spawn_future_local(async move {
            let r = match q {
                Some(q) => api::get_q(&server, &path, q).await,
                None => api::get(&server, &path).await,
            };
            let Some(p) = w.upgrade() else { return };
            if let Ok(v) = r {
                p.sequences.replace(pg::sequence_names(&v));
            }
        });
    }

    /// 切到某个分区（同时让分段按钮跟着变）。
    fn show_section(&self, name: &str) {
        let Some(i) = self.sections.iter().position(|s| *s == name) else { return };
        let mut child = self.sec.widget.first_child();
        let mut k = 0;
        while let Some(c) = child {
            if k == i {
                if let Some(b) = c.downcast_ref::<gtk::ToggleButton>() {
                    b.set_active(true);
                }
                break;
            }
            child = c.next_sibling();
            k += 1;
        }
        self.stack.set_visible_child_name(name);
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
        if self.is_pg() {
            pg::render(self);
            return;
        }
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

    /// 提交给 `/designer` 的请求体：草稿的 TableDesign；PostgreSQL 带上 catalog，修改已有表时带上 CONCURRENTLY 选项。
    fn payload(&self, d: &Draft, execute: bool) -> Value {
        let mut design = design_from(d, self.dialect(), &self.orig_auto.borrow());
        if self.is_pg() && self.concurrently.get() && !self.table.borrow().is_empty() {
            design["concurrently"] = json!(true);
        }
        let mut body = json!({"db": self.db, "table": *self.table.borrow(), "design": design, "execute": execute});
        if !self.catalog.is_empty() {
            body["catalog"] = json!(self.catalog);
        }
        body
    }

    async fn fetch_statements(&self, body: &Value) -> Result<Vec<String>, String> {
        let v = api::post(&self.server, &format!("/connections/{}/designer", api::enc(&self.conn.id)), body.clone()).await.map_err(|e| e.text())?;
        Ok(api::arr(&v, "statements").iter().filter_map(|x| x.as_str().map(String::from)).collect())
    }

    async fn preview(self: &Rc<Self>, for_exec: bool) {
        let d = self.draft.borrow().clone();
        if let Some((msg, sec)) = validate(&d, self.dialect()) {
            self.err.set_text(&msg);
            self.err.set_visible(true);
            self.show_section(sec);
            return;
        }
        self.err.set_visible(false);
        let body = self.payload(&d, false);
        let stmts = match self.fetch_statements(&body).await {
            Ok(s) => s,
            Err(e) => {
                util::toast_error(&e);
                return;
            }
        };
        if for_exec && stmts.is_empty() {
            util::toast_info(&tr("designer.noChanges"));
            return;
        }
        let (dlg, exec, err) = self.build_preview(&stmts, for_exec);
        loop {
            let r = dlg.run().await;
            if r.as_deref() != Some("exec") {
                dlg.close();
                return;
            }
            let Some(exec) = exec.as_ref() else { continue };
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

    /// 预览对话框（显示出来，由调用方等结果）：语句（只读编辑器）+ 复制 / 在控制台打开 + 关闭 / 执行。
    /// PostgreSQL 在语句上方加事务与 CONCURRENTLY 的说明；没有语句时同网页版只说明没有修改，不给复制、控制台与执行。
    fn build_preview(self: &Rc<Self>, stmts: &[String], for_exec: bool) -> (Rc<dialogs::Dialog>, Option<gtk::Button>, gtk::Label) {
        let pg = self.is_pg();
        let sql = stmts.iter().map(|s| format!("{};", s.trim().trim_end_matches(';'))).collect::<Vec<_>>().join("\n\n");
        let dlg = dialogs::Dialog::new(None, &if for_exec { tr("designer.confirmExec") } else { tr("designer.previewSql") }, 720);
        dlg.window.set_default_height(440);
        let none = pg && stmts.is_empty();
        if none {
            dlg.content.append(&util::empty_state("check", &tr("designer.noChanges"), ""));
        } else {
            if pg {
                pg::preview_hints(&dlg.content, stmts);
            }
            let mut language = ctx().driver(&self.server, &self.conn.driver).map(|x| x.language()).unwrap_or_default();
            if language.is_empty() && pg {
                language = "sql:postgres".into();
            }
            let ed = SqlEditor::new(&language, false);
            ed.set_text(&sql);
            ed.root.set_size_request(-1, 280);
            // PostgreSQL 的对话框放大时语句区跟着变高（其他方言保持原样，不显式设置）
            if pg {
                ed.root.set_vexpand(true);
            }
            ed.root.add_css_class("lemi-code-block");
            dlg.content.append(&ed.root);
        }
        if self.dialect() == "sqlite" && sql.to_uppercase().contains("RENAME TO") && sql.to_uppercase().contains("INSERT INTO") {
            dlg.content.append(&util::message_box("info", &tr("designer.rebuildHint")));
        }
        let err = util::message_box("error", "");
        err.set_visible(false);
        dlg.content.append(&err);
        if !none {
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
        }
        dlg.add_button(&tr("common.close"), "cancel", "");
        let exec = if none {
            None
        } else {
            let exec = dlg.add_button(&tr("designer.execute"), "exec", "danger");
            exec.set_sensitive(self.conn.can_write() && !stmts.is_empty());
            Some(exec)
        };
        dlg.window.present();
        (dlg, exec, err)
    }

    // ---------- 自测用（drivers::postgres::selftest） ----------

    /// 表结构已经载入（或载入失败）过一次。
    pub fn is_loaded(&self) -> bool {
        self.loaded.get()
    }

    /// 切到某个分区：columns / indexes / fks / constraints / options。
    pub fn select_section(&self, name: &str) {
        self.show_section(name);
    }

    /// 在草稿上做几处写死的示例修改（显示改名、USING、新列、新索引、新约束等状态），见 `pg::sample_edit`。
    pub fn sample_edit(&self, which: &str) {
        if self.is_pg() {
            pg::sample_edit(self, which);
        }
        self.changed();
        self.render();
    }

    /// 当前草稿提交给 `/designer` 的请求体（不执行）。
    pub fn design_payload(&self) -> Value {
        let d = self.draft.borrow().clone();
        self.payload(&d, false)
    }

    /// 按当前草稿取服务端生成的语句（不执行）；本地检查不过时返回检查的说明。
    pub async fn preview_statements(&self) -> Result<Vec<String>, String> {
        let d = self.draft.borrow().clone();
        if let Some((msg, _)) = validate(&d, self.dialect()) {
            return Err(msg);
        }
        let body = self.payload(&d, false);
        self.fetch_statements(&body).await
    }

    /// 用给定的语句打开预览对话框（不请求服务端），返回对话框窗口。
    pub fn sample_preview(self: &Rc<Self>, stmts: &[String]) -> gtk::Window {
        let (dlg, _, _) = self.build_preview(stmts, false);
        dlg.window.clone()
    }

    /// PostgreSQL：弹出第 `row` 列（从 0 开始）的「更多属性」气泡并返回它。
    pub fn sample_more(&self, row: usize) -> Option<gtk::Popover> {
        if self.is_pg() {
            pg::popup_more(self, row)
        } else {
            None
        }
    }

    /// PostgreSQL：弹出第 `row` 列（从 0 开始）表达式默认值的候选菜单（常用函数与本模式序列的 nextval）并返回它。
    pub fn sample_default_menu(&self, row: usize) -> Option<gtk::Popover> {
        if self.is_pg() {
            pg::popup_default(self, row)
        } else {
            None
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
        // 自测的样例标签不恢复
        if self.table.borrow().is_empty() || self.sample.is_some() {
            return Value::Null;
        }
        let mut v = json!({"kind": "designer", "server": self.server, "connection_id": self.conn.id, "db": self.db, "table": *self.table.borrow()});
        if !self.catalog.is_empty() {
            v["catalog"] = json!(self.catalog);
        }
        v
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}
