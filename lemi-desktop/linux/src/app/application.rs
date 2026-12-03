//! GApplication（单实例，经 D-Bus 把第二次启动的参数交给已运行的实例）与启动流程：
//! 拉起核心 → `core.hello` 握手（带字体度量）→ 取文案、图标、颜色表 → 建主窗口。核心意外退出时显示提示并可重启。

use std::path::PathBuf;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gio, glib};
use serde_json::{json, Value};

use super::{theme, MainWindow, APP_ID, VERSION};
use crate::core::ctx::{ctx, Topic};
use crate::core::rpc::{call, rpc, StartOptions};
use crate::core::{icons, metrics, palette, strings, tr};
use crate::widgets::util;

#[derive(Clone, Debug, Default)]
pub struct Options {
    pub selftest: Option<PathBuf>,
    pub files: Vec<String>,
}

/// 客户端数据目录（§2.3）：`$XDG_DATA_HOME/lemi-desktop`，默认 `~/.local/share/lemi-desktop`。
pub fn data_dir() -> PathBuf {
    if let Some(d) = std::env::var_os("LEMI_DESKTOP_DATA") {
        return PathBuf::from(d);
    }
    glib::user_data_dir().join("lemi-desktop")
}

fn os_version() -> String {
    let pretty = std::fs::read_to_string("/etc/os-release")
        .ok()
        .and_then(|s| s.lines().find(|l| l.starts_with("PRETTY_NAME=")).map(|l| l.trim_start_matches("PRETTY_NAME=").trim_matches('"').to_string()))
        .unwrap_or_else(|| "Linux".into());
    let mut uts: libc::utsname = unsafe { std::mem::zeroed() };
    let kernel = if unsafe { libc::uname(&mut uts) } == 0 {
        let c = unsafe { std::ffi::CStr::from_ptr(uts.release.as_ptr()) };
        c.to_string_lossy().to_string()
    } else {
        String::new()
    };
    format!("{pretty}; {kernel}; GTK {}.{}.{}", gtk::major_version(), gtk::minor_version(), gtk::micro_version())
}

pub fn run(opts: Options) -> glib::ExitCode {
    glib::set_prgname(Some(APP_ID));
    glib::set_application_name("Lemi");
    let mut flags = gio::ApplicationFlags::HANDLES_OPEN;
    if opts.selftest.is_some() {
        flags |= gio::ApplicationFlags::NON_UNIQUE;
    }
    let app = gtk::Application::builder().application_id(APP_ID).flags(flags).build();
    app.connect_startup(|_| {
        theme::init();
        theme::reload_css();
        // 解压版（tar.gz）的图标在程序旁边的 share/icons 里；系统安装版在 hicolor 主题里
        if let (Some(display), Ok(exe)) = (gtk::gdk::Display::default(), std::env::current_exe()) {
            if let Some(dir) = exe.parent() {
                let icons = dir.join("share/icons");
                if icons.is_dir() {
                    gtk::IconTheme::for_display(&display).add_search_path(icons);
                }
            }
        }
        gtk::Window::set_default_icon_name(APP_ID);
    });
    {
        let opts = opts.clone();
        app.connect_activate(move |app| activate(app, &opts));
    }
    {
        let opts = opts.clone();
        app.connect_open(move |app, files, _| {
            activate(app, &opts);
            let paths: Vec<PathBuf> = files.iter().filter_map(|f| f.path()).collect();
            for p in paths {
                open_path(p);
            }
        });
    }
    app.connect_shutdown(|_| {
        rpc().shutdown_blocking();
    });
    // 只把程序名与文件交给 GApplication（自测参数自己处理）
    let mut args = vec![std::env::args().next().unwrap_or_else(|| "Lemi".into())];
    args.extend(opts.files.iter().cloned());
    app.run_with_args(&args)
}

