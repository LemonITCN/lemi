//! 数据库账号与权限：AccountAdmin 通用页面（GET /accounts 元数据）与 MySQL 专门页面。
//!
//! 每个连接一个标签（键 `accounts:<服务器>:<连接>`），只对连接管理者开放。MySQL 用专门页面（/users、/users/sql：
//! 账号列表、授权与回收、改口令、锁定、一键只读账号）；其他有 users 能力的驱动按 GET /accounts 的元数据通用渲染
//! （/accounts/detail、/accounts/plan）。所有操作都先预览语句（口令打码）再执行。

pub mod common;
pub mod generic;
pub mod mysql;
pub mod password;
pub mod privs;

use std::any::Any;
use std::rc::{Rc, Weak};
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::selftest::{err_text, find_all, settle, wait_until, window_titled, Env, Report};
use crate::app::workbench::TabPage;
use crate::core::ctx::ctx;
use crate::core::model::Conn;
use crate::core::{api, tr};
use crate::features::monitor::selftest::{exec, spec, test_conn, DbSpec};

/// 让 Rc 控制器跟着控件活着（控件销毁时一起释放）。
pub fn keep<T: 'static>(w: &impl IsA<gtk::Widget>, v: Rc<T>) {
    unsafe {
        w.as_ref().set_data("lemi-keep", v);
    }
}

/// 打开（或切到）某连接的账号与权限标签（每个连接一个，键 `accounts:<server>:<连接>`）。
pub fn open(server: &str, conn: &Conn) {
    let _ = open_page(server, conn);
}

/// 同 `open`，返回页面（自测用）。
pub fn open_page(server: &str, conn: &Conn) -> Option<Rc<AccountsPage>> {
    let wb = crate::app::workbench()?;
    let key = format!("accounts:{server}:{}", conn.id);
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        return ex.page.as_any().downcast_ref::<AccountsPage>().and_then(|p| p.me.upgrade());
    }
    let page = AccountsPage::new(server, conn);
    wb.open(&key, page.clone(), false, true);
    Some(page)
}

enum View {
    Mysql(Rc<mysql::MysqlView>),
    Generic(Rc<generic::GenericView>),
}

pub struct AccountsPage {
    root: gtk::Widget,
    server: String,
    conn: Conn,
    view: View,
    me: Weak<AccountsPage>,
}

impl AccountsPage {
    fn new(server: &str, conn: &Conn) -> Rc<Self> {
        let view = if conn.driver == "mysql" { View::Mysql(mysql::MysqlView::new(server, conn)) } else { View::Generic(generic::GenericView::new(server, conn)) };
        let root: gtk::Widget = match &view {
            View::Mysql(v) => v.shell.root.clone().upcast(),
            View::Generic(v) => v.shell.root.clone().upcast(),
        };
        let page = Rc::new_cyclic(|me| AccountsPage { root, server: server.to_string(), conn: conn.clone(), view, me: me.clone() });
        page.check_access();
        page
    }

    fn shell(&self) -> &common::Shell {
        match &self.view {
            View::Mysql(v) => &v.shell,
            View::Generic(v) => &v.shell,
        }
    }

    /// 需要连接的管理权限、驱动有 users 能力；都满足才加载。
    fn check_access(self: &Rc<Self>) {
        if !self.conn.can_manage() {
            self.shell().show_state("lock", &tr("dbusers.needManage"));
            return;
        }
        self.shell().show_state("", &tr("common.loading"));
        let me = self.clone();
        glib::spawn_future_local(async move {
            let supported = match ctx().drivers(&me.server).await {
                Ok(list) => list.iter().find(|d| d.id == me.conn.driver).map(|d| d.has_cap("users")).unwrap_or(false),
                // 驱动列表取不到时照常加载，由服务端判断
                Err(_) => true,
            };
            if !supported {
                me.shell().show_state("users", &tr("dbusers.unsupported"));
                return;
            }
            match &me.view {
                View::Mysql(v) => v.start(),
                View::Generic(v) => v.start(),
            }
        });
    }

    pub fn loaded(&self) -> bool {
        match &self.view {
            View::Mysql(v) => v.loaded(),
            View::Generic(v) => v.loaded(),
        }
    }

    pub fn detail_loaded(&self) -> bool {
        match &self.view {
            View::Mysql(v) => v.detail_loaded(),
            View::Generic(v) => v.detail_loaded(),
        }
    }
}

