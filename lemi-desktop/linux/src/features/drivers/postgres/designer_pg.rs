//! 表结构设计器的 PostgreSQL 分支。文件放在驱动目录里，作为 `features/designer.rs` 的子模块 `pg` 编译
//! （`#[path]`），直接读写设计器的草稿与页面字段。对应网页版 modules/designer 的 postgres 分支与
//! drivers/postgres/ChecksEditor.vue（docs/drivers/postgres.md §9、§10），结构与取舍参照 Windows 端 DesignerTabPg.cs：
//!
//! - 列：identity（BY DEFAULT / ALWAYS）；默认值是 nextval(…) 的列（serial 或手写的序列默认值）只标出序列、保持原样；
//!   表达式默认值可以直接选常用函数或本模式里序列的 nextval(…)；改类型时的 USING、排序规则、注释；生成列整行只读。
//! - 索引：方法（btree / hash / gin / gist / spgist / brin）、INCLUDE 列、部分索引条件，修改已有表时可选 CONCURRENTLY；
//!   表达式索引、部分索引、带 INCLUDE 的索引、排除约束与 btree / hash 以外方法的已有索引只能原样保留或删除（同网页版锁定规则）。
//! - 约束：检查约束（原文表达式、NOT VALID、继承来的只读），排除约束只读。
//! - 表选项：表空间、自增起点（identity 序列 RESTART / serial 的 setval）；存储参数、分区与行级安全只读
//!   （TableDesign 没有这些字段，改它们要在控制台写语句）。
//!
//! 差异与 DDL 由服务端 POST /designer 生成：修改包在一个事务里，CONCURRENTLY 的索引语句放在事务之后。

use std::collections::HashSet;
use std::rc::Weak;

use gtk::prelude::*;
use gtk::{glib, pango};
use serde_json::{json, Value};

use super::{split_list, CheckDraft, ColDraft, DesignerPage, Draft, IdxDraft};
use crate::core::{api, icons, tr};
use crate::trf;
use crate::widgets::util;

/// 类型候选（同网页版 PG_TYPES）
const PG_TYPES: &[&str] = &[
    "bigint", "integer", "smallint", "numeric(10,2)", "real", "double precision", "boolean", "text", "varchar(255)", "char(36)", "citext", "uuid",
    "date", "timestamp", "timestamptz", "timestamp(3) with time zone", "time", "interval", "jsonb", "json", "bytea", "inet", "cidr", "macaddr",
    "text[]", "integer[]", "bigint[]", "jsonb[]", "int4range", "tstzrange", "daterange", "point", "tsvector", "money", "bit(8)", "xml",
];
/// 索引方法（提交大写，同 IndexInfo.type；显示小写，同 USING 的写法）
const METHODS: &[&str] = &["BTREE", "HASH", "GIN", "GIST", "SPGIST", "BRIN"];
/// 表达式默认值的常用候选（另加本模式里序列的 nextval(…)）
const DEFAULT_EXPRS: &[&str] = &["now()", "CURRENT_TIMESTAMP", "CURRENT_DATE", "gen_random_uuid()", "'{}'::jsonb", "'[]'::jsonb"];
/// 服务端在索引列里用它表示表达式元素
const EXPR_COL: &str = "(表达式)";
/// 分区表最多列出的分区数
const MAX_PARTITIONS: usize = 30;

// ================= 草稿规则（纯函数） =================

/// 网页版 idxFromInfo 的锁定规则：部分索引、带 INCLUDE 的索引、排除约束与 btree / hash 以外方法的索引
/// 在设计器里只能原样保留（提交原始数据，服务端按定义比较）或删除。表达式索引由调用方另行判断。
pub(super) fn locked(ix: &Value) -> bool {
    let t = api::s(ix, "type").to_uppercase();
    !api::s(ix, "where").is_empty() || !api::arr(ix, "include").is_empty() || api::s(ix, "constraint") == "x" || !matches!(t.as_str(), "" | "BTREE" | "HASH")
}

/// 字符串类型（排序规则只对它们有效；同网页版 isTextType）。
pub(super) fn is_text_type(t: &str) -> bool {
    let lower = t.trim().to_lowercase();
    let l = match lower.strip_prefix("national ") {
        Some(rest) => rest.trim_start(),
        None => lower.as_str(),
    };
    let word = |w: &str| l.starts_with(w) && !l[w.len()..].chars().next().map(|c| c.is_alphanumeric() || c == '_').unwrap_or(false);
    ["char", "varchar", "character", "text", "tinytext", "mediumtext", "longtext", "bpchar", "citext", "name"].iter().any(|w| word(w))
        || ["enum", "set"].iter().any(|w| l.starts_with(w) && l[w.len()..].trim_start().starts_with('('))
}

/// 可编辑的索引 → IndexInfo：方法沿用（新索引为 BTREE），INCLUDE、WHERE 有值才带上，没改动的索引与网页版提交的一致。
pub(super) fn index_design(ix: &IdxDraft) -> Value {
    let cols = split_list(&ix.columns);
    let n = cols.len();
    let mut o = json!({
        "name": ix.name.trim(), "columns": cols, "lengths": vec![0; n], "unique": ix.kind == "unique", "primary": false,
        "type": if ix.method.is_empty() { ix.orig_type.clone() } else { ix.method.clone() }, "comment": "",
    });
    let inc = split_list(&ix.include);
    if !inc.is_empty() {
        o["include"] = json!(inc);
    }
    let w = ix.cond.trim();
    if !w.is_empty() {
        o["where"] = json!(w);
    }
    o
}

/// 提交前的检查（服务端还会再查一遍）：INCLUDE 列要存在；唯一索引只能用 btree。
pub(super) fn validate_index(ix: &IdxDraft, name: &str, names: &HashSet<String>) -> Option<String> {
    for c in split_list(&ix.include) {
        if !names.contains(&c) {
            return Some(trf!("designer.err.idxMissing", name = name, col = c));
        }
    }
    let m = ix.method.to_uppercase();
    if ix.kind == "unique" && !(m.is_empty() || m == "BTREE") {
        return Some(trf!("linux.pg.uniqueBtree", name = name));
    }
    None
}

/// `/objects` 里的序列名：identity 列自带的序列不算（默认值不该引用它们）。
pub(super) fn sequence_names(objects: &Value) -> Vec<String> {
    api::arr(objects, "sequences")
        .iter()
        .filter(|s| !api::s(s, "detail").starts_with("identity"))
        .map(|s| api::s(s, "name").to_string())
        .filter(|s| !s.is_empty())
        .collect()
}

/// 新列的名称：column_N，不与已有列重名（同网页版 uniqueName）。
pub(super) fn unique_column_name(d: &Draft) -> String {
    let names: HashSet<String> = d.cols.iter().map(|c| c.name.to_lowercase()).collect();
    let mut n = d.cols.len() + 1;
    loop {
        let s = format!("column_{n}");
        if !names.contains(&s) {
            return s;
        }
        n += 1;
    }
}

/// 默认值是 nextval(…)：serial 列或手写的序列默认值，服务端不会把它改成 identity。
fn is_nextval(c: &ColDraft) -> bool {
    c.def_mode == "expr" && c.def_value.trim_start().to_lowercase().starts_with("nextval(")
}

/// nextval('模式.序列'::regclass) 里的序列名（取不到时原样返回表达式）。
fn sequence_of(expr: &str) -> String {
    let lower = expr.to_lowercase();
    let Some(i) = lower.find("nextval(") else { return expr.to_string() };
    let rest = &expr[i + 8..];
    let Some(q) = rest.find('\'') else { return expr.to_string() };
    let mut out = String::new();
    let mut chars = rest[q + 1..].chars().peekable();
    while let Some(c) = chars.next() {
        if c == '\'' {
            if chars.peek() == Some(&'\'') {
                chars.next();
                out.push('\'');
                continue;
            }
            return out;
        }
        out.push(c);
    }
    expr.to_string()
}

