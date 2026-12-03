//! 数据库账号与权限（MySQL 专门页面，/users、/users/sql）：左侧账号列表，右侧授权语句与操作——
//! 新建账号、一键只读账号、授权与回收（按库 / 表，权限按分组勾选，各范围不允许的权限置灰）、改口令、锁定 / 解锁、删除。
//! 所有操作先让服务端生成语句预览（口令打码），确认后执行；生产连接执行前再确认一次。

use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::common::{account_row, code_view, created_page, run_flow, section_head, shell, ExecResult, Fut, OpFlow, PreviewData, Shell};
use super::password::PasswordField;
use super::privs::{allowed_at, scope_of, PRIV_GROUPS};
use crate::core::model::Conn;
use crate::core::{api, tr};
use crate::features::monitor::table::{popup_menu, MenuItem};
use crate::trf;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

fn key_of(u: &Value) -> String {
    format!("{}@{}", api::s(u, "user"), api::s(u, "host"))
}

fn needs_form(op: &str) -> bool {
    matches!(op, "create" | "password" | "grant" | "revoke" | "readonly")
}

pub struct MysqlView {
    pub shell: Shell,
    server: String,
    conn: Conn,
    users: RefCell<Vec<Value>>,
    selected: RefCell<String>,
    rebuilding: Cell<bool>,
    list_busy: Cell<bool>,
    list_loaded: Cell<bool>,
    query: Rc<RefCell<String>>,
    name: gtk::Label,
    badges: gtk::Box,
    grants_stack: gtk::Stack,
    grants_err: gtk::Label,
    grants_ed: Rc<SqlEditor>,
    grants: RefCell<Vec<String>>,
    grants_seq: Cell<u64>,
    grants_loaded: Cell<bool>,
    me: RefCell<Weak<MysqlView>>,
}

