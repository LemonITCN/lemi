//! 主窗口（§9.2）：GtkHeaderBar + 主菜单按钮；左侧服务器/对象树（顶部活动栏切换），中间多标签工作区，
//! 右侧 AI 面板（GtkPaned，挤压主区），底部状态栏。窗口标题显示当前服务器 / 连接 / 库。快捷键见 §9.4。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gdk, gio, glib};
use serde_json::{json, Value};

use super::sidebar::Sidebar;
use super::statusbar::StatusBar;
use super::workbench::Workbench;
use super::{theme, uistate};
use crate::core::ctx::{ctx, Topic};
use crate::core::{icons, tr};
use crate::features::agent::AgentPanel;
use crate::widgets::util;

pub struct MainWindow {
    pub window: gtk::ApplicationWindow,
    title: gtk::Label,
    subtitle: gtk::Label,
    pub outer: gtk::Paned,
    pub inner: gtk::Paned,
    pub sidebar: Rc<Sidebar>,
    pub workbench: Rc<Workbench>,
    pub ai: Rc<AgentPanel>,
    pub status: Rc<StatusBar>,
    banner: gtk::Revealer,
    banner_box: gtk::Box,
    ai_button: gtk::ToggleButton,
    sidebar_button: gtk::ToggleButton,
    pub quitting: std::cell::Cell<bool>,
    sticky: RefCell<Vec<u64>>,
}

