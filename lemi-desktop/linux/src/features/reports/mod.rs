//! 报告（spec §16.7、§24.9，网页版 modules/reports）：侧栏报告列表、报告标签（阅读与编辑、引用块按保存时的快照显示、
//! 插入引用块）、空间内共享与公开链接、导出 HTML（核心 render.report_html）/ PDF（GtkPrintOperation 按页绘制）/ Markdown。

mod clamp;
mod export;
mod insert;
mod page;
mod panel;
mod print;
mod selftest;
mod share;

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use serde_json::Value;

use crate::app::selftest::{Env, Report};
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::tr;
use crate::trf;

pub use page::ReportPage;

/// 侧栏「报告」面板：当前工作空间的报告列表（跟随 `Topic::Current` 切换）。
pub struct Panel {
    pub root: gtk::Widget,
    /// 面板本体（闭包里只拿弱引用，这里持有它）
    #[allow(dead_code)]
    pub inner: Rc<panel::PanelView>,
}

impl Panel {
    pub fn new() -> Rc<Self> {
        let inner = panel::PanelView::new();
        Rc::new(Panel { root: inner.root.clone(), inner })
    }
}

/// 打开（或切到）报告标签（键 `report:<server>:<id>`）。
pub fn open(server: &str, id: &str, title: &str) {
    page::open(server, id, title, false);
}

/// 恢复上次打开的标签（kind = "report"）。
pub fn open_persisted(t: &Value) {
    let server = t.get("server").and_then(Value::as_str).filter(|s| !s.is_empty()).unwrap_or("local");
    let id = api::s(t, "id");
    if id.is_empty() {
        return;
    }
    page::open(server, id, api::s(t, "title"), false);
}

pub async fn selftest(rep: &mut Report, env: &Env) {
    selftest::run(rep, env).await;
}

// ---------- 报告变化的通知（侧栏列表与已打开的标签互相刷新，同网页版 lemi:report-changed） ----------

type ChangeFn = Rc<dyn Fn(&str, &str)>;

thread_local! {
    static LISTENERS: RefCell<Vec<(u64, ChangeFn)>> = const { RefCell::new(Vec::new()) };
    static NEXT: Cell<u64> = const { Cell::new(0) };
}

/// 订阅报告变化：回调参数为服务器与报告 ID（ID 为空表示列表变了）。
pub(crate) fn on_changed(f: impl Fn(&str, &str) + 'static) -> u64 {
    let id = NEXT.with(|n| {
        n.set(n.get() + 1);
        n.get()
    });
    LISTENERS.with(|l| l.borrow_mut().push((id, Rc::new(f))));
    id
}

pub(crate) fn off_changed(id: u64) {
    LISTENERS.with(|l| l.borrow_mut().retain(|(i, _)| *i != id));
}

/// 报告新建、改名、保存、删除、分享之后调用。
pub(crate) fn notify_changed(server: &str, id: &str) {
    let list: Vec<ChangeFn> = LISTENERS.with(|l| l.borrow().iter().map(|(_, f)| f.clone()).collect());
    for f in list {
        f(server, id);
    }
}

// ---------- 小工具 ----------

/// 当前用户在某个工作空间的角色等级（viewer 1 … owner 4）。
pub(crate) fn ws_rank(server: &str, ws: &str) -> i32 {
    ctx().server(server).and_then(|s| s.workspaces().into_iter().find(|w| w.id == ws)).map(|w| w.rank()).unwrap_or(0)
}

/// 当前登录用户的 ID。
pub(crate) fn my_user_id(server: &str) -> String {
    ctx().server(server).and_then(|s| s.user).map(|u| u.id).unwrap_or_default()
}

/// 报告的管理权限（分享、删除）：创建者或空间管理员。
pub(crate) fn can_manage(server: &str, report: &Value) -> bool {
    let ws = api::s(report, "workspace_id");
    api::s(report, "created_by") == my_user_id(server) || ws_rank(server, ws) >= 3
}