/// 标识符只在需要时加双引号（同 PostgreSQL 显示 regclass 的写法）。
fn ident(s: &str) -> String {
    let plain = !s.is_empty()
        && s.chars().next().map(|c| c.is_ascii_lowercase() || c == '_').unwrap_or(false)
        && s.chars().all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == '_' || c == '$');
    if plain {
        s.to_string()
    } else {
        format!("\"{}\"", s.replace('"', "\"\""))
    }
}

/// 表达式默认值的候选：常用函数，以及本模式里每个序列的 nextval(…)。
fn default_suggestions(p: &DesignerPage) -> Vec<String> {
    let mut v: Vec<String> = DEFAULT_EXPRS.iter().map(|s| s.to_string()).collect();
    for s in p.sequences.borrow().iter() {
        v.push(format!("nextval('{}'::regclass)", format!("{}.{}", ident(&p.db), ident(s)).replace('\'', "''")));
    }
    v
}

/// 载入时这一列已经是 identity 列（新勾选的还没有序列）。
fn was_identity(info: &Value, orig: &str) -> bool {
    !orig.is_empty() && api::arr(info, "columns").iter().any(|c| api::s(c, "name") == orig && !api::s(c, "identity").is_empty())
}

/// identity 列的序列参数（只读）：表结构 DDL 里这一列 `GENERATED … AS IDENTITY (…)` 括号中的部分
/// （服务端只写与默认值不同的参数，列名总是加双引号、每列一行）。没有括号时为空 = 全部为默认值。
fn identity_options(info: &Value, column: &str) -> String {
    let head = format!("\"{}\" ", column.replace('"', "\"\""));
    for line in api::s(info, "ddl").lines() {
        let l = line.trim_start();
        if !l.starts_with(&head) {
            continue;
        }
        if let Some(i) = l.find("AS IDENTITY (") {
            let rest = &l[i + 13..];
            if let Some(j) = rest.find(')') {
                return rest[..j].trim().to_string();
            }
        }
        return String::new();
    }
    String::new()
}

/// 检查约束原文末尾的 NOT VALID（去掉后服务端生成 VALIDATE CONSTRAINT，不删不加）。
fn strip_not_valid(expr: &str) -> String {
    let t = expr.trim_end();
    let n = "NOT VALID".len();
    if t.len() > n && t.is_char_boundary(t.len() - n) && t[t.len() - n..].eq_ignore_ascii_case("NOT VALID") {
        let head = t[..t.len() - n].trim_end();
        if head.ends_with(')') {
            return head.to_string();
        }
    }
    expr.to_string()
}

/// 新索引的自动名称（同 PostgreSQL 自己的命名：表_列_idx，唯一索引 表_列_key；索引名在模式里不能重复，所以带上表名）。
fn auto_name(table: &str, ix: &IdxDraft) -> String {
    let mut s = format!("{table}_{}{}", split_list(&ix.columns).join("_"), if ix.kind == "unique" { "_key" } else { "_idx" });
    while s.len() > 63 {
        s.pop();
    }
    s
}

fn table_name(p: &DesignerPage, d: &Draft) -> String {
    let n = d.opts.name.trim();
    if n.is_empty() {
        p.table.borrow().clone()
    } else {
        n.to_string()
    }
}

/// 改列名时同步索引（列与 INCLUDE）与外键里的引用。
fn rename_column(d: &mut Draft, i: usize, v: String) {
    let Some(c) = d.cols.get_mut(i) else { return };
    let old = std::mem::replace(&mut c.name, v.clone());
    if old.is_empty() || old == v {
        return;
    }
    let swap = |list: &str| split_list(list).into_iter().map(|x| if x == old { v.clone() } else { x }).collect::<Vec<_>>().join(", ");
    for ix in d.idx.iter_mut().filter(|x| x.locked.is_empty()) {
        ix.columns = swap(&ix.columns);
        ix.include = swap(&ix.include);
    }
    for f in d.fks.iter_mut() {
        // 外键的列与引用列一一对应，按位置替换（不能用 split_list 去掉空位）
        f.columns = f.columns.split(',').map(|x| if x.trim() == old { v.clone() } else { x.trim().to_string() }).collect::<Vec<_>>().join(", ");
    }
}

/// 删除列时移除可编辑索引与外键里的引用（同网页版 dropRefs：索引列删空的保留，外键的这一位留空，提交前检查会提示）。
fn drop_column(d: &mut Draft, i: usize) {
    if i >= d.cols.len() {
        return;
    }
    let c = d.cols.remove(i);
    if c.name.is_empty() {
        return;
    }
    let without = |list: &str| split_list(list).into_iter().filter(|x| *x != c.name).collect::<Vec<_>>().join(", ");
    for ix in d.idx.iter_mut().filter(|x| x.locked.is_empty()) {
        ix.columns = without(&ix.columns);
        ix.include = without(&ix.include);
    }
    for f in d.fks.iter_mut() {
        f.columns = f.columns.split(',').map(|x| if x.trim() == c.name { String::new() } else { x.trim().to_string() }).collect::<Vec<_>>().join(", ");
    }
}

fn is_concurrent(s: &str) -> bool {
    let u = s.trim_start().to_uppercase();
    u.starts_with("CREATE INDEX CONCURRENTLY") || u.starts_with("CREATE UNIQUE INDEX CONCURRENTLY") || u.starts_with("DROP INDEX CONCURRENTLY")
}

// ================= 界面：公共小件 =================

/// 改草稿并重画（重画推迟到空闲时：不在控件自己的信号处理里把它拆掉）。
fn edit(w: &Weak<DesignerPage>, f: impl FnOnce(&mut Draft)) {
    if let Some(p) = w.upgrade() {
        f(&mut p.draft.borrow_mut());
        p.changed();
    }
    rerender_later(w);
}

fn rerender_later(w: &Weak<DesignerPage>) {
    let w = w.clone();
    glib::idle_add_local_once(move || {
        if let Some(p) = w.upgrade() {
            p.render();
        }
    });
}

/// 定宽的输入框（width-chars 为最小宽度、max-width-chars 为自然宽度）。
fn sized_entry(text: &str, placeholder: &str, chars: i32, mono: bool) -> gtk::Entry {
    let e = util::entry(text, placeholder);
    e.set_width_chars(chars);
    e.set_max_width_chars(chars);
    if mono {
        e.add_css_class("lemi-mono");
    }
    e
}

/// 表单里靠左放置、不被拉宽的控件。
fn fixed(w: &impl IsA<gtk::Widget>) -> gtk::Box {
    let b = util::hbox(0);
    w.set_halign(gtk::Align::Start);
    w.set_hexpand(false);
    b.append(w);
    b
}

fn head_label(text: &str, tip: &str, center: bool) -> gtk::Widget {
    let l = util::label(text);
    l.add_css_class("lemi-form-label");
    if tip.is_empty() {
        if center {
            l.set_xalign(0.5);
        }
        return l.upcast();
    }
    let b = util::hbox(2);
    if center {
        b.set_halign(gtk::Align::Center);
    }
    b.append(&l);
    b.append(&util::info_tip(tip));
    b.upcast()
}

/// 只读的值：可选中、可折行。
fn value_label(text: &str, mono: bool) -> gtk::Label {
    let l = util::label(text);
    l.set_selectable(true);
    l.set_wrap(true);
    l.set_wrap_mode(pango::WrapMode::WordChar);
    l.set_max_width_chars(72);
    if mono {
        l.add_css_class("lemi-mono");
    }
    l
}

