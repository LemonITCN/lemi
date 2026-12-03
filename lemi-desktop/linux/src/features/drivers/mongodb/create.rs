//! 新建库、新建集合（接管 /nav 动作 create_database、new_collection；参数同网页版 ui.ts 的 actionFields，
//! docs/drivers/mongodb.md §8）：
//!   新建库：库名 + 第一个集合（MongoDB 的库在第一个集合创建时才存在；库名也可以写成「库名.集合名」）；
//!   新建集合：集合名 + 集合选项（JSON 文本原样作为字符串传，服务端保序解析；可插入常用选项的模板）。
//! 填完先预览将执行的命令（POST /actions execute=false），确认后执行（execute=true）；改了参数要重新预览才能执行。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use sourceview5::prelude::*;
use serde_json::{json, Value};

use super::ojson;
use crate::core::model::Conn;
use crate::core::{api, tr};
use crate::features::drivers::NodeCtx;
use crate::trf;
use crate::widgets::dialogs::Dialog;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

/// 对话框要的上下文（从对象树节点来；自测时直接构造）。
#[derive(Clone)]
pub struct Target {
    pub server: String,
    pub conn: Conn,
    pub catalog: String,
    /// 节点所在的库（新建集合建在这个库里）
    pub db: String,
}

impl Target {
    pub fn of(ctx: &NodeCtx) -> Self {
        let db = {
            let d = ctx.db();
            if d.is_empty() && crate::core::api::s(&ctx.node, "kind") == "database" {
                crate::core::api::s(&ctx.node, "name").to_string()
            } else {
                d
            }
        };
        Target { server: ctx.server.clone(), conn: ctx.conn.clone(), catalog: ctx.catalog(), db }
    }
}

/// 打开对话框；执行成功后调用 `done`（刷新对象树）。
pub fn open(t: Target, action: &str, done: Rc<dyn Fn()>) {
    let action = action.to_string();
    glib::spawn_future_local(async move {
        let d = CreateDialog::new(t, &action);
        d.dialog.window.present();
        d.name.grab_focus();
        if d.wait().await {
            done();
        }
    });
}

pub struct CreateDialog {
    t: Target,
    action: String,
    pub dialog: Rc<Dialog>,
    name: gtk::Entry,
    coll: Option<gtk::Entry>,
    options: Option<Rc<SqlEditor>>,
    plan_box: gtk::Box,
    plan_notes: gtk::Box,
    plan_view: Rc<SqlEditor>,
    err: gtk::Label,
    preview_btn: gtk::Button,
    run_btn: gtk::Button,
    /// 已预览的参数（预览之后改了参数就清掉，必须重新预览才能执行）
    planned: RefCell<Option<Value>>,
    busy: Cell<bool>,
}

