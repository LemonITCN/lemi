//! 数据表格（spec §9.1）：`GridView` 负责绘制与基本交互，这里加上要调用核心的部分——复制为多种格式
//! （`grid.copy`）、从表格软件粘贴（`grid.parse_paste`）、右键菜单、表头菜单、值面板、外键跳转，
//! 以及提交前的变更集（`grid.changeset`）。表格页、控制台结果、智能体结果表都用它。

pub mod cells;
pub mod model;
pub mod view;

use std::cell::RefCell;
use std::future::Future;
use std::pin::Pin;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gio, glib};
use serde_json::{json, Value};

use self::model::{Col, GridModel};
use crate::features::drivers::MenuItem;
use self::view::{GridEvent, GridView};
use crate::core::model::ResultColumn;
use crate::core::rpc::{call, RpcError};
use crate::core::{tr, ctx::ctx};
use crate::trf;
use crate::widgets::util;

pub type LoadFull = Rc<dyn Fn(usize, usize) -> Pin<Box<dyn Future<Output = Result<Value, RpcError>>>>>;

#[derive(Default, Clone)]
struct GridCtx {
    dialect: String,
    /// 连接的查询语言（sql:mysql / sql:sqlite / sql:postgres / mongo / redis / es），复制为 SQL 时以它为准
    language: String,
    db: String,
    table: String,
    /// 表结构（TableInfo）：外键、被引用、可空、枚举、生成列
    info: Value,
    /// 数据模型：relational（空）/ document / keyvalue / search（非关系库的结果按文档处理）
    model: String,
}

#[derive(Default)]
struct Hooks {
    changed: Option<Rc<dyn Fn(usize)>>,
    sort: Option<Rc<dyn Fn(String, Option<bool>)>>,
    filter: Option<Rc<dyn Fn(String)>>,
    submit: Option<Rc<dyn Fn()>>,
    selection: Option<Rc<dyn Fn()>>,
    open_table: Option<Rc<dyn Fn(String, String, String)>>,
    load_full: Option<LoadFull>,
    /// 行右键菜单的追加项（驱动的行菜单、整篇文档）：参数为数据行号
    extra_menu: Option<Rc<dyn Fn(usize) -> Vec<MenuItem>>>,
}

pub struct DataGrid {
    pub root: gtk::ScrolledWindow,
    pub view: GridView,
    ctx: RefCell<GridCtx>,
    hooks: RefCell<Hooks>,
    menu_col: std::cell::Cell<usize>,
}

