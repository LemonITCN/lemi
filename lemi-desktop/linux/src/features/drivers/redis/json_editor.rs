//! JSON 树（ReJSON 文档编辑与字符串的树形查看共用）与 ReJSON 文档编辑器（同网页版 JsonDocEditor.vue）：
//! 树（双击改值、改字段名，换类型，增删字段与元素）/ 文本（整篇 JSON）两种方式，保存时整篇写回（docs/drivers/redis.md §8.2）。
//! 文档超过单元格上限时先只有截断的文本，「加载完整值」取完整文档后才能编辑。

use std::cell::{Cell, RefCell};
use std::collections::HashSet;
use std::future::Future;
use std::pin::Pin;
use std::rc::{Rc, Weak};

use gtk::prelude::*;
use gtk::{gdk, glib};
use serde_json::Value;

use super::jsonedit::{self, JRow, Seg, KINDS};
use super::model;
use super::parts::{self, Switch};
use crate::core::icons;
use crate::core::rpc::RpcError;
use crate::core::tr;
use crate::trf;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

/// 树最多显示的行数（更大的文档用文本方式看）。
const MAX_ROWS: usize = 3000;

pub type LoadFn = Rc<dyn Fn() -> Pin<Box<dyn Future<Output = Result<Value, RpcError>>>>>;
/// 保存：新值、旧值（乐观并发核对用；没有时为 None）、只预览命令。
pub type SaveFn = Rc<dyn Fn(Value, Option<Value>, bool)>;

// ---------- JSON 树 ----------

pub struct JsonTree {
    pub root: gtk::ScrolledWindow,
    list: gtk::ListBox,
    doc: RefCell<Value>,
    toggled: RefCell<HashSet<String>>,
    /// 正在编辑的行：行标识、是否改字段名
    editing: RefCell<Option<(String, bool)>>,
    editable: Cell<bool>,
    expand_depth: usize,
    on_change: RefCell<Option<Rc<dyn Fn()>>>,
    me: RefCell<Weak<JsonTree>>,
}

impl JsonTree {
    pub fn new(editable: bool, expand_depth: usize) -> Rc<Self> {
        super::style::ensure();
        let list = gtk::ListBox::new();
        list.set_selection_mode(gtk::SelectionMode::None);
        list.add_css_class("lemi-rj-list");
        let root = gtk::ScrolledWindow::new();
        root.set_child(Some(&list));
        root.set_vexpand(true);
        root.set_hexpand(true);
        let t = Rc::new(JsonTree {
            root,
            list,
            doc: RefCell::new(Value::Null),
            toggled: RefCell::new(HashSet::new()),
            editing: RefCell::new(None),
            editable: Cell::new(editable),
            expand_depth,
            on_change: RefCell::new(None),
            me: RefCell::new(Weak::new()),
        });
        t.me.replace(Rc::downgrade(&t));
        t
    }

    pub fn set_doc(&self, doc: Value) {
        self.doc.replace(doc);
        self.editing.replace(None);
        self.render();
    }

    pub fn doc(&self) -> Value {
        self.doc.borrow().clone()
    }

    pub fn set_editable(&self, on: bool) {
        self.editable.set(on);
        self.render();
    }

    /// 文档被用户改了（树里的任何修改）。
    pub fn connect_changed(&self, f: impl Fn() + 'static) {
        self.on_change.replace(Some(Rc::new(f)));
    }

    fn me(&self) -> Option<Rc<JsonTree>> {
        self.me.borrow().upgrade()
    }

    /// 用户修改：换文档、重画、通知。
    fn update(&self, doc: Value) {
        self.doc.replace(doc);
        self.render();
        let f = self.on_change.borrow().clone();
        if let Some(f) = f {
            f();
        }
    }

