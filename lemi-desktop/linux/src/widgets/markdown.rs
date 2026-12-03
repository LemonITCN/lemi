//! Markdown 原生渲染（docs/desktop.md §8.7）：核心 `md.parse` 给出块结构，这里用原生控件拼：
//! 段落与标题是带 Pango 标记的 GtkLabel（文字全部转义，链接只允许 http/https/mailto，点击用系统浏览器打开），
//! 代码块是只读 GtkSourceView（按核心给的词法着色），表格是网格，Mermaid 与 lemi 引用块嵌入原生绘制的图或结果表。
//! 流式输出时只重建从第一个变化的块开始的部分，前面的控件保留。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{glib, pango};
use serde_json::{json, Value};
use sourceview5::prelude::*;

use crate::core::rpc::call;
use crate::core::{palette, tr};
use crate::widgets::sql_editor::Utf16Map;
use crate::widgets::{lemi_block, util};

pub struct MarkdownView {
    pub root: gtk::Box,
    server: RefCell<String>,
    snapshot: RefCell<Option<Value>>,
    blocks: RefCell<Vec<Value>>,
    text: RefCell<String>,
    seq: Rc<std::cell::Cell<u64>>,
    /// 最近一次解析失败的原因（自测据此判断）。
    pub error: RefCell<Option<String>>,
    /// 至少解析过一次。
    pub parsed: std::cell::Cell<bool>,
}

fn esc(s: &str) -> String {
    glib::markup_escape_text(s).to_string()
}

fn safe_href(h: &str) -> bool {
    let l = h.trim().to_ascii_lowercase();
    l.starts_with("http://") || l.starts_with("https://") || l.starts_with("mailto:")
}

/// 行内元素 → Pango 标记。
pub fn inline_markup(inl: &[Value]) -> String {
    let mut out = String::new();
    for i in inl {
        let t = i.get("t").and_then(Value::as_str).unwrap_or("");
        let s = i.get("s").and_then(Value::as_str).unwrap_or("");
        let kids = i.get("inl").and_then(Value::as_array).map(|a| a.as_slice()).unwrap_or(&[]);
        match t {
            "text" => out.push_str(&esc(s)),
            "b" => out.push_str(&format!("<b>{}</b>", inline_markup(kids))),
            "i" => out.push_str(&format!("<i>{}</i>", inline_markup(kids))),
            "del" => out.push_str(&format!("<s>{}</s>", inline_markup(kids))),
            "code" => {
                let bg = palette::to_css(&palette::with_alpha(&palette::color("text"), 0.08));
                let _ = bg;
                let c = palette::color("text");
                let hex = format!("#{:02x}{:02x}{:02x}14", (c.red() * 255.0) as u8, (c.green() * 255.0) as u8, (c.blue() * 255.0) as u8);
                out.push_str(&format!("<span font_family=\"monospace\" background=\"{hex}\">{}</span>", esc(s)));
            }
            "a" => {
                let href = i.get("href").and_then(Value::as_str).unwrap_or("");
                let inner = if kids.is_empty() { esc(href) } else { inline_markup(kids) };
                if safe_href(href) {
                    out.push_str(&format!("<a href=\"{}\">{}</a>", esc(href), inner));
                } else {
                    out.push_str(&inner);
                }
            }
            "br" => out.push('\n'),
            _ => {
                if !s.is_empty() {
                    out.push_str(&esc(s));
                } else if !kids.is_empty() {
                    out.push_str(&inline_markup(kids));
                }
            }
        }
    }
    out
}

fn para_label(markup: &str) -> gtk::Label {
    let l = gtk::Label::new(None);
    l.set_markup(markup);
    l.set_wrap(true);
    l.set_wrap_mode(pango::WrapMode::WordChar);
    l.set_xalign(0.0);
    l.set_selectable(true);
    l.set_can_focus(false);
    l.set_hexpand(true);
    l.connect_activate_link(|l, uri| {
        util::open_uri(util::root_window(l).as_ref(), uri);
        glib::Propagation::Stop
    });
    l
}

