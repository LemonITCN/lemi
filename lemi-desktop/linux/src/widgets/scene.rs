//! 绘制指令渲染（docs/desktop.md §8.4）：图表、Mermaid、ER 图等由核心排好版输出 Scene，这里用 cairo 照着画。
//!
//! - 元素：rect / line / path（M L C Q Z）/ circle / text / group（裁剪、透明度、平移），填充可以是线性渐变。
//! - 文字用与 `metrics` 相同的界面字体族、按像素字号画，保证与核心的排版一致；HiDPI 下 cairo 自动按缩放因子画。
//! - 悬停：先查按坐标轴的分段 `axis_tips`（§8.4，画竖线 / 横线或阴影指示器并显示该段提示），不在分段里时
//!   按 items 倒序找第一个带 tip/act 的元素；提示框自绘在画布上（不额外开窗口）。点击执行 act。
//! - 3D 图：拖动改相机角度，最多每秒 30 次回调重新请求。ER 图：滚轮缩放、拖空白处平移、拖表格（带 id 的元素）。
//! - 导出 PNG：同一份指令画到 cairo 位图（默认 2 倍）。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{cairo, gdk, glib, pango};
use serde_json::{json, Value};

use crate::core::icons::{build_path, parse_cmds, rounded_rect, Cmd};
use crate::core::palette;

#[derive(Clone, Debug)]
pub enum Paint {
    Solid(gdk::RGBA),
    Linear { x1: f64, y1: f64, x2: f64, y2: f64, stops: Vec<(f64, gdk::RGBA)> },
}

#[derive(Clone, Debug, Default)]
pub struct Common {
    pub tip: Option<usize>,
    pub act: Option<usize>,
    pub id: String,
}

#[derive(Clone, Debug)]
pub enum Item {
    Rect { x: f64, y: f64, w: f64, h: f64, r: f64, fill: Option<Paint>, stroke: Option<gdk::RGBA>, sw: f64, dash: Vec<f64>, c: Common },
    Line { x1: f64, y1: f64, x2: f64, y2: f64, stroke: Option<gdk::RGBA>, sw: f64, dash: Vec<f64>, cap: String, c: Common },
    Path { d: Vec<Cmd>, fill: Option<Paint>, stroke: Option<gdk::RGBA>, sw: f64, dash: Vec<f64>, cap: String, join: String, c: Common },
    Circle { cx: f64, cy: f64, r: f64, fill: Option<Paint>, stroke: Option<gdk::RGBA>, sw: f64, c: Common },
    Text { x: f64, y: f64, s: String, size: f64, color: gdk::RGBA, weight: i32, mono: bool, anchor: String, base: String, rot: f64, max_w: f64, c: Common },
    Group { items: Vec<Item>, clip: Option<[f64; 4]>, opacity: f64, tx: f64, ty: f64, c: Common },
}

impl Item {
    pub fn common(&self) -> &Common {
        match self {
            Item::Rect { c, .. } | Item::Line { c, .. } | Item::Path { c, .. } | Item::Circle { c, .. } | Item::Text { c, .. } | Item::Group { c, .. } => c,
        }
    }
}

#[derive(Clone, Debug, Default)]
pub struct Scene {
    pub w: f64,
    pub h: f64,
    pub bg: Option<gdk::RGBA>,
    pub items: Vec<Item>,
    pub tips: Vec<Value>,
    pub acts: Vec<Value>,
    pub camera: Option<Value>,
    /// 按坐标轴的提示指示器样式（`type`：line / shadow / none，`color`、`sw`、`dash`）
    pub axis_pointer: Option<Value>,
    /// 沿基轴的提示分段（首尾相接、按坐标从小到大）
    pub axis_tips: Vec<AxisTip>,
}

/// 按坐标轴提示的一段（§8.4）：鼠标落在 `[x0, x1] × [y0, y1]` 里时显示 `tips[tip]`，
/// 指示线画在 `line_x`（竖线，y0 → y1）或 `line_y`（横线，x0 → x1）。
#[derive(Clone, Debug, Default)]
pub struct AxisTip {
    pub x0: f64,
    pub x1: f64,
    pub y0: f64,
    pub y1: f64,
    pub line_x: Option<f64>,
    pub line_y: Option<f64>,
    pub tip: usize,
}

fn parse_axis_tip(v: &Value) -> Option<AxisTip> {
    let num = |k: &str| v.get(k).and_then(Value::as_f64);
    Some(AxisTip {
        x0: num("x0")?,
        x1: num("x1")?,
        y0: num("y0")?,
        y1: num("y1")?,
        line_x: num("line_x"),
        line_y: num("line_y"),
        tip: v.get("tip").and_then(Value::as_u64)? as usize,
    })
}

fn f(v: &Value, k: &str) -> f64 {
    v.get(k).and_then(Value::as_f64).unwrap_or(0.0)
}

fn color(v: &Value, k: &str) -> Option<gdk::RGBA> {
    v.get(k).and_then(Value::as_str).filter(|s| !s.is_empty() && *s != "none").and_then(palette::parse)
}

fn paint(v: &Value, k: &str) -> Option<Paint> {
    match v.get(k)? {
        Value::String(s) if !s.is_empty() && s != "none" => palette::parse(s).map(Paint::Solid),
        Value::Object(o) => {
            let lin = o.get("lin")?.as_array()?;
            let n = |i: usize| lin.get(i).and_then(Value::as_f64).unwrap_or(0.0);
            let stops = o
                .get("stops")?
                .as_array()?
                .iter()
                .filter_map(|s| {
                    let a = s.as_array()?;
                    Some((a.first()?.as_f64()?, palette::parse(a.get(1)?.as_str()?)?))
                })
                .collect();
            Some(Paint::Linear { x1: n(0), y1: n(1), x2: n(2), y2: n(3), stops })
        }
        _ => None,
    }
}

