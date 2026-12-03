//! 设置页共用的小部件：小节标题（带说明气泡与右侧按钮）、偏好分组（一行一个设置的卡片）、表格卡片、
//! 只显示一次的密钥对话框、数字输入。

use std::cell::Cell;

use gtk::prelude::*;

use crate::core::tr;
use crate::features::settings::section;
use crate::widgets::dialogs::Dialog;
use crate::widgets::util;

/// 小节标题：标题 + 可选的「i」气泡 + 右侧按钮。
pub fn header(title: &str, tip: &str, actions: &[&gtk::Widget]) -> gtk::Box {
    let row = util::hbox(6);
    let t = section(title);
    t.set_margin_bottom(0);
    row.append(&t);
    if !tip.is_empty() {
        row.append(&util::info_tip(tip));
    }
    row.append(&util::spacer());
    for a in actions {
        row.append(*a);
    }
    row.set_margin_bottom(8);
    row
}

/// 偏好分组：带边框的卡片，一行一个设置，行间有分隔线。
pub struct Group {
    pub root: gtk::Box,
    rows: Cell<usize>,
}

impl Group {
    pub fn new() -> Self {
        let root = util::vbox(0);
        root.add_css_class("lemi-card");
        root.set_margin_bottom(18);
        Group { root, rows: Cell::new(0) }
    }

    fn sep(&self) {
        if self.rows.get() > 0 {
            let s = gtk::Separator::new(gtk::Orientation::Horizontal);
            s.set_margin_top(2);
            s.set_margin_bottom(2);
            self.root.append(&s);
        }
        self.rows.set(self.rows.get() + 1);
    }

    /// 「标签（i）……控件」一行。
    pub fn row(&self, label: &str, tip: &str, w: &impl IsA<gtk::Widget>) -> gtk::Box {
        self.sep();
        let r = util::hbox(8);
        r.set_margin_top(4);
        r.set_margin_bottom(4);
        // 单行（窄时省略，悬停看全文）：行内折行的文字会被压到最窄宽度
        let l = util::label(label);
        util::ellipsize(&l);
        l.set_tooltip_text(Some(label));
        r.append(&l);
        if !tip.is_empty() {
            r.append(&util::info_tip(tip));
        }
        r.append(&util::spacer());
        w.set_valign(gtk::Align::Center);
        r.append(w);
        self.root.append(&r);
        r
    }

}

/// 表格卡片：表头 + 行（行间分隔线），第一列伸展。
pub struct Table {
    pub root: gtk::Box,
    grid: gtk::Grid,
    cols: i32,
    row: Cell<i32>,
}

impl Table {
    pub fn new(headers: &[&str]) -> Self {
        let root = util::vbox(0);
        root.add_css_class("lemi-card");
        let grid = gtk::Grid::new();
        grid.set_column_spacing(16);
        grid.set_row_spacing(0);
        root.append(&grid);
        let t = Table { root, grid, cols: headers.len() as i32, row: Cell::new(0) };
        for (c, h) in headers.iter().enumerate() {
            let l = util::label(h);
            l.add_css_class("lemi-form-label");
            l.add_css_class("lemi-small");
            l.set_margin_bottom(6);
            if c == 0 {
                l.set_hexpand(true);
            }
            t.grid.attach(&l, c as i32, 0, 1, 1);
        }
        t.row.set(1);
        t
    }

    /// 加一行（单元格个数与表头相同；最后一列一般是按钮，靠右）。
    pub fn add(&self, cells: &[gtk::Widget]) {
        let r = self.row.get();
        let s = gtk::Separator::new(gtk::Orientation::Horizontal);
        self.grid.attach(&s, 0, r, self.cols, 1);
        for (c, w) in cells.iter().enumerate() {
            w.set_margin_top(6);
            w.set_margin_bottom(6);
            w.set_valign(gtk::Align::Center);
            if c == 0 {
                w.set_hexpand(true);
            }
            if c as i32 == self.cols - 1 && self.cols > 1 {
                w.set_halign(gtk::Align::End);
            }
            self.grid.attach(w, c as i32, r + 1, 1, 1);
        }
        self.row.set(r + 2);
    }
}

