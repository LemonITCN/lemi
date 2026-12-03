//! 备份：计划、运行记录（实时进度、下载、校验、还原）、存储目标、还原记录；mysqldump 工具页。
//! 功能与网页版 modules/backup 一一对应（接口用法照抄），界面按 GNOME 原生应用重新设计：
//!
//! - `page`：「备份」标签（概览统计 + 计划 / 运行记录 / 存储目标 / 还原记录四个分区）；
//! - `plans`：按连接分组的计划列表、新建 / 编辑计划对话框（`schedule` 是执行时间的编辑控件）；
//! - `runs`：运行记录、备份详情（下载经核心 `file.download`、校验、删除）；`restore`：还原向导与还原记录；
//! - `targets`：存储目标卡片、编辑对话框（SFTP 主机指纹确认、百度网盘扫码授权）与设置窗口里的同名页；
//! - `tools`：设置 → 实例管理 → mysqldump 工具；`live`：`backup_progress` 实时进度与进度条；`tz`：计划可选的时区清单。
//!
//! 界面不铺解释性文字：说明一律放进「i」气泡（`util::info_tip`），界面上只留状态、空状态、错误与结果。

mod live;
mod page;
mod plans;
mod restore;
mod runs;
mod schedule;
mod selfcheck;
mod targets;
mod tools;
mod tz;

use std::cell::RefCell;
use std::collections::HashMap;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::selftest::{Env, Report};
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::{role_rank, Conn};
use crate::core::{strings, tr};
use crate::trf;
use crate::widgets::util;

/// 打开（或切到）某工作空间的「备份」标签。`section`：plans / runs / targets / restores（空为默认页）；
/// `conn`：只看这个连接（对象树「备份计划」）。
pub fn open_view(server: &str, ws: &str, section: &str, conn: Option<&str>) {
    page::open(server, ws, section, conn);
}

/// 对象树「立即备份」：该连接只有一个计划时直接运行并切到运行记录；多个时打开它的计划列表；
/// 没有计划时管理员打开新建计划，其他人提示没有计划。
pub fn run_now(server: &str, ws: &str, conn: &Conn) {
    let scope = Scope::new(server, ws);
    let conn = conn.clone();
    glib::spawn_future_local(async move {
        let r = api::get_q(&scope.server, &scope.path("/plans"), json!({"connection": conn.id})).await;
        let plans = match r {
            Ok(v) => api::arr(&v, "plans").to_vec(),
            Err(e) => {
                util::toast_error(&e.text());
                return;
            }
        };
        if plans.len() == 1 {
            let id = api::s(&plans[0], "id").to_string();
            match api::post(&scope.server, &scope.path(&format!("/plans/{}/run", api::enc(&id))), json!({})).await {
                Ok(run) => {
                    live::seed(&scope.server, &run);
                    util::toast_ok(&tr("backup.started"));
                    page::open(&scope.server, &scope.ws, "runs", Some(&conn.id));
                }
                Err(e) => util::toast_error(&e.text()),
            }
        } else if plans.len() > 1 {
            page::open(&scope.server, &scope.ws, "plans", Some(&conn.id));
        } else if scope.at_least("admin") {
            page::open(&scope.server, &scope.ws, "plans", Some(&conn.id));
            let (s2, w2) = (scope.server.clone(), scope.ws.clone());
            let on_saved: Rc<dyn Fn()> = Rc::new(move || {
                if let Some(p) = page::find(&s2, &w2) {
                    p.schedule_reload(0);
                }
            });
            plans::open_editor(&scope, None, Some(conn.id.clone()), Some(on_saved));
        } else {
            util::toast_info(&tr("backup.noPlanForConn"));
        }
    });
}

/// 设置 → 当前空间 → 存储目标。
pub fn targets_page() -> gtk::Widget {
    targets::settings_page()
}

/// 设置 → 实例管理 → mysqldump 工具。
pub fn tools_page() -> gtk::Widget {
    tools::page()
}

/// 恢复上次打开的标签（`persist()` 的内容，kind = "backups"）。
pub fn open_persisted(t: &Value) {
    let server = match api::s(t, "server") {
        "" => "local".to_string(),
        s => s.to_string(),
    };
    let mut ws = api::s(t, "ws").to_string();
    if ws.is_empty() {
        match ctx().current_workspace() {
            Some((s, w)) if s.id == server => ws = w.id,
            _ => return,
        }
    }
    page::open(&server, &ws, api::s(t, "section"), None);
}