fn common(v: &Value) -> Common {
    Common {
        tip: v.get("tip").and_then(Value::as_u64).map(|x| x as usize),
        act: v.get("act").and_then(Value::as_u64).map(|x| x as usize),
        id: v.get("id").and_then(|x| x.as_str().map(String::from).or_else(|| if x.is_number() { Some(x.to_string()) } else { None })).unwrap_or_default(),
    }
}

fn dash(v: &Value) -> Vec<f64> {
    v.get("dash").and_then(Value::as_array).map(|a| a.iter().filter_map(Value::as_f64).collect()).unwrap_or_default()
}

fn parse_item(v: &Value) -> Option<Item> {
    let t = v.get("t")?.as_str()?;
    let sw = v.get("sw").and_then(Value::as_f64).unwrap_or(1.0);
    let cap = v.get("cap").and_then(Value::as_str).unwrap_or("butt").to_string();
    Some(match t {
        "rect" => Item::Rect { x: f(v, "x"), y: f(v, "y"), w: f(v, "w"), h: f(v, "h"), r: f(v, "r"), fill: paint(v, "fill"), stroke: color(v, "stroke"), sw, dash: dash(v), c: common(v) },
        "line" => Item::Line { x1: f(v, "x1"), y1: f(v, "y1"), x2: f(v, "x2"), y2: f(v, "y2"), stroke: color(v, "stroke"), sw, dash: dash(v), cap, c: common(v) },
        "path" => Item::Path {
            d: parse_cmds(v.get("d").unwrap_or(&Value::Null)),
            fill: paint(v, "fill"),
            stroke: color(v, "stroke"),
            sw,
            dash: dash(v),
            cap,
            join: v.get("join").and_then(Value::as_str).unwrap_or("miter").to_string(),
            c: common(v),
        },
        "circle" => Item::Circle { cx: f(v, "cx"), cy: f(v, "cy"), r: f(v, "r"), fill: paint(v, "fill"), stroke: color(v, "stroke"), sw, c: common(v) },
        "text" => Item::Text {
            x: f(v, "x"),
            y: f(v, "y"),
            s: v.get("s").and_then(Value::as_str).unwrap_or("").to_string(),
            size: v.get("size").and_then(Value::as_f64).unwrap_or(12.0),
            color: color(v, "color").unwrap_or_else(|| palette::color("text")),
            weight: v.get("weight").and_then(Value::as_i64).unwrap_or(400) as i32,
            mono: v.get("font").and_then(Value::as_str) == Some("mono"),
            anchor: v.get("anchor").and_then(Value::as_str).unwrap_or("start").to_string(),
            base: v.get("base").and_then(Value::as_str).unwrap_or("alphabetic").to_string(),
            rot: f(v, "rot"),
            max_w: f(v, "max_w"),
            c: common(v),
        },
        "group" => Item::Group {
            items: v.get("items").and_then(Value::as_array).map(|a| a.iter().filter_map(parse_item).collect()).unwrap_or_default(),
            clip: v.get("clip").and_then(Value::as_array).and_then(|a| if a.len() == 4 { Some([a[0].as_f64()?, a[1].as_f64()?, a[2].as_f64()?, a[3].as_f64()?]) } else { None }),
            opacity: v.get("opacity").and_then(Value::as_f64).unwrap_or(1.0),
            tx: f(v, "tx"),
            ty: f(v, "ty"),
            c: common(v),
        },
        _ => return None,
    })
}

/// 解析一组元素（render.erd_edges 返回的 scene.items 等）。
pub fn parse_items(v: &Value) -> Vec<Item> {
    v.as_array().map(|a| a.iter().filter_map(parse_item).collect()).unwrap_or_default()
}

impl Scene {
    pub fn parse(v: &Value) -> Scene {
        Scene {
            w: v.get("w").and_then(Value::as_f64).unwrap_or(0.0),
            h: v.get("h").and_then(Value::as_f64).unwrap_or(0.0),
            bg: color(v, "bg"),
            items: v.get("items").and_then(Value::as_array).map(|a| a.iter().filter_map(parse_item).collect()).unwrap_or_default(),
            tips: v.get("tips").and_then(Value::as_array).cloned().unwrap_or_default(),
            acts: v.get("acts").and_then(Value::as_array).cloned().unwrap_or_default(),
            camera: v.get("camera").cloned().filter(|c| !c.is_null()),
            axis_pointer: v.get("axis_pointer").cloned().filter(|c| !c.is_null()),
            axis_tips: v.get("axis_tips").and_then(Value::as_array).map(|a| a.iter().filter_map(parse_axis_tip).collect()).unwrap_or_default(),
        }
    }

    /// 包含该点（场景坐标）的按坐标轴提示分段。
    pub fn axis_tip_at(&self, x: f64, y: f64) -> Option<usize> {
        self.axis_tips.iter().position(|t| x >= t.x0 && x <= t.x1 && y >= t.y0 && y <= t.y1)
    }

}

// ---------- 绘制 ----------

fn set_rgba(cr: &cairo::Context, c: &gdk::RGBA) {
    cr.set_source_rgba(c.red() as f64, c.green() as f64, c.blue() as f64, c.alpha() as f64);
}

fn set_paint(cr: &cairo::Context, p: &Paint) {
    match p {
        Paint::Solid(c) => set_rgba(cr, c),
        Paint::Linear { x1, y1, x2, y2, stops } => {
            let g = cairo::LinearGradient::new(*x1, *y1, *x2, *y2);
            for (o, c) in stops {
                g.add_color_stop_rgba(*o, c.red() as f64, c.green() as f64, c.blue() as f64, c.alpha() as f64);
            }
            let _ = cr.set_source(&g);
        }
    }
}

fn stroke_with(cr: &cairo::Context, c: &gdk::RGBA, sw: f64, dash: &[f64]) {
    set_rgba(cr, c);
    cr.set_line_width(if sw > 0.0 { sw } else { 1.0 });
    cr.set_dash(dash, 0.0);
    let _ = cr.stroke();
    cr.set_dash(&[], 0.0);
}