impl MarkdownView {
    pub fn new(server: &str) -> Rc<Self> {
        let root = util::vbox(8);
        root.set_hexpand(true);
        Rc::new(MarkdownView {
            root,
            server: RefCell::new(server.to_string()),
            snapshot: RefCell::new(None),
            blocks: RefCell::new(Vec::new()),
            text: RefCell::new(String::new()),
            seq: Rc::new(std::cell::Cell::new(0)),
            error: RefCell::new(None),
            parsed: std::cell::Cell::new(false),
        })
    }

    /// 设置正文（异步解析；同样的文本不重复解析）。`streaming` 为真时半截的 lemi 引用块先不渲染。
    pub fn set_text(self: &Rc<Self>, text: &str, streaming: bool) {
        if *self.text.borrow() == text {
            return;
        }
        self.text.replace(text.to_string());
        let seq = self.seq.get() + 1;
        self.seq.set(seq);
        let me = Rc::downgrade(self);
        let src = if streaming { hide_partial_lemi(text) } else { text.to_string() };
        glib::spawn_future_local(async move {
            let r = call("md.parse", json!({"text": src, "lang_tokens": true})).await;
            let Some(me) = me.upgrade() else { return };
            if me.seq.get() != seq {
                return;
            }
            me.parsed.set(true);
            match r {
                Ok(v) => {
                    me.error.replace(None);
                    let blocks = v.get("blocks").and_then(Value::as_array).cloned().unwrap_or_default();
                    me.set_blocks(blocks);
                }
                Err(e) => {
                    // 核心解析失败时原样显示文字
                    me.error.replace(Some(format!("{} ({})", e.text(), e.code)));
                    me.set_blocks(vec![json!({"t": "p", "inl": [{"t": "text", "s": src}]})]);
                }
            }
        });
    }

    /// 报告用：引用块按这份快照显示（`None` 时按 ID 现取）。快照变了已有的块全部重建。
    pub fn set_snapshot(&self, snapshot: Option<Value>) {
        if *self.snapshot.borrow() == snapshot {
            return;
        }
        self.snapshot.replace(snapshot);
        let blocks = self.blocks.replace(Vec::new());
        util::clear_box(&self.root);
        self.set_blocks(blocks);
    }

    /// 只重建从第一个不同的块开始的部分。
    pub fn set_blocks(&self, blocks: Vec<Value>) {
        let old = self.blocks.borrow().clone();
        let mut same = 0;
        while same < old.len() && same < blocks.len() && old[same] == blocks[same] {
            same += 1;
        }
        // 删掉 same 之后的控件
        let mut i = 0;
        let mut child = self.root.first_child();
        while let Some(c) = child {
            child = c.next_sibling();
            if i >= same {
                self.root.remove(&c);
            }
            i += 1;
        }
        for b in &blocks[same..] {
            let w = self.build_block(b);
            self.root.append(&w);
        }
        self.blocks.replace(blocks);
    }

