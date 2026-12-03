//! 健康检查、通知渠道、定时任务三个页面共用的小部件：状态圆点、颜色样块、相对时间、卡片与指标块、
//! 柔和的失败说明（运行记录、发送记录里预期之内的失败，不用页面错误框），以及当前用户在空间里的角色。
//! 状态浅底色取核心颜色表的 success_soft / danger_soft / warning_soft（§8.3），由 `ensure_css` 装一份样式。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gdk, glib};

use crate::app::theme;
use crate::core::ctx::ctx;
use crate::core::{icons, palette, tr};
use crate::trf;
use crate::widgets::util;

thread_local! {
    static CSS: RefCell<Option<gtk::CssProvider>> = const { RefCell::new(None) };
}

/// 状态浅底色：颜色表有这个键就用它，旧核心没有时按状态色加透明度兜底。
fn soft(key: &str, base: &str, alpha: f32) -> String {
    match palette::try_color(key) {
        Some(c) => palette::to_css(&c),
        None => palette::to_css(&palette::with_alpha(&palette::color(base), alpha)),
    }
}

fn reload_css() {
    let Some(p) = CSS.with(|c| c.borrow().clone()) else { return };
    let css = format!(
        ".lemi-b-note {{ border-radius: 6px; padding: 8px 10px; }}\n\
         .lemi-b-note.success {{ background: {}; color: {}; }}\n\
         .lemi-b-note.danger {{ background: {}; color: {}; }}\n\
         .lemi-b-note.warning {{ background: {}; color: {}; }}\n",
        soft("success_soft", "success", 0.12),
        palette::css("success"),
        soft("danger_soft", "danger", 0.10),
        palette::css("danger"),
        soft("warning_soft", "warning", 0.13),
        palette::css("warning"),
    );
    p.load_from_data(&css);
}

/// 装一次本模块的样式（状态浅底色的提示块 `.lemi-b-note.success/.danger/.warning`），深浅色或颜色表变化时重新生成。
pub fn ensure_css() {
    if CSS.with(|c| c.borrow().is_some()) {
        return;
    }
    let Some(display) = gdk::Display::default() else { return };
    let p = gtk::CssProvider::new();
    gtk::style_context_add_provider_for_display(&display, &p, gtk::STYLE_PROVIDER_PRIORITY_APPLICATION);
    CSS.with(|c| *c.borrow_mut() = Some(p));
    reload_css();
    theme::on_change(|| {
        reload_css();
        true
    });
}

/// 状态对应的颜色：成功 / 在线为健康绿，失败 / 下线为红，部分失败为黄，已停止为警告色，运行中为强调色，
/// 没有检查为极淡的底色，其余（未知、已关闭、等待中）为次要文字色。
pub fn status_color(status: &str) -> gdk::RGBA {
    match status {
        "up" | "done" | "ok" | "success" => palette::color("health.up"),
        "down" | "error" | "failed" => palette::color("health.down"),
        "partial" => palette::color("health.partial"),
        "stopped" | "warning" => palette::color("warning"),
        "running" | "sending" => palette::color("accent"),
        "none" => palette::color("health.none"),
        _ => palette::try_color("text_tertiary").unwrap_or_else(|| palette::color("text_secondary")),
    }
}

/// 设置 cairo 的颜色。
pub fn set_color(cr: &gtk::cairo::Context, c: &gdk::RGBA) {
    cr.set_source_rgba(c.red() as f64, c.green() as f64, c.blue() as f64, c.alpha() as f64);
}

/// 圆角矩形路径。
pub fn rounded_rect(cr: &gtk::cairo::Context, x: f64, y: f64, w: f64, h: f64, r: f64) {
    let r = r.min(w / 2.0).min(h / 2.0).max(0.0);
    let pi = std::f64::consts::PI;
    cr.new_sub_path();
    cr.arc(x + w - r, y + r, r, -pi / 2.0, 0.0);
    cr.arc(x + w - r, y + h - r, r, 0.0, pi / 2.0);
    cr.arc(x + r, y + h - r, r, pi / 2.0, pi);
    cr.arc(x + r, y + r, r, pi, 1.5 * pi);
    cr.close_path();
}

/// 深浅色或颜色表变化时重画（控件销毁后自动取消订阅）。
pub fn redraw_on_theme(w: &impl IsA<gtk::Widget>) {
    let weak = w.as_ref().downgrade();
    theme::on_change(move || match weak.upgrade() {
        Some(w) => {
            w.queue_draw();
            true
        }
        None => false,
    });
}

/// 状态圆点（原生绘制）。
#[derive(Clone)]
pub struct Dot {
    pub area: gtk::DrawingArea,
    status: Rc<RefCell<String>>,
}

impl Dot {
    pub fn new(status: &str, size: i32) -> Dot {
        let area = gtk::DrawingArea::new();
        area.set_content_width(size);
        area.set_content_height(size);
        area.set_valign(gtk::Align::Center);
        area.set_halign(gtk::Align::Center);
        let st = Rc::new(RefCell::new(status.to_string()));
        let s2 = st.clone();
        area.set_draw_func(move |_, cr, w, h| {
            let c = status_color(&s2.borrow());
            set_color(cr, &c);
            let r = (w.min(h) as f64) / 2.0;
            cr.arc(w as f64 / 2.0, h as f64 / 2.0, r, 0.0, std::f64::consts::TAU);
            let _ = cr.fill();
        });
        redraw_on_theme(&area);
        Dot { area, status: st }
    }

