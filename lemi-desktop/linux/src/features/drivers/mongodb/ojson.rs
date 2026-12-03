//! 保序的 JSON（网页版 drivers/mongodb/ordered.ts）：解析成语法树，对象的字段顺序、数字与字符串的原文都不变，再按缩进打印。
//!
//! 整篇文档、索引键、校验规则、集合选项都用它：serde_json 没开 preserve_order，`Value` 的对象按键名排序，数字也会改写；
//! 而复合索引的键顺序有意义，Extended JSON relaxed 按数字原文区分 int32 / int64 / double，整篇文档的乐观并发要求回写的旧文档
//! 与库里逐字段一致。只认标准 JSON（Extended JSON 的 `$oid`、`$date`、`$numberLong` 等包装照常是对象）。

use serde_json::{Map, Value};

use crate::core::tr;
use crate::trf;

/// 语法树的一个值。
#[derive(Clone, Debug, PartialEq)]
pub enum JNode {
    /// 对象：(字段名原文（带引号）, 字段名, 值)，顺序即原文的顺序
    Obj(Vec<(String, String, JNode)>),
    Arr(Vec<JNode>),
    /// 字符串原文（带引号）
    Str(String),
    /// 数字原文
    Num(String),
    /// true / false / null
    Lit(&'static str),
}

/// JSON 语法错误：`pos` 为出错位置（字符下标，GtkTextBuffer 按字符计），行列从 1 起。
#[derive(Clone, Debug)]
pub struct JsonError {
    pub msg: String,
    pub pos: usize,
    pub line: usize,
    pub col: usize,
}

impl JsonError {
    fn at(key: &str, text: &str, byte_pos: usize) -> Self {
        let mut p = byte_pos.min(text.len());
        while p > 0 && !text.is_char_boundary(p) {
            p -= 1;
        }
        let before = &text[..p];
        let line = before.matches('\n').count() + 1;
        let start = before.rfind('\n').map(|i| i + 1).unwrap_or(0);
        let col = before[start..].chars().count() + 1;
        JsonError { msg: tr(key), pos: before.chars().count(), line, col }
    }

    /// 给用户看的说明（「第 3 行第 3 列：这里应是用双引号括起来的字段名」）。
    pub fn text(&self) -> String {
        trf!("mongodb.doc.syntax", line = self.line, col = self.col, msg = self.msg)
    }
}

/// 解析标准 JSON；出错时返回带行列的错误。
pub fn parse(text: &str) -> Result<JNode, JsonError> {
    let mut p = Parser { s: text, b: text.as_bytes(), i: 0 };
    let v = p.value(0)?;
    p.ws();
    if p.i < p.b.len() {
        return Err(p.fail("client.mongo.json_err.trailing"));
    }
    Ok(v)
}

struct Parser<'a> {
    s: &'a str,
    b: &'a [u8],
    i: usize,
}

