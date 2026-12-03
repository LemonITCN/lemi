//! 健康检查的色块时间线：每个时间段（一小时或一天）一块，颜色按该段的检查结果（全部成功 / 部分失败 /
//! 全部失败 / 没有检查），下方是时间刻度。原生绘制（DrawingArea + cairo），悬停高亮并显示该段的详情。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::pango;
use gtk::prelude::*;
use serde_json::Value;

use super::kit;
use crate::core::{api, palette, tr};
use crate::widgets::util;

const BLOCK_H: f64 = 30.0;
const AXIS_GAP: f64 = 6.0;

/// 时间线上的一段（`GET …/timeline` 的 buckets）。
#[derive(Clone, Debug, Default)]
pub struct Bucket {
    pub start: i64,
    pub end: i64,
    pub checks: i64,
    pub failures: i64,
    pub uptime: Option<f64>,
    pub avg: Option<i64>,
    pub p95: Option<i64>,
    pub max: Option<i64>,
    pub status: String,
}

impl Bucket {
    pub fn from_value(v: &Value) -> Bucket {
        let opt_i = |k: &str| v.get(k).and_then(|x| x.as_i64().or_else(|| x.as_f64().map(|f| f as i64)));
        Bucket {
            start: api::i(v, "start"),
            end: api::i(v, "end"),
            checks: api::i(v, "checks"),
            failures: api::i(v, "failures"),
            uptime: v.get("uptime").and_then(Value::as_f64),
            avg: opt_i("avg_latency_ms"),
            p95: opt_i("p95_latency_ms"),
            max: opt_i("max_latency_ms"),
            status: {
                let s = api::s(v, "status");
                if s.is_empty() {
                    "none".to_string()
                } else {
                    s.to_string()
                }
            },
        }
    }
}

/// 时间段的显示文字：按小时为「年-月-日 时:00–时:00」，按天为「年-月-日」。
pub fn bucket_when(b: &Bucket, hourly: bool) -> String {
    if hourly {
        let end = if b.end > b.start { kit::local_fmt(b.end, "%H:00") } else { String::new() };
        let start = kit::local_fmt(b.start, "%Y-%m-%d %H:00");
        if end.is_empty() {
            start
        } else {
            format!("{start}–{end}")
        }
    } else {
        kit::date(b.start)
    }
}

/// 悬停提示：时间、可用率、检查与失败次数、延迟。
pub fn bucket_tip(b: &Bucket, hourly: bool) -> String {
    let when = bucket_when(b, hourly);
    if b.checks == 0 {
        return format!("{when} · {}", tr("health.bucket.none"));
    }
    let mut s = format!("{when}\n{} {} · {} {} · {} {}", tr("health.uptime"), kit::pct(b.uptime), tr("health.checks"), b.checks, tr("health.failures"), b.failures);
    if b.avg.is_some() {
        s.push_str(&format!("\n{} {} · {} {} · {} {}", tr("health.avgLatency"), kit::ms_text(b.avg), tr("health.p95"), kit::ms_text(b.p95), tr("health.maxLatency"), kit::ms_text(b.max)));
    }
    s
}

pub struct Timeline {
    pub root: gtk::Box,
    pub area: gtk::DrawingArea,
    buckets: Rc<RefCell<Vec<Bucket>>>,
    hourly: Rc<Cell<bool>>,
    hover: Rc<Cell<Option<usize>>>,
}

/// 横坐标为 x 时落在哪一段。
fn index_at(x: f64, width: f64, n: usize) -> Option<usize> {
    if n == 0 || width <= 0.0 || x < 0.0 || x > width {
        return None;
    }
    let gap = gap_for(n);
    let bw = (width - gap * (n as f64 - 1.0)) / n as f64;
    let i = (x / (bw + gap)).floor() as usize;
    Some(i.min(n - 1))
}

fn gap_for(n: usize) -> f64 {
    if n > 24 {
        2.0
    } else {
        3.0
    }
}

/// 刻度标签每隔几段一个。
fn label_step(n: usize, hourly: bool) -> usize {
    if hourly {
        3
    } else if n <= 10 {
        1
    } else {
        5
    }
}

