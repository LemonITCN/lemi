//! 控制台执行前要用户确认的语句（LanguageSpec.danger，任何环境都确认；网页版 drivers/mongodb/danger.ts 与 format.ts 的分词）：
//! 删库、删集合、删索引、无条件的批量删改、删用户与角色、终止操作、主节点退位、锁写入、改名时覆盖目标集合，
//! 以及 runCommand / adminCommand 里的同类命令。只看记号（字符串、注释里的字样不算）；服务端的分类（mshell）照样会检查，
//! 这里只是执行前的确认。

use crate::core::tr;

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Kind {
    Str,
    Regex,
    Num,
    Word,
    Op,
    Comment,
}

#[derive(Clone, Debug, PartialEq)]
pub struct Tok {
    pub t: Kind,
    pub s: String,
}

const OPS3: [&str; 5] = ["===", "!==", ">>>", "...", "**="];
const OPS2: [&str; 19] = ["==", "!=", "<=", ">=", "&&", "||", "??", "?.", "=>", "++", "--", "**", "+=", "-=", "*=", "/=", "%=", "<<", ">>"];

/// 标识符或数字的字符（含 $ 与非 ASCII 字符，同 split.ts 的 isWordChar）。
fn is_word_char(c: char) -> bool {
    c == '_' || c == '$' || c.is_ascii_alphanumeric() || (c as u32) >= 0x80
}

/// 跳过以 t[i] 为引号的字符串；单、双引号不跨行（未闭合时停在行尾），模板字符串可以跨行。返回结束位置。
fn skip_quoted(t: &[char], mut i: usize) -> usize {
    let q = t[i];
    let n = t.len();
    i += 1;
    while i < n {
        let c = t[i];
        if c == '\\' && i + 1 < n {
            i += 2;
            continue;
        }
        if c == q {
            return i + 1;
        }
        if c == '\n' && q != '`' {
            return i;
        }
        i += 1;
    }
    n
}

/// 跳过以 t[i] 为 / 的正则字面量（含字符组与标志），不跨行；不是完整的正则时返回 None。
fn skip_regex(t: &[char], i: usize) -> Option<usize> {
    let n = t.len();
    let mut j = i + 1;
    if j >= n || t[j] == '\n' || t[j] == '*' || t[j] == '/' {
        return None;
    }
    let mut in_class = false;
    while j < n {
        let c = t[j];
        if c == '\n' {
            return None;
        }
        if c == '\\' && j + 1 < n {
            if t[j + 1] == '\n' {
                return None;
            }
            j += 2;
            continue;
        }
        if c == '[' {
            in_class = true;
        } else if c == ']' {
            in_class = false;
        } else if c == '/' && !in_class {
            j += 1;
            while j < n && is_word_char(t[j]) && (t[j] as u32) < 0x80 {
                j += 1;
            }
            return Some(j);
        }
        j += 1;
    }
    None
}

/// 分词（不含空白）；遇到没闭合的字符串、块注释、正则时返回 None。
pub fn tokenize(text: &str) -> Option<Vec<Tok>> {
    let t: Vec<char> = text.chars().collect();
    let n = t.len();
    let s = |a: usize, b: usize| -> String { t[a..b.min(n)].iter().collect() };
    let mut out = Vec::new();
    let mut i = 0;
    let mut prev_value = false;
    while i < n {
        let c = t[i];
        if matches!(c, ' ' | '\t' | '\r' | '\n' | '\u{c}' | '\u{b}') {
            i += 1;
            continue;
        }
        let next = t.get(i + 1).copied().unwrap_or('\0');
        if c == '/' && next == '/' {
            let end = (i..n).find(|&k| t[k] == '\n').unwrap_or(n);
            out.push(Tok { t: Kind::Comment, s: s(i, end) });
            i = end;
            continue;
        }
        if c == '/' && next == '*' {
            let end = (i + 2..n.saturating_sub(1)).find(|&k| t[k] == '*' && t[k + 1] == '/')?;
            out.push(Tok { t: Kind::Comment, s: s(i, end + 2) });
            i = end + 2;
            continue;
        }
        if c == '"' || c == '\'' || c == '`' {
            let j = skip_quoted(&t, i);
            if j > n || t[j - 1] != c || j == i + 1 {
                return None;
            }
            out.push(Tok { t: Kind::Str, s: s(i, j) });
            i = j;
            prev_value = true;
            continue;
        }
        if c == '/' && !prev_value {
            let j = skip_regex(&t, i)?;
            out.push(Tok { t: Kind::Regex, s: s(i, j) });
            i = j;
            prev_value = true;
            continue;
        }
        if is_word_char(c) || (c == '.' && next.is_ascii_digit()) {
            let mut j = i + 1;
            if c.is_ascii_digit() || c == '.' {
                // 数字：含小数点与指数（1e-5）
                let hex = |j: usize| {
                    let p: String = t[i..j].iter().collect();
                    p.starts_with("0x") || p.starts_with("0X")
                };
                while j < n && (is_word_char(t[j]) || t[j] == '.' || ((t[j] == '-' || t[j] == '+') && (t[j - 1] == 'e' || t[j - 1] == 'E') && !hex(j))) {
                    j += 1;
                }
                out.push(Tok { t: Kind::Num, s: s(i, j) });
            } else {
                while j < n && is_word_char(t[j]) {
                    j += 1;
                }
                out.push(Tok { t: Kind::Word, s: s(i, j) });
            }
            i = j;
            prev_value = true;
            continue;
        }
        let three = s(i, i + 3);
        let two = s(i, i + 2);
        let after_two = t.get(i + 2).copied().unwrap_or('\0');
        let op = if OPS3.contains(&three.as_str()) {
            three
        } else if OPS2.contains(&two.as_str()) && !(two == "?." && after_two.is_ascii_digit()) {
            two
        } else {
            c.to_string()
        };
        i += op.chars().count();
        prev_value = op == ")" || op == "]" || op == "}";
        out.push(Tok { t: Kind::Op, s: op });
    }
    Some(out)
}

