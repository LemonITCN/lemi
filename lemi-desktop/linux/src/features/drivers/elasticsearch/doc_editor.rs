//! 整篇文档编辑器（同网页版 DocEditor.vue，docs/drivers/elasticsearch.md §6）：POST /data/cell（列 _source）实时取整篇 _source →
//! JSON 编辑 → 与原文按顶层字段比较，改动的字段放进 set（原值放进 old），删掉的字段为 {"$none": true} → POST /data/apply 的 update，
//! 先预览再提交。乐观并发在服务端：先按 old 比较当前文档，再带读到的 if_seq_no / if_primary_term 写入，冲突报「已被别人修改」，
//! 这时用「读取最新版本」重新取。
//! 「复制为新文档」：同样取回 _source，编辑后按 insert 提交到目标索引（新 _id 留空时由服务器生成）。

use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::{devtools, docdiff, kit};
use crate::core::api;
use crate::core::model::Conn;
use crate::core::tr;
use crate::features::drivers::DocFuture;
use crate::trf;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, util};

#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Mode {
    Edit,
    View,
    Copy,
}

/// 文档所在的位置。
#[derive(Clone)]
pub struct DocTarget {
    pub server: String,
    pub conn: Conn,
    pub db: String,
    /// 结果的目标（索引、别名或索引表达式）
    pub table: String,
    pub catalog: String,
    /// {_id, _index?, _routing?}
    pub key: Map<String, Value>,
    /// 结果行的整篇文档（实时读取失败时的后备）
    pub full_document: Option<Rc<dyn Fn() -> DocFuture>>,
}

impl DocTarget {
    fn key_str(&self, k: &str) -> String {
        self.key.get(k).and_then(Value::as_str).unwrap_or("").to_string()
    }

    fn body(&self, extra: Value) -> Value {
        let mut b = json!({"db": if self.db.is_empty() { "_" } else { self.db.as_str() }, "table": self.table});
        if !self.catalog.is_empty() {
            b["catalog"] = json!(self.catalog);
        }
        if let (Some(o), Value::Object(e)) = (b.as_object_mut(), extra) {
            o.extend(e);
        }
        b
    }
}

/// 自测用的预置内容：原文、编辑后的文本、已经预览出的请求（不请求服务器）。
#[derive(Default)]
pub struct Preset {
    pub source: Map<String, Value>,
    pub text: Option<String>,
    pub statements: Vec<String>,
}

/// 实时读整篇 _source；失败时退回结果行的整篇文档。
async fn load(t: &DocTarget) -> Result<Map<String, Value>, String> {
    let r = api::post(&t.server, &format!("/connections/{}/data/cell", api::enc(&t.conn.id)), t.body(json!({"column": "_source", "key": Value::Object(t.key.clone())}))).await;
    let live_err = match r {
        Ok(v) => match v.get("value") {
            Some(Value::Object(m)) if m.get("$json").map(Value::is_object).unwrap_or(false) => {
                return Ok(m.get("$json").and_then(Value::as_object).cloned().unwrap_or_default());
            }
            Some(Value::Object(m)) if m.contains_key("$trunc") => tr("es.doc.tooLarge"),
            _ => tr("es.doc.notObject"),
        },
        Err(e) => e.text(),
    };
    if let Some(f) = &t.full_document {
        if let Some(doc) = f().await {
            let doc = match doc.get("document") {
                Some(inner) if doc.as_object().map(|m| m.len() == 1).unwrap_or(false) => inner.clone(),
                _ => doc,
            };
            if api::s(&doc, "_id") == t.key_str("_id") {
                if let Some(src) = docdiff::source_of(&doc) {
                    return Ok(src);
                }
            }
        }
    }
    Err(live_err)
}

/// 编辑器对话框的状态（界面在同步的 build 里建好，异步部分只跑按钮循环）。
struct Editor {
    t: DocTarget,
    mode: Mode,
    routing: String,
    d: Rc<dialogs::Dialog>,
    stack: gtk::Stack,
    editor: Rc<SqlEditor>,
    preview_box: gtk::Box,
    err: gtk::Label,
    target: gtk::Entry,
    new_id: gtk::Entry,
    preview_btn: Option<gtk::Button>,
    submit_btn: Option<gtk::Button>,
    original: RefCell<Option<Map<String, Value>>>,
    original_text: RefCell<String>,
    previewed: RefCell<String>,
    busy: Cell<bool>,
    me: RefCell<Weak<Editor>>,
}

