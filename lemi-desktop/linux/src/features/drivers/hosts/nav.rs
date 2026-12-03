//! 通用对象树的规则（网页版 lib/nav.ts，docs/drivers.md §3）：数据模型判断、动作词表的分组与权限过滤、危险 / 管理 / 结构动作、
//! 文件夹对象数与「加载更多」的合并、复制名称、库的显示名与控制台标题。对象树、动作对话框、控制台、表格页与结构标签共用。

use serde_json::{json, Value};

use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::Conn;
use crate::core::{strings, tr};

/// 数据模型：relational | document | keyvalue | search（驱动描述还没取到时按关系库）。
pub fn model_of(server: &str, conn: &Conn) -> String {
    match ctx().driver(server, &conn.driver) {
        Some(d) if !d.model.is_empty() => d.model,
        Some(d) if !d.category.is_empty() && matches!(d.category.as_str(), "relational" | "document" | "keyvalue" | "search") => d.category,
        _ => "relational".into(),
    }
}

pub fn is_relational(server: &str, conn: &Conn) -> bool {
    model_of(server, conn) == "relational"
}

/// 查询语言：sql:mysql | sql:sqlite | sql:postgres | mongo | redis | es。
pub fn language_of(server: &str, conn: &Conn) -> String {
    ctx().driver(server, &conn.driver).map(|d| d.language()).unwrap_or_else(|| format!("sql:{}", conn.driver))
}

/// SQL 系查询语言（生产库危险语句确认、SQL 专属功能）。
pub fn is_sql(language: &str) -> bool {
    language.starts_with("sql")
}

/// 有 catalog 层（PostgreSQL：catalog 是数据库，库是模式）。
pub fn has_catalogs(server: &str, conn: &Conn) -> bool {
    ctx().driver(server, &conn.driver).map(|d| d.levels.get("catalog").and_then(Value::as_str).map(|s| !s.is_empty()).unwrap_or(false)).unwrap_or(false)
}

/// 关系库旧对象树就有的节点类型：菜单与双击沿用原来的写法（PostgreSQL 另有的物化视图、分区、序列等按动作词表出菜单）。
pub const LEGACY_KINDS: [&str; 8] = ["database", "folder", "table", "view", "procedure", "function", "trigger", "event"];

pub fn legacy(server: &str, conn: &Conn, node: &Value) -> bool {
    is_relational(server, conn) && LEGACY_KINDS.contains(&api::s(node, "kind"))
}

/// 右键菜单的分组与顺序（组间加分隔线）；不在这里的词（关系库专用的 erd、dump、run_sql_file）忽略。
pub const ACTION_GROUPS: [&[&str]; 8] = [
    &["data", "console", "ddl"],
    &["design", "indexes", "mapping", "settings", "stats"],
    &["export", "import"],
    &["new_table", "new_collection", "new_key", "new_index", "create_database"],
    &["rename", "ttl"],
    &["monitor", "users", "backup"],
    &["copy_name", "refresh"],
    &["truncate", "delete_keys", "flush", "drop", "drop_database"],
];

/// 危险动作：要输入对象名二次确认。
pub const DANGER_ACTIONS: [&str; 5] = ["drop", "truncate", "flush", "delete_keys", "drop_database"];

/// 走 POST /connections/{cid}/actions（先预览、后执行）的管理动作。
pub const ADMIN_ACTIONS: [&str; 12] = ["new_table", "new_collection", "new_key", "new_index", "create_database", "rename", "ttl", "truncate", "delete_keys", "flush", "drop", "drop_database"];

pub fn is_danger(a: &str) -> bool {
    DANGER_ACTIONS.contains(&a)
}

pub fn is_admin(a: &str) -> bool {
    ADMIN_ACTIONS.contains(&a)
}

/// 查看结构的动作 → 结构标签定位到的分区。
pub fn structure_section(a: &str) -> Option<&'static str> {
    match a {
        "design" => Some("fields"),
        "indexes" => Some("indexes"),
        "mapping" => Some("mapping"),
        "settings" => Some("settings"),
        "stats" => Some("stats"),
        _ => None,
    }
}

/// 要写权限的动作（只读连接、只读成员看不到）。
pub fn needs_write(a: &str) -> bool {
    is_admin(a) || a == "import"
}

/// 节点右键菜单的动作分组：只留认识的词并按分组排好；没有写权限时去掉写操作，不是连接管理者时去掉账号。
pub fn menu_groups(node: &Value, can_write: bool, can_manage: bool) -> Vec<Vec<&'static str>> {
    let have: Vec<&str> = api::arr(node, "actions").iter().filter_map(Value::as_str).collect();
    let mut out = Vec::new();
    for g in ACTION_GROUPS {
        let list: Vec<&'static str> = g.iter().copied().filter(|a| have.contains(a) && (can_write || !needs_write(a)) && (can_manage || *a != "users")).collect();
        if !list.is_empty() {
            out.push(list);
        }
    }
    out
}

