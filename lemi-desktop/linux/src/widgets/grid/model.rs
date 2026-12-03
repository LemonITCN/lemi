//! 表格的数据与改动（与网页版 modules/grid 的语义一致）：原始行、改过的单元格、新行、待删除行、撤销栈。
//! 提交格式不在这里拼：界面只记录改动（`edits_payload`），由核心 `grid.changeset` 生成 spec §9.2 的变更集。

use std::collections::{BTreeMap, BTreeSet, HashMap};

use serde_json::{json, Value};

use crate::core::model::ResultColumn;

#[derive(Clone, Debug, Default)]
pub struct Col {
    pub name: String,
    pub type_name: String,
    pub kind: String,
    /// 表里的列名（结果列可能有别名）
    pub origin: String,
    pub table: String,
    pub pk: bool,
    pub nullable: Option<bool>,
    pub readonly: bool,
    pub enum_values: Vec<String>,
    pub numeric: bool,
    pub raw: ResultColumn,
}

impl Col {
    pub fn from_result(c: &ResultColumn) -> Self {
        Col {
            name: c.name.clone(),
            type_name: c.type_name.clone(),
            kind: c.kind.clone(),
            origin: c.origin_name().to_string(),
            table: c.table.clone(),
            pk: c.pk,
            nullable: c.nullable,
            readonly: false,
            enum_values: Vec::new(),
            numeric: c.numeric(),
            raw: c.clone(),
        }
    }

