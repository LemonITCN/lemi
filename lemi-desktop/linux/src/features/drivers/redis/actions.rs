//! 对象树动作的专用对话框（DriverUi.actions，同网页版 NewKeyDialog / DeleteKeysDialog / FlushDialog，docs/drivers/redis.md §10）：
//! 新建键（类型、按类型的初始值、TTL，先预览命令再创建，完成后打开新键）、按模式删除（先统计匹配数量与示例键，输入数量确认）、
//! 清空库（先取键数，输入 db<库号> 确认）、设置过期时间（秒或永不过期，先预览命令）。生产库执行前再确认一次。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::model;
use super::parts::{self, PairsEditor};
use crate::core::api;
use crate::core::model::Conn;
use crate::core::tr;
use crate::features::drivers::NodeCtx;
use crate::trf;
use crate::widgets::dialogs::Dialog;
use crate::widgets::util;

/// 节点所在的库（ref.db，没有时为节点名）。
pub fn node_db(node: &Value) -> String {
    let d = node.get("ref").map(|r| api::s(r, "db")).unwrap_or("");
    if d.is_empty() {
        api::s(node, "name").to_string()
    } else {
        d.to_string()
    }
}

fn node_table(node: &Value) -> String {
    node.get("ref").map(|r| api::s(r, "table").to_string()).unwrap_or_default()
}

/// 预览的内容：提醒、不在同一事务里的提示、将执行的命令。
fn plan_box(plan: &Value, height: i32, show_count_warnings: bool) -> gtk::Box {
    let bx = util::vbox(8);
    if show_count_warnings {
        for w in parts::warnings(plan) {
            bx.append(&parts::note_line("warning", &w, "warning"));
        }
    }
    let stmts = parts::statements(plan);
    if plan.get("atomic").and_then(Value::as_bool) == Some(false) && stmts.len() > 1 {
        bx.append(&parts::note_line("warning", &tr("table.nonAtomic"), "warning"));
    }
    if !stmts.is_empty() {
        bx.append(&parts::code_view(&stmts.join("\n"), parts::code_height(stmts.len(), height)));
    }
    bx
}

/// 错误提示位（有内容时才显示）。
fn error_slot() -> gtk::Label {
    let l = util::message_box("error", "");
    l.set_visible(false);
    l
}

fn set_error(l: &gtk::Label, text: &str) {
    l.set_text(text);
    l.set_visible(!text.is_empty());
}

// ---------- 新建键 ----------

pub struct NewKeyDialog {
    pub d: Rc<Dialog>,
    server: String,
    conn: Conn,
    db: String,
    table: String,
    name: gtk::Entry,
    type_dd: gtk::DropDown,
    value_stack: gtk::Stack,
    text_tv: gtk::TextView,
    json_tv: gtk::TextView,
    lines_tv: gtk::TextView,
    pairs: Rc<PairsEditor>,
    ttl: gtk::Entry,
    form: gtk::Box,
    preview: gtk::Box,
    err: gtk::Label,
    back_btn: gtk::Button,
    preview_btn: gtk::Button,
    create_btn: gtk::Button,
    params: RefCell<Value>,
}

