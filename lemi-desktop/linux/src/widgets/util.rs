//! 常用的小部件与布局辅助：图标按钮、说明气泡、分段按钮、表单行、提示条、应用内通知。

use std::cell::RefCell;
use std::rc::Rc;
use std::time::Duration;

use gtk::prelude::*;
use gtk::{gdk, glib, pango};

use crate::core::icons;
use crate::core::tr;

/// 只有图标的扁平按钮（工具栏用），带可访问名称与悬停提示。
pub fn icon_button(icon: &str, tooltip: &str) -> gtk::Button {
    let b = gtk::Button::new();
    b.set_child(Some(&icons::image(icon, 16)));
    b.add_css_class("flat");
    b.add_css_class("lemi-flat");
    if !tooltip.is_empty() {
        b.set_tooltip_text(Some(tooltip));
        b.update_property(&[gtk::accessible::Property::Label(tooltip)]);
    }
    b.set_valign(gtk::Align::Center);
    b
}

/// 图标 + 文字的按钮。
pub fn button(icon: Option<&str>, label: &str) -> gtk::Button {
    let b = gtk::Button::new();
    let bx = gtk::Box::new(gtk::Orientation::Horizontal, 6);
    if let Some(i) = icon {
        bx.append(&icons::image(i, 16));
    }
    let l = gtk::Label::new(Some(label));
    bx.append(&l);
    b.set_child(Some(&bx));
    b
}

/// 主要按钮（建议操作色）。
pub fn primary(label: &str) -> gtk::Button {
    let b = gtk::Button::with_label(label);
    b.add_css_class("suggested-action");
    b
}

pub fn danger_button(label: &str) -> gtk::Button {
    let b = gtk::Button::with_label(label);
    b.add_css_class("destructive-action");
    b
}

/// 「i」说明按钮：点开显示气泡，说明文字不铺在界面上（§1）。
pub fn info_tip(text: &str) -> gtk::MenuButton {
    let mb = gtk::MenuButton::new();
    mb.set_child(Some(&icons::image("info", 14)));
    mb.set_has_frame(false);
    mb.add_css_class("lemi-info-tip");
    mb.set_valign(gtk::Align::Center);
    mb.set_tooltip_text(Some(&tr("common.learnMore")));
    let pop = gtk::Popover::new();
    let l = gtk::Label::new(Some(text));
    l.set_wrap(true);
    l.set_max_width_chars(48);
    l.set_xalign(0.0);
    l.set_margin_top(6);
    l.set_margin_bottom(6);
    l.set_margin_start(8);
    l.set_margin_end(8);
    l.set_selectable(true);
    pop.set_child(Some(&l));
    mb.set_popover(Some(&pop));
    mb
}

/// 标签 + 可选的说明气泡。
pub fn label_with_tip(text: &str, tip: &str) -> gtk::Box {
    let bx = gtk::Box::new(gtk::Orientation::Horizontal, 2);
    let l = gtk::Label::new(Some(text));
    l.set_xalign(0.0);
    l.add_css_class("lemi-form-label");
    bx.append(&l);
    if !tip.is_empty() {
        bx.append(&info_tip(tip));
    }
    bx
}

pub fn label(text: &str) -> gtk::Label {
    let l = gtk::Label::new(Some(text));
    l.set_xalign(0.0);
    l
}

pub fn muted(text: &str) -> gtk::Label {
    let l = label(text);
    l.add_css_class("lemi-muted");
    l.set_wrap(true);
    l.set_wrap_mode(pango::WrapMode::WordChar);
    l
}

pub fn heading(text: &str) -> gtk::Label {
    let l = label(text);
    l.add_css_class("lemi-heading");
    l
}

pub fn badge(text: &str, kind: &str) -> gtk::Label {
    let l = gtk::Label::new(Some(text));
    l.add_css_class("lemi-badge");
    if !kind.is_empty() {
        l.add_css_class(kind);
    }
    l.set_valign(gtk::Align::Center);
    l
}

pub fn hbox(spacing: i32) -> gtk::Box {
    gtk::Box::new(gtk::Orientation::Horizontal, spacing)
}

pub fn vbox(spacing: i32) -> gtk::Box {
    gtk::Box::new(gtk::Orientation::Vertical, spacing)
}

pub fn spacer() -> gtk::Box {
    let b = gtk::Box::new(gtk::Orientation::Horizontal, 0);
    b.set_hexpand(true);
    b
}

pub fn margin<W: IsA<gtk::Widget>>(w: &W, m: i32) {
    w.set_margin_top(m);
    w.set_margin_bottom(m);
    w.set_margin_start(m);
    w.set_margin_end(m);
}