    fn render(&self) {
        let Some(me) = self.me() else { return };
        util::clear_box_list(&self.list);
        let rows = jsonedit::flatten(&self.doc.borrow(), &self.toggled.borrow(), self.expand_depth, MAX_ROWS);
        let mut focus: Option<gtk::Entry> = None;
        for r in &rows {
            let (w, e) = me.row_widget(r);
            if e.is_some() {
                focus = e;
            }
            let lr = gtk::ListBoxRow::new();
            lr.set_activatable(false);
            lr.set_child(Some(&w));
            self.list.append(&lr);
        }
        if let Some(e) = focus {
            glib::idle_add_local_once(move || {
                e.grab_focus();
                e.select_region(0, -1);
            });
        }
    }

    fn row_widget(self: &Rc<Self>, r: &JRow) -> (gtk::Widget, Option<gtk::Entry>) {
        let editable = self.editable.get();
        let bx = util::hbox(4);
        bx.add_css_class("lemi-rj-row");
        bx.set_margin_start(6 + r.depth as i32 * 16);
        let container = matches!(r.kind, "object" | "array");
        if container {
            let b = gtk::Button::new();
            b.set_child(Some(&icons::image(if r.open { "chevron-down" } else { "chevron-right" }, 12)));
            b.add_css_class("flat");
            b.add_css_class("lemi-rj-tw");
            b.set_valign(gtk::Align::Center);
            let w = Rc::downgrade(self);
            let id = r.id.clone();
            b.connect_clicked(move |_| {
                if let Some(t) = w.upgrade() {
                    t.toggle(&id);
                }
            });
            bx.append(&b);
        } else {
            let sp = gtk::Box::new(gtk::Orientation::Horizontal, 0);
            sp.set_size_request(16, -1);
            bx.append(&sp);
        }
        let editing = self.editing.borrow().clone();
        let mut entry: Option<gtk::Entry> = None;
        let key_box = util::hbox(0);
        key_box.set_margin_end(4);
        if let Some(seg) = &r.key {
            if editing.as_ref().map(|(id, k)| id == &r.id && *k).unwrap_or(false) {
                let e = self.edit_entry(r, true, match seg {
                    Seg::Key(k) => k.clone(),
                    Seg::Idx(i) => i.to_string(),
                });
                e.set_width_chars(18);
                key_box.append(&e);
                entry = Some(e);
            } else {
                let (text, cls) = match seg {
                    Seg::Key(k) => (k.clone(), "lemi-rj-key"),
                    Seg::Idx(i) => (i.to_string(), "lemi-rj-idx"),
                };
                let l = gtk::Label::new(Some(&text));
                l.add_css_class(cls);
                l.set_ellipsize(gtk::pango::EllipsizeMode::End);
                l.set_max_width_chars(40);
                if editable && matches!(seg, Seg::Key(_)) {
                    self.on_double_click(&l, &r.id, true);
                }
                key_box.append(&l);
            }
            let colon = gtk::Label::new(Some(":"));
            colon.add_css_class("lemi-rj-colon");
            key_box.append(&colon);
            bx.append(&key_box);
        }
        if editing.as_ref().map(|(id, k)| id == &r.id && !*k).unwrap_or(false) {
            let e = self.edit_entry(r, false, r.scalar.clone());
            e.set_hexpand(true);
            bx.append(&e);
            entry = Some(e);
        } else if r.kind == "boolean" && editable {
            let dd = gtk::DropDown::from_strings(&["true", "false"]);
            dd.set_selected(if r.scalar == "true" { 0 } else { 1 });
            dd.set_valign(gtk::Align::Center);
            let w = Rc::downgrade(self);
            let path = r.path.clone();
            dd.connect_selected_notify(move |d| {
                let Some(t) = w.upgrade() else { return };
                let v = Value::Bool(d.selected() == 0);
                let path = path.clone();
                // 不在下拉的通知里重建列表
                glib::idle_add_local_once(move || {
                    let doc = jsonedit::set_at(&t.doc.borrow(), &path, v);
                    t.update(doc);
                });
            });
            bx.append(&dd);
        } else {
            let l = gtk::Label::new(Some(&r.preview));
            l.add_css_class(&format!("lemi-rj-{}", r.kind));
            l.set_ellipsize(gtk::pango::EllipsizeMode::End);
            l.set_xalign(0.0);
            l.set_max_width_chars(90);
            if editable && matches!(r.kind, "string" | "number") {
                self.on_double_click(&l, &r.id, false);
            }
            bx.append(&l);
        }
        let sp = util::spacer();
        bx.append(&sp);
        if editable {
            let tools = util::hbox(2);
            tools.add_css_class("lemi-rj-tools");
            let kind_btn = gtk::Button::with_label(&tr(&format!("redis.json.kinds.{}", r.kind)));
            kind_btn.add_css_class("flat");
            kind_btn.set_tooltip_text(Some(&tr("redis.json.type")));
            {
                let w = Rc::downgrade(self);
                let path = r.path.clone();
                let cur = r.kind;
                kind_btn.connect_clicked(move |b| {
                    if let Some(t) = w.upgrade() {
                        t.kind_menu(b, &path, cur);
                    }
                });
            }
            tools.append(&kind_btn);
            if container {
                let add = util::icon_button("plus", &tr(if r.kind == "object" { "redis.json.addField" } else { "redis.json.addItem" }));
                let w = Rc::downgrade(self);
                let path = r.path.clone();
                let id = r.id.clone();
                let open = r.open;
                let is_obj = r.kind == "object";
                add.connect_clicked(move |_| {
                    if let Some(t) = w.upgrade() {
                        t.add(&path, &id, open, is_obj);
                    }
                });
                tools.append(&add);
            }
            if !r.path.is_empty() {
                let rm = util::icon_button("close", &tr("redis.json.remove"));
                let w = Rc::downgrade(self);
                let path = r.path.clone();
                rm.connect_clicked(move |_| {
                    if let Some(t) = w.upgrade() {
                        let doc = jsonedit::remove_at(&t.doc.borrow(), &path);
                        t.update(doc);
                    }
                });
                tools.append(&rm);
            }
            bx.append(&tools);
        }
        (bx.upcast(), entry)
    }