impl NewKeyDialog {
    pub fn new(server: &str, conn: &Conn, node: &Value) -> Rc<Self> {
        super::style::ensure();
        let db = node_db(node);
        let d = Dialog::new(None, &trf!("redis.newKey.title", db = model::db_name(&db)), 600);
        let form = util::vbox(14);
        // 键名 + 类型
        let row = util::hbox(12);
        let prefill = if api::s(node, "kind") == "folder" { api::arr(node, "path").get(1).and_then(Value::as_str).unwrap_or("").to_string() } else { String::new() };
        let name = util::entry(&prefill, "");
        name.add_css_class("lemi-mono");
        let nf = parts::field(&tr("redis.newKey.name"), "", &name);
        nf.set_hexpand(true);
        row.append(&nf);
        let labels: Vec<String> = model::NEW_KEY_TYPES.iter().map(|t| model::type_label(t)).collect();
        let refs: Vec<&str> = labels.iter().map(String::as_str).collect();
        let type_dd = gtk::DropDown::from_strings(&refs);
        type_dd.set_size_request(180, -1);
        row.append(&parts::field(&tr("redis.newKey.type"), "", &type_dd));
        form.append(&row);
        // 值
        let value_stack = gtk::Stack::new();
        value_stack.set_vhomogeneous(false);
        let (text_ov, text_tv) = parts::text_input("", 7);
        value_stack.add_named(&text_ov, Some("string"));
        let (json_ov, json_tv) = parts::text_input("{\"name\": \"alice\"}", 7);
        value_stack.add_named(&json_ov, Some("json"));
        let (lines_ov, lines_tv) = parts::text_input(&tr("redis.newKey.linesPh"), 7);
        value_stack.add_named(&lines_ov, Some("lines"));
        let pairs = PairsEditor::new(&tr("redis.newKey.fieldPh"), &tr("redis.newKey.valuePh"), &tr("redis.newKey.addRow"));
        value_stack.add_named(&pairs.root, Some("pairs"));
        form.append(&parts::field(&tr("redis.newKey.value"), "", &value_stack));
        let ttl = util::entry("", &tr("redis.newKey.ttlPh"));
        ttl.add_css_class("lemi-mono");
        ttl.set_input_purpose(gtk::InputPurpose::Digits);
        form.append(&parts::field(&tr("redis.newKey.ttl"), "", &ttl));
        d.content.append(&form);
        let preview = util::vbox(10);
        preview.set_visible(false);
        d.content.append(&preview);
        let err = error_slot();
        d.content.append(&err);
        let back_btn = util::button(Some("chevron-left"), &tr("common.back"));
        back_btn.add_css_class("flat");
        back_btn.set_visible(false);
        d.footer_start.append(&back_btn);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let preview_btn = d.add_button(&tr("explorer.actPreview"), "preview", "primary");
        let create_btn = d.add_button(&tr("redis.newKey.create"), "create", if conn.is_prod() { "danger" } else { "primary" });
        create_btn.set_visible(false);
        d.set_default(&preview_btn);
        let me = Rc::new(NewKeyDialog {
            d: d.clone(),
            server: server.to_string(),
            conn: conn.clone(),
            db,
            table: node_table(node),
            name,
            type_dd: type_dd.clone(),
            value_stack,
            text_tv,
            json_tv,
            lines_tv,
            pairs,
            ttl,
            form,
            preview,
            err,
            back_btn: back_btn.clone(),
            preview_btn,
            create_btn,
            params: RefCell::new(Value::Null),
        });
        let w = Rc::downgrade(&me);
        type_dd.connect_selected_notify(move |_| {
            if let Some(me) = w.upgrade() {
                me.sync_type();
            }
        });
        let dw = Rc::downgrade(&d);
        back_btn.connect_clicked(move |_| {
            if let Some(d) = dw.upgrade() {
                d.respond("back");
            }
        });
        me.sync_type();
        me
    }

