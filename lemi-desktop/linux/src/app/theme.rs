//! 深浅色、程序内缩放与应用样式。
//!
//! - 深浅色：设置为「跟随系统」时读桌面门户 `org.freedesktop.appearance color-scheme`（并监听变化）；
//!   门户不可用时看 GTK 设置（`gtk-application-prefer-dark-theme`、主题名带 dark）。强制浅色 / 深色直接设置
//!   `gtk-application-prefer-dark-theme`。
//! - 程序内缩放（67%–200%，§9.4）：按比例改本程序的 `gtk-xft-dpi`，所有文字随之放大；图标尺寸由 CSS 类
//!   `li<尺寸>` 控制，重新生成样式即可整体生效。缩放或深浅色变化后重新测字体度量并通知核心（`core.set_theme`）。
//! - 状态色一律取核心颜色表，生成一份应用级 CSS。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gdk, gio, glib};

use crate::core::palette::{self, css};

thread_local! {
    static DARK: Cell<bool> = const { Cell::new(false) };
    static MODE: RefCell<String> = RefCell::new(String::from("system"));
    static PORTAL: Cell<Option<bool>> = const { Cell::new(None) };
    static SYSTEM_PREFER: Cell<Option<bool>> = const { Cell::new(None) };
    static BASE_DPI: Cell<i32> = const { Cell::new(0) };
    static ZOOM: Cell<f64> = const { Cell::new(1.0) };
    static PROVIDER: RefCell<Option<gtk::CssProvider>> = const { RefCell::new(None) };
    static LISTENERS: RefCell<Vec<Rc<dyn Fn() -> bool>>> = const { RefCell::new(Vec::new()) };
    static PROXY: RefCell<Option<gio::DBusProxy>> = const { RefCell::new(None) };
}

pub const ZOOM_LEVELS: [f64; 10] = [0.67, 0.75, 0.8, 0.9, 1.0, 1.1, 1.25, 1.5, 1.75, 2.0];

pub fn is_dark() -> bool {
    DARK.with(|d| d.get())
}

pub fn theme_name() -> &'static str {
    if is_dark() {
        "dark"
    } else {
        "light"
    }
}

pub fn zoom() -> f64 {
    ZOOM.with(|z| z.get())
}

/// 主题或缩放变化时调用（编辑器换配色、图表重新请求、通知核心）。回调返回 false 表示监听者已经不在了，随即移除。
pub fn on_change(f: impl Fn() -> bool + 'static) {
    LISTENERS.with(|l| l.borrow_mut().push(Rc::new(f)));
}

/// 颜色表换了（核心按新主题重发 core.palette 之后）：让编辑器配色、表格、图表再按新颜色刷新一次。
pub fn palette_changed() {
    fire();
}

fn fire() {
    let list: Vec<Rc<dyn Fn() -> bool>> = LISTENERS.with(|l| l.borrow().clone());
    let mut dead = Vec::new();
    for f in list {
        if !f() {
            dead.push(f);
        }
    }
    if !dead.is_empty() {
        LISTENERS.with(|l| l.borrow_mut().retain(|x| !dead.iter().any(|d| Rc::ptr_eq(x, d))));
    }
}

/// 启动时调用一次：记住系统原始的 DPI 与深色偏好，订阅门户的深浅色变化。
pub fn init() {
    if let Some(s) = gtk::Settings::default() {
        let dpi = s.gtk_xft_dpi();
        BASE_DPI.with(|b| b.set(if dpi > 0 { dpi } else { 96 * 1024 }));
        let name = s.gtk_theme_name().map(|n| n.to_lowercase()).unwrap_or_default();
        SYSTEM_PREFER.with(|p| p.set(Some(s.is_gtk_application_prefer_dark_theme() || name.contains("dark"))));
    }
    gio::DBusProxy::for_bus(
        gio::BusType::Session,
        gio::DBusProxyFlags::DO_NOT_AUTO_START,
        None,
        "org.freedesktop.portal.Desktop",
        "/org/freedesktop/portal/desktop",
        "org.freedesktop.portal.Settings",
        None::<&gio::Cancellable>,
        |res| {
            let Ok(proxy) = res else { return };
            proxy.call(
                "Read",
                Some(&("org.freedesktop.appearance", "color-scheme").to_variant()),
                gio::DBusCallFlags::NONE,
                2000,
                None::<&gio::Cancellable>,
                |r| {
                    if let Ok(v) = r {
                        if let Some(n) = unwrap_u32(&v) {
                            set_portal(n);
                        }
                    }
                },
            );
            proxy.connect_local("g-signal", false, |args| {
                let signal: String = args.get(2).and_then(|v| v.get::<String>().ok()).unwrap_or_default();
                if signal != "SettingChanged" {
                    return None;
                }
                let params: glib::Variant = args.get(3).and_then(|v| v.get::<glib::Variant>().ok())?;
                let ns: String = params.try_child_value(0).and_then(|v| v.get::<String>()).unwrap_or_default();
                let key: String = params.try_child_value(1).and_then(|v| v.get::<String>()).unwrap_or_default();
                if ns == "org.freedesktop.appearance" && key == "color-scheme" {
                    if let Some(n) = params.try_child_value(2).and_then(|v| unwrap_u32(&v)) {
                        set_portal(n);
                    }
                }
                None
            });
            PROXY.with(|p| *p.borrow_mut() = Some(proxy));
        },
    );
}