    fn on_double_click(self: &Rc<Self>, l: &gtk::Label, id: &str, key: bool) {
        let g = gtk::GestureClick::new();
        let w = Rc::downgrade(self);
        let id = id.to_string();
        g.connect_pressed(move |_, n, _, _| {
            if n == 2 {
                if let Some(t) = w.upgrade() {
                    let id = id.clone();
                    glib::idle_add_local_once(move || {
                        t.editing.replace(Some((id, key)));
                        t.render();
                    });
                }
            }
        });
        l.add_controller(g);
    }

    /// 行内编辑框：回车提交、Esc 取消、失去焦点提交。
    fn edit_entry(self: &Rc<Self>, r: &JRow, key: bool, text: String) -> gtk::Entry {
        let e = gtk::Entry::new();
        e.set_text(&text);
        e.set_valign(gtk::Align::Center);
        let done = Rc::new(Cell::new(false));
        let commit = {
            let w = Rc::downgrade(self);
            let row = r.clone();
            let done = done.clone();
            Rc::new(move |text: Option<String>| {
                if done.replace(true) {
                    return;
                }
                let Some(t) = w.upgrade() else { return };
                let row = row.clone();
                glib::idle_add_local_once(move || t.commit(&row, key, text));
            })
        };
        {
            let c = commit.clone();
            e.connect_activate(move |e| c(Some(e.text().to_string())));
        }
        let kc = gtk::EventControllerKey::new();
        {
            let c = commit.clone();
            kc.connect_key_pressed(move |_, k, _, _| {
                if k == gdk::Key::Escape {
                    c(None);
                    return glib::Propagation::Stop;
                }
                glib::Propagation::Proceed
            });
        }
        e.add_controller(kc);
        let fc = gtk::EventControllerFocus::new();
        {
            let c = commit.clone();
            let we = e.downgrade();
            fc.connect_leave(move |_| {
                if let Some(e) = we.upgrade() {
                    c(Some(e.text().to_string()));
                }
            });
        }
        e.add_controller(fc);
        e
    }