impl Editor {
    fn build(t: DocTarget, mode: Mode) -> Rc<Editor> {
        kit::ensure_css();
        let title = match mode {
            Mode::Copy => tr("linux.es.doc.copyTitle"),
            _ => trf!("es.doc.title", id = t.key_str("_id")),
        };
        let d = dialogs::Dialog::new(None, &title, 760);
        d.window.set_default_size(760, if mode == Mode::Copy { 680 } else { 640 });

        // 位置：索引 · routing=…；右侧「读取最新版本」
        let index = {
            let i = t.key_str("_index");
            if i.is_empty() {
                t.table.clone()
            } else {
                i
            }
        };
        let routing = t.key_str("_routing");
        let head = util::hbox(6);
        let where_ = if routing.is_empty() { index.clone() } else { format!("{index} · routing={routing}") };
        let wl = kit::mono(&where_, true);
        wl.add_css_class("lemi-small");
        wl.set_hexpand(true);
        head.append(&wl);
        let reload = util::icon_button("refresh", &tr("linux.es.doc.reload"));
        head.append(&reload);
        d.content.append(&head);

        // 复制为新文档：目标索引、新 _id
        let target = util::entry(if index.contains(['*', ',']) { "" } else { &index }, "");
        target.add_css_class("lemi-mono");
        let new_id = util::entry("", &tr("linux.es.doc.newIdHint"));
        new_id.add_css_class("lemi-mono");
        if mode == Mode::Copy {
            let row = util::hbox(12);
            row.set_homogeneous(true);
            row.append(&kit::field(&tr("linux.es.doc.targetIndex"), true, &target));
            row.append(&kit::field(&tr("linux.es.doc.newId"), false, &new_id));
            d.content.append(&row);
        }
        if mode == Mode::View {
            d.content.append(&kit::note("lock", &tr("es.doc.readOnly"), false));
        }
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        let loading = util::hbox(8);
        loading.set_halign(gtk::Align::Center);
        loading.set_valign(gtk::Align::Center);
        loading.append(&util::spinner());
        loading.append(&util::muted_line(&tr("common.loading")));
        stack.add_named(&loading, Some("loading"));
        let (ew, editor) = kit::json_editor("", mode != Mode::View, 300, "", true);
        stack.add_named(&ew, Some("editor"));
        stack.add_named(&util::vbox(0), Some("blank"));
        d.content.append(&stack);
        let preview_box = util::vbox(0);
        preview_box.set_visible(false);
        d.content.append(&preview_box);
        let err = kit::error_box();
        d.content.append(&err);

        let editable = mode != Mode::View;
        d.add_button(&tr(if editable { "common.cancel" } else { "common.close" }), "cancel", "");
        let (preview_btn, submit_btn) = if editable {
            let p = d.add_button(&tr("es.doc.preview"), "preview", "");
            let s = d.add_button(&tr("es.doc.submit"), "submit", if t.conn.is_prod() { "danger" } else { "primary" });
            (Some(p), Some(s))
        } else {
            (None, None)
        };
        let me = Rc::new(Editor {
            t,
            mode,
            routing,
            d,
            stack,
            editor,
            preview_box,
            err,
            target,
            new_id,
            preview_btn,
            submit_btn,
            original: RefCell::new(None),
            original_text: RefCell::new(String::new()),
            previewed: RefCell::new(String::new()),
            busy: Cell::new(false),
            me: RefCell::new(Weak::new()),
        });
        me.me.replace(Rc::downgrade(&me));
        // 预览之后文本又改了：之前预览的请求不再对应
        let w = Rc::downgrade(&me);
        me.editor.connect_changed(move || {
            if let Some(e) = w.upgrade() {
                if e.preview_box.is_visible() && e.editor.text() != *e.previewed.borrow() {
                    e.preview_box.set_visible(false);
                }
            }
        });
        let w = Rc::downgrade(&me);
        reload.connect_clicked(move |_| {
            if let Some(e) = w.upgrade() {
                e.ask_reload();
            }
        });
        me.update_buttons();
        me
    }

    fn update_buttons(&self) {
        let can = self.original.borrow().is_some() && !self.busy.get();
        for b in [&self.preview_btn, &self.submit_btn].into_iter().flatten() {
            b.set_sensitive(can);
        }
    }

    fn set_original(&self, src: Map<String, Value>) {
        let text = serde_json::to_string_pretty(&Value::Object(src.clone())).unwrap_or_default();
        self.editor.set_text(&text);
        self.original_text.replace(text);
        self.original.replace(Some(src));
        self.preview_box.set_visible(false);
        self.stack.set_visible_child_name("editor");
        self.update_buttons();
    }

    /// 预览区：将执行的请求（es 着色）。
    fn show_statements(&self, st: &[String]) {
        util::clear_box(&self.preview_box);
        if st.is_empty() {
            self.preview_box.set_visible(false);
            return;
        }
        let joined = st.iter().map(|s| devtools::display_statement(s)).collect::<Vec<_>>().join("\n\n");
        let lines = joined.lines().count() as i32;
        let (w, _) = kit::code_view(&joined, (lines * 19 + 16).clamp(56, 160));
        self.preview_box.append(&w);
        self.preview_box.set_visible(true);
        self.previewed.replace(self.editor.text());
    }

    fn apply_preset(&self, p: Preset) {
        self.set_original(p.source);
        if let Some(text) = &p.text {
            self.editor.set_text(text);
        }
        self.show_statements(&p.statements);
    }