impl MainWindow {
    pub fn new(app: &gtk::Application) -> Rc<Self> {
        let st = uistate::load();
        let window = gtk::ApplicationWindow::new(app);
        window.set_title(Some("Lemi"));
        window.set_icon_name(Some(super::APP_ID));
        window.set_default_size(st.width.max(900), st.height.max(600));
        if st.maximized {
            window.maximize();
        }

        // 标题栏
        let header = gtk::HeaderBar::new();
        let title_box = util::vbox(0);
        title_box.set_valign(gtk::Align::Center);
        let title = gtk::Label::new(Some("Lemi"));
        title.add_css_class("title");
        let subtitle = gtk::Label::new(None);
        subtitle.add_css_class("subtitle");
        subtitle.add_css_class("lemi-muted");
        subtitle.add_css_class("lemi-small");
        util::ellipsize(&title);
        util::ellipsize(&subtitle);
        title_box.append(&title);
        title_box.append(&subtitle);
        header.set_title_widget(Some(&title_box));
        let sidebar_button = gtk::ToggleButton::new();
        sidebar_button.set_child(Some(&icons::image("sidebar", 16)));
        sidebar_button.set_tooltip_text(Some(&tr("linux.menu.toggleSidebar")));
        sidebar_button.set_active(st.sidebar_open);
        header.pack_start(&sidebar_button);
        let new_console = util::icon_button("terminal", &tr("explorer.newConsole"));
        new_console.set_action_name(Some("app.new-console"));
        header.pack_start(&new_console);
        let menu_button = gtk::MenuButton::new();
        menu_button.set_child(Some(&icons::image("menu", 16)));
        menu_button.set_tooltip_text(Some(&tr("linux.menu.main")));
        menu_button.set_menu_model(Some(&main_menu()));
        menu_button.set_primary(true);
        header.pack_end(&menu_button);
        let ai_button = gtk::ToggleButton::new();
        ai_button.set_child(Some(&icons::image("assistant", 16)));
        ai_button.set_tooltip_text(Some(&format!("{} (Ctrl+J)", tr("agent.title"))));
        ai_button.set_active(st.ai_open);
        header.pack_end(&ai_button);
        window.set_titlebar(Some(&header));

        // 主体
        let sidebar = Sidebar::new();
        let workbench = Workbench::new();
        let ai = AgentPanel::new();
        let inner = gtk::Paned::new(gtk::Orientation::Horizontal);
        inner.set_start_child(Some(&workbench.root));
        inner.set_end_child(Some(&ai.root));
        inner.set_resize_start_child(true);
        inner.set_resize_end_child(false);
        inner.set_shrink_end_child(false);
        inner.set_shrink_start_child(false);
        let outer = gtk::Paned::new(gtk::Orientation::Horizontal);
        outer.set_start_child(Some(&sidebar.root));
        outer.set_end_child(Some(&inner));
        outer.set_resize_start_child(false);
        outer.set_shrink_start_child(false);
        outer.set_shrink_end_child(false);
        outer.set_position(st.left_width.max(200));
        sidebar.root.set_visible(st.sidebar_open);
        ai.root.set_visible(st.ai_open);
        outer.set_vexpand(true);

        let banner = gtk::Revealer::new();
        let banner_box = util::hbox(8);
        banner_box.add_css_class("lemi-banner");
        banner.set_child(Some(&banner_box));
        let status = StatusBar::new();
        let body = util::vbox(0);
        body.append(&banner);
        body.append(&outer);
        body.append(&status.root);
        // 应用内通知覆盖在底部
        let overlay = gtk::Overlay::new();
        overlay.set_child(Some(&body));
        let toasts = util::vbox(6);
        toasts.set_halign(gtk::Align::Center);
        toasts.set_valign(gtk::Align::End);
        toasts.set_margin_bottom(28);
        toasts.set_can_target(false);
        overlay.add_overlay(&toasts);
        util::set_toast_area(&toasts);
        // 把 SQLite / .sql 文件拖进窗口即可打开（§5.3）
        let drop_hint = gtk::Label::new(Some(&tr("client.drop_release")));
        drop_hint.add_css_class("lemi-drop-hint");
        drop_hint.set_halign(gtk::Align::Center);
        drop_hint.set_valign(gtk::Align::Center);
        drop_hint.set_can_target(false);
        drop_hint.set_visible(false);
        overlay.add_overlay(&drop_hint);
        let drop = gtk::DropTarget::new(gdk::FileList::static_type(), gdk::DragAction::COPY);
        {
            let h = drop_hint.clone();
            drop.connect_enter(move |_, _, _| {
                h.set_visible(true);
                gdk::DragAction::COPY
            });
            let h = drop_hint.clone();
            drop.connect_leave(move |_| h.set_visible(false));
            let h = drop_hint.clone();
            drop.connect_drop(move |_, v, _, _| {
                h.set_visible(false);
                let Ok(list) = v.get::<gdk::FileList>() else { return false };
                let mut any = false;
                for f in list.files() {
                    if let Some(p) = f.path() {
                        any |= super::application::open_dropped(p);
                    }
                }
                if !any {
                    util::toast_error(&tr("client.drop_unsupported"));
                }
                any
            });
        }
        overlay.add_controller(drop);
        window.set_child(Some(&overlay));

        let mw = Rc::new(MainWindow {
            window,
            title,
            subtitle,
            outer,
            inner,
            sidebar,
            workbench,
            ai,
            status,
            banner,
            banner_box,
            ai_button,
            sidebar_button,
            quitting: std::cell::Cell::new(false),
            sticky: RefCell::new(Vec::new()),
        });
        mw.inner.set_position(-1);
        {
            let w = Rc::downgrade(&mw);
            let ai_w = st.ai_width.max(320);
            mw.inner.connect_realize(move |p| {
                let p = p.clone();
                let w = w.clone();
                glib::idle_add_local_once(move || {
                    if w.upgrade().is_some() {
                        let total = p.width();
                        if total > 0 {
                            p.set_position((total - ai_w).max(300));
                        }
                    }
                });
            });
        }
        mw.install_actions(app);
        mw.connect_signals();
        mw.update_title();
        mw
    }