    /// 提交行内编辑（text 为 None 时取消）。
    fn commit(&self, r: &JRow, key: bool, text: Option<String>) {
        let cur = self.editing.borrow().clone();
        if cur.as_ref().map(|(id, k)| id != &r.id || *k != key).unwrap_or(true) {
            return;
        }
        self.editing.replace(None);
        let Some(text) = text else {
            self.render();
            return;
        };
        if key {
            let old = match &r.key {
                Some(Seg::Key(k)) => k.clone(),
                _ => {
                    self.render();
                    return;
                }
            };
            if text == old {
                self.render();
                return;
            }
            let next = jsonedit::rename_at(&self.doc.borrow(), &r.path, &text);
            match next {
                Some(doc) => self.update(doc),
                None => {
                    util::toast_error(&trf!("redis.json.dupKey", name = text));
                    self.render();
                }
            }
            return;
        }
        match jsonedit::parse_scalar(r.kind, &text) {
            Some(v) => {
                let doc = jsonedit::set_at(&self.doc.borrow(), &r.path, v);
                self.update(doc);
            }
            None => {
                util::toast_error(&tr("redis.json.badNumber"));
                self.render();
            }
        }
    }

    fn toggle(&self, id: &str) {
        {
            let mut t = self.toggled.borrow_mut();
            if !t.remove(id) {
                t.insert(id.to_string());
            }
        }
        self.render();
    }

    /// 换类型的菜单。
    fn kind_menu(self: &Rc<Self>, anchor: &gtk::Button, path: &[Seg], cur: &str) {
        let pop = gtk::Popover::new();
        let bx = util::vbox(0);
        for k in KINDS {
            let b = gtk::Button::with_label(&tr(&format!("redis.json.kinds.{k}")));
            b.add_css_class("flat");
            if k == cur {
                b.add_css_class("lemi-accent");
            }
            if let Some(l) = b.child().and_downcast::<gtk::Label>() {
                l.set_xalign(0.0);
            }
            let w = Rc::downgrade(self);
            let path = path.to_vec();
            let p2 = pop.downgrade();
            b.connect_clicked(move |_| {
                if let Some(p) = p2.upgrade() {
                    p.popdown();
                }
                let Some(t) = w.upgrade() else { return };
                let path = path.clone();
                glib::idle_add_local_once(move || {
                    let doc = {
                        let d = t.doc.borrow();
                        let v = jsonedit::get_at(&d, &path).cloned().unwrap_or(Value::Null);
                        jsonedit::set_at(&d, &path, jsonedit::convert(&v, k))
                    };
                    t.update(doc);
                });
            });
            bx.append(&b);
        }
        pop.set_child(Some(&bx));
        pop.set_parent(anchor);
        pop.connect_closed(|p| {
            let p = p.clone();
            glib::idle_add_local_once(move || p.unparent());
        });
        pop.popup();
    }

    /// 加字段（对象）或元素（数组）：确保父节点展开，然后编辑新字段的名字（对象）或值（数组）。
    fn add(&self, path: &[Seg], id: &str, open: bool, is_obj: bool) {
        let (doc, np) = jsonedit::append_at(&self.doc.borrow(), path, "field");
        if !open {
            let mut t = self.toggled.borrow_mut();
            if !t.remove(id) {
                t.insert(id.to_string());
            }
        }
        // 新元素是 null：数组元素先变成空字符串再编辑值
        let doc = if is_obj { doc } else { jsonedit::set_at(&doc, &np, Value::String(String::new())) };
        self.editing.replace(Some((jsonedit::path_id(&np), is_obj)));
        self.update(doc);
    }
}

// ---------- ReJSON 文档编辑器 ----------