impl MysqlView {
    pub fn new(server: &str, conn: &Conn) -> Rc<Self> {
        let shell = shell(conn, &tr("dbusers.title"));
        // 工具栏：只读账号向导、新建账号、刷新
        let ro = util::button(Some("shield"), &tr("dbusers.op.readonly"));
        ro.add_css_class("flat");
        let create = util::button(Some("plus"), &tr("dbusers.op.create"));
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        shell.actions.append(&ro);
        shell.actions.append(&create);
        shell.actions.append(&refresh);
        // 详情：账号名与标记、操作按钮、授权语句
        let head = util::hbox(10);
        head.add_css_class("lemi-acct-head");
        let who = util::vbox(4);
        who.set_hexpand(true);
        let name = util::label("");
        name.add_css_class("lemi-mono");
        name.add_css_class("lemi-acct-name");
        util::ellipsize(&name);
        name.set_selectable(true);
        who.append(&name);
        let badges = util::hbox(6);
        who.append(&badges);
        head.append(&who);
        let grant = util::button(Some("plus"), &tr("dbusers.op.grant"));
        grant.set_valign(gtk::Align::Center);
        let revoke = util::button(Some("minus"), &tr("dbusers.op.revoke"));
        revoke.add_css_class("flat");
        revoke.set_valign(gtk::Align::Center);
        let more = util::icon_button("more", &tr("common.more"));
        head.append(&grant);
        head.append(&revoke);
        head.append(&more);
        shell.detail.append(&head);
        let body = util::vbox(8);
        util::margin(&body, 16);
        body.set_vexpand(true);
        let (title_row, grants_refresh) = section_head(&tr("dbusers.grants"));
        body.append(&title_row);
        let grants_stack = gtk::Stack::new();
        grants_stack.set_vexpand(true);
        let gl = util::vbox(0);
        gl.set_valign(gtk::Align::Start);
        gl.append(&util::spinner());
        grants_stack.add_named(&gl, Some("loading"));
        let grants_err = util::message_box("error", "");
        grants_err.set_valign(gtk::Align::Start);
        grants_stack.add_named(&grants_err, Some("error"));
        let empty = util::muted_line(&tr("dbusers.noGrants"));
        empty.set_valign(gtk::Align::Start);
        grants_stack.add_named(&empty, Some("empty"));
        let grants_ed = code_view("sql:mysql");
        grants_ed.root.set_vexpand(true);
        grants_stack.add_named(&grants_ed.root, Some("sql"));
        body.append(&grants_stack);
        shell.detail.append(&body);
        let v = Rc::new(MysqlView {
            shell,
            server: server.to_string(),
            conn: conn.clone(),
            users: RefCell::new(Vec::new()),
            selected: RefCell::new(String::new()),
            rebuilding: Cell::new(false),
            list_busy: Cell::new(false),
            list_loaded: Cell::new(false),
            query: Rc::new(RefCell::new(String::new())),
            name,
            badges,
            grants_stack,
            grants_err,
            grants_ed,
            grants: RefCell::new(Vec::new()),
            grants_seq: Cell::new(0),
            grants_loaded: Cell::new(false),
            me: RefCell::new(Weak::new()),
        });
        v.me.replace(Rc::downgrade(&v));
        let w = Rc::downgrade(&v);
        ro.connect_clicked(move |_| {
            if let Some(v) = w.upgrade() {
                v.start_op("readonly");
            }
        });
        let w = Rc::downgrade(&v);
        create.connect_clicked(move |_| {
            if let Some(v) = w.upgrade() {
                v.start_op("create");
            }
        });
        let w = Rc::downgrade(&v);
        refresh.connect_clicked(move |_| {
            if let Some(v) = w.upgrade() {
                v.load_users();
                v.load_grants();
            }
        });
        let w = Rc::downgrade(&v);
        grants_refresh.connect_clicked(move |_| {
            if let Some(v) = w.upgrade() {
                v.load_grants();
            }
        });
        let w = Rc::downgrade(&v);
        grant.connect_clicked(move |_| {
            if let Some(v) = w.upgrade() {
                v.start_op("grant");
            }
        });
        let w = Rc::downgrade(&v);
        revoke.connect_clicked(move |_| {
            if let Some(v) = w.upgrade() {
                v.start_op("revoke");
            }
        });
        let w = Rc::downgrade(&v);
        more.connect_clicked(move |b| {
            if let Some(v) = w.upgrade() {
                popup_menu(b.upcast_ref(), None, v.detail_menu());
            }
        });
        let w = Rc::downgrade(&v);
        v.shell.list.connect_row_selected(move |_, row| {
            let Some(v) = w.upgrade() else { return };
            if v.rebuilding.get() {
                return;
            }
            if let Some(r) = row {
                v.select(&r.widget_name());
            }
        });
        {
            let q = v.query.clone();
            v.shell.list.set_filter_func(move |row| {
                let q = q.borrow();
                q.is_empty() || row.widget_name().to_lowercase().contains(q.as_str())
            });
        }
        let w = Rc::downgrade(&v);
        v.shell.search.connect_search_changed(move |e| {
            if let Some(v) = w.upgrade() {
                v.query.replace(e.text().trim().to_lowercase());
                v.shell.list.invalidate_filter();
                v.update_placeholder();
            }
        });
        v
    }

    /// 页面就绪（有管理权限、驱动支持）后第一次加载。
    pub fn start(self: &Rc<Self>) {
        self.shell.show_main();
        self.shell.show_detail(false);
        if !self.list_loaded.get() {
            self.load_users();
        }
    }

    fn update_placeholder(&self) {
        let n = self.users.borrow().len();
        self.shell.placeholder.set_text(&tr(if n == 0 { "dbusers.noUsers" } else { "dbusers.noMatch" }));
    }