/// 小圆角标签：文字 + 可选的移除图标（点图标移除，不做成按钮免得撑高一行）。
fn chip(text: &str, remove: Option<Box<dyn Fn()>>) -> gtk::Box {
    let b = util::hbox(4);
    b.add_css_class("lemi-chip");
    b.set_valign(gtk::Align::Center);
    let l = gtk::Label::new(Some(text));
    l.add_css_class("lemi-mono");
    b.append(&l);
    if let Some(f) = remove {
        let img = icons::image("close", 12);
        img.set_cursor_from_name(Some("pointer"));
        img.set_tooltip_text(Some(&tr("common.remove")));
        let g = gtk::GestureClick::new();
        g.connect_released(move |_, _, _, _| f());
        img.add_controller(g);
        b.append(&img);
    }
    b
}

/// 弹出列表选择：文字按钮（`label` 非空）或只有加号图标的按钮；没有可选项时置灰。
fn pick_menu(label: &str, tooltip: &str, items: Vec<String>, mono: bool, on_pick: impl Fn(String) + 'static) -> gtk::MenuButton {
    let mb = gtk::MenuButton::new();
    if label.is_empty() {
        mb.set_child(Some(&icons::image("plus", 14)));
    } else {
        let bx = util::hbox(4);
        bx.append(&icons::image("plus", 14));
        bx.append(&gtk::Label::new(Some(label)));
        mb.set_child(Some(&bx));
    }
    mb.set_has_frame(false);
    mb.set_valign(gtk::Align::Center);
    if !tooltip.is_empty() {
        mb.set_tooltip_text(Some(tooltip));
    }
    mb.set_sensitive(!items.is_empty());
    let pop = gtk::Popover::new();
    let lb = gtk::ListBox::new();
    for t in &items {
        let l = util::label(t);
        if mono {
            l.add_css_class("lemi-mono");
        }
        util::margin(&l, 4);
        lb.append(&l);
    }
    {
        let pop = pop.clone();
        lb.connect_row_activated(move |_, r| {
            if let Some(t) = items.get(r.index() as usize) {
                on_pick(t.clone());
            }
            pop.popdown();
        });
    }
    let sw = gtk::ScrolledWindow::new();
    sw.set_child(Some(&lb));
    sw.set_max_content_height(300);
    sw.set_propagate_natural_height(true);
    sw.set_propagate_natural_width(true);
    pop.set_child(Some(&sw));
    mb.set_popover(Some(&pop));
    mb
}

/// 输入框 + 候选菜单（连在一起）：选中候选时填进输入框。
/// 候选在每次弹出时现取（例如序列在表结构之后才取到）。
fn entry_with_menu(e: &gtk::Entry, items: impl Fn() -> Vec<String> + 'static, tooltip: &str, after: impl Fn(&str) + 'static) -> gtk::Box {
    let b = util::hbox(0);
    b.add_css_class("linked");
    b.append(e);
    let mb = gtk::MenuButton::new();
    if !tooltip.is_empty() {
        mb.set_tooltip_text(Some(tooltip));
    }
    let pop = gtk::Popover::new();
    let lb = gtk::ListBox::new();
    let shown: std::rc::Rc<std::cell::RefCell<Vec<String>>> = Default::default();
    {
        let lb = lb.clone();
        let shown = shown.clone();
        pop.connect_show(move |_| {
            let list = items();
            util::clear_box_list(&lb);
            for t in &list {
                let l = util::label(t);
                l.add_css_class("lemi-mono");
                util::margin(&l, 3);
                lb.append(&l);
            }
            shown.replace(list);
        });
    }
    {
        let e = e.clone();
        let pop = pop.clone();
        lb.connect_row_activated(move |_, r| {
            let picked = shown.borrow().get(r.index() as usize).cloned();
            if let Some(t) = picked {
                e.set_text(&t);
                after(&t);
            }
            pop.popdown();
        });
    }
    let sw = gtk::ScrolledWindow::new();
    sw.set_child(Some(&lb));
    sw.set_max_content_height(300);
    sw.set_propagate_natural_height(true);
    sw.set_propagate_natural_width(true);
    pop.set_child(Some(&sw));
    mb.set_popover(Some(&pop));
    b.append(&mb);
    b
}

/// 标签在左、控件在右的只读 / 编辑表单（各段共用一个网格，标签列对齐）。
struct Form {
    grid: gtk::Grid,
    row: std::cell::Cell<i32>,
}

impl Form {
    fn new() -> Self {
        let grid = gtk::Grid::new();
        grid.set_row_spacing(10);
        grid.set_column_spacing(14);
        Form { grid, row: std::cell::Cell::new(0) }
    }

    /// 一行：标签与控件垂直居中（单行的输入框、值）。
    fn add(&self, label: &str, tip: &str, w: &impl IsA<gtk::Widget>) {
        self.put(label, tip, w, gtk::Align::Center);
    }

    /// 一行：多行的值（列表）顶端对齐。
    fn add_top(&self, label: &str, tip: &str, w: &impl IsA<gtk::Widget>) {
        self.put(label, tip, w, gtk::Align::Start);
    }

    fn put(&self, label: &str, tip: &str, w: &impl IsA<gtk::Widget>, align: gtk::Align) {
        let r = self.row.get();
        let l = util::label_with_tip(label, tip);
        l.set_halign(gtk::Align::End);
        l.set_valign(align);
        self.grid.attach(&l, 0, r, 1, 1);
        w.set_valign(align);
        self.grid.attach(w, 1, r, 1, 1);
        self.row.set(r + 1);
    }

    /// 段标题：分隔线 + 粗体标题 + 说明气泡，跨两列。
    fn section(&self, title: &str, tip: &str) {
        let r = self.row.get();
        let sep = gtk::Separator::new(gtk::Orientation::Horizontal);
        sep.set_margin_top(10);
        self.grid.attach(&sep, 0, r, 2, 1);
        let head = util::hbox(4);
        let t = util::label(title);
        t.add_css_class("lemi-heading");
        head.append(&t);
        if !tip.is_empty() {
            head.append(&util::info_tip(tip));
        }
        self.grid.attach(&head, 0, r + 1, 2, 1);
        self.row.set(r + 2);
    }
}

// ================= 渲染 =================

pub(super) fn render(p: &DesignerPage) {
    render_cols(p);
    render_idx(p);
    p.render_fks();
    render_constraints(p);
    render_opts(p);
}

/// 工具栏里表名后面的标记：分区子表（所属分区表在说明里）、分区表。
pub(super) fn render_marks(p: &DesignerPage) {
    util::clear_box(&p.marks);
    p.marks.set_visible(false);
    let info = p.info.borrow();
    let Some(part) = info.get("partition").filter(|v| v.is_object()) else { return };
    let parent = api::s(part, "parent");
    if !parent.is_empty() {
        let b = util::badge(&tr("ddl.kinds.partition"), "warning");
        p.marks.append(&b);
        p.marks.append(&util::info_tip(&trf!("linux.pg.partitionChild", parent = parent)));
        p.marks.set_visible(true);
    } else if !api::s(part, "key").is_empty() {
        let b = util::badge(&tr("linux.pg.kindPartitioned"), "accent");
        b.set_tooltip_text(Some(api::s(part, "key")));
        p.marks.append(&b);
        p.marks.set_visible(true);
    }
}

// ---------- 列 ----------

