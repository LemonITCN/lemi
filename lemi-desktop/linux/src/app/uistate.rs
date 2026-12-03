//! 界面自己的状态：窗口大小、侧栏宽度、面板开合存在客户端设置的 `ui.linux`（各端自由内容，§9.6）；
//! 打开的标签按「服务器/工作空间」存在 `tabs`（`restore_tabs` 时启动后恢复）。

use std::rc::Rc;

use serde::{Deserialize, Serialize};
use serde_json::{json, Map, Value};

use super::MainWindow;
use crate::core::ctx::ctx;

#[derive(Clone, Debug, Deserialize, Serialize)]
#[serde(default)]
pub struct UiState {
    pub width: i32,
    pub height: i32,
    pub maximized: bool,
    pub left_width: i32,
    pub ai_width: i32,
    pub ai_open: bool,
    pub sidebar_open: bool,
    /// 开着对外服务第一次关窗时问过并记住了
    pub close_asked: bool,
}

impl Default for UiState {
    fn default() -> Self {
        UiState { width: 1280, height: 820, maximized: false, left_width: 280, ai_width: 420, ai_open: false, sidebar_open: true, close_asked: false }
    }
}

pub fn load() -> UiState {
    serde_json::from_value(ctx().setting("ui.linux")).unwrap_or_default()
}

pub fn save(st: &UiState) {
    ctx().update_settings(json!({"ui": {"linux": st}}));
}

/// 保存打开的标签：按「服务器/工作空间」分组（找不到工作空间的放在「服务器/」下）。
pub fn save_tabs(tabs: &[Value]) {
    let mut groups: Map<String, Value> = Map::new();
    // 先把之前存过的组清空（值为 null 删掉该键）
    if let Some(old) = ctx().setting("tabs").as_object() {
        for k in old.keys() {
            groups.insert(k.clone(), Value::Null);
        }
    }
    for t in tabs {
        let server = t.get("server").and_then(Value::as_str).unwrap_or("local").to_string();
        let conn = t.get("connection_id").and_then(Value::as_str).unwrap_or("");
        let ws = ctx().conn_workspace(&server, conn).unwrap_or_default();
        let key = format!("{server}/{ws}");
        let entry = groups.entry(key).or_insert(Value::Null);
        if !entry.is_array() {
            *entry = Value::Array(Vec::new());
        }
        if let Some(a) = entry.as_array_mut() {
            a.push(t.clone());
        }
    }
    ctx().update_settings(json!({"tabs": groups}));
}

/// 启动后恢复上次打开的标签（客户端设置 restore_tabs）。
pub fn restore_tabs(_m: &Rc<MainWindow>) {
    if !ctx().setting_bool("restore_tabs", true) {
        return;
    }
    let tabs = ctx().setting("tabs");
    let Some(groups) = tabs.as_object() else { return };
    for list in groups.values() {
        for t in list.as_array().into_iter().flatten() {
            crate::features::open_persisted(t);
        }
    }
}