fn font_desc(size: f64, weight: i32, mono: bool) -> pango::FontDescription {
    let fonts = crate::core::metrics::fonts();
    let mut d = pango::FontDescription::new();
    d.set_family(if mono { &fonts.mono_family } else { &fonts.family });
    d.set_absolute_size(size.max(1.0) * pango::SCALE as f64);
    if weight >= 600 {
        d.set_weight(pango::Weight::Bold);
    } else if weight >= 500 {
        d.set_weight(pango::Weight::Medium);
    }
    d
}

/// 文字的布局与相对 (x, y) 的偏移。
fn text_layout(cr: &cairo::Context, s: &str, size: f64, weight: i32, mono: bool, anchor: &str, base: &str, max_w: f64) -> (pango::Layout, f64, f64, f64, f64) {
    let layout = pangocairo::functions::create_layout(cr);
    layout.set_font_description(Some(&font_desc(size, weight, mono)));
    layout.set_text(s);
    if max_w > 0.0 {
        layout.set_width((max_w * pango::SCALE as f64) as i32);
        layout.set_ellipsize(pango::EllipsizeMode::End);
    }
    if anchor == "middle" {
        layout.set_alignment(pango::Alignment::Center);
    } else if anchor == "end" {
        layout.set_alignment(pango::Alignment::Right);
    }
    let (_, logical) = layout.extents();
    let w = logical.width() as f64 / pango::SCALE as f64;
    let h = logical.height() as f64 / pango::SCALE as f64;
    let lx = logical.x() as f64 / pango::SCALE as f64;
    let dx = match anchor {
        "middle" => -w / 2.0 - lx,
        "end" => -w - lx,
        _ => -lx,
    };
    let dy = match base {
        "top" => 0.0,
        "middle" => -h / 2.0,
        "bottom" => -h,
        _ => -(layout.baseline() as f64 / pango::SCALE as f64),
    };
    (layout, dx, dy, w, h)
}

/// 把整份指令画到 cairo 上下文（坐标为逻辑像素）。`offsets`：按 id 平移顶层元素（拖动 ER 图的表时用）。
pub fn render(cr: &cairo::Context, scene: &Scene, offsets: &HashMap<String, (f64, f64)>, hide: &dyn Fn(&Item) -> bool) {
    if let Some(bg) = &scene.bg {
        set_rgba(cr, bg);
        cr.rectangle(0.0, 0.0, scene.w, scene.h);
        let _ = cr.fill();
    }
    for it in &scene.items {
        if hide(it) {
            continue;
        }
        let id = &it.common().id;
        if let Some((dx, dy)) = offsets.get(id) {
            let _ = cr.save();
            cr.translate(*dx, *dy);
            draw_item(cr, it);
            let _ = cr.restore();
        } else {
            draw_item(cr, it);
        }
    }
}

pub fn draw_item(cr: &cairo::Context, it: &Item) {
    match it {
        Item::Rect { x, y, w, h, r, fill, stroke, sw, dash, .. } => {
            let path = |cr: &cairo::Context| {
                if *r > 0.0 {
                    rounded_rect(cr, *x, *y, *w, *h, *r);
                } else {
                    cr.rectangle(*x, *y, *w, *h);
                }
            };
            if let Some(p) = fill {
                cr.new_path();
                path(cr);
                set_paint(cr, p);
                let _ = cr.fill();
            }
            if let Some(s) = stroke {
                cr.new_path();
                path(cr);
                stroke_with(cr, s, *sw, dash);
            }
        }
        Item::Line { x1, y1, x2, y2, stroke, sw, dash, cap, .. } => {
            let Some(s) = stroke else { return };
            cr.set_line_cap(match cap.as_str() {
                "round" => cairo::LineCap::Round,
                "square" => cairo::LineCap::Square,
                _ => cairo::LineCap::Butt,
            });
            cr.new_path();
            cr.move_to(*x1, *y1);
            cr.line_to(*x2, *y2);
            stroke_with(cr, s, *sw, dash);
            cr.set_line_cap(cairo::LineCap::Butt);
        }
        Item::Path { d, fill, stroke, sw, dash, cap, join, .. } => {
            cr.set_line_cap(match cap.as_str() {
                "round" => cairo::LineCap::Round,
                "square" => cairo::LineCap::Square,
                _ => cairo::LineCap::Butt,
            });
            cr.set_line_join(match join.as_str() {
                "round" => cairo::LineJoin::Round,
                "bevel" => cairo::LineJoin::Bevel,
                _ => cairo::LineJoin::Miter,
            });
            if let Some(p) = fill {
                cr.new_path();
                build_path(cr, d);
                set_paint(cr, p);
                let _ = cr.fill();
            }
            if let Some(s) = stroke {
                cr.new_path();
                build_path(cr, d);
                stroke_with(cr, s, *sw, dash);
            }
            cr.set_line_cap(cairo::LineCap::Butt);
            cr.set_line_join(cairo::LineJoin::Miter);
        }
        Item::Circle { cx, cy, r, fill, stroke, sw, .. } => {
            if let Some(p) = fill {
                cr.new_path();
                cr.arc(*cx, *cy, *r, 0.0, std::f64::consts::TAU);
                set_paint(cr, p);
                let _ = cr.fill();
            }
            if let Some(s) = stroke {
                cr.new_path();
                cr.arc(*cx, *cy, *r, 0.0, std::f64::consts::TAU);
                stroke_with(cr, s, *sw, &[]);
            }
        }
        Item::Text { x, y, s, size, color, weight, mono, anchor, base, rot, max_w, .. } => {
            if s.is_empty() {
                return;
            }
            let _ = cr.save();
            cr.translate(*x, *y);
            if *rot != 0.0 {
                cr.rotate(rot.to_radians());
            }
            let (layout, dx, dy, _, _) = text_layout(cr, s, *size, *weight, *mono, anchor, base, *max_w);
            cr.move_to(dx, dy);
            set_rgba(cr, color);
            pangocairo::functions::show_layout(cr, &layout);
            let _ = cr.restore();
        }
        Item::Group { items, clip, opacity, tx, ty, .. } => {
            let _ = cr.save();
            cr.translate(*tx, *ty);
            if let Some([x, y, w, h]) = clip {
                cr.rectangle(*x, *y, *w, *h);
                cr.clip();
            }
            if *opacity < 0.999 {
                cr.push_group();
                for i in items {
                    draw_item(cr, i);
                }
                let _ = cr.pop_group_to_source();
                let _ = cr.paint_with_alpha(*opacity);
            } else {
                for i in items {
                    draw_item(cr, i);
                }
            }
            let _ = cr.restore();
        }
    }
}