    fn type_value(&self) -> &'static str {
        model::NEW_KEY_TYPES.get(self.type_dd.selected() as usize).copied().unwrap_or("string")
    }

    fn sync_type(&self) {
        let t = self.type_value();
        let page = match t {
            "string" => "string",
            "ReJSON-RL" => "json",
            "list" | "set" => "lines",
            _ => "pairs",
        };
        self.value_stack.set_visible_child_name(page);
        if t == "zset" {
            self.pairs.set_placeholders(&tr("redis.newKey.memberPh"), &tr("redis.newKey.scorePh"));
        } else {
            self.pairs.set_placeholders(&tr("redis.newKey.fieldPh"), &tr("redis.newKey.valuePh"));
        }
    }

    /// 自测预填：键名、类型、成对的值、TTL。
    pub fn prefill(&self, name: &str, t: &str, pairs: &[(&str, &str)], ttl: &str) {
        self.name.set_text(name);
        if let Some(i) = model::NEW_KEY_TYPES.iter().position(|x| *x == t) {
            self.type_dd.set_selected(i as u32);
        }
        self.pairs.set_values(pairs);
        self.ttl.set_text(ttl);
    }

    fn build(&self) -> Result<Value, String> {
        let name = self.name.text().to_string();
        if name.is_empty() {
            return Err(tr("redis.newKey.needName"));
        }
        let t = self.type_value();
        let value = model::new_key_value(t, &util::text_of(&if t == "ReJSON-RL" { self.json_tv.clone() } else { self.text_tv.clone() }), &self.pairs.values(), &util::text_of(&self.lines_tv)).map_err(tr)?;
        let mut p = json!({"name": name, "type": t, "value": value});
        let s = self.ttl.text().trim().to_string();
        if !s.is_empty() {
            match s.parse::<i64>() {
                Ok(n) if n > 0 => p["ttl"] = json!(n),
                Ok(-1) => {}
                _ => return Err(tr("redis.key.badTtl")),
            }
        }
        Ok(p)
    }

    /// 显示预览一步（自测直接给预览结果）。
    pub fn show_plan(&self, plan: &Value) {
        util::clear_box(&self.preview);
        self.preview.append(&plan_box(plan, 220, true));
        self.form.set_visible(false);
        self.preview.set_visible(true);
        self.back_btn.set_visible(true);
        self.preview_btn.set_visible(false);
        self.create_btn.set_visible(true);
        self.create_btn.set_sensitive(!parts::statements(plan).is_empty());
        self.d.set_default(&self.create_btn);
    }

    fn show_form(&self) {
        self.form.set_visible(true);
        self.preview.set_visible(false);
        self.back_btn.set_visible(false);
        self.preview_btn.set_visible(true);
        self.create_btn.set_visible(false);
        self.d.set_default(&self.preview_btn);
        set_error(&self.err, "");
    }

    /// 交互：预览 → 创建；返回新键（库、键名）。
    pub async fn run(self: &Rc<Self>) -> Option<(String, String)> {
        self.name.grab_focus();
        loop {
            let r = self.d.run().await;
            match r.as_deref() {
                Some("preview") => {
                    set_error(&self.err, "");
                    let p = match self.build() {
                        Ok(p) => p,
                        Err(e) => {
                            set_error(&self.err, &e);
                            continue;
                        }
                    };
                    self.params.replace(p.clone());
                    self.preview_btn.set_sensitive(false);
                    let r = parts::post_action(&self.server, &self.conn.id, "new_key", &self.db, &self.table, Some(p), false).await;
                    self.preview_btn.set_sensitive(true);
                    match r {
                        Ok(plan) => self.show_plan(&plan),
                        Err(e) => set_error(&self.err, &e.text()),
                    }
                }
                Some("back") => self.show_form(),
                Some("create") => {
                    if !parts::confirm_prod(Some(&self.d.window), &self.conn).await {
                        continue;
                    }
                    set_error(&self.err, "");
                    self.create_btn.set_sensitive(false);
                    let p = self.params.borrow().clone();
                    let r = parts::post_action(&self.server, &self.conn.id, "new_key", &self.db, &self.table, Some(p.clone()), true).await;
                    self.create_btn.set_sensitive(true);
                    match r {
                        Ok(v) => {
                            if let Some(e) = parts::action_failure(&v) {
                                set_error(&self.err, &e);
                                continue;
                            }
                            let name = api::s(&p, "name").to_string();
                            util::toast_ok(&trf!("redis.newKey.created", name = name));
                            self.d.close();
                            return Some((self.db.clone(), name));
                        }
                        Err(e) => set_error(&self.err, &e.text()),
                    }
                }
                _ => {
                    self.d.close();
                    return None;
                }
            }
        }
    }
}

/// 对象树的 new_key：完成后刷新节点所在的层，并打开新键的键视图。
pub fn new_key(ctx: &NodeCtx) {
    let ctx = ctx.clone();
    glib::spawn_future_local(async move {
        let dlg = NewKeyDialog::new(&ctx.server, &ctx.conn, &ctx.node);
        if let Some((db, key)) = dlg.run().await {
            (ctx.refresh)();
            crate::features::table::open(&ctx.server, &ctx.conn, &db, &key, &json!({}), false);
        }
    });
}

// ---------- 按模式删除 ----------