/// 单行、放不下时末尾省略（同时关掉折行）。
pub fn ellipsize(l: &gtk::Label) {
    l.set_wrap(false);
    l.set_ellipsize(pango::EllipsizeMode::End);
}

/// 单行的次要文字（工具栏、状态栏里用，不折行）。
pub fn muted_line(text: &str) -> gtk::Label {
    let l = muted(text);
    ellipsize(&l);
    l
}

pub fn clear_box(b: &gtk::Box) {
    while let Some(c) = b.first_child() {
        b.remove(&c);
    }
}

pub fn clear_box_list(l: &gtk::ListBox) {
    while let Some(c) = l.first_child() {
        l.remove(&c);
    }
}

/// 文本输入框。
pub fn entry(text: &str, placeholder: &str) -> gtk::Entry {
    let e = gtk::Entry::new();
    e.set_text(text);
    if !placeholder.is_empty() {
        e.set_placeholder_text(Some(placeholder));
    }
    e
}

pub fn password_entry(placeholder: &str) -> gtk::PasswordEntry {
    let e = gtk::PasswordEntry::new();
    e.set_show_peek_icon(true);
    if !placeholder.is_empty() {
        e.set_property("placeholder-text", placeholder);
    }
    e
}

/// 多行文本框（带边框的滚动区）。
pub fn text_area(text: &str, mono: bool, rows: i32) -> (gtk::ScrolledWindow, gtk::TextView) {
    let tv = gtk::TextView::new();
    tv.buffer().set_text(text);
    tv.set_wrap_mode(gtk::WrapMode::WordChar);
    tv.set_monospace(mono);
    tv.set_top_margin(6);
    tv.set_bottom_margin(6);
    tv.set_left_margin(8);
    tv.set_right_margin(8);
    let sw = gtk::ScrolledWindow::new();
    sw.set_child(Some(&tv));
    sw.set_min_content_height(rows * 20);
    sw.set_has_frame(true);
    sw.set_hscrollbar_policy(gtk::PolicyType::Never);
    (sw, tv)
}

pub fn text_of(tv: &gtk::TextView) -> String {
    let b = tv.buffer();
    b.text(&b.start_iter(), &b.end_iter(), false).to_string()
}

/// 下拉选择（GtkDropDown + 字符串列表），返回控件与「选项值」列表。
pub fn dropdown(options: &[(String, String)], selected: &str) -> gtk::DropDown {
    let labels: Vec<&str> = options.iter().map(|(_, l)| l.as_str()).collect();
    let dd = gtk::DropDown::from_strings(&labels);
    if let Some(i) = options.iter().position(|(v, _)| v == selected) {
        dd.set_selected(i as u32);
    }
    dd
}

pub fn dropdown_value(dd: &gtk::DropDown, options: &[(String, String)]) -> String {
    options.get(dd.selected() as usize).map(|(v, _)| v.clone()).unwrap_or_default()
}

/// 分段按钮（一组互斥的切换按钮）。
pub struct Segmented {
    pub widget: gtk::Box,
    buttons: Vec<(String, gtk::ToggleButton)>,
    on_change: Rc<RefCell<Option<Box<dyn Fn(&str)>>>>,
}

impl Segmented {
    pub fn new(options: &[(&str, &str)], selected: &str) -> Rc<Self> {
        let bx = gtk::Box::new(gtk::Orientation::Horizontal, 0);
        bx.add_css_class("linked");
        bx.add_css_class("lemi-segmented");
        bx.set_halign(gtk::Align::Start);
        let mut buttons = Vec::new();
        let mut first: Option<gtk::ToggleButton> = None;
        for (v, l) in options {
            let b = gtk::ToggleButton::with_label(l);
            b.add_css_class("flat");
            if let Some(f) = &first {
                b.set_group(Some(f));
            } else {
                first = Some(b.clone());
            }
            b.set_active(*v == selected);
            bx.append(&b);
            buttons.push((v.to_string(), b));
        }
        let me = Rc::new(Segmented { widget: bx, buttons, on_change: Rc::new(RefCell::new(None)) });
        for (v, b) in &me.buttons {
            let v = v.clone();
            let cb = me.on_change.clone();
            b.connect_toggled(move |b| {
                if b.is_active() {
                    if let Some(f) = cb.borrow().as_ref() {
                        f(&v);
                    }
                }
            });
        }
        me
    }

    pub fn connect_changed(&self, f: impl Fn(&str) + 'static) {
        *self.on_change.borrow_mut() = Some(Box::new(f));
    }