pub async fn selftest(rep: &mut Report, env: &Env) {
    selfcheck::run(rep, env).await;
}

// ---------- 共用：作用域与权限 ----------

/// 某台服务器上的某个工作空间：接口路径与权限都按它算（备份的一切都在工作空间之下）。
#[derive(Clone, Debug)]
pub(crate) struct Scope {
    pub server: String,
    pub ws: String,
}

impl Scope {
    pub fn new(server: &str, ws: &str) -> Self {
        Scope { server: server.to_string(), ws: ws.to_string() }
    }

    /// `/workspaces/{ws}/backups` 下的接口路径。
    pub fn path(&self, sub: &str) -> String {
        format!("/workspaces/{}/backups{sub}", api::enc(&self.ws))
    }

    /// 我在这个空间的角色等级（viewer 1 / member 2 / admin 3 / owner 4）。
    pub fn rank(&self) -> i32 {
        ctx().server(&self.server).and_then(|s| s.workspaces().into_iter().find(|w| w.id == self.ws)).map(|w| w.rank()).unwrap_or(0)
    }

    pub fn at_least(&self, role: &str) -> bool {
        self.rank() >= role_rank(role)
    }

    /// 实例管理员（本地目录类存储目标、mysqldump 工具）。
    pub fn instance_admin(&self) -> bool {
        ctx().server(&self.server).and_then(|s| s.user).map(|u| u.is_admin).unwrap_or(false)
    }

    pub fn ws_name(&self) -> String {
        ctx().server(&self.server).and_then(|s| s.workspaces().into_iter().find(|w| w.id == self.ws)).map(|w| w.name).unwrap_or_default()
    }

    /// 这个空间的连接（已缓存的直接用，没有时读一次）。
    pub async fn conns(&self) -> Vec<Conn> {
        if let Some(l) = ctx().conns_cached(&self.server, &self.ws) {
            return l.conns.clone();
        }
        match ctx().load_conns(&self.server, &self.ws).await {
            Ok(l) => l.conns.clone(),
            Err(_) => Vec::new(),
        }
    }

    pub fn conns_cached(&self) -> Vec<Conn> {
        ctx().conns_cached(&self.server, &self.ws).map(|l| l.conns.clone()).unwrap_or_default()
    }
}

/// 并发发出一个 GET（几个接口一起读时用），等待返回的句柄得到结果。
pub(crate) fn fetch(server: &str, path: String, query: Option<Value>) -> glib::JoinHandle<crate::core::rpc::RpcResult> {
    let server = server.to_string();
    glib::spawn_future_local(async move {
        match query {
            Some(q) => api::get_q(&server, &path, q).await,
            None => api::get(&server, &path).await,
        }
    })
}

/// 等待 `fetch` 的结果。
pub(crate) async fn fetched(h: glib::JoinHandle<crate::core::rpc::RpcResult>) -> crate::core::rpc::RpcResult {
    h.await.unwrap_or_else(|_| Err(crate::core::rpc::RpcError::canceled()))
}

// ---------- 共用：驱动的备份方式 ----------

thread_local! {
    /// 服务器 → 驱动 ID → 备份方式（`GET /drivers` 的 methods；有方式的驱动才能建计划）
    static METHODS: RefCell<HashMap<String, Rc<HashMap<String, Vec<String>>>>> = RefCell::new(HashMap::new());
}

/// 各驱动的备份方式（同网页版 `conns.driver(id).methods`）。
pub(crate) async fn driver_methods(server: &str) -> Rc<HashMap<String, Vec<String>>> {
    if let Some(m) = METHODS.with(|m| m.borrow().get(server).cloned()) {
        return m;
    }
    let mut out = HashMap::new();
    if let Ok(v) = api::get(server, "/drivers").await {
        for d in api::arr(&v, "drivers") {
            let methods: Vec<String> = api::arr(d, "methods").iter().filter_map(|x| x.as_str().map(String::from)).collect();
            out.insert(api::s(d, "id").to_string(), methods);
        }
    }
    let rc = Rc::new(out);
    METHODS.with(|m| m.borrow_mut().insert(server.to_string(), rc.clone()));
    rc
}