/// 门户的值可能被包了一层或两层 variant（`v` 里套 `v`）。
fn unwrap_u32(v: &glib::Variant) -> Option<u32> {
    let mut cur = v.clone();
    for _ in 0..4 {
        if let Some(n) = cur.get::<u32>() {
            return Some(n);
        }
        cur = if cur.is_container() && cur.n_children() > 0 { cur.child_value(0) } else { cur.as_variant()? };
    }
    None
}

fn set_portal(n: u32) {
    // 0 无偏好、1 深色、2 浅色
    PORTAL.with(|p| {
        p.set(match n {
            1 => Some(true),
            2 => Some(false),
            _ => None,
        })
    });
    if MODE.with(|m| m.borrow().as_str() == "system") {
        apply_mode("system");
    }
}

/// 应用外观设置：`system` / `light` / `dark`。
pub fn apply_mode(mode: &str) {
    MODE.with(|m| *m.borrow_mut() = mode.to_string());
    let dark = match mode {
        "dark" => true,
        "light" => false,
        _ => PORTAL.with(|p| p.get()).or_else(|| SYSTEM_PREFER.with(|p| p.get())).unwrap_or(false),
    };
    if let Some(s) = gtk::Settings::default() {
        s.set_gtk_application_prefer_dark_theme(dark);
    }
    let changed = DARK.with(|d| d.replace(dark)) != dark;
    if changed {
        reload_css();
        fire();
    }
}

/// 程序内缩放：0.67–2.0。
pub fn set_zoom(z: f64) {
    let z = z.clamp(0.5, 3.0);
    let changed = (ZOOM.with(|c| c.replace(z)) - z).abs() > 1e-6;
    let base = BASE_DPI.with(|b| b.get());
    if base > 0 {
        if let Some(s) = gtk::Settings::default() {
            s.set_gtk_xft_dpi((base as f64 * z).round() as i32);
        }
    }
    if changed {
        reload_css();
        fire();
    }
}

/// 根据颜色表与缩放重新生成应用样式。
pub fn reload_css() {
    let Some(display) = gdk::Display::default() else { return };
    let provider = PROVIDER.with(|p| {
        p.borrow_mut()
            .get_or_insert_with(|| {
                let p = gtk::CssProvider::new();
                gtk::style_context_add_provider_for_display(&display, &p, gtk::STYLE_PROVIDER_PRIORITY_APPLICATION);
                p
            })
            .clone()
    });
    provider.load_from_data(&build_css());
}