    /// 取文档（显示加载中，完了换成编辑器或错误）。
    fn reload(&self) {
        let Some(me) = self.me.borrow().upgrade() else { return };
        glib::spawn_future_local(async move {
            me.busy.set(true);
            me.update_buttons();
            kit::set_error(&me.err, "");
            me.stack.set_visible_child_name("loading");
            let r = load(&me.t).await;
            me.busy.set(false);
            match r {
                Ok(src) => me.set_original(src),
                Err(e) => {
                    me.original.replace(None);
                    me.stack.set_visible_child_name("blank");
                    kit::set_error(&me.err, &e);
                    me.update_buttons();
                }
            }
        });
    }

    /// 「读取最新版本」：有没提交的修改时先确认。
    fn ask_reload(&self) {
        if self.busy.get() {
            return;
        }
        let Some(me) = self.me.borrow().upgrade() else { return };
        let dirty = me.mode != Mode::View && me.editor.text() != *me.original_text.borrow();
        glib::spawn_future_local(async move {
            if dirty && !dialogs::confirm(Some(&me.d.window), &tr("designer.discardTitle"), &tr("reports.discardConfirm"), &tr("reports.discard"), true).await {
                return;
            }
            me.reload();
        });
    }

    /// 解析编辑后的文本，算出要提交的修改；不合法或没有修改时给出错误并返回 None。
    fn change(&self) -> Option<Value> {
        kit::set_error(&self.err, "");
        let next = match serde_json::from_str::<Value>(&self.editor.text()) {
            Ok(Value::Object(m)) => m,
            Ok(_) => {
                kit::set_error(&self.err, &tr("es.doc.notObject"));
                return None;
            }
            Err(_) => {
                kit::set_error(&self.err, &tr("es.doc.invalid"));
                return None;
            }
        };
        if self.mode == Mode::Copy {
            let ti = self.target.text().trim().to_string();
            if ti.is_empty() || ti.contains(['*', ',']) {
                kit::set_error(&self.err, &tr("linux.es.doc.indexBad"));
                return None;
            }
            let values = docdiff::insert_values(&next, &ti, self.new_id.text().trim(), &self.routing);
            return Some(json!({"op": "insert", "values": values}));
        }
        let orig = self.original.borrow().clone().unwrap_or_default();
        match docdiff::doc_changes(&orig, &next) {
            Some((set, old)) => Some(json!({"op": "update", "key": Value::Object(self.t.key.clone()), "set": set, "old": old})),
            None => {
                kit::set_error(&self.err, &tr("es.doc.noChange"));
                None
            }
        }
    }

    fn url(&self) -> String {
        format!("/connections/{}/data/apply", api::enc(&self.t.conn.id))
    }

    fn ready(&self) -> bool {
        !self.busy.get() && self.original.borrow().is_some()
    }

    async fn preview(&self) {
        if !self.ready() {
            return;
        }
        let Some(ch) = self.change() else { return };
        self.busy.set(true);
        self.update_buttons();
        let res = api::post(&self.t.server, &self.url(), self.t.body(json!({"changes": [ch], "dry_run": true}))).await;
        self.busy.set(false);
        self.update_buttons();
        match res {
            Ok(v) => {
                let st: Vec<String> = api::arr(&v, "statements").iter().filter_map(|x| x.as_str().map(String::from)).collect();
                self.show_statements(&st);
            }
            Err(e) => kit::set_error(&self.err, &e.text()),
        }
    }

    /// 提交；成功返回 true。
    async fn submit(&self) -> bool {
        if !self.ready() {
            return false;
        }
        let Some(ch) = self.change() else { return false };
        let conn = &self.t.conn;
        if conn.is_prod() && !dialogs::confirm(Some(&self.d.window), &tr("table.prodTitle"), &trf!("table.prodHint", n = 1, name = conn.name), &tr("table.submit"), true).await {
            return false;
        }
        self.busy.set(true);
        self.update_buttons();
        let res = api::post(&self.t.server, &self.url(), self.t.body(json!({"changes": [ch]}))).await;
        self.busy.set(false);
        self.update_buttons();
        match res {
            Ok(v) if v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1) >= 0 => {
                let e = api::s(&v, "error");
                kit::set_error(&self.err, &if e.is_empty() { trf!("table.applyFailedNone", n = 1, err = "") } else { e.to_string() });
                false
            }
            Ok(_) => {
                util::toast_ok(&tr(if self.mode == Mode::Copy { "linux.es.doc.created" } else { "es.doc.saved" }));
                true
            }
            Err(e) => {
                kit::set_error(&self.err, &e.text());
                false
            }
        }
    }
}

/// 打开文档编辑器；保存（或新增）成功返回 true。`preset` 为 Some 时直接用它（自测）。
pub async fn open(t: DocTarget, mode: Mode, preset: Option<Preset>) -> bool {
    let ed = Editor::build(t, mode);
    match preset {
        Some(p) => ed.apply_preset(p),
        None => ed.reload(),
    }
    ed.d.window.present();
    let mut saved = false;
    loop {
        match ed.d.run().await.as_deref() {
            Some("preview") => ed.preview().await,
            Some("submit") => {
                if ed.submit().await {
                    saved = true;
                    break;
                }
            }
            _ => break,
        }
    }
    ed.d.close();
    saved
}
