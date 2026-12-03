//! 结构页与对话框用的纯函数（同网页版 drivers/elasticsearch/forms.ts）：索引名校验、JSON 对象解析、设置展开与可改判断、
//! 追加字段的映射、映射树、模板引用；另有几个显示用的格式化。

use std::collections::BTreeMap;

use serde_json::{json, Map, Value};

/// 追加字段时可选的类型（也可以手填别的）。
pub const FIELD_TYPES: &[&str] = &[
    "keyword", "text", "match_only_text", "long", "integer", "short", "byte", "double", "float", "half_float", "scaled_float", "unsigned_long", "boolean",
    "date", "date_nanos", "ip", "geo_point", "geo_shape", "object", "nested", "flattened", "binary", "wildcard", "version", "constant_keyword",
    "search_as_you_type", "dense_vector", "alias",
];

/// 索引名（ES 规则的常见部分）：小写；不含 \ / * ? " < > | 空白 , # :；不以 - _ + 开头；不是 . 或 ..；不超过 255 字节。
pub fn index_name_ok(n: &str) -> bool {
    if n.is_empty() || n == "." || n == ".." || n.starts_with(['-', '_', '+']) {
        return false;
    }
    if n != n.to_lowercase() || n.chars().any(|c| "\\/*?\"<>|,#:".contains(c) || c.is_whitespace()) {
        return false;
    }
    n.len() <= 255
}

/// 逗号或空白分隔的名称。
pub fn split_names(s: &str) -> Vec<String> {
    s.split(|c: char| c == ',' || c.is_whitespace()).map(str::trim).filter(|x| !x.is_empty()).map(String::from).collect()
}

/// 解析 JSON 对象：空文本且 `allow_empty` 时为 Ok(None)；不是对象或不合法时为 Err。
pub fn parse_object(text: &str, allow_empty: bool) -> Result<Option<Map<String, Value>>, ()> {
    let s = text.trim();
    if s.is_empty() {
        return if allow_empty { Ok(None) } else { Err(()) };
    }
    match serde_json::from_str::<Value>(s) {
        Ok(Value::Object(m)) => Ok(Some(m)),
        _ => Err(()),
    }
}

/// 值写成文本：字符串原样，其余写成 JSON。
pub fn text_of(v: &Value) -> String {
    match v {
        Value::String(s) => s.clone(),
        other => other.to_string(),
    }
}

/// 设置展开成「点号路径 → 文本」（嵌套与扁平两种写法都接受；数组与对象值写成 JSON），按名称排序。
pub fn flatten_settings(v: &Value) -> BTreeMap<String, String> {
    fn walk(v: &Value, prefix: &str, out: &mut BTreeMap<String, String>) {
        match v {
            Value::Object(m) => {
                for (k, x) in m {
                    let p = if prefix.is_empty() { k.clone() } else { format!("{prefix}.{k}") };
                    if x.is_object() {
                        walk(x, &p, out);
                    } else {
                        out.insert(p, text_of(x));
                    }
                }
            }
            other => {
                if !prefix.is_empty() {
                    out.insert(prefix.to_string(), text_of(other));
                }
            }
        }
    }
    let mut out = BTreeMap::new();
    walk(v, "", &mut out);
    out
}

/// 设置能不能在线修改：名单里的名称精确匹配，或以 * 结尾的前缀匹配。
pub fn is_dynamic(key: &str, list: &[String]) -> bool {
    list.iter().any(|d| match d.strip_suffix('*') {
        Some(p) => key.starts_with(p),
        None => d == key,
    })
}

/// 设置的新值：原值是数组（JSON）时按 JSON 解析，其余按文本。
pub fn setting_value(text: &str, orig: Option<&str>) -> Value {
    if orig.map(|o| o.starts_with('[')).unwrap_or(false) {
        if let Ok(v) = serde_json::from_str::<Value>(text) {
            return v;
        }
    }
    Value::String(text.to_string())
}

/// 追加字段的一行（字段路径、类型、其他参数 JSON）。
#[derive(Clone, Debug)]
pub struct FieldRow {
    pub path: String,
    pub type_: String,
    pub params: String,
}

impl Default for FieldRow {
    fn default() -> Self {
        FieldRow { path: String::new(), type_: "keyword".into(), params: String::new() }
    }
}