fn render_cols(p: &DesignerPage) {
    util::clear_box(&p.cols_box);
    let w = p.me.borrow().clone();
    let grid = gtk::Grid::new();
    grid.set_column_spacing(6);
    grid.set_row_spacing(4);
    // # | 名称 | 类型 | 可空 | 主键 | 自增（identity 方式）| 默认值 | 注释 | 操作
    let heads = [
        ("#".to_string(), String::new(), true),
        (tr("designer.col.name"), String::new(), false),
        (tr("designer.col.type"), String::new(), false),
        (tr("designer.col.nullable"), String::new(), true),
        (tr("designer.col.pk"), String::new(), true),
        (tr("designer.col.autoInc"), tr("postgres.designer.autoIncTip"), false),
        (tr("designer.col.default"), String::new(), false),
        (tr("designer.col.comment"), String::new(), false),
    ];
    for (ci, (t, tip, center)) in heads.iter().enumerate() {
        grid.attach(&head_label(t, tip, *center), ci as i32, 0, 1, 1);
    }
    let cols = p.draft.borrow().cols.clone();
    let n = cols.len();
    for (i, c) in cols.iter().enumerate() {
        let r = (i + 1) as i32;
        // 生成列不在设计器里修改（同网页版：整行锁定，只能删除）
        let locked = !c.generated.is_empty();
        let num = util::label(&(i + 1).to_string());
        num.set_xalign(0.5);
        num.add_css_class("lemi-small");
        num.add_css_class(if c.orig_name.is_empty() { "lemi-accent" } else { "lemi-muted" });
        if c.orig_name.is_empty() {
            num.add_css_class("lemi-bold");
        }
        grid.attach(&num, 0, r, 1, 1);

        let name = sized_entry(&c.name, "", 13, false);
        name.set_sensitive(!locked);
        if !c.orig_name.is_empty() && c.orig_name != c.name {
            name.set_tooltip_text(Some(&trf!("designer.renamedFrom", name = c.orig_name)));
        }
        p.bind_entry(&name, move |d, v| rename_column(d, i, v));
        grid.attach(&name, 1, r, 1, 1);

        let tcell: gtk::Widget = if locked {
            let l = util::label(&format!("{} · {}", c.type_, tr("designer.generated")));
            l.add_css_class("lemi-muted");
            l.set_tooltip_text(Some(&c.generation_expr));
            l.upcast()
        } else {
            let typ = sized_entry(&c.type_, "", 13, true);
            p.bind_entry(&typ, move |d, v| {
                if let Some(c) = d.cols.get_mut(i) {
                    c.type_ = v;
                }
            });
            entry_with_menu(&typ, || PG_TYPES.iter().map(|s| s.to_string()).collect(), "", |_| {}).upcast()
        };
        grid.attach(&tcell, 2, r, 1, 1);

        let nullable = gtk::CheckButton::new();
        nullable.set_active(c.nullable && !c.primary_key);
        nullable.set_sensitive(!c.primary_key && !locked);
        nullable.set_halign(gtk::Align::Center);
        p.bind_check(&nullable, move |d, v| {
            if let Some(c) = d.cols.get_mut(i) {
                c.nullable = v;
            }
        });
        grid.attach(&nullable, 3, r, 1, 1);

        let pk = gtk::CheckButton::new();
        pk.set_active(c.primary_key);
        pk.set_sensitive(!locked);
        pk.set_halign(gtk::Align::Center);
        {
            let w = w.clone();
            pk.connect_toggled(move |b| {
                let v = b.is_active();
                // 同网页版：设为主键时列不可空
                edit(&w, move |d| {
                    if let Some(c) = d.cols.get_mut(i) {
                        c.primary_key = v;
                        if v {
                            c.nullable = false;
                        }
                    }
                });
            });
        }
        grid.attach(&pk, 4, r, 1, 1);

        grid.attach(&identity_cell(p, i, c, locked), 5, r, 1, 1);
        grid.attach(&default_cell(p, i, c, locked), 6, r, 1, 1);

        let comment = util::entry(&c.comment, "");
        comment.set_width_chars(8);
        comment.set_max_width_chars(20);
        comment.set_hexpand(true);
        comment.set_sensitive(!locked);
        p.bind_entry(&comment, move |d, v| {
            if let Some(c) = d.cols.get_mut(i) {
                c.comment = v;
            }
        });
        grid.attach(&comment, 7, r, 1, 1);

        let acts = util::hbox(0);
        acts.append(&more_button(p, c, i, locked));
        let mv = |icon: &str, tip: String, j: Option<usize>| {
            let b = util::icon_button(icon, &tip);
            b.set_sensitive(j.is_some() && !locked);
            if let Some(j) = j {
                let w = w.clone();
                b.connect_clicked(move |_| {
                    edit(&w, move |d| {
                        if i < d.cols.len() && j < d.cols.len() {
                            d.cols.swap(i, j);
                        }
                    })
                });
            }
            b
        };
        acts.append(&mv("arrow-up", tr("designer.moveUp"), if i > 0 { Some(i - 1) } else { None }));
        acts.append(&mv("arrow-down", tr("designer.moveDown"), if i + 1 < n { Some(i + 1) } else { None }));
        let del = util::icon_button("trash", &tr("common.delete"));
        {
            let w = w.clone();
            del.connect_clicked(move |_| edit(&w, move |d| drop_column(d, i)));
        }
        acts.append(&del);
        grid.attach(&acts, 8, r, 1, 1);
    }
    p.cols_box.append(&grid);
}

/// 自增：选 identity 方式（无 / BY DEFAULT / ALWAYS）；默认值是 nextval(…) 的列只标出序列（服务端保持原样，不改成 identity）。
fn identity_cell(p: &DesignerPage, i: usize, c: &ColDraft, locked: bool) -> gtk::Widget {
    if is_nextval(c) {
        // 列拥有序列的是 serial；只是默认值引用别的序列的标 nextval
        let owned = !c.sequence.is_empty();
        let b = util::badge(if owned { "serial" } else { "nextval" }, "");
        b.add_css_class("lemi-mono");
        b.set_halign(gtk::Align::Start);
        b.set_tooltip_text(Some(&if owned { trf!("linux.pg.serialTip", seq = c.sequence) } else { trf!("linux.pg.nextvalTip", seq = sequence_of(&c.def_value)) }));
        return b.upcast();
    }
    let opts: Vec<(String, String)> = vec![("".into(), tr("designer.def.none")), ("by default".into(), "BY DEFAULT".into()), ("always".into(), "ALWAYS".into())];
    let cur = if !c.auto_increment {
        ""
    } else if c.identity == "always" {
        "always"
    } else {
        "by default"
    };
    let dd = util::dropdown(&opts, cur);
    dd.set_sensitive(!locked);
    dd.set_valign(gtk::Align::Center);
    dd.set_tooltip_text(Some(&tr("postgres.designer.identityTip")));
    let w = p.me.borrow().clone();
    dd.connect_selected_notify(move |dd| {
        let v = util::dropdown_value(dd, &opts);
        if let Some(p) = w.upgrade() {
            if let Some(c) = p.draft.borrow_mut().cols.get_mut(i) {
                c.auto_increment = !v.is_empty();
                c.identity = v;
            }
            p.changed();
        }
    });
    dd.upcast()
}

/// 默认值：方式（无 / NULL / 值 / 表达式）+ 值；表达式可以从常用函数与本模式序列的 nextval(…) 里选。
fn default_cell(p: &DesignerPage, i: usize, c: &ColDraft, locked: bool) -> gtk::Box {
    let w = p.me.borrow().clone();
    let opts: Vec<(String, String)> =
        vec![("none".into(), tr("designer.def.none")), ("null".into(), "NULL".into()), ("value".into(), tr("designer.def.value")), ("expr".into(), tr("designer.def.expr"))];
    let mode = if c.def_mode.is_empty() { "none" } else { c.def_mode.as_str() };
    let dd = util::dropdown(&opts, mode);
    dd.set_sensitive(!locked);
    dd.set_valign(gtk::Align::Center);
    {
        let w = w.clone();
        dd.connect_selected_notify(move |dd| {
            let m = util::dropdown_value(dd, &opts);
            // 同网页版：默认值为 NULL 时列要可空；换方式后自增一格可能要改成序列标记，整体重画
            edit(&w, move |d| {
                if let Some(c) = d.cols.get_mut(i) {
                    if m == "null" {
                        c.nullable = true;
                    }
                    c.def_mode = m;
                }
            });
        });
    }
    let b = util::hbox(4);
    b.append(&dd);
    let expr = mode == "expr";
    let val = sized_entry(&c.def_value, if expr { "now()" } else { "" }, 12, expr);
    val.set_sensitive(!locked);
    // 表达式常常比输入框长（nextval('模式.序列'::regclass)），悬停显示全文
    if expr && c.def_value.chars().count() > 12 {
        val.set_tooltip_text(Some(&c.def_value));
    }
    p.bind_entry(&val, move |d, v| {
        if let Some(c) = d.cols.get_mut(i) {
            c.def_value = v;
        }
    });
    if expr && !locked {
        let w2 = w.clone();
        let suggest = move || w2.upgrade().map(|p| default_suggestions(&p)).unwrap_or_default();
        let w = w.clone();
        let cell = entry_with_menu(&val, suggest, &tr("designer.def.expr"), move |t| {
            // 选了 nextval(…)：自增一格换成序列标记
            if t.starts_with("nextval(") {
                rerender_later(&w);
            }
        });
        b.append(&cell);
    } else if mode == "value" || expr {
        b.append(&val);
    }
    b
}

