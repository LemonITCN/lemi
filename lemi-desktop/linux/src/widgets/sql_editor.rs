//! SQL 编辑器（GtkSourceView 5）：不用 sourceview 自带的语言定义，着色由核心 `lang.tokens` 给出词法，
//! 输入后 30 ms 节流请求一次（大于 200 KB 的文档只请求可见区域上下各 200 行），回来时文档又变了就丢弃。
//! 补全提供者调用 `lang.complete`；Ctrl+Enter 执行当前语句（`lang.statement_at`）或选中的文字；
//! 格式化 `lang.format`；查找替换用 GtkSourceSearchContext；行号、括号匹配、当前行高亮由 sourceview 提供。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::Rc;
use std::time::Duration;

use gtk::prelude::*;
use gtk::{gdk, glib};
use serde_json::{json, Value};
use sourceview5::prelude::*;

use crate::app::theme;
use crate::core::ctx::ctx;
use crate::core::rpc::{call, rpc};
use crate::core::{palette, tr};
use crate::widgets::completion::{CompletionTarget, LemiCompletion};
use crate::widgets::util;

pub const TOKEN_TYPES: [&str; 14] = [
    "keyword", "function", "type", "ident", "quoted_ident", "string", "number", "comment", "operator", "punct", "variable", "field", "command", "error",
];

/// UTF-16 码元偏移 ↔ 字符偏移（GtkTextBuffer 按字符计）。只有文本里有 BMP 以外的字符时才需要换算。
pub struct Utf16Map {
    /// 每个字符开始处的 UTF-16 偏移；None 表示两者相同
    starts: Option<Vec<u32>>,
}

impl Utf16Map {
    pub fn new(text: &str) -> Self {
        if !text.chars().any(|c| c as u32 > 0xFFFF) {
            return Utf16Map { starts: None };
        }
        let mut v = Vec::with_capacity(text.len());
        let mut u = 0u32;
        for c in text.chars() {
            v.push(u);
            u += c.len_utf16() as u32;
        }
        v.push(u);
        Utf16Map { starts: Some(v) }
    }

    pub fn to_char(&self, u16pos: i64) -> i32 {
        match &self.starts {
            None => u16pos.max(0) as i32,
            Some(v) => match v.binary_search(&(u16pos.max(0) as u32)) {
                Ok(i) => i as i32,
                Err(i) => i as i32,
            },
        }
    }

    pub fn to_u16(&self, char_pos: i32) -> i64 {
        match &self.starts {
            None => char_pos as i64,
            Some(v) => v.get(char_pos.max(0) as usize).copied().unwrap_or(*v.last().unwrap_or(&0)) as i64,
        }
    }
}

type Action = Rc<dyn Fn()>;

pub struct SqlEditor {
    pub root: gtk::Box,
    pub view: sourceview5::View,
    pub buffer: sourceview5::Buffer,
    language: RefCell<String>,
    version: Cell<u64>,
    timer: RefCell<Option<glib::SourceId>>,
    tags: RefCell<HashMap<String, gtk::TextTag>>,
    target: Rc<RefCell<CompletionTarget>>,
    actions: RefCell<HashMap<String, Action>>,
    search_bar: gtk::Revealer,
    search_entry: gtk::SearchEntry,
    replace_entry: gtk::Entry,
    replace_row: gtk::Box,
    search_count: gtk::Label,
    search_settings: sourceview5::SearchSettings,
    search: sourceview5::SearchContext,
    on_changed: RefCell<Option<Rc<dyn Fn()>>>,
    /// 嵌在卡片里的只读代码（智能体工具卡片等）：固定不显示行号，不跟编辑器设置
    lines_fixed: Cell<Option<bool>>,
}