pub struct JsonDocEditor {
    pub root: gtk::Box,
    editable: Cell<bool>,
    base: RefCell<Value>,
    orig: RefCell<String>,
    mode: RefCell<String>,
    switch: Rc<Switch>,
    partial_bar: gtk::Box,
    stack: gtk::Stack,
    tree: Rc<JsonTree>,
    text_ed: Rc<SqlEditor>,
    raw: gtk::TextView,
    jerr: gtk::Label,
    foot: gtk::Box,
    revert_btn: gtk::Button,
    preview_btn: gtk::Button,
    save_btn: gtk::Button,
    suppress: Cell<bool>,
    last_dirty: Cell<bool>,
    on_save: RefCell<Option<SaveFn>>,
    on_dirty: RefCell<Option<Rc<dyn Fn(bool)>>>,
    load_full: RefCell<Option<LoadFn>>,
    me: RefCell<Weak<JsonDocEditor>>,
}

fn compact(v: &Value) -> String {
    serde_json::to_string(v).unwrap_or_default()
}

impl JsonDocEditor {
    pub fn new(editable: bool) -> Rc<Self> {
        super::style::ensure();
        let root = util::vbox(0);
        root.set_vexpand(true);
        let bar = util::hbox(4);
        bar.add_css_class("lemi-rd-bar");
        let switch = Switch::new(&parts::opts(&[("tree", tr("redis.json.tree")), ("text", tr("redis.json.text"))]), "tree");
        bar.append(&switch.widget);
        bar.append(&util::spacer());
        let copy = util::icon_button("copy", &tr("common.copy"));
        bar.append(&copy);
        root.append(&bar);
        let partial_bar = util::hbox(8);
        partial_bar.add_css_class("lemi-rd-partial");
        let pimg = icons::image("warning", 14);
        pimg.add_css_class("lemi-warning");
        partial_bar.append(&pimg);
        let pl = util::label(&tr("redis.json.partial"));
        pl.set_hexpand(true);
        util::ellipsize(&pl);
        partial_bar.append(&pl);
        let load_btn = gtk::Button::with_label(&tr("redis.string.loadFull"));
        partial_bar.append(&load_btn);
        partial_bar.set_visible(false);
        root.append(&partial_bar);
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        stack.set_vhomogeneous(false);
        let tree = JsonTree::new(editable, 2);
        stack.add_named(&tree.root, Some("tree"));
        let text_ed = SqlEditor::new("json", editable);
        stack.add_named(&text_ed.root, Some("text"));
        let raw = gtk::TextView::new();
        raw.set_editable(false);
        raw.set_monospace(true);
        raw.set_wrap_mode(gtk::WrapMode::Char);
        raw.add_css_class("lemi-rd-text");
        util::margin(&raw, 0);
        raw.set_left_margin(12);
        raw.set_top_margin(8);
        let raw_sw = gtk::ScrolledWindow::new();
        raw_sw.set_child(Some(&raw));
        stack.add_named(&raw_sw, Some("raw"));
        root.append(&stack);
        let jerr = util::label("");
        jerr.add_css_class("lemi-rd-jerr");
        jerr.add_css_class("lemi-danger");
        util::ellipsize(&jerr);
        jerr.set_visible(false);
        root.append(&jerr);
        let foot = util::hbox(8);
        foot.add_css_class("lemi-rd-foot");
        let revert_btn = util::button(Some("undo"), &tr("redis.string.revert"));
        revert_btn.add_css_class("flat");
        foot.append(&revert_btn);
        foot.append(&util::spacer());
        let preview_btn = util::icon_button("code", &tr("table.previewCmd"));
        foot.append(&preview_btn);
        let save_btn = util::button(Some("check"), &tr("redis.string.save"));
        save_btn.add_css_class("suggested-action");
        foot.append(&save_btn);
        root.append(&foot);
        let ed = Rc::new(JsonDocEditor {
            root,
            editable: Cell::new(editable),
            base: RefCell::new(Value::Null),
            orig: RefCell::new(String::new()),
            mode: RefCell::new("tree".into()),
            switch: switch.clone(),
            partial_bar,
            stack,
            tree: tree.clone(),
            text_ed: text_ed.clone(),
            raw,
            jerr,
            foot,
            revert_btn: revert_btn.clone(),
            preview_btn: preview_btn.clone(),
            save_btn: save_btn.clone(),
            suppress: Cell::new(false),
            last_dirty: Cell::new(false),
            on_save: RefCell::new(None),
            on_dirty: RefCell::new(None),
            load_full: RefCell::new(None),
            me: RefCell::new(Weak::new()),
        });
        ed.me.replace(Rc::downgrade(&ed));
        let w = Rc::downgrade(&ed);
        switch.connect_changed(move |m| {
            if let Some(ed) = w.upgrade() {
                ed.switch_mode(m);
            }
        });
        let w = Rc::downgrade(&ed);
        tree.connect_changed(move || {
            if let Some(ed) = w.upgrade() {
                ed.refresh_state();
            }
        });
        let w = Rc::downgrade(&ed);
        text_ed.connect_changed(move || {
            if let Some(ed) = w.upgrade() {
                if !ed.suppress.get() {
                    ed.refresh_state();
                }
            }
        });
        let w = Rc::downgrade(&ed);
        copy.connect_clicked(move |_| {
            if let Some(ed) = w.upgrade() {
                let text = if ed.mode.borrow().as_str() == "text" { ed.text_ed.text() } else { serde_json::to_string_pretty(&ed.tree.doc()).unwrap_or_default() };
                util::copy_text(&text);
                util::toast_info(&tr("common.copied"));
            }
        });
        let w = Rc::downgrade(&ed);
        revert_btn.connect_clicked(move |_| {
            if let Some(ed) = w.upgrade() {
                ed.reset();
            }
        });
        let w = Rc::downgrade(&ed);
        preview_btn.connect_clicked(move |_| {
            if let Some(ed) = w.upgrade() {
                ed.save(true);
            }
        });
        let w = Rc::downgrade(&ed);
        save_btn.connect_clicked(move |_| {
            if let Some(ed) = w.upgrade() {
                ed.save(false);
            }
        });
        let w = Rc::downgrade(&ed);
        load_btn.connect_clicked(move |b| {
            if let Some(ed) = w.upgrade() {
                ed.load_all(b);
            }
        });
        let kc = gtk::EventControllerKey::new();
        let w = Rc::downgrade(&ed);
        kc.connect_key_pressed(move |_, k, _, st| {
            if st.contains(gdk::ModifierType::CONTROL_MASK) && k.to_lower() == gdk::Key::s {
                if let Some(ed) = w.upgrade() {
                    ed.save(false);
                }
                return glib::Propagation::Stop;
            }
            glib::Propagation::Proceed
        });
        ed.root.add_controller(kc);
        ed
    }