/// 能建备份计划的连接（驱动有备份方式），按名称排序。
pub(crate) async fn backup_conns(scope: &Scope) -> Vec<Conn> {
    let methods = driver_methods(&scope.server).await;
    let mut list: Vec<Conn> = scope.conns().await.into_iter().filter(|c| methods.get(&c.driver).map(|m| !m.is_empty()).unwrap_or(false)).collect();
    list.sort_by(|a, b| a.name.to_lowercase().cmp(&b.name.to_lowercase()));
    list
}

// ---------- 共用：格式化 ----------

/// 字节数（同网页版 formatBytes：≥100 取整，否则一位小数）。
pub(crate) fn fmt_bytes(n: i64) -> String {
    if n <= 0 {
        return "0 B".into();
    }
    let units = ["B", "KB", "MB", "GB", "TB", "PB"];
    let mut v = n as f64;
    let mut i = 0;
    while v >= 1024.0 && i < units.len() - 1 {
        v /= 1024.0;
        i += 1;
    }
    if v >= 100.0 || i == 0 {
        format!("{} {}", v.round() as i64, units[i])
    } else {
        format!("{v:.1} {}", units[i])
    }
}

/// 耗时（同网页版 formatDuration）。
pub(crate) fn fmt_duration(ms: i64) -> String {
    if ms <= 0 {
        return "—".into();
    }
    let s = (ms as f64 / 1000.0).round() as i64;
    if s < 60 {
        return format!("{}s", s.max(1));
    }
    let m = s / 60;
    if m < 60 {
        return format!("{m}m {}s", s % 60);
    }
    format!("{}h {}m", m / 60, m % 60)
}

/// 年-月-日 时:分。
pub(crate) fn fmt_time(ms: i64) -> String {
    if ms <= 0 {
        return "—".into();
    }
    util::format_time(ms)
}

/// 相对时间（刚刚、3 分钟前……一周以上给日期）。
pub(crate) fn fmt_relative(ms: i64) -> String {
    if ms <= 0 {
        return String::new();
    }
    let now = glib::real_time() / 1000;
    let m = (now - ms).max(0) / 60_000;
    if m < 1 {
        return tr("linux.backup.time.justNow");
    }
    if m < 60 {
        return trf!("linux.backup.time.minutes", n = m);
    }
    let h = m / 60;
    if h < 24 {
        return trf!("linux.backup.time.hours", n = h);
    }
    let d = h / 24;
    if d < 7 {
        return trf!("linux.backup.time.days", n = d);
    }
    util::format_time(ms).split(' ').next().unwrap_or("").to_string()
}

/// 数字加千分位（行数、语句数）。
pub(crate) fn fmt_count(n: i64) -> String {
    let s = n.abs().to_string();
    let mut out = String::new();
    for (i, c) in s.chars().enumerate() {
        if i > 0 && (s.len() - i) % 3 == 0 {
            out.push(',');
        }
        out.push(c);
    }
    if n < 0 {
        format!("-{out}")
    } else {
        out
    }
}

/// 状态徽标的样式（同网页版 statusClass）。
pub(crate) fn status_kind(s: &str) -> &'static str {
    match s {
        "success" | "ok" => "success",
        "failed" => "danger",
        "canceled" => "warning",
        "running" => "accent",
        _ => "",
    }
}

/// 有词条就翻译，没有就原样显示（服务端新加的方式、状态）。
pub(crate) fn tr_or(key: &str, raw: &str) -> String {
    if strings::has(key) {
        tr(key)
    } else {
        raw.to_string()
    }
}

pub(crate) fn status_badge(status: &str) -> gtk::Label {
    util::badge(&tr_or(&format!("backup.status.{status}"), status), status_kind(status))
}

pub(crate) fn verify_badge(status: &str) -> gtk::Label {
    util::badge(&tr_or(&format!("backup.verify.{status}"), status), status_kind(status))
}

pub(crate) fn method_label(m: &str) -> String {
    tr_or(&format!("backup.method.{m}"), m)
}

/// 还原方式的名称（服务端没给名称时用；还原记录里也用它）。
pub(crate) fn restore_method_label(m: &str) -> String {
    match m {
        "mysql" => tr("backup.restore.methodMysql"),
        "psql" => tr("backup.restore.methodPsql"),
        "mongorestore" => tr("backup.restore.methodMongorestore"),
        "lemi" => tr("backup.restore.methodLemi"),
        "sqlite_file" => tr("backup.restore.methodFile"),
        "commands" => tr("backup.restore.methodCommands"),
        other => other.to_string(),
    }
}