impl DataGrid {
    pub fn new() -> Rc<Self> {
        let view = GridView::new();
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&view));
        sw.set_vexpand(true);
        sw.set_hexpand(true);
        let g = Rc::new(DataGrid { root: sw, view, ctx: RefCell::new(GridCtx::default()), hooks: RefCell::new(Hooks::default()), menu_col: std::cell::Cell::new(0) });
        g.apply_settings();
        {
            let w = Rc::downgrade(&g);
            g.view.set_callback(move |ev| {
                if let Some(g) = w.upgrade() {
                    g.on_event(ev);
                }
            });
        }
        g.install_actions();
        {
            let w = Rc::downgrade(&g);
            crate::app::theme::on_change(move || {
                let Some(g) = w.upgrade() else { return false };
                g.apply_settings();
                true
            });
        }
        g
    }

    /// 客户端设置里的表格字号、行高、NULL 显示文字。
    pub fn apply_settings(&self) {
        let c = ctx();
        let fs = c.setting_f64("grid.font_size", 12.0);
        let rh = c.setting_f64("grid.row_height", 24.0);
        self.view.set_null_text(&c.setting_str("grid.null_text", "NULL"));
        self.view.set_metrics(if fs > 0.0 { fs } else { 12.0 }, if rh > 0.0 { rh } else { 24.0 });
    }

    // ---------- 数据 ----------

    /// 装入结果：列、行、是否可编辑、键列。
    pub fn set_data(&self, cols: &[ResultColumn], rows: Vec<Vec<Value>>, editable: bool, key_cols: Vec<String>) {
        let mut cs: Vec<Col> = cols.iter().map(Col::from_result).collect();
        self.apply_info(&mut cs);
        let mut m = GridModel::new(cs, rows, editable, key_cols);
        m.model = self.ctx.borrow().model.clone();
        self.view.set_model(m);
    }

    /// 数据模型（relational / document / keyvalue / search）：文档类结果的编辑、复制、筛选与值面板按文档处理。
    /// 在 `set_data` 之前调用。
    pub fn set_data_model(&self, model: &str) {
        let model = if model == "relational" { String::new() } else { model.to_string() };
        self.ctx.borrow_mut().model = model.clone();
        self.view.model_mut().model = model;
    }

    /// 文档类结果（非关系库）。
    pub fn doc_mode(&self) -> bool {
        self.view.model().doc_mode()
    }

    /// 行右键菜单的追加项（参数为数据行号；新行不追加）。
    pub fn set_extra_menu(&self, f: Rc<dyn Fn(usize) -> Vec<MenuItem>>) {
        self.hooks.borrow_mut().extra_menu = Some(f);
    }

    /// 结果的列与原始行（不含未提交的修改）。
    pub fn data_snapshot(&self) -> (Vec<ResultColumn>, Vec<Vec<Value>>) {
        let m = self.view.model();
        (m.cols.iter().map(|c| c.raw.clone()).collect(), m.rows.clone())
    }

    pub fn append_rows(&self, rows: Vec<Vec<Value>>) {
        self.view.append_rows(rows);
    }

    /// 方言、查询语言、库、表（复制为 INSERT/UPDATE、外键跳转用）。
    pub fn set_context(&self, dialect: &str, language: &str, db: &str, table: &str) {
        let mut c = self.ctx.borrow_mut();
        c.dialect = dialect.to_string();
        c.language = language.to_string();
        c.db = db.to_string();
        c.table = table.to_string();
    }

    /// 表结构（TableInfo）：生成列只读、可空、枚举值、外键。
    pub fn set_table_info(&self, info: &Value) {
        self.ctx.borrow_mut().info = info.clone();
        let mut m = self.view.model_mut();
        let mut cols = std::mem::take(&mut m.cols);
        drop(m);
        self.apply_info(&mut cols);
        self.view.model_mut().cols = cols;
        self.view.refresh();
    }

    fn apply_info(&self, cols: &mut [Col]) {
        let info = self.ctx.borrow().info.clone();
        let Some(list) = info.get("columns").and_then(Value::as_array) else { return };
        for col in cols.iter_mut() {
            if let Some(ci) = list.iter().find(|c| c.get("name").and_then(Value::as_str) == Some(col.origin.as_str())) {
                if let Some(n) = ci.get("nullable").and_then(Value::as_bool) {
                    col.nullable = Some(n);
                }
                if ci.get("generated").and_then(Value::as_str).map(|s| !s.is_empty()).unwrap_or(false) {
                    col.readonly = true;
                }
                if ci.get("kind").and_then(Value::as_str) == Some("enum") {
                    col.enum_values = ci.get("enum_values").and_then(Value::as_array).map(|a| a.iter().filter_map(|x| x.as_str().map(String::from)).collect()).unwrap_or_default();
                }
            }
        }
    }

    pub fn set_row_offset(&self, n: usize) {
        self.view.set_row_offset(n);
    }

    pub fn set_sort(&self, sort: Option<(String, bool)>) {
        self.view.set_sort(sort);
    }

    pub fn change_count(&self) -> usize {
        self.view.model().change_count()
    }

    pub fn revert_all(&self) {
        self.view.revert_all();
    }

    pub fn add_row(&self) {
        self.view.add_row(None);
    }

    pub fn delete_selected(&self) {
        self.view.delete_selected_rows();
    }

    pub fn focus(&self) {
        self.view.grab_focus();
    }

    pub fn scroll_to_row(&self, r: usize) {
        self.view.select_data(r, None);
    }

    pub fn total(&self) -> usize {
        self.view.model().total()
    }

    // ---------- 回调 ----------

    pub fn connect_changed(&self, f: impl Fn(usize) + 'static) {
        self.hooks.borrow_mut().changed = Some(Rc::new(f));
    }
    pub fn connect_sort(&self, f: impl Fn(String, Option<bool>) + 'static) {
        self.hooks.borrow_mut().sort = Some(Rc::new(f));
    }
    pub fn connect_filter(&self, f: impl Fn(String) + 'static) {
        self.hooks.borrow_mut().filter = Some(Rc::new(f));
    }
    pub fn connect_submit(&self, f: impl Fn() + 'static) {
        self.hooks.borrow_mut().submit = Some(Rc::new(f));
    }
    /// 外键跳转：打开另一张表（库、表、WHERE 条件）。
    pub fn connect_open_table(&self, f: impl Fn(String, String, String) + 'static) {
        self.hooks.borrow_mut().open_table = Some(Rc::new(f));
    }
    pub fn set_load_full(&self, f: LoadFull) {
        self.hooks.borrow_mut().load_full = Some(f);
    }

    fn on_event(self: &Rc<Self>, ev: GridEvent) {
        match ev {
            GridEvent::Changed => {
                let n = self.change_count();
                let cb = self.hooks.borrow().changed.clone();
                if let Some(f) = cb {
                    f(n);
                }
            }
            GridEvent::Selection => {
                let cb = self.hooks.borrow().selection.clone();
                if let Some(f) = cb {
                    f();
                }
            }
            GridEvent::Sort(c) => self.cycle_sort(c),
            GridEvent::Submit => {
                let cb = self.hooks.borrow().submit.clone();
                if let Some(f) = cb {
                    f();
                }
            }
            GridEvent::ContextMenu(x, y) => self.popup_cell_menu(x, y),
            GridEvent::HeaderMenu(c, x, y) => self.popup_header_menu(c, x, y),
            GridEvent::OpenValue(r, c) => self.open_value(r, c),
            GridEvent::Copy => self.copy("tsv"),
            GridEvent::Paste => self.paste(),
        }
    }

    fn cycle_sort(&self, c: usize) {
        let Some(name) = self.view.model().cols.get(c).map(|x| x.origin.clone()) else { return };
        let cb = self.hooks.borrow().sort.clone();
        let Some(f) = cb else { return };
        // 升序 → 降序 → 不排序
        let cur = self.current_sort_of(&name);
        let next = match cur {
            None => Some(false),
            Some(false) => Some(true),
            Some(true) => None,
        };
        f(name, next);
    }

    fn current_sort_of(&self, name: &str) -> Option<bool> {
        self.view.imp_sort().and_then(|(n, d)| if n == name { Some(d) } else { None })
    }

    // ---------- 复制粘贴 ----------

    /// 复制选区为某种格式（tsv / csv / json / insert / update / markdown / where），由核心生成文本。
    pub fn copy(self: &Rc<Self>, format: &str) {
        let (rows, cols) = self.view.selected_matrix();
        if rows.is_empty() || cols.is_empty() {
            return;
        }
        // 文档类结果的 JSON：按字段还原成文档（$json 展开、$ext 写成 Extended JSON、没有的字段省略）
        if format == "json" && self.doc_mode() {
            let text = {
                let m = self.view.model();
                let names: Vec<String> = cols.iter().map(|c| m.cols[*c].origin.clone()).collect();
                let data: Vec<Vec<Value>> = rows.iter().map(|r| cols.iter().map(|c| m.value(*r, *c).cloned().unwrap_or(Value::Null)).collect()).collect();
                cells::docs_json(&names, &data)
            };
            util::copy_text(&text);
            util::toast_info(&trf!("grid.copied", n = rows.len()));
            return;
        }
        let params = {
            let m = self.view.model();
            let columns: Vec<Value> = cols.iter().map(|c| serde_json::to_value(&m.cols[*c].raw).unwrap_or(Value::Null)).collect();
            let data: Vec<Value> = rows.iter().map(|r| Value::Array(cols.iter().map(|c| m.value(*r, *c).cloned().unwrap_or(Value::Null)).collect())).collect();
            let c = self.ctx.borrow();
            let mut p = json!({"format": format, "columns": columns, "rows": data, "table": c.table, "db": c.db, "dialect": c.dialect});
            if !c.language.is_empty() {
                p["language"] = json!(c.language);
            }
            // 复制为 UPDATE：键列名与每行的原始键值（与 rows 一一对应）
            if !m.key_cols.is_empty() {
                let key_rows: Vec<Value> = rows.iter().map(|r| Value::Array(m.key_values(*r))).collect();
                p["key"] = json!(m.key_cols);
                p["key_rows"] = Value::Array(key_rows);
                // 键列的描述（至少带 kind）：数值键在条件里不加引号
                let key_columns: Vec<Value> = m
                    .key_cols
                    .iter()
                    .map(|k| m.cols.iter().find(|c| c.origin == *k).map(|c| serde_json::to_value(&c.raw).unwrap_or(Value::Null)).unwrap_or_else(|| json!({"name": k})))
                    .collect();
                p["key_columns"] = Value::Array(key_columns);
            }
            p
        };
        let n = rows.len();
        glib::spawn_future_local(async move {
            match call("grid.copy", params).await {
                Ok(r) => {
                    let text = r.get("text").and_then(Value::as_str).unwrap_or("");
                    util::copy_text(text);
                    util::toast_info(&trf!("grid.copied", n = n));
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 粘贴：读剪贴板文本 → 核心识别 TSV/CSV → 从选区左上角铺开，超出时追加新行。
    pub fn paste(self: &Rc<Self>) {
        if !self.view.model().editable {
            return;
        }
        let clip = self.view.clipboard();
        let me = self.clone();
        glib::spawn_future_local(async move {
            let text = match clip.read_text_future().await {
                Ok(Some(t)) => t.to_string(),
                _ => return,
            };
            if text.is_empty() {
                return;
            }
            match call("grid.parse_paste", json!({"text": text})).await {
                Ok(r) => {
                    let rows: Vec<Vec<String>> = r
                        .get("rows")
                        .and_then(Value::as_array)
                        .map(|a| {
                            a.iter()
                                .map(|row| row.as_array().map(|x| x.iter().map(crate::core::model::value_text).collect()).unwrap_or_default())
                                .collect()
                        })
                        .unwrap_or_default();
                    let n = me.view.paste_matrix(rows);
                    if n > 0 {
                        util::toast_info(&trf!("grid.pasted", n = n));
                    }
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    // ---------- 变更集 ----------

    /// 交给核心生成 spec §9.2 的提交请求体 `{db, table, key, dry_run, changes}`（`POST /data/apply` 原样用）。
    pub async fn build_changes(&self) -> Result<Value, RpcError> {
        let params = {
            let m = self.view.model();
            let c = self.ctx.borrow();
            json!({"db": c.db, "table": c.table, "key": m.key_cols, "columns": m.columns_json(), "edits": m.edits_payload()})
        };
        let r = call("grid.changeset", params).await?;
        if r.is_array() {
            let c = self.ctx.borrow();
            let key = self.view.model().key_cols.clone();
            return Ok(json!({"db": c.db, "table": c.table, "key": key, "dry_run": false, "changes": r}));
        }
        Ok(r)
    }

    /// 选区（智能体 workspace_read_view 用）：列名、行（文本）、区域。
    pub fn selection_info(&self) -> Value {
        let (rows, cols) = self.view.selected_matrix();
        let m = self.view.model();
        let names: Vec<String> = cols.iter().map(|c| m.cols[*c].name.clone()).collect();
        let vals: Vec<Vec<String>> = rows.iter().take(200).map(|r| cols.iter().map(|c| sample_text(m.value(*r, *c))).collect()).collect();
        let r0 = rows.first().copied().unwrap_or(0);
        json!({"columns": names, "rows": vals, "range": {"r0": r0, "r1": rows.last().copied().unwrap_or(0)}, "row_index": rows})
    }

    /// 前 n 行的样本（文本）。
    pub fn sample(&self, n: usize) -> (Vec<String>, Vec<Vec<String>>) {
        let m = self.view.model();
        let names = m.cols.iter().map(|c| c.name.clone()).collect();
        let rows = (0..m.total().min(n)).map(|r| (0..m.cols.len()).map(|c| sample_text(m.value(r, c))).collect()).collect();
        (names, rows)
    }

    // ---------- 菜单 ----------

    fn install_actions(self: &Rc<Self>) {
        let group = gio::SimpleActionGroup::new();
        let add = |name: &str, param: Option<&glib::VariantTy>, f: Box<dyn Fn(Rc<DataGrid>, Option<String>)>| {
            let a = gio::SimpleAction::new(name, param);
            let w = Rc::downgrade(self);
            a.connect_activate(move |_, p| {
                if let Some(g) = w.upgrade() {
                    f(g, p.and_then(|v| v.get::<String>()));
                }
            });
            group.add_action(&a);
        };
        let s = Some(glib::VariantTy::STRING);
        add("copy", None, Box::new(|g, _| g.copy("tsv")));
        add("copy-as", s, Box::new(|g, p| g.copy(&p.unwrap_or_default())));
        add("paste", None, Box::new(|g, _| g.paste()));
        add("filter", None, Box::new(|g, _| g.filter_by_cell()));
        add("view-value", None, Box::new(|g, _| {
            if let Some((r, c)) = g.view.focus_data() {
                g.open_value(r, c);
            }
        }));
        add("edit", None, Box::new(|g, _| {
            let (dr, dc) = g.view.focus_cell();
            g.view.start_edit(dr, dc, None);
        }));
        add("set-null", None, Box::new(|g, _| g.view.set_null_selected()));
        add("set-default", None, Box::new(|g, _| g.view.set_default_selected()));
        add("revert", None, Box::new(|g, _| g.view.revert_selected()));
        add("add-row", None, Box::new(|g, _| {
            g.view.add_row(None);
        }));
        add("clone-row", None, Box::new(|g, _| {
            let r = g.view.focus_data().map(|x| x.0);
            g.view.add_row(r);
        }));
        add("delete-rows", None, Box::new(|g, _| g.view.delete_selected_rows()));
        add("fk", s, Box::new(|g, p| g.fk_jump(p.unwrap_or_default())));
        add("sort", s, Box::new(|g, p| {
            let p = p.unwrap_or_default();
            let (dir, col) = p.split_once(':').unwrap_or(("", ""));
            let Ok(c) = col.parse::<usize>() else { return };
            let Some(name) = g.view.model().cols.get(c).map(|x| x.origin.clone()) else { return };
            let cb = g.hooks.borrow().sort.clone();
            if let Some(f) = cb {
                f(name, match dir {
                    "asc" => Some(false),
                    "desc" => Some(true),
                    _ => None,
                });
            }
        }));
        add("hide", s, Box::new(|g, p| {
            if let Ok(c) = p.unwrap_or_default().parse::<usize>() {
                g.view.set_hidden(c, true);
            }
        }));
        add("show-all", None, Box::new(|g, _| g.view.show_all_columns()));
        add("freeze", s, Box::new(|g, p| {
            if let Ok(c) = p.unwrap_or_default().parse::<usize>() {
                if let Some(dc) = g.view.display_index_of_col(c) {
                    g.view.set_frozen(dc + 1);
                }
            }
        }));
        add("unfreeze", None, Box::new(|g, _| g.view.set_frozen(0)));
        add("autofit", s, Box::new(|g, p| {
            if let Ok(c) = p.unwrap_or_default().parse::<usize>() {
                if let Some(dc) = g.view.display_index_of_col(c) {
                    g.view.autofit(dc);
                }
            }
        }));
        add("copy-name", s, Box::new(|g, p| {
            if let Ok(c) = p.unwrap_or_default().parse::<usize>() {
                if let Some(n) = g.view.model().cols.get(c).map(|x| x.name.clone()) {
                    util::copy_text(&n);
                    util::toast_info(&tr("common.copied"));
                }
            }
        }));
        add("transpose", None, Box::new(|g, _| {
            let t = !g.view.transposed();
            g.view.set_transposed(t);
        }));
        self.view.insert_action_group("grid", Some(&group));
    }

    fn popup(&self, menu: &gio::Menu, x: f64, y: f64) {
        let pop = gtk::PopoverMenu::from_model(Some(menu));
        pop.set_parent(&self.view);
        pop.set_has_arrow(false);
        pop.set_halign(gtk::Align::Start);
        pop.set_pointing_to(Some(&gtk::gdk::Rectangle::new(x as i32, y as i32, 1, 1)));
        pop.connect_closed(|p| {
            let p = p.clone();
            glib::idle_add_local_once(move || p.unparent());
        });
        pop.popup();
    }

    fn popup_cell_menu(self: &Rc<Self>, x: f64, y: f64) {
        let m = self.view.model();
        let editable = m.editable;
        let has_rows = m.total() > 0;
        let doc = m.doc_mode();
        let model = m.model.clone();
        let n0 = m.n0();
        let focus = self.view.focus_data();
        let col_editable = focus.map(|(r, c)| m.cell_editable(r, c)).unwrap_or(false);
        let edited = focus.map(|(r, c)| m.is_edited(r, c)).unwrap_or(false);
        let deleted_row = focus.map(|(r, _)| m.deleted.contains(&r)).unwrap_or(false);
        drop(m);
        let menu = gio::Menu::new();
        let sec1 = gio::Menu::new();
        sec1.append_item(&item_accel(&tr("grid.copy"), "grid.copy", "<Control>c"));
        let copy_as = gio::Menu::new();
        // 文档类结果没有 SQL 的 INSERT / UPDATE / WHERE
        let formats: Vec<(&str, String)> = if doc {
            vec![("csv", "CSV".to_string()), ("json", "JSON".to_string()), ("markdown", "Markdown".to_string())]
        } else {
            vec![("csv", "CSV".to_string()), ("json", "JSON".to_string()), ("insert", "INSERT".to_string()), ("update", "UPDATE".to_string()), ("markdown", "Markdown".to_string()), ("where", tr("grid.copyWhere"))]
        };
        for (fmt, label) in formats {
            let it = gio::MenuItem::new(Some(&label), None);
            it.set_action_and_target_value(Some("grid.copy-as"), Some(&fmt.to_variant()));
            copy_as.append_item(&it);
        }
        sec1.append_submenu(Some(&tr("grid.copyAs")), &copy_as);
        menu.append_section(None, &sec1);
        if has_rows && focus.is_some() {
            let sec2 = gio::Menu::new();
            // 键值库（Redis 键视图）没有筛选条件
            if self.hooks.borrow().filter.is_some() && model != "keyvalue" {
                sec2.append(Some(&tr("grid.filterBy")), Some("grid.filter"));
            }
            sec2.append(Some(&tr("grid.viewValue")), Some("grid.view-value"));
            // 驱动的行菜单、整篇文档（只对原有的行）
            let extra = match (self.hooks.borrow().extra_menu.clone(), focus) {
                (Some(f), Some((r, _))) if r < n0 => f(r),
                _ => Vec::new(),
            };
            if !extra.is_empty() {
                let group = gio::SimpleActionGroup::new();
                for (i, it) in extra.iter().enumerate() {
                    let name = format!("x{i}");
                    let a = gio::SimpleAction::new(&name, None);
                    a.set_enabled(it.sensitive);
                    let run = it.run.clone();
                    a.connect_activate(move |_, _| run());
                    group.add_action(&a);
                    sec2.append(Some(&it.label), Some(&format!("gridx.{name}")));
                }
                self.view.insert_action_group("gridx", Some(&group));
            }
            menu.append_section(None, &sec2);
        }
        if editable {
            let sec3 = gio::Menu::new();
            if col_editable {
                sec3.append_item(&item_accel(&tr("grid.edit"), "grid.edit", "F2"));
            }
            sec3.append_item(&item_accel(&tr("grid.paste"), "grid.paste", "<Control>v"));
            sec3.append_item(&item_accel(&tr("grid.setNull"), "grid.set-null", "Delete"));
            // 关系库：置为默认值；文档：删除字段（键值库的行不是文档，没有这一项）
            if !doc {
                sec3.append(Some(&tr("grid.setDefault")), Some("grid.set-default"));
            } else if model != "keyvalue" {
                sec3.append(Some(&tr("grid.deleteField")), Some("grid.set-default"));
            }
            if edited {
                sec3.append(Some(&tr("grid.revertCell")), Some("grid.revert"));
            }
            menu.append_section(None, &sec3);
            let sec4 = gio::Menu::new();
            sec4.append(Some(&tr("grid.addRow")), Some("grid.add-row"));
            if focus.is_some() {
                sec4.append(Some(&tr("grid.cloneRow")), Some("grid.clone-row"));
                sec4.append(Some(&if deleted_row { tr("grid.undelete") } else { tr("grid.deleteRows") }), Some("grid.delete-rows"));
            }
            menu.append_section(None, &sec4);
        }
        // 外键：跳到引用的行、查看引用此行的行
        if let Some((_, c)) = focus {
            let sec5 = self.fk_menu(c);
            if sec5.n_items() > 0 {
                menu.append_section(None, &sec5);
            }
        }
        let sec6 = gio::Menu::new();
        sec6.append(Some(&tr("client.grid.transpose")), Some("grid.transpose"));
        menu.append_section(None, &sec6);
        self.popup(&menu, x, y);
    }

    fn popup_header_menu(self: &Rc<Self>, c: usize, x: f64, y: f64) {
        let menu = gio::Menu::new();
        if c != usize::MAX {
            self.menu_col.set(c);
            if self.hooks.borrow().sort.is_some() {
                let s = gio::Menu::new();
                for (dir, key) in [("asc", "client.grid.sort_asc"), ("desc", "client.grid.sort_desc"), ("none", "client.grid.sort_none")] {
                    let it = gio::MenuItem::new(Some(&tr(key)), None);
                    it.set_action_and_target_value(Some("grid.sort"), Some(&format!("{dir}:{c}").to_variant()));
                    s.append_item(&it);
                }
                menu.append_section(None, &s);
            }
            let s2 = gio::Menu::new();
            let it = gio::MenuItem::new(Some(&tr("client.grid.hide_column")), None);
            it.set_action_and_target_value(Some("grid.hide"), Some(&c.to_string().to_variant()));
            s2.append_item(&it);
            let it = gio::MenuItem::new(Some(&tr("client.grid.freeze_here")), None);
            it.set_action_and_target_value(Some("grid.freeze"), Some(&c.to_string().to_variant()));
            s2.append_item(&it);
            if self.view.frozen() > 0 {
                s2.append(Some(&tr("client.grid.unfreeze")), Some("grid.unfreeze"));
            }
            let it = gio::MenuItem::new(Some(&tr("client.grid.auto_fit")), None);
            it.set_action_and_target_value(Some("grid.autofit"), Some(&c.to_string().to_variant()));
            s2.append_item(&it);
            let it = gio::MenuItem::new(Some(&tr("client.grid.copy_column_name")), None);
            it.set_action_and_target_value(Some("grid.copy-name"), Some(&c.to_string().to_variant()));
            s2.append_item(&it);
            menu.append_section(None, &s2);
        }
        let s3 = gio::Menu::new();
        let any_hidden = (0..self.view.column_count()).any(|i| self.view.is_hidden(i));
        if any_hidden {
            s3.append(Some(&tr("client.grid.show_all_columns")), Some("grid.show-all"));
        }
        s3.append(Some(&tr("client.grid.transpose")), Some("grid.transpose"));
        menu.append_section(None, &s3);
        self.popup(&menu, x, y);
    }

    /// 外键菜单：本列是外键 → 「跳到引用的行」；本表被引用 → 「查看引用此行的行」（按引用的表分别列出）。
    fn fk_menu(&self, c: usize) -> gio::Menu {
        let menu = gio::Menu::new();
        if self.hooks.borrow().open_table.is_none() {
            return menu;
        }
        let info = self.ctx.borrow().info.clone();
        let Some(col) = self.view.model().cols.get(c).map(|x| x.origin.clone()) else { return menu };
        for (i, fk) in info.get("foreign_keys").and_then(Value::as_array).into_iter().flatten().enumerate() {
            let cols: Vec<&str> = fk.get("columns").and_then(Value::as_array).map(|a| a.iter().filter_map(Value::as_str).collect()).unwrap_or_default();
            if cols.contains(&col.as_str()) {
                let t = fk.get("ref_table").and_then(Value::as_str).unwrap_or("");
                let it = gio::MenuItem::new(Some(&trf!("client.table.goto_ref", table = t)), None);
                it.set_action_and_target_value(Some("grid.fk"), Some(&format!("out:{i}").to_variant()));
                menu.append_item(&it);
            }
        }
        let refs = info.get("referenced_by").and_then(Value::as_array).cloned().unwrap_or_default();
        if !refs.is_empty() {
            let sub = gio::Menu::new();
            for (i, fk) in refs.iter().enumerate() {
                let t = fk.get("table").and_then(Value::as_str).unwrap_or("");
                let cols: Vec<&str> = fk.get("columns").and_then(Value::as_array).map(|a| a.iter().filter_map(Value::as_str).collect()).unwrap_or_default();
                let it = gio::MenuItem::new(Some(&format!("{t} ({})", cols.join(", "))), None);
                it.set_action_and_target_value(Some("grid.fk"), Some(&format!("in:{i}").to_variant()));
                sub.append_item(&it);
            }
            menu.append_submenu(Some(&tr("client.table.referencing")), &sub);
        }
        menu
    }

    /// 外键跳转：按外键的列对应关系拼 WHERE（值由核心按方言转成 SQL 字面量）。
    fn fk_jump(self: &Rc<Self>, spec: String) {
        let (dir, idx) = spec.split_once(':').unwrap_or(("", ""));
        let Ok(i) = idx.parse::<usize>() else { return };
        let info = self.ctx.borrow().info.clone();
        let Some((r, _)) = self.view.focus_data() else { return };
        let (fk, outgoing) = match dir {
            "out" => (info.get("foreign_keys").and_then(|a| a.get(i)).cloned(), true),
            _ => (info.get("referenced_by").and_then(|a| a.get(i)).cloned(), false),
        };
        let Some(fk) = fk else { return };
        let strs = |k: &str| -> Vec<String> { fk.get(k).and_then(Value::as_array).map(|a| a.iter().filter_map(|x| x.as_str().map(String::from)).collect()).unwrap_or_default() };
        // out：本表 columns → 对方 ref_columns；in：对方 columns → 本表 ref_columns
        let (mine, theirs, table, db) = if outgoing {
            (strs("columns"), strs("ref_columns"), fk.get("ref_table").and_then(Value::as_str).unwrap_or("").to_string(), fk.get("ref_database").and_then(Value::as_str).unwrap_or("").to_string())
        } else {
            (strs("ref_columns"), strs("columns"), fk.get("table").and_then(Value::as_str).unwrap_or("").to_string(), self.ctx.borrow().db.clone())
        };
        let (cols, vals) = {
            let m = self.view.model();
            let mut cols = Vec::new();
            let mut vals = Vec::new();
            for (a, b) in mine.iter().zip(theirs.iter()) {
                let Some(ci) = m.cols.iter().position(|c| c.origin == *a) else { continue };
                let mut rc = m.cols[ci].raw.clone();
                rc.name = b.clone();
                rc.origin = b.clone();
                cols.push(serde_json::to_value(&rc).unwrap_or(Value::Null));
                vals.push(m.value(r, ci).cloned().unwrap_or(Value::Null));
            }
            (cols, vals)
        };
        if cols.is_empty() {
            return;
        }
        let (dialect, language) = {
            let c = self.ctx.borrow();
            (c.dialect.clone(), c.language.clone())
        };
        let db = if db.is_empty() { self.ctx.borrow().db.clone() } else { db };
        let cb = self.hooks.borrow().open_table.clone();
        glib::spawn_future_local(async move {
            match call("grid.copy", json!({"format": "where", "columns": cols, "rows": [vals], "dialect": dialect, "language": language, "table": table})).await {
                Ok(r) => {
                    let w = r.get("text").and_then(Value::as_str).unwrap_or("").to_string();
                    if let Some(f) = cb {
                        f(db, table, w);
                    }
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 按当前单元格的值筛选（WHERE 片段由核心生成）。
    fn filter_by_cell(self: &Rc<Self>) {
        let Some((r, c)) = self.view.focus_data() else { return };
        let (col, v, name, model) = {
            let m = self.view.model();
            (serde_json::to_value(&m.cols[c].raw).unwrap_or(Value::Null), m.value(r, c).cloned().unwrap_or(Value::Null), m.cols[c].origin.clone(), m.model.clone())
        };
        // 非关系库的条件按数据模型的写法（文档：过滤器 JSON；搜索：query string）
        let local = match model.as_str() {
            "document" => Some(cells::doc_filter_for(&name, &v)),
            "search" => Some(cells::search_filter_for(&name, &v)),
            "keyvalue" => return,
            _ => None,
        };
        if let Some(cond) = local {
            let cb = self.hooks.borrow().filter.clone();
            if let Some(f) = cb {
                f(cond);
            }
            return;
        }
        let (dialect, language) = {
            let c = self.ctx.borrow();
            (c.dialect.clone(), c.language.clone())
        };
        let cb = self.hooks.borrow().filter.clone();
        glib::spawn_future_local(async move {
            match call("grid.copy", json!({"format": "where", "columns": [col], "rows": [[v]], "dialect": dialect, "language": language})).await {
                Ok(r) => {
                    if let Some(f) = cb {
                        f(r.get("text").and_then(Value::as_str).unwrap_or("").to_string());
                    }
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 值面板：查看 / 编辑单个单元格的完整值。
    pub fn open_value(self: &Rc<Self>, r: usize, c: usize) {
        let (col, v, editable, doc) = {
            let m = self.view.model();
            let Some(col) = m.cols.get(c).cloned() else { return };
            let deleted = m.deleted.contains(&r);
            (col, m.value(r, c).cloned().unwrap_or(Value::Null), m.cell_editable(r, c) && !deleted, m.doc_mode() && m.model != "keyvalue")
        };
        let loader: Option<Pin<Box<dyn Future<Output = Result<Value, RpcError>>>>> = if r < self.view.model().n0() {
            self.hooks.borrow().load_full.clone().map(|f| f(r, c))
        } else {
            None
        };
        let me = self.clone();
        let parent = util::root_window(&self.root);
        glib::spawn_future_local(async move {
            if let Some(newv) = crate::widgets::value_panel::open_ex(parent.as_ref(), &col, v, editable, loader, doc).await {
                me.view.set_value(r, c, newv);
            }
        });
    }
}

/// 智能体样本用的单元格文本（NULL 写作 NULL，二进制 0x…，超过 500 字截断）。
pub fn sample_text(v: Option<&Value>) -> String {
    let s = match v {
        None | Some(Value::Null) => "NULL".to_string(),
        Some(Value::String(s)) => s.clone(),
        Some(o) => {
            if let Some(b) = o.get("$bin").and_then(Value::as_str) {
                let bytes = glib::base64_decode(b);
                let mut h = String::from("0x");
                for x in bytes.iter().take(256) {
                    h.push_str(&format!("{x:02X}"));
                }
                h
            } else if let Some(t) = o.get("$trunc").and_then(Value::as_str) {
                t.to_string()
            } else if let Some(t) = o.get("$ext") {
                o.get("v").and_then(Value::as_str).map(String::from).unwrap_or_else(|| t.to_string())
            } else if let Some(j) = o.get("$json") {
                j.to_string()
            } else {
                o.to_string()
            }
        }
    };
    if s.chars().count() > 500 {
        let mut t: String = s.chars().take(500).collect();
        t.push('…');
        t
    } else {
        s
    }
}

fn item_accel(label: &str, action: &str, accel: &str) -> gio::MenuItem {
    let it = gio::MenuItem::new(Some(label), Some(action));
    it.set_attribute_value("accel", Some(&accel.to_variant()));
    it
}