/// 列的更多属性：排序规则、改类型时的 USING（只对已有列），serial 序列、identity 序列参数与生成表达式只读。
fn more_button(p: &DesignerPage, c: &ColDraft, i: usize, locked: bool) -> gtk::MenuButton {
    let mb = gtk::MenuButton::new();
    mb.set_child(Some(&icons::image("more", 16)));
    mb.set_has_frame(false);
    mb.set_valign(gtk::Align::Center);
    mb.set_tooltip_text(Some(&tr("designer.details")));
    let pop = gtk::Popover::new();
    let f = Form::new();
    util::margin(&f.grid, 10);
    let coll = sized_entry(&c.collation, "C", 22, true);
    coll.set_sensitive(!locked && is_text_type(&c.type_));
    p.bind_entry(&coll, move |d, v| {
        if let Some(c) = d.cols.get_mut(i) {
            c.collation = v;
        }
    });
    f.add(&tr("designer.col.collation"), "", &coll);
    if !c.orig_name.is_empty() && !locked {
        let using = sized_entry(&c.using, &format!("\"{}\"::{}", c.name, c.type_), 22, true);
        p.bind_entry(&using, move |d, v| {
            if let Some(c) = d.cols.get_mut(i) {
                c.using = v;
            }
        });
        f.add(&tr("postgres.designer.using"), &tr("postgres.designer.usingTip"), &using);
    }
    if !c.sequence.is_empty() {
        f.add(&tr("linux.pg.sequence"), "", &value_label(&c.sequence, true));
    }
    let info = p.info.borrow().clone();
    if was_identity(&info, &c.orig_name) {
        let opts = identity_options(&info, &c.orig_name);
        let l = if opts.is_empty() {
            let l = util::label(&tr("linux.pg.seqDefault"));
            l.add_css_class("lemi-muted");
            l
        } else {
            value_label(&opts, true)
        };
        f.add(&tr("linux.pg.seqOptions"), &tr("linux.pg.seqOptionsTip"), &l);
    }
    if locked {
        f.add(&format!("{} ({})", tr("designer.generatedExpr"), c.generated), "", &value_label(&c.generation_expr, true));
    }
    pop.set_child(Some(&f.grid));
    mb.set_popover(Some(&pop));
    mb
}

// ---------- 索引 ----------

fn render_idx(p: &DesignerPage) {
    util::clear_box(&p.idx_box);
    let w = p.me.borrow().clone();
    if !p.table.borrow().is_empty() {
        // 并发创建与删除是执行选项，不算草稿改动；新建表时服务端不用它
        let row = util::hbox(2);
        let cb = gtk::CheckButton::with_label(&tr("linux.pg.concurrently"));
        cb.set_active(p.concurrently.get());
        {
            let w = w.clone();
            cb.connect_toggled(move |b| {
                if let Some(p) = w.upgrade() {
                    p.concurrently.set(b.is_active());
                }
            });
        }
        row.append(&cb);
        row.append(&util::info_tip(&tr("linux.pg.concurrentlyTip")));
        row.set_margin_bottom(6);
        p.idx_box.append(&row);
    }
    let d = p.draft.borrow().clone();
    if d.idx.is_empty() {
        p.idx_box.append(&util::muted(&tr("designer.noIndexes")));
        return;
    }
    let table = table_name(p, &d);
    let all_cols: Vec<String> = d.cols.iter().map(|c| c.name.trim().to_string()).filter(|c| !c.is_empty()).collect();
    let grid = gtk::Grid::new();
    grid.set_column_spacing(8);
    grid.set_row_spacing(4);
    // 名称 | 类型 | 方法 | 列 | 删除；第二行：可编辑的为 INCLUDE 与 WHERE，锁定的为完整定义
    grid.attach(&head_label(&tr("designer.idxName"), "", false), 0, 0, 1, 1);
    grid.attach(&head_label(&tr("designer.idxType"), "", false), 1, 0, 1, 1);
    grid.attach(&head_label(&tr("linux.pg.method"), &tr("linux.pg.methodTip"), false), 2, 0, 1, 1);
    grid.attach(&head_label(&tr("designer.sec.columns"), "", false), 3, 0, 1, 1);
    let mut r = 1;
    for (i, ix) in d.idx.iter().enumerate() {
        let sep = gtk::Separator::new(gtk::Orientation::Horizontal);
        sep.set_margin_top(4);
        sep.set_margin_bottom(4);
        grid.attach(&sep, 0, r, 5, 1);
        r += 1;
        let locked = !ix.locked.is_empty();
        let name = sized_entry(&ix.name, &tr("designer.idxName"), 22, true);
        name.set_sensitive(!locked);
        p.bind_entry(&name, move |d, v| {
            if let Some(x) = d.idx.get_mut(i) {
                x.name = v;
            }
        });
        grid.attach(&name, 0, r, 1, 1);

        let kinds: Vec<(String, String)> = vec![("index".into(), tr("designer.idxKind.index")), ("unique".into(), tr("designer.idxKind.unique"))];
        let kind = util::dropdown(&kinds, &ix.kind);
        kind.set_sensitive(!locked);
        kind.set_valign(gtk::Align::Center);
        {
            let w = w.clone();
            let table = table.clone();
            kind.connect_selected_notify(move |dd| {
                let v = util::dropdown_value(dd, &kinds);
                let table = table.clone();
                // 名称还是自动生成的就跟着换后缀
                edit(&w, move |d| {
                    if let Some(x) = d.idx.get_mut(i) {
                        let auto = !split_list(&x.columns).is_empty() && x.name == auto_name(&table, x);
                        x.kind = v;
                        if auto {
                            x.name = auto_name(&table, x);
                        }
                    }
                });
            });
        }
        grid.attach(&kind, 1, r, 1, 1);

        let mut methods: Vec<(String, String)> = METHODS.iter().map(|m| (m.to_string(), m.to_lowercase())).collect();
        let cur = if ix.method.is_empty() { "BTREE".to_string() } else { ix.method.to_uppercase() };
        if !methods.iter().any(|(m, _)| *m == cur) {
            methods.push((cur.clone(), cur.to_lowercase()));
        }
        let method = util::dropdown(&methods, &cur);
        method.set_sensitive(!locked);
        method.set_valign(gtk::Align::Center);
        {
            let w = w.clone();
            method.connect_selected_notify(move |dd| {
                let v = util::dropdown_value(dd, &methods);
                if let Some(p) = w.upgrade() {
                    if let Some(x) = p.draft.borrow_mut().idx.get_mut(i) {
                        x.method = v;
                    }
                    p.changed();
                }
            });
        }
        grid.attach(&method, 2, r, 1, 1);

        let chips = util::hbox(4);
        chips.set_hexpand(true);
        let key_cols = split_list(&ix.columns);
        for c in &key_cols {
            let text = if c == EXPR_COL { format!("({})", tr("designer.def.expr")) } else { c.clone() };
            let remove: Option<Box<dyn Fn()>> = if locked {
                None
            } else {
                let w = w.clone();
                let c = c.clone();
                Some(Box::new(move || {
                    let c = c.clone();
                    edit(&w, move |d| {
                        if let Some(x) = d.idx.get_mut(i) {
                            x.columns = split_list(&x.columns).into_iter().filter(|y| *y != c).collect::<Vec<_>>().join(", ");
                        }
                    });
                }))
            };
            chips.append(&chip(&text, remove));
        }
        if !locked {
            let avail: Vec<String> = all_cols.iter().filter(|c| !key_cols.contains(c)).cloned().collect();
            let w = w.clone();
            let table = table.clone();
            chips.append(&pick_menu(&tr("designer.addIdxColumn"), "", avail, true, move |c| {
                let table = table.clone();
                edit(&w, move |d| {
                    if let Some(x) = d.idx.get_mut(i) {
                        let auto = x.name.trim().is_empty() || x.name == auto_name(&table, x);
                        let mut list = split_list(&x.columns);
                        list.push(c);
                        x.columns = list.join(", ");
                        if auto {
                            x.name = auto_name(&table, x);
                        }
                    }
                });
            }));
        }
        grid.attach(&chips, 3, r, 1, 1);

        let del = util::icon_button("trash", &tr("common.delete"));
        {
            let w = w.clone();
            del.connect_clicked(move |_| {
                edit(&w, move |d| {
                    if i < d.idx.len() {
                        d.idx.remove(i);
                    }
                })
            });
        }
        grid.attach(&del, 4, r, 1, 1);
        r += 1;

        let detail = util::hbox(6);
        if locked {
            let (text, tip) = lock_badge(ix);
            detail.append(&util::badge(&text, ""));
            detail.append(&util::info_tip(&tip));
            let def = api::s(&ix.raw, "definition").to_string();
            let l = util::label(&def);
            l.add_css_class("lemi-mono");
            l.add_css_class("lemi-muted");
            l.add_css_class("lemi-small");
            l.set_selectable(true);
            l.set_tooltip_text(Some(&def));
            util::ellipsize(&l);
            l.set_hexpand(true);
            detail.append(&l);
        } else {
            let inc_label = util::label("INCLUDE");
            inc_label.add_css_class("lemi-form-label");
            detail.append(&inc_label);
            detail.append(&util::info_tip(&tr("linux.pg.includeTip")));
            let inc = split_list(&ix.include);
            for c in &inc {
                let w = w.clone();
                let c2 = c.clone();
                detail.append(&chip(
                    c,
                    Some(Box::new(move || {
                        let c = c2.clone();
                        edit(&w, move |d| {
                            if let Some(x) = d.idx.get_mut(i) {
                                x.include = split_list(&x.include).into_iter().filter(|y| *y != c).collect::<Vec<_>>().join(", ");
                            }
                        });
                    })),
                ));
            }
            let avail: Vec<String> = all_cols.iter().filter(|c| !key_cols.contains(c) && !inc.contains(c)).cloned().collect();
            {
                let w = w.clone();
                detail.append(&pick_menu("", &tr("designer.addIdxColumn"), avail, true, move |c| {
                    edit(&w, move |d| {
                        if let Some(x) = d.idx.get_mut(i) {
                            let mut list = split_list(&x.include);
                            list.push(c);
                            x.include = list.join(", ");
                        }
                    });
                }));
            }
            let gap = util::hbox(0);
            gap.set_size_request(10, -1);
            detail.append(&gap);
            let wl = util::label("WHERE");
            wl.add_css_class("lemi-form-label");
            detail.append(&wl);
            detail.append(&util::info_tip(&tr("linux.pg.whereTip")));
            let cond = util::entry(&ix.cond, "deleted_at IS NULL");
            cond.add_css_class("lemi-mono");
            cond.set_hexpand(true);
            cond.set_width_chars(12);
            p.bind_entry(&cond, move |d, v| {
                if let Some(x) = d.idx.get_mut(i) {
                    x.cond = v;
                }
            });
            detail.append(&cond);
        }
        grid.attach(&detail, 1, r, 3, 1);
        r += 1;
    }
    p.idx_box.append(&grid);
}

