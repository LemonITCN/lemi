//! 驱动专属界面的登记（docs/drivers.md §11.1；同网页版 lemi-console/src/drivers/registry.ts 里 registerDriverUI /
//! registerLanguage 与界面有关的部分）。每个驱动在 `features/drivers/<驱动>/` 里实现并在自己的 `register()` 里登记，
//! 主界面（对象树、表格、控制台、监控）按连接的驱动取用，没有登记的走通用实现（`hosts`：动作对话框、结构标签、
//! 文档结果视图……）。

pub mod elasticsearch;
pub mod hosts;
pub mod mongodb;
pub mod postgres;
pub mod redis;

use std::cell::RefCell;
use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::rc::Rc;

use serde_json::{Map, Value};

use crate::app::selftest::{Env, Report};
use crate::core::api;
use crate::core::model::Conn;

/// 菜单项（对象树节点、结果行的追加项）。
#[derive(Clone)]
pub struct MenuItem {
    pub label: String,
    /// 图标名（网页版图标集），可空；GTK 的弹出菜单（gio::Menu）不显示图标，保留与网页版、Windows 端一致
    #[allow(dead_code)]
    pub icon: &'static str,
    /// 危险动作（红色、放在最后一组）
    pub danger: bool,
    /// 能否点（例如没有写权限时置灰）
    pub sensitive: bool,
    pub run: Rc<dyn Fn()>,
}

impl MenuItem {
    pub fn new(label: &str, icon: &'static str, run: impl Fn() + 'static) -> Self {
        MenuItem { label: label.to_string(), icon, danger: false, sensitive: true, run: Rc::new(run) }
    }
}

/// 对象树节点的上下文（网页版 DriverNodeContext）。
#[derive(Clone)]
pub struct NodeCtx {
    pub server: String,
    pub conn: Conn,
    /// /nav 的节点原样数据（key、path、kind、name、ref、actions、group……）
    pub node: Value,
    /// 用户能写这个连接（不是只读连接、也不是只读成员）
    pub can_write: bool,
    /// 用户是连接管理者（契约字段，驱动按需使用）
    #[allow(dead_code)]
    pub can_manage: bool,
    /// 动作完成后刷新节点所在的层与节点的下一层
    pub refresh: Rc<dyn Fn()>,
}

impl NodeCtx {
    fn ref_str(&self, k: &str) -> String {
        self.node.get("ref").map(|r| api::s(r, k).to_string()).unwrap_or_default()
    }
    pub fn catalog(&self) -> String {
        self.ref_str("catalog")
    }
    pub fn db(&self) -> String {
        self.ref_str("db")
    }
    /// 节点对应的对象名（ref.table，没有时为节点名）
    pub fn table(&self) -> String {
        let t = self.ref_str("table");
        if t.is_empty() {
            api::s(&self.node, "name").to_string()
        } else {
            t
        }
    }
}

pub type DocFuture = Pin<Box<dyn Future<Output = Option<Value>>>>;

/// 表格与控制台结果行的上下文（网页版 DriverRowContext）。
#[derive(Clone)]
pub struct RowCtx {
    pub server: String,
    pub conn: Conn,
    pub catalog: String,
    pub db: String,
    pub table: String,
    /// 这一行：列名 → 单元格（服务端编码的原始值，不含未提交的修改）
    pub row: Map<String, Value>,
    /// 定位这一行的键列（结果的 editable.key）
    pub key_cols: Vec<String>,
    /// 结果可以编辑（用户有写权限、会话不是只读）
    pub editable: bool,
    /// 取这一行的整篇文档（控制台结果经 GET /sessions/{sid}/document?row=，表格里按单元格拼回；拿不到时为 None）
    pub full_document: Rc<dyn Fn() -> DocFuture>,
    /// 修改提交后重新加载结果
    pub reload: Rc<dyn Fn()>,
}

/// 结构标签的上下文（非关系库的集合 / 索引结构页）。
pub struct StructureCtx {
    pub server: String,
    pub conn: Conn,
    pub catalog: String,
    pub db: String,
    pub table: String,
    /// 打开时要显示的分区：fields / indexes / mapping / settings / stats（对应动作 design / indexes / mapping / settings / stats），
    /// 驱动页切换分区时写回这里（标签恢复保存的是它），驱动自己的分区名也可以
    pub section: RefCell<String>,
    /// 标签已经开着时又从对象树打开了某个分区：宿主调用驱动登记的回调切过去
    pub on_section: RefCell<Option<Rc<dyn Fn(&str)>>>,
    /// 有未提交的改动（标签显示改动圆点，关闭前确认）
    pub set_dirty: Rc<dyn Fn(bool)>,
    /// 结构改动执行成功后调用：宿主刷新对象树里这个对象的相关分组
    pub changed: Rc<dyn Fn()>,
}

