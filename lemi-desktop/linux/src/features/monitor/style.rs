//! 监控与账号页自己的少量样式（数字卡片的大字、键值行的分隔线、账号列表行）。颜色取核心颜色表，
//! 主题或缩放变化时重新生成。只在第一次打开这两类页面时装载。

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
    let hover = palette::try_color("bg_hover").map(|c| palette::to_css(&c)).unwrap_or_else(|| "alpha(currentColor, 0.06)".into());
    let accent_soft = palette::to_css(&palette::with_alpha(&palette::color("accent"), 0.14));
    let warning = palette::css("warning");
    format!(
        r#"
.lemi-metric-big {{ font-size: 1.55em; font-weight: 600; }}
.lemi-metric-mid {{ font-size: 1.12em; font-weight: 600; }}
.lemi-kv-row {{ padding: 5px 2px; border-bottom: 1px solid {border}; min-height: 20px; }}
.lemi-kv-row.last {{ border-bottom-color: transparent; }}
flowbox.lemi-card-grid > flowboxchild {{ padding: 0; background: none; }}
.lemi-monitor-title {{ font-weight: bold; }}
.lemi-monitor-kind {{ color: {text2}; font-size: 0.92em; }}
.lemi-acct-list row {{ padding: 4px 8px; border-radius: 6px; margin: 1px 6px; }}
.lemi-acct-list row:hover {{ background: {hover}; }}
.lemi-acct-list row:selected {{ background: {accent_soft}; color: inherit; }}
.lemi-acct-list {{ background: transparent; }}
.lemi-acct-foot {{ padding: 6px 14px; border-top: 1px solid {border}; }}
.lemi-acct-head {{ padding: 12px 16px; border-bottom: 1px solid {border}; }}
.lemi-acct-name {{ font-weight: 600; font-size: 1.05em; }}
.lemi-prop {{ padding: 5px 0; border-bottom: 1px solid {border}; }}
.lemi-priv-group {{ color: {text2}; font-size: 0.88em; font-weight: 600; margin-top: 4px; }}
button.lemi-row-more {{ min-height: 20px; min-width: 20px; padding: 0 2px; margin: 0; }}
menubutton.lemi-warn-tip > button {{ color: {warning}; }}
menubutton.lemi-warn-tip > button:hover {{ color: {warning}; }}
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
