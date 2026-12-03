//! 二维码位图（docs/desktop.md §4.4 `QR`）：核心给出 `{size, bits}`，按行从左到右、从上到下每格一位（1 为黑，
//! 每个字节高位在前），这里照位图画，不需要二维码库。四周留 4 格空白（扫码需要）。

use gtk::glib;
use gtk::prelude::*;
use serde_json::Value;

pub fn widget(qr: &Value, px: i32) -> gtk::DrawingArea {
    let size = qr.get("size").and_then(Value::as_u64).unwrap_or(0) as usize;
    let bits = qr.get("bits").and_then(Value::as_str).map(glib::base64_decode).unwrap_or_default();
    let area = gtk::DrawingArea::new();
    area.set_content_width(px);
    area.set_content_height(px);
    area.set_halign(gtk::Align::Center);
    area.set_draw_func(move |_, cr, w, h| {
        cr.set_source_rgb(1.0, 1.0, 1.0);
        let _ = cr.paint();
        if size == 0 {
            return;
        }
        let total = (size + 8) as f64;
        let cell = (w.min(h) as f64 / total).floor().max(1.0);
        let ox = ((w as f64 - cell * total) / 2.0).floor() + cell * 4.0;
        let oy = ((h as f64 - cell * total) / 2.0).floor() + cell * 4.0;
        cr.set_source_rgb(0.0, 0.0, 0.0);
        for y in 0..size {
            for x in 0..size {
                let i = y * size + x;
                let on = bits.get(i / 8).map(|b| (b >> (7 - (i % 8))) & 1 == 1).unwrap_or(false);
                if on {
                    cr.rectangle(ox + x as f64 * cell, oy + y as f64 * cell, cell, cell);
                }
            }
        }
        let _ = cr.fill();
    });
    area
}