/// 追加字段的表格行转成 {properties: …}（点号路径展开成对象的 properties）。
/// 出错时返回 (出错的行号，从 1 起；原因 field = 路径或类型没填，params = 参数不是 JSON 对象)。
pub fn build_properties(rows: &[FieldRow]) -> Result<Value, (usize, &'static str)> {
    let mut props = Map::new();
    for (i, r) in rows.iter().enumerate() {
        let n = i + 1;
        let path = r.path.trim();
        let typ = r.type_.trim();
        // 空行（没填路径与参数，类型还是默认的 keyword 或为空）跳过：多加了一行没填不算错
        if path.is_empty() && r.params.trim().is_empty() && (typ.is_empty() || typ == "keyword") {
            continue;
        }
        if path.is_empty() || typ.is_empty() || path.split('.').any(str::is_empty) {
            return Err((n, "field"));
        }
        let extra = if r.params.trim().is_empty() {
            Map::new()
        } else {
            match parse_object(&r.params, false) {
                Ok(Some(m)) => m,
                _ => return Err((n, "params")),
            }
        };
        let parts: Vec<&str> = path.split('.').collect();
        let mut cur = &mut props;
        for p in &parts[..parts.len() - 1] {
            let node = cur.entry(p.to_string()).or_insert_with(|| json!({"properties": {}}));
            if !node.is_object() {
                *node = json!({"properties": {}});
            }
            let obj = node.as_object_mut().expect("object");
            if !obj.get("properties").map(Value::is_object).unwrap_or(false) {
                obj.insert("properties".into(), json!({}));
            }
            cur = obj.get_mut("properties").and_then(Value::as_object_mut).expect("properties");
        }
        let mut def = Map::new();
        def.insert("type".into(), Value::String(typ.to_string()));
        for (k, v) in extra {
            def.insert(k, v);
        }
        cur.insert(parts[parts.len() - 1].to_string(), Value::Object(def));
    }
    Ok(json!({ "properties": props }))
}

/// 映射树的一行。
#[derive(Clone, Debug, Default)]
pub struct MappingNode {
    pub name: String,
    pub path: String,
    pub type_: String,
    /// 除 type、properties、fields 以外的参数
    pub params: Map<String, Value>,
    pub children: Vec<MappingNode>,
    /// 多字段（fields 里的子字段）
    pub multi: bool,
}

/// 映射（{properties: …}，或包在 mappings 里）里的根对象。
fn mapping_root(mapping: &Value) -> Option<&Map<String, Value>> {
    let m = mapping.as_object()?;
    match m.get("mappings") {
        Some(Value::Object(inner)) => Some(inner),
        _ => Some(m),
    }
}

/// 映射转成树：对象 / nested 的 properties 为子节点，多字段（fields）也作为子节点（排在后面）。
pub fn mapping_tree(mapping: &Value) -> Vec<MappingNode> {
    fn walk(props: &Map<String, Value>, prefix: &str) -> Vec<MappingNode> {
        // serde_json 的对象按键排序，与网页版 Object.keys(…).sort() 一致
        props
            .iter()
            .map(|(name, def)| {
                let path = if prefix.is_empty() { name.clone() } else { format!("{prefix}.{name}") };
                let mut params = def.as_object().cloned().unwrap_or_default();
                let typ = params.remove("type").map(|t| text_of(&t)).unwrap_or_default();
                let properties = params.remove("properties");
                let fields = params.remove("fields");
                let mut children = match &properties {
                    Some(Value::Object(p)) => walk(p, &path),
                    _ => Vec::new(),
                };
                if let Some(Value::Object(f)) = &fields {
                    for (fname, fdef) in f {
                        let mut fp = fdef.as_object().cloned().unwrap_or_default();
                        let ft = fp.remove("type").map(|t| text_of(&t)).unwrap_or_default();
                        children.push(MappingNode { name: fname.clone(), path: format!("{path}.{fname}"), type_: ft, params: fp, children: Vec::new(), multi: true });
                    }
                }
                let type_ = if typ.is_empty() && properties.is_some() { "object".into() } else { typ };
                MappingNode { name: name.clone(), path, type_, params, children, multi: false }
            })
            .collect()
    }
    match mapping_root(mapping).and_then(|m| m.get("properties")) {
        Some(Value::Object(p)) => walk(p, ""),
        _ => Vec::new(),
    }
}

/// 树里的字段总数。
pub fn count_fields(nodes: &[MappingNode]) -> usize {
    nodes.iter().map(|n| 1 + count_fields(&n.children)).sum()
}

/// 映射里除 properties 以外的顶层参数（dynamic、_source、_routing…）。
pub fn mapping_meta(mapping: &Value) -> Map<String, Value> {
    let mut m = mapping_root(mapping).cloned().unwrap_or_default();
    m.remove("properties");
    m
}

/// 模板名的前缀 → 模板类型。
pub const TEMPLATE_PREFIX: [(&str, &str); 3] = [("_index_template", "index_template"), ("_component_template", "component_template"), ("_template", "legacy_template")];

/// 结构页的对象名是不是模板（_index_template/<名> 等），是时返回（类型, 名称）。
pub fn template_ref(table: &str) -> Option<(String, String)> {
    let i = table.find('/')?;
    if i == 0 {
        return None;
    }
    let kind = TEMPLATE_PREFIX.iter().find(|(p, _)| *p == &table[..i]).map(|(_, k)| *k)?;
    Some((kind.to_string(), table[i + 1..].to_string()))
}