    pub fn set(&self, status: &str) {
        if *self.status.borrow() != status {
            *self.status.borrow_mut() = status.to_string();
            self.area.queue_draw();
        }
    }
}

/// 颜色样块（图例用），颜色取核心颜色表的键（例如 health.up）。
pub fn swatch(key: &str, size: i32) -> gtk::DrawingArea {
    let area = gtk::DrawingArea::new();
    area.set_content_width(size);
    area.set_content_height(size);
    area.set_valign(gtk::Align::Center);
    let key = key.to_string();
    area.set_draw_func(move |_, cr, w, h| {
        set_color(cr, &palette::color(&key));
        rounded_rect(cr, 0.0, 0.0, w as f64, h as f64, 2.0);
        let _ = cr.fill();
    });
    redraw_on_theme(&area);
    area
}

/// 当前时间（Unix 毫秒）。
pub fn now_ms() -> i64 {
    glib::real_time() / 1000
}

/// 相对时间：刚刚、3 分钟前、5 小时前、2 天前；一周以上显示日期。
pub fn relative(ms: i64) -> String {
    if ms <= 0 {
        return String::new();
    }
    let m = (now_ms() - ms).max(0) / 60_000;
    if m < 1 {
        return tr("linux.health.time.now");
    }
    if m < 60 {
        return trf!("linux.health.time.minutes", n = m);
    }
    let h = m / 60;
    if h < 24 {
        return trf!("linux.health.time.hours", n = h);
    }
    let d = h / 24;
    if d < 7 {
        return trf!("linux.health.time.days", n = d);
    }
    date(ms)
}

/// 本地时间：`fmt` 为 strftime 格式。
pub fn local_fmt(ms: i64, fmt: &str) -> String {
    if ms <= 0 {
        return String::new();
    }
    glib::DateTime::from_unix_local(ms.div_euclid(1000)).ok().and_then(|d| d.format(fmt).ok()).map(|s| s.to_string()).unwrap_or_default()
}

/// 年-月-日。
pub fn date(ms: i64) -> String {
    local_fmt(ms, "%Y-%m-%d")
}

/// 年-月-日 时:分（:秒）。
pub fn datetime(ms: i64, seconds: bool) -> String {
    local_fmt(ms, if seconds { "%Y-%m-%d %H:%M:%S" } else { "%Y-%m-%d %H:%M" })
}

/// 运行时长：12s、3m 5s（与网页版一致）。
pub fn duration(start: i64, end: i64) -> String {
    if end <= 0 || start <= 0 {
        return String::new();
    }
    let s = ((end - start) / 1000).max(0);
    if s < 60 {
        format!("{s}s")
    } else {
        format!("{}m {}s", s / 60, s % 60)
    }
}

/// 百分比（向下取两位小数）；没有值为「—」。
pub fn pct(v: Option<f64>) -> String {
    match v {
        Some(x) => format!("{:.2}%", (x * 10000.0).floor() / 100.0),
        None => "—".into(),
    }
}

/// 毫秒值；没有值为「—」。
pub fn ms_text(v: Option<i64>) -> String {
    match v {
        Some(x) => format!("{x} ms"),
        None => "—".into(),
    }
}

/// 带边框的卡片容器。
pub fn card(spacing: i32) -> gtk::Box {
    let b = util::vbox(spacing);
    b.add_css_class("lemi-card");
    b
}

/// 卡片标题行：标题 + 可选的说明气泡；调用方再往后追加占位与控件。
pub fn card_head(title: &str, tip: &str) -> gtk::Box {
    let row = util::hbox(6);
    let l = util::heading(title);
    row.append(&l);
    if !tip.is_empty() {
        row.append(&util::info_tip(tip));
    }
    row.append(&util::spacer());
    row.set_margin_bottom(2);
    row
}

/// 指标块：上面一行小字说明，下面是数值。
pub fn stat_tile(label: &str) -> (gtk::Box, gtk::Label) {
    let b = util::vbox(2);
    b.add_css_class("lemi-card");
    b.set_hexpand(true);
    let k = util::muted_line(label);
    k.add_css_class("lemi-small");
    let v = util::label("—");
    v.add_css_class("lemi-title");
    util::ellipsize(&v);
    b.append(&k);
    b.append(&v);
    (b, v)
}

/// 柔和的失败说明：危险色文字 + 极淡的底色。用于运行记录、发送记录里已经发生过的失败，
/// 不是页面本身出错（页面出错才用 `util::message_box("error")`）。
pub fn failure_note(text: &str) -> gtk::Box {
    ensure_css();
    let b = util::hbox(6);
    b.add_css_class("lemi-b-note");
    b.add_css_class("danger");
    let ic = icons::image("warning", 14);
    ic.set_valign(gtk::Align::Start);
    ic.set_margin_top(2);
    b.append(&ic);
    let l = gtk::Label::new(Some(text));
    l.set_wrap(true);
    l.set_wrap_mode(gtk::pango::WrapMode::WordChar);
    l.set_xalign(0.0);
    l.set_selectable(true);
    l.set_hexpand(true);
    l.set_max_width_chars(90);
    b.append(&l);
    b
}