/// 锁定索引的标记与说明：排除约束、表达式索引，其他（部分索引、INCLUDE、btree / hash 以外的方法）只能删除。
fn lock_badge(ix: &IdxDraft) -> (String, String) {
    if api::s(&ix.raw, "constraint") == "x" {
        (tr("linux.pg.idxExclude"), tr("linux.pg.idxExcludeTip"))
    } else if split_list(&ix.columns).iter().any(|c| c == EXPR_COL) {
        (tr("designer.idxExpr"), tr("designer.idxExprTip"))
    } else {
        (tr("linux.pg.idxLocked"), tr("linux.pg.idxLockedTip"))
    }
}

// ---------- 约束 ----------

fn render_constraints(p: &DesignerPage) {
    util::clear_box(&p.cons_box);
    let w = p.me.borrow().clone();
    let head = util::hbox(4);
    let t = util::label(&tr("postgres.designer.checks"));
    t.add_css_class("lemi-heading");
    head.append(&t);
    head.append(&util::info_tip(&tr("linux.pg.checksTip")));
    head.set_margin_bottom(4);
    p.cons_box.append(&head);
    let checks = p.draft.borrow().checks.clone();
    if checks.is_empty() {
        p.cons_box.append(&util::muted(&tr("postgres.designer.noChecks")));
    } else {
        let grid = gtk::Grid::new();
        grid.set_column_spacing(8);
        grid.set_row_spacing(4);
        grid.attach(&head_label(&tr("common.name"), "", false), 0, 0, 1, 1);
        grid.attach(&head_label(&tr("designer.def.expr"), "", false), 1, 0, 1, 1);
        for (i, k) in checks.iter().enumerate() {
            let r = (i + 1) as i32;
            let name = sized_entry(&k.name, &tr("postgres.designer.checkName"), 22, true);
            name.set_sensitive(!k.inherited);
            p.bind_entry(&name, move |d, v| {
                if let Some(x) = d.checks.get_mut(i) {
                    x.name = v;
                }
            });
            grid.attach(&name, 0, r, 1, 1);
            let expr = util::entry(&k.expr, "price > 0");
            expr.add_css_class("lemi-mono");
            expr.set_hexpand(true);
            expr.set_width_chars(20);
            expr.set_sensitive(!k.inherited);
            p.bind_entry(&expr, move |d, v| {
                if let Some(x) = d.checks.get_mut(i) {
                    x.expr = v;
                }
            });
            grid.attach(&expr, 1, r, 1, 1);
            let st = util::hbox(4);
            if k.inherited {
                st.append(&util::badge(&tr("postgres.designer.inherited"), ""));
            } else if k.not_valid {
                st.append(&util::badge("NOT VALID", "warning"));
                // 校验：去掉 NOT VALID，服务端生成 VALIDATE CONSTRAINT（不删不加）
                let v = gtk::Button::with_label(&tr("linux.pg.validate"));
                v.add_css_class("flat");
                v.add_css_class("lemi-flat");
                v.set_tooltip_text(Some(&tr("linux.pg.validateTip")));
                let w = w.clone();
                v.connect_clicked(move |_| {
                    edit(&w, move |d| {
                        if let Some(x) = d.checks.get_mut(i) {
                            x.expr = strip_not_valid(&x.expr);
                            x.not_valid = false;
                        }
                    })
                });
                st.append(&v);
            }
            grid.attach(&st, 2, r, 1, 1);
            let del = util::icon_button("trash", &tr("common.delete"));
            del.set_sensitive(!k.inherited);
            {
                let w = w.clone();
                del.connect_clicked(move |_| {
                    edit(&w, move |d| {
                        if i < d.checks.len() {
                            d.checks.remove(i);
                        }
                    })
                });
            }
            grid.attach(&del, 3, r, 1, 1);
        }
        p.cons_box.append(&grid);
    }

    let info = p.info.borrow().clone();
    let excludes = api::arr(&info, "excludes");
    if !excludes.is_empty() {
        let sep = gtk::Separator::new(gtk::Orientation::Horizontal);
        sep.set_margin_top(14);
        sep.set_margin_bottom(6);
        p.cons_box.append(&sep);
        let head = util::hbox(4);
        let t = util::label(&tr("linux.pg.excludes"));
        t.add_css_class("lemi-heading");
        head.append(&t);
        head.append(&util::info_tip(&tr("linux.pg.excludesTip")));
        head.set_margin_bottom(4);
        p.cons_box.append(&head);
        let grid = gtk::Grid::new();
        grid.set_column_spacing(12);
        grid.set_row_spacing(6);
        for (r, x) in excludes.iter().enumerate() {
            let n = util::label(api::s(x, "name"));
            n.add_css_class("lemi-mono");
            n.set_valign(gtk::Align::Start);
            grid.attach(&n, 0, r as i32, 1, 1);
            let e = value_label(api::s(x, "expr"), true);
            e.add_css_class("lemi-muted");
            e.set_hexpand(true);
            grid.attach(&e, 1, r as i32, 1, 1);
            if api::b(x, "inherited") {
                grid.attach(&util::badge(&tr("postgres.designer.inherited"), ""), 2, r as i32, 1, 1);
            }
        }
        p.cons_box.append(&grid);
    }
}