// ---------- 命中测试 ----------

fn measure_cr() -> cairo::Context {
    thread_local! {
        static SURF: cairo::ImageSurface = cairo::ImageSurface::create(cairo::Format::ARgb32, 4, 4).expect("cairo");
    }
    SURF.with(|s| cairo::Context::new(s).expect("cairo"))
}

fn item_hit(it: &Item, x: f64, y: f64) -> Option<Common> {
    let c = it.common();
    let interesting = c.tip.is_some() || c.act.is_some();
    match it {
        Item::Group { items, tx, ty, clip, .. } => {
            let (lx, ly) = (x - tx, y - ty);
            if let Some([cx, cy, cw, ch]) = clip {
                if lx < *cx || ly < *cy || lx > cx + cw || ly > cy + ch {
                    return None;
                }
            }
            for i in items.iter().rev() {
                if let Some(h) = item_hit(i, lx, ly) {
                    return Some(h);
                }
            }
            if interesting {
                // 组本身带 tip/act：按子元素的包围盒判断
                let (a, b, cw, ch) = bbox(items);
                if lx >= a && ly >= b && lx <= a + cw && ly <= b + ch {
                    return Some(c.clone());
                }
            }
            None
        }
        _ if !interesting => None,
        Item::Rect { x: rx, y: ry, w, h, .. } => (x >= *rx && y >= *ry && x <= rx + w && y <= ry + h).then(|| c.clone()),
        Item::Circle { cx, cy, r, .. } => (((x - cx).powi(2) + (y - cy).powi(2)).sqrt() <= r.max(4.0)).then(|| c.clone()),
        Item::Line { x1, y1, x2, y2, sw, .. } => {
            let (dx, dy) = (x2 - x1, y2 - y1);
            let len2 = dx * dx + dy * dy;
            let t = if len2 > 0.0 { (((x - x1) * dx + (y - y1) * dy) / len2).clamp(0.0, 1.0) } else { 0.0 };
            let (px, py) = (x1 + t * dx, y1 + t * dy);
            (((x - px).powi(2) + (y - py).powi(2)).sqrt() <= sw.max(1.0) / 2.0 + 3.0).then(|| c.clone())
        }
        Item::Path { d, fill, .. } => {
            let cr = measure_cr();
            build_path(&cr, d);
            let inside = if fill.is_some() { cr.in_fill(x, y).unwrap_or(false) } else { false };
            if inside {
                return Some(c.clone());
            }
            cr.set_line_width(6.0);
            cr.in_stroke(x, y).unwrap_or(false).then(|| c.clone())
        }
        Item::Text { x: tx, y: ty, s, size, weight, mono, anchor, base, max_w, .. } => {
            let cr = measure_cr();
            let (_, dx, dy, w, h) = text_layout(&cr, s, *size, *weight, *mono, anchor, base, *max_w);
            let (l, t) = (tx + dx, ty + dy);
            (x >= l && y >= t && x <= l + w && y <= t + h).then(|| c.clone())
        }
    }
}

fn bbox(items: &[Item]) -> (f64, f64, f64, f64) {
    let (mut x0, mut y0, mut x1, mut y1) = (f64::MAX, f64::MAX, f64::MIN, f64::MIN);
    let mut add = |a: f64, b: f64, c: f64, d: f64| {
        x0 = x0.min(a);
        y0 = y0.min(b);
        x1 = x1.max(c);
        y1 = y1.max(d);
    };
    for it in items {
        match it {
            Item::Rect { x, y, w, h, .. } => add(*x, *y, x + w, y + h),
            Item::Circle { cx, cy, r, .. } => add(cx - r, cy - r, cx + r, cy + r),
            Item::Line { x1, y1, x2, y2, .. } => add(x1.min(*x2), y1.min(*y2), x1.max(*x2), y1.max(*y2)),
            Item::Text { x, y, size, .. } => add(*x, y - size, x + size * 4.0, y + size * 0.4),
            Item::Path { d, .. } => {
                for c in d {
                    match c {
                        Cmd::M(a, b) | Cmd::L(a, b) | Cmd::C(_, _, _, _, a, b) | Cmd::Q(_, _, a, b) => add(*a, *b, *a, *b),
                        Cmd::Z => {}
                    }
                }
            }
            Item::Group { items, tx, ty, .. } => {
                let (a, b, w, h) = bbox(items);
                if w >= 0.0 {
                    add(a + tx, b + ty, a + tx + w, b + ty + h);
                }
            }
        }
    }
    if x0 > x1 {
        return (0.0, 0.0, -1.0, -1.0);
    }
    (x0, y0, x1 - x0, y1 - y0)
}

/// 倒序找第一个包含该点、带 tip/act 的元素。
pub fn hit_test(scene: &Scene, offsets: &HashMap<String, (f64, f64)>, x: f64, y: f64) -> Option<Common> {
    for it in scene.items.iter().rev() {
        let (dx, dy) = offsets.get(&it.common().id).copied().unwrap_or((0.0, 0.0));
        if let Some(h) = item_hit(it, x - dx, y - dy) {
            return Some(h);
        }
    }
    None
}