impl TabPage for AccountsPage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone()
    }
    fn kind(&self) -> &'static str {
        "accounts"
    }
    fn title(&self) -> String {
        format!("{} · {}", self.conn.name, tr("dbusers.title"))
    }
    fn icon(&self) -> &'static str {
        "users"
    }
    fn server(&self) -> String {
        self.server.clone()
    }
    fn conn_id(&self) -> String {
        self.conn.id.clone()
    }
    fn is_prod(&self) -> bool {
        self.conn.is_prod()
    }
    fn shortcut(&self, name: &str) -> bool {
        if name != "refresh" || !self.loaded() {
            return false;
        }
        match &self.view {
            View::Mysql(v) => {
                v.load_users();
                v.load_grants();
            }
            View::Generic(v) => v.load_detail(),
        }
        true
    }
    fn persist(&self) -> Value {
        json!({"kind": "accounts", "server": self.server, "connection_id": self.conn.id})
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}

// ---------- 自测 ----------

/// 等某个标题的对话框出现。
async fn dialog(title: &str) -> Option<gtk::Window> {
    let t = title.to_string();
    if !wait_until(10, move || window_titled(&t).is_some()).await {
        return None;
    }
    let w = window_titled(title)?;
    settle(w.upcast_ref(), 400).await;
    Some(w)
}

fn button(win: &gtk::Window, label: &str) -> Option<gtk::Button> {
    find_all::<gtk::Button>(win.upcast_ref()).into_iter().find(|b| b.label().as_deref() == Some(label) && b.is_visible())
}

/// 点对话框里的某个按钮并等下一个按钮出现（或窗口关闭）。
async fn click_and_wait(win: &gtk::Window, label: &str, next: Option<&str>) -> bool {
    let Some(b) = button(win, label) else { return false };
    b.emit_clicked();
    let w = win.clone();
    let next = next.map(String::from);
    wait_until(20, move || match &next {
        Some(n) => button(&w, n).map(|b| b.is_sensitive()).unwrap_or(false),
        None => !w.is_visible(),
    })
    .await
}

fn entry_named(win: &gtk::Window, name: &str) -> Option<gtk::Entry> {
    find_all::<gtk::Entry>(win.upcast_ref()).into_iter().find(|e| e.widget_name() == name)
}

pub async fn selftest(rep: &mut Report, env: &Env) {
    match spec("LEMI_SELFTEST_MYSQL") {
        Some(s) => selftest_mysql(rep, env, &s).await,
        None => rep.skip("accounts-mysql", "LEMI_SELFTEST_MYSQL not set"),
    }
    match spec("LEMI_SELFTEST_PG") {
        Some(s) => selftest_generic(rep, env, &s).await,
        None => rep.skip("accounts-generic", "LEMI_SELFTEST_PG not set"),
    }
}

