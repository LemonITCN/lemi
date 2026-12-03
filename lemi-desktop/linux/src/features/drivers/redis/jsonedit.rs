//! JSON 树编辑的纯逻辑（ReJSON 键视图与字符串的树形查看用，同网页版 jsonedit.ts）：按路径读写、改字段名、删除、追加、
//! 换类型、展平成可见行。对象字段的顺序：改名、删除都重建对象而不是就地移除，保持原来的顺序。

use std::collections::HashSet;

use serde_json::{Map, Value};

use super::model::json_number;
use crate::features::monitor::format::js;

/// 路径的一段：对象的字段名或数组下标。
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Seg {
    Key(String),
    Idx(usize),
}

pub const KINDS: [&str; 6] = ["object", "array", "string", "number", "boolean", "null"];

pub fn kind_of(v: &Value) -> &'static str {
    match v {
        Value::Null => "null",
        Value::Array(_) => "array",
        Value::Object(_) => "object",
        Value::Number(_) => "number",
        Value::Bool(_) => "boolean",
        Value::String(_) => "string",
    }
}

pub fn get_at<'a>(doc: &'a Value, path: &[Seg]) -> Option<&'a Value> {
    let mut cur = doc;
    for p in path {
        cur = match (cur, p) {
            (Value::Object(m), Seg::Key(k)) => m.get(k)?,
            (Value::Array(a), Seg::Idx(i)) => a.get(*i)?,
            _ => return None,
        };
    }
    Some(cur)
}

fn get_mut_at<'a>(doc: &'a mut Value, path: &[Seg]) -> Option<&'a mut Value> {
    let mut cur = doc;
    for p in path {
        cur = match (cur, p) {
            (Value::Object(m), Seg::Key(k)) => m.get_mut(k)?,
            (Value::Array(a), Seg::Idx(i)) => a.get_mut(*i)?,
            _ => return None,
        };
    }
    Some(cur)
}

/// 在副本上按路径设置值，返回新文档（根路径直接替换；对象里已有的字段原位替换）。
pub fn set_at(doc: &Value, path: &[Seg], value: Value) -> Value {
    let Some((last, parent_path)) = path.split_last() else { return value };
    let mut out = doc.clone();
    if let Some(parent) = get_mut_at(&mut out, parent_path) {
        match (parent, last) {
            (Value::Object(m), Seg::Key(k)) => {
                if let Some(slot) = m.get_mut(k) {
                    *slot = value;
                } else {
                    m.insert(k.clone(), value);
                }
            }
            (Value::Array(a), Seg::Idx(i)) => {
                if let Some(slot) = a.get_mut(*i) {
                    *slot = value;
                }
            }
            _ => {}
        }
    }
    out
}

/// 删除对象的字段或数组的元素（根路径得到 null）。
pub fn remove_at(doc: &Value, path: &[Seg]) -> Value {
    let Some((last, parent_path)) = path.split_last() else { return Value::Null };
    let mut out = doc.clone();
    if let Some(parent) = get_mut_at(&mut out, parent_path) {
        match (parent, last) {
            (Value::Object(m), Seg::Key(k)) => {
                let next: Map<String, Value> = m.iter().filter(|(x, _)| *x != k).map(|(x, v)| (x.clone(), v.clone())).collect();
                *m = next;
            }
            (Value::Array(a), Seg::Idx(i)) => {
                if *i < a.len() {
                    a.remove(*i);
                }
            }
            _ => {}
        }
    }
    out
}

/// 改对象字段的名字（保持字段顺序）；新名字已存在时返回 None。
pub fn rename_at(doc: &Value, path: &[Seg], name: &str) -> Option<Value> {
    let (last, parent_path) = path.split_last()?;
    let Seg::Key(old) = last else { return None };
    let Some(Value::Object(parent)) = get_at(doc, parent_path) else { return None };
    if name == old {
        return Some(doc.clone());
    }
    if parent.contains_key(name) {
        return None;
    }
    let next: Map<String, Value> = parent.iter().map(|(k, v)| (if k == old { name.to_string() } else { k.clone() }, v.clone())).collect();
    Some(set_at(doc, parent_path, Value::Object(next)))
}

/// 往对象里加字段（名字自动避开已有的）或往数组末尾加元素，返回新文档与新节点的路径。
pub fn append_at(doc: &Value, path: &[Seg], base: &str) -> (Value, Vec<Seg>) {
    match get_at(doc, path) {
        Some(Value::Array(a)) => {
            let mut next = a.clone();
            next.push(Value::Null);
            let mut p = path.to_vec();
            p.push(Seg::Idx(next.len() - 1));
            (set_at(doc, path, Value::Array(next)), p)
        }
        Some(Value::Object(m)) => {
            let mut name = base.to_string();
            let mut i = 2;
            while m.contains_key(&name) {
                name = format!("{base}{i}");
                i += 1;
            }
            let mut next = m.clone();
            next.insert(name.clone(), Value::Null);
            let mut p = path.to_vec();
            p.push(Seg::Key(name));
            (set_at(doc, path, Value::Object(next)), p)
        }
        _ => (doc.clone(), path.to_vec()),
    }
}

