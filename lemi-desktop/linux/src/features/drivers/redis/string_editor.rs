//! 字符串值编辑器（同网页版 StringEditor.vue）：文本 / JSON / 十六进制 / 图片。值超过单元格上限时先只有前 64 KB，
//! 「加载完整值」取完整值（上限 16 MB）后才能保存。合法 UTF-8 的值按文本编辑，二进制值按十六进制编辑；
//! 保存时文本写成字符串，十六进制写成 $bin。

use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::prelude::*;
use gtk::{gdk, glib};
use serde_json::Value;

use super::json_editor::{JsonTree, LoadFn, SaveFn};
use super::model;
use super::parts::Switch;
use crate::core::icons;
use crate::core::tr;
use crate::trf;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

pub struct StringEditor {
    pub root: gtk::Box,
    editable: Cell<bool>,
    base: RefCell<Value>,
    mode: RefCell<String>,
    /// 编辑框的当前内容（按当前模式；图片模式下保留切换前的内容）
    draft: RefCell<String>,
    switch: Rc<Switch>,
    json_tools: gtk::Box,
    format_btn: gtk::Button,
    minify_btn: gtk::Button,
    tree_btn: gtk::ToggleButton,
    wrap_btn: gtk::ToggleButton,
    meta: gtk::Label,
    partial_bar: gtk::Box,
    partial_label: gtk::Label,
    stack: gtk::Stack,
    tv: gtk::TextView,
    json_ed: Rc<SqlEditor>,
    picture: gtk::Picture,
    img_hint: gtk::Label,
    tree: Rc<JsonTree>,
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
    me: RefCell<Weak<StringEditor>>,
}

