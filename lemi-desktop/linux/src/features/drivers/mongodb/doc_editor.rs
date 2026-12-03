//! MongoDB 整篇文档编辑器（网页版 drivers/mongodb/DocEditor.vue，docs/drivers/mongodb.md §7.3）。四种用法：
//!   编辑：按 _id 经 POST /data/cell（column 为空）取库里当前的整篇（Lemi 文档 JSON，响应原文保序解析，字段顺序与数字原文都不变），
//!         保存提交 replace（args.old 为取回时的紧凑原文，服务端整篇比较做乐观并发，别人改过就报冲突）；
//!   查看：只读；复制：取回后去掉 _id，按新增保存；新增：空文档。新增提交 insert 的 args.doc（JSON 原文，字段顺序保留）。
//! 结果里的那份整篇文档（RowCtx.full_document）经过 serde_json，字段顺序已经丢了：只在查看、复制时兜底
//! （不对应集合的聚合结果、库里已经取不到），编辑一律按 _id 取库里的原文。编辑器只认标准 JSON，不合法时标出行列。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gdk, glib};
use serde_json::{json, Value};

use super::net;
use super::ojson::{self, JNode, JsonError};
use crate::core::model::Conn;
use crate::core::{api, icons, tr};
use crate::features::drivers::DocFuture;
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

#[derive(Clone, Copy, Debug, PartialEq)]
pub enum Mode {
    Edit,
    View,
    Copy,
    Insert,
}

/// 文档所在的集合。
#[derive(Clone)]
pub struct Target {
    pub server: String,
    pub conn: Conn,
    pub catalog: String,
    pub db: String,
    pub table: String,
}

pub type FullDoc = Rc<dyn Fn() -> DocFuture>;

pub struct DocEditor {
    t: Target,
    mode: Mode,
    /// 定位文档的键 {"_id": 单元格}；新增时为 None
    key: Option<Value>,
    full: Option<FullDoc>,
    pub dialog: Rc<Dialog>,
    editor: Rc<SqlEditor>,
    stack: gtk::Stack,
    preview: Rc<SqlEditor>,
    err: gtk::Label,
    format_btn: gtk::Button,
    preview_btn: Option<gtk::Button>,
    save_btn: Option<gtk::Button>,
    initial: RefCell<String>,
    old: RefCell<String>,
    loaded: Cell<bool>,
    busy: Cell<bool>,
    /// 正在取文档（这时可以直接关掉对话框；busy 是正在预览或保存，不能关）
    fetching: Cell<bool>,
    saved: Cell<bool>,
}

/// 打开编辑器；保存成功后调用 `done`（调用方刷新结果或对象树）。
pub fn open(t: Target, mode: Mode, key: Option<Value>, full: Option<FullDoc>, done: Rc<dyn Fn()>) {
    glib::spawn_future_local(async move {
        let ed = DocEditor::new(t, mode, key, full);
        ed.start(None);
        if ed.wait().await {
            done();
        }
    });
}