    pub fn connect_save(&self, f: SaveFn) {
        self.on_save.replace(Some(f));
    }

    pub fn connect_dirty(&self, f: impl Fn(bool) + 'static) {
        self.on_dirty.replace(Some(Rc::new(f)));
    }

    pub fn set_load_full(&self, f: LoadFn) {
        self.load_full.replace(Some(f));
    }

    pub fn set_editable(&self, on: bool) {
        self.editable.set(on);
        self.tree.set_editable(on);
        self.text_ed.view.set_editable(on);
        self.foot.set_visible(on && !self.partial());
    }

    pub fn set_saving(&self, busy: bool) {
        self.save_btn.set_sensitive(!busy && self.dirty() && self.error().is_empty());
    }

    /// 换成服务端读出的值（每次加载）。
    pub fn set_value(&self, v: Value) {
        self.base.replace(v);
        self.reset();
    }

    fn partial(&self) -> bool {
        model::is_trunc(&self.base.borrow())
    }

    fn reset(&self) {
        let doc = self.base.borrow().get("$json").cloned().unwrap_or(Value::Null);
        self.orig.replace(compact(&doc));
        self.suppress.set(true);
        self.text_ed.set_text(&serde_json::to_string_pretty(&doc).unwrap_or_default());
        self.suppress.set(false);
        self.tree.set_doc(doc);
        let partial = self.partial();
        self.partial_bar.set_visible(partial);
        if partial {
            let t = self.base.borrow().get("$trunc").and_then(Value::as_str).unwrap_or("").to_string();
            self.raw.buffer().set_text(&t);
            self.stack.set_visible_child_name("raw");
            self.switch.widget.set_sensitive(false);
        } else {
            self.switch.widget.set_sensitive(true);
            let m = self.mode.borrow().clone();
            self.stack.set_visible_child_name(&m);
        }
        self.foot.set_visible(self.editable.get() && !partial);
        self.refresh_state();
    }

