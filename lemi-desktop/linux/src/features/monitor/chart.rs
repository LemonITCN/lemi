//! 监控曲线：自绘的时间折线图（与网页版 MetricChart 同一套样式）。最多两条曲线（第 1、2 个颜色槽），
//! 单条曲线下面铺 10% 的面积底色；空点让曲线断开；纵轴 3 段、横轴为本地时钟；悬停显示竖线、圆点与提示框。
//! 颜色全部取核心颜色表，主题切换时重画。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{cairo, gdk, pango};

use super::format;
use crate::app::theme;
use crate::core::palette;

/// 一条曲线：名称、颜色槽（1 或 2）、各点 (毫秒时间, 值)。
#[derive(Clone, Debug, Default)]
pub struct Series {
    pub name: String,
    pub slot: u8,
    pub data: Vec<(i64, Option<f64>)>,
}

pub type Fmt = Rc<dyn Fn(f64) -> String>;

struct State {
    series: Vec<Series>,
    fmt: Fmt,
    axis_fmt: Option<Fmt>,
    min: Option<f64>,
    max: Option<f64>,
    /// 数据全为 0（或一条水平线）时纵轴至少到多高（字节类指标给 1024）
    min_top: f64,
    /// 字节类：刻度步长按 1024 的倍数取整（1 KB、2 KB、5 KB……）
    binary: bool,
    hover: Option<(f64, f64)>,
}

pub struct MetricChart {
    pub area: gtk::DrawingArea,
    state: Rc<RefCell<State>>,
}

/// 颜色槽对应的颜色（1：蓝，2：橙），取自颜色表。
pub fn slot_color(slot: u8) -> gdk::RGBA {
    if slot == 2 {
        palette::color("warning")
    } else {
        palette::color("info")
    }
}

fn set(cr: &cairo::Context, c: &gdk::RGBA) {
    cr.set_source_rgba(c.red() as f64, c.green() as f64, c.blue() as f64, c.alpha() as f64);
}

impl MetricChart {
    pub fn new(height: i32) -> Rc<Self> {
        let area = gtk::DrawingArea::new();
        area.set_content_height(height);
        area.set_hexpand(true);
        let state = Rc::new(RefCell::new(State { series: Vec::new(), fmt: Rc::new(|v| format::format_compact(v, 1)), axis_fmt: None, min: None, max: None, min_top: 1.0, binary: false, hover: None }));
        {
            let st = state.clone();
            area.set_draw_func(move |a, cr, w, h| draw(a, cr, w as f64, h as f64, &st.borrow()));
        }
        let motion = gtk::EventControllerMotion::new();
        {
            let st = state.clone();
            let a = area.downgrade();
            motion.connect_motion(move |_, x, y| {
                st.borrow_mut().hover = Some((x, y));
                if let Some(a) = a.upgrade() {
                    a.queue_draw();
                }
            });
            let st = state.clone();
            let a = area.downgrade();
            motion.connect_leave(move |_| {
                st.borrow_mut().hover = None;
                if let Some(a) = a.upgrade() {
                    a.queue_draw();
                }
            });
        }
        area.add_controller(motion);
        let weak = area.downgrade();
        theme::on_change(move || {
            let Some(a) = weak.upgrade() else { return false };
            a.queue_draw();
            true
        });
        Rc::new(MetricChart { area, state })
    }

    /// 换数据与格式（值格式用于提示框，坐标轴格式缺省同值格式）。
    pub fn set(&self, series: Vec<Series>, fmt: Fmt, axis_fmt: Option<Fmt>, min: Option<f64>, max: Option<f64>) {
        {
            let mut s = self.state.borrow_mut();
            s.series = series;
            s.fmt = fmt;
            s.axis_fmt = axis_fmt;
            s.min = min;
            s.max = max;
        }
        self.area.queue_draw();
    }

    /// 字节类指标：纵轴刻度按 1024 取整，数据全为 0 时纵轴到 1 KB。
    pub fn set_bytes(&self) {
        let mut s = self.state.borrow_mut();
        s.binary = true;
        s.min_top = 1024.0;
    }
}

/// 「好看」的步长：1、2、2.5、5 × 10^n。
fn nice_step(raw: f64) -> f64 {
    if !(raw.is_finite() && raw > 0.0) {
        return 1.0;
    }
    let e = raw.log10().floor();
    let base = 10f64.powf(e);
    let f = raw / base;
    let n = if f <= 1.0 {
        1.0
    } else if f <= 2.0 {
        2.0
    } else if f <= 2.5 {
        2.5
    } else if f <= 5.0 {
        5.0
    } else {
        10.0
    };
    n * base
}