pub struct DeleteKeysDialog {
    pub d: Rc<Dialog>,
    server: String,
    conn: Conn,
    db: String,
    table: String,
    pattern: gtk::Entry,
    scan_btn: gtk::Button,
    result: gtk::Box,
    typed: gtk::Entry,
    confirm_box: gtk::Box,
    confirm_label: gtk::Label,
    err: gtk::Label,
    run_btn: gtk::Button,
    plan: RefCell<Option<Value>>,
    counted: RefCell<String>,
    busy: Cell<bool>,
}

impl DeleteKeysDialog {
    pub fn new(server: &str, conn: &Conn, node: &Value) -> Rc<Self> {
        super::style::ensure();
        let db = node_db(node);
        let d = Dialog::new(None, &trf!("redis.deleteKeys.title", db = model::db_name(&db)), 600);
        let row = util::hbox(8);
        let prefill = if api::s(node, "kind") == "folder" { node_table(node) } else { String::new() };
        let pattern = util::entry(&prefill, &tr("redis.deleteKeys.patternPh"));
        pattern.add_css_class("lemi-mono");
        pattern.set_activates_default(false);
        let pf = parts::field(&tr("redis.deleteKeys.pattern"), "", &pattern);
        pf.set_hexpand(true);
        row.append(&pf);
        let scan_btn = util::button(Some("search"), &tr("redis.deleteKeys.scan"));
        scan_btn.set_valign(gtk::Align::End);
        row.append(&scan_btn);
        d.content.append(&row);
        let result = util::vbox(8);
        d.content.append(&result);
        let confirm_box = util::vbox(4);
        let confirm_label = util::label("");
        confirm_label.add_css_class("lemi-form-label");
        let typed = util::entry("", "");
        typed.add_css_class("lemi-mono");
        typed.set_activates_default(true);
        confirm_box.append(&confirm_label);
        confirm_box.append(&typed);
        confirm_box.set_visible(false);
        d.content.append(&confirm_box);
        let err = error_slot();
        d.content.append(&err);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let run_btn = d.add_button(&tr("redis.deleteKeys.run"), "run", "danger");
        run_btn.set_sensitive(false);
        d.set_default(&run_btn);
        let me = Rc::new(DeleteKeysDialog {
            d: d.clone(),
            server: server.to_string(),
            conn: conn.clone(),
            db,
            table: node_table(node),
            pattern: pattern.clone(),
            scan_btn: scan_btn.clone(),
            result,
            typed: typed.clone(),
            confirm_box,
            confirm_label,
            err,
            run_btn,
            plan: RefCell::new(None),
            counted: RefCell::new(String::new()),
            busy: Cell::new(false),
        });
        // 改了模式：之前的统计作废
        let w = Rc::downgrade(&me);
        pattern.connect_changed(move |_| {
            if let Some(me) = w.upgrade() {
                if me.plan.borrow().is_some() {
                    me.plan.replace(None);
                    me.typed.set_text("");
                    me.render();
                }
            }
        });
        let w = Rc::downgrade(&me);
        pattern.connect_activate(move |_| {
            if let Some(me) = w.upgrade() {
                me.spawn_scan();
            }
        });
        let w = Rc::downgrade(&me);
        scan_btn.connect_clicked(move |_| {
            if let Some(me) = w.upgrade() {
                me.spawn_scan();
            }
        });
        let w = Rc::downgrade(&me);
        typed.connect_changed(move |_| {
            if let Some(me) = w.upgrade() {
                me.sync_run();
            }
        });
        me
    }

    fn count(&self) -> i64 {
        self.plan.borrow().as_ref().map(|p| api::i(p, "count")).unwrap_or(0)
    }

    fn can_run(&self) -> bool {
        let n = self.count();
        self.plan.borrow().is_some() && n > 0 && *self.counted.borrow() == self.pattern.text().as_str() && self.typed.text().trim() == n.to_string()
    }

    fn sync_run(&self) {
        self.run_btn.set_sensitive(self.can_run() && !self.busy.get());
    }

