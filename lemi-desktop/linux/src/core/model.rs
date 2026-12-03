//! 界面用到的数据结构（字段与 spec / desktop.md 一致；不认识的字段忽略，缺的字段取默认值）。

use serde::{Deserialize, Serialize};
use serde_json::Value;

#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct ServerUser {
    pub id: String,
    pub username: String,
    pub display_name: String,
    pub is_admin: bool,
}

#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct ServiceInfo {
    pub enabled: bool,
    pub listen: String,
    pub urls: Vec<String>,
}

/// 对象树最上一级：本机（id `local`）或远程 Lemi 服务器（§3、§4.4）。
#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct Server {
    pub id: String,
    pub kind: String,
    pub name: String,
    pub url: String,
    pub color: String,
    /// 状态序号（desktop.md §4.4）：事件与快照按它取新
    pub seq: i64,
    pub state: String,
    /// auth_required 时的登录阶段：""（弹登录框）/ totp / totp_setup / must_change_password
    pub stage: String,
    pub error: String,
    /// error 时：tls_untrusted / version_unsupported / bad_request；offline 时 server_offline
    pub error_code: String,
    pub error_extra: Value,
    pub version: String,
    pub user: Option<ServerUser>,
    pub bootstrap: Value,
    pub service: ServiceInfo,
    /// 最近登录用的用户名（登录框预填）
    pub username: String,
    /// 明文 http 且不是本机 / 内网地址
    pub insecure: bool,
}

impl Server {
    pub fn is_local(&self) -> bool {
        self.id == "local" || self.kind == "local"
    }

    pub fn connected(&self) -> bool {
        self.state == "connected"
    }

    pub fn workspaces(&self) -> Vec<Workspace> {
        self.bootstrap
            .get("workspaces")
            .and_then(|w| serde_json::from_value::<Vec<Workspace>>(w.clone()).ok())
            .unwrap_or_default()
    }

    /// bootstrap 里的系统开关（例如 allow_ai_full_access）。
    pub fn system_flag(&self, key: &str) -> bool {
        self.bootstrap.get("system").and_then(|s| s.get(key)).and_then(Value::as_bool).unwrap_or(false)
    }

    pub fn display_name(&self) -> String {
        if self.is_local() && self.name.is_empty() {
            crate::core::strings::tr("server.local")
        } else {
            self.name.clone()
        }
    }
}

#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct Workspace {
    pub id: String,
    pub name: String,
    pub description: String,
    pub my_role: String,
    pub created_at: i64,
}

impl Workspace {
    pub fn rank(&self) -> i32 {
        role_rank(&self.my_role)
    }
}

pub fn role_rank(r: &str) -> i32 {
    match r {
        "viewer" => 1,
        "member" => 2,
        "admin" => 3,
        "owner" => 4,
        _ => 0,
    }
}

/// 驱动连接表单、存储目标与通知渠道的通用字段描述。
#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct FormField {
    pub key: String,
    pub label: String,
    pub label_en: String,
    #[serde(rename = "type")]
    pub kind: String,
    pub group: String,
    pub required: bool,
    pub secret: bool,
    pub default: Value,
    pub placeholder: String,
    pub help: String,
    pub help_en: String,
    pub options: Vec<Value>,
    pub show_if: Option<serde_json::Map<String, Value>>,
}

impl FormField {
    pub fn label(&self) -> String {
        if !crate::core::strings::is_zh() && !self.label_en.is_empty() {
            self.label_en.clone()
        } else {
            self.label.clone()
        }
    }

    pub fn help(&self) -> String {
        if !crate::core::strings::is_zh() && !self.help_en.is_empty() {
            self.help_en.clone()
        } else {
            self.help.clone()
        }
    }

    /// 选项统一成 (值, 文字)：可以是字符串，也可以是 {value, label}。
    pub fn options(&self) -> Vec<(String, String)> {
        self.options
            .iter()
            .map(|o| match o {
                Value::String(s) => (s.clone(), s.clone()),
                _ => {
                    let v = o.get("value").map(value_text).unwrap_or_default();
                    let mut l = o.get("label").and_then(Value::as_str).unwrap_or(&v).to_string();
                    if !crate::core::strings::is_zh() {
                        if let Some(e) = o.get("label_en").and_then(Value::as_str) {
                            l = e.to_string();
                        }
                    }
                    (v, l)
                }
            })
            .collect()
    }
}