/// 纵轴范围与刻度：没给下限时包含 0（同 ECharts 数值轴默认），没给上限时向上取整到刻度。
fn y_ticks(lo_data: f64, hi_data: f64, min: Option<f64>, max: Option<f64>, binary: bool) -> (f64, f64, Vec<f64>) {
    let mut lo = min.unwrap_or_else(|| lo_data.min(0.0));
    let mut hi = max.unwrap_or(hi_data);
    if !(hi > lo) {
        hi = lo + if lo.abs() > 0.0 { lo.abs() } else { 1.0 };
    }
    let raw = (hi - lo) / 3.0;
    let step = if binary && raw >= 1024.0 {
        let scale = 1024f64.powf((raw.log(1024.0)).floor());
        nice_step(raw / scale) * scale
    } else if binary && raw >= 1.0 {
        // 1 KB 以下取 2 的幂（256 B、512 B），刻度换算成 KB 时也整齐
        2f64.powf(raw.log2().ceil())
    } else {
        nice_step(raw)
    };
    if min.is_none() {
        lo = (lo / step).floor() * step;
    }
    if max.is_none() {
        hi = (hi / step).ceil() * step;
        if hi <= lo {
            hi = lo + step;
        }
    }
    let mut ticks = Vec::new();
    let mut v = (lo / step).ceil() * step;
    while v <= hi + step * 1e-6 && ticks.len() < 12 {
        ticks.push(if v.abs() < step * 1e-9 { 0.0 } else { v });
        v += step;
    }
    (lo, hi, ticks)
}

/// 横轴的时间刻度（毫秒）：取 5 秒到 1 小时之间的整步长，最多 4 个；返回刻度与步长。
fn x_ticks(t0: i64, t1: i64) -> (Vec<i64>, i64) {
    let span = (t1 - t0).max(1);
    let steps: [i64; 11] = [5_000, 10_000, 15_000, 30_000, 60_000, 120_000, 300_000, 600_000, 900_000, 1_800_000, 3_600_000];
    let step = steps.iter().copied().find(|s| span / s <= 3).unwrap_or(3_600_000);
    // 按本地时间对齐整分（时区偏移不是整步长时也能落在整点上）
    let off = gtk::glib::DateTime::now_local().map(|d| d.utc_offset().as_seconds() * 1000).unwrap_or(0);
    let mut t = ((t0 + off) / step + 1) * step - off;
    let mut out = Vec::new();
    while t <= t1 && out.len() < 6 {
        out.push(t);
        t += step;
    }
    (out, step)
}

fn layout(a: &gtk::DrawingArea, text: &str, scale: f64, bold: bool) -> pango::Layout {
    let l = a.create_pango_layout(Some(text));
    let attrs = pango::AttrList::new();
    attrs.insert(pango::AttrFloat::new_scale(scale));
    if bold {
        attrs.insert(pango::AttrInt::new_weight(pango::Weight::Semibold));
    }
    l.set_attributes(Some(&attrs));
    l
}

