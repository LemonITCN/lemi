//! MongoDB（驱动 mongodb，查询语言 mongo；网页版 src/drivers/mongodb 的 index.ts 与 ui.ts，docs/drivers/mongodb.md §7.3）：
//! - 语言 mongo：文档结果默认 JSON 视图、「浏览」生成 db.<集合>.find(<条件>)、执行前要确认的语句（danger.rs）；
//! - 表格与控制台结果的行菜单：编辑（只读时查看）整篇文档、复制为新文档（doc_editor.rs）；
//! - 集合节点的菜单：用 JSON 新增文档；
//! - 结构页（structure.rs）：字段类型分布、索引、校验规则与级别动作、集合选项，改完先经 /designer 预览命令再执行；
//! - 接管新建库、新建集合（create.rs）；通用管理动作对话框的参数（新建索引的键按 JSON 原文传，复合索引的键顺序有意义）。
//!
//! 字段顺序：整篇文档、索引键要保序。客户端的 serde_json 已开 preserve_order（对象按收到的顺序保存与写出）；
//! 取数仍走 file.api_to_file 读响应原文（net.rs，数字原文也不变），JSON 用保序的语法树（ojson.rs），发送前的键顺序检查在
//! preserve_order 下总是通过。

mod create;
mod danger;
mod doc_editor;
mod net;
pub mod ojson;
mod selftest;
mod structure;

use std::collections::HashMap;
use std::rc::Rc;

use serde_json::{json, Value};

use super::{ActionField, DriverUi, LanguageSpec, MenuItem, NodeCtx, RowCtx};
use crate::app::selftest::{Env, Report};
use crate::core::{api, tr};
use doc_editor::Mode;

pub const DRIVER: &str = "mongodb";

/// 库方法名（这些名字的集合不能写成 db.<名字>，同网页版 lang.ts 的 DB_METHODS）。
const DB_METHODS: [&str; 42] = [
    "getCollection", "getSiblingDB", "getCollectionNames", "getCollectionInfos", "stats", "getName", "version", "serverStatus", "hostInfo", "serverBuildInfo",
    "serverCmdLineOpts", "hello", "currentOp", "getProfilingStatus", "getLogComponents", "aggregate", "getUsers", "getUser", "getRoles", "getRole",
    "createCollection", "createView", "dropDatabase", "createUser", "updateUser", "changeUserPassword", "grantRolesToUser", "revokeRolesFromUser", "dropUser",
    "createRole", "updateRole", "grantPrivilegesToRole", "revokePrivilegesFromRole", "grantRolesToRole", "revokeRolesFromRole", "dropRole", "killOp",
    "setProfilingLevel", "fsyncLock", "fsyncUnlock", "runCommand", "adminCommand",
];

/// 集合在 shell 里的写法：合法标识符且不与库方法重名时用 db.<集合>，否则 db.getCollection("…")（同网页版 collRef）。
pub fn coll_ref(name: &str) -> String {
    let mut cs = name.chars();
    let ident = matches!(cs.next(), Some(c) if c.is_ascii_alphabetic() || c == '_' || c == '$') && cs.all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '$');
    if ident && !DB_METHODS.contains(&name) {
        format!("db.{name}")
    } else {
        format!("db.getCollection({})", ojson::quote(name))
    }
}

/// 只读的代码显示（将执行的命令、只读的选项）：不显示行号、光标与当前行高亮，长行折行。
fn read_only_view(ed: &crate::widgets::sql_editor::SqlEditor) {
    use gtk::prelude::*;
    use sourceview5::prelude::*;
    ed.set_line_numbers_fixed(false);
    ed.view.set_highlight_current_line(false);
    ed.view.set_cursor_visible(false);
    ed.view.set_wrap_mode(gtk::WrapMode::WordChar);
}

/// 表格页「在控制台打开」的查询（filter 为表格页的过滤器原文）。
fn browse_template(table: &str, filter: &str) -> String {
    let f = filter.trim();
    format!("{}.find({})", coll_ref(table), if f.is_empty() { "{}" } else { f })
}

