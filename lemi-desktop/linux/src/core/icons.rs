//! 图标（docs/desktop.md §8.2）：与网页版同一套 24×24 描边图标，核心转成绝对坐标的路径命令下发，
//! 这里用 cairo 照着画。不用图标主题。
//!
//! - `draw`：在任意 cairo 上下文里画（表格表头、绘制指令、托盘位图）。
//! - `IconPaintable`：同时实现 `GdkPaintable` 与 `GtkSymbolicPaintable`（GTK 4.6 起），放进 `GtkImage`
//!   时自动取当前 CSS 文字色（悬停、禁用、选中都跟着变），尺寸由 CSS 类 `li<尺寸>` 的 `-gtk-icon-size` 决定，
//!   程序内缩放改一份 CSS 就能整体生效。

use std::cell::RefCell;
use std::collections::HashMap;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::subclass::prelude::*;
use gtk::{cairo, gdk, glib, graphene};
use serde_json::Value;

#[derive(Clone, Debug)]
pub enum Cmd {
    M(f64, f64),
    L(f64, f64),
    C(f64, f64, f64, f64, f64, f64),
    Q(f64, f64, f64, f64),
    Z,
}

#[derive(Clone, Debug, Default)]
pub struct Part {
    pub cmds: Vec<Cmd>,
    pub stroke: bool,
    pub fill: bool,
    pub color: Option<gdk::RGBA>,
    pub width: Option<f64>,
    /// 0~1，乘到颜色上
    pub opacity: f64,
    /// 虚线（24 视窗单位）
    pub dash: Vec<f64>,
}

#[derive(Clone, Debug, Default)]
pub struct IconDef {
    pub w: f64,
    pub h: f64,
    pub parts: Vec<Part>,
    pub color: Option<gdk::RGBA>,
}

thread_local! {
    static ICONS: RefCell<HashMap<String, Rc<IconDef>>> = RefCell::new(HashMap::new());
}

/// 解析路径命令数组：`[["M",x,y],["L",x,y],["C",x1,y1,x2,y2,x,y],["Q",x1,y1,x,y],["Z"]]`。
pub fn parse_cmds(v: &Value) -> Vec<Cmd> {
    let mut out = Vec::new();
    let Some(arr) = v.as_array() else { return out };
    for c in arr {
        let Some(a) = c.as_array() else { continue };
        let op = a.first().and_then(Value::as_str).unwrap_or("");
        let n = |i: usize| a.get(i).and_then(Value::as_f64).unwrap_or(0.0);
        match op {
            "M" => out.push(Cmd::M(n(1), n(2))),
            "L" => out.push(Cmd::L(n(1), n(2))),
            "C" => out.push(Cmd::C(n(1), n(2), n(3), n(4), n(5), n(6))),
            "Q" => out.push(Cmd::Q(n(1), n(2), n(3), n(4))),
            "Z" => out.push(Cmd::Z),
            _ => {}
        }
    }
    out
}

/// 在 cairo 上按命令建立路径（Q 换算成三次贝塞尔）。
pub fn build_path(cr: &cairo::Context, cmds: &[Cmd]) {
    let mut cur = (0.0, 0.0);
    for c in cmds {
        match *c {
            Cmd::M(x, y) => {
                cr.move_to(x, y);
                cur = (x, y);
            }
            Cmd::L(x, y) => {
                cr.line_to(x, y);
                cur = (x, y);
            }
            Cmd::C(a, b, c2, d, x, y) => {
                cr.curve_to(a, b, c2, d, x, y);
                cur = (x, y);
            }
            Cmd::Q(qx, qy, x, y) => {
                let c1 = (cur.0 + 2.0 / 3.0 * (qx - cur.0), cur.1 + 2.0 / 3.0 * (qy - cur.1));
                let c2 = (x + 2.0 / 3.0 * (qx - x), y + 2.0 / 3.0 * (qy - y));
                cr.curve_to(c1.0, c1.1, c2.0, c2.1, x, y);
                cur = (x, y);
            }
            Cmd::Z => cr.close_path(),
        }
    }
}