    /// 文本方式下的 JSON 错误（树方式为空）。
    fn error(&self) -> String {
        if self.mode.borrow().as_str() != "text" {
            return String::new();
        }
        match serde_json::from_str::<Value>(&self.text_ed.text()) {
            Ok(_) => String::new(),
            Err(e) => e.to_string(),
        }
    }

    pub fn dirty(&self) -> bool {
        if self.partial() {
            return false;
        }
        if self.mode.borrow().as_str() == "text" {
            match serde_json::from_str::<Value>(&self.text_ed.text()) {
                Ok(v) => compact(&v) != *self.orig.borrow(),
                Err(_) => true,
            }
        } else {
            compact(&self.tree.doc()) != *self.orig.borrow()
        }
    }

    fn refresh_state(&self) {
        let err = self.error();
        self.jerr.set_text(&err);
        self.jerr.set_visible(!err.is_empty());
        let d = self.dirty();
        self.revert_btn.set_sensitive(d);
        self.preview_btn.set_sensitive(d && err.is_empty());
        self.save_btn.set_sensitive(d && err.is_empty());
        if d != self.last_dirty.get() {
            self.last_dirty.set(d);
            let f = self.on_dirty.borrow().clone();
            if let Some(f) = f {
                f(d);
            }
        }
    }

    fn switch_mode(&self, m: &str) {
        if self.mode.borrow().as_str() == m {
            return;
        }
        if m == "tree" {
            let text = self.text_ed.text();
            match serde_json::from_str::<Value>(&text) {
                Ok(v) => self.tree.set_doc(v),
                Err(e) => {
                    util::toast_error(&trf!("redis.json.badJson", err = e));
                    self.switch.set_value("text");
                    return;
                }
            }
        } else {
            self.suppress.set(true);
            self.text_ed.set_text(&serde_json::to_string_pretty(&self.tree.doc()).unwrap_or_default());
            self.suppress.set(false);
        }
        self.mode.replace(m.to_string());
        self.stack.set_visible_child_name(m);
        self.refresh_state();
    }

    fn save(&self, dry: bool) {
        if self.partial() || !self.dirty() {
            return;
        }
        let doc = if self.mode.borrow().as_str() == "text" {
            match serde_json::from_str::<Value>(&self.text_ed.text()) {
                Ok(v) => v,
                Err(e) => {
                    util::toast_error(&trf!("redis.json.badJson", err = e));
                    return;
                }
            }
        } else {
            self.tree.doc()
        };
        let base = self.base.borrow().clone();
        let old = if model::is_json_cell(&base) { Some(base) } else { None };
        let f = self.on_save.borrow().clone();
        if let Some(f) = f {
            f(doc, old, dry);
        }
    }

    fn load_all(&self, b: &gtk::Button) {
        let Some(f) = self.load_full.borrow().clone() else { return };
        let Some(me) = self.me.borrow().upgrade() else { return };
        b.set_sensitive(false);
        let b = b.clone();
        glib::spawn_future_local(async move {
            let r = f().await;
            b.set_sensitive(true);
            match r {
                Ok(v) => me.set_value(v),
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 智能体读视图用：当前文档（文本）。
    pub fn current_text(&self) -> String {
        if self.mode.borrow().as_str() == "text" {
            self.text_ed.text()
        } else {
            compact(&self.tree.doc())
        }
    }
}