    fn build_block(&self, b: &Value) -> gtk::Widget {
        let t = b.get("t").and_then(Value::as_str).unwrap_or("");
        let inl = b.get("inl").and_then(Value::as_array).map(|a| a.as_slice()).unwrap_or(&[]);
        match t {
            "h" => {
                let level = b.get("level").and_then(Value::as_i64).unwrap_or(1);
                let size = match level {
                    1 => "x-large",
                    2 => "large",
                    3 => "medium",
                    _ => "medium",
                };
                let l = para_label(&format!("<span size=\"{size}\" weight=\"bold\">{}</span>", inline_markup(inl)));
                l.set_margin_top(if level <= 2 { 6 } else { 2 });
                l.upcast()
            }
            "p" => para_label(&inline_markup(inl)).upcast(),
            "code" => self.code_block(b).upcast(),
            "mermaid" => lemi_block::mermaid(b.get("code").and_then(Value::as_str).unwrap_or("")).upcast(),
            "lemi" => {
                let kind = b.get("kind").and_then(Value::as_str).unwrap_or("chart");
                let id = b.get("id").and_then(Value::as_str).unwrap_or("");
                let caption = b.get("caption").and_then(Value::as_str).unwrap_or("");
                lemi_block::block(&self.server.borrow(), kind, id, caption, self.snapshot.borrow().as_ref()).upcast()
            }
            "ul" | "ol" => {
                let list = util::vbox(4);
                let start = b.get("start").and_then(Value::as_i64).unwrap_or(1);
                for (i, item) in b.get("items").and_then(Value::as_array).into_iter().flatten().enumerate() {
                    let row = util::hbox(6);
                    let checked = item.get("checked").and_then(Value::as_bool);
                    if let Some(c) = checked {
                        let cb = gtk::CheckButton::new();
                        cb.set_active(c);
                        cb.set_sensitive(false);
                        cb.set_valign(gtk::Align::Start);
                        row.append(&cb);
                    } else {
                        let mark = if t == "ol" { format!("{}.", start + i as i64) } else { "•".to_string() };
                        let l = gtk::Label::new(Some(&mark));
                        l.set_valign(gtk::Align::Start);
                        l.set_width_chars(if t == "ol" { 3 } else { 1 });
                        l.set_xalign(1.0);
                        row.append(&l);
                    }
                    let inner = util::vbox(4);
                    inner.set_hexpand(true);
                    for kid in item.get("blocks").and_then(Value::as_array).into_iter().flatten() {
                        inner.append(&self.build_block(kid));
                    }
                    row.append(&inner);
                    list.append(&row);
                }
                list.upcast()
            }
            "quote" => {
                let q = util::vbox(4);
                q.add_css_class("lemi-quote");
                q.add_css_class("lemi-muted");
                for kid in b.get("blocks").and_then(Value::as_array).into_iter().flatten() {
                    q.append(&self.build_block(kid));
                }
                q.upcast()
            }
            "table" => self.table(b).upcast(),
            "hr" => gtk::Separator::new(gtk::Orientation::Horizontal).upcast(),
            _ => para_label(&esc(&b.to_string())).upcast(),
        }
    }