/// 存储目标类型的显示名（中文界面用 name，否则 name_en）。
pub(crate) fn kind_name(kinds: &[Value], id: &str) -> String {
    let Some(k) = kinds.iter().find(|k| api::s(k, "id") == id) else { return id.to_string() };
    let en = api::s(k, "name_en");
    if !strings::is_zh() && !en.is_empty() {
        en.to_string()
    } else {
        api::s(k, "name").to_string()
    }
}

/// 存储目标类型的图标（同网页版）。
pub(crate) fn kind_icon(id: &str) -> &'static str {
    match id {
        "local" => "folder",
        "sftp" => "terminal",
        "webdav" => "globe",
        "ftp" => "upload",
        "smb" => "server",
        "baidu" => "cloud",
        _ => "cloud-up",
    }
}

/// 库的显示名：Redis 的逻辑库显示为 db0、db1…（同网页版 dbLabel / redis 的节点标签）。
pub(crate) fn db_label(driver: &str, name: &str) -> String {
    if driver == "redis" && !name.is_empty() {
        format!("db{name}")
    } else {
        name.to_string()
    }
}

/// 小节标题（加粗），有说明时后面跟「i」气泡。
pub(crate) fn heading_with_tip(text: &str, tip: &str) -> gtk::Box {
    let bx = util::hbox(2);
    let l = util::label(text);
    l.add_css_class("lemi-heading");
    bx.append(&l);
    if !tip.is_empty() {
        bx.append(&util::info_tip(tip));
    }
    bx
}

/// 一行「键 值」里的键（小号次要文字）。
pub(crate) fn fact(key: &str, value: &impl IsA<gtk::Widget>) -> gtk::Box {
    let bx = util::vbox(2);
    let k = util::label(key);
    k.add_css_class("lemi-muted");
    k.add_css_class("lemi-small");
    bx.append(&k);
    bx.append(value);
    bx
}

/// 可选中、按字符折行的等宽文字（文件名、SHA-256、路径）。
pub(crate) fn mono_wrap(text: &str) -> gtk::Label {
    let l = util::label(text);
    l.add_css_class("lemi-mono");
    l.set_wrap(true);
    l.set_wrap_mode(gtk::pango::WrapMode::Char);
    l.set_selectable(true);
    l.set_max_width_chars(60);
    l
}

/// 带图标的提示条（警告、成功、普通）：图标 + 文字，颜色随类型。`kind`：danger / warning / success / ""。
/// 错误一律用标准的错误框（`util::message_box`，自测据此判断页面出错）。
pub(crate) fn notice(kind: &str, icon: &str, text: &str) -> gtk::Widget {
    if kind == "danger" {
        return util::message_box("error", text).upcast();
    }
    let bx = util::hbox(8);
    bx.add_css_class(if kind == "success" { "lemi-okbox" } else { "lemi-hintbox" });
    let img = crate::core::icons::image(icon, 14);
    img.set_valign(gtk::Align::Start);
    if kind == "warning" {
        img.add_css_class("lemi-warning");
    }
    bx.append(&img);
    let l = util::label(text);
    l.set_wrap(true);
    l.set_wrap_mode(gtk::pango::WrapMode::WordChar);
    l.set_selectable(true);
    l.set_hexpand(true);
    l.set_max_width_chars(70);
    if kind == "warning" {
        l.add_css_class("lemi-warning");
    }
    bx.append(&l);
    bx.upcast()
}

/// 对话框里的滚动区按内容的自然高度撑开（最多 `max`），内容变了再调用一次：窗口已经显示时也跟着长高，超出的部分滚动。
pub(crate) fn fit_height(sw: &gtk::ScrolledWindow, width: i32, max: i32) {
    let Some(child) = sw.child() else { return };
    let w = if sw.width() > 0 { sw.width() } else { width };
    let (_, nat, _, _) = child.measure(gtk::Orientation::Vertical, w);
    sw.set_min_content_height(nat.clamp(120, max));
}

/// 父窗口（对话框挂在哪个窗口上）：控件所在的顶层窗口，没有时用主窗口。
pub(crate) fn parent_of(w: &impl IsA<gtk::Widget>) -> Option<gtk::Window> {
    util::root_window(w).or_else(crate::app::main_window)
}

