//! 通用账号页（MySQL 以外有账号能力的驱动）：按 GET /accounts 的元数据渲染——左侧账号列表（第二行是其他列的摘要），
//! 右侧选中账号的属性与授权 / 规则（GET /accounts/detail）；列表操作（新建、一键只读账号）在工具栏，
//! 行操作（授权、改口令、删除……）在详情头部，表单按字段描述生成，先 POST /accounts/plan 预览（口令已打码）再执行。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::common::{account_row, code_view, run_flow, section_head, shell, ExecResult, Fut, OpFlow, PreviewData, Shell};
use crate::core::ctx::ctx;
use crate::core::model::{Conn, FormField};
use crate::core::{api, tr};
use crate::features::monitor::format::{self, loc_of};
use crate::features::monitor::table::{popup_menu, MenuItem};
use crate::trf;
use crate::widgets::form::FormRenderer;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

/// 一个账号操作（AccountOp）。
#[derive(Clone)]
pub struct Op {
    pub id: String,
    pub label: String,
    pub scope: String,
    pub danger: bool,
    pub fields: Vec<FormField>,
}

/// 账号页元数据（AccountsInfo）。
#[derive(Clone, Default)]
struct Info {
    title: String,
    columns: Vec<Value>,
    key: Vec<String>,
    ops: Vec<Op>,
}

impl Info {
    fn parse(v: &Value) -> Self {
        Info {
            title: format::loc(api::s(v, "title"), api::s(v, "title_en")),
            columns: api::arr(v, "columns").to_vec(),
            key: api::arr(v, "key").iter().filter_map(|k| k.as_str().map(String::from)).collect(),
            ops: api::arr(v, "ops")
                .iter()
                .map(|o| Op {
                    id: api::s(o, "id").to_string(),
                    label: loc_of(o),
                    scope: api::s(o, "scope").to_string(),
                    danger: api::b(o, "danger"),
                    fields: serde_json::from_value(o.get("fields").cloned().unwrap_or(Value::Null)).unwrap_or_default(),
                })
                .collect(),
        }
    }

    fn list_ops(&self) -> Vec<Op> {
        self.ops.iter().filter(|o| o.scope == "list").cloned().collect()
    }

    fn row_ops(&self) -> Vec<Op> {
        self.ops.iter().filter(|o| o.scope == "row").cloned().collect()
    }
}

pub struct GenericView {
    pub shell: Shell,
    server: String,
    conn: Conn,
    ops_box: gtk::Box,
    info: RefCell<Option<Info>>,
    accounts: RefCell<Vec<Value>>,
    selected: RefCell<String>,
    rebuilding: Cell<bool>,
    list_busy: Cell<bool>,
    query: Rc<RefCell<String>>,
    haystack: Rc<RefCell<HashMap<String, String>>>,
    name: gtk::Label,
    first_op: gtk::Button,
    props: gtk::Grid,
    detail_stack: gtk::Stack,
    detail_err: gtk::Label,
    detail_holder: gtk::Box,
    detail_ed: RefCell<Option<(String, Rc<SqlEditor>)>>,
    detail_text: RefCell<String>,
    detail_seq: Cell<u64>,
    detail_loaded: Cell<bool>,
    me: RefCell<Weak<GenericView>>,
}

/// 列的显示名。
fn col_label(c: &Value) -> String {
    loc_of(c)
}