/// 操作结果的一行提示（成功 / 失败），放在对话框里，不弹页面错误框。
pub fn result_line() -> (gtk::Box, gtk::Image, gtk::Label) {
    ensure_css();
    let b = util::hbox(6);
    b.add_css_class("lemi-b-note");
    let ic = icons::image("success", 14);
    ic.set_valign(gtk::Align::Start);
    ic.set_margin_top(2);
    let l = gtk::Label::new(None);
    l.set_wrap(true);
    l.set_wrap_mode(gtk::pango::WrapMode::WordChar);
    l.set_xalign(0.0);
    l.set_selectable(true);
    l.set_hexpand(true);
    l.set_max_width_chars(70);
    b.append(&ic);
    b.append(&l);
    b.set_visible(false);
    (b, ic, l)
}

/// 显示一条结果（`ok` 决定颜色与图标）。
pub fn show_result(b: &gtk::Box, ic: &gtk::Image, l: &gtk::Label, ok: bool, text: &str) {
    b.remove_css_class(if ok { "danger" } else { "success" });
    b.add_css_class(if ok { "success" } else { "danger" });
    icons::set_image(ic, if ok { "success" } else { "error" });
    l.set_text(text);
    b.set_visible(!text.is_empty());
}

/// 当前用户在这个工作空间里的角色等级（viewer 1 … owner 4，取不到为 0）。
pub fn ws_rank(server: &str, ws: &str) -> i32 {
    ctx().server(server).and_then(|s| s.workspaces().into_iter().find(|w| w.id == ws)).map(|w| w.rank()).unwrap_or(0)
}

/// 工作空间名称。
pub fn ws_name(server: &str, ws: &str) -> String {
    ctx().server(server).and_then(|s| s.workspaces().into_iter().find(|w| w.id == ws)).map(|w| w.name).unwrap_or_default()
}

/// 把对象挂在控件上，与控件同生命周期（页面状态由控件持有）。
pub fn keep<T: 'static>(w: &impl IsA<gtk::Widget>, key: &str, v: Rc<T>) {
    unsafe {
        w.as_ref().set_data(key, v);
    }
}

/// 列表里一行的外壳：给 ListBoxRow 加上统一的内边距（宽松的列表本身带内边距，这里只留一点）。
pub fn list_row(child: &impl IsA<gtk::Widget>) -> gtk::ListBoxRow {
    let row = gtk::ListBoxRow::new();
    let c = child.as_ref();
    c.set_margin_top(5);
    c.set_margin_bottom(5);
    c.set_margin_start(10);
    c.set_margin_end(10);
    row.set_child(Some(c));
    row
}

/// 带边框的列表：`rich` 为真时是设置页那种宽松的行（rich-list），否则是紧凑的记录列表。
pub fn framed_list(rich: bool) -> (gtk::Frame, gtk::ListBox) {
    let list = gtk::ListBox::new();
    list.set_selection_mode(gtk::SelectionMode::None);
    list.set_show_separators(true);
    if rich {
        list.add_css_class("rich-list");
    }
    let frame = gtk::Frame::new(None);
    frame.set_child(Some(&list));
    (frame, list)
}

/// 列表为空时的占位卡片（文字居中，不撑高所在的页面）。
pub fn empty_card(text: &str) -> gtk::Box {
    let card = card(0);
    let l = util::muted(text);
    l.set_xalign(0.5);
    l.set_justify(gtk::Justification::Center);
    l.set_margin_top(12);
    l.set_margin_bottom(12);
    card.append(&l);
    card
}

/// 两位数的数字输入（时、分），显示前导零。
pub fn two_digit_spin(min: f64, max: f64, value: f64) -> gtk::SpinButton {
    let s = gtk::SpinButton::with_range(min, max, 1.0);
    s.set_value(value);
    s.set_numeric(true);
    s.set_wrap(true);
    s.set_width_chars(2);
    s.connect_output(|s| {
        s.set_text(&format!("{:02}", s.value() as i64));
        glib::Propagation::Stop
    });
    s
}

/// 「同一种对话框同时只开一个」的标记：连点两下按钮（对话框还在读数据、没显示出来）时不会开出两个。
pub struct OpenGuard(&'static std::thread::LocalKey<Cell<bool>>);

impl Drop for OpenGuard {
    fn drop(&mut self) {
        self.0.with(|c| c.set(false));
    }
}

/// 已经开着时返回 None；返回的标记在对话框结束（被丢弃）时自动清除。
pub fn open_once(flag: &'static std::thread::LocalKey<Cell<bool>>) -> Option<OpenGuard> {
    if flag.with(|c| c.replace(true)) {
        None
    } else {
        Some(OpenGuard(flag))
    }
}