    fn code_block(&self, b: &Value) -> gtk::Box {
        let text = b.get("text").and_then(Value::as_str).unwrap_or("").trim_end_matches('\n').to_string();
        let lang = b.get("lang").and_then(Value::as_str).unwrap_or("").to_string();
        let frame = util::vbox(0);
        frame.add_css_class("lemi-code-block");
        let head = util::hbox(4);
        head.set_margin_start(8);
        head.set_margin_end(2);
        let ll = util::label(&lang);
        ll.add_css_class("lemi-muted");
        ll.add_css_class("lemi-small");
        ll.set_hexpand(true);
        head.append(&ll);
        let copy = util::icon_button("copy", &tr("common.copy"));
        {
            let text = text.clone();
            copy.connect_clicked(move |_| {
                util::copy_text(&text);
                util::toast_info(&tr("common.copied"));
            });
        }
        head.append(&copy);
        frame.append(&head);
        let buffer = sourceview5::Buffer::new(None);
        buffer.set_text(&text);
        buffer.set_highlight_syntax(false);
        let mgr = sourceview5::StyleSchemeManager::default();
        if let Some(s) = mgr.scheme(if crate::app::theme::is_dark() { "Adwaita-dark" } else { "Adwaita" }) {
            buffer.set_style_scheme(Some(&s));
        }
        // 词法着色（UTF-16 位置）
        if let Some(tokens) = b.get("tokens").and_then(Value::as_array) {
            let map = Utf16Map::new(&text);
            let table = buffer.tag_table();
            let total = buffer.char_count();
            let mut tags: std::collections::HashMap<String, gtk::TextTag> = std::collections::HashMap::new();
            for tk in tokens {
                let Some(a) = tk.as_array() else { continue };
                let s = a.first().and_then(Value::as_i64).unwrap_or(0);
                let l = a.get(1).and_then(Value::as_i64).unwrap_or(0);
                let kind = a.get(2).and_then(Value::as_str).unwrap_or("");
                let Some(c) = palette::try_color(&format!("syntax.{kind}")) else { continue };
                let tag = tags
                    .entry(kind.to_string())
                    .or_insert_with(|| {
                        let t = gtk::TextTag::new(None);
                        t.set_foreground_rgba(Some(&c));
                        table.add(&t);
                        t
                    })
                    .clone();
                let (cs, ce) = (map.to_char(s), map.to_char(s + l).min(total));
                if cs < ce {
                    buffer.apply_tag(&tag, &buffer.iter_at_offset(cs), &buffer.iter_at_offset(ce));
                }
            }
        }
        let view = sourceview5::View::with_buffer(&buffer);
        view.set_editable(false);
        view.set_monospace(true);
        view.set_cursor_visible(false);
        view.set_left_margin(8);
        view.set_right_margin(8);
        view.set_top_margin(2);
        view.set_bottom_margin(6);
        view.add_css_class("lemi-editor");
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&view));
        sw.set_vscrollbar_policy(gtk::PolicyType::Never);
        sw.set_hscrollbar_policy(gtk::PolicyType::Automatic);
        sw.set_propagate_natural_height(true);
        frame.append(&sw);
        frame
    }

    fn table(&self, b: &Value) -> gtk::ScrolledWindow {
        let grid = gtk::Grid::new();
        grid.add_css_class("lemi-md-table");
        let align: Vec<String> = b.get("align").and_then(Value::as_array).map(|a| a.iter().map(|x| x.as_str().unwrap_or("l").to_string()).collect()).unwrap_or_default();
        let cell = |inl: &Value, head: bool, col: usize| -> gtk::Label {
            let parts = inl.as_array().map(|a| a.as_slice()).unwrap_or(&[]);
            let mut m = inline_markup(parts);
            if head {
                m = format!("<b>{m}</b>");
            }
            let l = gtk::Label::new(None);
            l.set_markup(&m);
            l.add_css_class("lemi-md-cell");
            l.set_selectable(true);
            l.set_can_focus(false);
            l.set_xalign(match align.get(col).map(String::as_str) {
                Some("c") => 0.5,
                Some("r") => 1.0,
                _ => 0.0,
            });
            l
        };
        let mut r = 0;
        if let Some(head) = b.get("head").and_then(Value::as_array) {
            for (c, h) in head.iter().enumerate() {
                grid.attach(&cell(h, true, c), c as i32, r, 1, 1);
            }
            r += 1;
        }
        for row in b.get("rows").and_then(Value::as_array).into_iter().flatten() {
            for (c, v) in row.as_array().into_iter().flatten().enumerate() {
                grid.attach(&cell(v, false, c), c as i32, r, 1, 1);
            }
            r += 1;
        }
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&grid));
        sw.set_vscrollbar_policy(gtk::PolicyType::Never);
        sw.set_propagate_natural_height(true);
        sw.set_halign(gtk::Align::Start);
        sw.set_hexpand(false);
        sw.set_max_content_width(2000);
        sw.set_propagate_natural_width(true);
        sw
    }
}

/// 流式输出时，最后一个还没写完 ID 的 lemi 引用块先去掉（同网页版）。
fn hide_partial_lemi(text: &str) -> String {
    if let Some(pos) = text.rfind("```lemi-") {
        let tail = &text[pos..];
        let rest = &tail[3..];
        let complete = rest.contains("```") || rest.trim_end().contains('\n');
        if !complete {
            return text[..pos].to_string();
        }
    }
    text.to_string()
}