impl SqlEditor {
    pub fn new(language: &str, editable: bool) -> Rc<Self> {
        let buffer = sourceview5::Buffer::new(None);
        buffer.set_highlight_matching_brackets(true);
        buffer.set_highlight_syntax(false);
        let view = sourceview5::View::with_buffer(&buffer);
        view.set_monospace(true);
        view.set_show_line_numbers(true);
        view.set_highlight_current_line(true);
        view.set_auto_indent(true);
        view.set_smart_backspace(true);
        view.set_tab_width(4);
        view.set_insert_spaces_instead_of_tabs(true);
        view.set_editable(editable);
        view.set_top_margin(4);
        view.set_bottom_margin(4);
        view.set_left_margin(4);
        view.add_css_class("lemi-editor");
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&view));
        sw.set_vexpand(true);
        sw.set_hexpand(true);

        let search_settings = sourceview5::SearchSettings::new();
        search_settings.set_wrap_around(true);
        let search = sourceview5::SearchContext::new(&buffer, Some(&search_settings));
        search.set_highlight(true);

        // 查找替换栏
        let search_entry = gtk::SearchEntry::new();
        search_entry.set_hexpand(true);
        search_entry.set_placeholder_text(Some(&tr("common.search")));
        let search_count = gtk::Label::new(None);
        search_count.add_css_class("lemi-muted");
        search_count.add_css_class("lemi-small");
        let replace_entry = gtk::Entry::new();
        replace_entry.set_hexpand(true);
        replace_entry.set_placeholder_text(Some(&tr("linux.editor.replaceWith")));
        let sbox = util::vbox(4);
        sbox.add_css_class("lemi-filterbar");
        let row1 = util::hbox(4);
        row1.append(&search_entry);
        row1.append(&search_count);
        let prev = util::icon_button("chevron-up", &tr("linux.editor.findPrev"));
        let next = util::icon_button("chevron-down", &tr("linux.editor.findNext"));
        let case = gtk::ToggleButton::with_label("Aa");
        case.add_css_class("flat");
        case.set_tooltip_text(Some(&tr("linux.editor.matchCase")));
        let word = gtk::ToggleButton::with_label("W");
        word.add_css_class("flat");
        word.set_tooltip_text(Some(&tr("linux.editor.wholeWord")));
        let regex = gtk::ToggleButton::with_label(".*");
        regex.add_css_class("flat");
        regex.set_tooltip_text(Some(&tr("linux.editor.regex")));
        let toggle_replace = util::icon_button("edit", &tr("linux.editor.replace"));
        let close = util::icon_button("close", &tr("common.close"));
        for w in [prev.upcast_ref::<gtk::Widget>(), next.upcast_ref(), case.upcast_ref(), word.upcast_ref(), regex.upcast_ref(), toggle_replace.upcast_ref(), close.upcast_ref()] {
            row1.append(w);
        }
        let replace_row = util::hbox(4);
        replace_row.append(&replace_entry);
        let rep1 = gtk::Button::with_label(&tr("linux.editor.replace"));
        let rep_all = gtk::Button::with_label(&tr("linux.editor.replaceAll"));
        replace_row.append(&rep1);
        replace_row.append(&rep_all);
        replace_row.set_visible(false);
        sbox.append(&row1);
        sbox.append(&replace_row);
        let search_bar = gtk::Revealer::new();
        search_bar.set_child(Some(&sbox));
        search_bar.set_reveal_child(false);

        let root = util::vbox(0);
        root.append(&search_bar);
        root.append(&sw);

        let ed = Rc::new(SqlEditor {
            root,
            view,
            buffer,
            language: RefCell::new(language.to_string()),
            version: Cell::new(0),
            timer: RefCell::new(None),
            tags: RefCell::new(HashMap::new()),
            target: Rc::new(RefCell::new(CompletionTarget::default())),
            actions: RefCell::new(HashMap::new()),
            search_bar,
            search_entry,
            replace_entry,
            replace_row,
            search_count,
            search_settings,
            search,
            on_changed: RefCell::new(None),
            lines_fixed: Cell::new(None),
        });
        ed.create_tags();
        ed.apply_style();
        ed.apply_settings();

        // 着色节流
        {
            let w = Rc::downgrade(&ed);
            ed.buffer.connect_changed(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.schedule_tokens();
                    let cb = ed.on_changed.borrow().clone();
                    if let Some(f) = cb {
                        f();
                    }
                }
            });
        }
        // 大文档滚动时补着色
        {
            let w = Rc::downgrade(&ed);
            sw.vadjustment().connect_value_changed(move |_| {
                if let Some(ed) = w.upgrade() {
                    if ed.buffer.char_count() > 200_000 {
                        ed.schedule_tokens();
                    }
                }
            });
        }
        // 补全
        {
            let completion = ed.view.completion();
            completion.set_show_icons(true);
            completion.set_select_on_show(true);
            let provider = LemiCompletion::new(ed.target.clone());
            completion.add_provider(&provider);
        }
        // 快捷键（先于文本框处理）
        {
            let keys = gtk::EventControllerKey::new();
            keys.set_propagation_phase(gtk::PropagationPhase::Capture);
            let w = Rc::downgrade(&ed);
            keys.connect_key_pressed(move |_, k, _, st| {
                let Some(ed) = w.upgrade() else { return glib::Propagation::Proceed };
                ed.on_key(k, st)
            });
            ed.view.add_controller(keys);
        }
        // 查找栏事件
        {
            let w = Rc::downgrade(&ed);
            ed.search_entry.connect_search_changed(move |e| {
                if let Some(ed) = w.upgrade() {
                    let text = e.text();
                    ed.search_settings.set_search_text(if text.is_empty() { None } else { Some(text.as_str()) });
                    ed.find(true, false);
                }
            });
            let w = Rc::downgrade(&ed);
            ed.search_entry.connect_activate(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.find(true, true);
                }
            });
            let w = Rc::downgrade(&ed);
            ed.search_entry.connect_stop_search(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.close_search();
                }
            });
            let w = Rc::downgrade(&ed);
            next.connect_clicked(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.find(true, true);
                }
            });
            let w = Rc::downgrade(&ed);
            prev.connect_clicked(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.find(false, true);
                }
            });
            let w = Rc::downgrade(&ed);
            case.connect_toggled(move |b| {
                if let Some(ed) = w.upgrade() {
                    ed.search_settings.set_case_sensitive(b.is_active());
                    ed.update_count();
                }
            });
            let w = Rc::downgrade(&ed);
            word.connect_toggled(move |b| {
                if let Some(ed) = w.upgrade() {
                    ed.search_settings.set_at_word_boundaries(b.is_active());
                    ed.update_count();
                }
            });
            let w = Rc::downgrade(&ed);
            regex.connect_toggled(move |b| {
                if let Some(ed) = w.upgrade() {
                    ed.search_settings.set_regex_enabled(b.is_active());
                    ed.update_count();
                }
            });
            let w = Rc::downgrade(&ed);
            toggle_replace.connect_clicked(move |_| {
                if let Some(ed) = w.upgrade() {
                    let v = !ed.replace_row.is_visible();
                    ed.replace_row.set_visible(v);
                }
            });
            let w = Rc::downgrade(&ed);
            close.connect_clicked(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.close_search();
                }
            });
            let w = Rc::downgrade(&ed);
            rep1.connect_clicked(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.replace_one();
                }
            });
            let w = Rc::downgrade(&ed);
            rep_all.connect_clicked(move |_| {
                if let Some(ed) = w.upgrade() {
                    let r = ed.replace_entry.text().to_string();
                    let _ = ed.search.replace_all(&r);
                    ed.update_count();
                }
            });
            let w = Rc::downgrade(&ed);
            ed.search.connect_occurrences_count_notify(move |_| {
                if let Some(ed) = w.upgrade() {
                    ed.update_count();
                }
            });
        }
        {
            let w = Rc::downgrade(&ed);
            theme::on_change(move || {
                let Some(ed) = w.upgrade() else { return false };
                ed.apply_style();
                ed.apply_settings();
                true
            });
        }
        ed
    }

    // ---------- 设置与外观 ----------

    fn create_tags(&self) {
        let table = self.buffer.tag_table();
        let mut tags = self.tags.borrow_mut();
        for t in TOKEN_TYPES {
            let tag = gtk::TextTag::new(Some(&format!("lemi-syntax-{t}")));
            table.add(&tag);
            tags.insert(t.to_string(), tag);
        }
    }

    fn apply_style(&self) {
        let mgr = sourceview5::StyleSchemeManager::default();
        let id = if theme::is_dark() { "Adwaita-dark" } else { "Adwaita" };
        if let Some(s) = mgr.scheme(id).or_else(|| mgr.scheme(if theme::is_dark() { "classic-dark" } else { "classic" })) {
            self.buffer.set_style_scheme(Some(&s));
        }
        for (t, tag) in self.tags.borrow().iter() {
            match palette::try_color(&format!("syntax.{t}")) {
                Some(c) => tag.set_foreground_rgba(Some(&c)),
                None => tag.set_foreground_rgba(None),
            }
            if t == "comment" {
                tag.set_style(gtk::pango::Style::Italic);
            }
            if t == "error" {
                tag.set_underline(gtk::pango::Underline::Error);
            }
        }
    }

    /// 编辑器设置（§9.6 editor：tab_size、word_wrap、line_numbers；字体由应用样式 .lemi-editor 控制）。
    pub fn apply_settings(&self) {
        let c = ctx();
        let tab = c.setting_f64("editor.tab_size", 4.0) as u32;
        self.view.set_tab_width(if tab == 0 { 4 } else { tab });
        self.view.set_indent_width(-1);
        self.view.set_wrap_mode(if c.setting_bool("editor.word_wrap", false) { gtk::WrapMode::WordChar } else { gtk::WrapMode::None });
        let lines = self.lines_fixed.get().unwrap_or_else(|| c.setting_bool("editor.line_numbers", true));
        self.view.set_show_line_numbers(lines);
    }

    /// 固定显示或不显示行号（不再跟随编辑器设置）。
    pub fn set_line_numbers_fixed(&self, on: bool) {
        self.lines_fixed.set(Some(on));
        self.view.set_show_line_numbers(on);
    }

    pub fn language(&self) -> String {
        self.language.borrow().clone()
    }

    /// 补全的目标：服务器、连接、库（切库后调用）。
    pub fn set_completion_target(&self, server: &str, connection_id: &str, catalog: &str, db: &str) {
        let mut t = self.target.borrow_mut();
        t.server = server.to_string();
        t.connection_id = connection_id.to_string();
        t.catalog = catalog.to_string();
        t.db = db.to_string();
        t.language = self.language.borrow().clone();
    }

    pub fn connect_changed(&self, f: impl Fn() + 'static) {
        self.on_changed.replace(Some(Rc::new(f)));
    }

    /// 编辑器内的快捷动作：run（当前语句/选中）、run-all、format、explain。
    pub fn set_action(&self, name: &str, f: impl Fn() + 'static) {
        self.actions.borrow_mut().insert(name.to_string(), Rc::new(f));
    }

    fn fire(&self, name: &str) -> bool {
        let f = self.actions.borrow().get(name).cloned();
        match f {
            Some(f) => {
                f();
                true
            }
            None => false,
        }
    }

    fn on_key(self: &Rc<Self>, k: gdk::Key, st: gdk::ModifierType) -> glib::Propagation {
        let ctrl = st.contains(gdk::ModifierType::CONTROL_MASK);
        let shift = st.contains(gdk::ModifierType::SHIFT_MASK);
        let alt = st.contains(gdk::ModifierType::ALT_MASK);
        let enter = k == gdk::Key::Return || k == gdk::Key::KP_Enter;
        let lower = k.to_lower();
        let handled = if ctrl && enter {
            self.fire(if shift { "run-all" } else { "run" })
        } else if (ctrl && shift && lower == gdk::Key::f) || (ctrl && alt && lower == gdk::Key::l) {
            self.fire("format")
        } else if ctrl && !shift && lower == gdk::Key::f {
            self.open_search(false);
            true
        } else if ctrl && lower == gdk::Key::h {
            self.open_search(true);
            true
        } else if k == gdk::Key::F3 {
            self.find(!shift, true);
            true
        } else if k == gdk::Key::Escape && self.search_bar.reveals_child() {
            self.close_search();
            true
        } else {
            false
        };
        if handled {
            glib::Propagation::Stop
        } else {
            glib::Propagation::Proceed
        }
    }

    // ---------- 文本 ----------

    pub fn text(&self) -> String {
        self.buffer.text(&self.buffer.start_iter(), &self.buffer.end_iter(), true).to_string()
    }

    pub fn set_text(&self, s: &str) {
        self.buffer.set_text(s);
        self.buffer.place_cursor(&self.buffer.start_iter());
    }

    /// 整体替换文本（可撤销）。
    pub fn replace_all_text(&self, s: &str) {
        self.buffer.begin_user_action();
        let (mut a, mut b) = (self.buffer.start_iter(), self.buffer.end_iter());
        self.buffer.delete(&mut a, &mut b);
        self.buffer.insert(&mut a, s);
        self.buffer.end_user_action();
    }

    pub fn selected_text(&self) -> Option<String> {
        let (a, b) = self.buffer.selection_bounds()?;
        let s = self.buffer.text(&a, &b, true).to_string();
        if s.trim().is_empty() {
            None
        } else {
            Some(s)
        }
    }

    /// 光标位置（UTF-16 偏移）。
    pub fn cursor_u16(&self, text: &str) -> i64 {
        let it = self.buffer.iter_at_mark(&self.buffer.get_insert());
        Utf16Map::new(text).to_u16(it.offset())
    }

    pub fn grab_focus(&self) {
        self.view.grab_focus();
    }

    /// 要执行的 SQL：有选中就是选中的；否则 `all` 为真时全文，不然是光标所在语句（核心切分）。
    pub async fn sql_to_run(&self, all: bool) -> String {
        if !all {
            if let Some(s) = self.selected_text() {
                return s;
            }
        }
        let text = self.text();
        if all {
            return text;
        }
        let pos = self.cursor_u16(&text);
        match call("lang.statement_at", json!({"language": self.language(), "text": text, "pos": pos})).await {
            Ok(r) => {
                let map = Utf16Map::new(&text);
                let s = map.to_char(r.get("start").and_then(Value::as_i64).unwrap_or(0));
                let e = map.to_char(r.get("end").and_then(Value::as_i64).unwrap_or(0));
                if e > s {
                    let a = self.buffer.iter_at_offset(s);
                    let b = self.buffer.iter_at_offset(e);
                    // 短暂选中执行的语句，让用户看到执行了哪一段
                    self.buffer.select_range(&a, &b);
                    let me_buf = self.buffer.clone();
                    let cursor = self.buffer.iter_at_mark(&self.buffer.get_insert()).offset();
                    glib::timeout_add_local_once(Duration::from_millis(350), move || {
                        let it = me_buf.iter_at_offset(cursor);
                        if me_buf.has_selection() {
                            me_buf.place_cursor(&it);
                        }
                    });
                    self.buffer.text(&a, &b, true).to_string()
                } else {
                    String::new()
                }
            }
            Err(_) => text,
        }
    }

    /// 格式化选中的部分或全文。
    pub async fn format(&self) {
        let (range, text) = match self.buffer.selection_bounds() {
            Some((a, b)) => (Some((a.offset(), b.offset())), self.buffer.text(&a, &b, true).to_string()),
            None => (None, self.text()),
        };
        let indent = (ctx().setting_f64("editor.tab_size", 2.0) as i64).clamp(1, 8);
        match call("lang.format", json!({"language": self.language(), "text": text, "indent": indent})).await {
            Ok(r) => {
                let out = r.get("text").and_then(Value::as_str).unwrap_or("").to_string();
                if out.is_empty() {
                    return;
                }
                self.buffer.begin_user_action();
                let (mut a, mut b) = match range {
                    Some((s, e)) => (self.buffer.iter_at_offset(s), self.buffer.iter_at_offset(e)),
                    None => (self.buffer.start_iter(), self.buffer.end_iter()),
                };
                self.buffer.delete(&mut a, &mut b);
                self.buffer.insert(&mut a, &out);
                self.buffer.end_user_action();
            }
            Err(e) => util::toast_error(&format!("{}{}", tr("console.formatFailed"), e.text())),
        }
    }

    // ---------- 着色 ----------

    fn schedule_tokens(self: &Rc<Self>) {
        self.version.set(self.version.get() + 1);
        if let Some(id) = self.timer.borrow_mut().take() {
            id.remove();
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local_once(Duration::from_millis(30), move || {
            if let Some(ed) = w.upgrade() {
                ed.timer.borrow_mut().take();
                ed.request_tokens();
            }
        });
        self.timer.replace(Some(id));
    }

    fn request_tokens(self: &Rc<Self>) {
        let text = self.text();
        let ver = self.version.get();
        let map = Utf16Map::new(&text);
        let mut params = json!({"language": self.language(), "text": text});
        let mut range: Option<(i32, i32)> = None;
        if text.len() > 200_000 {
            // 只请求可见区域上下各 200 行
            let rect = self.view.visible_rect();
            let top = self.view.iter_at_location(rect.x(), rect.y()).map(|i| i.line()).unwrap_or(0);
            let bottom = self.view.iter_at_location(rect.x(), rect.y() + rect.height()).map(|i| i.line()).unwrap_or(top);
            let a = self.buffer.iter_at_line((top - 200).max(0)).map(|i| i.offset()).unwrap_or(0);
            let b = self.buffer.iter_at_line(bottom + 200).map(|i| i.offset()).unwrap_or_else(|| self.buffer.end_iter().offset());
            range = Some((a, b));
            params["from"] = json!(map.to_u16(a));
            params["to"] = json!(map.to_u16(b));
        }
        let w = Rc::downgrade(self);
        rpc().call("lang.tokens", params, move |res| {
            let Some(ed) = w.upgrade() else { return };
            if ed.version.get() != ver {
                return;
            }
            if let Ok(r) = res {
                ed.apply_tokens(r.get("tokens").and_then(Value::as_array).map(|a| a.as_slice()).unwrap_or(&[]), &map, range);
            }
        });
    }

    fn apply_tokens(&self, tokens: &[Value], map: &Utf16Map, range: Option<(i32, i32)>) {
        let (start, end) = match range {
            Some((a, b)) => (self.buffer.iter_at_offset(a), self.buffer.iter_at_offset(b)),
            None => (self.buffer.start_iter(), self.buffer.end_iter()),
        };
        let tags = self.tags.borrow();
        for tag in tags.values() {
            self.buffer.remove_tag(tag, &start, &end);
        }
        let total = self.buffer.char_count();
        for t in tokens {
            let Some(a) = t.as_array() else { continue };
            let s = a.first().and_then(Value::as_i64).unwrap_or(0);
            let l = a.get(1).and_then(Value::as_i64).unwrap_or(0);
            let kind = a.get(2).and_then(Value::as_str).unwrap_or("");
            let Some(tag) = tags.get(kind) else { continue };
            let cs = map.to_char(s);
            let ce = map.to_char(s + l);
            if cs >= total || ce <= cs {
                continue;
            }
            let i1 = self.buffer.iter_at_offset(cs);
            let i2 = self.buffer.iter_at_offset(ce.min(total));
            self.buffer.apply_tag(tag, &i1, &i2);
        }
    }

    // ---------- 查找替换 ----------

    pub fn open_search(&self, replace: bool) {
        self.search_bar.set_reveal_child(true);
        self.replace_row.set_visible(replace);
        if let Some(s) = self.selected_text() {
            if !s.contains('\n') {
                self.search_entry.set_text(&s);
            }
        }
        self.search_entry.grab_focus();
    }

    fn close_search(&self) {
        self.search_bar.set_reveal_child(false);
        self.search_settings.set_search_text(None);
        self.view.grab_focus();
    }

    fn find(&self, forward: bool, step: bool) {
        let insert = self.buffer.iter_at_mark(&self.buffer.get_insert());
        let from = match (forward, step, self.buffer.selection_bounds()) {
            (true, true, Some((_, b))) => b,
            (false, _, Some((a, _))) => a,
            _ => insert,
        };
        let found = if forward { self.search.forward(&from) } else { self.search.backward(&from) };
        if let Some((a, b, _)) = found {
            self.buffer.select_range(&a, &b);
            let mut it = a;
            self.view.scroll_to_iter(&mut it, 0.15, false, 0.0, 0.0);
        }
        self.update_count();
    }

    fn replace_one(&self) {
        if let Some((mut a, mut b)) = self.buffer.selection_bounds() {
            let r = self.replace_entry.text().to_string();
            if self.search.replace(&mut a, &mut b, &r).is_ok() {
                self.find(true, false);
                return;
            }
        }
        self.find(true, true);
    }

    fn update_count(&self) {
        let n = self.search.occurrences_count();
        self.search_count.set_text(&if n > 0 { n.to_string() } else { String::new() });
    }
}