impl DocEditor {
    pub fn new(t: Target, mode: Mode, key: Option<Value>, full: Option<FullDoc>) -> Rc<Self> {
        let inserting = matches!(mode, Mode::Insert | Mode::Copy);
        let id = key.as_ref().and_then(|k| k.get("_id")).map(ojson::display_value).unwrap_or_default();
        let title = match mode {
            Mode::Edit => trf!("mongodb.doc.editTitle", id = id),
            Mode::View => trf!("mongodb.doc.viewTitle", id = id),
            _ => tr("mongodb.doc.insertTitle"),
        };
        let d = Dialog::new(None, &title, 760);
        d.window.set_default_height(620);

        // 上方一行：集合、格式化、复制
        let head = util::hbox(6);
        let ic = icons::image("collection", 14);
        ic.add_css_class("lemi-muted");
        head.append(&ic);
        let place = if t.db.is_empty() { t.table.clone() } else if t.table.is_empty() { t.db.clone() } else { format!("{}.{}", t.db, t.table) };
        let where_ = util::muted_line(&place);
        where_.add_css_class("lemi-mono");
        head.append(&where_);
        if inserting {
            head.append(&util::badge(&tr("designer.newBadge"), "accent"));
        }
        head.append(&util::spacer());
        let format_btn = util::button(Some("format"), &tr("mongodb.doc.format"));
        format_btn.add_css_class("flat");
        format_btn.set_tooltip_text(Some(&format!("{} (Ctrl+Shift+F)", tr("mongodb.doc.format"))));
        format_btn.set_visible(mode != Mode::View);
        head.append(&format_btn);
        let copy = util::icon_button("copy", &tr("common.copy"));
        head.append(&copy);
        d.content.append(&head);

        // 编辑器（加载中先显示转圈）
        let editor = SqlEditor::new("json", mode != Mode::View);
        editor.root.add_css_class("lemi-code-block");
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        stack.set_hexpand(true);
        let loading = util::hbox(8);
        loading.set_halign(gtk::Align::Center);
        loading.set_valign(gtk::Align::Center);
        loading.append(&util::spinner());
        loading.append(&util::muted_line(&tr("common.loading")));
        stack.add_named(&loading, Some("loading"));
        stack.add_named(&editor.root, Some("editor"));
        stack.set_visible_child_name("loading");
        d.content.append(&stack);

        // 将执行的命令（预览后出现）
        let preview = SqlEditor::new("mongo", false);
        super::read_only_view(&preview);
        preview.root.add_css_class("lemi-code-block");
        preview.root.set_size_request(-1, 108);
        preview.root.set_vexpand(false);
        preview.root.set_visible(false);
        d.content.append(&preview.root);

        let err = util::message_box("error", "");
        err.set_visible(false);
        d.content.append(&err);

        let (preview_btn, save_btn) = if mode == Mode::View {
            d.add_button(&tr("common.close"), "cancel", "");
            (None, None)
        } else {
            d.add_button(&tr("common.cancel"), "cancel", "");
            let p = d.add_button(&tr("table.previewCmd"), "preview", "");
            let s = d.add_button(&tr("common.save"), "save", if t.conn.is_prod() { "danger" } else { "primary" });
            (Some(p), Some(s))
        };

        let ed = Rc::new(DocEditor {
            t,
            mode,
            key,
            full,
            dialog: d.clone(),
            editor: editor.clone(),
            stack,
            preview,
            err,
            format_btn: format_btn.clone(),
            preview_btn,
            save_btn,
            initial: RefCell::new(String::new()),
            old: RefCell::new(String::new()),
            loaded: Cell::new(false),
            busy: Cell::new(false),
            fetching: Cell::new(false),
            saved: Cell::new(false),
        });

        {
            let w = Rc::downgrade(&ed);
            format_btn.connect_clicked(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.format();
                }
            });
            let w = Rc::downgrade(&ed);
            editor.set_action("format", move || {
                if let Some(ed) = w.upgrade() {
                    ed.format();
                }
            });
            let w = Rc::downgrade(&ed);
            copy.connect_clicked(move |_| {
                if let Some(ed) = w.upgrade() {
                    util::copy_text(&ed.editor.text());
                    util::toast_info(&tr("common.copied"));
                }
            });
            // 改了内容：之前的预览与错误作废
            let w = Rc::downgrade(&ed);
            editor.connect_changed(move || {
                if let Some(ed) = w.upgrade() {
                    if ed.loaded.get() {
                        ed.preview.root.set_visible(false);
                        ed.err.set_visible(false);
                    }
                }
            });
            // Ctrl+S 保存
            let keys = gtk::EventControllerKey::new();
            keys.set_propagation_phase(gtk::PropagationPhase::Capture);
            let w = Rc::downgrade(&ed);
            keys.connect_key_pressed(move |_, k, _, st| {
                let Some(ed) = w.upgrade() else { return glib::Propagation::Proceed };
                if st.contains(gdk::ModifierType::CONTROL_MASK) && k.to_lower() == gdk::Key::s && ed.mode != Mode::View {
                    ed.dialog.respond("save");
                    return glib::Propagation::Stop;
                }
                glib::Propagation::Proceed
            });
            d.window.add_controller(keys);
            // 有改动或正在保存时，关窗先问（对话框自己的处理已经发出了「取消」，这里只拦下关闭）
            let w = Rc::downgrade(&ed);
            d.window.connect_close_request(move |_| match w.upgrade() {
                Some(ed) if ed.busy.get() || (ed.dirty() && !ed.saved.get()) => glib::Propagation::Stop,
                _ => glib::Propagation::Proceed,
            });
        }
        ed.sync();
        ed
    }

    /// 显示并开始取文档。`preloaded` 为 /data/cell 响应的原文（自测用，不访问网络）。
    pub fn start(self: &Rc<Self>, preloaded: Option<String>) {
        self.dialog.window.present();
        if self.mode == Mode::Insert {
            self.apply(None);
            let b = &self.editor.buffer;
            if let Some(it) = b.iter_at_line_offset(1, 2) {
                b.place_cursor(&it);
            }
            self.editor.grab_focus();
            return;
        }
        if let Some(text) = preloaded {
            match ojson::parse(&text).map_err(|e| e.text()).and_then(|r| doc_of(&r)) {
                Ok(doc) => self.apply(Some(if self.mode == Mode::Copy { doc.without(&["_id"]) } else { doc })),
                Err(e) => self.fail_load(&e),
            }
            return;
        }
        self.fetching.set(true);
        self.sync();
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = me.fetch().await;
            me.fetching.set(false);
            match r {
                Ok(doc) => {
                    me.apply(Some(if me.mode == Mode::Copy { doc.without(&["_id"]) } else { doc }));
                    me.editor.grab_focus();
                }
                Err(e) => me.fail_load(&e),
            }
        });
    }

    /// 等用户操作到关闭；保存成功返回 true。
    pub async fn wait(self: &Rc<Self>) -> bool {
        loop {
            let r = self.dialog.run().await;
            match r.as_deref() {
                Some("save") => {
                    if self.save().await {
                        self.dialog.close();
                        return true;
                    }
                }
                Some("preview") => self.preview().await,
                _ => {
                    if self.busy.get() {
                        continue;
                    }
                    if self.dirty()
                        && !dialogs::confirm(Some(&self.dialog.window), &tr("designer.discardTitle"), &tr("linux.mongo.doc.discardHint"), &tr("designer.discard"), true).await
                    {
                        continue;
                    }
                    self.dialog.close();
                    return false;
                }
            }
        }
    }

    pub fn close(&self) {
        self.dialog.close();
    }

    /// 文档已经取到（自测等待用）。
    pub(super) fn is_loaded(&self) -> bool {
        self.loaded.get() && !self.fetching.get()
    }

    /// 当前显示的错误（自测核对冲突提示用）。
    pub(super) fn error_text(&self) -> String {
        if self.err.is_visible() {
            self.err.text().to_string()
        } else {
            String::new()
        }
    }

    /// 自测：按当前内容生成的变更（与保存时提交的相同）。
    pub(super) fn change_for_selftest(&self) -> Option<Value> {
        self.change()
    }

    fn dirty(&self) -> bool {
        self.mode != Mode::View && self.loaded.get() && self.editor.text() != *self.initial.borrow()
    }

    fn inserting(&self) -> bool {
        matches!(self.mode, Mode::Insert | Mode::Copy)
    }

    // ---------- 取文档 ----------

    async fn fetch(&self) -> Result<JNode, String> {
        let mut failed = None;
        if let Some(key) = self.key.clone().filter(|_| !self.t.table.is_empty()) {
            let mut body = json!({"db": self.t.db, "table": self.t.table, "column": "", "key": key});
            if !self.t.catalog.is_empty() {
                body["catalog"] = json!(self.t.catalog);
            }
            let path = format!("/connections/{}/data/cell", api::enc(&self.t.conn.id));
            match net::fetch_tree(&self.t.server, "POST", &path, Some(body)).await {
                Ok(r) => return doc_of(&r),
                // 查看、复制时库里取不到（例如结果里的这一行已经被删了）：用结果里的那份
                Err(e) if self.mode != Mode::Edit && self.full.is_some() => failed = Some(e.text()),
                Err(e) => return Err(e.text()),
            }
        }
        if self.mode != Mode::Edit {
            if let Some(f) = &self.full {
                if let Some(doc) = f().await {
                    if let Some(o) = doc.as_object() {
                        return ojson::from_cells(o);
                    }
                }
            }
        }
        Err(failed.unwrap_or_else(|| tr("linux.mongo.doc.unavailable")))
    }

    /// 显示取到的文档；None 为新增的空文档。
    fn apply(&self, doc: Option<JNode>) {
        let text = doc.as_ref().map(|d| d.print("  ")).unwrap_or_else(|| "{\n  \n}".to_string());
        *self.old.borrow_mut() = doc.as_ref().map(JNode::compact).unwrap_or_default();
        *self.initial.borrow_mut() = text.clone();
        self.editor.set_text(&text);
        self.stack.set_visible_child_name("editor");
        self.loaded.set(true);
        self.sync();
    }

    fn fail_load(&self, msg: &str) {
        self.stack.set_visible_child_name("editor");
        self.show_err(msg);
        self.sync();
    }

    // ---------- 校验、预览、保存 ----------

    fn base(&self) -> Value {
        let mut b = json!({"db": self.t.db, "table": self.t.table});
        if !self.t.catalog.is_empty() {
            b["catalog"] = json!(self.t.catalog);
        }
        b
    }

    /// 校验并生成变更；不合法时就地显示错误并定位，返回 None。
    fn change(&self) -> Option<Value> {
        self.err.set_visible(false);
        let text = self.editor.text();
        match ojson::parse(&text) {
            Ok(n) if n.is_obj() => {}
            Ok(_) => {
                self.show_err(&tr("mongodb.doc.notObject"));
                return None;
            }
            Err(e) => {
                self.show_syntax(&e);
                return None;
            }
        }
        if self.inserting() {
            return Some(json!({"op": "insert", "args": {"doc": text}}));
        }
        Some(json!({"op": "replace", "key": self.key.clone().unwrap_or(Value::Null), "args": {"doc": text, "old": *self.old.borrow()}}))
    }

    fn can_submit(&self) -> bool {
        self.mode != Mode::View && self.loaded.get() && !self.busy.get() && !self.fetching.get() && (self.inserting() || !self.old.borrow().is_empty())
    }

    async fn preview(&self) {
        if !self.can_submit() {
            return;
        }
        let Some(ch) = self.change() else { return };
        let mut body = self.base();
        body["changes"] = json!([ch]);
        body["dry_run"] = json!(true);
        self.busy.set(true);
        self.sync();
        let r = api::post(&self.t.server, &format!("/connections/{}/data/apply", api::enc(&self.t.conn.id)), body).await;
        self.busy.set(false);
        self.sync();
        match r {
            Ok(v) => {
                let stmts: Vec<String> = api::arr(&v, "statements").iter().filter_map(|x| x.as_str().map(String::from)).collect();
                self.show_statements(&stmts);
                if v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1) >= 0 {
                    self.show_err(api::s(&v, "error"));
                }
            }
            Err(e) => self.show_err(&e.text()),
        }
    }

    /// 显示将执行的命令（预览的结果；自测也用它填写死的样例）。
    pub fn show_statements(&self, stmts: &[String]) {
        self.preview.set_text(&stmts.join("\n"));
        self.preview.root.set_visible(true);
    }

    pub(super) async fn save(&self) -> bool {
        if !self.can_submit() {
            return false;
        }
        let Some(ch) = self.change() else { return false };
        let conn = &self.t.conn;
        if conn.is_prod()
            && !dialogs::confirm(Some(&self.dialog.window), &tr("table.prodTitle"), &trf!("table.prodHint", n = 1, name = conn.name), &tr("table.submit"), true).await
        {
            return false;
        }
        let mut body = self.base();
        body["changes"] = json!([ch]);
        self.busy.set(true);
        self.sync();
        let r = api::post(&self.t.server, &format!("/connections/{}/data/apply", api::enc(&conn.id)), body).await;
        self.busy.set(false);
        self.sync();
        match r {
            Ok(v) if v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1) >= 0 => {
                // 乐观并发的冲突（「第 1 处修改没有生效：该行已被别人修改或删除……」）与执行失败都在这里显示
                self.show_err(api::s(&v, "error"));
                false
            }
            Ok(_) => {
                self.saved.set(true);
                util::toast_ok(&tr("common.saved"));
                true
            }
            Err(e) => {
                self.show_err(&e.text());
                false
            }
        }
    }

    fn format(&self) {
        if self.mode == Mode::View || !self.loaded.get() {
            return;
        }
        match ojson::parse(&self.editor.text()) {
            Ok(n) => {
                self.editor.replace_all_text(&n.print("  "));
                self.err.set_visible(false);
            }
            Err(e) => self.show_syntax(&e),
        }
    }

    // ---------- 界面状态 ----------

    fn sync(&self) {
        let ok = self.can_submit();
        self.format_btn.set_sensitive(self.loaded.get() && !self.busy.get() && !self.fetching.get());
        if let Some(b) = &self.preview_btn {
            b.set_sensitive(ok);
        }
        if let Some(b) = &self.save_btn {
            b.set_sensitive(ok);
        }
    }

    fn show_err(&self, msg: &str) {
        self.err.set_text(msg);
        self.err.set_visible(!msg.is_empty());
    }

    /// 语法错误：显示行列并把光标放到出错的位置。
    fn show_syntax(&self, e: &JsonError) {
        self.show_err(&e.text());
        let b = &self.editor.buffer;
        let mut it = b.iter_at_offset(e.pos as i32);
        b.place_cursor(&it);
        self.editor.view.scroll_to_iter(&mut it, 0.2, false, 0.0, 0.0);
        self.editor.grab_focus();
    }
}

/// /data/cell 的响应 → 整篇文档（value.$json，或 value 本身）。
fn doc_of(r: &JNode) -> Result<JNode, String> {
    let v = r.get("value").cloned().unwrap_or_else(JNode::null);
    let doc = v.get("$json").cloned().unwrap_or(v);
    if doc.is_obj() {
        Ok(doc)
    } else {
        Err(tr("mongodb.doc.notObject"))
    }
}