/// 集合选项的模板（文案键, JSON）。
const TEMPLATES: [(&str, &str); 5] = [
    ("linux.mongo.tpl.capped", r#"{"capped": true, "size": 1048576, "max": 10000}"#),
    ("linux.mongo.tpl.timeseries", r#"{"timeseries": {"timeField": "ts", "metaField": "meta", "granularity": "seconds"}, "expireAfterSeconds": 2592000}"#),
    ("linux.mongo.tpl.clustered", r#"{"clusteredIndex": {"key": {"_id": 1}, "unique": true}}"#),
    ("designer.col.collation", r#"{"collation": {"locale": "zh", "strength": 2}}"#),
    (
        "structure.validator",
        r#"{"validator": {"$jsonSchema": {"bsonType": "object", "required": ["name"], "properties": {"name": {"bsonType": "string"}}}}, "validationLevel": "strict", "validationAction": "error"}"#,
    ),
];

impl CreateDialog {
    pub fn new(t: Target, action: &str) -> Rc<Self> {
        let is_db = action == "create_database";
        let title = if is_db { tr("explorer.actTitle.create_database") } else { trf!("explorer.actTitle.new_collection", name = t.db) };
        let d = Dialog::new(None, &title, 600);
        let form = util::FormGrid::new();
        let name = util::entry("", if is_db { "app" } else { "orders" });
        name.add_css_class("lemi-mono");
        name.set_activates_default(true);
        let mut coll = None;
        let mut options = None;
        if is_db {
            form.add(&tr("linux.mongo.act.dbName"), "", &name);
            let c = util::entry("", "items");
            c.add_css_class("lemi-mono");
            c.set_activates_default(true);
            form.add(&tr("mongodb.act.collection"), &tr("linux.mongo.act.firstCollHint"), &c);
            coll = Some(c);
            d.content.append(&form.grid);
        } else {
            form.add(&tr("linux.mongo.act.collName"), "", &name);
            d.content.append(&form.grid);
            // 集合选项：标题行（说明、模板菜单）+ JSON 编辑器
            let head = util::hbox(2);
            let l = gtk::Label::new(Some(&tr("mongodb.act.options")));
            l.add_css_class("lemi-form-label");
            head.append(&l);
            head.append(&util::info_tip(&tr("linux.mongo.act.optionsHint")));
            head.append(&util::spacer());
            let tpl = gtk::MenuButton::new();
            let tb = util::hbox(6);
            tb.append(&crate::core::icons::image("template", 16));
            tb.append(&gtk::Label::new(Some(&tr("linux.mongo.act.template"))));
            tpl.set_child(Some(&tb));
            tpl.set_has_frame(false);
            head.append(&tpl);
            d.content.append(&head);
            let ed = SqlEditor::new("json", true);
            ed.set_line_numbers_fixed(false);
            ed.view.set_highlight_current_line(false);
            ed.root.add_css_class("lemi-code-block");
            ed.root.set_size_request(-1, 150);
            ed.root.set_vexpand(true);
            d.content.append(&ed.root);
            let pop = gtk::Popover::new();
            let list = util::vbox(0);
            pop.set_child(Some(&list));
            tpl.set_popover(Some(&pop));
            options = Some((ed, list, pop));
        }

        // 预览：警告 + 将执行的命令
        let plan_box = util::vbox(6);
        plan_box.set_visible(false);
        let plan_notes = util::vbox(4);
        plan_box.append(&plan_notes);
        let plan_view = SqlEditor::new("mongo", false);
        super::read_only_view(&plan_view);
        plan_view.root.add_css_class("lemi-code-block");
        plan_view.root.set_size_request(-1, 84);
        plan_view.root.set_vexpand(false);
        plan_box.append(&plan_view.root);
        d.content.append(&plan_box);
        let err = util::message_box("error", "");
        err.set_visible(false);
        d.content.append(&err);

        d.add_button(&tr("common.cancel"), "cancel", "");
        let preview_btn = d.add_button(&tr("explorer.actPreview"), "preview", "");
        let run_btn = d.add_button(&tr("explorer.actRun"), "run", if t.conn.is_prod() { "danger" } else { "primary" });
        run_btn.set_sensitive(false);
        d.set_default(&preview_btn);

        let (opt_ed, tpl_list, tpl_pop) = match options {
            Some((e, l, p)) => (Some(e), Some(l), Some(p)),
            None => (None, None, None),
        };
        let me = Rc::new(CreateDialog {
            t,
            action: action.to_string(),
            dialog: d,
            name,
            coll,
            options: opt_ed,
            plan_box,
            plan_notes,
            plan_view,
            err,
            preview_btn,
            run_btn,
            planned: RefCell::new(None),
            busy: Cell::new(false),
        });
        // 参数改了：之前的预览作废
        {
            let w = Rc::downgrade(&me);
            me.name.connect_changed(move |_| {
                if let Some(m) = w.upgrade() {
                    m.invalidate();
                }
            });
            if let Some(c) = &me.coll {
                let w = Rc::downgrade(&me);
                c.connect_changed(move |_| {
                    if let Some(m) = w.upgrade() {
                        m.invalidate();
                    }
                });
            }
            if let Some(e) = &me.options {
                let w = Rc::downgrade(&me);
                e.connect_changed(move || {
                    if let Some(m) = w.upgrade() {
                        m.invalidate();
                    }
                });
            }
            // 预览或执行进行中不让关（等结果回来）
            let w = Rc::downgrade(&me);
            me.dialog.window.connect_close_request(move |_| match w.upgrade() {
                Some(m) if m.busy.get() => glib::Propagation::Stop,
                _ => glib::Propagation::Proceed,
            });
        }
        if let (Some(list), Some(pop)) = (tpl_list, tpl_pop) {
            for (key, tpl) in TEMPLATES {
                let b = gtk::Button::with_label(&tr(key));
                b.add_css_class("flat");
                if let Some(l) = b.child().and_downcast::<gtk::Label>() {
                    l.set_xalign(0.0);
                }
                let w = Rc::downgrade(&me);
                let pop = pop.clone();
                b.connect_clicked(move |_| {
                    pop.popdown();
                    if let Some(m) = w.upgrade() {
                        m.merge_template(tpl);
                    }
                });
                list.append(&b);
            }
        }
        me
    }

    fn is_db(&self) -> bool {
        self.action == "create_database"
    }

    /// 等用户操作到关闭；执行成功返回 true。
    pub async fn wait(self: &Rc<Self>) -> bool {
        loop {
            match self.dialog.run().await.as_deref() {
                Some("preview") => self.preview().await,
                Some("run") => {
                    if self.run().await {
                        self.dialog.close();
                        return true;
                    }
                }
                _ => {
                    if self.busy.get() {
                        continue;
                    }
                    self.dialog.close();
                    return false;
                }
            }
        }
    }

    // ---------- 参数 ----------

    /// 表单 → params（同网页版 actionParams：必填为空、JSON 不合法时就地报错，返回 None）。
    fn params(&self) -> Option<Value> {
        let name = self.name.text().trim().to_string();
        if name.is_empty() {
            return self.bad(&tr(if self.is_db() { "linux.mongo.act.dbName" } else { "linux.mongo.act.collName" }));
        }
        let mut p = json!({"name": name});
        if let Some(c) = &self.coll {
            let coll = c.text().trim().to_string();
            // 库名写成「库名.集合名」时第一个集合可以不填（服务端拆开）
            if coll.is_empty() && !name.contains('.') {
                return self.bad(&tr("mongodb.act.collection"));
            }
            if !coll.is_empty() {
                p["collection"] = json!(coll);
            }
            return Some(p);
        }
        if let Some(ed) = &self.options {
            let text = ed.text().trim().to_string();
            if !text.is_empty() {
                match ojson::parse(&text) {
                    Ok(n) if n.is_obj() => {}
                    Ok(_) => return self.bad(&tr("mongodb.act.options")),
                    Err(e) => {
                        self.show_err(&e.text());
                        let b = &ed.buffer;
                        b.place_cursor(&b.iter_at_offset(e.pos as i32));
                        ed.grab_focus();
                        return None;
                    }
                }
                // 原文照传：集合选项的字段顺序保留
                p["options"] = json!(text);
            }
        }
        Some(p)
    }

    fn bad(&self, field: &str) -> Option<Value> {
        self.show_err(&trf!("explorer.actFieldBad", field = field));
        None
    }

    fn body(&self, params: &Value, execute: bool) -> Value {
        let mut b = json!({"action": self.action, "db": self.t.db, "table": "", "params": params, "execute": execute});
        if !self.t.catalog.is_empty() {
            b["catalog"] = json!(self.t.catalog);
        }
        b
    }

    // ---------- 预览与执行 ----------

    async fn preview(&self) {
        if self.busy.get() {
            return;
        }
        self.show_err("");
        let Some(p) = self.params() else { return };
        self.set_busy(true);
        let r = api::post(&self.t.server, &format!("/connections/{}/actions", api::enc(&self.t.conn.id)), self.body(&p, false)).await;
        self.set_busy(false);
        match r {
            Ok(v) => {
                let has = !api::arr(&v, "statements").is_empty();
                self.show_plan(&v);
                *self.planned.borrow_mut() = if has { Some(p) } else { None };
            }
            Err(e) => {
                *self.planned.borrow_mut() = None;
                self.show_err(&e.text());
            }
        }
        self.sync();
    }

    async fn run(&self) -> bool {
        if self.busy.get() {
            return false;
        }
        let Some(p) = self.planned.borrow().clone() else { return false };
        self.set_busy(true);
        let r = api::post(&self.t.server, &format!("/connections/{}/actions", api::enc(&self.t.conn.id)), self.body(&p, true)).await;
        self.set_busy(false);
        match r {
            Ok(v) => {
                let failed = v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
                if failed >= 0 {
                    self.show_err(&trf!("explorer.actFailed", n = failed + 1, applied = api::i(&v, "applied"), err = api::s(&v, "error")));
                    return false;
                }
                let created = if self.is_db() { api::s(&p, "name").split('.').next().unwrap_or("").to_string() } else { api::s(&p, "name").to_string() };
                util::toast_ok(&trf!("explorer.actDone", name = created));
                true
            }
            Err(e) => {
                self.show_err(&e.text());
                false
            }
        }
    }

    /// 显示预览结果（警告与将执行的命令）；自测也用它填写死的样例。
    pub fn show_plan(&self, r: &Value) {
        util::clear_box(&self.plan_notes);
        for w in api::arr(r, "warnings").iter().filter_map(Value::as_str) {
            self.plan_notes.append(&note("warning", w, "lemi-warning"));
        }
        let stmts: Vec<&str> = api::arr(r, "statements").iter().filter_map(Value::as_str).collect();
        if stmts.is_empty() {
            self.plan_notes.append(&note("info", &tr("explorer.actNothing"), "lemi-muted"));
        }
        self.plan_view.set_text(&stmts.join("\n"));
        self.plan_view.root.set_visible(!stmts.is_empty());
        self.plan_box.set_visible(true);
    }

    /// 自测：填好参数并当作已经预览过。
    pub fn fill(&self, name: &str, second: &str, plan: &Value) {
        self.name.set_text(name);
        if let Some(c) = &self.coll {
            c.set_text(second);
        }
        if let Some(e) = &self.options {
            e.set_text(second);
        }
        self.show_plan(plan);
        *self.planned.borrow_mut() = self.params();
        self.sync();
    }

    fn invalidate(&self) {
        if self.planned.borrow().is_none() && !self.plan_box.is_visible() && !self.err.is_visible() {
            return;
        }
        *self.planned.borrow_mut() = None;
        self.plan_box.set_visible(false);
        self.show_err("");
        self.sync();
    }

    fn set_busy(&self, b: bool) {
        self.busy.set(b);
        self.sync();
    }

    fn sync(&self) {
        self.preview_btn.set_sensitive(!self.busy.get());
        self.run_btn.set_sensitive(!self.busy.get() && self.planned.borrow().is_some());
        if self.planned.borrow().is_some() {
            self.dialog.set_default(&self.run_btn);
        } else {
            self.dialog.set_default(&self.preview_btn);
        }
    }

    fn show_err(&self, msg: &str) {
        self.err.set_text(msg);
        self.err.set_visible(!msg.is_empty());
    }

    /// 把模板里的选项并进现有内容（已有的字段不动）；现有内容不是合法 JSON 对象时就地报错。
    fn merge_template(&self, tpl: &str) {
        let Some(ed) = &self.options else { return };
        let Ok(t) = ojson::parse(tpl) else { return };
        let cur = ed.text();
        let merged = if cur.trim().is_empty() {
            t
        } else {
            match ojson::parse(&cur) {
                Ok(mut existing) if existing.is_obj() => {
                    for (_, k, v) in t.fields() {
                        if existing.get(k).is_none() {
                            existing.set(k, v.clone());
                        }
                    }
                    existing
                }
                Ok(_) => {
                    self.bad(&tr("mongodb.act.options"));
                    return;
                }
                Err(e) => {
                    self.show_err(&e.text());
                    return;
                }
            }
        };
        ed.replace_all_text(&merged.print("  "));
        ed.grab_focus();
    }
}

/// 一行提示：图标 + 折行的文字。
pub fn note(icon: &str, text: &str, class: &str) -> gtk::Box {
    let row = util::hbox(6);
    let ic = crate::core::icons::image(icon, 14);
    ic.set_valign(gtk::Align::Start);
    ic.add_css_class(class);
    row.append(&ic);
    let l = gtk::Label::new(Some(text));
    l.set_wrap(true);
    l.set_xalign(0.0);
    l.set_hexpand(true);
    l.set_max_width_chars(70);
    l.add_css_class(class);
    row.append(&l);
    row
}