    pub fn value(&self) -> String {
        self.buttons.iter().find(|(_, b)| b.is_active()).map(|(v, _)| v.clone()).unwrap_or_default()
    }

}

/// 两列表单网格：左边标签，右边控件。
pub struct FormGrid {
    pub grid: gtk::Grid,
    row: std::cell::Cell<i32>,
}

impl FormGrid {
    pub fn new() -> Self {
        let g = gtk::Grid::new();
        g.set_row_spacing(10);
        g.set_column_spacing(12);
        FormGrid { grid: g, row: std::cell::Cell::new(0) }
    }

    pub fn add(&self, label: &str, tip: &str, w: &impl IsA<gtk::Widget>) {
        let r = self.row.get();
        let l = label_with_tip(label, tip);
        l.set_valign(gtk::Align::Center);
        l.set_halign(gtk::Align::End);
        self.grid.attach(&l, 0, r, 1, 1);
        w.set_hexpand(true);
        self.grid.attach(w, 1, r, 1, 1);
        self.row.set(r + 1);
    }

}

impl Default for FormGrid {
    fn default() -> Self {
        Self::new()
    }
}

/// 一条提示（错误 / 成功 / 普通）。
pub fn message_box(kind: &str, text: &str) -> gtk::Label {
    let l = gtk::Label::new(Some(text));
    l.set_wrap(true);
    l.set_xalign(0.0);
    l.set_selectable(true);
    l.add_css_class(match kind {
        "error" => "lemi-errorbox",
        "ok" => "lemi-okbox",
        _ => "lemi-hintbox",
    });
    l
}

/// 空状态：居中的图标 + 标题 + 说明。
pub fn empty_state(icon: &str, title: &str, desc: &str) -> gtk::Box {
    let bx = vbox(8);
    bx.set_valign(gtk::Align::Center);
    bx.set_halign(gtk::Align::Center);
    bx.set_vexpand(true);
    bx.set_hexpand(true);
    let img = icons::image(icon, 32);
    img.add_css_class("lemi-muted");
    bx.append(&img);
    if !title.is_empty() {
        let t = gtk::Label::new(Some(title));
        t.add_css_class("lemi-heading");
        bx.append(&t);
    }
    if !desc.is_empty() {
        let d = gtk::Label::new(Some(desc));
        d.add_css_class("lemi-muted");
        d.set_wrap(true);
        d.set_max_width_chars(46);
        d.set_justify(gtk::Justification::Center);
        bx.append(&d);
    }
    bx
}

/// 转圈的加载指示。
pub fn spinner() -> gtk::Spinner {
    let s = gtk::Spinner::new();
    s.start();
    s
}

// ---------- 应用内通知 ----------

thread_local! {
    static TOASTS: RefCell<Option<glib::WeakRef<gtk::Box>>> = const { RefCell::new(None) };
    /// 最近的错误通知（自测把它记进报告；只留最后 50 条）。
    static ERROR_LOG: RefCell<Vec<String>> = const { RefCell::new(Vec::new()) };
}

/// 取出并清空最近的错误通知。
pub fn take_error_log() -> Vec<String> {
    ERROR_LOG.with(|l| std::mem::take(&mut *l.borrow_mut()))
}

/// 主窗口把通知区（覆盖在内容上方、底部居中的竖排盒子）登记进来。
pub fn set_toast_area(b: &gtk::Box) {
    TOASTS.with(|t| *t.borrow_mut() = Some(b.downgrade()));
}

fn toast(kind: &str, text: &str) {
    let Some(area) = TOASTS.with(|t| t.borrow().as_ref().and_then(|w| w.upgrade())) else {
        eprintln!("lemi: {text}");
        return;
    };
    let l = gtk::Label::new(Some(text));
    l.set_wrap(true);
    l.set_max_width_chars(70);
    l.add_css_class("lemi-toast");
    if kind == "error" {
        l.add_css_class("error");
    }
    area.append(&l);
    // 最多同时显示 4 条
    let mut n = 0;
    let mut c = area.first_child();
    while let Some(w) = c {
        n += 1;
        c = w.next_sibling();
    }
    if n > 4 {
        if let Some(f) = area.first_child() {
            area.remove(&f);
        }
    }
    let secs = if kind == "error" { 6 } else { 3 };
    let weak = l.downgrade();
    let area_w = area.downgrade();
    glib::timeout_add_local_once(Duration::from_secs(secs), move || {
        if let (Some(l), Some(a)) = (weak.upgrade(), area_w.upgrade()) {
            if l.parent().as_ref() == Some(a.upcast_ref()) {
                a.remove(&l);
            }
        }
    });
}

