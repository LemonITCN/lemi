//! 整篇文档编辑器的修改计算（同网页版 drivers/elasticsearch/docdiff.ts）：与原文按顶层字段比较，生成 /data/apply 的 update
//! （set + old，单元格编码）。字符串原样，null 为 null，其余（数字、布尔、对象、数组）为 {"$json": 值}；删掉的字段在 set 里为
//! {"$none": true}，新加的字段在 old 里为 {"$none": true}（服务端按 old 比较当前值，再带 if_seq_no / if_primary_term 写入）。
//! 另有「复制为新文档」的新增值（insert 的 values）与结果行文档 → _source 的还原。

use serde_json::{json, Map, Value};

/// 结果的元数据列；_source 顶层字段与它们重名时列名写成 _source.<名>（docs/drivers/elasticsearch.md §5.6）。
pub const META_COLS: [&str; 4] = ["_id", "_index", "_score", "_routing"];

/// 普通 JSON 值 → 单元格编码。
pub fn cell_of(v: &Value) -> Value {
    match v {
        Value::Null => Value::Null,
        Value::String(s) => Value::String(s.clone()),
        other => json!({ "$json": other }),
    }
}

/// 单元格编码 → 普通 JSON 值；字段不存在（$none）为 Ok(None)，被截断（$trunc）或二进制等不能还原时为 Err。
pub fn value_of_cell(c: &Value) -> Result<Option<Value>, ()> {
    match c {
        Value::Object(m) if m.contains_key("$json") => Ok(m.get("$json").cloned()),
        Value::Object(m) if m.get("$none").and_then(Value::as_bool) == Some(true) => Ok(None),
        Value::Object(m) if m.contains_key("$trunc") || m.contains_key("$bin") || m.contains_key("$ext") => Err(()),
        other => Ok(Some(other.clone())),
    }
}

/// _source 的顶层字段名 → 修改用的列名（与元数据列重名时加 _source. 前缀，服务端再去掉）。
fn col_of(field: &str) -> String {
    if META_COLS.contains(&field) {
        format!("_source.{field}")
    } else {
        field.to_string()
    }
}

/// 两个 JSON 值是否相同（对象不看键的顺序；数字按数值比较）。
pub fn same_json(a: &Value, b: &Value) -> bool {
    match (a, b) {
        (Value::Number(x), Value::Number(y)) => {
            // 两个整数按整数比（超过 2^53 的整数按浮点比会把不同的值当成相同）
            if let (Some(p), Some(q)) = (x.as_i64(), y.as_i64()) {
                return p == q;
            }
            if let (Some(p), Some(q)) = (x.as_u64(), y.as_u64()) {
                return p == q;
            }
            match (x.as_f64(), y.as_f64()) {
                (Some(p), Some(q)) => p == q,
                _ => x == y,
            }
        }
        (Value::Array(x), Value::Array(y)) => x.len() == y.len() && x.iter().zip(y).all(|(p, q)| same_json(p, q)),
        (Value::Object(x), Value::Object(y)) => x.len() == y.len() && x.iter().all(|(k, v)| y.get(k).map(|w| same_json(v, w)).unwrap_or(false)),
        _ => a == b,
    }
}

/// 原文与编辑后的文档的差异 (set, old)；没有变化返回 None。
pub fn doc_changes(orig: &Map<String, Value>, next: &Map<String, Value>) -> Option<(Value, Value)> {
    let mut set = Map::new();
    let mut old = Map::new();
    for (k, v) in next {
        if let Some(o) = orig.get(k) {
            if same_json(o, v) {
                continue;
            }
        }
        set.insert(col_of(k), cell_of(v));
        old.insert(col_of(k), orig.get(k).map(cell_of).unwrap_or_else(|| json!({"$none": true})));
    }
    for (k, o) in orig {
        if next.contains_key(k) {
            continue;
        }
        set.insert(col_of(k), json!({"$none": true}));
        old.insert(col_of(k), cell_of(o));
    }
    if set.is_empty() {
        None
    } else {
        Some((Value::Object(set), Value::Object(old)))
    }
}

/// 「复制为新文档」的 insert values：_source 的顶层字段（单元格编码）+ 目标索引、可选的新 _id 与路由。
pub fn insert_values(source: &Map<String, Value>, index: &str, id: &str, routing: &str) -> Value {
    let mut v = Map::new();
    for (k, x) in source {
        v.insert(col_of(k), cell_of(x));
    }
    v.insert("_index".into(), Value::String(index.to_string()));
    if !id.is_empty() {
        v.insert("_id".into(), Value::String(id.to_string()));
    }
    if !routing.is_empty() {
        v.insert("_routing".into(), Value::String(routing.to_string()));
    }
    Value::Object(v)
}

/// 结果行的整篇文档（_id、_index、_score、_routing 与 _source 顶层字段，单元格编码）还原成 _source；
/// 有字段被截断或不能还原时返回 None（改为按 _id 实时读）。
pub fn source_of(doc: &Value) -> Option<Map<String, Value>> {
    let m = doc.as_object()?;
    let mut out = Map::new();
    for (k, c) in m {
        if META_COLS.contains(&k.as_str()) {
            continue;
        }
        let name = match k.strip_prefix("_source.") {
            Some(rest) if META_COLS.contains(&rest) => rest.to_string(),
            _ => k.clone(),
        };
        match value_of_cell(c) {
            Ok(Some(v)) => {
                out.insert(name, v);
            }
            Ok(None) => {}
            Err(()) => return None,
        }
    }
    Some(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn changes() {
        let orig = json!({"title": "a", "price": 1.5, "tags": ["x"], "gone": true}).as_object().cloned().unwrap();
        let next = json!({"title": "a", "price": 2, "tags": ["x"], "isbn": null, "_score": 1}).as_object().cloned().unwrap();
        let (set, old) = doc_changes(&orig, &next).unwrap();
        assert_eq!(set, json!({"price": {"$json": 2}, "isbn": null, "gone": {"$none": true}, "_source._score": {"$json": 1}}));
        assert_eq!(old, json!({"price": {"$json": 1.5}, "isbn": {"$none": true}, "gone": {"$json": true}, "_source._score": {"$none": true}}));
        assert!(doc_changes(&orig, &orig).is_none());
        assert!(same_json(&json!(1), &json!(1.0)));
    }

    #[test]
    fn source() {
        let d = json!({"_id": "1", "_index": "b", "_score": {"$json": 1.0}, "title": "t", "n": {"$json": 3}, "_source._id": "x", "miss": {"$none": true}});
        assert_eq!(Value::Object(source_of(&d).unwrap()), json!({"title": "t", "n": 3, "_id": "x"}));
        assert!(source_of(&json!({"big": {"$trunc": true}})).is_none());
        let v = insert_values(&json!({"a": 1, "b": "s"}).as_object().cloned().unwrap(), "books", "", "r1");
        assert_eq!(v, json!({"a": {"$json": 1}, "b": "s", "_index": "books", "_routing": "r1"}));
    }
}
