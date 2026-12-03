//! 保留原文的 JSON：分词、校验与缩进（同网页版 devtools.ts 的 tokenize / parseValues / prettyNode）。
//! 字段顺序与数字原文都不变（serde_json 的对象按键排序、大整数会丢精度，用户写的条件原样保留时用这里）。

/// 一个 JSON 值：对象（键为带引号的原文）、数组或字面量（字符串带引号的原文、数字、true / false / null）。
#[derive(Clone, Debug)]
pub enum Node {
    Obj(Vec<(String, Node)>),
    Arr(Vec<Node>),
    Lit(String),
}

#[derive(Debug)]
enum Tok {
    /// 标点 { } [ ] : ,
    P(char),
    /// 字符串（带引号的原文）
    S(String),
    /// 数字、true、false、null
    L(String),
}

fn tokenize(src: &str) -> Option<Vec<Tok>> {
    let b = src.as_bytes();
    let mut out = Vec::new();
    let mut i = 0;
    while i < b.len() {
        let c = b[i];
        match c {
            b' ' | b'\t' | b'\n' | b'\r' => i += 1,
            b'{' | b'}' | b'[' | b']' | b':' | b',' => {
                out.push(Tok::P(c as char));
                i += 1;
            }
            b'"' => {
                let mut j = i + 1;
                loop {
                    if j >= b.len() {
                        return None;
                    }
                    match b[j] {
                        b'\\' => j += 2,
                        b'"' => break,
                        b'\n' => return None,
                        _ => j += 1,
                    }
                }
                if j >= b.len() {
                    return None;
                }
                out.push(Tok::S(src[i..=j].to_string()));
                i = j + 1;
            }
            _ => {
                let rest = &src[i..];
                let n = literal_len(rest)?;
                out.push(Tok::L(rest[..n].to_string()));
                i += n;
            }
        }
    }
    Some(out)
}

/// 字面量的长度：-?(0|[1-9]\d*)(\.\d+)?([eE][+-]?\d+)? 或 true / false / null。
fn literal_len(s: &str) -> Option<usize> {
    for w in ["true", "false", "null"] {
        if s.starts_with(w) {
            return Some(w.len());
        }
    }
    let b = s.as_bytes();
    let mut i = 0;
    if b.first() == Some(&b'-') {
        i += 1;
    }
    let digits = |from: usize| b[from..].iter().take_while(|c| c.is_ascii_digit()).count();
    match b.get(i) {
        Some(b'0') => i += 1,
        Some(c) if c.is_ascii_digit() => i += digits(i),
        _ => return None,
    }
    if b.get(i) == Some(&b'.') {
        let n = digits(i + 1);
        if n == 0 {
            return None;
        }
        i += 1 + n;
    }
    if matches!(b.get(i), Some(b'e') | Some(b'E')) {
        let mut j = i + 1;
        if matches!(b.get(j), Some(b'+') | Some(b'-')) {
            j += 1;
        }
        let n = digits(j);
        if n == 0 {
            return None;
        }
        i = j + n;
    }
    Some(i)
}

/// 把一段文本解析成若干个 JSON 值；不是合法 JSON 时返回 None。
pub fn parse_values(src: &str) -> Option<Vec<Node>> {
    let toks = tokenize(src)?;
    let mut i = 0;
    let mut out = Vec::new();
    while i < toks.len() {
        out.push(value(&toks, &mut i)?);
    }
    Some(out)
}

/// 解析恰好一个 JSON 值。
pub fn parse(src: &str) -> Option<Node> {
    let mut v = parse_values(src)?;
    if v.len() == 1 {
        v.pop()
    } else {
        None
    }
}

fn value(toks: &[Tok], i: &mut usize) -> Option<Node> {
    match toks.get(*i)? {
        Tok::S(s) | Tok::L(s) => {
            *i += 1;
            Some(Node::Lit(s.clone()))
        }
        Tok::P('{') => {
            *i += 1;
            let mut e = Vec::new();
            if matches!(toks.get(*i), Some(Tok::P('}'))) {
                *i += 1;
                return Some(Node::Obj(e));
            }
            loop {
                let Some(Tok::S(key)) = toks.get(*i) else { return None };
                *i += 1;
                if !matches!(toks.get(*i), Some(Tok::P(':'))) {
                    return None;
                }
                *i += 1;
                let v = value(toks, i)?;
                e.push((key.clone(), v));
                match toks.get(*i) {
                    Some(Tok::P(',')) => *i += 1,
                    Some(Tok::P('}')) => {
                        *i += 1;
                        return Some(Node::Obj(e));
                    }
                    _ => return None,
                }
            }
        }
        Tok::P('[') => {
            *i += 1;
            let mut e = Vec::new();
            if matches!(toks.get(*i), Some(Tok::P(']'))) {
                *i += 1;
                return Some(Node::Arr(e));
            }
            loop {
                e.push(value(toks, i)?);
                match toks.get(*i) {
                    Some(Tok::P(',')) => *i += 1,
                    Some(Tok::P(']')) => {
                        *i += 1;
                        return Some(Node::Arr(e));
                    }
                    _ => return None,
                }
            }
        }
        Tok::P(_) => None,
    }
}

/// 与 JSON.stringify(v, null, 2) 相同的缩进风格，字符串与数字保留原文；`indent` 为当前行的缩进。
pub fn pretty(n: &Node, indent: &str) -> String {
    match n {
        Node::Lit(s) => s.clone(),
        Node::Arr(e) => {
            if e.is_empty() {
                return "[]".into();
            }
            let inner = format!("{indent}  ");
            let items: Vec<String> = e.iter().map(|x| format!("{inner}{}", pretty(x, &inner))).collect();
            format!("[\n{}\n{indent}]", items.join(",\n"))
        }
        Node::Obj(e) => {
            if e.is_empty() {
                return "{}".into();
            }
            let inner = format!("{indent}  ");
            let items: Vec<String> = e.iter().map(|(k, v)| format!("{inner}{k}: {}", pretty(v, &inner))).collect();
            format!("{{\n{}\n{indent}}}", items.join(",\n"))
        }
    }
}

/// 带引号的字符串原文 → 文字。
pub fn unquote(raw: &str) -> Option<String> {
    serde_json::from_str::<String>(raw).ok()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn keeps_order_and_numbers() {
        let n = parse(r#"{"b": 1, "a": [12345678901234567890, 1.50, "x"], "c": {}}"#).unwrap();
        assert_eq!(pretty(&n, ""), "{\n  \"b\": 1,\n  \"a\": [\n    12345678901234567890,\n    1.50,\n    \"x\"\n  ],\n  \"c\": {}\n}");
        assert!(parse("{\"a\": }").is_none());
        assert!(parse("[1,]").is_none());
        assert!(parse("01").is_none());
        assert_eq!(parse_values("{} []").map(|v| v.len()), Some(2));
    }
}