fn activate(app: &gtk::Application, opts: &Options) {
    if let Some(m) = super::main() {
        m.window.present();
        return;
    }
    if app.windows().iter().any(|w| w.widget_name() == "lemi-boot") {
        return;
    }
    let splash = gtk::ApplicationWindow::new(app);
    splash.set_widget_name("lemi-boot");
    splash.set_title(Some("Lemi"));
    splash.set_default_size(420, 260);
    let bx = util::vbox(12);
    bx.set_valign(gtk::Align::Center);
    bx.set_halign(gtk::Align::Center);
    let sp = util::spinner();
    sp.set_size_request(32, 32);
    bx.append(&sp);
    splash.set_child(Some(&bx));
    if opts.selftest.is_none() {
        splash.present();
    }
    let app = app.clone();
    let opts = opts.clone();
    glib::spawn_future_local(async move {
        let data = match &opts.selftest {
            Some(_) => {
                let d = std::env::temp_dir().join(format!("lemi-selftest-{}", std::process::id()));
                let _ = std::fs::remove_dir_all(&d);
                let _ = std::fs::create_dir_all(&d);
                d
            }
            None => data_dir(),
        };
        match boot(Some(data.clone())).await {
            Ok(()) => {
                // 驱动专属界面（docs/drivers.md §11.1）先登记，主窗口与对象树按连接的驱动取用
                crate::features::drivers::register_all();
                let main = MainWindow::new(&app);
                super::set_main(Some(main.clone()));
                wire_events(&main);
                splash.destroy();
                if let Some(out) = opts.selftest.clone() {
                    super::selftest::run(main, out, data).await;
                } else {
                    main.window.present();
                    main.after_present();
                }
            }
            Err(e) => {
                if let Some(out) = opts.selftest.clone() {
                    super::selftest::fail(&out, &e);
                    app.quit();
                    return;
                }
                show_boot_error(&splash, &bx, &e, &app, &opts);
            }
        }
    });
}

/// 启动失败：显示原因、核心的最后几行输出，可重试。
fn show_boot_error(win: &gtk::ApplicationWindow, bx: &gtk::Box, err: &str, app: &gtk::Application, opts: &Options) {
    util::clear_box(bx);
    let title = util::heading(&tr("client.core.start_failed"));
    title.set_halign(gtk::Align::Center);
    bx.append(&title);
    let msg = if err == "lemi-core" { tr("client.core.not_found") } else { err.to_string() };
    let l = gtk::Label::new(Some(&msg));
    l.set_wrap(true);
    l.set_max_width_chars(60);
    l.set_selectable(true);
    bx.append(&l);
    let tail = rpc().stderr_tail();
    if !tail.is_empty() {
        let exp = gtk::Expander::new(Some(&tr("linux.core.details")));
        let (sw, tv) = util::text_area(&tail, true, 8);
        tv.set_editable(false);
        exp.set_child(Some(&sw));
        bx.append(&exp);
    }
    let row = util::hbox(8);
    row.set_halign(gtk::Align::Center);
    let quit = gtk::Button::with_label(&tr("menu.quit"));
    let retry = util::primary(&tr("client.core.restart"));
    row.append(&quit);
    row.append(&retry);
    bx.append(&row);
    {
        let app = app.clone();
        quit.connect_clicked(move |_| app.quit());
    }
    {
        let win = win.clone();
        let app = app.clone();
        let opts = opts.clone();
        retry.connect_clicked(move |_| {
            win.destroy();
            activate(&app, &opts);
        });
    }
    win.present();
}

thread_local! {
    /// 这次运行用的数据目录（自测用临时目录）；核心崩溃后按同一个目录重启。
    static BOOT_DATA: std::cell::RefCell<Option<PathBuf>> = const { std::cell::RefCell::new(None) };
}

