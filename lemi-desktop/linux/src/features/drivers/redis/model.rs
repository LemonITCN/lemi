//! Redis 键视图与对话框的纯逻辑（同网页版 src/drivers/redis/keyview.ts、syntax.ts 的引号部分、language.ts 的执行前确认）：
//! 类型归类、查看命令、键名写成控制台参数、单元格与字节、图片识别、提交前补全变更、新建键的参数、时长与数字显示、库显示名。
//! 接口约定见 docs/drivers/redis.md §5、§6.4、§8、§10。

use std::collections::HashMap;

use gtk::glib;
use serde_json::{json, Value};

use crate::core::api;
use crate::core::model::ResultColumn;
use crate::core::strings::is_zh;
use crate::core::tr;
use crate::features::monitor::format::group_int;

// ---------- 类型 ----------

/// TYPE 的结果归类：ReJSON-RL 为 json，模块类型等为 other。
pub fn key_kind(t: &str) -> &'static str {
    match t {
        "string" => "string",
        "hash" => "hash",
        "list" => "list",
        "set" => "set",
        "zset" => "zset",
        "stream" => "stream",
        "ReJSON-RL" => "json",
        _ => "other",
    }
}

/// 有表格（多行）的类型。
pub fn is_collection(kind: &str) -> bool {
    matches!(kind, "hash" | "list" | "set" | "zset" | "stream")
}

/// 新建键可选的类型（与 /actions new_key 的 type 一致）。
pub const NEW_KEY_TYPES: [&str; 7] = ["string", "hash", "list", "set", "zset", "stream", "ReJSON-RL"];

/// 类型的显示名（redis.kind.*；模块类型显示原名）。
pub fn kind_label(kind: &str, t: &str) -> String {
    tr(&format!("redis.kind.{kind}")).replace("{type}", t)
}

/// TYPE 原文的显示名（新建键的类型选项、大键表格）。
pub fn type_label(t: &str) -> String {
    kind_label(key_kind(t), t)
}

/// 在控制台里查看这个键的命令（键名按 §5 的编码写成控制台参数）。
pub fn read_command(kind: &str, key: &str) -> String {
    let k = key_arg(key);
    match kind {
        "string" => format!("GET {k}"),
        "hash" => format!("HSCAN {k} 0 COUNT 100"),
        "list" => format!("LRANGE {k} 0 99"),
        "set" => format!("SSCAN {k} 0 COUNT 100"),
        "zset" => format!("ZRANGE {k} 0 99 WITHSCORES"),
        "stream" => format!("XRANGE {k} - + COUNT 100"),
        "json" => format!("JSON.GET {k} $"),
        _ => format!("TYPE {k}"),
    }
}

/// 「浏览」生成的查询（LanguageSpec.browse_template）：键视图自己按类型生成查看命令，这里只给类型。
pub fn browse_template(table: &str, _filter: &str) -> String {
    format!("TYPE {}", key_arg(table))
}

// ---------- 引号（§5、§6.2） ----------

/// 参数是否需要加引号才能在控制台里原样表示。
pub fn needs_quote(s: &str) -> bool {
    s.is_empty() || s.chars().any(|c| c <= ' ' || c == '\u{7f}' || c == '"' || c == '\'' || c == '\\')
}

/// 写成 redis-cli 的双引号字符串（只转义必要的字符，中文等原样保留）。
pub fn quote_redis(s: &str) -> String {
    let mut out = String::with_capacity(s.len() + 2);
    out.push('"');
    for c in s.chars() {
        match c {
            '\\' => out.push_str("\\\\"),
            '"' => out.push_str("\\\""),
            '\n' => out.push_str("\\n"),
            '\r' => out.push_str("\\r"),
            '\t' => out.push_str("\\t"),
            '\u{7}' => out.push_str("\\a"),
            '\u{8}' => out.push_str("\\b"),
            c if (c as u32) < 0x20 || c == '\u{7f}' => out.push_str(&format!("\\x{:02x}", c as u32)),
            c => out.push(c),
        }
    }
    out.push('"');
    out
}