    fn spawn_scan(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move { me.scan().await });
    }

    async fn scan(&self) {
        set_error(&self.err, "");
        let p = self.pattern.text().to_string();
        if p.trim().is_empty() {
            set_error(&self.err, &tr("redis.deleteKeys.needPattern"));
            return;
        }
        self.busy.set(true);
        self.scan_btn.set_sensitive(false);
        let r = parts::post_action(&self.server, &self.conn.id, "delete_keys", &self.db, &self.table, Some(json!({"pattern": p})), false).await;
        self.busy.set(false);
        self.scan_btn.set_sensitive(true);
        match r {
            Ok(plan) => self.show_plan(&p, &plan),
            Err(e) => set_error(&self.err, &e.text()),
        }
    }

    /// 显示统计结果（自测直接给预览结果）。
    pub fn show_plan(&self, pattern: &str, plan: &Value) {
        if self.pattern.text() != pattern {
            self.plan.replace(None);
            self.pattern.set_text(pattern);
        }
        self.plan.replace(Some(plan.clone()));
        self.counted.replace(pattern.to_string());
        self.render();
    }

    fn render(&self) {
        util::clear_box(&self.result);
        let Some(plan) = self.plan.borrow().clone() else {
            self.confirm_box.set_visible(false);
            self.sync_run();
            return;
        };
        let n = api::i(&plan, "count");
        let line = if n > 0 {
            parts::note_line("warning", &trf!("redis.deleteKeys.count", n = model::int(n)), "warning")
        } else {
            parts::note_line("info", &tr("redis.deleteKeys.none"), "")
        };
        if n > 0 {
            if let Some(l) = line.last_child().and_downcast::<gtk::Label>() {
                l.add_css_class("lemi-bold");
            }
        }
        self.result.append(&line);
        if n > 0 {
            for w in parts::warnings(&plan) {
                let l = util::label(&w);
                l.add_css_class("lemi-muted");
                l.set_wrap(true);
                l.set_wrap_mode(gtk::pango::WrapMode::WordChar);
                l.set_max_width_chars(72);
                l.set_selectable(true);
                self.result.append(&l);
            }
            self.result.append(&plan_box(&plan, 120, false));
        }
        self.confirm_label.set_text(&trf!("redis.deleteKeys.confirm", n = n));
        self.confirm_box.set_visible(n > 0);
        self.sync_run();
    }

    /// 自测：填好确认数量。
    pub fn type_count(&self) {
        self.typed.set_text(&self.count().to_string());
    }

    pub async fn run(self: &Rc<Self>) -> bool {
        self.pattern.grab_focus();
        loop {
            if self.d.run().await.as_deref() != Some("run") {
                self.d.close();
                return false;
            }
            if !self.can_run() || !parts::confirm_prod(Some(&self.d.window), &self.conn).await {
                continue;
            }
            set_error(&self.err, "");
            self.busy.set(true);
            self.sync_run();
            let p = self.counted.borrow().clone();
            let r = parts::post_action(&self.server, &self.conn.id, "delete_keys", &self.db, &self.table, Some(json!({"pattern": p})), true).await;
            self.busy.set(false);
            self.sync_run();
            match r {
                Ok(v) => {
                    if let Some(e) = parts::action_failure(&v) {
                        set_error(&self.err, &e);
                        continue;
                    }
                    util::toast_ok(&tr("redis.deleteKeys.done"));
                    self.d.close();
                    return true;
                }
                Err(e) => set_error(&self.err, &e.text()),
            }
        }
    }
}

/// 对象树的 delete_keys：完成后刷新节点所在的层。
pub fn delete_keys(ctx: &NodeCtx) {
    let ctx = ctx.clone();
    glib::spawn_future_local(async move {
        let dlg = DeleteKeysDialog::new(&ctx.server, &ctx.conn, &ctx.node);
        if dlg.run().await {
            (ctx.refresh)();
        }
    });
}

// ---------- 清空库 ----------

pub struct FlushDialog {
    pub d: Rc<Dialog>,
    server: String,
    conn: Conn,
    db: String,
    loading: gtk::Label,
    result: gtk::Box,
    typed: gtk::Entry,
    confirm_box: gtk::Box,
    err: gtk::Label,
    run_btn: gtk::Button,
    plan: RefCell<Option<Value>>,
}

