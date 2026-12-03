//! 界面字体度量（docs/desktop.md §4.3 `metrics`）：核心排版图表、Mermaid、ER、Markdown 表格时用它测文字宽度。
//! 用 Pango 按界面字体实测 95 个 ASCII 字符、CJK 字与等宽字的宽度；单位是逻辑像素。
//! 绘制指令里的文字也按同一个字体族与像素字号画，保证与核心的排版一致。

use std::cell::RefCell;

use gtk::pango;
use gtk::prelude::*;
use serde_json::{json, Value};

#[derive(Clone, Debug)]
pub struct Fonts {
    /// 界面字体族
    pub family: String,
    /// 界面字号（逻辑像素）
    pub size_px: f64,
    pub mono_family: String,
}

thread_local! {
    static FONTS: RefCell<Fonts> = RefCell::new(Fonts { family: "Sans".into(), size_px: 13.0, mono_family: "Monospace".into() });
}

pub fn fonts() -> Fonts {
    FONTS.with(|f| f.borrow().clone())
}

/// 当前 GTK 设置里的界面字体与分辨率（已含程序内缩放）。
fn system_font() -> (pango::FontDescription, f64) {
    let settings = gtk::Settings::default();
    let name = settings.as_ref().and_then(|s| s.gtk_font_name()).map(|s| s.to_string()).unwrap_or_else(|| "Sans 10".into());
    let dpi_raw = settings.as_ref().map(|s| s.gtk_xft_dpi()).unwrap_or(-1);
    let dpi = if dpi_raw > 0 { dpi_raw as f64 / 1024.0 } else { 96.0 };
    (pango::FontDescription::from_string(&name), dpi)
}

fn px_of(desc: &pango::FontDescription, dpi: f64) -> f64 {
    let s = desc.size() as f64 / pango::SCALE as f64;
    if s <= 0.0 {
        return 13.0;
    }
    if desc.is_size_absolute() {
        s
    } else {
        s * dpi / 72.0
    }
}

/// 测量并返回 `metrics`（同时记住字体，供绘制指令使用）。
pub fn measure() -> Value {
    let (desc, dpi) = system_font();
    let px = px_of(&desc, dpi);
    let family = desc.family().map(|f| f.to_string()).unwrap_or_else(|| "Sans".into());
    let mono_family = "Monospace".to_string();

    let fm = pangocairo::FontMap::default();
    let ctx = fm.create_context();
    let mut d = pango::FontDescription::new();
    d.set_family(&family);
    d.set_absolute_size(px * pango::SCALE as f64);
    let layout = pango::Layout::new(&ctx);
    layout.set_font_description(Some(&d));

    let width_of = |layout: &pango::Layout, s: &str| -> f64 {
        layout.set_text(s);
        let (_, logical) = layout.extents();
        logical.width() as f64 / pango::SCALE as f64
    };

    let mut ascii = Vec::with_capacity(95);
    for c in 32u8..=126 {
        let s = (c as char).to_string();
        ascii.push(round2(width_of(&layout, &s)));
    }
    let cjk = round2(width_of(&layout, "中"));
    let lower: f64 = (b'a'..=b'z').map(|c| ascii[(c - 32) as usize]).sum::<f64>() / 26.0;
    layout.set_text("Ag中");
    let (_, logical) = layout.extents();
    let line_height = logical.height() as f64 / pango::SCALE as f64;
    let fmx = ctx.metrics(Some(&d), None);
    let ascent = fmx.ascent() as f64 / pango::SCALE as f64;
    let descent = fmx.descent() as f64 / pango::SCALE as f64;

    let mut md = pango::FontDescription::new();
    md.set_family(&mono_family);
    md.set_absolute_size(px * pango::SCALE as f64);
    layout.set_font_description(Some(&md));
    let mono_char = round2(width_of(&layout, "0"));

    FONTS.with(|f| *f.borrow_mut() = Fonts { family: family.clone(), size_px: px, mono_family: mono_family.clone() });

    json!({
        "font": family,
        "size": round2(px),
        "line_height": round2(line_height),
        "ascent": round2(ascent),
        "descent": round2(descent),
        "ascii": ascii,
        "cjk": cjk,
        "default": round2(lower),
        "mono": {"font": mono_family, "char": mono_char},
    })
}

fn round2(v: f64) -> f64 {
    (v * 100.0).round() / 100.0
}