    fn connect_signals(self: &Rc<Self>) {
        {
            let w = Rc::downgrade(self);
            self.ai_button.connect_toggled(move |b| {
                if let Some(m) = w.upgrade() {
                    m.ai.root.set_visible(b.is_active());
                    if b.is_active() {
                        m.ai.on_shown();
                        let total = m.inner.width();
                        if total > 0 && m.inner.position() > total - 280 {
                            m.inner.set_position((total - 420).max(300));
                        }
                    }
                }
            });
            let w = Rc::downgrade(self);
            self.sidebar_button.connect_toggled(move |b| {
                if let Some(m) = w.upgrade() {
                    m.sidebar.root.set_visible(b.is_active());
                }
            });
        }
        {
            let w = Rc::downgrade(self);
            self.workbench.connect_switch(move || {
                if let Some(m) = w.upgrade() {
                    m.update_title();
                    if let Some(t) = m.workbench.active() {
                        let s = t.page.server();
                        if let Some(ws) = ctx().conn_workspace(&s, &t.page.conn_id()) {
                            ctx().set_current(&s, &ws);
                        }
                    }
                }
            });
        }
        {
            let w = Rc::downgrade(self);
            self.window.connect_close_request(move |_| {
                let Some(m) = w.upgrade() else { return glib::Propagation::Proceed };
                if m.quitting.get() {
                    return glib::Propagation::Proceed;
                }
                m.save_state();
                super::close::on_close_request(&m)
            });
        }
        {
            let w = Rc::downgrade(self);
            let id = ctx().on(Topic::Servers, move || {
                if let Some(m) = w.upgrade() {
                    m.update_title();
                    m.status.refresh();
                }
            });
            self.sticky.borrow_mut().push(id);
            let w = Rc::downgrade(self);
            let id = ctx().on(Topic::Service, move || {
                if let Some(m) = w.upgrade() {
                    m.status.refresh();
                    super::tray::refresh();
                }
            });
            self.sticky.borrow_mut().push(id);
        }
    }

    /// 窗口显示后：托盘、恢复标签。
    pub fn after_present(self: &Rc<Self>) {
        super::tray::init();
        super::uistate::restore_tabs(self);
        self.status.refresh();
        // 上次在线升级的结果提示，并按设置在后台检查更新（§11.4）
        crate::features::about::after_start();
    }

    fn install_actions(self: &Rc<Self>, app: &gtk::Application) {
        let add = |name: &str, f: Box<dyn Fn(&Rc<MainWindow>)>| {
            let a = gio::SimpleAction::new(name, None);
            let w = Rc::downgrade(self);
            a.connect_activate(move |_, _| {
                if let Some(m) = w.upgrade() {
                    f(&m);
                }
            });
            app.add_action(&a);
        };
        add("new-console", Box::new(|m| m.sidebar.explorer.new_console_for_selection()));
        add("open-sql", Box::new(|_| crate::features::console::open_sql_dialog()));
        add("open-sqlite", Box::new(|_| crate::features::connection::open_sqlite_dialog(false)));
        add("new-sqlite", Box::new(|_| crate::features::connection::open_sqlite_dialog(true)));
        add("add-server", Box::new(|_| crate::features::servers::add_server_dialog()));
        add("new-connection", Box::new(|m| m.sidebar.explorer.new_connection_for_selection()));
        add("settings", Box::new(|_| crate::features::settings::open(None)));
        add("about", Box::new(|m| about(&m.window)));
        add("check-update", Box::new(|_| crate::features::about::check_now()));
        add("zoom-in", Box::new(|_| step_zoom(1)));
        add("zoom-out", Box::new(|_| step_zoom(-1)));
        add("zoom-reset", Box::new(|_| ctx().update_settings(json!({"zoom": 1.0}))));
        add("quit", Box::new(super::close::quit));
        add("toggle-ai", Box::new(|m| m.ai_button.set_active(!m.ai_button.is_active())));
        add("toggle-sidebar", Box::new(|m| m.sidebar_button.set_active(!m.sidebar_button.is_active())));
        add("close-tab", Box::new(|m| {
            if let Some(t) = m.workbench.active() {
                m.workbench.close(&t.id);
            }
        }));
        add("next-tab", Box::new(|m| m.workbench.next(1)));
        add("prev-tab", Box::new(|m| m.workbench.next(-1)));
        add("save", Box::new(|m| {
            if let Some(t) = m.workbench.active() {
                t.page.shortcut("save");
            }
        }));
        add("refresh", Box::new(|m| {
            if let Some(t) = m.workbench.active() {
                t.page.shortcut("refresh");
            }
        }));
        // 外观：跟随系统 / 浅色 / 深色（带状态的单选）
        let cur = ctx().setting_str("theme", "system");
        let theme_action = gio::SimpleAction::new_stateful("theme", Some(glib::VariantTy::STRING), &cur.to_variant());
        theme_action.connect_activate(|a, p| {
            if let Some(v) = p.and_then(|v| v.get::<String>()) {
                a.set_state(&v.to_variant());
                ctx().update_settings(json!({"theme": v}));
            }
        });
        app.add_action(&theme_action);

        app.set_accels_for_action("app.new-console", &["<Control>t"]);
        app.set_accels_for_action("app.settings", &["<Control>comma"]);
        app.set_accels_for_action("app.quit", &["<Control>q"]);
        app.set_accels_for_action("app.toggle-ai", &["<Control>j"]);
        app.set_accels_for_action("app.toggle-sidebar", &["F9"]);
        app.set_accels_for_action("app.close-tab", &["<Control>w"]);
        app.set_accels_for_action("app.next-tab", &["<Control>Page_Down", "<Control>Tab"]);
        app.set_accels_for_action("app.prev-tab", &["<Control>Page_Up", "<Control><Shift>Tab"]);
        app.set_accels_for_action("app.save", &["<Control>s"]);
        app.set_accels_for_action("app.refresh", &["F5"]);
        app.set_accels_for_action("app.zoom-in", &["<Control>plus", "<Control>equal", "<Control>KP_Add"]);
        app.set_accels_for_action("app.zoom-out", &["<Control>minus", "<Control>KP_Subtract"]);
        app.set_accels_for_action("app.zoom-reset", &["<Control>0"]);
        app.set_accels_for_action("app.open-sql", &["<Control>o"]);
    }