/// 拉起核心并完成握手；成功后文案、图标、颜色表、设置、服务器清单都已就绪。
pub async fn boot(data: Option<PathBuf>) -> Result<(), String> {
    BOOT_DATA.with(|d| *d.borrow_mut() = data.clone());
    let lang = strings::system_lang();
    // 核心起不来时（例如数据目录被另一个核心占用）会先发 core.fatal 再退出
    let fatal: Rc<std::cell::RefCell<Option<String>>> = Rc::new(std::cell::RefCell::new(None));
    let fatal_sub = {
        let f = fatal.clone();
        rpc().on("core.fatal", move |p| {
            let code = p.get("code").and_then(Value::as_str).unwrap_or("");
            let msg = p.get("message").and_then(Value::as_str).unwrap_or("");
            f.replace(Some(if code == "locked" { format!("{}\n{msg}", tr("linux.core.locked")) } else { format!("{msg} ({code})") }));
        })
    };
    rpc().start(&StartOptions { data_dir: data, lang: lang.clone() })?;
    let m = metrics::measure();
    let hello = call(
        "core.hello",
        {
            let mut p = json!({"ui": "linux", "ui_version": VERSION, "os_version": os_version(), "lang": lang, "theme": theme::theme_name(), "metrics": m});
            // 安装方式（§11.4）：在线升级据此选安装包；开发运行不传
            if let Some(k) = crate::features::about::install_kind() {
                p["install_kind"] = json!(k);
            }
            p
        },
    )
    .await;
    rpc().off(fatal_sub);
    let hello = hello.map_err(|e| {
        if let Some(f) = fatal.borrow().clone() {
            return f;
        }
        if e.message.is_empty() {
            e.code.clone()
        } else {
            format!("{} ({})", e.message, e.code)
        }
    })?;
    let c = ctx();
    c.hello.replace(hello.clone());
    let settings = hello.get("settings").cloned().unwrap_or_else(|| json!({}));
    c.set_settings_local(settings.clone());
    // 核心（重新）启动后 seq 从头开始
    c.reset_seqs();
    c.set_servers(hello.get("servers").unwrap_or(&Value::Null));
    apply_appearance(&settings);
    // 生效的界面语言以 hello 返回的为准（客户端设置 > 系统语言）
    // 命令行的 --lang 只管这次启动，优先于客户端设置
    let lang = strings::lang_override().or_else(|| hello.get("lang").and_then(Value::as_str).filter(|s| !s.is_empty()).map(String::from)).unwrap_or(lang);
    // 三个请求同时发出再依次等待
    let (_, fs) = rpc().call_with_id("core.strings", json!({"lang": lang}));
    let (_, fi) = rpc().call_with_id("core.icons", json!({}));
    let (_, fp) = rpc().call_with_id("core.palette", json!({"theme": theme::theme_name()}));
    let (s, i, p) = (fs.await, fi.await, fp.await);
    strings::load(&s.map_err(|e| e.text())?);
    // 图标与颜色表由渲染引擎提供；还没接上（not_implemented）时界面用中性的兜底色、不画图标，照常可用
    match i {
        Ok(v) => icons::load(&v),
        Err(e) => eprintln!("lemi: core.icons 不可用：{} ({})", e.text(), e.code),
    }
    match p {
        Ok(v) => palette::load(&v),
        Err(e) => eprintln!("lemi: core.palette 不可用：{} ({})", e.text(), e.code),
    }
    theme::reload_css();
    // 事件可能早于 hello 的响应到达：再取一次服务器清单，确保状态最新
    let _ = c.reload_servers().await;
    if let Ok(svc) = call("service.get", json!({})).await {
        c.set_service(svc);
    }
    Ok(())
}

/// 客户端设置里的外观：深浅色、缩放。变化后告诉核心新的主题与字体度量。
pub fn apply_appearance(settings: &Value) {
    let mode = settings.get("theme").and_then(Value::as_str).unwrap_or("system").to_string();
    let zoom = settings.get("zoom").and_then(Value::as_f64).filter(|z| *z > 0.0).unwrap_or(1.0);
    let before = (theme::theme_name(), theme::zoom());
    theme::apply_mode(&mode);
    theme::set_zoom(zoom);
    if before != (theme::theme_name(), theme::zoom()) {
        notify_core_theme();
    }
}