fn draw(a: &gtk::DrawingArea, cr: &cairo::Context, w: f64, h: f64, st: &State) {
    let label_c = palette::color("text_secondary");
    let grid_c = palette::color("border");
    let axis_c = palette::try_color("border_strong").unwrap_or_else(|| palette::color("border"));
    let axis_fmt = st.axis_fmt.clone().unwrap_or_else(|| st.fmt.clone());
    // 数据范围
    let mut lo_d = f64::INFINITY;
    let mut hi_d = f64::NEG_INFINITY;
    let mut t0 = i64::MAX;
    let mut t1 = i64::MIN;
    for s in &st.series {
        for (t, v) in &s.data {
            t0 = t0.min(*t);
            t1 = t1.max(*t);
            if let Some(v) = v {
                lo_d = lo_d.min(*v);
                hi_d = hi_d.max(*v);
            }
        }
    }
    if t0 == i64::MAX {
        return;
    }
    if !lo_d.is_finite() {
        lo_d = 0.0;
        hi_d = 0.0;
    }
    if st.max.is_none() && hi_d <= lo_d.min(0.0) + 1e-12 {
        hi_d = lo_d.max(0.0) + st.min_top;
    }
    if t1 <= t0 {
        t1 = t0 + 1000;
    }
    let (lo, hi, ticks) = y_ticks(lo_d, hi_d, st.min, st.max, st.binary);
    // 纵轴文字宽度决定左边距
    // 相邻刻度格式化后文字相同（例如 0.5 B/s 与 1 B/s 都显示成 1 B/s）时只留一个
    let mut ylabels: Vec<(f64, pango::Layout)> = Vec::new();
    let mut last_text = String::new();
    for v in &ticks {
        let t = axis_fmt(*v);
        if t == last_text {
            continue;
        }
        last_text = t.clone();
        ylabels.push((*v, layout(a, &t, 0.78, false)));
    }
    let lw = ylabels.iter().map(|(_, l)| l.pixel_size().0).max().unwrap_or(0) as f64;
    let lh = ylabels.first().map(|(_, l)| l.pixel_size().1 as f64).unwrap_or(12.0);
    let left = lw + 8.0;
    let right = 10.0;
    let top = 8.0;
    let bottom = lh + 6.0;
    let pw = (w - left - right).max(10.0);
    let ph = (h - top - bottom).max(10.0);
    let xf = |t: i64| left + (t - t0) as f64 / (t1 - t0) as f64 * pw;
    let yf = |v: f64| top + ph - (v - lo) / (hi - lo) * ph;
    // 网格线与纵轴文字
    cr.set_line_width(1.0);
    for (v, l) in &ylabels {
        let y = yf(*v).round() + 0.5;
        set(cr, &grid_c);
        cr.move_to(left, y);
        cr.line_to(left + pw, y);
        let _ = cr.stroke();
        let (lw1, lh1) = l.pixel_size();
        set(cr, &label_c);
        cr.move_to(left - 6.0 - lw1 as f64, y - lh1 as f64 / 2.0);
        pangocairo::functions::show_layout(cr, l);
    }
    // 横轴线与时间文字
    let base_y = (top + ph).round() + 0.5;
    set(cr, &axis_c);
    cr.move_to(left, base_y);
    cr.line_to(left + pw, base_y);
    let _ = cr.stroke();
    let mut last_right = f64::NEG_INFINITY;
    let (xt, step) = x_ticks(t0, t1);
    for t in xt {
        let l = layout(a, &format::format_clock(t, step < 60_000), 0.78, false);
        let (tw, _) = l.pixel_size();
        let x = (xf(t) - tw as f64 / 2.0).clamp(left - 4.0, w - tw as f64);
        if x < last_right + 8.0 {
            continue;
        }
        last_right = x + tw as f64;
        set(cr, &label_c);
        cr.move_to(x, base_y + 3.0);
        pangocairo::functions::show_layout(cr, &l);
    }
    // 曲线
    let single = st.series.len() == 1;
    cr.save().ok();
    cr.rectangle(left, top - 2.0, pw, ph + 4.0);
    cr.clip();
    for s in &st.series {
        let c = slot_color(s.slot);
        // 按空点切成若干段
        let mut segs: Vec<Vec<(f64, f64)>> = Vec::new();
        let mut cur: Vec<(f64, f64)> = Vec::new();
        for (t, v) in &s.data {
            match v {
                Some(v) => cur.push((xf(*t), yf(*v))),
                None => {
                    if !cur.is_empty() {
                        segs.push(std::mem::take(&mut cur));
                    }
                }
            }
        }
        if !cur.is_empty() {
            segs.push(cur);
        }
        for seg in &segs {
            if seg.len() == 1 {
                let (x, y) = seg[0];
                set(cr, &c);
                cr.arc(x, y, 2.0, 0.0, std::f64::consts::TAU);
                let _ = cr.fill();
                continue;
            }
            if single {
                let y0 = yf(lo.max(0.0).min(hi));
                cr.move_to(seg[0].0, y0);
                for (x, y) in seg {
                    cr.line_to(*x, *y);
                }
                cr.line_to(seg[seg.len() - 1].0, y0);
                cr.close_path();
                set(cr, &palette::with_alpha(&c, 0.1));
                let _ = cr.fill();
            }
            cr.move_to(seg[0].0, seg[0].1);
            for (x, y) in seg.iter().skip(1) {
                cr.line_to(*x, *y);
            }
            set(cr, &c);
            cr.set_line_width(2.0);
            cr.set_line_cap(cairo::LineCap::Round);
            cr.set_line_join(cairo::LineJoin::Round);
            let _ = cr.stroke();
        }
    }
    cr.restore().ok();
    // 悬停：最近的取样点
    let Some((hx, hy)) = st.hover else { return };
    if hx < left - 4.0 || hx > left + pw + 4.0 {
        return;
    }
    let times: Vec<i64> = st.series.first().map(|s| s.data.iter().map(|(t, _)| *t).collect()).unwrap_or_default();
    let Some(&t) = times.iter().min_by(|a, b| (xf(**a) - hx).abs().partial_cmp(&(xf(**b) - hx).abs()).unwrap_or(std::cmp::Ordering::Equal)) else { return };
    let x = xf(t).round() + 0.5;
    set(cr, &axis_c);
    cr.set_line_width(1.0);
    cr.move_to(x, top);
    cr.line_to(x, top + ph);
    let _ = cr.stroke();
    let surface = palette::color("bg");
    let mut rows: Vec<(gdk::RGBA, pango::Layout, pango::Layout)> = Vec::new();
    for s in &st.series {
        let v = s.data.iter().find(|(tt, _)| *tt == t).and_then(|(_, v)| *v);
        let c = slot_color(s.slot);
        if let Some(v) = v {
            let y = yf(v);
            cr.arc(x, y, 4.0, 0.0, std::f64::consts::TAU);
            set(cr, &c);
            let _ = cr.fill_preserve();
            set(cr, &surface);
            cr.set_line_width(2.0);
            let _ = cr.stroke();
        }
        let vt = v.map(|v| (st.fmt)(v)).unwrap_or_else(|| "—".into());
        rows.push((c, layout(a, &vt, 0.82, true), layout(a, &s.name, 0.82, false)));
    }
    // 提示框
    let head = layout(a, &format::format_clock(t, true), 0.78, false);
    let pad = 8.0;
    let key_w = 12.0;
    let gap = 8.0;
    let mut bw = head.pixel_size().0 as f64;
    let mut bh = head.pixel_size().1 as f64;
    for (_, v, n) in &rows {
        let rw = key_w + gap + v.pixel_size().0 as f64 + gap + n.pixel_size().0 as f64;
        bw = bw.max(rw);
        bh += v.pixel_size().1.max(n.pixel_size().1) as f64 + 3.0;
    }
    bw += pad * 2.0;
    bh += pad * 2.0;
    let mut bx = x + 12.0;
    if bx + bw > w - 2.0 {
        bx = x - 12.0 - bw;
    }
    let bx = bx.max(2.0);
    let by = (hy - bh / 2.0).clamp(2.0, (h - bh - 2.0).max(2.0));
    let tip_bg = palette::try_color("chart.tooltip_bg").unwrap_or(surface);
    let tip_fg = palette::try_color("chart.tooltip_text").unwrap_or_else(|| palette::color("text"));
    crate::core::icons::rounded_rect(cr, bx, by, bw, bh, 6.0);
    set(cr, &tip_bg);
    let _ = cr.fill_preserve();
    set(cr, &axis_c);
    cr.set_line_width(1.0);
    let _ = cr.stroke();
    let mut y = by + pad;
    set(cr, &label_c);
    cr.move_to(bx + pad, y);
    pangocairo::functions::show_layout(cr, &head);
    y += head.pixel_size().1 as f64 + 3.0;
    for (c, v, n) in &rows {
        let rh = v.pixel_size().1.max(n.pixel_size().1) as f64;
        set(cr, c);
        cr.rectangle(bx + pad, y + rh / 2.0 - 1.0, key_w, 2.0);
        let _ = cr.fill();
        set(cr, &tip_fg);
        cr.move_to(bx + pad + key_w + gap, y);
        pangocairo::functions::show_layout(cr, v);
        set(cr, &label_c);
        cr.move_to(bx + pad + key_w + gap + v.pixel_size().0 as f64 + gap, y);
        pangocairo::functions::show_layout(cr, n);
        y += rh + 3.0;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn ticks() {
        let (lo, hi, t) = y_ticks(0.0, 87.0, Some(0.0), None, false);
        assert_eq!(lo, 0.0);
        assert!(hi >= 87.0);
        assert!(t.len() >= 3 && t.len() <= 5);
        let (lo, hi, _) = y_ticks(0.0, 0.0, Some(0.0), None, false);
        assert_eq!((lo, hi), (0.0, 1.0));
        let (_, hi, _) = y_ticks(50.0, 99.0, None, Some(100.0), false);
        assert_eq!(hi, 100.0);
        // 字节：35 KB 的范围按 20 KB 一格
        let (_, hi, t) = y_ticks(0.0, 35.0 * 1024.0, Some(0.0), None, true);
        assert_eq!(t[1], 20.0 * 1024.0);
        assert_eq!(hi, 40.0 * 1024.0);
        // 全为 0 的字节曲线（纵轴到 1 KB）：0、512 B、1 KB
        let (_, hi, t) = y_ticks(0.0, 1024.0, Some(0.0), None, true);
        assert_eq!(t, vec![0.0, 512.0, 1024.0]);
        assert_eq!(hi, 1024.0);
        assert_eq!(nice_step(0.3), 0.5);
        assert_eq!(nice_step(30.0), 50.0);
    }
}