/// 驱动数据视图的上下文（例如 Redis 键视图：table 为键名，db 为逻辑库号）。
pub struct DataViewCtx {
    pub server: String,
    pub conn: Conn,
    /// 契约字段（目前只有 PostgreSQL 有 catalog，没有驱动数据视图用到）
    #[allow(dead_code)]
    pub catalog: String,
    pub db: String,
    pub table: String,
    pub set_dirty: Rc<dyn Fn(bool)>,
    /// 智能体读视图状态（workspace_read_view）：驱动视图登记，参数为样例最多几行；返回的字段并进标签的状态
    pub read_state: RefCell<Option<Rc<dyn Fn(usize) -> Value>>>,
    /// 视图标题变了（例如键改名）
    pub set_title: Rc<dyn Fn(&str)>,
    /// 对象改名、删除后调用（参数为对象原来的名字）：宿主刷新对象树里它所在的层
    pub changed: Rc<dyn Fn(&str)>,
}

/// 监控面板的上下文（通用监控页里换成驱动面板的分区）。
pub struct MonitorPanelCtx {
    pub server: String,
    pub conn: Conn,
    /// GET /monitor 返回的分区元数据（id、title、kind、columns……）
    pub section: Value,
    pub can_manage: bool,
    pub prod: bool,
}

/// 管理动作对话框（POST /actions）的一个字段（网页版 lib/nav.ts 的 ActionField）。
#[derive(Clone, Debug, Default)]
pub struct ActionField {
    pub key: String,
    /// text / number / select / json / textarea
    pub kind: String,
    pub required: bool,
    pub options: Vec<String>,
    pub value: String,
    pub placeholder: String,
    /// json 字段：校验是合法 JSON 后按原文传（字段顺序有意义时，例如 MongoDB 的复合索引键）
    pub raw: bool,
    /// 标签的文案键（没有时用 explorer.actField.<key>）
    pub label: String,
}

impl ActionField {
    /// 通用的参数字段（同网页版 actionFields，参数约定见 docs/drivers.md §12.8）。
    pub fn generic(action: &str, node: &Value) -> Vec<ActionField> {
        let r = node.get("ref").cloned().unwrap_or(Value::Null);
        let name = if api::s(&r, "table").is_empty() { api::s(node, "name").to_string() } else { api::s(&r, "table").to_string() };
        let f = |key: &str, kind: &str, required: bool, value: &str, placeholder: &str, options: &[&str]| ActionField {
            key: key.into(),
            kind: kind.into(),
            required,
            value: value.into(),
            placeholder: placeholder.into(),
            options: options.iter().map(|s| s.to_string()).collect(),
            ..Default::default()
        };
        match action {
            "rename" => vec![f("new_name", "text", true, &name, "", &[])],
            "new_table" | "new_collection" | "create_database" => vec![f("name", "text", true, "", "", &[])],
            "new_index" => vec![f("name", "text", true, "", "", &[]), f("body", "json", false, "", "{\"age\": 1}", &[])],
            "new_key" => vec![
                f("name", "text", true, "", "", &[]),
                f("type", "select", false, "string", "", &["string", "hash", "list", "set", "zset", "stream"]),
                f("value", "textarea", false, "", "", &[]),
                f("ttl", "number", false, "", "-1", &[]),
            ],
            "ttl" => vec![f("ttl", "number", true, "", "-1", &[])],
            "delete_keys" => vec![f("pattern", "text", false, "", "user:*", &[])],
            _ => Vec::new(),
        }
    }

    /// 表单值转成 params（同网页版 actionParams）：数字字段转数字，JSON 字段解析（raw 时按原文传），空的可选字段不传。
    /// 必填为空或格式不对时返回 Err(字段键)。
    pub fn params(fields: &[ActionField], values: &HashMap<String, String>) -> Result<Value, String> {
        let mut o = Map::new();
        for f in fields {
            let text = values.get(&f.key).cloned().unwrap_or_default();
            let t = text.trim();
            if t.is_empty() {
                if f.required {
                    return Err(f.key.clone());
                }
                continue;
            }
            match f.kind.as_str() {
                "number" => {
                    let n: f64 = t.parse().map_err(|_| f.key.clone())?;
                    o.insert(f.key.clone(), serde_json::json!(n));
                }
                "json" => {
                    let v: Value = serde_json::from_str(t).map_err(|_| f.key.clone())?;
                    o.insert(f.key.clone(), if f.raw { Value::String(t.to_string()) } else { v });
                }
                "textarea" => {
                    o.insert(f.key.clone(), Value::String(text.clone()));
                }
                _ => {
                    o.insert(f.key.clone(), Value::String(t.to_string()));
                }
            }
        }
        Ok(Value::Object(o))
    }
}

type StructureFn = Rc<dyn Fn(Rc<StructureCtx>) -> gtk::Widget>;
type DataViewFn = Rc<dyn Fn(Rc<DataViewCtx>) -> gtk::Widget>;
type MonitorPanelFn = Rc<dyn Fn(Rc<MonitorPanelCtx>) -> gtk::Widget>;