impl Parser<'_> {
    fn fail(&self, key: &str) -> JsonError {
        JsonError::at(key, self.s, self.i)
    }

    fn fail_at(&self, key: &str, pos: usize) -> JsonError {
        JsonError::at(key, self.s, pos)
    }

    fn ws(&mut self) {
        while self.i < self.b.len() && matches!(self.b[self.i], b' ' | b'\t' | b'\n' | b'\r') {
            self.i += 1;
        }
    }

    fn value(&mut self, depth: usize) -> Result<JNode, JsonError> {
        if depth > 200 {
            return Err(self.fail("client.mongo.json_err.deep"));
        }
        self.ws();
        let n = self.b.len();
        if self.i >= n {
            return Err(self.fail("client.mongo.json_err.incomplete"));
        }
        match self.b[self.i] {
            b'{' => {
                self.i += 1;
                let mut e = Vec::new();
                self.ws();
                if self.i < n && self.b[self.i] == b'}' {
                    self.i += 1;
                    return Ok(JNode::Obj(e));
                }
                loop {
                    self.ws();
                    if self.i >= n {
                        return Err(self.fail("client.mongo.json_err.incomplete"));
                    }
                    if self.b[self.i] != b'"' {
                        return Err(self.fail("client.mongo.json_err.key"));
                    }
                    let raw = self.string()?;
                    self.ws();
                    if self.i >= n {
                        return Err(self.fail("client.mongo.json_err.incomplete"));
                    }
                    if self.b[self.i] != b':' {
                        return Err(self.fail("client.mongo.json_err.colon"));
                    }
                    self.i += 1;
                    let v = self.value(depth + 1)?;
                    let key = unquote(&raw);
                    e.push((raw, key, v));
                    self.ws();
                    if self.i < n && self.b[self.i] == b',' {
                        self.i += 1;
                        continue;
                    }
                    if self.i < n && self.b[self.i] == b'}' {
                        self.i += 1;
                        return Ok(JNode::Obj(e));
                    }
                    return Err(self.fail(if self.i >= n { "client.mongo.json_err.incomplete" } else { "client.mongo.json_err.object_sep" }));
                }
            }
            b'[' => {
                self.i += 1;
                let mut v = Vec::new();
                self.ws();
                if self.i < n && self.b[self.i] == b']' {
                    self.i += 1;
                    return Ok(JNode::Arr(v));
                }
                loop {
                    v.push(self.value(depth + 1)?);
                    self.ws();
                    if self.i < n && self.b[self.i] == b',' {
                        self.i += 1;
                        continue;
                    }
                    if self.i < n && self.b[self.i] == b']' {
                        self.i += 1;
                        return Ok(JNode::Arr(v));
                    }
                    return Err(self.fail(if self.i >= n { "client.mongo.json_err.incomplete" } else { "client.mongo.json_err.array_sep" }));
                }
            }
            b'"' => Ok(JNode::Str(self.string()?)),
            _ => {
                for lit in ["true", "false", "null"] {
                    if self.s[self.i..].starts_with(lit) {
                        self.i += lit.len();
                        return Ok(JNode::Lit(lit));
                    }
                }
                let start = self.i;
                if self.number() {
                    return Ok(JNode::Num(self.s[start..self.i].to_string()));
                }
                Err(self.fail("client.mongo.json_err.value"))
            }
        }
    }

    /// 字符串（返回带引号的原文）：没结束时指向开头的引号，控制字符与错误的转义指向出错的字符。
    fn string(&mut self) -> Result<String, JsonError> {
        let start = self.i;
        let n = self.b.len();
        let mut p = self.i + 1;
        loop {
            if p >= n {
                return Err(self.fail_at("client.mongo.json_err.string", start));
            }
            match self.b[p] {
                b'"' => {
                    self.i = p + 1;
                    return Ok(self.s[start..self.i].to_string());
                }
                c if c < 0x20 => return Err(self.fail_at("client.mongo.json_err.string", p)),
                b'\\' => {
                    if p + 1 >= n {
                        return Err(self.fail_at("client.mongo.json_err.string", start));
                    }
                    match self.b[p + 1] {
                        b'"' | b'\\' | b'/' | b'b' | b'f' | b'n' | b'r' | b't' => p += 2,
                        b'u' if p + 5 < n && self.b[p + 2..p + 6].iter().all(u8::is_ascii_hexdigit) => p += 6,
                        _ => return Err(self.fail_at("client.mongo.json_err.string", p)),
                    }
                }
                _ => p += 1,
            }
        }
    }

    /// `-?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)?`；不是数字时返回 false、位置不动。
    fn number(&mut self) -> bool {
        let b = self.b;
        let n = b.len();
        let mut p = self.i;
        if p < n && b[p] == b'-' {
            p += 1;
        }
        if p >= n || !b[p].is_ascii_digit() {
            return false;
        }
        if b[p] == b'0' {
            p += 1;
        } else {
            while p < n && b[p].is_ascii_digit() {
                p += 1;
            }
        }
        if p + 1 < n && b[p] == b'.' && b[p + 1].is_ascii_digit() {
            p += 2;
            while p < n && b[p].is_ascii_digit() {
                p += 1;
            }
        }
        if p < n && (b[p] == b'e' || b[p] == b'E') {
            let mut q = p + 1;
            if q < n && (b[q] == b'+' || b[q] == b'-') {
                q += 1;
            }
            if q < n && b[q].is_ascii_digit() {
                while q < n && b[q].is_ascii_digit() {
                    q += 1;
                }
                p = q;
            }
        }
        self.i = p;
        true
    }
}