/// 一个参数在控制台里的写法：需要时加引号。
pub fn quote_arg(s: &str) -> String {
    if needs_quote(s) {
        quote_redis(s)
    } else {
        s.to_string()
    }
}

/// 接口里的键名（§5 的编码：原样，或以 " 开头的转义形式）写成控制台参数：转义形式本身就是合法的双引号参数，原样使用；
/// 其他按需要加引号（例如含空格的键）。
pub fn key_arg(encoded: &str) -> String {
    if encoded.len() >= 2 && encoded.starts_with('"') && encoded.ends_with('"') && whole_quoted(encoded) {
        return encoded.to_string();
    }
    quote_arg(encoded)
}

/// 整段正好是一个双引号参数（闭合引号是最后一个字符，转义规则同 sdssplitargs）。
fn whole_quoted(s: &str) -> bool {
    let b = s.as_bytes();
    let mut i = 1;
    while i < b.len() {
        match b[i] {
            b'\\' if i + 1 < b.len() => i += 2,
            b'"' => return i == b.len() - 1,
            _ => i += 1,
        }
    }
    false
}

fn is_space(c: char) -> bool {
    matches!(c, ' ' | '\t' | '\n' | '\r' | '\u{b}' | '\u{c}')
}

/// 引号外的续行：反斜杠后紧跟 \n 或 \r\n，返回续行占的长度（不是续行返回 0）。
fn continuation(c: &[char], i: usize) -> usize {
    if c.get(i) != Some(&'\\') {
        return 0;
    }
    match (c.get(i + 1), c.get(i + 2)) {
        (Some('\n'), _) => 2,
        (Some('\r'), Some('\n')) => 3,
        _ => 0,
    }
}

/// 按 redis-cli sdssplitargs 的规则切出参数（§6.2）；引号不配对或闭合引号后不是空白时，返回出错前已完整的参数。
pub fn split_args(s: &str) -> Vec<String> {
    let c: Vec<char> = s.chars().collect();
    let n = c.len();
    let mut i = 0;
    let mut out = Vec::new();
    loop {
        loop {
            if i < n && is_space(c[i]) {
                i += 1;
                continue;
            }
            let k = continuation(&c, i);
            if k > 0 {
                i += k;
                continue;
            }
            break;
        }
        if i >= n {
            return out;
        }
        let mut cur = String::new();
        let mut inq = false;
        let mut insq = false;
        loop {
            if inq {
                if i >= n {
                    return out;
                }
                let ch = c[i];
                if ch == '\\' && i + 3 < n && c[i + 1] == 'x' && c[i + 2].is_ascii_hexdigit() && c[i + 3].is_ascii_hexdigit() {
                    let v = u8::from_str_radix(&format!("{}{}", c[i + 2], c[i + 3]), 16).unwrap_or(0);
                    cur.push(v as char);
                    i += 4;
                } else if ch == '\\' && i + 1 < n {
                    cur.push(match c[i + 1] {
                        'n' => '\n',
                        'r' => '\r',
                        't' => '\t',
                        'b' => '\u{8}',
                        'a' => '\u{7}',
                        o => o,
                    });
                    i += 2;
                } else if ch == '"' {
                    i += 1;
                    if i < n && !is_space(c[i]) && continuation(&c, i) == 0 {
                        return out;
                    }
                    break;
                } else {
                    cur.push(ch);
                    i += 1;
                }
                continue;
            }
            if insq {
                if i >= n {
                    return out;
                }
                let ch = c[i];
                if ch == '\\' && c.get(i + 1) == Some(&'\'') {
                    cur.push('\'');
                    i += 2;
                } else if ch == '\'' {
                    i += 1;
                    if i < n && !is_space(c[i]) && continuation(&c, i) == 0 {
                        return out;
                    }
                    break;
                } else {
                    cur.push(ch);
                    i += 1;
                }
                continue;
            }
            if i >= n || is_space(c[i]) || continuation(&c, i) > 0 {
                break;
            }
            match c[i] {
                '"' => inq = true,
                '\'' => insq = true,
                ch => cur.push(ch),
            }
            i += 1;
        }
        out.push(cur);
    }
}

