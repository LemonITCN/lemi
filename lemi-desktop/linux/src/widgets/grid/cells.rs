//! 单元格扩展编码（docs/drivers.md §4，与网页版 lib/cells.ts、modules/grid/model.ts 的文档部分一致）：在字符串、null、
//! `$bin`、`$trunc` 之外，非关系库还有
//!   `{"$json": 任意 JSON}`        嵌套对象 / 数组 / 非字符串标量
//!   `{"$ext": 类型, "v": 文本}`    BSON 特殊类型（v 是 MongoDB Extended JSON v2 relaxed 的文本形式）
//!   `{"$none": true}`             文档没有这个字段（与 null 区分）
//! 这里是判断、显示与复制文本、编辑校验、还原成 Extended JSON 文档、按值筛选的条件，表格、值面板、控制台与结构页共用。
//! 表格单元格的显示文本仍以核心 `grid.cell_text` 为准（三端一致）；这里的 `display_text` 给不经核心的地方（结构页示例、JSON 树）用。

use serde_json::{json, Map, Value};

/// BSON 特殊类型里按数值显示（右对齐）的几种。
pub const NUMERIC_EXT: [&str; 4] = ["Int32", "Int64", "Double", "Decimal128"];

pub fn is_json_cell(v: &Value) -> bool {
    v.as_object().map(|o| o.contains_key("$json")).unwrap_or(false)
}

pub fn is_ext_cell(v: &Value) -> bool {
    v.get("$ext").map(Value::is_string).unwrap_or(false)
}

pub fn is_none_cell(v: &Value) -> bool {
    v.get("$none").and_then(Value::as_bool).unwrap_or(false)
}

/// 特殊类型的类型名与文本（不是 `$ext` 时为 None）。
pub fn ext_of(v: &Value) -> Option<(String, String)> {
    let t = v.get("$ext")?.as_str()?;
    let s = match v.get("v") {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Null) | None => String::new(),
        Some(o) => o.to_string(),
    };
    Some((t.to_string(), s))
}

/// 特殊类型的显示文本：类型("文本")；数值类只显示数字；MinKey / MaxKey 为 MinKey()。
pub fn ext_text(typ: &str, v: &str) -> String {
    if typ == "MinKey" || typ == "MaxKey" {
        return format!("{typ}()");
    }
    if NUMERIC_EXT.contains(&typ) {
        return v.to_string();
    }
    format!("{typ}({})", Value::String(v.to_string()))
}

/// 紧凑 JSON；`max` 为最多字符数（超出加省略号，0 表示不限）。
pub fn compact_json(x: &Value, max: usize) -> String {
    let s = serde_json::to_string(x).unwrap_or_default();
    if max > 0 && s.chars().count() > max {
        let mut t: String = s.chars().take(max).collect();
        t.push('…');
        t
    } else {
        s
    }
}

/// `$json` 是数值、或数值类的特殊类型（表格里右对齐）。
pub fn is_numeric_cell(v: &Value) -> bool {
    if let Some(j) = v.as_object().and_then(|o| o.get("$json")) {
        return j.is_number();
    }
    ext_of(v).map(|(t, _)| NUMERIC_EXT.contains(&t.as_str())).unwrap_or(false)
}

/// 特殊类型写成 MongoDB Extended JSON 的对象形式（JSON 视图、复制为 JSON 用）。
pub fn ext_json(typ: &str, v: &str) -> Value {
    match typ {
        "ObjectId" => json!({"$oid": v}),
        "Date" => json!({"$date": v}),
        "Decimal128" => json!({"$numberDecimal": v}),
        "Int64" => json!({"$numberLong": v}),
        "Int32" => json!({"$numberInt": v}),
        "Double" => json!({"$numberDouble": v}),
        "MinKey" => json!({"$minKey": 1}),
        "MaxKey" => json!({"$maxKey": 1}),
        "Code" => json!({"$code": v}),
        "UUID" => json!({"$uuid": v}),
        _ => {
            // Timestamp、Binary、Regex 等的 v 本身就是 Extended JSON 文本
            if let Ok(x) = serde_json::from_str::<Value>(v) {
                return x;
            }
            let mut name = String::from("$");
            let mut cs = typ.chars();
            if let Some(f) = cs.next() {
                name.extend(f.to_lowercase());
                name.push_str(cs.as_str());
            }
            let mut m = Map::new();
            m.insert(name, Value::String(v.to_string()));
            Value::Object(m)
        }
    }
}