/// 紧凑 JSON，超过 `max` 个字符时截断加省略号（同网页版 compactJSON）。
pub fn compact(v: &Value, max: usize) -> String {
    let s = v.to_string();
    if s.chars().count() > max {
        let mut t: String = s.chars().take(max).collect();
        t.push('…');
        t
    } else {
        s
    }
}

/// 千位分隔的整数（数字或数字文本；不是数时原样）。
pub fn fmt_int(v: &Value) -> String {
    let n = match v {
        Value::Number(n) => n.as_f64(),
        Value::String(s) => s.trim().parse::<f64>().ok(),
        _ => None,
    };
    match n {
        Some(f) if f.is_finite() => group_digits(f.round() as i64),
        _ => text_of(v),
    }
}

fn group_digits(n: i64) -> String {
    let s = n.unsigned_abs().to_string();
    let mut out = String::new();
    for (i, c) in s.chars().enumerate() {
        if i > 0 && (s.len() - i) % 3 == 0 {
            out.push(',');
        }
        out.push(c);
    }
    if n < 0 {
        format!("-{out}")
    } else {
        out
    }
}

/// 毫秒时间戳（数字或数字文本）→ 本地时间；不是时间戳时原样。
pub fn fmt_date(v: &Value) -> String {
    let ms = match v {
        Value::Number(n) => n.as_i64(),
        Value::String(s) if !s.is_empty() && s.chars().all(|c| c.is_ascii_digit()) => s.parse::<i64>().ok(),
        _ => None,
    };
    match ms {
        Some(ms) => crate::widgets::util::format_time(ms),
        None => text_of(v),
    }
}

/// 字节数（数字或数字文本）→ 带单位的大小。
pub fn fmt_bytes(v: &Value) -> String {
    let n = match v {
        Value::Number(n) => n.as_f64(),
        Value::String(s) => s.trim().parse::<f64>().ok(),
        _ => None,
    };
    n.map(crate::widgets::util::format_bytes).unwrap_or_default()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn names() {
        assert!(index_name_ok("logs-2026.12"));
        assert!(!index_name_ok("Logs"));
        assert!(!index_name_ok("_x"));
        assert!(!index_name_ok("a b"));
        assert!(!index_name_ok(".."));
        assert_eq!(split_names("a, b  c,,"), vec!["a", "b", "c"]);
    }

    #[test]
    fn properties() {
        let rows = vec![
            FieldRow { path: "isbn13".into(), type_: "keyword".into(), params: String::new() },
            FieldRow { path: "author.birth".into(), type_: "date".into(), params: "{\"format\": \"yyyy-MM-dd\"}".into() },
            FieldRow::default(),
        ];
        let v = build_properties(&rows).unwrap();
        assert_eq!(v, json!({"properties": {"isbn13": {"type": "keyword"}, "author": {"properties": {"birth": {"type": "date", "format": "yyyy-MM-dd"}}}}}));
        let bad = vec![FieldRow { path: "a..b".into(), type_: "keyword".into(), params: String::new() }];
        assert_eq!(build_properties(&bad), Err((1, "field")));
        let bad2 = vec![FieldRow { path: "a".into(), type_: "keyword".into(), params: "[1]".into() }];
        assert_eq!(build_properties(&bad2), Err((1, "params")));
    }

    #[test]
    fn tree_and_settings() {
        let m = json!({"dynamic": "strict", "properties": {"title": {"type": "text", "fields": {"keyword": {"type": "keyword", "ignore_above": 256}}},
            "author": {"properties": {"name": {"type": "text"}}}}});
        let t = mapping_tree(&m);
        assert_eq!(t.len(), 2);
        assert_eq!(t[0].name, "author");
        assert_eq!(t[0].type_, "object");
        assert_eq!(t[1].children[0].path, "title.keyword");
        assert!(t[1].children[0].multi);
        assert_eq!(count_fields(&t), 4);
        assert_eq!(mapping_meta(&m).len(), 1);
        let s = flatten_settings(&json!({"index": {"number_of_shards": "1", "routing": {"allocation": {"include": {"_tier_preference": "data_content"}}}}}));
        assert_eq!(s.get("index.routing.allocation.include._tier_preference").map(String::as_str), Some("data_content"));
        assert!(is_dynamic("index.routing.allocation.include._tier_preference", &["index.routing.allocation.*".into()]));
        assert!(!is_dynamic("index.number_of_shards", &["index.number_of_replicas".into()]));
        assert_eq!(template_ref("_index_template/logs"), Some(("index_template".into(), "logs".into())));
        assert_eq!(template_ref("logs"), None);
        assert_eq!(fmt_int(&json!("128934")), "128,934");
    }
}
