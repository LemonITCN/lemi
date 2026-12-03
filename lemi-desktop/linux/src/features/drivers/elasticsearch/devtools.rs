//! es 语言（Kibana Dev Tools 格式）在界面上的约定（同网页版 drivers/elasticsearch/devtools.ts）：
//! 请求行解析、执行前需要确认的请求（dangerOf）、表格页「在控制台打开」生成的 _search 请求（browseRequest）。
//! 着色、切分、格式化、分类都在核心（lang.*），这里只放 LanguageSpec 要的两个函数。

use super::ojson::{self, Node};

pub const METHODS: [&str; 6] = ["GET", "POST", "PUT", "DELETE", "HEAD", "PATCH"];

/// 一条请求的请求行。
#[derive(Debug, Default, PartialEq)]
pub struct ParsedRequest {
    pub method: String,
    /// 路径（不含查询串，原样）
    pub path: String,
    /// 查询串（不含 ?）
    pub query: String,
    /// 路径按 / 分开并解码的各段（去掉空段）
    pub segments: Vec<String>,
    /// 请求行之后的全部文本
    pub body: String,
}

/// 百分号解码（按 UTF-8）；不合法时原样返回。
fn safe_decode(s: &str) -> String {
    if !s.contains('%') {
        return s.to_string();
    }
    let b = s.as_bytes();
    let mut out = Vec::with_capacity(b.len());
    let mut i = 0;
    while i < b.len() {
        if b[i] == b'%' {
            let hex = s.get(i + 1..i + 3).and_then(|h| u8::from_str_radix(h, 16).ok());
            match hex {
                Some(v) => {
                    out.push(v);
                    i += 3;
                }
                None => return s.to_string(),
            }
        } else {
            out.push(b[i]);
            i += 1;
        }
    }
    String::from_utf8(out).unwrap_or_else(|_| s.to_string())
}

/// 预览文本（服务端生成的请求）在界面上的显示：请求行查询串里被编码的占位符（%3C读取时%3E）还原成 <读取时>。
/// 只用于显示，不改别的编码（路径里的 %2F 等原样）。
pub fn display_statement(s: &str) -> String {
    let (first, rest) = match s.find('\n') {
        Some(i) => (&s[..i], &s[i..]),
        None => (s, ""),
    };
    let Some(q) = first.find('?') else { return s.to_string() };
    let (head, query) = first.split_at(q);
    let mut out = String::from(head);
    let mut tail = query;
    while let Some(i) = tail.find("%3C") {
        let Some(j) = tail[i..].find("%3E") else { break };
        let span = &tail[i..i + j + 3];
        out.push_str(&tail[..i]);
        out.push_str(&safe_decode(span));
        tail = &tail[i + j + 3..];
    }
    out.push_str(tail);
    out.push_str(rest);
    out
}

/// 解析一条请求的请求行；第一行不是「方法 路径」时返回 None。
pub fn parse_request(text: &str) -> Option<ParsedRequest> {
    let (first, body) = match text.find('\n') {
        Some(nl) => (&text[..nl], &text[nl + 1..]),
        None => (text, ""),
    };
    let first = first.trim_end_matches('\r').trim();
    let mut it = first.split_whitespace();
    let method = it.next()?.to_ascii_uppercase();
    if !METHODS.contains(&method.as_str()) {
        return None;
    }
    let mut raw = it.next().unwrap_or("");
    if raw.starts_with('#') || raw.starts_with("//") {
        raw = "";
    }
    let (path, query) = match raw.find('?') {
        Some(q) => (&raw[..q], &raw[q + 1..]),
        None => (raw, ""),
    };
    Some(ParsedRequest {
        method,
        path: path.to_string(),
        query: query.to_string(),
        segments: path.split('/').filter(|s| !s.is_empty()).map(safe_decode).collect(),
        body: body.to_string(),
    })
}

/// 路径各段：开头不以 _ 开头的是索引表达式，第一个以 _ 开头的是接口（7.x 的 _xpack/security/… 按 _security/… 处理）。
pub fn split_path(segments: &[String]) -> (String, Vec<String>) {
    let mut segs: Vec<String> = segments.to_vec();
    if segs.len() > 1 && segs[0] == "_xpack" {
        let mut v = vec![format!("_{}", segs[1])];
        v.extend(segs[2..].iter().cloned());
        segs = v;
    }
    if !segs.is_empty() && (!segs[0].starts_with('_') || segs[0] == "_all") {
        let index = segs.remove(0);
        return (index, segs);
    }
    (String::new(), segs)
}

/// 需要用户确认的请求（任何环境）：删除索引 / 数据流 / 模板 / 别名、按条件删除、关闭索引、改集群设置、安全与快照的写操作。
/// 返回（类别, 目标）；类别为空表示不需要确认。类别对应文案 `es.danger.<类别>`。
pub fn danger_of(text: &str) -> (&'static str, String) {
    let none = ("", String::new());
    let Some(p) = parse_request(text) else { return none };
    let method = p.method.as_str();
    if method == "GET" || method == "HEAD" {
        return none;
    }
    let (index, api) = split_path(&p.segments);
    let a0 = api.first().map(String::as_str).unwrap_or("");
    let a1 = api.get(1).map(String::as_str).unwrap_or("");
    // 安全：ES 的 _security，OpenSearch 的 _plugins/_security、_opendistro/_security（查询类的 POST 除外）
    let sec = a0 == "_security" || ((a0 == "_plugins" || a0 == "_opendistro") && a1 == "_security");
    if sec {
        let read_post = method == "POST" && api.iter().any(|s| s == "_query" || s == "_has_privileges");
        return if read_post { none } else { ("security", api.join("/")) };
    }
    if a0 == "_snapshot" {
        return ("snapshot", api[1..].join("/"));
    }
    if method == "PUT" && a0 == "_cluster" && a1 == "settings" {
        return ("cluster_settings", String::new());
    }
    if method == "DELETE" {
        if !index.is_empty() && api.is_empty() && p.segments.len() == 1 {
            return ("delete_index", index);
        }
        if !index.is_empty() && (a0 == "_alias" || a0 == "_aliases") {
            return ("delete_alias", if a1.is_empty() { index } else { a1.to_string() });
        }
        if index.is_empty() && a0 == "_data_stream" && !a1.is_empty() {
            return ("delete_datastream", a1.to_string());
        }
        if index.is_empty() && matches!(a0, "_index_template" | "_component_template" | "_template") && !a1.is_empty() {
            return ("delete_template", a1.to_string());
        }
    }
    if (method == "POST" || method == "PUT") && api.iter().any(|s| s == "_delete_by_query") {
        return ("delete_by_query", if index.is_empty() { "*".into() } else { index });
    }
    if method == "POST" && a0 == "_close" {
        return ("close_index", index);
    }
    none
}