async fn selftest_mysql(rep: &mut Report, env: &Env, spec: &DbSpec) {
    let conn = match test_conn(env, "mysql", spec).await {
        Ok(c) => c,
        Err(e) => {
            rep.check("accounts-mysql.connection", Err(e));
            return;
        }
    };
    let users_sql = format!("/connections/{}/users/sql", api::enc(&conn.id));
    let ro_user = "lemi_report";
    // 上次没清理干净时先删掉
    let _ = api::post(&env.server, &users_sql, json!({"op": "drop", "params": {"user": ro_user, "host": "%"}, "execute": true})).await;
    let Some(page) = open_page(&env.server, &conn) else {
        rep.check("accounts-mysql", Err("accounts tab did not open".into()));
        return;
    };
    let View::Mysql(view) = &page.view else {
        rep.check("accounts-mysql", Err("expected the MySQL page".into()));
        return;
    };
    let p = page.clone();
    wait_until(15, move || p.loaded()).await;
    view.select("root@%");
    let p = page.clone();
    let ok = wait_until(15, move || p.detail_loaded()).await;
    settle(env.main.window.upcast_ref(), 800).await;
    rep.shot("accounts-mysql", &env.main.window, if ok && view.has_account("root@%") { None } else { Some("root@% or its grants did not load".into()) }).await;

    // 一键只读账号：表单 → 预览（口令打码）→ 执行 → 完成页
    view.start_op("readonly");
    let title = tr("dbusers.op.readonly");
    let Some(win) = dialog(&title).await else {
        rep.check("accounts-mysql-readonly", Err("read-only dialog did not open".into()));
        return;
    };
    let password = password::generate(20);
    if let Some(e) = entry_named(&win, "user") {
        e.set_text(ro_user);
    }
    if let Some(e) = entry_named(&win, "password") {
        e.set_text(&password);
    }
    rep.shot("accounts-mysql-readonly-form", &win, None).await;
    if !click_and_wait(&win, &tr("dbusers.previewSql"), Some(&tr("dbusers.execute"))).await {
        rep.shot("accounts-mysql-readonly", &win, Some("preview did not show the statements".into())).await;
        win.close();
        return;
    }
    settle(win.upcast_ref(), 600).await;
    rep.shot("accounts-mysql-readonly", &win, None).await;
    let masked = find_all::<gtk::TextView>(win.upcast_ref()).iter().any(|tv| {
        let t = crate::widgets::util::text_of(tv);
        t.contains("IDENTIFIED BY '******'") && !t.contains(&password)
    });
    rep.check("accounts.mysql.masked", if masked { Ok("IDENTIFIED BY '******'".into()) } else { Err("the preview does not mask the password".into()) });
    if click_and_wait(&win, &tr("dbusers.execute"), Some(&tr("common.done"))).await {
        settle(win.upcast_ref(), 400).await;
        rep.shot("accounts-mysql-created", &win, None).await;
        if let Some(b) = button(&win, &tr("common.done")) {
            b.emit_clicked();
        }
    } else {
        rep.shot("accounts-mysql-created", &win, Some("execute did not finish".into())).await;
        win.close();
    }
    let key = format!("{ro_user}@%");
    let k2 = key.clone();
    let v2 = view.clone();
    let created = wait_until(10, move || v2.has_account(&k2)).await;
    rep.check("accounts.mysql.readonly", if created { Ok(key.clone()) } else { Err("the new account is not in the list".into()) });

    // 授权表单：选库与权限
    if created {
        view.select(&key);
        let p = page.clone();
        wait_until(10, move || p.detail_loaded()).await;
        view.start_op("grant");
        if let Some(win) = dialog(&tr("dbusers.op.grant")).await {
            // 等库列表加载，选 lemi_demo
            let w2 = win.clone();
            let dd_ready = wait_until(10, move || find_all::<gtk::DropDown>(w2.upcast_ref()).first().and_then(|d| d.model()).map(|m| m.n_items() > 1).unwrap_or(false)).await;
            if let Some(dd) = find_all::<gtk::DropDown>(win.upcast_ref()).into_iter().find(|d| d.widget_name() == "database") {
                if let Some(m) = dd.model() {
                    for i in 0..m.n_items() {
                        let s = m.item(i).and_then(|o| o.downcast::<gtk::StringObject>().ok()).map(|s| s.string().to_string()).unwrap_or_default();
                        if s == "lemi_demo" {
                            dd.set_selected(i);
                        }
                    }
                }
            }
            glib::timeout_future(Duration::from_millis(600)).await;
            for c in find_all::<gtk::CheckButton>(win.upcast_ref()) {
                if matches!(c.label().as_deref(), Some("SELECT") | Some("INSERT") | Some("UPDATE") | Some("SHOW VIEW")) {
                    c.set_active(true);
                }
            }
            settle(win.upcast_ref(), 400).await;
            rep.shot("accounts-mysql-grant", &win, if dd_ready { None } else { Some("database list did not load".into()) }).await;
            let ok = click_and_wait(&win, &tr("dbusers.previewSql"), Some(&tr("dbusers.execute"))).await && click_and_wait(&win, &tr("dbusers.execute"), None).await;
            if !ok {
                win.close();
            }
            let v3 = view.clone();
            let granted = ok && wait_until(10, move || v3.detail_loaded()).await;
            let grants = api::get_q(&env.server, &format!("/connections/{}/users", api::enc(&conn.id)), json!({"user": ro_user, "host": "%"})).await;
            rep.check(
                "accounts.mysql.grant",
                match grants {
                    Ok(v) if granted && api::arr(&v, "grants").iter().any(|g| g.as_str().map(|s| s.contains("INSERT") && s.contains("lemi_demo")).unwrap_or(false)) => Ok("GRANT … ON `lemi_demo`.*".into()),
                    Ok(v) => Err(format!("unexpected grants: {v}")),
                    Err(e) => Err(err_text(e)),
                },
            );
            settle(env.main.window.upcast_ref(), 600).await;
            rep.shot("accounts-mysql-granted", &env.main.window, None).await;
        } else {
            rep.check("accounts-mysql-grant", Err("grant dialog did not open".into()));
        }
    }
    // 清理
    let r = api::post(&env.server, &users_sql, json!({"op": "drop", "params": {"user": ro_user, "host": "%"}, "execute": true})).await;
    rep.check("accounts.mysql.cleanup", r.map(|_| "dropped".to_string()).map_err(err_text));
}