    /// 窗口标题：当前服务器 / 连接 / 库。
    pub fn update_title(&self) {
        let tab = self.workbench.active();
        let (server, conn, db) = match &tab {
            Some(t) => (t.page.server(), t.page.conn_id(), t.page.db()),
            None => (ctx().current().0, String::new(), String::new()),
        };
        let srv_name = ctx().server(&server).map(|s| s.display_name()).unwrap_or_default();
        let conn_name = ctx().conn(&server, &conn).map(|c| c.name).unwrap_or_default();
        let parts: Vec<String> = [srv_name, conn_name, db].into_iter().filter(|s| !s.is_empty()).collect();
        let title = tab.as_ref().map(|t| t.page.title()).unwrap_or_else(|| "Lemi".into());
        self.title.set_text(&title);
        self.subtitle.set_text(&parts.join(" / "));
        self.subtitle.set_visible(!parts.is_empty());
        self.window.set_title(Some(&if parts.is_empty() { "Lemi".to_string() } else { format!("{title} — {}", parts.join(" / ")) }));
    }

    /// 顶部提示条是否显示着（自测用）。
    pub fn banner_shown(&self) -> bool {
        self.banner.reveals_child()
    }

    /// 核心意外退出：顶部提示，可重启。
    pub fn show_core_exited(self: &Rc<Self>, code: Option<i32>, tail: &str) {
        util::clear_box(&self.banner_box);
        self.banner_box.remove_css_class("info");
        self.banner_box.add_css_class("error");
        let l = util::label(&match code {
            Some(c) => format!("{} ({c})", tr("client.core.exited")),
            None => tr("client.core.exited"),
        });
        l.set_hexpand(true);
        self.banner_box.append(&l);
        if !tail.is_empty() {
            let details = gtk::Button::with_label(&tr("linux.core.details"));
            details.add_css_class("flat");
            let tail = tail.to_string();
            details.connect_clicked(move |_| {
                let tail = tail.clone();
                glib::spawn_future_local(async move {
                    crate::widgets::dialogs::alert(None, &tr("client.core.exited"), &tail).await;
                });
            });
            self.banner_box.append(&details);
        }
        let restart = util::primary(&tr("client.core.restart"));
        let w = Rc::downgrade(self);
        restart.connect_clicked(move |b| {
            b.set_sensitive(false);
            let w = w.clone();
            let b = b.clone();
            glib::spawn_future_local(async move {
                match super::application::restart_core().await {
                    Ok(()) => {
                        if let Some(m) = w.upgrade() {
                            m.banner.set_reveal_child(false);
                            m.sidebar.explorer.reload();
                        }
                    }
                    Err(e) => {
                        util::toast_error(&e);
                        b.set_sensitive(true);
                    }
                }
            });
        });
        self.banner_box.append(&restart);
        self.banner.set_reveal_child(true);
    }

    pub fn on_settings_changed(&self) {
        super::application::apply_appearance(&ctx().settings());
        self.workbench.refresh_labels();
        self.status.refresh();
    }