pub fn load(resp: &Value) {
    let mut map = HashMap::new();
    if let Some(obj) = resp.get("icons").and_then(Value::as_object) {
        for (name, v) in obj {
            let mut def = IconDef {
                w: v.get("w").and_then(Value::as_f64).unwrap_or(24.0),
                h: v.get("h").and_then(Value::as_f64).unwrap_or(24.0),
                parts: Vec::new(),
                color: v.get("color").and_then(Value::as_str).and_then(crate::core::palette::parse),
            };
            for p in v.get("parts").and_then(Value::as_array).into_iter().flatten() {
                def.parts.push(Part {
                    cmds: parse_cmds(p.get("d").unwrap_or(&Value::Null)),
                    stroke: p.get("stroke").and_then(Value::as_bool).unwrap_or(false),
                    fill: p.get("fill").and_then(Value::as_bool).unwrap_or(false),
                    color: p.get("color").and_then(Value::as_str).and_then(crate::core::palette::parse),
                    width: p.get("sw").or_else(|| p.get("width")).and_then(Value::as_f64),
                    opacity: p.get("opacity").and_then(Value::as_f64).filter(|o| *o > 0.0).unwrap_or(1.0).min(1.0),
                    dash: p.get("dash").and_then(Value::as_array).map(|a| a.iter().filter_map(Value::as_f64).collect()).unwrap_or_default(),
                });
            }
            map.insert(name.clone(), Rc::new(def));
        }
    }
    ICONS.with(|i| *i.borrow_mut() = map);
}

pub fn get(name: &str) -> Option<Rc<IconDef>> {
    ICONS.with(|i| {
        let i = i.borrow();
        i.get(name).or_else(|| i.get("page-empty")).cloned()
    })
}

pub fn has(name: &str) -> bool {
    ICONS.with(|i| i.borrow().contains_key(name))
}

/// 在 (x, y) 处画一个 size×size 的图标；描边与填充用 `fg`（彩色图标用它自己的颜色）。
pub fn draw(cr: &cairo::Context, name: &str, x: f64, y: f64, size: f64, fg: &gdk::RGBA) {
    let Some(def) = get(name) else { return };
    draw_def(cr, &def, x, y, size, fg);
}

pub fn draw_def(cr: &cairo::Context, def: &IconDef, x: f64, y: f64, size: f64, fg: &gdk::RGBA) {
    let _ = cr.save();
    let s = size / def.w.max(def.h).max(1.0);
    cr.translate(x + (size - def.w * s) / 2.0, y + (size - def.h * s) / 2.0);
    cr.scale(s, s);
    cr.set_line_cap(cairo::LineCap::Round);
    cr.set_line_join(cairo::LineJoin::Round);
    for p in &def.parts {
        let c = p.color.or(def.color).unwrap_or(*fg);
        cr.set_source_rgba(c.red() as f64, c.green() as f64, c.blue() as f64, c.alpha() as f64 * p.opacity);
        cr.set_dash(&p.dash, 0.0);
        cr.new_path();
        build_path(cr, &p.cmds);
        if p.fill {
            if p.stroke {
                let _ = cr.fill_preserve();
            } else {
                let _ = cr.fill();
            }
        }
        if p.stroke || (!p.fill && !p.stroke) {
            cr.set_line_width(p.width.unwrap_or(1.6));
            let _ = cr.stroke();
        }
    }
    let _ = cr.restore();
}

/// 已知的图标尺寸（CSS 类 `li<尺寸>`）。
pub const SIZES: [i32; 11] = [11, 12, 13, 14, 15, 16, 18, 20, 24, 28, 32];

/// 一个图标控件：GtkImage + IconPaintable，尺寸由 CSS 类决定（跟随程序内缩放）。
pub fn image(name: &str, size: i32) -> gtk::Image {
    let img = gtk::Image::from_paintable(Some(&IconPaintable::new(name)));
    let size = SIZES.iter().copied().min_by_key(|s| (s - size).abs()).unwrap_or(16);
    img.add_css_class(&format!("li{size}"));
    img.set_can_target(false);
    img
}

/// 更换图像里的图标。
pub fn set_image(img: &gtk::Image, name: &str) {
    img.set_paintable(Some(&IconPaintable::new(name)));
}

mod imp {
    use super::*;
    use std::cell::RefCell;

    #[derive(Default)]
    pub struct IconPaintable {
        pub name: RefCell<String>,
    }

    #[glib::object_subclass]
    impl ObjectSubclass for IconPaintable {
        const NAME: &'static str = "LemiIconPaintable";
        type Type = super::IconPaintable;
        type Interfaces = (gdk::Paintable, gtk::SymbolicPaintable);
    }