/// 顶层带 id 的元素里，哪个包含该点（ER 图拖表格用）。
pub fn hit_id(scene: &Scene, offsets: &HashMap<String, (f64, f64)>, x: f64, y: f64) -> Option<String> {
    for it in scene.items.iter().rev() {
        let id = &it.common().id;
        // __ 开头的是核心内部的组（ER 图的连线 __edges），不能拖
        if id.is_empty() || id.starts_with("__") {
            continue;
        }
        let (dx, dy) = offsets.get(id).copied().unwrap_or((0.0, 0.0));
        let (a, b, w, h) = bbox(std::slice::from_ref(it));
        if w >= 0.0 && x - dx >= a && y - dy >= b && x - dx <= a + w && y - dy <= b + h {
            return Some(id.clone());
        }
    }
    None
}

/// 画一张 PNG（默认 2 倍分辨率）。
pub fn export_png(scene: &Scene, path: &std::path::Path, scale: f64) -> Result<(), String> {
    let w = (scene.w * scale).ceil().max(1.0) as i32;
    let h = (scene.h * scale).ceil().max(1.0) as i32;
    let surf = cairo::ImageSurface::create(cairo::Format::ARgb32, w, h).map_err(|e| e.to_string())?;
    {
        let cr = cairo::Context::new(&surf).map_err(|e| e.to_string())?;
        cr.scale(scale, scale);
        if scene.bg.is_none() {
            set_rgba(&cr, &palette::color("bg"));
            let _ = cr.paint();
        }
        render(&cr, scene, &HashMap::new(), &|_| false);
    }
    let mut file = std::fs::File::create(path).map_err(|e| e.to_string())?;
    surf.write_to_png(&mut file).map_err(|e| e.to_string())
}

// ---------- 控件 ----------

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Fit {
    /// 按宽度缩小以放下（聊天、报告里的图表与 Mermaid）
    Width,
    /// 自由缩放与平移（ER 图）
    Free,
}

type ActFn = Rc<dyn Fn(Value)>;
type CamFn = Rc<dyn Fn(Value)>;
type NodeFn = Rc<dyn Fn(&str, f64, f64, bool)>;

pub struct SceneView {
    pub area: gtk::DrawingArea,
    scene: RefCell<Option<Rc<Scene>>>,
    fit: Cell<Fit>,
    zoom: Cell<f64>,
    pan: Cell<(f64, f64)>,
    hover: RefCell<Option<(usize, f64, f64)>>,
    /// 当前悬停的按坐标轴提示分段（画指示器用）
    axis_hover: Cell<Option<usize>>,
    /// 鼠标在画布上的最近位置（换了场景，例如监控曲线刷新时，按它重新算悬停）
    pointer: Cell<Option<(f64, f64)>>,
    pub offsets: RefCell<HashMap<String, (f64, f64)>>,
    hidden_ids: RefCell<Option<Rc<dyn Fn(&Item) -> bool>>>,
    on_act: RefCell<Option<ActFn>>,
    on_camera: RefCell<Option<CamFn>>,
    on_node: RefCell<Option<NodeFn>>,
    drag: RefCell<Option<DragState>>,
    cam_pending: RefCell<Option<Value>>,
    cam_timer: RefCell<Option<glib::SourceId>>,
    max_h: Cell<f64>,
    /// 最近一次分到的宽度（按宽度缩小时据此算高度）
    last_w: Cell<f64>,
    me: RefCell<std::rc::Weak<SceneView>>,
}

#[derive(Clone)]
enum DragState {
    Pan { p0: (f64, f64) },
    Node { id: String, o0: (f64, f64) },
    Camera { cam0: Value },
}

impl SceneView {
    pub fn new(fit: Fit) -> Rc<Self> {
        let area = gtk::DrawingArea::new();
        area.set_hexpand(true);
        let v = Rc::new(SceneView {
            area,
            scene: RefCell::new(None),
            fit: Cell::new(fit),
            zoom: Cell::new(1.0),
            pan: Cell::new((0.0, 0.0)),
            hover: RefCell::new(None),
            axis_hover: Cell::new(None),
            pointer: Cell::new(None),
            offsets: RefCell::new(HashMap::new()),
            hidden_ids: RefCell::new(None),
            on_act: RefCell::new(None),
            on_camera: RefCell::new(None),
            on_node: RefCell::new(None),
            drag: RefCell::new(None),
            cam_pending: RefCell::new(None),
            cam_timer: RefCell::new(None),
            max_h: Cell::new(0.0),
            last_w: Cell::new(0.0),
            me: RefCell::new(std::rc::Weak::new()),
        });
        v.me.replace(Rc::downgrade(&v));
        {
            let w = Rc::downgrade(&v);
            v.area.set_draw_func(move |_, cr, width, height| {
                if let Some(v) = w.upgrade() {
                    v.draw(cr, width as f64, height as f64);
                }
            });
            // 按宽度缩小的图：宽度变了重新算高度（自然大小的 Mermaid 放不下时整体缩小，高度跟着缩）
            let w = Rc::downgrade(&v);
            v.area.connect_resize(move |_, width, _| {
                if let Some(v) = w.upgrade() {
                    if (v.last_w.get() - width as f64).abs() >= 1.0 {
                        v.last_w.set(width as f64);
                        let me = v.me.borrow().clone();
                        // 不能在分配尺寸的过程中改尺寸请求：放到空闲时
                        glib::idle_add_local_once(move || {
                            if let Some(v) = me.upgrade() {
                                v.update_size();
                            }
                        });
                    }
                }
            });
        }
        let motion = gtk::EventControllerMotion::new();
        {
            let w = Rc::downgrade(&v);
            motion.connect_motion(move |_, x, y| {
                if let Some(v) = w.upgrade() {
                    v.on_motion(x, y);
                }
            });
            let w = Rc::downgrade(&v);
            motion.connect_leave(move |_| {
                if let Some(v) = w.upgrade() {
                    v.hover.replace(None);
                    v.axis_hover.set(None);
                    v.pointer.set(None);
                    v.area.queue_draw();
                }
            });
        }
        v.area.add_controller(motion);
        let click = gtk::GestureClick::new();
        {
            let w = Rc::downgrade(&v);
            click.connect_released(move |_, n, x, y| {
                if let Some(v) = w.upgrade() {
                    if n == 1 {
                        v.on_click(x, y);
                    }
                }
            });
        }
        v.area.add_controller(click);
        let drag = gtk::GestureDrag::new();
        {
            let w = Rc::downgrade(&v);
            drag.connect_drag_begin(move |_, x, y| {
                if let Some(v) = w.upgrade() {
                    v.on_drag_begin(x, y);
                }
            });
            let w = Rc::downgrade(&v);
            drag.connect_drag_update(move |_, dx, dy| {
                if let Some(v) = w.upgrade() {
                    v.on_drag_update(dx, dy);
                }
            });
            let w = Rc::downgrade(&v);
            drag.connect_drag_end(move |_, dx, dy| {
                if let Some(v) = w.upgrade() {
                    v.on_drag_end(dx, dy);
                }
            });
        }
        v.area.add_controller(drag);
        if fit == Fit::Free {
            let scroll = gtk::EventControllerScroll::new(gtk::EventControllerScrollFlags::VERTICAL);
            let w = Rc::downgrade(&v);
            scroll.connect_scroll(move |c, _, dy| {
                let Some(v) = w.upgrade() else { return glib::Propagation::Proceed };
                let ctrl = c.current_event_state().contains(gdk::ModifierType::CONTROL_MASK);
                if ctrl || v.fit.get() == Fit::Free {
                    let factor = if dy < 0.0 { 1.1 } else { 1.0 / 1.1 };
                    v.zoom_by(factor);
                    return glib::Propagation::Stop;
                }
                glib::Propagation::Proceed
            });
            v.area.add_controller(scroll);
        }
        v
    }