/// 主题或字体度量变了：`core.set_theme`，再刷新颜色表（之后的绘制指令按新主题出）。
pub fn notify_core_theme() {
    let m = metrics::measure();
    let theme = theme::theme_name();
    glib::spawn_future_local(async move {
        let _ = call("core.set_theme", json!({"theme": theme, "metrics": m})).await;
        if let Ok(p) = call("core.palette", json!({"theme": theme})).await {
            palette::load(&p);
            theme::reload_css();
            // 切换深浅色时监听者先按旧颜色表刷新过一次，颜色表到了再刷新一次
            theme::palette_changed();
        }
        ctx().notify(Topic::Settings);
    });
}

/// 核心事件 → 全局状态与各界面。
fn wire_events(main: &Rc<MainWindow>) {
    let r = rpc();
    r.on("server.state", |p| {
        // 比已经套用的状态旧的事件（快照先到了）不再处理
        if !ctx().apply_server_state(p) {
            return;
        }
        let state = p.get("state").and_then(Value::as_str).unwrap_or("");
        let server = p.get("server").and_then(Value::as_str).unwrap_or("").to_string();
        if state == "connected" {
            ctx().invalidate_conns(&server);
            glib::spawn_future_local(async move {
                let _ = ctx().reload_servers().await;
            });
        }
        if state == "auth_required" {
            crate::features::servers::auto_prompt(&server);
        }
    });
    r.on("server.event", |p| {
        let server = p.get("server").and_then(Value::as_str).unwrap_or("").to_string();
        let t = p.get("t").and_then(Value::as_str).unwrap_or("");
        let d = p.get("d").cloned().unwrap_or(Value::Null);
        match t {
            "health" => {
                if let Some(cid) = d.get("connection_id").and_then(Value::as_str) {
                    ctx().set_health(&server, cid, d.clone());
                }
            }
            "run_event" => crate::features::agent::on_run_event(&server, &d),
            "client_call" => crate::features::agent::wstools::on_client_call(&server, d),
            "notice" => {
                let text = d.get("text").or_else(|| d.get("message")).and_then(Value::as_str).unwrap_or("");
                if !text.is_empty() {
                    if d.get("level").and_then(Value::as_str) == Some("error") {
                        util::toast_error(text);
                    } else {
                        util::toast_info(text);
                    }
                }
            }
            _ => {}
        }
    });
    r.on("service.state", |p| {
        ctx().set_service(p.clone());
    });
    r.on("core.fatal", |p| {
        let code = p.get("code").and_then(Value::as_str).unwrap_or("");
        let msg = if code == "locked" { tr("linux.core.locked") } else { p.get("message").and_then(Value::as_str).unwrap_or(code).to_string() };
        util::toast_error(&msg);
    });
    let w = Rc::downgrade(main);
    r.on_exit(move |code, tail| {
        if let Some(m) = w.upgrade() {
            m.show_core_exited(code, tail);
        }
    });
    let w = Rc::downgrade(main);
    ctx().on(Topic::Settings, move || {
        if let Some(m) = w.upgrade() {
            m.on_settings_changed();
        }
    });
}

/// 重启核心（崩溃后）：重新握手，刷新服务器与对象树。
pub async fn restart_core() -> Result<(), String> {
    let data = BOOT_DATA.with(|d| d.borrow().clone()).unwrap_or_else(data_dir);
    boot(Some(data)).await?;
    ctx().notify(Topic::Servers);
    Ok(())
}

/// 命令行、第二个实例或「打开方式」交来的文件：.sql 在控制台打开，SQLite 数据库文件就地建（或复用）本机连接（§5.3）。
pub fn open_path(p: PathBuf) {
    if !open_dropped(p.clone()) {
        crate::widgets::util::toast_error(&tr("client.drop_unsupported"));
    }
}

/// 按扩展名打开一个文件；认不出的返回 false。
pub fn open_dropped(p: PathBuf) -> bool {
    let name = p.file_name().map(|s| s.to_string_lossy().to_string()).unwrap_or_default();
    let lower = name.to_lowercase();
    if lower.ends_with(".sql") {
        crate::features::console::open_sql_file(p);
        true
    } else if lower.ends_with(".db") || lower.ends_with(".sqlite") || lower.ends_with(".sqlite3") || lower.ends_with(".db3") {
        crate::features::connection::open_sqlite_file(p);
        true
    } else {
        false
    }
}