    pub fn load_users(self: &Rc<Self>) {
        if self.list_busy.get() {
            return;
        }
        self.list_busy.set(true);
        if !self.list_loaded.get() {
            self.shell.list_loading();
        }
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = api::get(&me.server, &format!("/connections/{}/users", api::enc(&me.conn.id))).await;
            me.list_busy.set(false);
            match r {
                Ok(v) => {
                    me.users.replace(api::arr(&v, "users").to_vec());
                    me.list_loaded.set(true);
                    me.render_list();
                    me.shell.list_ready();
                }
                Err(e) => me.shell.list_error(&e.text()),
            }
        });
    }

    fn render_list(self: &Rc<Self>) {
        self.rebuilding.set(true);
        self.shell.clear_list();
        let sel = self.selected.borrow().clone();
        let mut found = false;
        for u in self.users.borrow().iter() {
            let key = key_of(u);
            let user = api::s(u, "user");
            let shown = if user.is_empty() { tr("dbusers.anonymous") } else { user.to_string() };
            let row = account_row(&key, &shown, &format!("@{}", api::s(u, "host")), "", api::b(u, "locked"));
            self.shell.list.append(&row);
            if key == sel {
                self.shell.list.select_row(Some(&row));
                found = true;
            }
        }
        self.rebuilding.set(false);
        self.shell.foot.set_text(&trf!("dbusers.count", n = self.users.borrow().len()));
        self.update_placeholder();
        if !found && !sel.is_empty() {
            self.selected.replace(String::new());
            self.shell.show_detail(false);
        } else if found {
            self.render_head();
        }
    }

    fn selected_user(&self) -> Option<Value> {
        let k = self.selected.borrow().clone();
        self.users.borrow().iter().find(|u| key_of(u) == k).cloned()
    }

    /// 选中账号（自测也用）。
    pub fn select(self: &Rc<Self>, key: &str) {
        if *self.selected.borrow() == key && self.grants_loaded.get() {
            return;
        }
        self.selected.replace(key.to_string());
        if self.selected_user().is_none() {
            self.shell.show_detail(false);
            return;
        }
        // 列表里同步选中（程序选中时）
        let mut c = self.shell.list.first_child();
        while let Some(w) = c {
            c = w.next_sibling();
            if let Some(r) = w.downcast_ref::<gtk::ListBoxRow>() {
                if r.widget_name() == key && !r.is_selected() {
                    self.rebuilding.set(true);
                    self.shell.list.select_row(Some(r));
                    self.rebuilding.set(false);
                }
            }
        }
        self.render_head();
        self.shell.show_detail(true);
        self.load_grants();
    }

    fn render_head(&self) {
        let Some(u) = self.selected_user() else { return };
        self.name.set_text(&format!("'{}'@'{}'", api::s(&u, "user"), api::s(&u, "host")));
        util::clear_box(&self.badges);
        if api::b(&u, "locked") {
            self.badges.append(&util::badge(&tr("dbusers.locked"), "warning"));
        }
        let plugin = api::s(&u, "plugin");
        if !plugin.is_empty() {
            self.badges.append(&util::badge(plugin, ""));
        }
        self.badges.set_visible(self.badges.first_child().is_some());
    }

    pub fn load_grants(self: &Rc<Self>) {
        let Some(u) = self.selected_user() else { return };
        let n = self.grants_seq.get() + 1;
        self.grants_seq.set(n);
        self.grants_loaded.set(false);
        if self.grants.borrow().is_empty() {
            self.grants_stack.set_visible_child_name("loading");
        } else {
            self.grants_ed.root.set_opacity(0.55);
        }
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = api::get_q(&me.server, &format!("/connections/{}/users", api::enc(&me.conn.id)), json!({"user": api::s(&u, "user"), "host": api::s(&u, "host")})).await;
            if me.grants_seq.get() != n {
                return;
            }
            me.grants_loaded.set(true);
            me.grants_ed.root.set_opacity(1.0);
            match r {
                Ok(v) => {
                    let g: Vec<String> = api::arr(&v, "grants").iter().filter_map(|x| x.as_str().map(String::from)).collect();
                    if g.is_empty() {
                        me.grants_stack.set_visible_child_name("empty");
                    } else {
                        me.grants_ed.set_text(&grants_sql(&g));
                        me.grants_stack.set_visible_child_name("sql");
                    }
                    me.grants.replace(g);
                }
                Err(e) => {
                    me.grants_err.set_text(&e.text());
                    me.grants_stack.set_visible_child_name("error");
                }
            }
        });
    }

    fn detail_menu(self: &Rc<Self>) -> Vec<MenuItem> {
        let Some(u) = self.selected_user() else { return Vec::new() };
        let op = |label: &str, op: &'static str| {
            let w = Rc::downgrade(self);
            MenuItem::new(label, move || {
                if let Some(v) = w.upgrade() {
                    v.start_op(op);
                }
            })
        };
        let mut items = vec![op(&tr("dbusers.op.password"), "password")];
        if api::b(&u, "locked") {
            items.push(op(&tr("dbusers.op.unlock"), "unlock"));
        } else {
            items.push(op(&tr("dbusers.op.lock"), "lock"));
        }
        let sql = grants_sql(&self.grants.borrow());
        let has = !self.grants.borrow().is_empty();
        items.push(
            MenuItem::new(&tr("dbusers.copyGrants"), move || {
                util::copy_text(&sql);
                util::toast_info(&tr("common.copied"));
            })
            .enabled(has),
        );
        items.push(op(&tr("dbusers.op.drop"), "drop").danger());
        items
    }

    pub fn loaded(&self) -> bool {
        self.list_loaded.get()
    }

    pub fn detail_loaded(&self) -> bool {
        self.grants_loaded.get()
    }

    pub fn has_account(&self, key: &str) -> bool {
        self.users.borrow().iter().any(|u| key_of(u) == key)
    }

    /// 打开一个操作的对话框（create / readonly / grant / revoke / password / lock / unlock / drop）。
    pub fn start_op(self: &Rc<Self>, op: &str) {
        let me = self.clone();
        let op = op.to_string();
        glib::spawn_future_local(async move {
            me.run_op(&op).await;
        });
    }

    async fn run_op(self: &Rc<Self>, op: &str) {
        let sel = self.selected_user();
        if !matches!(op, "create" | "readonly") && sel.is_none() {
            return;
        }
        let form = OpForm::new(self, op, sel.as_ref());
        let can_exec = self.conn.can_manage() && !self.conn.read_only;
        let exec_note = tr(if self.conn.read_only { "dbusers.readOnlyConn" } else { "dbusers.needManage" });
        let (server, cid) = (self.server.clone(), self.conn.id.clone());
        let preview: Rc<dyn Fn() -> Fut<Result<PreviewData, String>>> = {
            let (form, server, cid, op) = (form.clone(), server.clone(), cid.clone(), op.to_string());
            Rc::new(move || {
                let body = json!({"op": op, "params": form.params(), "execute": false});
                let (server, cid) = (server.clone(), cid.clone());
                Box::pin(async move {
                    let v = api::post(&server, &format!("/connections/{}/users/sql", api::enc(&cid)), body).await.map_err(|e| e.text())?;
                    let st: Vec<String> = api::arr(&v, "statements").iter().filter_map(|x| x.as_str()).map(|s| format!("{};", s.trim().trim_end_matches(';').trim_end())).collect();
                    Ok(PreviewData { statements: st, warnings: Vec::new(), atomic: true })
                })
            })
        };
        let execute: Rc<dyn Fn() -> Fut<Result<ExecResult, String>>> = {
            let (form, server, cid, op, w) = (form.clone(), server.clone(), cid.clone(), op.to_string(), Rc::downgrade(self));
            Rc::new(move || {
                let p = form.params();
                let password = form.password();
                let body = json!({"op": op, "params": p.clone(), "execute": true});
                let (server, cid, op, w) = (server.clone(), cid.clone(), op.clone(), w.clone());
                Box::pin(async move {
                    api::post(&server, &format!("/connections/{}/users/sql", api::enc(&cid)), body).await.map_err(|e| e.text())?;
                    util::toast_ok(&tr(&format!("dbusers.done.{op}")));
                    let (user, host) = (api::s(&p, "user").to_string(), api::s(&p, "host").to_string());
                    if let Some(v) = w.upgrade() {
                        if op == "drop" {
                            v.selected.replace(String::new());
                            v.grants.borrow_mut().clear();
                            v.shell.show_detail(false);
                        }
                        if op == "create" || op == "readonly" {
                            v.selected.replace(format!("{user}@{host}"));
                        }
                        v.grants_loaded.set(false);
                        v.reload_after_op(op != "drop");
                    }
                    if op == "create" || op == "readonly" {
                        return Ok(ExecResult::Done(created_page(&format!("'{user}'@'{host}'"), &password)));
                    }
                    Ok(ExecResult::Close)
                })
            })
        };
        let validate: Rc<dyn Fn() -> Option<String>> = {
            let form = form.clone();
            Rc::new(move || form.check())
        };
        let flow = OpFlow {
            title: tr(&format!("dbusers.op.{op}")),
            width: if matches!(op, "grant" | "revoke") { 640 } else { 480 },
            form: if needs_form(op) { Some(form.root.clone().upcast()) } else { None },
            validate,
            preview,
            execute,
            language: "sql:mysql".into(),
            can_exec,
            exec_note,
            danger: matches!(op, "drop" | "revoke" | "lock"),
            prod_name: if self.conn.is_prod() { Some(self.conn.name.clone()) } else { None },
            top_warning: if op == "drop" { Some(tr("dbusers.dropWarn")) } else { None },
        };
        run_flow(util::root_window(&self.shell.root), flow).await;
    }

    /// 操作完成后重新取账号列表（再取授权）。
    fn reload_after_op(self: &Rc<Self>, grants: bool) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            if let Ok(v) = api::get(&me.server, &format!("/connections/{}/users", api::enc(&me.conn.id))).await {
                me.users.replace(api::arr(&v, "users").to_vec());
                me.list_loaded.set(true);
                me.render_list();
                me.shell.list_ready();
            }
            if grants && me.selected_user().is_some() {
                me.shell.show_detail(true);
                me.render_head();
                me.load_grants();
            }
        });
    }
}