    pub fn set_scene(&self, s: Scene) {
        self.axis_hover.set(None);
        let s = Rc::new(s);
        self.scene.replace(Some(s));
        self.hover.replace(None);
        self.update_size();
        // 鼠标还停在画布上（例如定时刷新的曲线）：按新场景重新算悬停，提示不至于一刷新就消失
        if let Some((x, y)) = self.pointer.get() {
            self.on_motion(x, y);
        }
        self.area.queue_draw();
    }

    pub fn scene(&self) -> Option<Rc<Scene>> {
        self.scene.borrow().clone()
    }

    /// 换掉顶层某个 group 的内容（ER 图拖动表格时用 render.erd_edges 的结果换 __edges），不动其他元素与提示。
    pub fn replace_group(&self, id: &str, items: Vec<Item>) {
        let Some(cur) = self.scene.borrow().clone() else { return };
        let mut s = (*cur).clone();
        for it in s.items.iter_mut() {
            if let Item::Group { items: kids, c, .. } = it {
                if c.id == id {
                    *kids = items;
                    break;
                }
            }
        }
        self.scene.replace(Some(Rc::new(s)));
        self.area.queue_draw();
    }

    fn update_size(&self) {
        if self.fit.get() != Fit::Width {
            return;
        }
        let Some(s) = self.scene.borrow().clone() else { return };
        let w = self.last_w.get();
        let k = if w > 0.0 && s.w > 0.0 { (w / s.w).min(1.0) } else { 1.0 };
        let mut h = s.h * k;
        if self.max_h.get() > 0.0 {
            h = h.min(self.max_h.get());
        }
        let h = h.ceil().max(20.0) as i32;
        if self.area.content_height() != h {
            self.area.set_content_height(h);
        }
        self.area.set_content_width(1);
    }

    pub fn connect_act(&self, f: impl Fn(Value) + 'static) {
        self.on_act.replace(Some(Rc::new(f)));
    }

    pub fn connect_camera(&self, f: impl Fn(Value) + 'static) {
        self.on_camera.replace(Some(Rc::new(f)));
    }

    /// 拖动带 id 的顶层元素：回调 (id, 累计偏移 x, y, 是否结束)。
    pub fn connect_node_drag(&self, f: impl Fn(&str, f64, f64, bool) + 'static) {
        self.on_node.replace(Some(Rc::new(f)));
    }

    // ---------- 缩放与平移 ----------

    fn scale_and_origin(&self, w: f64, _h: f64) -> (f64, f64, f64) {
        let Some(s) = self.scene.borrow().clone() else { return (1.0, 0.0, 0.0) };
        match self.fit.get() {
            Fit::Width => {
                let mut k = if s.w > 0.0 { (w / s.w).min(1.0) } else { 1.0 };
                if self.max_h.get() > 0.0 && s.h * k > self.max_h.get() {
                    k = self.max_h.get() / s.h;
                }
                let ox = ((w - s.w * k) / 2.0).max(0.0);
                (k, ox, 0.0)
            }
            Fit::Free => {
                let (px, py) = self.pan.get();
                (self.zoom.get(), px, py)
            }
        }
    }

    pub fn zoom_by(&self, f: f64) {
        let (w, h) = (self.area.width() as f64, self.area.height() as f64);
        let old = self.zoom.get();
        let new = (old * f).clamp(0.1, 4.0);
        // 以画布中心为基准缩放
        let (px, py) = self.pan.get();
        let cx = (w / 2.0 - px) / old;
        let cy = (h / 2.0 - py) / old;
        self.pan.set((w / 2.0 - cx * new, h / 2.0 - cy * new));
        self.zoom.set(new);
        self.area.queue_draw();
    }

