//! Redis：键视图、新建键、按模式删除、清空库、设置过期时间、大键分析与慢日志面板、库显示名、查询语言约定
//! （docs/drivers/redis.md §15，同网页版 lemi-console/src/drivers/redis/index.ts 的 registerLanguage / registerDriverUI）。
//!
//! - 表格标签整个换成键视图（keyview.rs）：上方键信息，下方按类型编辑（string / hash / list / set / zset / stream / ReJSON）。
//! - 对象树：库节点显示「db0 · 1,204 键」；new_key、delete_keys、flush、ttl 用专用对话框（actions.rs）。
//! - 监控：bigkeys 与 slow 两个分区换成专用面板（monitor.rs）。
//! - 查询语言 redis：结果默认表格；执行前确认（命令表里必须确认的与只有危险提示的命令）；「浏览」生成 TYPE <键>。

mod actions;
mod groups;
mod json_editor;
mod jsonedit;
mod keyview;
mod model;
mod monitor;
mod parts;
mod selftest;
mod string_editor;
mod style;

use std::collections::HashMap;
use std::rc::Rc;

use serde_json::Value;

use super::{ActionField, DriverUi, LanguageSpec, MonitorPanelCtx, NodeCtx};
use crate::app::selftest::{Env, Report};
use crate::core::api;

/// 通用管理动作对话框的字段（专用对话框接管之外的情况，例如宿主没有接线专用对话框时）：新建键的类型加上 ReJSON-RL，
/// 文件夹的按模式删除预填它的键模式。其余用通用字段。
fn action_fields(action: &str, node: &Value) -> Option<Vec<ActionField>> {
    match action {
        "new_key" => {
            let mut f = ActionField::generic(action, node);
            if let Some(t) = f.iter_mut().find(|x| x.key == "type") {
                t.options = model::NEW_KEY_TYPES.iter().map(|s| s.to_string()).collect();
            }
            Some(f)
        }
        "delete_keys" => {
            let mut f = ActionField::generic(action, node);
            if api::s(node, "kind") == "folder" {
                if let Some(p) = f.iter_mut().find(|x| x.key == "pattern") {
                    p.value = node.get("ref").map(|r| api::s(r, "table").to_string()).unwrap_or_default();
                }
            }
            Some(f)
        }
        _ => None,
    }
}

/// 登记驱动界面与查询语言（启动时由 features::drivers::register_all 调用）。
pub fn register() {
    let mut acts: HashMap<String, Rc<dyn Fn(&NodeCtx)>> = HashMap::new();
    acts.insert("new_key".into(), Rc::new(actions::new_key));
    acts.insert("delete_keys".into(), Rc::new(actions::delete_keys));
    acts.insert("flush".into(), Rc::new(actions::flush));
    acts.insert("ttl".into(), Rc::new(actions::ttl));
    let mut panels: HashMap<String, Rc<dyn Fn(Rc<MonitorPanelCtx>) -> gtk::Widget>> = HashMap::new();
    panels.insert("bigkeys".into(), Rc::new(monitor::bigkeys_panel));
    panels.insert("slow".into(), Rc::new(monitor::slowlog_panel));
    super::register(
        "redis",
        DriverUi {
            label: Some(Rc::new(|n: &Value| model::db_label(n))),
            data_view: Some(Rc::new(keyview::build)),
            actions: acts,
            action_fields: Some(Rc::new(action_fields)),
            monitor_panels: panels,
            ..Default::default()
        },
    );
    super::register_language("redis", LanguageSpec { doc_view: "table", browse_template: Some(model::browse_template), danger: Some(model::danger_reason) });
}

/// 自测：写死数据的样例页（不联网）；设置了 LEMI_SELFTEST_REDIS 时另连真实服务器。
pub async fn selftest(rep: &mut Report, env: &Env) {
    selftest::run(rep, env).await;
}