fn grants_sql(g: &[String]) -> String {
    g.iter().map(|s| format!("{};", s.trim().trim_end_matches(';').trim_end())).collect::<Vec<_>>().join("\n")
}

// ---------- 操作表单 ----------

/// 下拉框 + 选项（选项会在加载库、表之后更新）。
struct Choice {
    dd: gtk::DropDown,
    opts: RefCell<Vec<(String, String)>>,
}

impl Choice {
    fn new(opts: Vec<(String, String)>, selected: &str) -> Rc<Self> {
        let dd = util::dropdown(&opts, selected);
        dd.set_hexpand(true);
        Rc::new(Choice { dd, opts: RefCell::new(opts) })
    }

    fn set(&self, opts: Vec<(String, String)>, selected: &str) {
        let labels: Vec<&str> = opts.iter().map(|(_, l)| l.as_str()).collect();
        self.dd.set_model(Some(&gtk::StringList::new(&labels)));
        self.dd.set_selected(opts.iter().position(|(v, _)| v == selected).unwrap_or(0) as u32);
        self.opts.replace(opts);
    }

    fn value(&self) -> String {
        util::dropdown_value(&self.dd, &self.opts.borrow())
    }
}

struct OpForm {
    root: gtk::Box,
    op: String,
    user: gtk::Entry,
    host: gtk::Entry,
    pw: Option<Rc<PasswordField>>,
    db: Option<Rc<Choice>>,
    table: Option<Rc<Choice>>,
    all: Option<gtk::CheckButton>,
    privs: Vec<(String, gtk::CheckButton)>,
    with_grant: Option<gtk::Switch>,
}