    /// 记住窗口大小、侧栏宽度、面板开合与标签。
    pub fn save_state(&self) {
        let mut st = uistate::load();
        if !self.window.is_maximized() {
            let (w, h) = self.window.default_size();
            st.width = w;
            st.height = h;
        }
        st.maximized = self.window.is_maximized();
        st.left_width = self.outer.position();
        let total = self.inner.width();
        if total > 0 && self.ai.root.is_visible() {
            st.ai_width = (total - self.inner.position()).max(320);
        }
        st.ai_open = self.ai.root.is_visible();
        st.sidebar_open = self.sidebar.root.is_visible();
        uistate::save(&st);
        let tabs: Vec<Value> = self.workbench.tabs().iter().map(|t| t.page.persist()).filter(|v| !v.is_null()).collect();
        uistate::save_tabs(&tabs);
    }

    /// 打开 AI 面板（智能体相关操作调用）。
    pub fn show_ai(&self) {
        self.ai_button.set_active(true);
    }

    pub fn hide_ai(&self) {
        self.ai_button.set_active(false);
    }

    pub fn set_status(&self, v: Value) {
        self.status.set_tasks(v);
    }
}

fn step_zoom(dir: i32) {
    let z = theme::zoom();
    let levels = theme::ZOOM_LEVELS;
    let i = levels.iter().position(|l| (l - z).abs() < 0.01).unwrap_or(4) as i32;
    let n = (i + dir).clamp(0, levels.len() as i32 - 1) as usize;
    ctx().update_settings(json!({"zoom": levels[n]}));
}

fn main_menu() -> gio::Menu {
    let menu = gio::Menu::new();
    let s1 = gio::Menu::new();
    s1.append(Some(&tr("explorer.newConsole")), Some("app.new-console"));
    s1.append(Some(&tr("menu.open_file")), Some("app.open-sql"));
    s1.append(Some(&tr("client.open_sqlite")), Some("app.open-sqlite"));
    s1.append(Some(&tr("client.new_sqlite")), Some("app.new-sqlite"));
    menu.append_section(None, &s1);
    let s2 = gio::Menu::new();
    s2.append(Some(&tr("server.add")), Some("app.add-server"));
    s2.append(Some(&tr("explorer.newConnection")), Some("app.new-connection"));
    menu.append_section(None, &s2);
    let s3 = gio::Menu::new();
    let appearance = gio::Menu::new();
    for (v, k) in [("system", "shell.themeSystem"), ("light", "shell.themeLight"), ("dark", "shell.themeDark")] {
        let it = gio::MenuItem::new(Some(&tr(k)), None);
        it.set_action_and_target_value(Some("app.theme"), Some(&v.to_variant()));
        appearance.append_item(&it);
    }
    s3.append_submenu(Some(&tr("settings.appearance")), &appearance);
    let zoom = gio::Menu::new();
    zoom.append(Some(&tr("settings.zoomIn")), Some("app.zoom-in"));
    zoom.append(Some(&tr("settings.zoomOut")), Some("app.zoom-out"));
    zoom.append(Some(&tr("settings.zoomReset")), Some("app.zoom-reset"));
    s3.append_submenu(Some(&tr("settings.zoom")), &zoom);
    menu.append_section(None, &s3);
    let s4 = gio::Menu::new();
    s4.append(Some(&tr("common.settings")), Some("app.settings"));
    s4.append(Some(&tr("menu.check_update")), Some("app.check-update"));
    s4.append(Some(&tr("menu.about")), Some("app.about"));
    menu.append_section(None, &s4);
    let s5 = gio::Menu::new();
    s5.append(Some(&tr("menu.quit")), Some("app.quit"));
    menu.append_section(None, &s5);
    menu
}

fn about(parent: &gtk::ApplicationWindow) {
    let hello = ctx().hello.borrow().clone();
    let core = hello.get("version").and_then(Value::as_str).unwrap_or("").to_string();
    let dlg = gtk::AboutDialog::new();
    dlg.set_transient_for(Some(parent));
    dlg.set_modal(true);
    dlg.set_program_name(Some("Lemi"));
    dlg.set_version(Some(&format!("{} · core {core}", super::VERSION)));
    dlg.set_comments(Some(&tr("linux.about.comments")));
    dlg.set_website(Some("https://github.com/LemonITCN/lemi"));
    dlg.set_license_type(gtk::License::MitX11);
    dlg.set_logo_icon_name(Some(super::APP_ID));
    dlg.present();
}