pub fn value_text(v: &Value) -> String {
    match v {
        Value::Null => String::new(),
        Value::String(s) => s.clone(),
        other => other.to_string(),
    }
}

#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct ConsoleInfo {
    pub language: String,
    pub split: bool,
    pub explain: bool,
    pub transactions: bool,
    pub example: String,
}

#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct DriverInfo {
    pub id: String,
    pub name: String,
    pub category: String,
    pub model: String,
    pub query_language: String,
    pub default_port: i64,
    pub file_based: bool,
    pub form: Vec<FormField>,
    pub capabilities: Vec<String>,
    pub network: bool,
    pub console: Option<ConsoleInfo>,
    pub levels: Value,
    pub levels_en: Value,
    pub icon: String,
}

impl DriverInfo {
    pub fn has_cap(&self, cap: &str) -> bool {
        self.capabilities.iter().any(|c| c == cap)
    }

    pub fn language(&self) -> String {
        if let Some(c) = &self.console {
            if !c.language.is_empty() {
                return c.language.clone();
            }
        }
        if !self.query_language.is_empty() {
            return self.query_language.clone();
        }
        format!("sql:{}", self.id)
    }
}

/// 数据库连接（spec §7，与网页版 stores/conns.ts 的 Conn 一致）。
#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct Conn {
    pub id: String,
    pub workspace_id: String,
    pub name: String,
    pub driver: String,
    pub color: String,
    pub folder: String,
    pub env: String,
    pub read_only: bool,
    pub ai_level: String,
    pub ai_allow: Vec<String>,
    pub notes: String,
    pub access: String,
    pub params: Value,
    pub network: Value,
    pub secrets_set: Vec<String>,
    /// 本机文件连接（desktop.md §5.3）：只在本机界面可用
    pub local_only: bool,
    pub created_at: i64,
    pub updated_at: i64,
}

impl Conn {
    pub fn is_prod(&self) -> bool {
        self.env == "prod"
    }

    pub fn can_write(&self) -> bool {
        !self.read_only && self.access != "read"
    }

    pub fn can_manage(&self) -> bool {
        self.access == "manage"
    }

    /// 方言：mysql / sqlite / postgres …（取驱动 ID）。
    pub fn dialect(&self) -> &str {
        &self.driver
    }

    pub fn default_db(&self) -> String {
        if self.driver == "sqlite" {
            return "main".into();
        }
        self.params.get("database").and_then(Value::as_str).unwrap_or("").to_string()
    }
}

/// 结果集的列（spec §8.5）。
#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct ResultColumn {
    pub name: String,
    #[serde(rename = "type")]
    pub type_name: String,
    pub kind: String,
    pub nullable: Option<bool>,
    pub table: String,
    pub db: String,
    pub origin: String,
    pub pk: bool,
}

impl ResultColumn {
    pub fn origin_name(&self) -> &str {
        if self.origin.is_empty() {
            &self.name
        } else {
            &self.origin
        }
    }

    pub fn numeric(&self) -> bool {
        matches!(self.kind.as_str(), "int" | "decimal" | "float" | "bit" | "year" | "bool")
    }
}

/// 单条语句的执行结果（spec §8.5 / drivers.md §4）。
#[derive(Clone, Debug, Default, Deserialize, Serialize)]
#[serde(default)]
pub struct QueryResult {
    pub statement: String,
    pub kind: String,
    pub model: String,
    pub columns: Vec<ResultColumn>,
    pub rows: Vec<Vec<Value>>,
    pub has_more: bool,
    pub doc: Value,
    pub text: String,
    pub affected: i64,
    pub last_insert_id: i64,
    pub duration_ms: i64,
    pub error: String,
    pub class: Value,
    pub editable: Value,
}

impl QueryResult {
    pub fn editable_ok(&self) -> bool {
        self.editable.get("ok").and_then(Value::as_bool).unwrap_or(false)
    }
    pub fn editable_reason(&self) -> String {
        self.editable.get("reason").and_then(Value::as_str).unwrap_or("").to_string()
    }
    pub fn editable_key(&self) -> Vec<String> {
        self.editable
            .get("key")
            .and_then(Value::as_array)
            .map(|a| a.iter().filter_map(|x| x.as_str().map(String::from)).collect())
            .unwrap_or_default()
    }
}