    /// 适应窗口。
    pub fn fit_view(&self) {
        let Some(s) = self.scene.borrow().clone() else { return };
        let (w, h) = (self.area.width() as f64, self.area.height() as f64);
        if s.w <= 0.0 || s.h <= 0.0 || w <= 0.0 || h <= 0.0 {
            return;
        }
        let z = ((w - 24.0) / s.w).min((h - 24.0) / s.h).clamp(0.1, 1.5);
        self.zoom.set(z);
        self.pan.set(((w - s.w * z) / 2.0, (h - s.h * z) / 2.0));
        self.area.queue_draw();
    }

    pub fn reset_zoom(&self) {
        self.zoom.set(1.0);
        self.pan.set((12.0, 12.0));
        self.area.queue_draw();
    }

    fn to_scene(&self, x: f64, y: f64) -> (f64, f64) {
        let (k, ox, oy) = self.scale_and_origin(self.area.width() as f64, self.area.height() as f64);
        ((x - ox) / k, (y - oy) / k)
    }

    // ---------- 事件 ----------

    fn on_motion(&self, x: f64, y: f64) {
        self.pointer.set(Some((x, y)));
        let Some(s) = self.scene.borrow().clone() else { return };
        let (sx, sy) = self.to_scene(x, y);
        // 按坐标轴的提示优先：落在某一段里就显示该段的指示器与提示
        let axis = s.axis_tip_at(sx, sy);
        let (tip, act) = match axis {
            Some(i) => (Some(s.axis_tips[i].tip), false),
            None => {
                let hit = hit_test(&s, &self.offsets.borrow(), sx, sy);
                (hit.as_ref().and_then(|c| c.tip), hit.as_ref().map(|c| c.act.is_some()).unwrap_or(false))
            }
        };
        self.area.set_cursor_from_name(Some(if act { "pointer" } else { "default" }));
        let new = tip.map(|t| (t, x, y));
        let changed = *self.hover.borrow() != new || self.axis_hover.get() != axis;
        if changed {
            self.hover.replace(new);
            self.axis_hover.set(axis);
            self.area.queue_draw();
        }
    }

    /// 自测用：停在第 `i` 个按坐标轴提示分段的中间（没有分段时返回 false）。
    pub fn hover_axis_segment(&self, i: usize) -> bool {
        let Some(s) = self.scene.borrow().clone() else { return false };
        let Some(t) = s.axis_tips.get(i).cloned() else { return false };
        let (k, ox, oy) = self.scale_and_origin(self.area.width() as f64, self.area.height() as f64);
        let (cx, cy) = ((t.x0 + t.x1) / 2.0, (t.y0 + t.y1) / 2.0);
        self.on_motion(cx * k + ox, cy * k + oy);
        true
    }

    fn on_click(&self, x: f64, y: f64) {
        let Some(s) = self.scene.borrow().clone() else { return };
        let (sx, sy) = self.to_scene(x, y);
        if let Some(c) = hit_test(&s, &self.offsets.borrow(), sx, sy) {
            if let Some(a) = c.act.and_then(|i| s.acts.get(i)).cloned() {
                let cb = self.on_act.borrow().clone();
                if let Some(f) = cb {
                    f(a);
                }
            }
        }
    }

    fn on_drag_begin(&self, x: f64, y: f64) {
        let Some(s) = self.scene.borrow().clone() else { return };
        if let Some(cam) = &s.camera {
            if self.on_camera.borrow().is_some() {
                self.drag.replace(Some(DragState::Camera { cam0: cam.clone() }));
                return;
            }
        }
        if self.fit.get() == Fit::Free {
            let (sx, sy) = self.to_scene(x, y);
            if self.on_node.borrow().is_some() {
                if let Some(id) = hit_id(&s, &self.offsets.borrow(), sx, sy) {
                    let o0 = self.offsets.borrow().get(&id).copied().unwrap_or((0.0, 0.0));
                    self.drag.replace(Some(DragState::Node { id, o0 }));
                    return;
                }
            }
            self.drag.replace(Some(DragState::Pan { p0: self.pan.get() }));
        }
    }

    fn on_drag_update(&self, dx: f64, dy: f64) {
        let st = self.drag.borrow().clone();
        match st {
            Some(DragState::Pan { p0, .. }) => {
                self.pan.set((p0.0 + dx, p0.1 + dy));
                self.area.queue_draw();
            }
            Some(DragState::Node { id, o0 }) => {
                let k = self.zoom.get();
                let off = (o0.0 + dx / k, o0.1 + dy / k);
                self.offsets.borrow_mut().insert(id.clone(), off);
                self.area.queue_draw();
                let cb = self.on_node.borrow().clone();
                if let Some(f) = cb {
                    f(&id, off.0, off.1, false);
                }
            }
            Some(DragState::Camera { cam0 }) => {
                let a = cam0.get("alpha").and_then(Value::as_f64).unwrap_or(30.0);
                let b = cam0.get("beta").and_then(Value::as_f64).unwrap_or(40.0);
                let mut cam = cam0.clone();
                cam["alpha"] = json!((a + dy * 0.4).clamp(-90.0, 90.0));
                cam["beta"] = json!(b + dx * 0.4);
                self.queue_camera(cam);
            }
            None => {}
        }
        let _ = dx;
    }

    fn on_drag_end(&self, _dx: f64, _dy: f64) {
        let st = self.drag.replace(None);
        if let Some(DragState::Node { id, .. }) = st {
            let off = self.offsets.borrow().get(&id).copied().unwrap_or((0.0, 0.0));
            let cb = self.on_node.borrow().clone();
            if let Some(f) = cb {
                f(&id, off.0, off.1, true);
            }
        }
    }

    /// 相机变化节流：立即发一次，之后 33 ms 内的变化合并成一次补发（每秒最多 30 次）。
    fn queue_camera(&self, cam: Value) {
        self.cam_pending.replace(Some(cam));
        if self.cam_timer.borrow().is_none() {
            self.pump_camera();
        }
    }