// ---------- 执行前确认（§6.4） ----------

/// 命令表里「必须确认」的命令（lemi-console/src/drivers/redis/commands.ts 的 danger=confirm，由服务端 commands.go 生成）：
/// 命令、中文简介、英文简介。
const CONFIRM: [(&str, &str, &str); 12] = [
    ("ACL DELUSER", "删除 ACL 用户", "Delete ACL users"),
    ("ACL LOAD", "从 ACL 文件重新加载用户", "Reload users from the ACL file"),
    ("CLIENT KILL", "断开客户端连接", "Kill client connections"),
    ("CLIENT PAUSE", "暂停全部客户端的命令", "Pause all clients"),
    ("CONFIG REWRITE", "把运行中的配置写回配置文件", "Rewrite the configuration file"),
    ("CONFIG SET", "修改配置", "Change configuration"),
    ("FLUSHALL", "清空全部逻辑库", "Delete all keys of all databases"),
    ("FLUSHDB", "清空当前逻辑库", "Delete all keys of the database"),
    ("FUNCTION KILL", "终止正在运行的函数", "Kill the running function"),
    ("SAVE", "前台保存 RDB", "Save an RDB snapshot synchronously"),
    ("SCRIPT KILL", "终止正在运行的脚本", "Kill the running script"),
    ("SWAPDB", "交换两个逻辑库", "Swap two databases"),
];

fn reason(name: &str, zh: &str, en: &str) -> String {
    if is_zh() {
        format!("{name}（{zh}）")
    } else {
        format!("{name} ({en})")
    }
}

/// 控制台执行前要确认的命令（LanguageSpec.danger）：命令表里「必须确认」的（FLUSHALL、FLUSHDB、CONFIG SET、SWAPDB…）返回
/// 「命令（简介）」，同网页版 dangerReason；另外 §6.4 里只有危险提示的（多个键的 DEL / UNLINK、RESTORE … REPLACE、
/// XGROUP DESTROY、ACL SETUSER）也返回原因——控制台把它与核心分类合在一起，清单不完全一致时宁可多问一次。其余返回空串。
/// 禁止的命令由服务端拒绝，这里不管。
pub fn danger_reason(stmt: &str) -> String {
    let toks = split_args(stmt);
    let Some(first) = toks.first() else { return String::new() };
    let main = first.to_uppercase();
    let sub = toks.get(1).map(|s| s.to_uppercase()).unwrap_or_default();
    let find = |name: &str| CONFIRM.iter().find(|(n, _, _)| *n == name);
    let hit = if sub.is_empty() { None } else { find(&format!("{main} {sub}")) }.or_else(|| find(&main));
    if let Some((n, zh, en)) = hit {
        return reason(n, zh, en);
    }
    match main.as_str() {
        "DEL" if toks.len() > 2 => reason("DEL", "删除键", "Delete keys"),
        "UNLINK" if toks.len() > 2 => reason("UNLINK", "在后台删除键", "Delete keys asynchronously"),
        "RESTORE" if toks.iter().skip(4).any(|t| t.eq_ignore_ascii_case("REPLACE")) => reason("RESTORE", "用 DUMP 的结果还原键", "Create a key from DUMP output"),
        "XGROUP" if sub == "DESTROY" => reason("XGROUP DESTROY", "删除消费组", "Destroy a consumer group"),
        "ACL" if sub == "SETUSER" => reason("ACL SETUSER", "新建或修改 ACL 用户", "Create or modify an ACL user"),
        _ => String::new(),
    }
}