impl StringEditor {
    pub fn new(editable: bool) -> Rc<Self> {
        super::style::ensure();
        let root = util::vbox(0);
        root.set_vexpand(true);
        // 工具栏
        let bar = util::hbox(4);
        bar.add_css_class("lemi-rd-bar");
        let switch = Switch::new(&[], "");
        bar.append(&switch.widget);
        let json_tools = util::hbox(2);
        let format_btn = util::icon_button("format", &tr("redis.string.format"));
        let minify_btn = util::icon_button("collapse", &tr("redis.string.minify"));
        let tree_btn = gtk::ToggleButton::new();
        tree_btn.set_child(Some(&icons::image("list", 16)));
        tree_btn.add_css_class("flat");
        tree_btn.set_tooltip_text(Some(&tr("redis.string.tree")));
        json_tools.append(&format_btn);
        json_tools.append(&minify_btn);
        json_tools.append(&tree_btn);
        bar.append(&json_tools);
        let wrap_btn = gtk::ToggleButton::new();
        wrap_btn.set_child(Some(&icons::image("wrap", 16)));
        wrap_btn.add_css_class("flat");
        wrap_btn.set_tooltip_text(Some(&tr("redis.string.wrap")));
        wrap_btn.set_active(true);
        bar.append(&wrap_btn);
        bar.append(&util::spacer());
        let meta = util::muted_line("");
        meta.add_css_class("lemi-small");
        meta.add_css_class("numeric");
        bar.append(&meta);
        let copy = util::icon_button("copy", &tr("common.copy"));
        bar.append(&copy);
        root.append(&bar);
        // 只加载了一部分
        let partial_bar = util::hbox(8);
        partial_bar.add_css_class("lemi-rd-partial");
        let pimg = icons::image("warning", 14);
        pimg.add_css_class("lemi-warning");
        partial_bar.append(&pimg);
        let partial_label = util::label("");
        partial_label.set_hexpand(true);
        util::ellipsize(&partial_label);
        partial_bar.append(&partial_label);
        let load_btn = gtk::Button::with_label(&tr("redis.string.loadFull"));
        partial_bar.append(&load_btn);
        partial_bar.set_visible(false);
        root.append(&partial_bar);
        // 内容
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        stack.set_hexpand(true);
        stack.set_vhomogeneous(false);
        let tv = gtk::TextView::new();
        tv.set_monospace(true);
        tv.add_css_class("lemi-rd-text");
        tv.set_top_margin(10);
        tv.set_bottom_margin(10);
        tv.set_left_margin(12);
        tv.set_right_margin(12);
        tv.set_wrap_mode(gtk::WrapMode::Char);
        let tv_sw = gtk::ScrolledWindow::new();
        tv_sw.set_child(Some(&tv));
        tv_sw.set_vexpand(true);
        stack.add_named(&tv_sw, Some("text"));
        let json_ed = SqlEditor::new("json", editable);
        stack.add_named(&json_ed.root, Some("json"));
        let img_box = util::vbox(8);
        img_box.add_css_class("lemi-rd-image");
        let picture = gtk::Picture::new();
        picture.set_can_shrink(true);
        picture.set_keep_aspect_ratio(true);
        picture.set_halign(gtk::Align::Center);
        picture.set_valign(gtk::Align::Start);
        picture.set_margin_top(16);
        img_box.append(&picture);
        let img_hint = util::muted_line(&tr("redis.string.loadToPreview"));
        img_hint.set_halign(gtk::Align::Center);
        img_hint.set_margin_top(24);
        img_box.append(&img_hint);
        let img_sw = gtk::ScrolledWindow::new();
        img_sw.set_child(Some(&img_box));
        stack.add_named(&img_sw, Some("image"));
        let tree = JsonTree::new(false, 2);
        stack.add_named(&tree.root, Some("tree"));
        root.append(&stack);
        let jerr = util::label("");
        jerr.add_css_class("lemi-rd-jerr");
        jerr.add_css_class("lemi-danger");
        util::ellipsize(&jerr);
        jerr.set_visible(false);
        root.append(&jerr);
        // 底部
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
        foot.set_visible(editable);
        root.append(&foot);

        let ed = Rc::new(StringEditor {
            root,
            editable: Cell::new(editable),
            base: RefCell::new(Value::Null),
            mode: RefCell::new("text".into()),
            draft: RefCell::new(String::new()),
            switch: switch.clone(),
            json_tools,
            format_btn: format_btn.clone(),
            minify_btn: minify_btn.clone(),
            tree_btn: tree_btn.clone(),
            wrap_btn: wrap_btn.clone(),
            meta,
            partial_bar,
            partial_label,
            stack,
            tv: tv.clone(),
            json_ed: json_ed.clone(),
            picture,
            img_hint,
            tree,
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
                let m = m.to_string();
                glib::idle_add_local_once(move || ed.switch_mode(&m));
            }
        });
        let w = Rc::downgrade(&ed);
        tv.buffer().connect_changed(move |b| {
            if let Some(ed) = w.upgrade() {
                if !ed.suppress.get() {
                    ed.draft.replace(b.text(&b.start_iter(), &b.end_iter(), false).to_string());
                    ed.refresh_state();
                }
            }
        });
        let w = Rc::downgrade(&ed);
        json_ed.connect_changed(move || {
            if let Some(ed) = w.upgrade() {
                if !ed.suppress.get() {
                    ed.draft.replace(ed.json_ed.text());
                    ed.refresh_state();
                }
            }
        });
        let w = Rc::downgrade(&ed);
        format_btn.connect_clicked(move |_| {
            if let Some(ed) = w.upgrade() {
                ed.format(true);
            }
        });
        let w = Rc::downgrade(&ed);
        minify_btn.connect_clicked(move |_| {
            if let Some(ed) = w.upgrade() {
                ed.format(false);
            }
        });
        let w = Rc::downgrade(&ed);
        tree_btn.connect_toggled(move |_| {
            if let Some(ed) = w.upgrade() {
                ed.show_mode();
            }
        });
        let w = Rc::downgrade(&ed);
        wrap_btn.connect_toggled(move |_| {
            if let Some(ed) = w.upgrade() {
                ed.apply_wrap();
            }
        });
        let w = Rc::downgrade(&ed);
        copy.connect_clicked(move |_| {
            if let Some(ed) = w.upgrade() {
                let text = if ed.mode.borrow().as_str() == "image" { model::hex_text(&ed.bytes()) } else { ed.draft.borrow().clone() };
                util::copy_text(&text);
                util::toast_info(&tr("common.copied"));
            }
        });
        let w = Rc::downgrade(&ed);
        revert_btn.connect_clicked(move |_| {
            if let Some(ed) = w.upgrade() {
                ed.reset(true);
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
        self.refresh_state();
    }

    pub fn set_saving(&self, busy: bool) {
        self.save_btn.set_sensitive(!busy && self.can_save());
    }

    /// 换成服务端读出的值（每次加载）：按内容选默认模式。
    pub fn set_value(&self, v: Value) {
        self.base.replace(v);
        self.reset(false);
    }

    fn bytes(&self) -> Vec<u8> {
        model::cell_bytes(&self.base.borrow()).unwrap_or_default()
    }

    /// 不是合法 UTF-8（只能按十六进制编辑）。
    fn binary(&self) -> bool {
        let b = self.base.borrow();
        model::is_bin(&b) && model::decode_utf8(&model::cell_bytes(&b).unwrap_or_default()).is_none()
    }

    fn partial(&self) -> bool {
        model::is_partial(&self.base.borrow())
    }

    fn mime(&self) -> &'static str {
        model::image_mime(&self.bytes())
    }

    /// 编辑框的原始内容（按模式），用来判断有没有改动。
    fn text_for(&self, m: &str) -> String {
        if m == "hex" {
            return model::hex_text(&self.bytes());
        }
        if self.binary() {
            return String::new();
        }
        model::decode_utf8(&self.bytes()).unwrap_or_default()
    }

    pub fn dirty(&self) -> bool {
        let m = self.mode.borrow().clone();
        m != "image" && *self.draft.borrow() != self.text_for(&m)
    }

    fn json_error(&self) -> String {
        if self.mode.borrow().as_str() != "json" {
            return String::new();
        }
        let d = self.draft.borrow();
        if d.trim().is_empty() {
            return String::new();
        }
        match serde_json::from_str::<Value>(&d) {
            Ok(_) => String::new(),
            Err(e) => e.to_string(),
        }
    }

    fn can_save(&self) -> bool {
        self.editable.get() && self.dirty() && !self.partial() && self.json_error().is_empty()
    }

    /// 回到当前值；keep_mode 为 false 时按内容重新选模式（图片 → 二进制 → JSON → 文本）。
    fn reset(&self, keep_mode: bool) {
        let binary = self.binary();
        let mime = self.mime();
        if !keep_mode {
            let m = if !mime.is_empty() {
                "image"
            } else if binary {
                "hex"
            } else if model::looks_like_json(&self.text_for("text")) {
                "json"
            } else {
                "text"
            };
            self.mode.replace(m.to_string());
            self.tree_btn.set_active(false);
        }
        let mut list: Vec<(String, String)> = Vec::new();
        if !binary {
            list.push(("text".into(), tr("redis.string.text")));
            list.push(("json".into(), "JSON".into()));
        }
        list.push(("hex".into(), tr("redis.string.hex")));
        if !mime.is_empty() {
            list.push(("image".into(), tr("redis.string.image")));
        }
        let m = self.mode.borrow().clone();
        self.switch.set_options(&list, &m);
        self.draft.replace(self.text_for(&m));
        // 图片
        let tex = if !mime.is_empty() && !self.partial() { gdk::Texture::from_bytes(&glib::Bytes::from_owned(self.bytes())).ok() } else { None };
        self.picture.set_paintable(tex.as_ref());
        self.picture.set_visible(tex.is_some());
        self.img_hint.set_visible(tex.is_none());
        // 大小与部分加载
        let total = model::full_length(&self.base.borrow());
        let mut meta = trf!("redis.string.bytes", n = model::int(total));
        if binary {
            meta.push_str(&format!(" · {}", tr("redis.string.binary")));
        }
        self.meta.set_text(&meta);
        let partial = self.partial();
        self.partial_bar.set_visible(partial);
        if partial {
            self.partial_label.set_text(&trf!("redis.string.partial", n = util::format_bytes(self.bytes().len() as f64), total = util::format_bytes(total as f64)));
        }
        self.show_mode();
        self.refresh_state();
    }

    /// 按模式显示对应的控件，并把草稿放进去。
    fn show_mode(&self) {
        let m = self.mode.borrow().clone();
        let tree = m == "json" && self.tree_btn.is_active();
        self.json_tools.set_visible(m == "json");
        self.wrap_btn.set_visible(m == "text" || m == "json");
        let editable = self.editable.get() && !self.partial();
        self.suppress.set(true);
        match m.as_str() {
            "image" => self.stack.set_visible_child_name("image"),
            "json" if tree => {
                match serde_json::from_str::<Value>(&self.draft.borrow()) {
                    Ok(v) => self.tree.set_doc(v),
                    Err(_) => self.tree.set_doc(Value::Null),
                }
                self.stack.set_visible_child_name("tree");
            }
            "json" => {
                if self.json_ed.text() != *self.draft.borrow() {
                    self.json_ed.set_text(&self.draft.borrow());
                }
                self.json_ed.view.set_editable(editable);
                self.stack.set_visible_child_name("json");
            }
            _ => {
                let b = self.tv.buffer();
                let cur = b.text(&b.start_iter(), &b.end_iter(), false).to_string();
                if cur != *self.draft.borrow() {
                    b.set_text(&self.draft.borrow());
                }
                self.tv.set_editable(editable);
                self.stack.set_visible_child_name("text");
            }
        }
        self.suppress.set(false);
        self.apply_wrap();
    }

    fn apply_wrap(&self) {
        let m = self.mode.borrow().clone();
        let wrap = self.wrap_btn.is_active();
        self.tv.set_wrap_mode(if m == "hex" || !wrap { gtk::WrapMode::None } else { gtk::WrapMode::Char });
        self.json_ed.view.set_wrap_mode(if wrap { gtk::WrapMode::WordChar } else { gtk::WrapMode::None });
    }

    fn refresh_state(&self) {
        let err = self.json_error();
        self.jerr.set_text(&err);
        self.jerr.set_visible(!err.is_empty());
        let d = self.dirty();
        self.foot.set_visible(self.editable.get());
        self.revert_btn.set_sensitive(d);
        let ok = self.can_save();
        self.save_btn.set_sensitive(ok);
        self.preview_btn.set_sensitive(ok);
        let fmt = self.mode.borrow().as_str() == "json" && err.is_empty() && !self.draft.borrow().trim().is_empty();
        self.format_btn.set_sensitive(fmt);
        self.minify_btn.set_sensitive(fmt);
        self.tree_btn.set_sensitive(fmt || self.tree_btn.is_active());
        if d != self.last_dirty.get() {
            self.last_dirty.set(d);
            let f = self.on_dirty.borrow().clone();
            if let Some(f) = f {
                f(d);
            }
        }
    }

    /// 编辑框内容对应的字节（十六进制不合法时返回 None）。
    fn draft_bytes(&self) -> Option<Vec<u8>> {
        if self.mode.borrow().as_str() == "hex" {
            model::parse_hex(&self.draft.borrow())
        } else {
            Some(self.draft.borrow().as_bytes().to_vec())
        }
    }

    /// 切换模式：内容互相换算（文本 ↔ 十六进制按 UTF-8）；有改动时换算改动后的内容。
    fn switch_mode(&self, m: &str) {
        let cur = self.mode.borrow().clone();
        if m == cur {
            return;
        }
        if self.dirty() {
            let Some(bytes) = self.draft_bytes() else {
                util::toast_error(&tr("redis.string.badHex"));
                self.switch.set_value(&cur);
                return;
            };
            match m {
                "hex" => {
                    self.draft.replace(model::hex_text(&bytes));
                }
                "text" | "json" => match model::decode_utf8(&bytes) {
                    Some(s) => {
                        self.draft.replace(s);
                    }
                    None => {
                        util::toast_error(&tr("redis.string.notText"));
                        self.switch.set_value(&cur);
                        return;
                    }
                },
                _ => {}
            }
            self.mode.replace(m.to_string());
        } else {
            self.mode.replace(m.to_string());
            self.draft.replace(self.text_for(m));
        }
        self.show_mode();
        self.refresh_state();
    }

    fn format(&self, pretty: bool) {
        let text = self.draft.borrow().clone();
        match serde_json::from_str::<Value>(&text) {
            Ok(v) => {
                let out = if pretty { serde_json::to_string_pretty(&v) } else { serde_json::to_string(&v) }.unwrap_or(text);
                self.draft.replace(out);
                self.show_mode();
                self.refresh_state();
            }
            Err(e) => util::toast_error(&trf!("redis.string.badJson", err = e)),
        }
    }

    fn save(&self, dry: bool) {
        if self.partial() || !self.dirty() {
            return;
        }
        let err = self.json_error();
        if !err.is_empty() {
            util::toast_error(&trf!("redis.string.badJson", err = err));
            return;
        }
        let Some(b) = self.draft_bytes() else {
            util::toast_error(&tr("redis.string.badHex"));
            return;
        };
        // 文本模式写字符串；十六进制写 $bin（服务端按字节写入）
        let v = if self.mode.borrow().as_str() == "hex" { model::bin_cell(&b) } else { Value::String(self.draft.borrow().clone()) };
        let old = Some(self.base.borrow().clone());
        let f = self.on_save.borrow().clone();
        if let Some(f) = f {
            f(v, old, dry);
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
                Ok(v) => {
                    me.base.replace(v);
                    me.reset(true);
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 智能体读视图用：当前草稿（图片为空）。
    pub fn current_text(&self) -> String {
        self.draft.borrow().clone()
    }
}