    fn pump_camera(&self) {
        let Some(c) = self.cam_pending.borrow_mut().take() else { return };
        let cb = self.on_camera.borrow().clone();
        if let Some(f) = cb {
            f(c);
        }
        let me = self.me.borrow().clone();
        let id = glib::timeout_add_local_once(std::time::Duration::from_millis(33), move || {
            if let Some(v) = me.upgrade() {
                v.cam_timer.replace(None);
                if v.cam_pending.borrow().is_some() {
                    v.pump_camera();
                }
            }
        });
        self.cam_timer.replace(Some(id));
    }

    // ---------- 绘制 ----------

    fn draw(&self, cr: &cairo::Context, w: f64, h: f64) {
        let Some(s) = self.scene.borrow().clone() else { return };
        let (k, ox, oy) = self.scale_and_origin(w, h);
        let _ = cr.save();
        cr.translate(ox, oy);
        cr.scale(k, k);
        let hide = self.hidden_ids.borrow().clone();
        let none = |_: &Item| false;
        let axis = self.axis_hover.get().and_then(|i| s.axis_tips.get(i).cloned());
        let ptype = s.axis_pointer.as_ref().and_then(|p| p.get("type")).and_then(Value::as_str).unwrap_or("line").to_string();
        // 阴影指示器垫在图形下面，指示线画在上面
        if let (Some(t), "shadow") = (&axis, ptype.as_str()) {
            let c = s.axis_pointer.as_ref().and_then(|p| color(p, "color")).unwrap_or_else(|| crate::core::palette::color("chart.pointer_shadow"));
            set_rgba(cr, &c);
            cr.rectangle(t.x0, t.y0, t.x1 - t.x0, t.y1 - t.y0);
            let _ = cr.fill();
        }
        match &hide {
            Some(f) => render(cr, &s, &self.offsets.borrow(), f.as_ref()),
            None => render(cr, &s, &self.offsets.borrow(), &none),
        }
        if let (Some(t), "line" | "cross") = (&axis, ptype.as_str()) {
            let p = s.axis_pointer.clone().unwrap_or(Value::Null);
            let c = color(&p, "color").unwrap_or_else(|| crate::core::palette::color("chart.pointer"));
            let sw = p.get("sw").and_then(Value::as_f64).unwrap_or(1.0);
            match (t.line_x, t.line_y) {
                (Some(lx), _) => {
                    cr.move_to(lx, t.y0);
                    cr.line_to(lx, t.y1);
                }
                (None, Some(ly)) => {
                    cr.move_to(t.x0, ly);
                    cr.line_to(t.x1, ly);
                }
                _ => {}
            }
            stroke_with(cr, &c, sw, &dash(&p));
        }
        let _ = cr.restore();
        if let Some((tip, x, y)) = *self.hover.borrow() {
            if let Some(t) = s.tips.get(tip) {
                draw_tip(cr, t, x, y, w, h);
            }
        }
    }
}

/// 悬停提示：标题 + 每行（色块、名称、值）。
fn draw_tip(cr: &cairo::Context, tip: &Value, x: f64, y: f64, w: f64, h: f64) {
    let title = tip.get("title").and_then(Value::as_str).unwrap_or("");
    let rows = tip.get("rows").and_then(Value::as_array).cloned().unwrap_or_default();
    let size = crate::core::metrics::fonts().size_px.max(11.0) * 0.92;
    let pad = 8.0;
    let line_h = size * 1.45;
    let mut layouts = Vec::new();
    let mut width: f64 = 0.0;
    if !title.is_empty() {
        let (l, _, _, lw, _) = text_layout(cr, title, size, 700, false, "start", "top", 0.0);
        width = width.max(lw);
        layouts.push((l, None, None));
    }
    for r in &rows {
        let label = r.get("label").and_then(Value::as_str).unwrap_or("");
        let value = r.get("value").map(crate::core::model::value_text).unwrap_or_default();
        let (ll, _, _, lw, _) = text_layout(cr, label, size, 400, false, "start", "top", 0.0);
        let (vl, _, _, vw, _) = text_layout(cr, &value, size, 600, false, "start", "top", 0.0);
        width = width.max(14.0 + lw + 16.0 + vw);
        layouts.push((ll, Some(vl), r.get("color").and_then(Value::as_str).and_then(palette::parse)));
    }
    if layouts.is_empty() {
        return;
    }
    let bw = width + pad * 2.0;
    let bh = layouts.len() as f64 * line_h + pad * 2.0 - (line_h - size * 1.2);
    let mut bx = x + 14.0;
    let mut by = y + 14.0;
    if bx + bw > w {
        bx = (x - 14.0 - bw).max(2.0);
    }
    if by + bh > h {
        by = (y - 14.0 - bh).max(2.0);
    }
    let bg = palette::color("bg");
    let border = palette::color("border");
    let text = palette::color("text");
    let text2 = palette::color("text_secondary");
    cr.new_path();
    rounded_rect(cr, bx, by, bw, bh, 6.0);
    set_rgba(cr, &gdk::RGBA::new(bg.red(), bg.green(), bg.blue(), 0.97));
    let _ = cr.fill_preserve();
    set_rgba(cr, &border);
    cr.set_line_width(1.0);
    let _ = cr.stroke();
    let mut yy = by + pad;
    for (l, v, c) in &layouts {
        let mut xx = bx + pad;
        if let Some(c) = c {
            set_rgba(cr, c);
            rounded_rect(cr, xx, yy + size * 0.3, 8.0, 8.0, 2.0);
            let _ = cr.fill();
            xx += 14.0;
        }
        cr.move_to(xx, yy);
        set_rgba(cr, if v.is_some() { &text2 } else { &text });
        pangocairo::functions::show_layout(cr, l);
        if let Some(v) = v {
            let (_, logical) = v.extents();
            let vw = logical.width() as f64 / pango::SCALE as f64;
            cr.move_to(bx + bw - pad - vw, yy);
            set_rgba(cr, &text);
            pangocairo::functions::show_layout(cr, v);
        }
        yy += line_h;
    }
}