// ---------- 单元格与字节（spec §8.5） ----------

pub fn is_bin(v: &Value) -> bool {
    v.get("$bin").and_then(Value::as_str).is_some()
}

pub fn is_trunc(v: &Value) -> bool {
    v.get("$trunc").and_then(Value::as_str).is_some()
}

pub fn is_json_cell(v: &Value) -> bool {
    v.as_object().map(|o| o.contains_key("$json")).unwrap_or(false)
}

/// 严格按 UTF-8 解码，不是合法 UTF-8 时返回 None。
pub fn decode_utf8(b: &[u8]) -> Option<String> {
    String::from_utf8(b.to_vec()).ok()
}

pub fn b64(b: &[u8]) -> String {
    glib::base64_encode(b).to_string()
}

/// 单元格的字节（字符串按 UTF-8，$bin 解 base64，$trunc 为已有部分）；NULL 等返回 None。
pub fn cell_bytes(v: &Value) -> Option<Vec<u8>> {
    match v {
        Value::String(s) => Some(s.as_bytes().to_vec()),
        Value::Object(o) => {
            if let Some(b) = o.get("$bin").and_then(Value::as_str) {
                Some(glib::base64_decode(b).to_vec())
            } else {
                o.get("$trunc").and_then(Value::as_str).map(|t| t.as_bytes().to_vec())
            }
        }
        _ => None,
    }
}

/// 值是否只加载了一部分（被截断的文本，或 $bin 的 len 大于已有字节数）。
pub fn is_partial(v: &Value) -> bool {
    if is_trunc(v) {
        return true;
    }
    if is_bin(v) {
        let have = cell_bytes(v).map(|b| b.len() as i64).unwrap_or(0);
        return have < api::i(v, "len");
    }
    false
}

/// 值的完整字节数（截断时为服务端给的 len）。
pub fn full_length(v: &Value) -> i64 {
    match v {
        Value::String(s) => s.len() as i64,
        Value::Object(_) if is_trunc(v) || is_bin(v) => api::i(v, "len"),
        _ => 0,
    }
}

/// 字节写成 $bin 单元格。
pub fn bin_cell(b: &[u8]) -> Value {
    json!({"$bin": b64(b), "len": b.len()})
}

/// 十六进制编辑框的内容 → 字节（空白分隔，可带 0x；不是成对的十六进制返回 None）。
pub fn parse_hex(text: &str) -> Option<Vec<u8>> {
    let mut h: String = text.chars().filter(|c| !c.is_whitespace()).collect();
    if h.len() >= 2 && (h.starts_with("0x") || h.starts_with("0X")) {
        h = h[2..].to_string();
    }
    if h.len() % 2 != 0 || !h.chars().all(|c| c.is_ascii_hexdigit()) {
        return None;
    }
    (0..h.len() / 2).map(|i| u8::from_str_radix(&h[i * 2..i * 2 + 2], 16).ok()).collect()
}

/// 字节写成十六进制编辑框的内容：每 16 字节一行，字节之间空格。
pub fn hex_text(b: &[u8]) -> String {
    let mut out = String::with_capacity(b.len() * 3);
    for (i, x) in b.iter().enumerate() {
        if i > 0 {
            out.push(if i % 16 == 0 { '\n' } else { ' ' });
        }
        out.push_str(&format!("{x:02X}"));
    }
    out
}

/// 按文件头识别图片（PNG、JPEG、GIF、WebP），不是图片返回空串。
pub fn image_mime(b: &[u8]) -> &'static str {
    let at = |i: usize, xs: &[u8]| b.len() >= i + xs.len() && &b[i..i + xs.len()] == xs;
    if at(0, &[0x89, 0x50, 0x4e, 0x47]) {
        "image/png"
    } else if at(0, &[0xff, 0xd8, 0xff]) {
        "image/jpeg"
    } else if at(0, &[0x47, 0x49, 0x46, 0x38]) {
        "image/gif"
    } else if at(0, &[0x52, 0x49, 0x46, 0x46]) && at(8, &[0x57, 0x45, 0x42, 0x50]) {
        "image/webp"
    } else {
        ""
    }
}