async fn selftest_generic(rep: &mut Report, env: &Env, spec: &DbSpec) {
    let conn = match test_conn(env, "postgres", spec).await {
        Ok(c) => c,
        Err(e) => {
            rep.check("accounts-generic.connection", Err(e));
            return;
        }
    };
    let role = "lemi_reader";
    // 上次没清理干净时先删掉（只读角色有授权与默认权限，要先 DROP OWNED）
    let _ = drop_pg_role(env, &conn, role).await;
    let Some(page) = open_page(&env.server, &conn) else {
        rep.check("accounts-generic", Err("accounts tab did not open".into()));
        return;
    };
    let View::Generic(view) = &page.view else {
        rep.check("accounts-generic", Err("expected the generic page".into()));
        return;
    };
    let p = page.clone();
    wait_until(15, move || p.loaded()).await;
    let Some(key) = view.key_for_name(&spec.user) else {
        rep.shot("accounts-generic", &env.main.window, Some(format!("role {} is not listed", spec.user))).await;
        return;
    };
    view.select(&key);
    let p = page.clone();
    let ok = wait_until(15, move || p.detail_loaded()).await;
    settle(env.main.window.upcast_ref(), 800).await;
    rep.shot("accounts-generic", &env.main.window, if ok { None } else { Some("role detail did not load".into()) }).await;

    // 列表操作「一键只读角色」：表单（按字段描述生成）→ 预览 → 执行
    let api_info = api::get(&env.server, &format!("/connections/{}/accounts", api::enc(&conn.id))).await.ok();
    let label = api_info
        .as_ref()
        .and_then(|v| v.get("info"))
        .map(|i| api::arr(i, "ops").iter().find(|o| api::s(o, "id") == "readonly").map(crate::features::monitor::format::loc_of).unwrap_or_default())
        .unwrap_or_default();
    if label.is_empty() {
        rep.check("accounts-generic-plan", Err("the driver has no readonly op".into()));
        return;
    }
    view.start_op("readonly");
    let Some(win) = dialog(&label).await else {
        rep.check("accounts-generic-plan", Err("readonly dialog did not open".into()));
        return;
    };
    let password = password::generate(20);
    if let Some(e) = find_all::<gtk::Entry>(win.upcast_ref()).first() {
        e.set_text(role);
    }
    if let Some(p) = find_all::<gtk::PasswordEntry>(win.upcast_ref()).first() {
        p.set_text(&password);
    }
    if let Some(e) = find_all::<gtk::Entry>(win.upcast_ref()).get(1) {
        e.set_text("public");
    }
    rep.shot("accounts-generic-form", &win, None).await;
    if !click_and_wait(&win, &tr("dbusers.previewSql"), Some(&tr("dbusers.execute"))).await {
        rep.shot("accounts-generic-plan", &win, Some("preview did not show the statements".into())).await;
        win.close();
        return;
    }
    settle(win.upcast_ref(), 600).await;
    rep.shot("accounts-generic-plan", &win, None).await;
    let masked = find_all::<gtk::TextView>(win.upcast_ref()).iter().any(|tv| {
        let t = crate::widgets::util::text_of(tv);
        t.contains("PASSWORD '******'") && !t.contains(&password)
    });
    rep.check("accounts.generic.masked", if masked { Ok("PASSWORD '******'".into()) } else { Err("the preview does not mask the password".into()) });
    let done = click_and_wait(&win, &tr("dbusers.execute"), None).await;
    if !done {
        win.close();
    }
    let v2 = view.clone();
    let created = done && wait_until(10, move || v2.has_account(role)).await;
    rep.check("accounts.generic.readonly", if created { Ok(role.to_string()) } else { Err("the new role is not in the list".into()) });
    if created {
        if let Some(k) = view.key_for_name(role) {
            view.select(&k);
            let p = page.clone();
            wait_until(10, move || p.detail_loaded()).await;
            settle(env.main.window.upcast_ref(), 600).await;
            rep.shot("accounts-generic-created", &env.main.window, None).await;
        }
    }
    let r = drop_pg_role(env, &conn, role).await;
    rep.check("accounts.generic.cleanup", r);
}

/// 删掉自测建的 PostgreSQL 角色（存在时先 DROP OWNED BY 去掉授权与默认权限）。
async fn drop_pg_role(env: &Env, conn: &Conn, role: &str) -> Result<String, String> {
    let v = api::get(&env.server, &format!("/connections/{}/accounts", api::enc(&conn.id))).await.map_err(err_text)?;
    if !api::arr(&v, "accounts").iter().any(|a| api::s(a, "user") == role) {
        return Ok("not present".into());
    }
    exec(&env.server, conn, "", &format!("DROP OWNED BY \"{role}\";\nDROP ROLE \"{role}\";")).await.map(|_| "dropped".to_string())
}