/// 动作的菜单文字（网页版 explorer.act.<动作>）。
pub fn action_label(a: &str) -> String {
    let k = format!("explorer.act.{a}");
    if strings::has(&k) {
        tr(&k)
    } else {
        a.to_string()
    }
}

/// 容器节点（catalog、库、分组文件夹）：名称过滤不作用在它们上面。
pub fn is_container(node: &Value) -> bool {
    matches!(api::s(node, "kind"), "catalog" | "database" | "folder")
}

/// 文件夹节点的对象数：count，或者没扫完时 detail 里的「37+」。
pub fn folder_count(node: &Value) -> Option<i64> {
    if let Some(n) = node.get("count").and_then(Value::as_i64) {
        return Some(n);
    }
    let d = api::s(node, "detail").trim();
    let d = d.strip_suffix('+').unwrap_or(d);
    if d.is_empty() || !d.chars().next().map(|c| c.is_ascii_digit()).unwrap_or(false) || !d.chars().all(|c| c.is_ascii_digit() || c == ',') {
        return None;
    }
    d.replace(',', "").parse().ok()
}

/// 「加载更多」时把下一页并进这一层（网页版 mergeNodes）：同一个键的节点只留一个。分页扫描的文件夹（Redis 键前缀）
/// 会在后面的页里再次出现，它的对象数按各页累加：还有下一页时写成「N+」，扫描完毕后为准确的 count。
/// 返回 (合并后的已有节点, 新增节点)。
pub fn merge_nodes(cur: &[Value], next: &[Value], more: bool) -> (Vec<Value>, Vec<Value>) {
    let mut out: Vec<Value> = cur.to_vec();
    let mut added: Vec<Value> = Vec::new();
    for n in next {
        let key = api::s(n, "key");
        if let Some(i) = out.iter().position(|o| api::s(o, "key") == key) {
            let old = &out[i];
            if api::s(old, "kind") != "folder" || api::s(n, "kind") != "folder" {
                continue;
            }
            let (Some(a), Some(b)) = (folder_count(old), folder_count(n)) else { continue };
            let mut o = old.clone();
            if let Some(m) = o.as_object_mut() {
                if more {
                    m.remove("count");
                    m.insert("detail".into(), json!(format!("{}+", a + b)));
                } else {
                    m.insert("count".into(), json!(a + b));
                    m.insert("detail".into(), json!(""));
                }
            }
            out[i] = o;
            continue;
        }
        if added.iter().any(|o| api::s(o, "key") == key) {
            continue;
        }
        added.push(n.clone());
    }
    (out, added)
}

/// 复制名称：对象用完整名（ref.table，Redis 键为完整键名），库与文件夹用 name。
pub fn copy_name_of(node: &Value) -> String {
    let t = node.get("ref").map(|r| api::s(r, "table").to_string()).unwrap_or_default();
    if t.is_empty() {
        api::s(node, "name").to_string()
    } else {
        t
    }
}

/// 节点 ref 里的一项（catalog / db / table / type）。
pub fn ref_of(node: &Value, key: &str) -> String {
    node.get("ref").map(|r| api::s(r, key).to_string()).unwrap_or_default()
}

/// 节点对应的对象名（ref.table，没有时为节点名）。
pub fn object_of(node: &Value) -> String {
    copy_name_of(node)
}

/// 库（第二级）的显示名：控制台的库下拉、标签标题等不在对象树里的地方用，规则同节点显示名（Redis 的 0 显示为 db0）。
pub fn db_label(conn: &Conn, db: &str) -> String {
    if db.is_empty() {
        return String::new();
    }
    let n = json!({"key": db, "path": [db], "kind": "database", "name": db, "icon": "database", "expandable": true, "actions": [], "ref": {"db": db, "type": "database"}});
    super::super::label_of(conn, &n)
}

/// 控制台标签的标题：连接名 · [catalog.]库（SQLite 的 main 与搜索库固定的 _ 不写）。
pub fn console_title(server: &str, conn: &Conn, catalog: &str, db: &str) -> String {
    let hide_db = db.is_empty() || (conn.driver == "sqlite" && db == "main") || (model_of(server, conn) == "search" && db == "_");
    let place = if hide_db {
        catalog.to_string()
    } else if catalog.is_empty() {
        db_label(conn, db)
    } else {
        format!("{catalog}.{}", db_label(conn, db))
    };
    if place.is_empty() {
        conn.name.clone()
    } else {
        format!("{} · {place}", conn.name)
    }
}