/// 文本是不是 JSON 对象或数组（字符串视图默认是否切到 JSON）。
pub fn looks_like_json(s: &str) -> bool {
    let t = s.trim();
    let wrapped = (t.starts_with('{') && t.ends_with('}')) || (t.starts_with('[') && t.ends_with(']'));
    wrapped && serde_json::from_str::<Value>(t).is_ok()
}

/// 数写成 JSON 的值：整数（2^53 以内）按整数写，其余按浮点（同 JS 的 Number → JSON）。
pub fn json_number(f: f64) -> Value {
    if f.is_finite() && f == f.trunc() && f.abs() < 9_007_199_254_740_992.0 {
        json!(f as i64)
    } else {
        serde_json::Number::from_f64(f).map(Value::Number).unwrap_or(Value::Null)
    }
}

// ---------- 提交 ----------

fn key_text(v: &Value) -> String {
    match v {
        Value::String(s) => s.clone(),
        other => other.to_string(),
    }
}

/// 表格编辑生成的变更（核心 grid.changeset）在提交前按类型补全（同网页版 prepareChanges）：列表的删除按位置进行，
/// 带上这一行原来的值让服务端核对（位置上的元素已经变了就报冲突，不会删错）；值只加载了一部分时不带。
pub fn prepare_changes(kind: &str, changes: Vec<Value>, cols: &[ResultColumn], rows: &[Vec<Value>]) -> Vec<Value> {
    if kind != "list" {
        return changes;
    }
    let ci = cols.iter().position(|c| c.origin_name() == "index");
    let vi = cols.iter().position(|c| c.origin_name() == "value");
    let (Some(ci), Some(vi)) = (ci, vi) else { return changes };
    let mut by: HashMap<String, Value> = HashMap::new();
    for r in rows {
        if let (Some(i), Some(v)) = (r.get(ci), r.get(vi)) {
            by.insert(key_text(i), v.clone());
        }
    }
    changes
        .into_iter()
        .map(|mut ch| {
            if ch.get("op").and_then(Value::as_str) == Some("delete") {
                let old = ch.get("key").and_then(|k| k.get("index")).and_then(|i| by.get(&key_text(i))).cloned();
                if let Some(old) = old.filter(|o| !is_partial(o)) {
                    ch["old"] = json!({"value": old});
                }
            }
            ch
        })
        .collect()
}

// ---------- 新建键 ----------

/// 新建键对话框的值 → /actions new_key 的 value（docs/drivers/redis.md §10，同网页版 newKeyValue）：string 原文；
/// hash、stream 为 JSON 对象（字段按填写的顺序拼成文本，服务端按原文顺序写入）；list、set 为 JSON 数组（每行一个，空行跳过）；
/// zset 为 {成员: 分数}；ReJSON 为 JSON 文本。值不合法时返回文案键。
pub fn new_key_value(t: &str, text: &str, pairs: &[(String, String)], lines: &str) -> Result<String, &'static str> {
    let js = |s: &str| serde_json::to_string(s).unwrap_or_else(|_| "\"\"".into());
    match t {
        "string" => Ok(text.to_string()),
        "ReJSON-RL" => {
            let t = text.trim();
            serde_json::from_str::<Value>(t).map_err(|_| "redis.newKey.badJson")?;
            Ok(t.to_string())
        }
        "hash" | "stream" => {
            let rows: Vec<&(String, String)> = pairs.iter().filter(|(a, b)| !a.is_empty() || !b.is_empty()).collect();
            if rows.is_empty() {
                return Err("redis.newKey.needValue");
            }
            if rows.iter().any(|(a, _)| a.is_empty()) {
                return Err("redis.newKey.needField");
            }
            Ok(format!("{{{}}}", rows.iter().map(|(a, b)| format!("{}:{}", js(a), js(b))).collect::<Vec<_>>().join(",")))
        }
        "zset" => {
            let rows: Vec<&(String, String)> = pairs.iter().filter(|(a, b)| !a.is_empty() || !b.is_empty()).collect();
            if rows.is_empty() {
                return Err("redis.newKey.needValue");
            }
            let mut parts = Vec::new();
            for (a, b) in rows {
                let n: f64 = b.trim().parse().map_err(|_| "redis.newKey.badScore")?;
                if !n.is_finite() {
                    return Err("redis.newKey.badScore");
                }
                parts.push(format!("{}:{}", js(a), json_number(n)));
            }
            Ok(format!("{{{}}}", parts.join(",")))
        }
        "list" | "set" => {
            let items: Vec<Value> = lines.split('\n').map(|l| l.strip_suffix('\r').unwrap_or(l)).filter(|l| !l.is_empty()).map(|l| Value::String(l.to_string())).collect();
            if items.is_empty() {
                return Err("redis.newKey.needValue");
            }
            Ok(Value::Array(items).to_string())
        }
        _ => Ok(text.to_string()),
    }
}