/// 登记驱动界面与查询语言（启动时由 features::drivers::register_all 调用）。
pub fn register() {
    super::register_language("mongo", LanguageSpec { doc_view: "json", browse_template: Some(browse_template), danger: Some(danger::reason) });
    let mut actions: HashMap<String, Rc<dyn Fn(&NodeCtx)>> = HashMap::new();
    for action in ["create_database", "new_collection"] {
        actions.insert(
            action.to_string(),
            Rc::new(move |ctx: &NodeCtx| {
                let refresh = ctx.refresh.clone();
                create::open(create::Target::of(ctx), action, Rc::new(move || refresh()));
            }),
        );
    }
    super::register(
        DRIVER,
        DriverUi {
            structure: Some(Rc::new(structure::StructurePage::widget)),
            menu: Some(Rc::new(node_menu)),
            actions,
            row_menu: Some(Rc::new(row_menu)),
            action_fields: Some(Rc::new(action_fields)),
            ..Default::default()
        },
    );
}

/// 表格与控制台结果的行菜单：来自某个集合、有 _id 的行可以编辑（只读时查看）整篇文档、复制为新文档；
/// 不对应集合的结果（聚合等）或没有 _id 的行只能查看结果里的整篇文档。保存后重新加载结果。
fn row_menu(ctx: &RowCtx) -> Vec<MenuItem> {
    let key = ctx.row.get("_id").filter(|v| !ojson::is_none_cell(v)).map(|v| json!({"_id": v}));
    let target = doc_editor::Target { server: ctx.server.clone(), conn: ctx.conn.clone(), catalog: ctx.catalog.clone(), db: ctx.db.clone(), table: ctx.table.clone() };
    let item = |label: String, icon: &'static str, mode: Mode| {
        let (t, key, full, reload) = (target.clone(), key.clone(), ctx.full_document.clone(), ctx.reload.clone());
        MenuItem::new(&label, icon, move || {
            let reload = reload.clone();
            doc_editor::open(t.clone(), mode, key.clone(), Some(full.clone()), Rc::new(move || reload()));
        })
    };
    if ctx.table.is_empty() || key.is_none() || !ctx.editable {
        return vec![item(tr("mongodb.doc.view"), "code", Mode::View)];
    }
    vec![item(tr("mongodb.doc.edit"), "code", Mode::Edit), item(tr("mongodb.doc.copy"), "duplicate", Mode::Copy)]
}

/// 集合节点的菜单：用 JSON 新增文档（可写连接上的非系统集合）。
fn node_menu(ctx: &NodeCtx) -> Vec<MenuItem> {
    let n = &ctx.node;
    let table = n.get("ref").map(|r| api::s(r, "table").to_string()).unwrap_or_default();
    if !ctx.can_write || api::s(n, "kind") != "collection" || api::b(n, "system") || table.is_empty() {
        return Vec::new();
    }
    let t = doc_editor::Target { server: ctx.server.clone(), conn: ctx.conn.clone(), catalog: ctx.catalog(), db: ctx.db(), table };
    let refresh = ctx.refresh.clone();
    vec![MenuItem::new(&tr("mongodb.doc.insert"), "new-page", move || {
        let r = refresh.clone();
        doc_editor::open(t.clone(), Mode::Insert, None, None, Rc::new(move || r()));
    })]
}

/// 通用管理动作对话框的参数（与服务端 PlanAction 的约定一致，同网页版 mongoActionFields）；其余动作用通用字段。
fn action_fields(action: &str, _node: &Value) -> Option<Vec<ActionField>> {
    let f = |key: &str, kind: &str, required: bool, label: &str, placeholder: &str, raw: bool| ActionField {
        key: key.into(),
        kind: kind.into(),
        required,
        label: label.into(),
        placeholder: placeholder.into(),
        raw,
        ..Default::default()
    };
    match action {
        "create_database" => Some(vec![f("name", "text", true, "", "", false), f("collection", "text", true, "mongodb.act.collection", "", false)]),
        "new_collection" => Some(vec![
            f("name", "text", true, "", "", false),
            f("options", "json", false, "mongodb.act.options", r#"{"capped": true, "size": 1048576}"#, true),
        ]),
        "new_index" => Some(vec![
            f("body", "json", true, "mongodb.act.indexKeys", r#"{"age": 1}"#, true),
            f("name", "text", false, "mongodb.act.indexName", "", false),
        ]),
        _ => None,
    }
}

/// 自测：写死数据的样例页（不联网）；设置了 LEMI_SELFTEST_MONGO 时另外连真实的 MongoDB 核对接口。
pub async fn selftest(rep: &mut Report, env: &Env) {
    selftest::run(rep, env).await;
}