// ---------- 表选项 ----------

fn render_opts(p: &DesignerPage) {
    util::clear_box(&p.opts_box);
    let o = p.draft.borrow().opts.clone();
    let f = Form::new();
    f.grid.set_halign(gtk::Align::Start);
    f.grid.set_margin_start(6);
    f.grid.set_margin_top(4);
    let name = sized_entry(&o.name, "", 30, true);
    p.bind_entry(&name, |d, v| d.opts.name = v);
    f.add(&tr("designer.opt.name"), "", &fixed(&name));
    if !p.catalog.is_empty() {
        f.add(&tr("linux.pg.catalog"), "", &value_label(&p.catalog, true));
    }
    f.add(&tr("linux.pg.schema"), "", &value_label(&p.db, true));
    let cm = sized_entry(&o.comment, "", 44, false);
    p.bind_entry(&cm, |d, v| d.opts.comment = v);
    f.add(&tr("designer.opt.comment"), "", &fixed(&cm));
    let ts = sized_entry(&o.tablespace, "pg_default", 20, true);
    p.bind_entry(&ts, |d, v| d.opts.tablespace = v);
    f.add(&tr("postgres.designer.tablespace"), "", &fixed(&ts));
    let ai = sized_entry(&o.auto_increment, "", 14, false);
    p.bind_entry(&ai, |d, v| d.opts.auto_increment = v);
    f.add(&tr("postgres.designer.restart"), &tr("postgres.designer.restartTip"), &fixed(&ai));
    let info = p.info.borrow().clone();
    if !p.table.borrow().is_empty() && info.is_object() {
        storage_block(&f, &info);
        if let Some(part) = info.get("partition").filter(|v| v.is_object()) {
            partition_block(&f, part);
        }
        rls_block(&f, &info);
    }
    p.opts_box.append(&f.grid);
}

/// 存储（只读）：表类型、访问方法、UNLOGGED、继承、存储参数（WITH (…)）。
fn storage_block(f: &Form, info: &Value) {
    let opts = info.get("options").cloned().unwrap_or(Value::Null);
    f.section(&tr("linux.pg.storage"), &tr("linux.pg.storageTip"));
    let kind = match api::s(&opts, "relkind") {
        "partitioned" => tr("linux.pg.kindPartitioned"),
        "foreign" => tr("linux.pg.kindForeign"),
        _ => tr("linux.pg.kindTable"),
    };
    f.add(&tr("linux.pg.tableKind"), "", &value_label(&kind, false));
    let am = api::s(&opts, "access_method");
    if !am.is_empty() {
        f.add(&tr("linux.pg.accessMethod"), "", &value_label(am, true));
    }
    if api::s(&opts, "persistence") == "unlogged" {
        let b = util::hbox(4);
        b.append(&util::badge("UNLOGGED", "warning"));
        b.append(&util::info_tip(&tr("linux.pg.unloggedTip")));
        f.add(&tr("linux.pg.persistence"), "", &fixed(&b));
    }
    let inherits: Vec<String> = api::arr(info, "inherits").iter().filter_map(|v| v.as_str().map(String::from)).collect();
    if !inherits.is_empty() {
        f.add(&tr("linux.pg.inherits"), "", &value_label(&inherits.join(", "), true));
    }
    let params: Vec<String> = opts
        .as_object()
        .map(|m| m.iter().filter(|(k, _)| !matches!(k.as_str(), "relkind" | "persistence" | "access_method")).map(|(k, v)| format!("{k}={}", crate::core::model::value_text(v))).collect())
        .unwrap_or_default();
    if params.is_empty() {
        let l = util::label(&tr("common.none"));
        l.add_css_class("lemi-muted");
        f.add(&tr("linux.pg.storageParams"), "", &l);
    } else {
        f.add(&tr("linux.pg.storageParams"), "", &value_label(&params.join(", "), true));
    }
}

/// 分区（只读）：分区表的分区键与子分区（很多时只列前 30 个），分区子表的所属分区表与边界。
fn partition_block(f: &Form, part: &Value) {
    f.section(&tr("linux.pg.partition"), &tr("linux.pg.partitionTip"));
    for (key, label) in [("key", "linux.pg.partitionKey"), ("parent", "linux.pg.partitionOf"), ("bound", "linux.pg.partitionBound")] {
        let v = api::s(part, key);
        if !v.is_empty() {
            f.add(&tr(label), "", &value_label(v, true));
        }
    }
    if api::s(part, "key").is_empty() {
        return;
    }
    let children = api::arr(part, "children");
    let label = trf!("linux.pg.partitions", n = children.len());
    if children.is_empty() {
        let l = util::label(&tr("common.none"));
        l.add_css_class("lemi-muted");
        f.add(&label, "", &l);
        return;
    }
    let g = gtk::Grid::new();
    g.set_column_spacing(16);
    g.set_row_spacing(4);
    for (r, ch) in children.iter().take(MAX_PARTITIONS).enumerate() {
        let n = util::label(api::s(ch, "name"));
        n.add_css_class("lemi-mono");
        n.set_selectable(true);
        g.attach(&n, 0, r as i32, 1, 1);
        let b = value_label(api::s(ch, "detail"), true);
        b.add_css_class("lemi-muted");
        g.attach(&b, 1, r as i32, 1, 1);
    }
    if children.len() > MAX_PARTITIONS {
        let more = util::label(&trf!("linux.pg.more", n = children.len() - MAX_PARTITIONS));
        more.add_css_class("lemi-muted");
        g.attach(&more, 0, MAX_PARTITIONS as i32, 2, 1);
    }
    f.add_top(&label, "", &g);
}