impl OpForm {
    fn new(view: &Rc<MysqlView>, op: &str, sel: Option<&Value>) -> Rc<Self> {
        let root = util::vbox(14);
        let grid = util::FormGrid::new();
        let fixed = !matches!(op, "create" | "readonly");
        let user = util::entry(if fixed { sel.map(|u| api::s(u, "user")).unwrap_or("") } else { "" }, "");
        user.set_widget_name("user");
        user.set_activates_default(true);
        user.add_css_class("lemi-mono");
        user.set_sensitive(!fixed);
        let host = util::entry(if fixed { sel.map(|u| api::s(u, "host")).unwrap_or("%") } else { "%" }, "%");
        host.set_widget_name("host");
        host.set_activates_default(true);
        host.add_css_class("lemi-mono");
        host.set_sensitive(!fixed);
        grid.add(&tr("dbusers.user"), "", &user);
        grid.add(&tr("dbusers.host"), &tr("dbusers.hostTip"), &host);
        let pw = if matches!(op, "create" | "password" | "readonly") {
            let f = PasswordField::new(20);
            grid.add(&tr(if op == "password" { "dbusers.newPassword" } else { "dbusers.password" }), "", &f.root);
            Some(f)
        } else {
            None
        };
        let (db, table) = if matches!(op, "grant" | "revoke" | "readonly") {
            let db = Choice::new(vec![("*".into(), tr("dbusers.allDatabases"))], "*");
            db.dd.set_widget_name("database");
            let tip = if op == "readonly" { tr("dbusers.readonlyNote") } else { String::new() };
            grid.add(&tr("dbusers.database"), &tip, &db.dd);
            let table = if op != "readonly" {
                let t = Choice::new(vec![(String::new(), tr("dbusers.allTables"))], "");
                t.dd.set_sensitive(false);
                grid.add(&tr("dbusers.table"), "", &t.dd);
                Some(t)
            } else {
                None
            };
            (Some(db), table)
        } else {
            (None, None)
        };
        root.append(&grid.grid);
        let mut privs = Vec::new();
        let mut all = None;
        let mut with_grant = None;
        if matches!(op, "grant" | "revoke") {
            let pbox = util::vbox(6);
            pbox.append(&gtk::Separator::new(gtk::Orientation::Horizontal));
            let a = gtk::CheckButton::with_label("ALL PRIVILEGES");
            a.add_css_class("lemi-mono");
            a.add_css_class("lemi-bold");
            pbox.append(&a);
            for (g, list) in PRIV_GROUPS.iter() {
                let t = util::label(&tr(&format!("dbusers.group.{g}")));
                t.add_css_class("lemi-priv-group");
                pbox.append(&t);
                let fb = gtk::Grid::new();
                fb.set_column_spacing(12);
                fb.set_row_spacing(2);
                fb.set_column_homogeneous(true);
                for (i, p) in list.iter().enumerate() {
                    let c = gtk::CheckButton::with_label(p);
                    c.add_css_class("lemi-mono");
                    fb.attach(&c, (i % 3) as i32, (i / 3) as i32, 1, 1);
                    privs.push((p.to_string(), c));
                }
                pbox.append(&fb);
            }
            if op == "grant" {
                let row = util::hbox(8);
                row.set_margin_top(6);
                let sw = gtk::Switch::new();
                sw.set_valign(gtk::Align::Center);
                row.append(&sw);
                let l = util::label("WITH GRANT OPTION");
                l.add_css_class("lemi-mono");
                row.append(&l);
                row.append(&util::info_tip(&tr("dbusers.withGrantTip")));
                pbox.append(&row);
                with_grant = Some(sw);
            }
            root.append(&pbox);
            all = Some(a);
        }
        let f = Rc::new(OpForm { root, op: op.to_string(), user, host, pw, db, table, all, privs, with_grant });
        // ALL PRIVILEGES 勾上时其他权限置灰；范围变化时去掉不允许的权限
        if let Some(a) = &f.all {
            let w = Rc::downgrade(&f);
            a.connect_toggled(move |_| {
                if let Some(f) = w.upgrade() {
                    f.update_privs();
                }
            });
        }
        if let Some(db) = &f.db {
            let (w, vw) = (Rc::downgrade(&f), Rc::downgrade(view));
            db.dd.connect_selected_notify(move |_| {
                let (Some(f), Some(view)) = (w.upgrade(), vw.upgrade()) else { return };
                f.on_db_changed(&view);
            });
            // 库列表（取不到时只能选全部库）
            let (w, server, cid) = (Rc::downgrade(&f), view.server.clone(), view.conn.id.clone());
            glib::spawn_future_local(async move {
                let Ok(v) = api::get(&server, &format!("/connections/{}/databases", api::enc(&cid))).await else { return };
                let Some(f) = w.upgrade() else { return };
                let Some(db) = &f.db else { return };
                let mut opts = vec![("*".to_string(), tr("dbusers.allDatabases"))];
                opts.extend(api::arr(&v, "databases").iter().map(|d| api::s(d, "name").to_string()).filter(|n| !n.is_empty()).map(|n| (n.clone(), n)));
                let cur = db.value();
                db.set(opts, &cur);
            });
        }
        if let Some(t) = &f.table {
            let w = Rc::downgrade(&f);
            t.dd.connect_selected_notify(move |_| {
                if let Some(f) = w.upgrade() {
                    f.update_privs();
                }
            });
        }
        f.update_privs();
        f
    }