    /// 结果列来自表（能编辑）：有 origin 或 table。
    pub fn has_source_table(&self) -> bool {
        !self.raw.origin.is_empty() || !self.table.is_empty()
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum RowState {
    Clean,
    Modified,
    Inserted,
    Deleted,
}

#[derive(Clone, Debug)]
struct Undo {
    r: usize,
    c: usize,
    /// 改之前的值；None = 原来没有改动（撤销即恢复原值）
    prev: Option<Value>,
    added_row: bool,
}

#[derive(Default)]
pub struct GridModel {
    pub cols: Vec<Col>,
    pub rows: Vec<Vec<Value>>,
    pub edits: HashMap<usize, BTreeMap<usize, Value>>,
    pub added: Vec<Vec<Value>>,
    pub deleted: BTreeSet<usize>,
    undo: Vec<Undo>,
    pub editable: bool,
    pub key_cols: Vec<String>,
    /// 数据模型（docs/drivers.md §2）：relational（空）/ document / keyvalue / search。非关系库的结果按文档处理：
    /// 字段可以缺失（`$none`）、键（_id）不能改、新行没填的字段不写
    pub model: String,
}

pub fn is_default(v: &Value) -> bool {
    v.get("$default").is_some()
}

impl GridModel {
    pub fn new(cols: Vec<Col>, rows: Vec<Vec<Value>>, editable: bool, key_cols: Vec<String>) -> Self {
        GridModel { cols, rows, editable, key_cols, ..Default::default() }
    }

    pub fn n0(&self) -> usize {
        self.rows.len()
    }

    pub fn total(&self) -> usize {
        self.rows.len() + self.added.len()
    }

    pub fn value(&self, r: usize, c: usize) -> Option<&Value> {
        if r < self.n0() {
            if let Some(v) = self.edits.get(&r).and_then(|m| m.get(&c)) {
                return Some(v);
            }
            self.rows.get(r).and_then(|row| row.get(c))
        } else {
            self.added.get(r - self.n0()).and_then(|row| row.get(c))
        }
    }

    pub fn original(&self, r: usize, c: usize) -> Option<&Value> {
        self.rows.get(r).and_then(|row| row.get(c))
    }

    pub fn is_edited(&self, r: usize, c: usize) -> bool {
        r < self.n0() && self.edits.get(&r).map(|m| m.contains_key(&c)).unwrap_or(false)
    }

    pub fn row_state(&self, r: usize) -> RowState {
        if r >= self.n0() {
            RowState::Inserted
        } else if self.deleted.contains(&r) {
            RowState::Deleted
        } else if self.edits.get(&r).map(|m| !m.is_empty()).unwrap_or(false) {
            RowState::Modified
        } else {
            RowState::Clean
        }
    }

    pub fn change_count(&self) -> usize {
        let mut n = self.added.len() + self.deleted.len();
        for (r, m) in &self.edits {
            if !m.is_empty() && !self.deleted.contains(r) {
                n += 1;
            }
        }
        n
    }

    /// 文档类结果（非关系库）。
    pub fn doc_mode(&self) -> bool {
        !self.model.is_empty() && self.model != "relational"
    }

    /// 新行里没填的单元格：关系库写默认值，文档没有这个字段。
    pub fn blank(&self) -> Value {
        if self.doc_mode() {
            json!({"$none": true})
        } else {
            json!({"$default": true})
        }
    }

    pub fn col_editable(&self, c: usize) -> bool {
        let Some(col) = self.cols.get(c) else { return false };
        if self.doc_mode() {
            // 文档结果的列没有来源表信息，按列名提交
            return self.editable && !col.readonly;
        }
        self.editable && col.has_source_table() && !col.readonly
    }

    /// 单元格能否编辑：文档的键（_id）不能改，只有新行可以指定。
    pub fn cell_editable(&self, r: usize, c: usize) -> bool {
        if !self.col_editable(c) {
            return false;
        }
        if self.doc_mode() && r < self.n0() {
            if let Some(col) = self.cols.get(c) {
                if self.key_cols.contains(&col.origin) {
                    return false;
                }
            }
        }
        true
    }

    /// 改一个单元格；返回是否真的改了。
    pub fn set_value(&mut self, r: usize, c: usize, v: Value, record: bool) -> bool {
        if !self.cell_editable(r, c) || self.deleted.contains(&r) {
            return false;
        }
        if r < self.n0() {
            let orig = self.rows[r].get(c).cloned().unwrap_or(Value::Null);
            let m = self.edits.entry(r).or_default();
            if record {
                self.undo.push(Undo { r, c, prev: m.get(&c).cloned(), added_row: false });
            }
            if orig == v {
                m.remove(&c);
            } else {
                m.insert(c, v);
            }
            if m.is_empty() {
                self.edits.remove(&r);
            }
            true
        } else {
            let i = r - self.n0();
            let Some(row) = self.added.get_mut(i) else { return false };
            if c >= row.len() {
                return false;
            }
            if record {
                self.undo.push(Undo { r, c, prev: Some(row[c].clone()), added_row: true });
            }
            row[c] = v;
            true
        }
    }

    /// 撤销上一次单元格修改；返回被撤销的位置。
    pub fn undo(&mut self) -> Option<(usize, usize)> {
        let u = self.undo.pop()?;
        if u.added_row {
            let n0 = self.n0();
            if let Some(row) = self.added.get_mut(u.r.wrapping_sub(n0)) {
                if u.c < row.len() {
                    let blank = if !self.model.is_empty() && self.model != "relational" { json!({"$none": true}) } else { json!({"$default": true}) };
                    row[u.c] = u.prev.unwrap_or(blank);
                }
            }
        } else {
            let v = match u.prev {
                Some(v) => v,
                None => self.rows.get(u.r).and_then(|row| row.get(u.c)).cloned().unwrap_or(Value::Null),
            };
            self.set_value(u.r, u.c, v, false);
        }
        Some((u.r, u.c))
    }

    /// 新增一行（可从某行复制，键列除外）；返回新行号。
    pub fn add_row(&mut self, copy_from: Option<usize>) -> Option<usize> {
        if !self.editable {
            return None;
        }
        let row: Vec<Value> = (0..self.cols.len())
            .map(|c| {
                let col = &self.cols[c];
                match copy_from {
                    Some(src) if !self.key_cols.contains(&col.origin) => self.value(src, c).cloned().unwrap_or(Value::Null),
                    _ => self.blank(),
                }
            })
            .collect();
        self.added.push(row);
        Some(self.total() - 1)
    }

    /// 切换删除标记；新行直接移除。
    pub fn delete_rows(&mut self, rows: &[usize]) {
        if !self.editable {
            return;
        }
        let n0 = self.n0();
        let mut remove_added: Vec<usize> = Vec::new();
        for &r in rows {
            if r >= n0 {
                remove_added.push(r - n0);
            } else if !self.deleted.remove(&r) {
                self.deleted.insert(r);
            }
        }
        if !remove_added.is_empty() {
            remove_added.sort_unstable();
            remove_added.dedup();
            for i in remove_added.into_iter().rev() {
                if i < self.added.len() {
                    self.added.remove(i);
                }
            }
            // 新行的撤销记录作废
            self.undo.retain(|u| !u.added_row);
        }
    }

    pub fn revert_all(&mut self) {
        self.edits.clear();
        self.added.clear();
        self.deleted.clear();
        self.undo.clear();
    }

    pub fn revert_cell(&mut self, r: usize, c: usize) {
        if r < self.n0() {
            let v = self.rows[r].get(c).cloned().unwrap_or(Value::Null);
            self.set_value(r, c, v, true);
        }
    }

    /// 交给核心 `grid.changeset` 的改动描述：
    /// `[{op:"update", row:[原始整行], set:{"<列号>": 新值}}, {op:"insert", values:[整行]}, {op:"delete", row:[原始整行]}]`。
    pub fn edits_payload(&self) -> Value {
        let mut out = Vec::new();
        let mut rows: Vec<&usize> = self.edits.keys().collect();
        rows.sort();
        for r in rows {
            if self.deleted.contains(r) {
                continue;
            }
            let m = &self.edits[r];
            if m.is_empty() {
                continue;
            }
            let set: serde_json::Map<String, Value> = m.iter().map(|(c, v)| (c.to_string(), v.clone())).collect();
            out.push(json!({"op": "update", "row": self.rows[*r], "set": set}));
        }
        for row in &self.added {
            // 文档：新行里没有的字段（$none）不写，交给核心时按「不写该列」的 $default 传
            let values: Vec<Value> = row.iter().map(|v| if crate::widgets::grid::cells::is_none_cell(v) { json!({"$default": true}) } else { v.clone() }).collect();
            out.push(json!({"op": "insert", "values": values}));
        }
        for r in &self.deleted {
            out.push(json!({"op": "delete", "row": self.rows[*r]}));
        }
        Value::Array(out)
    }

    /// 结果列的原始描述（交给核心）。
    pub fn columns_json(&self) -> Value {
        Value::Array(self.cols.iter().map(|c| serde_json::to_value(&c.raw).unwrap_or(Value::Null)).collect())
    }

    /// 键列在结果里的列号。
    pub fn key_index(&self) -> Vec<Option<usize>> {
        self.key_cols.iter().map(|k| self.cols.iter().position(|c| c.origin == *k)).collect()
    }

    /// 某行的键值（取原始值；新行取当前值）。
    pub fn key_values(&self, r: usize) -> Vec<Value> {
        self.key_index()
            .into_iter()
            .map(|i| match i {
                Some(c) => {
                    if r < self.n0() {
                        self.rows[r].get(c).cloned().unwrap_or(Value::Null)
                    } else {
                        self.value(r, c).cloned().unwrap_or(Value::Null)
                    }
                }
                None => Value::Null,
            })
            .collect()
    }
}

/// 网页版 displayText 的同义实现（只处理普通字符串与 NULL；扩展编码交给核心 `grid.cell_text`）。
pub fn plain_display(s: &str) -> String {
    let mut out = String::with_capacity(s.len().min(320));
    for (n, ch) in s.chars().enumerate() {
        if n >= 300 {
            out.push('…');
            break;
        }
        match ch {
            '\r' => {}
            '\n' => out.push_str(" ↵ "),
            '\t' => out.push(' '),
            c => out.push(c),
        }
    }
    out
}