/// 相对时间（刚刚、3 分钟前……，一周以上显示日期），同网页版 formatRelative。
pub fn format_relative(ms: i64) -> String {
    if ms <= 0 {
        return String::new();
    }
    let now = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_millis() as i64).unwrap_or(0);
    let m = (now - ms) / 60000;
    if m < 1 {
        return tr("linux.reports.time.justNow");
    }
    if m < 60 {
        return trf!("linux.reports.time.minutes", n = m);
    }
    let h = m / 60;
    if h < 24 {
        return trf!("linux.reports.time.hours", n = h);
    }
    let d = h / 24;
    if d < 7 {
        return trf!("linux.reports.time.days", n = d);
    }
    format_date(ms)
}

/// 毫秒时间戳 → 年-月-日。
pub fn format_date(ms: i64) -> String {
    if ms <= 0 {
        return String::new();
    }
    gtk::glib::DateTime::from_unix_local(ms / 1000).ok().and_then(|d| d.format("%Y-%m-%d").ok()).map(|s| s.to_string()).unwrap_or_default()
}

/// 文件名里不能用的字符换成下划线（同网页版 safeName）。
pub(crate) fn safe_name(s: &str) -> String {
    let base = if s.trim().is_empty() { "report" } else { s.trim() };
    let mut out = String::new();
    let mut last_us = false;
    for c in base.chars() {
        if "\\/:*?\"<>|".contains(c) || c.is_control() {
            if !last_us {
                out.push('_');
            }
            last_us = true;
        } else {
            out.push(c);
            last_us = false;
        }
    }
    out.chars().take(80).collect()
}

/// 服务端返回的公开路径（`/share/reports/…`、`/invite/…`）补成完整地址。返回地址与「别人是否能打开」：
/// 远程服务器用它的地址；本机在对外服务开着时用对外服务的地址，否则只有路径（别人打不开）。
pub fn public_link(server: &str, url: &str, path: &str) -> (String, bool) {
    if url.starts_with("http://") || url.starts_with("https://") {
        return (url.to_string(), true);
    }
    let p = if path.is_empty() { url } else { path };
    if let Some(s) = ctx().server(server) {
        if !s.is_local() && !s.url.is_empty() {
            return (format!("{}{}", s.url.trim_end_matches('/'), p), true);
        }
    }
    let svc = ctx().service();
    let running = svc.get("running").and_then(Value::as_bool).unwrap_or_else(|| svc.get("enabled").and_then(Value::as_bool).unwrap_or(false));
    let base = svc
        .get("public_url")
        .and_then(Value::as_str)
        .filter(|s| !s.is_empty())
        .map(String::from)
        .or_else(|| svc.get("urls").and_then(Value::as_array).and_then(|a| a.first()).and_then(Value::as_str).map(String::from));
    match base {
        Some(b) if running => (format!("{}{}", b.trim_end_matches('/'), p), true),
        _ => (p.to_string(), false),
    }
}

/// 链接别人暂时打不开（本机没开对外服务）：一行警示，怎么办放在「i」里。公开链接与邀请链接共用。
pub fn local_link_warning() -> gtk::Box {
    use gtk::prelude::*;
    let row = crate::widgets::util::hbox(6);
    let ic = crate::core::icons::image("warning", 14);
    ic.add_css_class("lemi-warning");
    row.append(&ic);
    let l = crate::widgets::util::label(&tr("linux.reports.localLinkOff"));
    l.add_css_class("lemi-warning");
    crate::widgets::util::ellipsize(&l);
    row.append(&l);
    row.append(&crate::widgets::util::info_tip(&tr("linux.reports.localLinkHint")));
    row
}

/// 界面语言（导出 HTML 的 lang）。
pub(crate) fn ui_lang() -> &'static str {
    if crate::core::strings::is_zh() {
        "zh-CN"
    } else {
        "en"
    }
}