/// 单元格还原成普通 JSON 值：`$json` 展开、`$ext` 写成 Extended JSON、`$bin` 写成 `{"$binary": …}`、截断的值取已有部分；
/// `$none` 返回 None（文档里省略这个字段）。
pub fn plain_json(v: &Value) -> Option<Value> {
    match v {
        Value::Object(o) => {
            if is_none_cell(v) {
                return None;
            }
            if let Some(j) = o.get("$json") {
                return Some(j.clone());
            }
            if let Some((t, s)) = ext_of(v) {
                return Some(ext_json(&t, &s));
            }
            if let Some(t) = o.get("$trunc").and_then(Value::as_str) {
                return Some(Value::String(t.to_string()));
            }
            if let Some(b) = o.get("$bin").and_then(Value::as_str) {
                return Some(json!({"$binary": {"base64": b, "subType": "00"}}));
            }
            Some(v.clone())
        }
        other => Some(other.clone()),
    }
}

/// 按列名把结果行还原成文档数组（JSON / 树视图、复制为 JSON）。
pub fn rows_to_docs(names: &[String], rows: &[Vec<Value>]) -> Vec<Value> {
    rows.iter()
        .map(|r| {
            let mut d = Map::new();
            for (i, n) in names.iter().enumerate() {
                if let Some(p) = r.get(i).and_then(plain_json) {
                    d.insert(n.clone(), p);
                }
            }
            Value::Object(d)
        })
        .collect()
}

/// 整篇文档（GET /sessions/{sid}/document 的返回：顶层值按单元格编码）还原成普通 JSON。
pub fn cells_to_doc(doc: &Value) -> Value {
    match doc.as_object() {
        Some(o) if !is_json_cell(doc) && !is_ext_cell(doc) => {
            let mut out = Map::new();
            for (k, v) in o {
                if let Some(p) = plain_json(v) {
                    out.insert(k.clone(), p);
                }
            }
            Value::Object(out)
        }
        _ => plain_json(doc).unwrap_or(Value::Null),
    }
}

/// Extended JSON 的单键对象（`{"$oid": …}` 等）在树视图里的简写；不是时返回 None。
pub fn ext_label(x: &Value) -> Option<String> {
    let o = x.as_object()?;
    if o.len() != 1 {
        return None;
    }
    let (k, v) = o.iter().next()?;
    let text = match v {
        Value::String(s) => s.clone(),
        Value::Number(n) => n.to_string(),
        _ => return None,
    };
    let quoted = Value::String(text.clone()).to_string();
    Some(match k.as_str() {
        "$oid" => format!("ObjectId({quoted})"),
        "$date" => format!("Date({quoted})"),
        "$numberLong" | "$numberInt" | "$numberDouble" | "$numberDecimal" => text,
        "$uuid" => format!("UUID({quoted})"),
        "$code" => format!("Code({quoted})"),
        "$minKey" => "MinKey()".into(),
        "$maxKey" => "MaxKey()".into(),
        _ => return None,
    })
}

/// 单行显示文本（网页版 displayText；给驱动负责人的页面用，表格本身经核心 grid.cell_text）：NULL、二进制、截断、`$json`、`$ext`、`$none`（空）。
#[allow(dead_code)]
pub fn display_text(v: &Value) -> String {
    match v {
        Value::Null => "NULL".into(),
        Value::String(s) => single_line(s, 300),
        Value::Object(o) => {
            if is_none_cell(v) {
                return String::new();
            }
            if let Some(j) = o.get("$json") {
                return compact_json(j, 300);
            }
            if let Some((t, s)) = ext_of(v) {
                return ext_text(&t, &s);
            }
            if let Some(t) = o.get("$trunc").and_then(Value::as_str) {
                return format!("{}…", single_line(t, 300));
            }
            if o.contains_key("$default") {
                return "DEFAULT".into();
            }
            if let Some(b) = o.get("$bin").and_then(Value::as_str) {
                let bytes = gtk::glib::base64_decode(b);
                let len = o.get("len").and_then(Value::as_u64).unwrap_or(bytes.len() as u64);
                let mut h = String::from("0x");
                for x in bytes.iter().take(16) {
                    h.push_str(&format!("{x:02X}"));
                }
                if len > 16 {
                    h.push_str(&format!("… ({len} B)"));
                }
                return h;
            }
            compact_json(v, 300)
        }
        other => other.to_string(),
    }
}