/// 驱动专属界面（字段含义同网页版 DriverUI）。登记时用 `DriverUi { …, ..Default::default() }`，以后加字段不影响已有驱动。
#[derive(Default)]
pub struct DriverUi {
    /// 结构标签的内容（非关系库的索引 / 校验规则 / 映射页），替换通用的只读结构页
    pub structure: Option<StructureFn>,
    /// 对象树节点右键菜单的追加项（插在危险操作之前）
    pub menu: Option<Rc<dyn Fn(&NodeCtx) -> Vec<MenuItem>>>,
    /// 接管 /nav 动作词表里的动作（例如 Redis 的 new_key 用自己的对话框代替通用的参数表单）
    pub actions: HashMap<String, Rc<dyn Fn(&NodeCtx)>>,
    /// 表格与控制台结果行右键菜单的追加项（例如「编辑整篇文档」「复制为新文档」）
    pub row_menu: Option<Rc<dyn Fn(&RowCtx) -> Vec<MenuItem>>>,
    /// 通用管理动作对话框（POST /actions）的参数字段；返回 None 用通用字段（ActionField::generic）
    pub action_fields: Option<Rc<dyn Fn(&str, &Value) -> Option<Vec<ActionField>>>>,
    /// 对象树节点的显示名（返回 None 或空时显示 name），例如 Redis 的库节点 0 显示为「db0 · 1,204 键」；
    /// 控制台库下拉、备份选库也按它显示
    pub label: Option<Rc<dyn Fn(&Value) -> Option<String>>>,
    /// 表格标签整个换成驱动的视图（例如 Redis 的键视图）
    pub data_view: Option<DataViewFn>,
    /// 通用监控页里按分区 ID 换成驱动的面板（例如 Redis 的大键分析、慢日志）
    pub monitor_panels: HashMap<String, MonitorPanelFn>,
}

/// 查询语言的界面约定（网页版 LanguageSpec 里客户端用得到的部分；着色、切分、分类、格式化都在核心）。
#[derive(Clone)]
pub struct LanguageSpec {
    /// model = document 的结果区默认视图：table / json / tree（同网页版：mongo 为 json，其余为 table）
    pub doc_view: &'static str,
    /// 「在控制台打开 / 浏览」生成的查询（参数：对象名、表格页条件框的内容，可空）
    pub browse_template: Option<fn(&str, &str) -> String>,
    /// 执行前要用户确认的语句：返回确认的原因，不需要时为空串。控制台在任何环境都确认，与核心 lang.classify 的
    /// dangerous / confirm 合在一起（两边的清单不完全一致时宁可多问一次）；SQL 系语言不用它
    pub danger: Option<fn(&str) -> String>,
}

impl Default for LanguageSpec {
    fn default() -> Self {
        LanguageSpec { doc_view: "table", browse_template: None, danger: None }
    }
}

thread_local! {
    static SPECS: RefCell<HashMap<String, Rc<DriverUi>>> = RefCell::new(HashMap::new());
    static LANGS: RefCell<HashMap<String, Rc<LanguageSpec>>> = RefCell::new(HashMap::new());
}

pub fn register(driver: &str, spec: DriverUi) {
    SPECS.with(|s| s.borrow_mut().insert(driver.to_string(), Rc::new(spec)));
}

/// 驱动的专属界面（没有登记时为 None，走通用实现）。
pub fn get(driver: &str) -> Option<Rc<DriverUi>> {
    SPECS.with(|s| s.borrow().get(driver).cloned())
}

pub fn register_language(language: &str, spec: LanguageSpec) {
    LANGS.with(|s| s.borrow_mut().insert(language.to_string(), Rc::new(spec)));
}

/// 查询语言的界面约定（没有登记时为 None）。
pub fn language(language: &str) -> Option<Rc<LanguageSpec>> {
    LANGS.with(|s| s.borrow().get(language).cloned())
}

/// 对象树节点的显示名：驱动登记了 label 且返回非空时用它，否则用 name。
pub fn label_of(conn: &Conn, node: &Value) -> String {
    get(&conn.driver).and_then(|d| d.label.as_ref().and_then(|f| f(node))).filter(|s| !s.is_empty()).unwrap_or_else(|| api::s(node, "name").to_string())
}

/// 各驱动的界面在这里统一登记（主窗口建好前调用一次）。
pub fn register_all() {
    postgres::register();
    mongodb::register();
    redis::register();
    elasticsearch::register();
}

/// 自测：通用宿主与四种新库的样例页（写死的数据，不联网）。
pub async fn selftest(rep: &mut Report, env: &Env, want: impl Fn(&str) -> bool) {
    if want("generic") {
        hosts::selftest(rep, env).await;
    }
    if want("postgres") {
        postgres::selftest(rep, env).await;
    }
    if want("mongodb") {
        mongodb::selftest(rep, env).await;
    }
    if want("redis") {
        redis::selftest(rep, env).await;
    }
    if want("elasticsearch") {
        elasticsearch::selftest(rep, env).await;
    }
}