/// 带引号的 JSON 字符串原文 → 字符串（原文已经校验过；含代理对的 \u 转义）。
pub fn unquote(raw: &str) -> String {
    serde_json::from_str::<String>(raw).unwrap_or_else(|_| raw.trim_matches('"').to_string())
}

/// JSON 字符串（带引号；与 JSON.stringify 相同的转义，另把 U+2028 / U+2029 写成转义，编辑器里看得见）。
pub fn quote(s: &str) -> String {
    let mut out = String::with_capacity(s.len() + 2);
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '\u{8}' => out.push_str("\\b"),
            '\u{c}' => out.push_str("\\f"),
            '\u{2028}' => out.push_str("\\u2028"),
            '\u{2029}' => out.push_str("\\u2029"),
            c if (c as u32) < 0x20 => out.push_str(&format!("\\u{:04x}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

impl JNode {
    // ---------- 构造 ----------

    pub fn obj() -> JNode {
        JNode::Obj(Vec::new())
    }

    pub fn str(s: &str) -> JNode {
        JNode::Str(quote(s))
    }

    pub fn num(raw: impl Into<String>) -> JNode {
        JNode::Num(raw.into())
    }

    pub fn bool(b: bool) -> JNode {
        JNode::Lit(if b { "true" } else { "false" })
    }

    pub fn null() -> JNode {
        JNode::Lit("null")
    }

    /// 对象追加一个字段（已有同名字段时替换它的值，位置不变）；不是对象时不做事。
    pub fn set(&mut self, key: &str, v: JNode) {
        if let JNode::Obj(e) = self {
            if let Some(x) = e.iter_mut().find(|x| x.1 == key) {
                x.2 = v;
            } else {
                e.push((quote(key), key.to_string(), v));
            }
        }
    }

    /// 组装用：追加字段后返回自己。
    pub fn with(mut self, key: &str, v: JNode) -> JNode {
        self.set(key, v);
        self
    }

    /// 单个字段的包装对象，例如 {"$oid": "…"}。
    pub fn wrap(key: &str, v: JNode) -> JNode {
        JNode::obj().with(key, v)
    }

    // ---------- 读取 ----------

    pub fn is_obj(&self) -> bool {
        matches!(self, JNode::Obj(_))
    }

    pub fn is_null(&self) -> bool {
        matches!(self, JNode::Lit("null"))
    }

    /// 对象的字段（不是对象时为空）。
    pub fn fields(&self) -> &[(String, String, JNode)] {
        match self {
            JNode::Obj(e) => e,
            _ => &[],
        }
    }

    /// 数组的元素（不是数组时为空）。
    pub fn items(&self) -> &[JNode] {
        match self {
            JNode::Arr(v) => v,
            _ => &[],
        }
    }

    /// 对象的字段值；没有返回 None。
    pub fn get(&self, key: &str) -> Option<&JNode> {
        self.fields().iter().find(|x| x.1 == key).map(|x| &x.2)
    }

    /// 字段值，null 也当作没有。
    pub fn get_some(&self, key: &str) -> Option<&JNode> {
        self.get(key).filter(|v| !v.is_null())
    }

    /// 字符串值（不是字符串为 None）。
    pub fn as_string(&self) -> Option<String> {
        match self {
            JNode::Str(raw) => Some(unquote(raw)),
            _ => None,
        }
    }

    /// 字段的字符串值（没有或不是字符串为空串）。
    pub fn str_of(&self, key: &str) -> String {
        self.get(key).and_then(JNode::as_string).unwrap_or_default()
    }

    pub fn as_f64(&self) -> Option<f64> {
        match self {
            JNode::Num(raw) => raw.parse().ok(),
            _ => None,
        }
    }

    pub fn f64_of(&self, key: &str) -> f64 {
        self.get(key).and_then(JNode::as_f64).unwrap_or(0.0)
    }

    pub fn as_bool(&self) -> Option<bool> {
        match self {
            JNode::Lit("true") => Some(true),
            JNode::Lit("false") => Some(false),
            _ => None,
        }
    }

    pub fn bool_of(&self, key: &str) -> bool {
        self.get(key).and_then(JNode::as_bool).unwrap_or(false)
    }

    /// 去掉某些字段后的对象（复制为新文档时去掉 _id）；不是对象时原样返回。
    pub fn without(&self, keys: &[&str]) -> JNode {
        match self {
            JNode::Obj(e) => JNode::Obj(e.iter().filter(|x| !keys.contains(&x.1.as_str())).cloned().collect()),
            other => other.clone(),
        }
    }

    // ---------- 打印 ----------

    /// 按缩进打印（indent 为空串时紧凑，与 JSON.stringify 不带空格的写法相同）；短的标量数组写在一行。
    pub fn print(&self, indent: &str) -> String {
        let mut s = String::with_capacity(256);
        write(&mut s, self, indent, 0);
        s
    }

    /// 紧凑写法（请求体、乐观并发比较用的旧文档）。
    pub fn compact(&self) -> String {
        self.print("")
    }

    /// 写在一行、带空格（表格单元格里用）：{"user": 1, "created": -1}。
    pub fn inline(&self) -> String {
        let mut s = String::with_capacity(64);
        write_inline(&mut s, self);
        s
    }

    // ---------- 与 serde_json 互转 ----------

    /// serde_json 的值 → 语法树（对象按 serde_json 的键序，即按键名排序；只用于顺序无关的场合）。
    pub fn from_value(v: &Value) -> JNode {
        match v {
            Value::Null => JNode::null(),
            Value::Bool(b) => JNode::bool(*b),
            Value::Number(n) => JNode::num(n.to_string()),
            Value::String(s) => JNode::str(s),
            Value::Array(a) => JNode::Arr(a.iter().map(JNode::from_value).collect()),
            Value::Object(o) => JNode::Obj(o.iter().map(|(k, v)| (quote(k), k.clone(), JNode::from_value(v))).collect()),
        }
    }

    /// 语法树 → serde_json 的值（字段顺序与数字原文会丢，只用于顺序无关的场合）。
    pub fn to_value(&self) -> Value {
        serde_json::from_str(&self.compact()).unwrap_or(Value::Null)
    }
}

fn pad(out: &mut String, indent: &str, level: usize) {
    if indent.is_empty() {
        return;
    }
    out.push('\n');
    for _ in 0..level {
        out.push_str(indent);
    }
}

fn write(out: &mut String, n: &JNode, indent: &str, level: usize) {
    match n {
        JNode::Obj(e) => {
            if e.is_empty() {
                out.push_str("{}");
                return;
            }
            out.push('{');
            for (k, (raw, _, v)) in e.iter().enumerate() {
                if k > 0 {
                    out.push(',');
                }
                pad(out, indent, level + 1);
                out.push_str(raw);
                out.push_str(if indent.is_empty() { ":" } else { ": " });
                write(out, v, indent, level + 1);
            }
            pad(out, indent, level);
            out.push('}');
        }
        JNode::Arr(v) => {
            if v.is_empty() {
                out.push_str("[]");
                return;
            }
            // 短的标量数组写在一行（长度按 UTF-16 计，与网页版相同）
            if !indent.is_empty() && v.iter().all(|x| !matches!(x, JNode::Obj(_) | JNode::Arr(_))) {
                let flat = format!("[{}]", v.iter().map(|x| x.print("")).collect::<Vec<_>>().join(", "));
                if flat.encode_utf16().count() <= 60 {
                    out.push_str(&flat);
                    return;
                }
            }
            out.push('[');
            for (k, x) in v.iter().enumerate() {
                if k > 0 {
                    out.push(',');
                }
                pad(out, indent, level + 1);
                write(out, x, indent, level + 1);
            }
            pad(out, indent, level);
            out.push(']');
        }
        JNode::Str(raw) | JNode::Num(raw) => out.push_str(raw),
        JNode::Lit(l) => out.push_str(l),
    }
}

fn write_inline(out: &mut String, n: &JNode) {
    match n {
        JNode::Obj(e) => {
            out.push('{');
            for (k, (raw, _, v)) in e.iter().enumerate() {
                if k > 0 {
                    out.push_str(", ");
                }
                out.push_str(raw);
                out.push_str(": ");
                write_inline(out, v);
            }
            out.push('}');
        }
        JNode::Arr(v) => {
            out.push('[');
            for (k, x) in v.iter().enumerate() {
                if k > 0 {
                    out.push_str(", ");
                }
                write_inline(out, x);
            }
            out.push(']');
        }
        JNode::Str(raw) | JNode::Num(raw) => out.push_str(raw),
        JNode::Lit(l) => out.push_str(l),
    }
}

// ---------- 单元格（docs/drivers/mongodb.md §4）→ Lemi 文档 JSON ----------

/// 顶层值按单元格编码的整篇文档（GET /sessions/{sid}/document、表格行）→ Lemi 文档 JSON（Extended JSON v2 relaxed，
/// 写法与服务端 /data/cell 取整篇时相同）。没有这个字段（$none）的跳过，被截断的值返回错误。
/// serde_json 的对象按键名排序，原来的字段顺序已经拿不到：_id 放在最前，其余按名称——只用于查看与复制的兜底。
pub fn from_cells(doc: &Map<String, Value>) -> Result<JNode, String> {
    let mut o = JNode::obj();
    let mut keys: Vec<&String> = doc.keys().collect();
    keys.sort_by_key(|k| k.as_str() != "_id");
    for k in keys {
        let v = &doc[k];
        if is_none_cell(v) {
            continue;
        }
        o.set(k, from_cell(v)?);
    }
    Ok(o)
}

/// 单元格是不是「文档没有这个字段」。
pub fn is_none_cell(v: &Value) -> bool {
    v.get("$none").is_some()
}

/// 一个单元格 → Lemi 文档 JSON 的值。
pub fn from_cell(v: &Value) -> Result<JNode, String> {
    let Some(o) = v.as_object() else { return Ok(JNode::from_value(v)) };
    if let Some(j) = o.get("$json") {
        return Ok(JNode::from_value(j));
    }
    if let Some(t) = o.get("$ext").and_then(Value::as_str) {
        return Ok(from_ext(t, o.get("v").and_then(Value::as_str).unwrap_or("")));
    }
    if let Some(b64) = o.get("$bin").and_then(Value::as_str) {
        let len = o.get("len").and_then(Value::as_i64).unwrap_or(-1);
        if len >= 0 && base64_len(b64) < len {
            return Err(tr("linux.mongo.doc.truncated"));
        }
        return Ok(binary(b64, "00"));
    }
    if o.contains_key("$trunc") {
        return Err(tr("linux.mongo.doc.truncated"));
    }
    if let Some(hex) = o.get("$hex").and_then(Value::as_str) {
        if let Some(bytes) = hex_bytes(hex) {
            return Ok(binary(&base64(&bytes), "00"));
        }
    }
    Ok(JNode::from_value(v))
}

fn from_ext(t: &str, v: &str) -> JNode {
    let is_num = |s: &str| matches!(parse(s), Ok(JNode::Num(_)));
    match t {
        "Int32" if is_num(v) => JNode::num(v),
        "Int32" => JNode::wrap("$numberInt", JNode::str(v)),
        "Int64" => JNode::wrap("$numberLong", JNode::str(v)),
        "Double" => {
            // 有限且带小数部分的写成 JSON 数，整数值与 NaN、±Infinity、-0 包装（同服务端）
            if is_num(v) {
                if let Ok(d) = v.parse::<f64>() {
                    if d.is_finite() && d.fract() != 0.0 {
                        return JNode::num(v);
                    }
                }
            }
            let text = if v.contains(['.', 'e', 'E', 'n', 'N']) { v.to_string() } else { format!("{v}.0") };
            JNode::wrap("$numberDouble", JNode::str(&text))
        }
        "Decimal128" => JNode::wrap("$numberDecimal", JNode::str(v)),
        "ObjectId" => JNode::wrap("$oid", JNode::str(v)),
        "Date" => {
            let int = !v.is_empty() && v.trim_start_matches('-').chars().all(|c| c.is_ascii_digit()) && v != "-";
            if int {
                JNode::wrap("$date", JNode::wrap("$numberLong", JNode::str(v)))
            } else {
                JNode::wrap("$date", JNode::str(v))
            }
        }
        "UUID" => match hex_bytes(&v.replace('-', "")).filter(|b| b.len() == 16) {
            Some(b) => binary(&base64(&b), "04"),
            None => JNode::wrap("$uuid", JNode::str(v)),
        },
        "MinKey" => JNode::wrap("$minKey", JNode::num("1")),
        "MaxKey" => JNode::wrap("$maxKey", JNode::num("1")),
        "Code" => JNode::wrap("$code", JNode::str(v)),
        _ => {
            // Timestamp、Binary、Regex：v 本身就是 Extended JSON 文本
            if let Ok(n) = parse(v) {
                if n.is_obj() {
                    return n;
                }
            }
            let mut name = String::from("$");
            let mut cs = t.chars();
            if let Some(f) = cs.next() {
                name.extend(f.to_lowercase());
                name.push_str(cs.as_str());
            }
            JNode::wrap(&name, JNode::str(v))
        }
    }
}

fn binary(b64: &str, sub: &str) -> JNode {
    JNode::wrap("$binary", JNode::obj().with("base64", JNode::str(b64)).with("subType", JNode::str(sub)))
}

fn base64_len(b64: &str) -> i64 {
    (b64.trim_end_matches('=').len() as i64) * 3 / 4
}

fn hex_bytes(hex: &str) -> Option<Vec<u8>> {
    let h = hex.strip_prefix("0x").or_else(|| hex.strip_prefix("0X")).unwrap_or(hex);
    if h.len() % 2 != 0 || !h.is_ascii() {
        return None;
    }
    (0..h.len()).step_by(2).map(|i| u8::from_str_radix(&h[i..i + 2], 16).ok()).collect()
}

/// 标准 base64（带填充）。
pub fn base64(bytes: &[u8]) -> String {
    const T: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::with_capacity(bytes.len().div_ceil(3) * 4);
    for c in bytes.chunks(3) {
        let n = (c[0] as u32) << 16 | (*c.get(1).unwrap_or(&0) as u32) << 8 | *c.get(2).unwrap_or(&0) as u32;
        out.push(T[(n >> 18) as usize & 63] as char);
        out.push(T[(n >> 12) as usize & 63] as char);
        out.push(if c.len() > 1 { T[(n >> 6) as usize & 63] as char } else { '=' });
        out.push(if c.len() > 2 { T[n as usize & 63] as char } else { '=' });
    }
    out
}

fn base64_decode(s: &str) -> Vec<u8> {
    let val = |c: u8| -> Option<u32> {
        match c {
            b'A'..=b'Z' => Some((c - b'A') as u32),
            b'a'..=b'z' => Some((c - b'a' + 26) as u32),
            b'0'..=b'9' => Some((c - b'0' + 52) as u32),
            b'+' | b'-' => Some(62),
            b'/' | b'_' => Some(63),
            _ => None,
        }
    };
    let mut out = Vec::with_capacity(s.len() * 3 / 4);
    let mut acc = 0u32;
    let mut bits = 0;
    for c in s.bytes() {
        let Some(v) = val(c) else { continue };
        acc = (acc << 6) | v;
        bits += 6;
        if bits >= 8 {
            bits -= 8;
            out.push((acc >> bits) as u8);
            acc &= (1 << bits) - 1;
        }
    }
    out
}

// ---------- 单元格的显示文本（网页版 modules/grid/model.ts 的 displayText） ----------

const NUMERIC_EXT: [&str; 4] = ["Int32", "Int64", "Double", "Decimal128"];

/// 特殊类型：类型("文本")；数值类只显示数字；MinKey / MaxKey 为 MinKey()。
pub fn ext_text(t: &str, v: &str) -> String {
    if t == "MinKey" || t == "MaxKey" {
        return format!("{t}()");
    }
    if NUMERIC_EXT.contains(&t) {
        return v.to_string();
    }
    format!("{t}({})", quote(v))
}

fn clip(s: &str, max: usize) -> String {
    if s.chars().count() > max {
        let mut t: String = s.chars().take(max).collect();
        t.push('…');
        t
    } else {
        s.to_string()
    }
}

fn one_line(s: &str) -> String {
    s.replace("\r\n", " ↵ ").replace('\n', " ↵ ").replace('\r', " ↵ ").replace('\t', " ")
}

/// 单元格（保序解析的）→ 显示文本：NULL、二进制、截断、$json、$ext、$none……
pub fn display(v: &JNode) -> String {
    match v {
        JNode::Lit("null") => "NULL".into(),
        JNode::Str(raw) => one_line(&unquote(raw).chars().take(300).collect::<String>()),
        JNode::Obj(_) => {
            if let Some(b64) = v.get("$bin").and_then(JNode::as_string) {
                let bytes = base64_decode(&b64);
                let len = v.get("len").and_then(JNode::as_f64).map(|x| x as usize).unwrap_or(bytes.len());
                let hex: String = bytes.iter().take(16).map(|b| format!("{b:02X}")).collect();
                return if len > 16 { format!("0x{hex}… ({len} B)") } else { format!("0x{hex}") };
            }
            if let Some(t) = v.get("$trunc").and_then(JNode::as_string) {
                return format!("{}…", one_line(&t.chars().take(300).collect::<String>()));
            }
            if v.get("$default").is_some() {
                return "DEFAULT".into();
            }
            if let Some(h) = v.get("$hex").and_then(JNode::as_string) {
                let h = h.strip_prefix("0x").or_else(|| h.strip_prefix("0X")).unwrap_or(&h).to_uppercase();
                return format!("0x{h}");
            }
            if let Some(j) = v.get("$json") {
                return clip(&j.compact(), 300);
            }
            if let Some(t) = v.get("$ext").and_then(JNode::as_string) {
                return ext_text(&t, &v.str_of("v"));
            }
            if v.get("$none").is_some() {
                return String::new();
            }
            clip(&v.compact(), 300)
        }
        other => clip(&other.compact(), 300),
    }
}

/// 同 `display`，参数是 serde_json 的单元格（例如结果行里的 _id）。
pub fn display_value(v: &Value) -> String {
    display(&JNode::from_value(v))
}