fn build_css() -> String {
    let z = zoom();
    let mut s = String::with_capacity(8192);
    for size in crate::core::icons::SIZES {
        s.push_str(&format!(".li{size} {{ -gtk-icon-size: {}px; }}\n", (size as f64 * z).round()));
    }
    let accent = css("accent");
    let danger = css("danger");
    let warning = css("warning");
    let success = css("success");
    let info = css("info");
    let prod = css("prod_border");
    let sel = css("selection");
    let border = css("border");
    let bg_alt = css("bg_alt");
    let text2 = css("text_secondary");
    let a = palette::color("accent");
    let soft = palette::to_css(&palette::with_alpha(&a, 0.14));
    // 状态的浅底色取颜色表的 *_soft（§8.3，三端一致）；老核心没有时按状态色加透明度
    let soft_of = |key: &str, base: &str, a: f32| palette::try_color(key).map(|c| palette::to_css(&c)).unwrap_or_else(|| palette::to_css(&palette::with_alpha(&palette::color(base), a)));
    let dsoft = soft_of("danger_soft", "danger", 0.12);
    let wsoft = soft_of("warning_soft", "warning", 0.14);
    let ssoft = soft_of("success_soft", "success", 0.14);
    s.push_str(&format!(
        r#"
.lemi-accent {{ color: {accent}; }}
.lemi-danger, .lemi-error {{ color: {danger}; }}
.lemi-warning {{ color: {warning}; }}
.lemi-success {{ color: {success}; }}
.lemi-info {{ color: {info}; }}
.lemi-muted {{ color: {text2}; }}
.lemi-small {{ font-size: 0.88em; }}
.lemi-mono {{ font-family: monospace; }}
.lemi-bold {{ font-weight: bold; }}
.lemi-title {{ font-weight: bold; font-size: 1.15em; }}
.lemi-heading {{ font-weight: bold; }}
.lemi-section-title {{ font-weight: bold; font-size: 0.92em; color: {text2}; margin-top: 6px; }}

.lemi-prod {{ border: 2px solid {prod}; }}
.lemi-prod-top {{ border-top: 2px solid {prod}; }}
.lemi-prod-left {{ box-shadow: inset 2px 0 {prod}; }}

.lemi-badge {{ border-radius: 4px; padding: 0 5px; font-size: 0.82em; background: alpha(currentColor, 0.08); color: {text2}; }}
.lemi-badge.danger {{ color: {danger}; background: {dsoft}; }}
.lemi-badge.warning {{ color: {warning}; background: {wsoft}; }}
.lemi-badge.success {{ color: {success}; background: {ssoft}; }}
.lemi-badge.accent {{ color: {accent}; background: {soft}; }}
.lemi-chip {{ border-radius: 10px; padding: 1px 8px; font-size: 0.88em; background: alpha(currentColor, 0.08); }}
.lemi-settings-group {{ font-size: 0.85em; font-weight: bold; color: {text2}; padding: 12px 10px 4px 10px; }}

.lemi-dot {{ min-width: 7px; min-height: 7px; border-radius: 4px; background: {text2}; }}
.lemi-dot.up, .lemi-dot.connected {{ background: {up}; }}
.lemi-dot.down, .lemi-dot.error {{ background: {down}; }}
.lemi-dot.partial, .lemi-dot.connecting, .lemi-dot.auth_required {{ background: {partial}; }}
.lemi-dot.none, .lemi-dot.offline {{ background: {none}; }}
.lemi-tab-dirty {{ min-width: 7px; min-height: 7px; border-radius: 4px; background: {accent}; }}
.lemi-colorbar {{ min-width: 3px; border-radius: 2px; }}

.lemi-statusbar {{ padding: 2px 8px; border-top: 1px solid {border}; font-size: 0.88em; }}
.lemi-statusbar label {{ color: {text2}; }}
.lemi-statusbar button.lemi-statusbar-link {{ min-height: 18px; padding: 0 6px; }}
.lemi-statusbar button.lemi-statusbar-link label {{ color: {accent}; }}
.lemi-toolbar {{ padding: 3px 4px; border-bottom: 1px solid {border}; }}
.lemi-toolbar button, button.lemi-flat {{ min-height: 24px; min-width: 24px; padding: 2px 6px; }}
.lemi-toolbar separator {{ margin: 4px 4px; }}
.lemi-sidebar {{ background: {bg_alt}; }}
.lemi-sidebar-switcher {{ padding: 4px; border-bottom: 1px solid {border}; }}
.lemi-sidebar-switcher button {{ min-height: 26px; min-width: 26px; padding: 2px; }}
.lemi-sidebar-switcher button:checked {{ background: {soft}; color: {accent}; }}
.lemi-tree row {{ padding: 0; min-height: 22px; }}
.lemi-tree .lemi-tree-detail {{ color: {text2}; font-size: 0.88em; }}
.lemi-tree .lemi-tree-error {{ color: {danger}; font-size: 0.9em; }}
.lemi-filterbar {{ padding: 4px 6px; border-bottom: 1px solid {border}; }}
.lemi-filter-kw {{ font-family: monospace; font-weight: bold; font-size: 0.85em; color: {accent}; padding: 0 6px; }}
.lemi-resultbar {{ padding: 2px 6px; border-top: 1px solid {border}; font-size: 0.9em; }}
.lemi-resulttabs button {{ padding: 2px 10px; border-radius: 0; }}
.lemi-resulttabs button:checked {{ box-shadow: inset 0 -2px {accent}; }}
.lemi-pane {{ background: @theme_base_color; }}

.lemi-banner {{ padding: 6px 10px; border-bottom: 1px solid {border}; }}
.lemi-banner.error {{ background: {dsoft}; }}
.lemi-banner.warning {{ background: {wsoft}; }}
.lemi-banner.info {{ background: {soft}; }}
.lemi-errorbox {{ background: {dsoft}; color: {danger}; border-radius: 6px; padding: 8px 10px; }}
.lemi-okbox {{ background: {ssoft}; color: {success}; border-radius: 6px; padding: 8px 10px; }}
.lemi-hintbox {{ background: alpha(currentColor, 0.05); border-radius: 6px; padding: 8px 10px; }}

.lemi-card {{ border: 1px solid {border}; border-radius: 8px; padding: 8px 10px; background: @theme_base_color; }}
.lemi-card.prod {{ border-color: {prod}; }}
.lemi-card.selected {{ border-color: {accent}; background: {soft}; }}
.lemi-user-bubble {{ background: {soft}; border-radius: 10px; padding: 6px 10px; }}
.lemi-user-bubble.steer {{ border: 1px dashed {border}; }}
.lemi-quote {{ border-left: 3px solid {border}; padding-left: 10px; }}
.lemi-code-block {{ border: 1px solid {border}; border-radius: 6px; }}
.lemi-md-table {{ border: 1px solid {border}; }}
.lemi-md-table label.head {{ font-weight: bold; }}
.lemi-md-cell {{ padding: 3px 8px; border-right: 1px solid {border}; border-bottom: 1px solid {border}; }}
.lemi-tool-card {{ border: 1px solid {border}; border-radius: 8px; }}
.lemi-tool-card.error {{ border-color: {danger}; }}
.lemi-composer {{ border: 1px solid {border}; border-radius: 10px; padding: 4px; background: @theme_base_color; }}
.lemi-composer.plan {{ border-style: dashed; }}
.lemi-todo {{ background: {bg_alt}; border-bottom: 1px solid {border}; }}
.lemi-ai-mark {{ color: {accent}; font-weight: bold; font-size: 0.78em; }}
.lemi-tab-label {{ padding: 0 2px; }}
.lemi-tab-label.prod label.title {{ color: {danger}; }}
.lemi-selection-row {{ background: {sel}; }}
.lemi-drop-target {{ background: {soft}; }}
.lemi-toast {{ background: alpha(@theme_fg_color, 0.92); color: @theme_bg_color; border-radius: 8px; padding: 6px 12px; margin: 12px; }}
.lemi-toast.error {{ background: {danger}; color: white; }}
.lemi-toast button {{ color: @theme_bg_color; min-height: 22px; padding: 0 8px; }}
.lemi-toast.progress progressbar trough {{ background: alpha(@theme_bg_color, 0.25); }}
.lemi-toast.progress progressbar progress {{ background: {accent}; }}
.lemi-qr {{ background: white; padding: 8px; border-radius: 6px; }}
.lemi-segmented {{ border: 1px solid {border}; border-radius: 6px; }}
.lemi-segmented button {{ border-radius: 0; padding: 2px 10px; min-height: 24px; }}
.lemi-segmented button:checked {{ background: {soft}; color: {accent}; }}
.lemi-form-label {{ color: {text2}; font-size: 0.92em; }}
.lemi-key {{ font-family: monospace; padding: 0 4px; border: 1px solid {border}; border-radius: 4px; font-size: 0.85em; }}
menubutton.lemi-info-tip > button {{ min-width: 18px; min-height: 18px; padding: 0; margin: 0 2px; border-radius: 9px; color: {text2}; }}
menubutton.lemi-info-tip > button:hover {{ color: {accent}; }}
.lemi-placeholder {{ color: alpha({text2}, 0.8); }}
.lemi-explain-row {{ padding: 4px 0; }}
.lemi-explain-row:hover {{ background: alpha(currentColor, 0.04); }}
.lemi-drop-hint {{ background: {soft}; color: {accent}; border: 2px dashed {accent}; border-radius: 12px; padding: 18px 28px; font-weight: bold; }}
"#,
        up = palette::css("health.up"),
        down = palette::css("health.down"),
        partial = palette::css("health.partial"),
        none = palette::css("health.none"),
    ));
    s
}
