//! 颜色表（docs/desktop.md §8.3）：状态色一律取核心的 `core.palette`，保证三端一致。
//! 接受扁平键（`syntax.keyword`）或嵌套对象（`{"syntax": {"keyword": ...}}`），统一按点号展平。

use std::cell::RefCell;
use std::collections::HashMap;

use gtk::gdk;
use serde_json::Value;

thread_local! {
    static COLORS: RefCell<HashMap<String, gdk::RGBA>> = RefCell::new(HashMap::new());
    static SERIES: RefCell<Vec<gdk::RGBA>> = const { RefCell::new(Vec::new()) };
    static RAW: RefCell<HashMap<String, String>> = RefCell::new(HashMap::new());
    static LISTS: RefCell<HashMap<String, Vec<String>>> = RefCell::new(HashMap::new());
}

/// 解析 `#rgb`、`#rrggbb`、`#rrggbbaa`。
pub fn parse(s: &str) -> Option<gdk::RGBA> {
    let h = s.trim().strip_prefix('#')?;
    let hex = |i: usize, n: usize| -> Option<f32> {
        let v = u8::from_str_radix(h.get(i..i + n)?, 16).ok()?;
        Some(if n == 1 { (v * 17) as f32 / 255.0 } else { v as f32 / 255.0 })
    };
    match h.len() {
        3 => Some(gdk::RGBA::new(hex(0, 1)?, hex(1, 1)?, hex(2, 1)?, 1.0)),
        6 => Some(gdk::RGBA::new(hex(0, 2)?, hex(2, 2)?, hex(4, 2)?, 1.0)),
        8 => Some(gdk::RGBA::new(hex(0, 2)?, hex(2, 2)?, hex(4, 2)?, hex(6, 2)?)),
        _ => gdk::RGBA::parse(s).ok(),
    }
}

pub fn load(v: &Value) {
    let mut map = HashMap::new();
    let mut raw = HashMap::new();
    let mut series = Vec::new();
    let mut lists = HashMap::new();
    // 有的实现把颜色放在 colors 字段里
    let root = v.get("colors").unwrap_or(v);
    walk("", root, &mut map, &mut raw, &mut series, &mut lists);
    COLORS.with(|c| *c.borrow_mut() = map);
    RAW.with(|c| *c.borrow_mut() = raw);
    SERIES.with(|c| *c.borrow_mut() = series);
    LISTS.with(|c| *c.borrow_mut() = lists);
}

fn walk(prefix: &str, v: &Value, map: &mut HashMap<String, gdk::RGBA>, raw: &mut HashMap<String, String>, series: &mut Vec<gdk::RGBA>, lists: &mut HashMap<String, Vec<String>>) {
    match v {
        Value::Object(m) => {
            for (k, x) in m {
                let key = if prefix.is_empty() { k.clone() } else { format!("{prefix}.{k}") };
                walk(&key, x, map, raw, series, lists);
            }
        }
        Value::String(s) => {
            if let Some(c) = parse(s) {
                map.insert(prefix.to_string(), c);
                raw.insert(prefix.to_string(), s.clone());
            }
        }
        Value::Array(a) => {
            let items: Vec<String> = a.iter().filter_map(|x| x.as_str().map(String::from)).collect();
            if prefix == "chart.series" {
                series.extend(items.iter().filter_map(|x| parse(x)));
            }
            lists.insert(prefix.to_string(), items);
        }
        _ => {}
    }
}

/// 颜色列表的原文（例如 `chart.monitor` 的两色、`chart.series`），组装图表 option 的 `color` 用。
pub fn list(key: &str) -> Vec<String> {
    LISTS.with(|c| c.borrow().get(key).cloned()).unwrap_or_default()
}

/// 单个颜色的原文（`#rrggbb` / `#rrggbbaa`），放进图表 option 等 JSON 用。
pub fn hex(key: &str) -> String {
    RAW.with(|c| c.borrow().get(key).cloned()).unwrap_or_else(|| {
        let c = color(key);
        format!("#{:02x}{:02x}{:02x}{:02x}", (c.red() * 255.0).round() as u8, (c.green() * 255.0).round() as u8, (c.blue() * 255.0).round() as u8, (c.alpha() * 255.0).round() as u8)
    })
}

/// 取颜色；没有时用给定的兜底（只在核心尚未下发时出现）。
pub fn color(key: &str) -> gdk::RGBA {
    COLORS.with(|c| c.borrow().get(key).copied()).unwrap_or_else(|| fallback(key))
}

pub fn try_color(key: &str) -> Option<gdk::RGBA> {
    COLORS.with(|c| c.borrow().get(key).copied())
}

/// CSS 里直接用的颜色文本。
pub fn css(key: &str) -> String {
    to_css(&color(key))
}

pub fn to_css(c: &gdk::RGBA) -> String {
    format!(
        "rgba({},{},{},{:.3})",
        (c.red() * 255.0).round() as u8,
        (c.green() * 255.0).round() as u8,
        (c.blue() * 255.0).round() as u8,
        c.alpha()
    )
}

pub fn with_alpha(c: &gdk::RGBA, a: f32) -> gdk::RGBA {
    gdk::RGBA::new(c.red(), c.green(), c.blue(), a)
}

/// 中性的兜底色（核心未下发调色板时界面也能画出来，不至于全黑）。
fn fallback(key: &str) -> gdk::RGBA {
    let dark = crate::app::theme::is_dark();
    let hex = match key {
        "accent" => "#7fb800",
        "danger" | "prod_border" | "grid_deleted" => "#d44c47",
        "warning" | "grid_modified" => "#cb912f",
        "success" | "grid_inserted" => "#448361",
        "info" => "#337ea9",
        "text" => {
            if dark {
                "#e6e6e6"
            } else {
                "#1f2328"
            }
        }
        "text_secondary" | "grid_null" => "#8a8f98",
        "border" => {
            if dark {
                "#3a3d41"
            } else {
                "#e2e4e8"
            }
        }
        "bg" => {
            if dark {
                "#1e1f22"
            } else {
                "#ffffff"
            }
        }
        "bg_alt" => {
            if dark {
                "#26282b"
            } else {
                "#f6f7f9"
            }
        }
        "selection" => "#7fb80040",
        _ => "#8a8f98",
    };
    parse(hex).unwrap_or(gdk::RGBA::BLACK)
}