impl FlushDialog {
    pub fn new(server: &str, conn: &Conn, node: &Value) -> Rc<Self> {
        super::style::ensure();
        let db = node_db(node);
        let label = model::db_name(&db);
        let d = Dialog::new(None, &trf!("redis.flush.title", db = label), 520);
        let loading = util::muted_line(&tr("common.loading"));
        d.content.append(&loading);
        let result = util::vbox(8);
        d.content.append(&result);
        let confirm_box = util::vbox(4);
        let cl = util::label(&trf!("redis.flush.confirm", db = label));
        cl.add_css_class("lemi-form-label");
        let typed = util::entry("", "");
        typed.add_css_class("lemi-mono");
        typed.set_activates_default(true);
        confirm_box.append(&cl);
        confirm_box.append(&typed);
        confirm_box.set_visible(false);
        d.content.append(&confirm_box);
        let err = error_slot();
        d.content.append(&err);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let run_btn = d.add_button(&tr("redis.flush.run"), "run", "danger");
        run_btn.set_sensitive(false);
        d.set_default(&run_btn);
        let me = Rc::new(FlushDialog { d, server: server.to_string(), conn: conn.clone(), db, loading, result, typed: typed.clone(), confirm_box, err, run_btn, plan: RefCell::new(None) });
        let w = Rc::downgrade(&me);
        typed.connect_changed(move |_| {
            if let Some(me) = w.upgrade() {
                me.sync_run();
            }
        });
        me
    }

    fn can_run(&self) -> bool {
        self.plan.borrow().as_ref().map(|p| !parts::statements(p).is_empty()).unwrap_or(false) && self.typed.text().trim() == model::db_name(&self.db)
    }

    fn sync_run(&self) {
        self.run_btn.set_sensitive(self.can_run());
    }

    /// 显示键数与将执行的命令（自测直接给预览结果）。
    pub fn show_plan(&self, plan: &Value) {
        self.plan.replace(Some(plan.clone()));
        self.loading.set_visible(false);
        util::clear_box(&self.result);
        let line = parts::note_line("warning", &trf!("redis.flush.keys", db = model::db_name(&self.db), n = model::int(api::i(plan, "count"))), "danger");
        if let Some(l) = line.last_child().and_downcast::<gtk::Label>() {
            l.add_css_class("lemi-bold");
        }
        self.result.append(&line);
        for w in parts::warnings(plan) {
            let l = util::muted_line(&w);
            self.result.append(&l);
        }
        self.result.append(&plan_box(plan, 72, false));
        self.confirm_box.set_visible(true);
        self.typed.grab_focus();
        self.sync_run();
    }

    /// 自测：填好确认文字。
    pub fn type_name(&self) {
        self.typed.set_text(&model::db_name(&self.db));
    }

    pub async fn run(self: &Rc<Self>) -> bool {
        self.d.window.present();
        match parts::post_action(&self.server, &self.conn.id, "flush", &self.db, "", None, false).await {
            Ok(plan) => self.show_plan(&plan),
            Err(e) => {
                self.loading.set_visible(false);
                set_error(&self.err, &e.text());
            }
        }
        loop {
            if self.d.run().await.as_deref() != Some("run") {
                self.d.close();
                return false;
            }
            if !self.can_run() || !parts::confirm_prod(Some(&self.d.window), &self.conn).await {
                continue;
            }
            set_error(&self.err, "");
            self.run_btn.set_sensitive(false);
            let r = parts::post_action(&self.server, &self.conn.id, "flush", &self.db, "", None, true).await;
            self.sync_run();
            match r {
                Ok(v) => {
                    if let Some(e) = parts::action_failure(&v) {
                        set_error(&self.err, &e);
                        continue;
                    }
                    util::toast_ok(&trf!("redis.flush.done", db = model::db_name(&self.db)));
                    self.d.close();
                    return true;
                }
                Err(e) => set_error(&self.err, &e.text()),
            }
        }
    }
}