impl Timeline {
    pub fn new() -> Rc<Self> {
        let area = gtk::DrawingArea::new();
        area.set_hexpand(true);
        area.set_content_height((BLOCK_H + AXIS_GAP + 16.0) as i32);
        area.set_has_tooltip(true);
        let root = util::vbox(8);
        root.append(&area);
        // 图例
        let legend = util::hbox(14);
        for (key, label) in [("health.up", "health.bucket.up"), ("health.partial", "health.bucket.partial"), ("health.down", "health.bucket.down"), ("health.none", "health.bucket.none")] {
            let item = util::hbox(5);
            item.append(&kit::swatch(key, 10));
            let l = util::muted_line(&tr(label));
            l.add_css_class("lemi-small");
            item.append(&l);
            legend.append(&item);
        }
        root.append(&legend);
        let me = Rc::new(Timeline { root, area: area.clone(), buckets: Rc::new(RefCell::new(Vec::new())), hourly: Rc::new(Cell::new(true)), hover: Rc::new(Cell::new(None)) });
        {
            let (buckets, hourly, hover) = (me.buckets.clone(), me.hourly.clone(), me.hover.clone());
            area.set_draw_func(move |a, cr, w, _h| {
                let list = buckets.borrow();
                let n = list.len();
                let width = w as f64;
                if n == 0 {
                    // 还没有数据：画一条底色
                    kit::set_color(cr, &palette::color("health.none"));
                    kit::rounded_rect(cr, 0.0, 0.0, width, BLOCK_H, 3.0);
                    let _ = cr.fill();
                    return;
                }
                let gap = gap_for(n);
                let bw = ((width - gap * (n as f64 - 1.0)) / n as f64).max(1.0);
                for (i, b) in list.iter().enumerate() {
                    let x = i as f64 * (bw + gap);
                    kit::set_color(cr, &kit::status_color(&b.status));
                    kit::rounded_rect(cr, x, 0.0, bw, BLOCK_H, 2.5);
                    let _ = cr.fill();
                    if hover.get() == Some(i) {
                        let t = palette::with_alpha(&palette::color("text"), 0.55);
                        kit::set_color(cr, &t);
                        cr.set_line_width(1.5);
                        kit::rounded_rect(cr, x + 0.75, 0.75, (bw - 1.5).max(0.5), BLOCK_H - 1.5, 2.0);
                        let _ = cr.stroke();
                    }
                }
                // 时间刻度
                let step = label_step(n, hourly.get());
                let mut last_right = f64::MIN;
                let color = palette::color("text_secondary");
                for (i, b) in list.iter().enumerate() {
                    let is_last = i + 1 == n;
                    if i % step != 0 && !is_last {
                        continue;
                    }
                    let text = if hourly.get() { kit::local_fmt(b.start, "%H:00") } else { kit::local_fmt(b.start, "%m-%d") };
                    let layout = a.create_pango_layout(Some(&text));
                    let attrs = pango::AttrList::new();
                    attrs.insert(pango::AttrFloat::new_scale(0.85));
                    layout.set_attributes(Some(&attrs));
                    let (tw, _) = layout.pixel_size();
                    let center = i as f64 * (bw + gap) + bw / 2.0;
                    let x = (center - tw as f64 / 2.0).clamp(0.0, (width - tw as f64).max(0.0));
                    // 最后一个标签与前一个挤在一起时让位
                    if x < last_right + 6.0 {
                        continue;
                    }
                    last_right = x + tw as f64;
                    kit::set_color(cr, &color);
                    cr.move_to(x, BLOCK_H + AXIS_GAP);
                    pangocairo::functions::show_layout(cr, &layout);
                }
            });
        }
        kit::redraw_on_theme(&area);
        // 悬停：高亮所在的段并显示详情
        {
            let motion = gtk::EventControllerMotion::new();
            let (buckets, hover, a) = (me.buckets.clone(), me.hover.clone(), area.clone());
            motion.connect_motion(move |_, x, y| {
                let n = buckets.borrow().len();
                let idx = if y <= BLOCK_H { index_at(x, a.width() as f64, n) } else { None };
                if hover.get() != idx {
                    hover.set(idx);
                    a.queue_draw();
                }
            });
            let (hover, a) = (me.hover.clone(), area.clone());
            motion.connect_leave(move |_| {
                if hover.get().is_some() {
                    hover.set(None);
                    a.queue_draw();
                }
            });
            area.add_controller(motion);
        }
        {
            let (buckets, hourly) = (me.buckets.clone(), me.hourly.clone());
            area.connect_query_tooltip(move |a, x, y, _kb, tip| {
                if y as f64 > BLOCK_H {
                    return false;
                }
                let list = buckets.borrow();
                let Some(i) = index_at(x as f64, a.width() as f64, list.len()) else { return false };
                tip.set_text(Some(&bucket_tip(&list[i], hourly.get())));
                true
            });
        }
        me
    }

    /// 换数据（`GET …/timeline` 的返回）。
    pub fn set(&self, tl: &Value) {
        let list: Vec<Bucket> = api::arr(tl, "buckets").iter().map(Bucket::from_value).collect();
        self.hourly.set(api::s(tl, "step") != "day");
        *self.buckets.borrow_mut() = list;
        self.hover.set(None);
        self.area.queue_draw();
    }

    pub fn clear(&self) {
        self.buckets.borrow_mut().clear();
        self.hover.set(None);
        self.area.queue_draw();
    }

    pub fn len(&self) -> usize {
        self.buckets.borrow().len()
    }

    /// 自测：有检查记录的第一段的悬停提示（与鼠标悬停时显示的文字相同）。
    pub fn first_tip(&self) -> Option<String> {
        let list = self.buckets.borrow();
        let b = list.iter().find(|b| b.checks > 0)?;
        Some(bucket_tip(b, self.hourly.get()))
    }
}