impl GenericView {
    pub fn new(server: &str, conn: &Conn) -> Rc<Self> {
        let shell = shell(conn, &tr("dbusers.title"));
        let ops_box = util::hbox(6);
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        shell.actions.append(&ops_box);
        shell.actions.append(&refresh);
        let head = util::hbox(10);
        head.add_css_class("lemi-acct-head");
        let name = util::label("");
        name.add_css_class("lemi-mono");
        name.add_css_class("lemi-acct-name");
        name.set_selectable(true);
        util::ellipsize(&name);
        name.set_hexpand(true);
        head.append(&name);
        let first_op = gtk::Button::with_label("");
        first_op.set_valign(gtk::Align::Center);
        first_op.set_visible(false);
        let more = util::icon_button("more", &tr("common.more"));
        head.append(&first_op);
        head.append(&more);
        shell.detail.append(&head);
        let props = gtk::Grid::new();
        props.set_column_spacing(24);
        props.set_column_homogeneous(true);
        props.set_margin_top(10);
        props.set_margin_start(16);
        props.set_margin_end(16);
        shell.detail.append(&props);
        let body = util::vbox(8);
        util::margin(&body, 16);
        body.set_vexpand(true);
        let (title_row, detail_refresh) = section_head(&tr("dbusers.detail"));
        body.append(&title_row);
        let detail_stack = gtk::Stack::new();
        detail_stack.set_vexpand(true);
        let gl = util::vbox(0);
        gl.set_valign(gtk::Align::Start);
        gl.append(&util::spinner());
        detail_stack.add_named(&gl, Some("loading"));
        let detail_err = util::message_box("error", "");
        detail_err.set_valign(gtk::Align::Start);
        detail_stack.add_named(&detail_err, Some("error"));
        let empty = util::muted_line(&tr("dbusers.noDetail"));
        empty.set_valign(gtk::Align::Start);
        detail_stack.add_named(&empty, Some("empty"));
        let detail_holder = util::vbox(0);
        detail_holder.set_vexpand(true);
        detail_stack.add_named(&detail_holder, Some("text"));
        body.append(&detail_stack);
        shell.detail.append(&body);
        let v = Rc::new(GenericView {
            shell,
            server: server.to_string(),
            conn: conn.clone(),
            ops_box,
            info: RefCell::new(None),
            accounts: RefCell::new(Vec::new()),
            selected: RefCell::new(String::new()),
            rebuilding: Cell::new(false),
            list_busy: Cell::new(false),
            query: Rc::new(RefCell::new(String::new())),
            haystack: Rc::new(RefCell::new(HashMap::new())),
            name,
            first_op: first_op.clone(),
            props,
            detail_stack,
            detail_err,
            detail_holder,
            detail_ed: RefCell::new(None),
            detail_text: RefCell::new(String::new()),
            detail_seq: Cell::new(0),
            detail_loaded: Cell::new(false),
            me: RefCell::new(Weak::new()),
        });
        v.me.replace(Rc::downgrade(&v));
        let w = Rc::downgrade(&v);
        refresh.connect_clicked(move |_| {
            if let Some(v) = w.upgrade() {
                v.load_accounts(false);
                v.load_detail();
            }
        });
        let w = Rc::downgrade(&v);
        detail_refresh.connect_clicked(move |_| {
            if let Some(v) = w.upgrade() {
                v.load_detail();
            }
        });
        let w = Rc::downgrade(&v);
        first_op.connect_clicked(move |_| {
            if let Some(v) = w.upgrade() {
                if let Some(op) = v.info.borrow().as_ref().and_then(|i| i.row_ops().into_iter().next()) {
                    v.start_op(&op.id);
                }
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
            let (q, hay) = (v.query.clone(), v.haystack.clone());
            v.shell.list.set_filter_func(move |row| {
                let q = q.borrow();
                q.is_empty() || hay.borrow().get(row.widget_name().as_str()).map(|t| t.contains(q.as_str())).unwrap_or(false)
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

    pub fn start(self: &Rc<Self>) {
        self.shell.show_main();
        self.shell.show_detail(false);
        if self.info.borrow().is_none() {
            self.load_accounts(true);
        }
    }

    fn key_cols(&self) -> Vec<String> {
        self.info.borrow().as_ref().map(|i| i.key.clone()).unwrap_or_default()
    }

    /// 账号的键（JSON 对象，按键列）。
    fn key_of(&self, a: &Value) -> String {
        let mut m = Map::new();
        for k in self.key_cols() {
            m.insert(k.clone(), json!(a.get(&k).map(format::text).unwrap_or_default()));
        }
        Value::Object(m).to_string()
    }

    fn name_of(&self, a: &Value) -> String {
        self.key_cols().iter().map(|k| a.get(k).map(format::text).unwrap_or_default()).collect::<Vec<_>>().join("@")
    }

    /// 列表第二行：其他列的值（布尔列为真时显示列名）。
    fn summary_of(&self, a: &Value) -> String {
        let keys = self.key_cols();
        let info = self.info.borrow();
        let Some(info) = info.as_ref() else { return String::new() };
        info.columns
            .iter()
            .filter(|c| !keys.iter().any(|k| k == api::s(c, "key")))
            .filter_map(|c| match a.get(api::s(c, "key")) {
                Some(Value::Bool(true)) => Some(col_label(c)),
                None | Some(Value::Null) | Some(Value::Bool(false)) => None,
                Some(Value::String(s)) if s.is_empty() => None,
                Some(v) => Some(format::format_cell(api::s(c, "kind"), v)),
            })
            .collect::<Vec<_>>()
            .join(" · ")
    }

    fn update_placeholder(&self) {
        let n = self.accounts.borrow().len();
        self.shell.placeholder.set_text(&tr(if n == 0 { "dbusers.noUsers" } else { "dbusers.noMatch" }));
    }

    fn load_accounts(self: &Rc<Self>, first: bool) {
        if self.list_busy.get() {
            return;
        }
        self.list_busy.set(true);
        if first {
            self.shell.list_loading();
        }
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = api::get(&me.server, &format!("/connections/{}/accounts", api::enc(&me.conn.id))).await;
            me.list_busy.set(false);
            match r {
                Ok(v) => me.apply(&v),
                Err(e) => me.shell.list_error(&e.text()),
            }
        });
    }

    fn apply(self: &Rc<Self>, v: &Value) {
        let info = Info::parse(v.get("info").unwrap_or(&Value::Null));
        let first = self.info.borrow().is_none();
        self.shell.kind.set_text(if info.title.is_empty() { tr("dbusers.title") } else { info.title.clone() }.as_str());
        self.info.replace(Some(info));
        if first {
            self.render_ops();
        }
        self.accounts.replace(api::arr(v, "accounts").to_vec());
        self.render_list();
        self.shell.list_ready();
    }

    /// 工具栏上的列表操作（第一个是主要按钮）。
    fn render_ops(self: &Rc<Self>) {
        util::clear_box(&self.ops_box);
        let ops = self.info.borrow().as_ref().map(|i| i.list_ops()).unwrap_or_default();
        for (i, op) in ops.iter().enumerate() {
            let b = util::button(Some(if i == 0 { "plus" } else { "shield" }), &op.label);
            if i > 0 {
                b.add_css_class("flat");
            }
            let (w, id) = (Rc::downgrade(self), op.id.clone());
            b.connect_clicked(move |_| {
                if let Some(v) = w.upgrade() {
                    v.start_op(&id);
                }
            });
            // 主要操作（第一个）排在最右、紧挨刷新按钮，与 MySQL 账号页一致
            self.ops_box.prepend(&b);
        }
        let first = self.info.borrow().as_ref().and_then(|i| i.row_ops().into_iter().next());
        match first {
            Some(op) => {
                self.first_op.set_label(&op.label);
                self.first_op.remove_css_class("destructive-action");
                if op.danger {
                    self.first_op.add_css_class("destructive-action");
                }
                self.first_op.set_visible(true);
            }
            None => self.first_op.set_visible(false),
        }
    }

    fn render_list(self: &Rc<Self>) {
        self.rebuilding.set(true);
        self.shell.clear_list();
        self.haystack.borrow_mut().clear();
        let sel = self.selected.borrow().clone();
        let mut found = false;
        let accounts = self.accounts.borrow().clone();
        for a in &accounts {
            let key = self.key_of(a);
            let name = self.name_of(a);
            let shown = if name.is_empty() { tr("dbusers.anonymous") } else { name };
            let row = account_row(&key, &shown, "", &self.summary_of(a), false);
            self.haystack.borrow_mut().insert(key.clone(), a.to_string().to_lowercase());
            self.shell.list.append(&row);
            if key == sel {
                self.shell.list.select_row(Some(&row));
                found = true;
            }
        }
        self.rebuilding.set(false);
        self.shell.foot.set_text(&trf!("dbusers.count", n = accounts.len()));
        self.update_placeholder();
        if !found && !sel.is_empty() {
            self.selected.replace(String::new());
            self.shell.show_detail(false);
        } else if found {
            self.render_head();
        }
    }

    fn selected_account(&self) -> Option<Value> {
        let k = self.selected.borrow().clone();
        self.accounts.borrow().iter().find(|a| self.key_of(a) == k).cloned()
    }

    /// 按名称（键列用 @ 连接）找账号的键（自测用）。
    pub fn key_for_name(&self, name: &str) -> Option<String> {
        self.accounts.borrow().iter().find(|a| self.name_of(a) == name).map(|a| self.key_of(a))
    }

    pub fn select(self: &Rc<Self>, key: &str) {
        if *self.selected.borrow() == key && self.detail_loaded.get() {
            return;
        }
        self.selected.replace(key.to_string());
        if self.selected_account().is_none() {
            self.shell.show_detail(false);
            return;
        }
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
        self.load_detail();
    }

    fn render_head(&self) {
        let Some(a) = self.selected_account() else { return };
        self.name.set_text(&self.name_of(&a));
        while let Some(c) = self.props.first_child() {
            self.props.remove(&c);
        }
        let cols = self.info.borrow().as_ref().map(|i| i.columns.clone()).unwrap_or_default();
        let ncol = if cols.len() > 6 { 3 } else { 2 };
        let per = cols.len().div_ceil(ncol).max(1);
        for (i, c) in cols.iter().enumerate() {
            let row = util::hbox(12);
            row.add_css_class("lemi-prop");
            let k = util::label(&col_label(c));
            k.add_css_class("lemi-muted");
            row.append(&k);
            let v = match a.get(api::s(c, "key")) {
                Some(Value::Bool(b)) => tr(if *b { "common.yes" } else { "common.no" }),
                Some(v) => format::format_cell(api::s(c, "kind"), v),
                None => "—".into(),
            };
            let vl = util::label(&v);
            vl.set_hexpand(true);
            vl.set_xalign(1.0);
            util::ellipsize(&vl);
            vl.set_tooltip_text(Some(&v));
            row.append(&vl);
            self.props.attach(&row, (i / per) as i32, (i % per) as i32, 1, 1);
        }
    }

    pub fn load_detail(self: &Rc<Self>) {
        if self.selected_account().is_none() {
            return;
        }
        let key = self.selected.borrow().clone();
        let n = self.detail_seq.get() + 1;
        self.detail_seq.set(n);
        self.detail_loaded.set(false);
        if self.detail_text.borrow().is_empty() {
            self.detail_stack.set_visible_child_name("loading");
        } else {
            self.detail_holder.set_opacity(0.55);
        }
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = api::get_q(&me.server, &format!("/connections/{}/accounts/detail", api::enc(&me.conn.id)), json!({"key": key})).await;
            if me.detail_seq.get() != n {
                return;
            }
            me.detail_loaded.set(true);
            me.detail_holder.set_opacity(1.0);
            match r {
                Ok(v) => {
                    let lines: Vec<String> = api::arr(&v, "lines").iter().filter_map(|x| x.as_str().map(String::from)).collect();
                    let text = lines.join("\n");
                    let lang = {
                        let l = api::s(&v, "language");
                        if l.is_empty() {
                            me.language()
                        } else {
                            l.to_string()
                        }
                    };
                    if text.is_empty() {
                        me.detail_stack.set_visible_child_name("empty");
                    } else {
                        me.show_text(&lang, &text);
                        me.detail_stack.set_visible_child_name("text");
                    }
                    me.detail_text.replace(text);
                }
                Err(e) => {
                    me.detail_err.set_text(&e.text());
                    me.detail_stack.set_visible_child_name("error");
                }
            }
        });
    }

    /// 详情文字（语言变了才换编辑器）。
    fn show_text(&self, lang: &str, text: &str) {
        let same = self.detail_ed.borrow().as_ref().map(|(l, _)| l == lang).unwrap_or(false);
        if !same {
            util::clear_box(&self.detail_holder);
            let ed = code_view(lang);
            ed.root.set_vexpand(true);
            self.detail_holder.append(&ed.root);
            self.detail_ed.replace(Some((lang.to_string(), ed)));
        }
        if let Some((_, ed)) = self.detail_ed.borrow().as_ref() {
            ed.set_text(text);
        }
    }

    /// 连接的查询语言（预览语句着色用）。
    fn language(&self) -> String {
        ctx().driver(&self.server, &self.conn.driver).map(|d| d.language()).unwrap_or_else(|| format!("sql:{}", self.conn.driver))
    }

    fn detail_menu(self: &Rc<Self>) -> Vec<MenuItem> {
        let ops = self.info.borrow().as_ref().map(|i| i.row_ops()).unwrap_or_default();
        let mut items = Vec::new();
        for op in ops.iter().skip(1).filter(|o| !o.danger) {
            let (w, id) = (Rc::downgrade(self), op.id.clone());
            items.push(MenuItem::new(&op.label, move || {
                if let Some(v) = w.upgrade() {
                    v.start_op(&id);
                }
            }));
        }
        let text = self.detail_text.borrow().clone();
        let has = !text.is_empty();
        items.push(
            MenuItem::new(&tr("dbusers.copyDetail"), move || {
                util::copy_text(&text);
                util::toast_info(&tr("common.copied"));
            })
            .enabled(has),
        );
        for op in ops.iter().skip(1).filter(|o| o.danger) {
            let (w, id) = (Rc::downgrade(self), op.id.clone());
            items.push(
                MenuItem::new(&op.label, move || {
                    if let Some(v) = w.upgrade() {
                        v.start_op(&id);
                    }
                })
                .danger(),
            );
        }
        items
    }

    pub fn loaded(&self) -> bool {
        self.info.borrow().is_some()
    }

    pub fn detail_loaded(&self) -> bool {
        self.detail_loaded.get()
    }

    pub fn has_account(&self, name: &str) -> bool {
        self.key_for_name(name).is_some()
    }

    /// 打开某个操作的对话框。
    pub fn start_op(self: &Rc<Self>, op_id: &str) {
        let Some(op) = self.info.borrow().as_ref().and_then(|i| i.ops.iter().find(|o| o.id == op_id).cloned()) else { return };
        let me = self.clone();
        glib::spawn_future_local(async move {
            me.run_op(op).await;
        });
    }

    async fn run_op(self: &Rc<Self>, op: Op) {
        // 行操作自动带上选中账号的键
        let mut base = Map::new();
        if op.scope == "row" {
            let Some(a) = self.selected_account() else { return };
            for k in self.key_cols() {
                base.insert(k.clone(), a.get(&k).cloned().unwrap_or(Value::Null));
            }
        }
        let form = if op.fields.is_empty() { None } else { Some(FormRenderer::new(&op.fields, &Value::Null, &[], None, None)) };
        let params: Rc<dyn Fn() -> Value> = {
            let (form, base) = (form.clone(), base.clone());
            Rc::new(move || {
                let mut p = base.clone();
                if let Some(f) = &form {
                    if let Value::Object(m) = f.values() {
                        p.extend(m);
                    }
                }
                Value::Object(p)
            })
        };
        let (server, cid) = (self.server.clone(), self.conn.id.clone());
        let preview: Rc<dyn Fn() -> Fut<Result<PreviewData, String>>> = {
            let (params, server, cid, id) = (params.clone(), server.clone(), cid.clone(), op.id.clone());
            Rc::new(move || {
                let body = json!({"op": id, "params": params(), "execute": false});
                let (server, cid) = (server.clone(), cid.clone());
                Box::pin(async move {
                    let v = api::post(&server, &format!("/connections/{}/accounts/plan", api::enc(&cid)), body).await.map_err(|e| e.text())?;
                    Ok(PreviewData {
                        statements: api::arr(&v, "statements").iter().filter_map(|x| x.as_str().map(String::from)).collect(),
                        warnings: api::arr(&v, "warnings").iter().filter_map(|x| x.as_str().map(String::from)).collect(),
                        atomic: v.get("atomic").and_then(Value::as_bool).unwrap_or(true),
                    })
                })
            })
        };
        let execute: Rc<dyn Fn() -> Fut<Result<ExecResult, String>>> = {
            let (params, server, cid, id, label, w) = (params.clone(), server.clone(), cid.clone(), op.id.clone(), op.label.clone(), Rc::downgrade(self));
            Rc::new(move || {
                let body = json!({"op": id, "params": params(), "execute": true});
                let (server, cid, label, w) = (server.clone(), cid.clone(), label.clone(), w.clone());
                Box::pin(async move {
                    let v = api::post(&server, &format!("/connections/{}/accounts/plan", api::enc(&cid)), body).await.map_err(|e| e.text())?;
                    let failed = v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
                    if let Some(view) = w.upgrade() {
                        view.reload_after_op();
                    }
                    if failed >= 0 {
                        return Err(trf!("dbusers.stepFailed", n = failed + 1, applied = api::i(&v, "applied"), err = api::s(&v, "error")));
                    }
                    util::toast_ok(&trf!("dbusers.opDone", op = label));
                    Ok(ExecResult::Close)
                })
            })
        };
        let validate: Rc<dyn Fn() -> Option<String>> = {
            let form = form.clone();
            Rc::new(move || form.as_ref().and_then(|f| f.missing_required()).map(|l| trf!("dbusers.err.field", field = l)))
        };
        let can_exec = self.conn.can_manage() && !self.conn.read_only;
        let flow = OpFlow {
            title: op.label.clone(),
            width: 540,
            form: form.as_ref().map(|f| f.root.clone().upcast()),
            validate,
            preview,
            execute,
            language: self.language(),
            can_exec,
            exec_note: tr(if self.conn.read_only { "dbusers.readOnlyConn" } else { "dbusers.needManage" }),
            danger: op.danger,
            prod_name: if self.conn.is_prod() { Some(self.conn.name.clone()) } else { None },
            top_warning: None,
        };
        run_flow(util::root_window(&self.shell.root), flow).await;
    }

    /// 操作之后重新取账号列表；选中的账号还在时刷新详情，不在了回到「选择账号」。
    fn reload_after_op(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            if let Ok(v) = api::get(&me.server, &format!("/connections/{}/accounts", api::enc(&me.conn.id))).await {
                me.apply(&v);
            }
            if me.selected_account().is_some() {
                me.load_detail();
            } else {
                me.selected.replace(String::new());
                me.shell.show_detail(false);
            }
        });
    }
}