    impl ObjectImpl for IconPaintable {}

    impl IconPaintable {
        fn paint(&self, snapshot: &gdk::Snapshot, width: f64, height: f64, fg: &gdk::RGBA) {
            let Some(snap) = snapshot.downcast_ref::<gtk::Snapshot>() else { return };
            let Some(def) = super::get(&self.name.borrow()) else { return };
            let cr = snap.append_cairo(&graphene::Rect::new(0.0, 0.0, width as f32, height as f32));
            let size = width.min(height);
            super::draw_def(&cr, &def, (width - size) / 2.0, (height - size) / 2.0, size, fg);
        }
    }

    impl PaintableImpl for IconPaintable {
        fn snapshot(&self, snapshot: &gdk::Snapshot, width: f64, height: f64) {
            self.paint(snapshot, width, height, &crate::core::palette::color("text"));
        }

        fn flags(&self) -> gdk::PaintableFlags {
            gdk::PaintableFlags::SIZE | gdk::PaintableFlags::CONTENTS
        }
    }

    impl SymbolicPaintableImpl for IconPaintable {
        fn snapshot_symbolic(&self, snapshot: &gdk::Snapshot, width: f64, height: f64, colors: &[gdk::RGBA]) {
            let fg = colors.first().copied().unwrap_or_else(|| crate::core::palette::color("text"));
            self.paint(snapshot, width, height, &fg);
        }
    }
}

glib::wrapper! {
    pub struct IconPaintable(ObjectSubclass<imp::IconPaintable>) @implements gdk::Paintable, gtk::SymbolicPaintable;
}

impl IconPaintable {
    pub fn new(name: &str) -> Self {
        let o: Self = glib::Object::new();
        o.imp().name.replace(name.to_string());
        o
    }
}

/// cairo 的 ARGB32（本机字节序的 32 位整数，小端即 B G R A）转成网络字节序的 A R G B（StatusNotifierItem 用）。
fn surface_argb(mut surf: cairo::ImageSurface, size: i32) -> Option<Vec<u8>> {
    surf.flush();
    let stride = surf.stride() as usize;
    let data = surf.data().ok()?;
    let mut out = Vec::with_capacity((size * size * 4) as usize);
    for y in 0..size as usize {
        for x in 0..size as usize {
            let i = y * stride + x * 4;
            let px = u32::from_ne_bytes([data[i], data[i + 1], data[i + 2], data[i + 3]]);
            out.extend_from_slice(&px.to_be_bytes());
        }
    }
    Some(out)
}

/// 程序标志（主图标 scripts/brand/icon.svg：炭墨圆角底上一只柠檬黄水桶），托盘图标用。
pub fn brand_argb(size: i32) -> Option<Vec<u8>> {
    let surf = cairo::ImageSurface::create(cairo::Format::ARgb32, size, size).ok()?;
    {
        let cr = cairo::Context::new(&surf).ok()?;
        draw_brand(&cr, size as f64);
    }
    surface_argb(surf, size)
}

