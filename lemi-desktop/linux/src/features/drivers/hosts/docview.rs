//! 文档类结果的「表格 / JSON / 树」切换（网页版 ConsoleView 的 docView，docs/drivers.md §4 model = document）：
//! 表格就是数据表格本身（可编辑、可排序）；JSON 是按字段还原成的文档数组（`$json` 展开、`$ext` 写成 Extended JSON、
//! 没有的字段省略），只读、带着色；树是同一份文档的可折叠树。默认视图取查询语言登记的 `doc_view`（mongo 为 json，其余 table），
//! 用户切换过的由调用方记住（控制台按标签保存）。表格页与控制台都用它。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::prelude::*;
use serde_json::Value;

use super::json::JsonTree;
use crate::core::tr;
use crate::features::drivers;
use crate::widgets::grid::{cells, DataGrid};
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

/// 查询语言的默认文档视图（table / json / tree）。
pub fn default_view(language: &str) -> String {
    drivers::language(language).map(|l| l.doc_view.to_string()).filter(|v| matches!(v.as_str(), "table" | "json" | "tree")).unwrap_or_else(|| "table".into())
}

/// 包着数据表格的结果视图：文档类结果时上方出现「表格 / JSON / 树」切换。
pub struct DocResultView {
    pub root: gtk::Box,
    pub grid: Rc<DataGrid>,
    bar: gtk::Box,
    seg: Rc<util::Segmented>,
    stack: gtk::Stack,
    json_text: RefCell<Option<Rc<SqlEditor>>>,
    tree: RefCell<Option<Rc<JsonTree>>>,
    /// JSON / 树里显示的是哪一版数据（数据变了才重建）
    shown: Cell<u64>,
    version: Cell<u64>,
    mode: RefCell<String>,
    doc: Cell<bool>,
    on_mode: RefCell<Option<Rc<dyn Fn(&str)>>>,
}

impl DocResultView {
    /// `mode`：初始视图（table / json / tree）。
    pub fn new(grid: Rc<DataGrid>, mode: &str) -> Rc<Self> {
        super::style::ensure();
        let mode = if matches!(mode, "table" | "json" | "tree") { mode } else { "table" };
        let root = util::vbox(0);
        root.set_vexpand(true);
        let bar = util::hbox(8);
        bar.add_css_class("lemi-docview-bar");
        let seg = util::Segmented::new(&[("table", &tr("console.viewTable")), ("json", "JSON"), ("tree", &tr("console.viewTree"))], mode);
        bar.append(&seg.widget);
        bar.set_visible(false);
        root.append(&bar);
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        stack.set_hexpand(true);
        stack.add_named(&grid.root, Some("table"));
        root.append(&stack);
        let v = Rc::new(DocResultView {
            root,
            grid,
            bar,
            seg: seg.clone(),
            stack,
            json_text: RefCell::new(None),
            tree: RefCell::new(None),
            shown: Cell::new(u64::MAX),
            version: Cell::new(0),
            mode: RefCell::new(mode.to_string()),
            doc: Cell::new(false),
            on_mode: RefCell::new(None),
        });
        let w = Rc::downgrade(&v);
        seg.connect_changed(move |m| {
            if let Some(v) = w.upgrade() {
                v.mode.replace(m.to_string());
                v.show();
                let cb = v.on_mode.borrow().clone();
                if let Some(f) = cb {
                    f(m);
                }
            }
        });
        v.show();
        v
    }

    /// 结果是不是文档（model = document）：不是时只显示表格、没有切换。
    pub fn set_document(&self, doc: bool) {
        self.doc.set(doc);
        self.bar.set_visible(doc);
        self.data_changed();
    }

    /// 表格的数据换了（重新加载、续取）：JSON / 树下次显示时重建。
    pub fn data_changed(&self) {
        self.version.set(self.version.get().wrapping_add(1));
        self.show();
    }

    pub fn mode(&self) -> String {
        self.mode.borrow().clone()
    }

    /// 当前实际显示的视图（不是文档结果时总是 table）。
    pub fn visible_mode(&self) -> String {
        if self.doc.get() {
            self.mode()
        } else {
            "table".into()
        }
    }

    pub fn set_mode(&self, m: &str) {
        let m = if matches!(m, "table" | "json" | "tree") { m } else { "table" };
        self.mode.replace(m.to_string());
        // 切换按钮跟着变（回调里会再调用 show）
        self.seg_set(m);
        self.show();
    }

    fn seg_set(&self, m: &str) {
        let mut child = self.seg.widget.first_child();
        let order = ["table", "json", "tree"];
        let mut i = 0;
        while let Some(c) = child {
            if let Some(b) = c.downcast_ref::<gtk::ToggleButton>() {
                if order.get(i) == Some(&m) && !b.is_active() {
                    b.set_active(true);
                }
            }
            i += 1;
            child = c.next_sibling();
        }
    }

    /// 树视图（显示过才有；自测用）。
    pub fn tree(&self) -> Option<Rc<JsonTree>> {
        self.tree.borrow().clone()
    }

    /// 用户切换了视图（调用方记住选择）。
    pub fn connect_mode_changed(&self, f: impl Fn(&str) + 'static) {
        self.on_mode.replace(Some(Rc::new(f)));
    }

    /// 结果按字段还原成的文档。
    pub fn docs(&self) -> Vec<Value> {
        let (cols, rows) = self.grid.data_snapshot();
        let names: Vec<String> = cols.iter().map(|c| c.name.clone()).collect();
        cells::rows_to_docs(&names, &rows)
    }

    /// 字段顺序（结果列）、文档、按字段顺序写的 JSON 文本。
    fn snapshot(&self) -> (Vec<String>, Value, String) {
        let (cols, rows) = self.grid.data_snapshot();
        let names: Vec<String> = cols.iter().map(|c| c.name.clone()).collect();
        let text = cells::docs_json(&names, &rows);
        (names.clone(), Value::Array(cells::rows_to_docs(&names, &rows)), text)
    }

    fn show(&self) {
        let mode = self.visible_mode();
        if mode != "table" {
            let stale = self.shown.get() != self.version.get();
            let need_json = mode == "json" && self.json_text.borrow().is_none();
            let need_tree = mode == "tree" && self.tree.borrow().is_none();
            if stale || need_json || need_tree {
                let (names, docs, text) = self.snapshot();
                if stale {
                    self.shown.set(self.version.get());
                    // 已经建过的另一种视图一起换掉
                    if let Some(ed) = self.json_text.borrow().as_ref() {
                        ed.set_text(&text);
                    }
                    if let Some(t) = self.tree.borrow().as_ref() {
                        t.set_root_order(names.clone());
                        t.set_value(docs.clone());
                    }
                }
                // 第一次显示时才建
                if mode == "json" && self.json_text.borrow().is_none() {
                    let ed = SqlEditor::new("json", false);
                    ed.set_text(&text);
                    self.stack.add_named(&ed.root, Some("json"));
                    self.json_text.replace(Some(ed));
                }
                if mode == "tree" && self.tree.borrow().is_none() {
                    let t = JsonTree::new(docs, 0);
                    t.set_root_order(names);
                    self.stack.add_named(&t.root, Some("tree"));
                    self.tree.replace(Some(t));
                }
            }
        }
        self.stack.set_visible_child_name(&mode);
    }
}