#[allow(dead_code)]
fn single_line(s: &str, max: usize) -> String {
    let mut out = String::new();
    for (n, ch) in s.chars().enumerate() {
        if n >= max {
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

/// 复制用的纯文本（网页版 plainText）。
pub fn plain_text(v: &Value, null_text: &str) -> String {
    match v {
        Value::Null => null_text.to_string(),
        Value::String(s) => s.clone(),
        Value::Object(o) => {
            if is_none_cell(v) || o.contains_key("$default") {
                return String::new();
            }
            if let Some(j) = o.get("$json") {
                return compact_json(j, 0);
            }
            if let Some((t, s)) = ext_of(v) {
                return ext_text(&t, &s);
            }
            if let Some(t) = o.get("$trunc").and_then(Value::as_str) {
                return t.to_string();
            }
            compact_json(v, 0)
        }
        other => other.to_string(),
    }
}

fn is_iso_date(s: &str) -> bool {
    // 2024-05-01、2024-05-01T08:00、2024-05-01 08:00:00.123Z、…+08:00
    let s = s.trim();
    let b = s.as_bytes();
    let digit = |i: usize| b.get(i).map(|c| c.is_ascii_digit()).unwrap_or(false);
    if b.len() < 10 || !(0..4).all(digit) || b[4] != b'-' || !digit(5) || !digit(6) || b[7] != b'-' || !digit(8) || !digit(9) {
        return false;
    }
    let month: u32 = s[5..7].parse().unwrap_or(0);
    let day: u32 = s[8..10].parse().unwrap_or(0);
    if !(1..=12).contains(&month) || !(1..=31).contains(&day) {
        return false;
    }
    let mut rest = &s[10..];
    if rest.is_empty() {
        return true;
    }
    if !rest.starts_with('T') && !rest.starts_with(' ') {
        return false;
    }
    rest = &rest[1..];
    let rb = rest.as_bytes();
    let d = |i: usize| rb.get(i).map(|c| c.is_ascii_digit()).unwrap_or(false);
    if !(d(0) && d(1) && rb.get(2) == Some(&b':') && d(3) && d(4)) {
        return false;
    }
    let mut i = 5;
    if rb.get(i) == Some(&b':') {
        if !(d(i + 1) && d(i + 2)) {
            return false;
        }
        i += 3;
        if rb.get(i) == Some(&b'.') {
            let mut n = 0;
            i += 1;
            while d(i) {
                i += 1;
                n += 1;
            }
            if n == 0 || n > 9 {
                return false;
            }
        }
    }
    let tz = &rest[i..];
    if tz.is_empty() || tz == "Z" {
        return true;
    }
    let tb = tz.as_bytes();
    let td = |j: usize| tb.get(j).map(|c| c.is_ascii_digit()).unwrap_or(false);
    (tb[0] == b'+' || tb[0] == b'-') && td(1) && td(2) && (tz.len() == 3 || (tz.len() == 5 && td(3) && td(4)) || (tz.len() == 6 && tb[3] == b':' && td(4) && td(5)))
}

fn is_number_text(s: &str) -> bool {
    let s = s.trim();
    let s = s.strip_prefix(['+', '-']).unwrap_or(s);
    if s == "Infinity" || s == "NaN" {
        return true;
    }
    let (mant, exp) = match s.find(['e', 'E']) {
        Some(i) => (&s[..i], Some(&s[i + 1..])),
        None => (s, None),
    };
    if let Some(e) = exp {
        let e = e.strip_prefix(['+', '-']).unwrap_or(e);
        if e.is_empty() || !e.chars().all(|c| c.is_ascii_digit()) {
            return false;
        }
    }
    let (a, b) = mant.split_once('.').unwrap_or((mant, ""));
    let has_dot = mant.contains('.');
    if !a.chars().all(|c| c.is_ascii_digit()) || !b.chars().all(|c| c.is_ascii_digit()) {
        return false;
    }
    !a.is_empty() || (has_dot && !b.is_empty())
}

/// 编辑特殊类型的文本时的校验；通过返回空串，否则返回错误类别（文案键 grid.extErr.<类别>）。
pub fn validate_ext(typ: &str, text: &str) -> &'static str {
    let s = text.trim();
    match typ {
        "Date" => {
            if is_iso_date(s) {
                ""
            } else {
                "date"
            }
        }
        "Int32" => match s.strip_prefix('+').unwrap_or(s).parse::<i64>() {
            Ok(n) if (i32::MIN as i64..=i32::MAX as i64).contains(&n) && !s.is_empty() => "",
            _ => "int",
        },
        "Int64" => {
            let d = s.strip_prefix(['+', '-']).unwrap_or(s);
            if !d.is_empty() && d.len() <= 19 && d.chars().all(|c| c.is_ascii_digit()) {
                ""
            } else {
                "int"
            }
        }
        "Double" | "Decimal128" => {
            if is_number_text(s) {
                ""
            } else {
                "number"
            }
        }
        "ObjectId" => {
            if s.len() == 24 && s.chars().all(|c| c.is_ascii_hexdigit()) {
                ""
            } else {
                "objectId"
            }
        }
        "UUID" => {
            let h: String = s.chars().filter(|c| *c != '-').collect();
            let dashes_ok = s.chars().filter(|c| *c == '-').count() == 0 || s.len() == 36;
            if h.len() == 32 && h.chars().all(|c| c.is_ascii_hexdigit()) && dashes_ok {
                ""
            } else {
                "uuid"
            }
        }
        _ => "",
    }
}

/// 行内编辑框里的初始文字：特殊类型只编辑 v，`$json` 标量编辑 JSON 文本，没有的字段从空开始。
pub fn edit_text(v: &Value) -> String {
    if let Some((_, s)) = ext_of(v) {
        return s;
    }
    if let Some(j) = v.as_object().and_then(|o| o.get("$json")) {
        return compact_json(j, 0);
    }
    if v.is_null() || is_none_cell(v) || v.get("$default").is_some() {
        return String::new();
    }
    plain_text(v, "")
}

/// 文档类结果的行内编辑：编辑框文字转成要写入的值。`Ok(None)` 没有改动；`Err((文案键, 类型))` 不合法。
/// 特殊类型（`$ext`）只改 v、类型不变并按类型校验；`$json` 按 JSON 解析；没有的字段（`$none`）输入文字即新增该字段。
pub fn doc_edited_value(cur: &Value, text: &str) -> Result<Option<Value>, (String, String)> {
    if let Some((t, s)) = ext_of(cur) {
        if text == s {
            return Ok(None);
        }
        let err = validate_ext(&t, text);
        if !err.is_empty() {
            return Err((format!("grid.extErr.{err}"), t));
        }
        return Ok(Some(json!({"$ext": t, "v": text.trim()})));
    }
    if let Some(j) = cur.as_object().and_then(|o| o.get("$json")) {
        if text == compact_json(j, 0) {
            return Ok(None);
        }
        return match serde_json::from_str::<Value>(text) {
            Ok(v) => Ok(Some(json!({"$json": v}))),
            Err(_) => Err(("grid.badJson".into(), String::new())),
        };
    }
    if is_none_cell(cur) {
        return Ok(if text.is_empty() { None } else { Some(Value::String(text.to_string())) });
    }
    let was = match cur {
        Value::Null => None,
        v if v.get("$default").is_some() => None,
        v => Some(plain_text(v, "")),
    };
    if was.as_deref() != Some(text) && !(was.is_none() && text.is_empty()) {
        Ok(Some(Value::String(text.to_string())))
    } else {
        Ok(None)
    }
}

/// 文档库（document）：按此值筛选的过滤器 JSON；没有这个字段时为 `{"字段": {"$exists": false}}`。
pub fn doc_filter_for(col: &str, v: &Value) -> String {
    let mut m = Map::new();
    if is_none_cell(v) {
        m.insert(col.to_string(), json!({"$exists": false}));
    } else {
        m.insert(col.to_string(), plain_json(v).unwrap_or(Value::Null));
    }
    Value::Object(m).to_string()
}

/// 搜索库（search）：按此值筛选的 query string（字段:"值"）；空值为 `!_exists_:字段`。
pub fn search_filter_for(col: &str, v: &Value) -> String {
    let special = "+-=&|><!(){}[]^\"~*?:\\/";
    let mut n = String::new();
    for ch in col.chars() {
        if special.contains(ch) || ch.is_whitespace() {
            n.push('\\');
        }
        n.push(ch);
    }
    if v.is_null() || is_none_cell(v) {
        return format!("!_exists_:{n}");
    }
    let text = plain_text(v, "");
    let mut q = String::new();
    for ch in text.chars() {
        if ch == '"' || ch == '\\' {
            q.push('\\');
        }
        q.push(ch);
    }
    format!("{n}:\"{q}\"")
}

/// 把「按此值筛选」得到的条件并进表格页现有的筛选条件（网页版 mergeFilter）：关系库与搜索库的 query string 用 AND 连接；
/// 文档库的过滤器字段不冲突时合并成一个对象，否则用 `$and`；搜索库现有条件是 Query DSL 时放进 bool.filter。现有条件不合法时用新条件代替。
pub fn merge_filter(model: &str, cur: &str, cond: &str) -> String {
    let w = cur.trim();
    if w.is_empty() {
        return cond.to_string();
    }
    if model == "document" {
        if let (Ok(Value::Object(a)), Ok(Value::Object(b))) = (serde_json::from_str::<Value>(w), serde_json::from_str::<Value>(cond)) {
            let ops = |o: &Map<String, Value>| o.keys().any(|k| k.starts_with('$'));
            if !ops(&a) && !ops(&b) && !b.keys().any(|k| a.contains_key(k)) {
                let mut m = a.clone();
                for (k, v) in b {
                    m.insert(k, v);
                }
                return Value::Object(m).to_string();
            }
            return json!({"$and": [a, b]}).to_string();
        }
        return cond.to_string();
    }
    if model == "search" && w.starts_with('{') {
        return match serde_json::from_str::<Value>(w) {
            Ok(a) => {
                let qs = json!({"query_string": {"query": cond}});
                if let Some(o) = a.as_object() {
                    if o.len() == 1 && o.get("query").map(Value::is_object).unwrap_or(false) {
                        return json!({"query": {"bool": {"filter": [o["query"].clone(), qs]}}}).to_string();
                    }
                }
                json!({"bool": {"filter": [a, qs]}}).to_string()
            }
            Err(_) => cond.to_string(),
        };
    }
    format!("({w}) AND {cond}")
}

/// 复制为 JSON、JSON 视图（文档类结果）：按字段还原成文档（`$json` 展开、`$ext` 写成 Extended JSON、没有的字段省略），
/// 两空格缩进。文档的字段按结果列的顺序写（`_id` 在前，其余按首次出现的顺序）；serde_json 的对象按键排序，所以顶层自己拼。
pub fn docs_json(names: &[String], rows: &[Vec<Value>]) -> String {
    let mut out = String::from("[");
    for (i, r) in rows.iter().enumerate() {
        out.push_str(if i == 0 { "\n  {" } else { ",\n  {" });
        let mut first = true;
        for (j, n) in names.iter().enumerate() {
            let Some(v) = r.get(j).and_then(plain_json) else { continue };
            out.push_str(if first { "\n    " } else { ",\n    " });
            first = false;
            out.push_str(&Value::String(n.clone()).to_string());
            out.push_str(": ");
            out.push_str(&serde_json::to_string_pretty(&v).unwrap_or_default().replace('\n', "\n    "));
        }
        out.push_str(if first { "}" } else { "\n  }" });
    }
    out.push_str(if rows.is_empty() { "]" } else { "\n]" });
    out
}