/// 在 size×size 的区域里画程序标志。
pub fn draw_brand(cr: &cairo::Context, size: f64) {
    let _ = cr.save();
    cr.scale(size / 64.0, size / 64.0);
    // brand:begin（scripts/brand/gen-brand.py 按主图标生成，不要手改）
    cr.set_source_rgb(31 as f64 / 255.0, 35 as f64 / 255.0, 40 as f64 / 255.0);
    rounded_rect(cr, 0.0, 0.0, 64.0, 64.0, 14.38);
    let _ = cr.fill();
    cr.set_source_rgb(255 as f64 / 255.0, 231 as f64 / 255.0, 60 as f64 / 255.0);
    cr.move_to(16.56, 21.94);
    cr.line_to(17.06, 20.65);
    cr.line_to(17.73, 19.40);
    cr.line_to(18.56, 18.22);
    cr.line_to(19.55, 17.12);
    cr.line_to(20.68, 16.10);
    cr.line_to(21.93, 15.19);
    cr.line_to(23.31, 14.39);
    cr.line_to(24.78, 13.71);
    cr.line_to(26.33, 13.16);
    cr.line_to(27.95, 12.75);
    cr.line_to(29.61, 12.47);
    cr.line_to(31.31, 12.34);
    cr.line_to(33.01, 12.35);
    cr.line_to(34.69, 12.51);
    cr.line_to(36.35, 12.81);
    cr.line_to(37.96, 13.25);
    cr.set_line_width(2.902);
    cr.set_line_cap(cairo::LineCap::Round);
    cr.set_line_join(cairo::LineJoin::Round);
    let _ = cr.stroke();
    cr.set_source_rgb(255 as f64 / 255.0, 231 as f64 / 255.0, 60 as f64 / 255.0);
    cr.move_to(41.35, 14.75);
    cr.line_to(42.39, 15.40);
    cr.line_to(43.40, 16.16);
    cr.line_to(44.36, 17.03);
    cr.line_to(45.19, 17.92);
    cr.line_to(45.92, 18.86);
    cr.line_to(46.53, 19.85);
    cr.line_to(47.02, 20.83);
    cr.line_to(47.44, 21.94);
    cr.set_line_width(2.902);
    cr.set_line_cap(cairo::LineCap::Round);
    cr.set_line_join(cairo::LineJoin::Round);
    let _ = cr.stroke();
    cr.set_source_rgb(31 as f64 / 255.0, 35 as f64 / 255.0, 40 as f64 / 255.0);
    cr.move_to(47.91, 21.25);
    cr.line_to(48.50, 21.30);
    cr.line_to(49.07, 21.43);
    cr.line_to(49.62, 21.66);
    cr.line_to(50.12, 21.97);
    cr.line_to(50.57, 22.35);
    cr.line_to(50.95, 22.80);
    cr.line_to(51.26, 23.30);
    cr.line_to(51.49, 23.85);
    cr.line_to(51.63, 24.42);
    cr.line_to(51.67, 25.01);
    cr.line_to(51.63, 26.14);
    cr.line_to(51.49, 26.71);
    cr.line_to(51.26, 27.26);
    cr.line_to(50.95, 27.76);
    cr.line_to(50.57, 28.21);
    cr.line_to(50.12, 28.59);
    cr.line_to(49.62, 28.90);
    cr.line_to(49.07, 29.13);
    cr.line_to(48.50, 29.27);
    cr.line_to(47.91, 29.31);
    cr.line_to(16.09, 29.31);
    cr.line_to(15.50, 29.27);
    cr.line_to(14.93, 29.13);
    cr.line_to(14.38, 28.90);
    cr.line_to(13.88, 28.59);
    cr.line_to(13.43, 28.21);
    cr.line_to(13.05, 27.76);
    cr.line_to(12.74, 27.26);
    cr.line_to(12.51, 26.71);
    cr.line_to(12.37, 26.14);
    cr.line_to(12.33, 25.55);
    cr.line_to(12.37, 24.42);
    cr.line_to(12.51, 23.85);
    cr.line_to(12.74, 23.30);
    cr.line_to(13.05, 22.80);
    cr.line_to(13.43, 22.35);
    cr.line_to(13.88, 21.97);
    cr.line_to(14.38, 21.66);
    cr.line_to(14.93, 21.43);
    cr.line_to(15.50, 21.30);
    cr.line_to(16.09, 21.25);
    cr.close_path();
    let _ = cr.fill();
    cr.set_source_rgb(255 as f64 / 255.0, 231 as f64 / 255.0, 60 as f64 / 255.0);
    cr.move_to(47.91, 23.40);
    cr.line_to(48.41, 23.48);
    cr.line_to(48.64, 23.58);
    cr.line_to(49.05, 23.87);
    cr.line_to(49.35, 24.28);
    cr.line_to(49.44, 24.51);
    cr.line_to(49.52, 25.01);
    cr.line_to(49.50, 25.80);
    cr.line_to(49.44, 26.05);
    cr.line_to(49.21, 26.50);
    cr.line_to(49.05, 26.69);
    cr.line_to(48.64, 26.99);
    cr.line_to(48.41, 27.08);
    cr.line_to(47.91, 27.16);
    cr.line_to(16.09, 27.16);
    cr.line_to(15.59, 27.08);
    cr.line_to(15.36, 26.99);
    cr.line_to(14.95, 26.69);
    cr.line_to(14.65, 26.28);
    cr.line_to(14.56, 26.05);
    cr.line_to(14.48, 25.55);
    cr.line_to(14.50, 24.76);
    cr.line_to(14.56, 24.51);
    cr.line_to(14.79, 24.06);
    cr.line_to(14.95, 23.87);
    cr.line_to(15.36, 23.58);
    cr.line_to(15.59, 23.48);
    cr.line_to(16.09, 23.40);
    cr.close_path();
    let _ = cr.fill();
    cr.set_source_rgb(255 as f64 / 255.0, 231 as f64 / 255.0, 60 as f64 / 255.0);
    cr.move_to(16.41, 29.31);
    cr.line_to(47.59, 29.31);
    cr.line_to(44.30, 49.36);
    cr.line_to(44.08, 50.02);
    cr.line_to(43.76, 50.55);
    cr.line_to(43.56, 50.76);
    cr.line_to(43.07, 51.09);
    cr.line_to(42.48, 51.28);
    cr.line_to(41.78, 51.35);
    cr.line_to(22.22, 51.35);
    cr.line_to(21.52, 51.28);
    cr.line_to(21.21, 51.20);
    cr.line_to(20.67, 50.94);
    cr.line_to(20.44, 50.76);
    cr.line_to(20.07, 50.30);
    cr.line_to(19.70, 49.36);
    cr.close_path();
    let _ = cr.fill_preserve();
    cr.set_line_width(1.075);
    cr.set_line_join(cairo::LineJoin::Round);
    let _ = cr.stroke();
    cr.set_source_rgb(31 as f64 / 255.0, 35 as f64 / 255.0, 40 as f64 / 255.0);
    cr.move_to(41.89, 39.63);
    cr.line_to(41.87, 40.28);
    cr.line_to(41.70, 41.56);
    cr.line_to(41.55, 42.19);
    cr.line_to(41.14, 43.42);
    cr.line_to(40.87, 44.01);
    cr.line_to(40.22, 45.13);
    cr.line_to(39.85, 45.65);
    cr.line_to(38.99, 46.63);
    cr.line_to(38.52, 47.07);
    cr.line_to(37.49, 47.86);
    cr.line_to(36.94, 48.20);
    cr.line_to(35.78, 48.77);
    cr.line_to(35.18, 49.00);
    cr.line_to(33.93, 49.33);
    cr.line_to(33.29, 49.44);
    cr.line_to(32.00, 49.52);
    cr.line_to(31.35, 49.50);
    cr.line_to(30.07, 49.33);
    cr.line_to(29.44, 49.19);
    cr.line_to(28.22, 48.77);
    cr.line_to(27.63, 48.50);
    cr.line_to(26.51, 47.86);
    cr.line_to(25.48, 47.07);
    cr.line_to(25.01, 46.63);
    cr.line_to(24.15, 45.65);
    cr.line_to(23.78, 45.13);
    cr.line_to(23.44, 44.58);
    cr.line_to(22.86, 43.42);
    cr.line_to(22.63, 42.81);
    cr.line_to(22.30, 41.56);
    cr.line_to(22.19, 40.92);
    cr.line_to(22.11, 39.63);
    cr.line_to(22.13, 38.99);
    cr.line_to(22.30, 37.70);
    cr.line_to(22.45, 37.07);
    cr.line_to(22.86, 35.85);
    cr.line_to(23.13, 35.26);
    cr.line_to(23.78, 34.14);
    cr.line_to(24.15, 33.61);
    cr.line_to(25.01, 32.64);
    cr.line_to(25.48, 32.20);
    cr.line_to(26.51, 31.41);
    cr.line_to(27.05, 31.07);
    cr.line_to(28.22, 30.50);
    cr.line_to(28.82, 30.27);
    cr.line_to(30.07, 29.93);
    cr.line_to(30.71, 29.83);
    cr.line_to(32.00, 29.74);
    cr.line_to(32.65, 29.76);
    cr.line_to(33.93, 29.93);
    cr.line_to(34.56, 30.08);
    cr.line_to(35.78, 30.50);
    cr.line_to(36.37, 30.76);
    cr.line_to(37.49, 31.41);
    cr.line_to(38.02, 31.79);
    cr.line_to(38.99, 32.64);
    cr.line_to(39.44, 33.11);
    cr.line_to(40.22, 34.14);
    cr.line_to(40.56, 34.69);
    cr.line_to(41.14, 35.85);
    cr.line_to(41.37, 36.45);
    cr.line_to(41.70, 37.70);
    cr.line_to(41.81, 38.34);
    cr.close_path();
    let _ = cr.fill();
    cr.set_source_rgb(255 as f64 / 255.0, 231 as f64 / 255.0, 60 as f64 / 255.0);
    cr.move_to(33.31, 37.36);
    cr.line_to(33.31, 32.33);
    cr.line_to(34.51, 32.65);
    cr.line_to(35.78, 33.25);
    cr.line_to(36.73, 33.92);
    cr.line_to(37.67, 34.85);
    cr.close_path();
    let _ = cr.fill_preserve();
    cr.set_line_width(1.290);
    cr.set_line_join(cairo::LineJoin::Round);
    let _ = cr.stroke();
    cr.set_source_rgb(90 as f64 / 255.0, 217 as f64 / 255.0, 76 as f64 / 255.0);
    cr.move_to(39.42, 39.63);
    cr.line_to(39.29, 41.02);
    cr.line_to(38.98, 42.15);
    cr.line_to(34.62, 39.63);
    cr.line_to(38.98, 37.12);
    cr.line_to(39.29, 38.24);
    cr.close_path();
    let _ = cr.fill_preserve();
    cr.set_line_width(1.290);
    cr.set_line_join(cairo::LineJoin::Round);
    let _ = cr.stroke();
    cr.set_source_rgb(255 as f64 / 255.0, 231 as f64 / 255.0, 60 as f64 / 255.0);
    cr.move_to(37.67, 44.42);
    cr.line_to(36.73, 45.35);
    cr.line_to(35.78, 46.02);
    cr.line_to(34.51, 46.61);
    cr.line_to(33.31, 46.93);
    cr.line_to(33.31, 41.90);
    cr.close_path();
    let _ = cr.fill_preserve();
    cr.set_line_width(1.290);
    cr.set_line_join(cairo::LineJoin::Round);
    let _ = cr.stroke();
    cr.set_source_rgb(255 as f64 / 255.0, 231 as f64 / 255.0, 60 as f64 / 255.0);
    cr.move_to(30.69, 46.93);
    cr.line_to(29.49, 46.61);
    cr.line_to(28.22, 46.02);
    cr.line_to(27.27, 45.35);
    cr.line_to(26.33, 44.42);
    cr.line_to(30.69, 41.90);
    cr.close_path();
    let _ = cr.fill_preserve();
    cr.set_line_width(1.290);
    cr.set_line_join(cairo::LineJoin::Round);
    let _ = cr.stroke();
    cr.set_source_rgb(255 as f64 / 255.0, 231 as f64 / 255.0, 60 as f64 / 255.0);
    cr.move_to(25.02, 42.15);
    cr.line_to(24.71, 41.02);
    cr.line_to(24.58, 39.63);
    cr.line_to(24.71, 38.24);
    cr.line_to(25.02, 37.12);
    cr.line_to(29.38, 39.63);
    cr.close_path();
    let _ = cr.fill_preserve();
    cr.set_line_width(1.290);
    cr.set_line_join(cairo::LineJoin::Round);
    let _ = cr.stroke();
    cr.set_source_rgb(255 as f64 / 255.0, 231 as f64 / 255.0, 60 as f64 / 255.0);
    cr.move_to(30.69, 37.36);
    cr.line_to(26.33, 34.85);
    cr.line_to(27.27, 33.92);
    cr.line_to(28.22, 33.25);
    cr.line_to(29.49, 32.65);
    cr.line_to(30.69, 32.33);
    cr.close_path();
    let _ = cr.fill_preserve();
    cr.set_line_width(1.290);
    cr.set_line_join(cairo::LineJoin::Round);
    let _ = cr.stroke();
    // brand:end
    let _ = cr.restore();
}

pub fn rounded_rect(cr: &cairo::Context, x: f64, y: f64, w: f64, h: f64, r: f64) {
    let r = r.min(w / 2.0).min(h / 2.0).max(0.0);
    cr.new_sub_path();
    cr.arc(x + w - r, y + r, r, -std::f64::consts::FRAC_PI_2, 0.0);
    cr.arc(x + w - r, y + h - r, r, 0.0, std::f64::consts::FRAC_PI_2);
    cr.arc(x + r, y + h - r, r, std::f64::consts::FRAC_PI_2, std::f64::consts::PI);
    cr.arc(x + r, y + r, r, std::f64::consts::PI, 1.5 * std::f64::consts::PI);
    cr.close_path();
}