/// 一个单元格里的两行文字：主文字 + 次要文字。
pub fn two_lines(main: &str, sub: &str, sub_mono: bool) -> gtk::Widget {
    let col = util::vbox(1);
    let m = util::label(main);
    util::ellipsize(&m);
    col.append(&m);
    if !sub.is_empty() {
        let s = util::muted_line(sub);
        s.add_css_class("lemi-small");
        if sub_mono {
            s.add_css_class("lemi-mono");
        }
        col.append(&s);
    }
    col.upcast()
}

pub fn muted_cell(text: &str) -> gtk::Widget {
    let l = util::muted_line(text);
    l.upcast()
}

/// 多行输入框的占位文字（GtkTextView 没有占位）：叠一层不接收点击的灰字，内容为空时显示。
pub fn with_placeholder(sw: &gtk::ScrolledWindow, tv: &gtk::TextView, text: &str, mono: bool) -> gtk::Overlay {
    let ov = gtk::Overlay::new();
    ov.set_child(Some(sw));
    let ph = util::label(text);
    ph.add_css_class("lemi-placeholder");
    if mono {
        ph.add_css_class("lemi-mono");
    }
    ph.set_wrap(true);
    ph.set_max_width_chars(70);
    ph.set_halign(gtk::Align::Start);
    ph.set_valign(gtk::Align::Start);
    ph.set_margin_top(7);
    ph.set_margin_start(10);
    ph.set_margin_end(10);
    ph.set_can_target(false);
    ov.add_overlay(&ph);
    let update = {
        let ph = ph.clone();
        move |b: &gtk::TextBuffer| ph.set_visible(b.char_count() == 0)
    };
    update(&tv.buffer());
    tv.buffer().connect_changed(update);
    ov
}

/// 数字输入（整数）。
pub fn spin(v: f64, min: f64, max: f64) -> gtk::SpinButton {
    let s = gtk::SpinButton::with_range(min, max, 1.0);
    s.set_value(v);
    s.set_digits(0);
    s.set_width_chars(8);
    s.set_halign(gtk::Align::End);
    s
}

/// 只显示一次的密钥 / 链接（临时口令、邀请链接、访问令牌）：可选中、可复制。
pub async fn show_secret(parent: Option<&gtk::Window>, title: &str, hint: &str, value: &str, extra: Option<String>) {
    let d = Dialog::new(parent, title, 480);
    if !hint.is_empty() {
        let h = util::label(hint);
        h.add_css_class("lemi-muted");
        h.set_wrap(true);
        h.set_max_width_chars(54);
        d.content.append(&h);
    }
    let row = util::hbox(6);
    row.add_css_class("lemi-hintbox");
    let l = util::label(value);
    l.add_css_class("lemi-mono");
    l.set_selectable(true);
    l.set_wrap(true);
    l.set_wrap_mode(gtk::pango::WrapMode::Char);
    l.set_max_width_chars(48);
    l.set_hexpand(true);
    row.append(&l);
    d.content.append(&row);
    if let Some(e) = extra {
        let x = util::label(&e);
        x.add_css_class("lemi-warning");
        x.add_css_class("lemi-small");
        x.set_wrap(true);
        x.set_max_width_chars(54);
        d.content.append(&x);
    }
    let copy = d.add_button(&tr("common.copy"), "copy", "");
    let done = d.add_button(&tr("common.done"), "done", "primary");
    d.set_default(&done);
    let _ = copy;
    loop {
        match d.run().await.as_deref() {
            Some("copy") => {
                util::copy_text(value);
                util::toast_info(&tr("common.copied"));
            }
            _ => break,
        }
    }
    d.close();
}
