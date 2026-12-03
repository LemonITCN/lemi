//! 通用宿主自己的少量样式（JSON 树的行、动作预览的提示行、结构页的分区栏）。颜色取核心颜色表，主题或缩放变化时重新生成。
//! 第一次用到这些部件时装载（驱动负责人的页面用到 JSON 部件时也会自动装上）。

use std::cell::RefCell;

use gtk::gdk;

use crate::app::theme;
use crate::core::palette;

thread_local! {
    static PROVIDER: RefCell<Option<gtk::CssProvider>> = const { RefCell::new(None) };
}

fn css() -> String {
    let border = palette::css("border");
    let text2 = palette::css("text_secondary");
    let warning = palette::css("warning");
    let accent = palette::css("accent");
    let bg_alt = palette::css("bg_alt");
    let hover = palette::try_color("bg_hover").map(|c| palette::to_css(&c)).unwrap_or_else(|| "alpha(currentColor, 0.05)".into());
    format!(
        r#"
listview.lemi-jsontree {{ background: transparent; font-family: monospace; }}
listview.lemi-jsontree > row {{ padding: 0; min-height: 22px; border-radius: 0; }}
listview.lemi-jsontree > row:hover {{ background: {hover}; }}
listview.lemi-jsontree > row:selected {{ background: {hover}; color: inherit; }}
.lemi-json-size {{ color: {text2}; font-size: 0.86em; }}
.lemi-json-more {{ color: {accent}; font-family: sans-serif; font-size: 0.92em; }}
.lemi-jsonbar {{ padding: 4px 8px 4px 10px; border-bottom: 1px solid {border}; }}
.lemi-warn-line {{ color: {warning}; }}
.lemi-host-subbar {{ padding: 6px 12px; border-bottom: 1px solid {border}; background: {bg_alt}; }}
.lemi-host-caption {{ color: {text2}; font-size: 0.92em; }}
.lemi-host-kv-key {{ color: {text2}; }}
.lemi-docview-bar {{ padding: 4px 8px; border-bottom: 1px solid {border}; }}
.lemi-keybar {{ padding: 4px 12px; border-bottom: 1px solid {border}; background: {bg_alt}; font-size: 0.92em; }}
"#
    )
}

/// 装载（只装一次；主题变化时重新生成）。
pub fn ensure() {
    let first = PROVIDER.with(|p| p.borrow().is_none());
    if !first {
        return;
    }
    let Some(display) = gdk::Display::default() else { return };
    let provider = gtk::CssProvider::new();
    provider.load_from_data(&css());
    gtk::style_context_add_provider_for_display(&display, &provider, gtk::STYLE_PROVIDER_PRIORITY_APPLICATION + 1);
    PROVIDER.with(|p| *p.borrow_mut() = Some(provider));
    theme::on_change(|| {
        PROVIDER.with(|p| {
            if let Some(p) = p.borrow().as_ref() {
                p.load_from_data(&css());
            }
        });
        true
    });
}