/// 行级安全（只读）：是否启用、FORCE、策略。
fn rls_block(f: &Form, info: &Value) {
    f.section(&tr("linux.pg.rls"), &tr("linux.pg.rlsTip"));
    let on = api::b(info, "rls");
    let st = util::hbox(6);
    let l = util::label(&if on { tr("common.enabled") } else { tr("linux.pg.rlsOff") });
    if !on {
        l.add_css_class("lemi-muted");
    }
    st.append(&l);
    if api::b(info, "force_rls") {
        let b = util::badge("FORCE", "");
        b.set_tooltip_text(Some(&tr("linux.pg.forceTip")));
        st.append(&b);
    }
    f.add(&tr("common.status"), "", &fixed(&st));
    let policies = api::arr(info, "policies");
    if !policies.is_empty() {
        let list = util::vbox(10);
        for pol in policies {
            list.append(&policy_view(pol));
        }
        f.add_top(&tr("linux.pg.policies"), "", &list);
    } else if on {
        let l = util::label(&tr("linux.pg.noPolicies"));
        l.add_css_class("lemi-warning");
        f.add(&tr("linux.pg.policies"), "", &l);
    }
}

fn policy_view(pol: &Value) -> gtk::Box {
    let b = util::vbox(2);
    let head = util::hbox(6);
    let n = util::label(api::s(pol, "name"));
    n.add_css_class("lemi-mono");
    n.add_css_class("lemi-bold");
    head.append(&n);
    let cmd = api::s(pol, "command");
    head.append(&util::badge(if cmd.is_empty() { "ALL" } else { cmd }, ""));
    let permissive = pol.get("permissive").and_then(Value::as_bool).unwrap_or(true);
    head.append(&util::badge(if permissive { "PERMISSIVE" } else { "RESTRICTIVE" }, ""));
    let roles: Vec<String> = api::arr(pol, "roles").iter().filter_map(|r| r.as_str()).map(|r| if r == "public" { "PUBLIC".to_string() } else { r.to_string() }).collect();
    let to = util::label(&format!("TO {}", if roles.is_empty() { "PUBLIC".to_string() } else { roles.join(", ") }));
    to.add_css_class("lemi-mono");
    to.add_css_class("lemi-muted");
    to.add_css_class("lemi-small");
    head.append(&to);
    b.append(&head);
    for (key, kw) in [("using", "USING"), ("with_check", "WITH CHECK")] {
        let v = api::s(pol, key);
        if !v.is_empty() {
            let l = value_label(&format!("{kw} ({v})"), true);
            l.add_css_class("lemi-muted");
            l.add_css_class("lemi-small");
            b.append(&l);
        }
    }
    b
}

// ---------- 预览 ----------

/// 预览对话框的说明：语句在一个事务里（任何一条失败整体回滚）；CONCURRENTLY 的索引语句在事务之后单独执行。
pub(super) fn preview_hints(content: &gtk::Box, stmts: &[String]) {
    if stmts.iter().any(|s| s.trim_start().to_uppercase().starts_with("BEGIN")) {
        content.append(&hint("info", &tr("postgres.designer.txHint"), false));
    }
    if stmts.iter().any(|s| is_concurrent(s)) {
        content.append(&hint("warning", &tr("linux.pg.concurrentHint"), true));
    }
}

fn hint(icon: &str, text: &str, warn: bool) -> gtk::Box {
    let b = util::hbox(8);
    b.add_css_class("lemi-hintbox");
    let img = icons::image(icon, 16);
    img.add_css_class(if warn { "lemi-warning" } else { "lemi-muted" });
    img.set_valign(gtk::Align::Start);
    b.append(&img);
    let l = util::label(text);
    l.set_wrap(true);
    l.set_wrap_mode(pango::WrapMode::WordChar);
    l.set_max_width_chars(80);
    l.set_hexpand(true);
    if warn {
        l.add_css_class("lemi-warning");
    }
    b.append(&l);
    b
}

// ================= 自测 =================

/// 弹出「列」分区第 `row` 行的「更多属性」气泡（操作格里的第一个按钮）。
pub(super) fn popup_more(p: &DesignerPage, row: usize) -> Option<gtk::Popover> {
    let grid = p.cols_box.first_child()?.downcast::<gtk::Grid>().ok()?;
    let acts = grid.child_at(8, row as i32 + 1)?;
    let mb = acts.first_child()?.downcast::<gtk::MenuButton>().ok()?;
    mb.popup();
    mb.popover()
}

/// 弹出「列」分区第 `row` 行表达式默认值的候选菜单（默认值格：方式下拉 + 输入框与候选按钮）。
pub(super) fn popup_default(p: &DesignerPage, row: usize) -> Option<gtk::Popover> {
    let grid = p.cols_box.first_child()?.downcast::<gtk::Grid>().ok()?;
    let cell = grid.child_at(6, row as i32 + 1)?;
    let mb = cell.last_child()?.last_child()?.downcast::<gtk::MenuButton>().ok()?;
    mb.popup();
    mb.popover()
}

// ================= 自测样例的示例修改 =================

/// 在写死的样例草稿上做几处修改（自测截图里显示改名、USING、新列、新索引、新约束、新建表等状态）。
/// users-* 三组修改合起来就是预览对话框样例（samples/preview.json）里那些语句对应的草稿。
pub(super) fn sample_edit(p: &DesignerPage, which: &str) {
    let mut d = p.draft.borrow_mut();
    let col = |name: &str, typ: &str, nullable: bool, comment: &str| ColDraft { name: name.into(), type_: typ.into(), nullable, def_mode: "none".into(), comment: comment.into(), ..Default::default() };
    match which {
        "users-columns" => {
            if let Some(i) = d.cols.iter().position(|c| c.name == "name") {
                rename_column(&mut *d, i, "display_name".into());
            }
            if let Some(c) = d.cols.iter_mut().find(|c| c.name == "price") {
                c.type_ = "numeric(12,2)".into();
                c.using = "round(price, 2)".into();
            }
            d.cols.push(col("nickname", "varchar(64)", true, "昵称"));
        }
        "users-indexes" => {
            d.idx.push(IdxDraft {
                name: "users_st_created_idx".into(),
                kind: "index".into(),
                columns: "st, created".into(),
                method: "BTREE".into(),
                include: "email".into(),
                cond: "price > 0".into(),
                ..Default::default()
            });
            p.concurrently.set(true);
        }
        "users-checks" => d.checks.push(CheckDraft { name: "nickname_len".into(), expr: "length(nickname) <= 32".into(), ..Default::default() }),
        "orders-checks" => d.checks.push(CheckDraft { name: "total_scale".into(), expr: "scale(total) <= 2".into(), ..Default::default() }),
        // 校验 NOT VALID 的约束（同点「校验」）：服务端生成 VALIDATE CONSTRAINT
        "orders-validate" => {
            for k in d.checks.iter_mut().filter(|k| k.not_valid && !k.inherited) {
                k.expr = strip_not_valid(&k.expr);
                k.not_valid = false;
            }
        }
        // identity 方式互换，自增起点 5000（第一个 identity 列 RESTART）
        "orders-identity" => {
            for c in d.cols.iter_mut() {
                match c.name.as_str() {
                    "id" => c.identity = "always".into(),
                    "ref_no" => c.identity = "by default".into(),
                    _ => {}
                }
            }
            d.opts.auto_increment = "5000".into();
        }
        "new-table" => {
            d.opts.name = "invoices".into();
            d.opts.comment = "发票".into();
            if let Some(c) = d.cols.first_mut() {
                c.identity = "always".into();
            }
            d.cols.push(col("order_id", "bigint", false, "订单号"));
            let mut amount = col("amount", "numeric(12,2)", false, "");
            amount.def_mode = "value".into();
            amount.def_value = "0".into();
            d.cols.push(amount);
            let mut at = col("issued_at", "timestamptz", false, "");
            at.def_mode = "expr".into();
            at.def_value = "now()".into();
            d.cols.push(at);
            let mut seq = col("seq", "bigint", true, "");
            seq.def_mode = "expr".into();
            seq.def_value = "nextval('app.counter'::regclass)".into();
            d.cols.push(seq);
            d.checks.push(CheckDraft { name: "amount_pos".into(), expr: "amount >= 0".into(), ..Default::default() });
        }
        _ => {}
    }
}