/// 一组互斥的切换按钮（分区切换），可以由程序选中某一项。
pub(crate) struct Switcher {
    pub widget: gtk::Box,
    buttons: Vec<(String, gtk::ToggleButton)>,
    quiet: std::cell::Cell<bool>,
    changed: RefCell<Option<Rc<dyn Fn(&str)>>>,
}

impl Switcher {
    pub fn new(options: &[(String, String)], selected: &str) -> Rc<Self> {
        let bx = util::hbox(0);
        bx.add_css_class("linked");
        bx.add_css_class("lemi-segmented");
        bx.set_halign(gtk::Align::Start);
        bx.set_valign(gtk::Align::Center);
        let mut buttons: Vec<(String, gtk::ToggleButton)> = Vec::new();
        for (v, l) in options {
            let b = gtk::ToggleButton::with_label(l);
            b.add_css_class("flat");
            if let Some((_, f)) = buttons.first() {
                b.set_group(Some(f));
            }
            b.set_active(v == selected);
            bx.append(&b);
            buttons.push((v.clone(), b));
        }
        let me = Rc::new(Switcher { widget: bx, buttons, quiet: std::cell::Cell::new(false), changed: RefCell::new(None) });
        for (v, b) in &me.buttons {
            let w = Rc::downgrade(&me);
            let v = v.clone();
            b.connect_toggled(move |b| {
                let Some(me) = w.upgrade() else { return };
                if !b.is_active() || me.quiet.get() {
                    return;
                }
                let f = me.changed.borrow().clone();
                if let Some(f) = f {
                    f(&v);
                }
            });
        }
        me
    }

    /// 选中某一项（不触发回调）。
    pub fn select(&self, v: &str) {
        self.quiet.set(true);
        for (x, b) in &self.buttons {
            if x == v {
                b.set_active(true);
            }
        }
        self.quiet.set(false);
    }

    pub fn connect_changed(&self, f: impl Fn(&str) + 'static) {
        *self.changed.borrow_mut() = Some(Rc::new(f));
    }
}

/// 选项会变的下拉框（筛选条件、连接、存储目标）：换选项时不触发改动回调。
pub(crate) struct Choice {
    pub dd: gtk::DropDown,
    opts: RefCell<Vec<(String, String)>>,
    quiet: std::cell::Cell<bool>,
    changed: RefCell<Option<Rc<dyn Fn(&str)>>>,
}

impl Choice {
    pub fn new(opts: Vec<(String, String)>, selected: &str) -> Rc<Self> {
        let dd = util::dropdown(&opts, selected);
        let me = Rc::new(Choice { dd, opts: RefCell::new(opts), quiet: std::cell::Cell::new(false), changed: RefCell::new(None) });
        let w = Rc::downgrade(&me);
        me.dd.connect_selected_notify(move |_| {
            let Some(me) = w.upgrade() else { return };
            if me.quiet.get() {
                return;
            }
            let v = me.value();
            let f = me.changed.borrow().clone();
            if let Some(f) = f {
                f(&v);
            }
        });
        me
    }

    pub fn value(&self) -> String {
        util::dropdown_value(&self.dd, &self.opts.borrow())
    }

    /// 换一组选项并选中 `selected`（没有这个值时选第一个）。
    pub fn set_options(&self, opts: Vec<(String, String)>, selected: &str) {
        self.quiet.set(true);
        let labels: Vec<&str> = opts.iter().map(|(_, l)| l.as_str()).collect();
        self.dd.set_model(Some(&gtk::StringList::new(&labels)));
        let i = opts.iter().position(|(v, _)| v == selected).unwrap_or(0);
        self.dd.set_selected(i as u32);
        *self.opts.borrow_mut() = opts;
        self.quiet.set(false);
    }

    /// 选中某个值（不触发回调）。
    pub fn set_value(&self, v: &str) {
        if let Some(i) = self.opts.borrow().iter().position(|(x, _)| x == v) {
            self.quiet.set(true);
            self.dd.set_selected(i as u32);
            self.quiet.set(false);
        }
    }

    pub fn connect_changed(&self, f: impl Fn(&str) + 'static) {
        *self.changed.borrow_mut() = Some(Rc::new(f));
    }
}