pub fn toast_info(text: &str) {
    toast("info", text);
}

pub fn toast_ok(text: &str) {
    toast("ok", text);
}

pub fn toast_error(text: &str) {
    // 核心崩溃后顶部已经有「核心已退出」提示条：进行中的请求一齐失败时不再逐条弹「本机内核还没有准备好」
    if crate::core::rpc::rpc().is_down() && text == tr("errors.core_not_ready") {
        return;
    }
    ERROR_LOG.with(|l| {
        let mut l = l.borrow_mut();
        if l.len() >= 50 {
            l.remove(0);
        }
        l.push(text.to_string());
    });
    toast("error", text);
}

/// 一条带进度条的通知（下载、上传期间一直显示，`close()` 收起）；给了 `on_cancel` 时带「取消」按钮。
pub struct ProgressToast {
    root: gtk::Box,
    bar: gtk::ProgressBar,
}

impl ProgressToast {
    /// 进度（0–1）；总量未知时用 `pulse`。
    pub fn set_fraction(&self, f: f64) {
        self.bar.set_fraction(f.clamp(0.0, 1.0));
    }

    pub fn pulse(&self) {
        self.bar.pulse();
    }

    pub fn close(&self) {
        if let Some(p) = self.root.parent().and_downcast::<gtk::Box>() {
            p.remove(&self.root);
        }
    }
}

pub fn progress_toast(text: &str, on_cancel: Option<Box<dyn Fn()>>) -> Rc<ProgressToast> {
    let root = vbox(6);
    root.add_css_class("lemi-toast");
    root.add_css_class("progress");
    let row = hbox(8);
    let l = gtk::Label::new(Some(text));
    l.set_xalign(0.0);
    l.set_hexpand(true);
    l.set_ellipsize(gtk::pango::EllipsizeMode::Middle);
    l.set_max_width_chars(48);
    row.append(&l);
    if let Some(f) = on_cancel {
        let b = gtk::Button::with_label(&tr("client.file.cancel"));
        b.add_css_class("flat");
        b.connect_clicked(move |b| {
            b.set_sensitive(false);
            f();
        });
        row.append(&b);
    }
    root.append(&row);
    let bar = gtk::ProgressBar::new();
    bar.set_size_request(320, -1);
    root.append(&bar);
    match TOASTS.with(|t| t.borrow().as_ref().and_then(|w| w.upgrade())) {
        Some(area) => area.append(&root),
        None => eprintln!("lemi: {text}"),
    }
    Rc::new(ProgressToast { root, bar })
}

/// 复制到剪贴板。
pub fn copy_text(text: &str) {
    if let Some(d) = gdk::Display::default() {
        d.clipboard().set_text(text);
    }
}

/// 用系统浏览器打开链接（只允许 http/https/mailto）。
pub fn open_uri(parent: Option<&gtk::Window>, uri: &str) {
    let lower = uri.to_ascii_lowercase();
    if !(lower.starts_with("http://") || lower.starts_with("https://") || lower.starts_with("mailto:")) {
        return;
    }
    #[allow(deprecated)]
    gtk::show_uri(parent, uri, gdk::CURRENT_TIME);
}

/// 毫秒时间戳 → 本地时间文本（年-月-日 时:分）。
pub fn format_time(ms: i64) -> String {
    if ms <= 0 {
        return String::new();
    }
    let dt = glib::DateTime::from_unix_local(ms / 1000);
    match dt {
        Ok(d) => d.format("%Y-%m-%d %H:%M").map(|s| s.to_string()).unwrap_or_default(),
        Err(_) => String::new(),
    }
}

pub fn format_bytes(n: f64) -> String {
    if !n.is_finite() || n < 0.0 {
        return String::new();
    }
    let u = ["B", "KB", "MB", "GB", "TB"];
    let mut v = n;
    let mut i = 0;
    while v >= 1024.0 && i < u.len() - 1 {
        v /= 1024.0;
        i += 1;
    }
    if i == 0 {
        format!("{} {}", v as i64, u[i])
    } else if v < 10.0 {
        format!("{v:.1} {}", u[i])
    } else {
        format!("{v:.0} {}", u[i])
    }
}

/// 顶层窗口（对话框的父窗口）。
pub fn root_window(w: &impl IsA<gtk::Widget>) -> Option<gtk::Window> {
    w.root().and_then(|r| r.downcast::<gtk::Window>().ok())
}