/// 返回危险类别（文案键 mongodb.danger.<类别>），不危险时为空串。
pub fn danger_of(stmt: &str) -> &'static str {
    let Some(toks) = tokenize(stmt) else { return "" };
    let list: Vec<Tok> = toks.into_iter().filter(|x| x.t != Kind::Comment).collect();
    let is_op = |k: Option<&Tok>, s: &str| k.map(|x| x.t == Kind::Op && x.s == s).unwrap_or(false);
    let word = |k: Option<&Tok>| k.filter(|x| x.t == Kind::Word).map(|x| x.s.clone()).unwrap_or_default();
    // i 处是 ( 时，第一个参数是不是空对象或没有参数
    let empty_first_arg = |i: usize| is_op(list.get(i + 1), ")") || (is_op(list.get(i + 1), "{") && is_op(list.get(i + 2), "}"));
    // i 处是 ( 时，第一个参数对象的第一个键
    let first_key = |i: usize| -> String {
        if !is_op(list.get(i + 1), "{") {
            return String::new();
        }
        match list.get(i + 2) {
            Some(k) if k.t == Kind::Word => k.s.clone(),
            Some(k) if k.t == Kind::Str && k.s.chars().count() >= 2 => {
                let cs: Vec<char> = k.s.chars().collect();
                cs[1..cs.len() - 1].iter().collect()
            }
            _ => String::new(),
        }
    };
    let mut i = 1;
    while i + 1 < list.len() {
        if !is_op(list.get(i - 1), ".") || !is_op(list.get(i + 1), "(") {
            i += 1;
            continue;
        }
        let m = word(list.get(i));
        let owner = if i >= 2 { word(list.get(i - 2)) } else { String::new() };
        match m.as_str() {
            "dropDatabase" => return "dropDatabase",
            "drop" => return "drop",
            "dropIndex" | "dropIndexes" => return "dropIndex",
            "deleteMany" | "remove" if empty_first_arg(i + 1) => return "deleteAll",
            "updateMany" if empty_first_arg(i + 1) => return "updateAll",
            "dropUser" | "dropAllUsers" => return "dropUser",
            "dropRole" | "dropAllRoles" => return "dropRole",
            "killOp" => return "killOp",
            "fsyncLock" => return "fsyncLock",
            "stepDown" if owner == "rs" => return "stepDown",
            "renameCollection" => {
                // renameCollection(新名, true)：覆盖已有的目标集合
                let mut depth = 0i32;
                for j in i + 1..list.len() {
                    let x = &list[j];
                    if x.t == Kind::Op && (x.s == "(" || x.s == "[" || x.s == "{") {
                        depth += 1;
                    } else if x.t == Kind::Op && (x.s == ")" || x.s == "]" || x.s == "}") {
                        depth -= 1;
                        if depth == 0 {
                            break;
                        }
                    } else if depth == 1 && is_op(Some(x), ",") && word(list.get(j + 1)) == "true" {
                        return "renameDrop";
                    }
                }
            }
            "runCommand" | "adminCommand" => {
                let cat = match first_key(i + 1).as_str() {
                    "dropDatabase" => "dropDatabase",
                    "drop" => "drop",
                    "dropIndexes" | "deleteIndexes" => "dropIndex",
                    "dropUser" | "dropAllUsersFromDatabase" => "dropUser",
                    "dropRole" | "dropAllRolesFromDatabase" => "dropRole",
                    "killOp" => "killOp",
                    "replSetStepDown" => "stepDown",
                    "fsync" => "fsync",
                    "delete" => "deleteDocs",
                    "renameCollection" => "renameCmd",
                    _ => "",
                };
                if !cat.is_empty() {
                    return cat;
                }
            }
            _ => {}
        }
        i += 1;
    }
    ""
}

/// LanguageSpec.danger：要确认时返回原因（界面语言），不需要时为空串。
pub fn reason(stmt: &str) -> String {
    match danger_of(stmt) {
        "" => String::new(),
        d => tr(&format!("mongodb.danger.{d}")),
    }
}