/// 对象树的 flush：完成后刷新节点所在的层。
pub fn flush(ctx: &NodeCtx) {
    let ctx = ctx.clone();
    glib::spawn_future_local(async move {
        let dlg = FlushDialog::new(&ctx.server, &ctx.conn, &ctx.node);
        if dlg.run().await {
            (ctx.refresh)();
        }
    });
}

// ---------- 设置过期时间 ----------

/// 对象树键节点的 ttl：秒数或「永不过期」，先预览将执行的命令（EXPIRE / PERSIST）再执行。
pub fn ttl(ctx: &NodeCtx) {
    let ctx = ctx.clone();
    glib::spawn_future_local(async move {
        let db = node_db(&ctx.node);
        let table = node_table(&ctx.node);
        let d = Dialog::new(None, &tr("redis.key.setTtl"), 440);
        let key = util::label(&table);
        key.add_css_class("lemi-rd-keyname");
        key.set_ellipsize(gtk::pango::EllipsizeMode::Middle);
        d.content.append(&key);
        let e = util::entry("", "");
        e.add_css_class("lemi-mono");
        e.set_input_purpose(gtk::InputPurpose::Digits);
        e.set_activates_default(true);
        let form = parts::field(&tr("redis.key.ttlSeconds"), "", &e);
        d.content.append(&form);
        let preview = util::vbox(8);
        d.content.append(&preview);
        let err = error_slot();
        d.content.append(&err);
        let persist = util::button(Some("clock"), &tr("redis.key.persist"));
        persist.add_css_class("flat");
        d.footer_start.append(&persist);
        {
            let dw = Rc::downgrade(&d);
            persist.connect_clicked(move |_| {
                if let Some(d) = dw.upgrade() {
                    d.respond("persist");
                }
            });
        }
        d.add_button(&tr("common.cancel"), "cancel", "");
        let pv = d.add_button(&tr("explorer.actPreview"), "preview", "primary");
        let ok = d.add_button(&tr("common.apply"), "apply", if ctx.conn.is_prod() { "danger" } else { "primary" });
        ok.set_visible(false);
        d.set_default(&pv);
        // 改了秒数：之前的预览作废
        {
            let (ok, pv, preview) = (ok.downgrade(), pv.downgrade(), preview.downgrade());
            e.connect_changed(move |_| {
                if let (Some(ok), Some(pv), Some(preview)) = (ok.upgrade(), pv.upgrade(), preview.upgrade()) {
                    ok.set_visible(false);
                    pv.set_visible(true);
                    util::clear_box(&preview);
                }
            });
        }
        e.grab_focus();
        let mut params = Value::Null;
        loop {
            let r = d.run().await;
            let sec: Option<i64> = match r.as_deref() {
                Some("persist") => Some(-1),
                Some("preview") => match e.text().trim().parse::<f64>() {
                    Ok(f) if f.is_finite() && (f >= 1.0 || f == -1.0) => Some(f.floor() as i64),
                    _ => {
                        set_error(&err, &tr("redis.key.badTtl"));
                        continue;
                    }
                },
                Some("apply") => None,
                _ => break,
            };
            set_error(&err, "");
            if let Some(n) = sec {
                params = json!({"ttl": n});
                match parts::post_action(&ctx.server, &ctx.conn.id, "ttl", &db, &table, Some(params.clone()), false).await {
                    Ok(plan) => {
                        util::clear_box(&preview);
                        preview.append(&plan_box(&plan, 60, true));
                        pv.set_visible(false);
                        ok.set_visible(true);
                        d.set_default(&ok);
                    }
                    Err(x) => set_error(&err, &x.text()),
                }
                continue;
            }
            if params.is_null() || !parts::confirm_prod(Some(&d.window), &ctx.conn).await {
                continue;
            }
            match parts::post_action(&ctx.server, &ctx.conn.id, "ttl", &db, &table, Some(params.clone()), true).await {
                Ok(v) => {
                    if let Some(x) = parts::action_failure(&v) {
                        set_error(&err, &x);
                        continue;
                    }
                    util::toast_ok(&tr("common.done"));
                    (ctx.refresh)();
                    break;
                }
                Err(x) => set_error(&err, &x.text()),
            }
        }
        d.close();
    });
}