// ---------- 显示 ----------

/// 秒数写成 1d 2h 3m 4s 这样的短格式（同网页版 shortDuration）。
pub fn short_duration(sec: i64) -> String {
    if sec < 0 {
        return String::new();
    }
    if sec < 60 {
        return format!("{sec}s");
    }
    let (d, h, m, s) = (sec / 86400, sec % 86400 / 3600, sec % 3600 / 60, sec % 60);
    let mut parts = Vec::new();
    if d > 0 {
        parts.push(format!("{d}d"));
    }
    if h > 0 {
        parts.push(format!("{h}h"));
    }
    if m > 0 && d == 0 {
        parts.push(format!("{m}m"));
    }
    if s > 0 && d == 0 && h == 0 {
        parts.push(format!("{s}s"));
    }
    parts.join(" ")
}

/// 千分位整数（同网页版 toLocaleString）。
pub fn int(n: i64) -> String {
    group_int(n as f64)
}

/// TTL 的显示：永不过期，或「3,600 s (1h)」。
pub fn ttl_text(ttl: i64) -> String {
    if ttl < 0 {
        return tr("redis.key.noExpire");
    }
    let mut s = format!("{} s", int(ttl));
    if ttl >= 60 {
        s.push_str(&format!(" ({})", short_duration(ttl)));
    }
    s
}

/// 逻辑库的短名：库号 0 写作 db0。
pub fn db_name(db: &str) -> String {
    format!("db{db}")
}

/// 库节点的显示名（DriverUi.label，docs/drivers.md §3）：「db0 · 1,204 键」；没有键数时只有「db0」。
/// 键数取节点的 count，没有时取 detail（服务端的千分位文字）。
pub fn db_label(node: &Value) -> Option<String> {
    if api::s(node, "kind") != "database" {
        return None;
    }
    let name = api::s(node, "name");
    let db = if name.is_empty() { node.get("ref").map(|r| api::s(r, "db")).unwrap_or("") } else { name };
    if db.is_empty() {
        return None;
    }
    let count = node.get("count").and_then(Value::as_i64).or_else(|| {
        let digits: String = api::s(node, "detail").chars().filter(|c| c.is_ascii_digit()).collect();
        let plain = api::s(node, "detail").chars().all(|c| c.is_ascii_digit() || c == ',' || c.is_whitespace());
        if digits.is_empty() || !plain {
            None
        } else {
            digits.parse().ok()
        }
    });
    Some(match count {
        Some(1) => tr("linux.redis.dbLabelOne").replace("{db}", db),
        Some(n) => tr("linux.redis.dbLabel").replace("{db}", db).replace("{n}", &int(n)),
        None => db_name(db),
    })
}