    fn on_db_changed(self: &Rc<Self>, view: &Rc<MysqlView>) {
        let db = self.db.as_ref().map(|d| d.value()).unwrap_or_default();
        if let Some(t) = &self.table {
            t.set(vec![(String::new(), tr("dbusers.allTables"))], "");
            t.dd.set_sensitive(db != "*" && !db.is_empty());
            if db != "*" && !db.is_empty() {
                let (w, server, cid) = (Rc::downgrade(self), view.server.clone(), view.conn.id.clone());
                glib::spawn_future_local(async move {
                    let Ok(v) = api::get(&server, &format!("/connections/{}/databases/{}/objects", api::enc(&cid), api::enc(&db))).await else { return };
                    let Some(f) = w.upgrade() else { return };
                    let Some(t) = &f.table else { return };
                    // 库又换了就丢弃
                    if f.db.as_ref().map(|d| d.value()).as_deref() != Some(db.as_str()) {
                        return;
                    }
                    let mut opts = vec![(String::new(), tr("dbusers.allTables"))];
                    opts.extend(api::arr(&v, "tables").iter().map(|x| api::s(x, "name").to_string()).filter(|n| !n.is_empty()).map(|n| (n.clone(), n)));
                    t.set(opts, "");
                });
            }
        }
        self.update_privs();
    }

