//! Redis 键视图、对话框与监控面板自己的少量样式（TTL 胶囊、键信息、子工具栏、消费组侧栏、JSON 树、慢日志条目）。
//! 颜色取核心颜色表，主题或缩放变化时重新生成；第一次打开这些页面时装载。

use std::cell::RefCell;

use gtk::gdk;

use crate::app::theme;
use crate::core::palette;

thread_local! {
    static PROVIDER: RefCell<Option<gtk::CssProvider>> = const { RefCell::new(None) };
}

fn color_or(key: &str, fallback: &str) -> String {
    palette::try_color(key).map(|c| palette::to_css(&c)).unwrap_or_else(|| palette::css(fallback))
}

fn css() -> String {
    let border = palette::css("border");
    let text2 = palette::css("text_secondary");
    let accent = palette::css("accent");
    let warning = palette::css("warning");
    let bg_alt = palette::css("bg_alt");
    let hover = palette::try_color("bg_hover").map(|c| palette::to_css(&c)).unwrap_or_else(|| "alpha(currentColor, 0.05)".into());
    let wsoft = palette::try_color("warning_soft").map(|c| palette::to_css(&c)).unwrap_or_else(|| palette::to_css(&palette::with_alpha(&palette::color("warning"), 0.12)));
    let soft = palette::to_css(&palette::with_alpha(&palette::color("accent"), 0.14));
    let field = color_or("syntax.field", "accent");
    let string = color_or("syntax.string", "success");
    let number = color_or("syntax.number", "warning");
    format!(
        r#"
button.lemi-rd-ttl {{ border: 1px solid {border}; border-radius: 12px; padding: 0 8px; min-height: 22px; background: none; box-shadow: none; }}
button.lemi-rd-ttl:hover {{ border-color: {accent}; }}
button.lemi-rd-ttl:disabled {{ opacity: 1; }}
button.lemi-rd-ttl label {{ font-family: monospace; font-size: 0.92em; color: {text2}; }}
.lemi-rd-keyname {{ font-family: monospace; font-weight: bold; }}
.lemi-rd-fact {{ font-size: 0.92em; }}
.lemi-rd-fact .lemi-rd-fact-k {{ color: {text2}; }}
.lemi-rd-fact .lemi-rd-fact-v {{ font-family: monospace; }}
.lemi-rd-sub {{ padding: 3px 6px; border-bottom: 1px solid {border}; }}
.lemi-rd-sub button {{ min-height: 24px; min-width: 24px; padding: 2px 6px; }}
.lemi-rd-filter {{ border: 1px solid {border}; border-radius: 6px; margin-left: 6px; }}
.lemi-rd-filter entry {{ border: none; box-shadow: none; background: none; min-height: 24px; }}
.lemi-rd-filter .lemi-rd-filter-kw {{ color: {text2}; font-size: 0.88em; padding: 0 8px; border-right: 1px solid {border}; background: {bg_alt}; border-radius: 6px 0 0 6px; }}
.lemi-rd-bar {{ padding: 4px 8px 4px 10px; border-bottom: 1px solid {border}; }}
.lemi-rd-foot {{ padding: 6px 12px; border-top: 1px solid {border}; background: {bg_alt}; }}
.lemi-rd-partial {{ padding: 6px 12px; border-bottom: 1px solid {border}; background: {wsoft}; }}
.lemi-rd-partial label {{ color: {warning}; }}
.lemi-rd-jerr {{ padding: 4px 12px; border-top: 1px solid {border}; font-family: monospace; font-size: 0.9em; }}
textview.lemi-rd-text {{ font-family: monospace; }}
textview.lemi-rd-text text {{ background: @theme_base_color; }}
.lemi-rd-image {{ background: {bg_alt}; }}
.lemi-rd-groups {{ background: {bg_alt}; border-left: 1px solid {border}; }}
.lemi-rd-groups-head {{ padding: 6px 6px 6px 12px; border-bottom: 1px solid {border}; }}
.lemi-rd-group {{ padding: 6px 8px 8px 8px; border-bottom: 1px solid {border}; }}
.lemi-rd-group-name {{ font-family: monospace; font-weight: 600; }}
.lemi-rd-group-k {{ color: {text2}; font-size: 0.82em; }}
.lemi-rd-group-v {{ font-size: 0.92em; }}
.lemi-rd-consumer {{ font-size: 0.9em; }}
.lemi-rj-list {{ background: @theme_base_color; }}
.lemi-rj-list row {{ padding: 0; min-height: 26px; }}
.lemi-rj-list row:hover {{ background: {hover}; }}
.lemi-rj-row {{ font-family: monospace; padding-right: 8px; min-height: 26px; }}
.lemi-rj-tools {{ opacity: 0; }}
.lemi-rj-list row:hover .lemi-rj-tools {{ opacity: 1; }}
.lemi-rj-tools button {{ min-height: 20px; min-width: 20px; padding: 0 2px; }}
.lemi-rj-tools dropdown button {{ min-height: 20px; padding: 0 4px; font-size: 0.85em; }}
.lemi-rj-key {{ color: {field}; }}
.lemi-rj-idx {{ color: {text2}; }}
.lemi-rj-colon {{ color: {text2}; }}
.lemi-rj-string {{ color: {string}; }}
.lemi-rj-number {{ color: {number}; }}
.lemi-rj-null, .lemi-rj-object, .lemi-rj-array {{ color: {text2}; }}
.lemi-rj-row entry {{ min-height: 22px; padding: 0 6px; font-family: monospace; }}
.lemi-rj-row dropdown button {{ min-height: 20px; padding: 0 4px; }}
button.lemi-rj-tw {{ min-height: 16px; min-width: 16px; padding: 0; margin: 0; }}
.lemi-rd-pairs entry {{ font-family: monospace; }}
.lemi-rd-count {{ font-weight: bold; }}
.lemi-rd-count.warn {{ color: {warning}; }}
.lemi-rd-count.danger {{ color: {danger}; }}
.lemi-rd-slow-list {{ background: @theme_base_color; }}
.lemi-rd-slow-list row {{ padding: 7px 12px; border-bottom: 1px solid {border}; }}
.lemi-rd-slow-list row:hover {{ background: {hover}; }}
.lemi-rd-dur {{ font-weight: bold; color: {warning}; }}
.lemi-rd-cmd {{ font-family: monospace; font-size: 0.92em; }}
.lemi-rd-state {{ font-weight: bold; }}
.lemi-rd-state.running {{ color: {accent}; }}
.lemi-rd-state.error, .lemi-rd-state.canceled {{ color: {warning}; }}
.lemi-rd-type-card {{ border: 1px solid {border}; border-radius: 8px; padding: 8px 10px; }}
.lemi-rd-opt-label {{ color: {text2}; font-size: 0.88em; }}
.lemi-rd-link {{ color: {accent}; }}
.lemi-rd-placeholder {{ color: alpha({text2}, 0.75); font-family: monospace; }}
.lemi-rd-soft {{ background: {soft}; }}
"#,
        danger = palette::css("danger"),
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