/// LanguageSpec.danger：执行前要确认的原因（按界面语言），不需要时为空串。
pub fn danger_text(stmt: &str) -> String {
    let (kind, target) = danger_of(stmt);
    if kind.is_empty() {
        return String::new();
    }
    let target = if target.is_empty() { "*".to_string() } else { target };
    crate::trf!(&format!("es.danger.{kind}"), target = target)
}

/// 字符串 → JSON 字符串原文（带引号与转义）。
fn quote(s: &str) -> String {
    serde_json::to_string(s).unwrap_or_else(|_| "\"\"".into())
}

/// LanguageSpec.browse_template：表格页的筛选条件转成一条 _search 请求。
/// 以 { 开头按 Query DSL（只有 query 一个键时取它），否则按 query_string；条件原文的字段顺序与数字不变。
pub fn browse_request(table: &str, filter: &str) -> String {
    let f = filter.trim();
    let query: Node = if f.starts_with('{') {
        match ojson::parse(f) {
            Some(n) => match &n {
                Node::Obj(e) if e.len() == 1 && ojson::unquote(&e[0].0).as_deref() == Some("query") => e[0].1.clone(),
                _ => n,
            },
            None => return format!("GET {table}/_search\n{{\n  \"query\": {f}\n}}"),
        }
    } else if !f.is_empty() {
        Node::Obj(vec![(quote("query_string"), Node::Obj(vec![(quote("query"), Node::Lit(quote(f)))]))])
    } else {
        Node::Obj(vec![(quote("match_all"), Node::Obj(Vec::new()))])
    };
    let body = Node::Obj(vec![(quote("query"), query), (quote("size"), Node::Lit("100".into()))]);
    format!("GET {table}/_search\n{}", ojson::pretty(&body, ""))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn danger() {
        assert_eq!(danger_of("DELETE books"), ("delete_index", "books".into()));
        assert_eq!(danger_of("delete /books/"), ("delete_index", "books".into()));
        assert_eq!(danger_of("DELETE books/_doc/1").0, "");
        assert_eq!(danger_of("POST books/_delete_by_query\n{\"query\":{\"match_all\":{}}}"), ("delete_by_query", "books".into()));
        assert_eq!(danger_of("POST _delete_by_query").1, "*");
        assert_eq!(danger_of("DELETE _index_template/logs"), ("delete_template", "logs".into()));
        assert_eq!(danger_of("DELETE _data_stream/logs-app"), ("delete_datastream", "logs-app".into()));
        assert_eq!(danger_of("DELETE books/_alias/books-read"), ("delete_alias", "books-read".into()));
        assert_eq!(danger_of("POST books/_close"), ("close_index", "books".into()));
        assert_eq!(danger_of("PUT _cluster/settings\n{}").0, "cluster_settings");
        assert_eq!(danger_of("POST _security/_query/api_key").0, "");
        assert_eq!(danger_of("PUT _xpack/security/user/x").0, "security");
        assert_eq!(danger_of("GET books/_search").0, "");
        assert_eq!(danger_of("PUT _snapshot/repo/snap1").1, "repo/snap1");
    }

    #[test]
    fn display() {
        let s = "POST books/_update/b%2F1?if_primary_term=%3C%E8%AF%BB%E5%8F%96%E6%97%B6%3E&if_seq_no=%3C%E8%AF%BB%E5%8F%96%E6%97%B6%3E&refresh=wait_for\n{\"doc\":{}}";
        assert_eq!(display_statement(s), "POST books/_update/b%2F1?if_primary_term=<读取时>&if_seq_no=<读取时>&refresh=wait_for\n{\"doc\":{}}");
        assert_eq!(display_statement("GET a"), "GET a");
    }

    #[test]
    fn browse() {
        assert_eq!(browse_request("books", ""), "GET books/_search\n{\n  \"query\": {\n    \"match_all\": {}\n  },\n  \"size\": 100\n}");
        assert_eq!(
            browse_request("books", "status:paid"),
            "GET books/_search\n{\n  \"query\": {\n    \"query_string\": {\n      \"query\": \"status:paid\"\n    }\n  },\n  \"size\": 100\n}"
        );
        assert_eq!(browse_request("b", "{\"query\": {\"term\": {\"z\": 1, \"a\": 2}}}"), "GET b/_search\n{\n  \"query\": {\n    \"term\": {\n      \"z\": 1,\n      \"a\": 2\n    }\n  },\n  \"size\": 100\n}");
        assert_eq!(browse_request("b", "{bad"), "GET b/_search\n{\n  \"query\": {bad\n}");
    }
}