    fn scope(&self) -> super::privs::Scope {
        let db = self.db.as_ref().map(|d| d.value()).unwrap_or_default();
        let table = self.table.as_ref().map(|t| t.value()).unwrap_or_default();
        scope_of(&db, &table)
    }

    fn all_on(&self) -> bool {
        self.all.as_ref().map(|a| a.is_active()).unwrap_or(false)
    }

    fn update_privs(&self) {
        let scope = self.scope();
        let all = self.all_on();
        for (p, c) in &self.privs {
            let ok = allowed_at(p, scope);
            if !ok {
                c.set_active(false);
            }
            c.set_sensitive(ok && !all);
            c.set_tooltip_text(if ok { None } else { Some(tr("dbusers.notAtScope")) }.as_deref());
        }
    }

    fn password(&self) -> String {
        self.pw.as_ref().map(|p| p.text()).unwrap_or_default()
    }

    fn privileges(&self) -> Vec<String> {
        if self.all_on() {
            return vec!["ALL PRIVILEGES".into()];
        }
        self.privs.iter().filter(|(_, c)| c.is_active() && c.is_sensitive()).map(|(p, _)| p.clone()).collect()
    }

    fn params(&self) -> Value {
        let user = self.user.text().trim().to_string();
        let host = {
            let h = self.host.text().trim().to_string();
            if h.is_empty() {
                "%".to_string()
            } else {
                h
            }
        };
        let db = self.db.as_ref().map(|d| d.value()).unwrap_or_else(|| "*".into());
        let table = self.table.as_ref().map(|t| t.value()).unwrap_or_default();
        match self.op.as_str() {
            "create" | "password" => json!({"user": user, "host": host, "password": self.password()}),
            "readonly" => json!({"user": user, "host": host, "password": self.password(), "database": if db == "*" { String::new() } else { db }}),
            "grant" => json!({"user": user, "host": host, "privileges": self.privileges(), "database": db, "table": table, "with_grant": self.with_grant.as_ref().map(|s| s.is_active()).unwrap_or(false)}),
            "revoke" => json!({"user": user, "host": host, "privileges": self.privileges(), "database": db, "table": table}),
            _ => json!({"user": user, "host": host}),
        }
    }

    fn check(&self) -> Option<String> {
        if self.user.text().trim().is_empty() {
            return Some(tr("dbusers.err.user"));
        }
        let n = self.password().chars().count();
        match self.op.as_str() {
            "create" | "password" if n < 8 => return Some(trf!("dbusers.err.password", n = 8)),
            "readonly" if n < 12 => return Some(trf!("dbusers.err.password", n = 12)),
            "grant" | "revoke" if self.privileges().is_empty() => return Some(tr("dbusers.err.privs")),
            _ => {}
        }
        None
    }
}