/// 换类型时的默认值（能保留的尽量保留：数字 ↔ 字符串）。
pub fn convert(v: &Value, kind: &str) -> Value {
    match kind {
        "object" => {
            if v.is_object() {
                v.clone()
            } else {
                Value::Object(Map::new())
            }
        }
        "array" => {
            if v.is_array() {
                v.clone()
            } else {
                Value::Array(Vec::new())
            }
        }
        "string" => match v {
            Value::Null | Value::Object(_) | Value::Array(_) => Value::String(String::new()),
            other => Value::String(scalar_text(other)),
        },
        "number" => match v {
            Value::Number(_) => v.clone(),
            Value::Bool(b) => Value::from(if *b { 1 } else { 0 }),
            Value::String(s) => {
                let t = s.trim();
                if t.is_empty() {
                    Value::from(0)
                } else {
                    t.parse::<f64>().ok().filter(|f| f.is_finite()).map(json_number).unwrap_or(Value::from(0))
                }
            }
            _ => Value::from(0),
        },
        "boolean" => Value::Bool(matches!(v, Value::Bool(true)) || v.as_str() == Some("true")),
        _ => Value::Null,
    }
}

/// 路径的标识（JSON 数组文本），记展开状态用。
pub fn path_id(path: &[Seg]) -> String {
    let parts: Vec<Value> = path
        .iter()
        .map(|p| match p {
            Seg::Key(k) => Value::String(k.clone()),
            Seg::Idx(i) => Value::from(*i as u64),
        })
        .collect();
    Value::Array(parts).to_string()
}

/// 标量的编辑文本。
pub fn scalar_text(v: &Value) -> String {
    match v {
        Value::Null => "null".into(),
        Value::String(s) => s.clone(),
        Value::Bool(b) => b.to_string(),
        Value::Number(n) => match n.as_f64() {
            Some(f) if n.is_f64() => js(f),
            _ => n.to_string(),
        },
        other => other.to_string(),
    }
}

/// 编辑框文本 → 值（按原来的类型）；数字不合法时返回 None。
pub fn parse_scalar(kind: &str, text: &str) -> Option<Value> {
    match kind {
        "number" => {
            let t = text.trim();
            if t.is_empty() {
                return None;
            }
            if let Ok(i) = t.parse::<i64>() {
                return Some(Value::from(i));
            }
            t.parse::<f64>().ok().filter(|f| f.is_finite()).map(json_number)
        }
        "boolean" => Some(Value::Bool(text == "true")),
        "null" => Some(Value::Null),
        _ => Some(Value::String(text.to_string())),
    }
}

/// 可见的一行。
#[derive(Clone, Debug)]
pub struct JRow {
    pub id: String,
    pub path: Vec<Seg>,
    pub depth: usize,
    /// 字段名或数组下标；根为 None
    pub key: Option<Seg>,
    pub kind: &'static str,
    pub open: bool,
    /// 值的预览（对象 {n}、数组 [n]、字符串带引号）
    pub preview: String,
    /// 标量的编辑文本
    pub scalar: String,
}

fn clip(s: &str, n: usize) -> String {
    if s.chars().count() > n {
        s.chars().take(n).collect()
    } else {
        s.to_string()
    }
}

/// 按展开状态把文档展平成行（根是第一行）；toggled 里记的是与默认（depth < expand_depth 展开）相反的路径。
pub fn flatten(doc: &Value, toggled: &HashSet<String>, expand_depth: usize, max: usize) -> Vec<JRow> {
    fn walk(v: &Value, path: Vec<Seg>, depth: usize, key: Option<Seg>, toggled: &HashSet<String>, expand_depth: usize, max: usize, out: &mut Vec<JRow>) {
        if out.len() >= max {
            return;
        }
        let kind = kind_of(v);
        let id = path_id(&path);
        let container = matches!(kind, "object" | "array");
        let size = match v {
            Value::Array(a) => a.len(),
            Value::Object(m) => m.len(),
            _ => 0,
        };
        let def = depth < expand_depth;
        let open = container && if toggled.contains(&id) { !def } else { def };
        let preview = match kind {
            "array" => format!("[{size}]"),
            "object" => format!("{{{size}}}"),
            "string" => clip(&v.to_string(), 2000),
            _ => scalar_text(v),
        };
        let scalar = if container { String::new() } else { scalar_text(v) };
        out.push(JRow { id, path: path.clone(), depth, key, kind, open, preview, scalar });
        if !open {
            return;
        }
        match v {
            Value::Array(a) => {
                for (i, x) in a.iter().enumerate() {
                    let mut p = path.clone();
                    p.push(Seg::Idx(i));
                    walk(x, p, depth + 1, Some(Seg::Idx(i)), toggled, expand_depth, max, out);
                }
            }
            Value::Object(m) => {
                for (k, x) in m {
                    let mut p = path.clone();
                    p.push(Seg::Key(k.clone()));
                    walk(x, p, depth + 1, Some(Seg::Key(k.clone())), toggled, expand_depth, max, out);
                }
            }
            _ => {}
        }
    }
    let mut out = Vec::new();
    walk(doc, Vec::new(), 0, None, toggled, expand_depth, max, &mut out);
    out
}
