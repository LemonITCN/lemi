//! 设置 → 关于（docs/desktop.md §11.4）：版本与数据目录、客户端在线升级（检查、下载并校验、安装并重启 /
//! 包管理器命令）、诊断日志。启动后按设置自动检查一次，有新版本时状态栏给出入口。

use std::cell::{Cell, RefCell};
use std::path::Path;
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::selftest::{Env, Report};
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::rpc::{call, rpc, RpcError};
use crate::core::{icons, tr};
use crate::features::settings::{group, section};
use crate::trf;
use crate::widgets::markdown::MarkdownView;
use crate::widgets::util;

thread_local! {
    /// 最近一次 update.check 的结果（关于页与状态栏共用）
    static LAST: RefCell<Value> = const { RefCell::new(Value::Null) };
    /// 打开着的关于页（自动检查的结果回来时一起刷新）
    static PAGES: RefCell<Vec<Weak<AboutPage>>> = const { RefCell::new(Vec::new()) };
}

/// 安装方式（hello 的 `install_kind`，§11.4）：装在 /opt/lemi 且 dpkg / rpm 有记录的是 deb / rpm，
/// 其余旁边带着 lemi-core 的目录是解压版（tarball）；开发运行（用 LEMI_CORE 指定核心、程序旁边没有核心）不报告，不能在线升级。
pub fn install_kind() -> Option<&'static str> {
    if std::env::var_os("LEMI_CORE").is_some() {
        return None;
    }
    let exe = std::env::current_exe().ok()?.canonicalize().ok()?;
    let dir = exe.parent()?;
    if !dir.join("lemi-core").is_file() {
        return None;
    }
    if dir == Path::new("/opt/lemi") {
        let path = exe.to_string_lossy().to_string();
        if let Ok(list) = std::fs::read_to_string("/var/lib/dpkg/info/lemi.list") {
            if list.lines().any(|l| l == path) {
                return Some("deb");
            }
        }
        if let Ok(o) = std::process::Command::new("rpm").args(["-qf", "--qf", "%{NAME}", &path]).output() {
            if o.status.success() && String::from_utf8_lossy(&o.stdout).trim() == "lemi" {
                return Some("rpm");
            }
        }
    }
    Some("tarball")
}

/// 主窗口出来以后：上次「安装并重启」的结果提示；开着自动检查时在后台查一次（6 小时内查过就用上次的结果）。
pub fn after_start() {
    let hello = ctx().hello.borrow().clone();
    if let Some(u) = hello.get("updated").filter(|v| v.is_object()) {
        util::toast_ok(&trf!("client.update.updated", version = api::s(u, "to")));
    }
    if let Some(e) = hello.get("update_error").filter(|v| v.is_object()) {
        util::toast_error(&trf!("client.update.install_failed", error = api::s(e, "message")));
    }
    if ctx().setting_bool("check_update", true) {
        glib::spawn_future_local(async {
            let _ = check(false).await;
        });
    }
}

/// 菜单「检查更新…」：打开关于页并联网检查一次。
pub fn check_now() {
    crate::features::settings::open(Some("about"));
    let pages: Vec<Rc<AboutPage>> = PAGES.with(|p| p.borrow().iter().filter_map(Weak::upgrade).collect());
    if let Some(p) = pages.last() {
        p.run_check(true);
    }
}

/// update.check：记下结果，刷新状态栏入口与打开着的关于页。
async fn check(refresh: bool) -> Result<Value, RpcError> {
    let p = if refresh { json!({"refresh": true}) } else { json!({}) };
    let r = call("update.check", p).await?;
    LAST.with(|l| *l.borrow_mut() = r.clone());
    publish(&r);
    Ok(r)
}

fn publish(r: &Value) {
    if let Some(m) = crate::app::main() {
        m.status.set_update(if api::b(r, "newer") { Some(api::s(r, "latest").to_string()) } else { None });
    }
    let pages: Vec<Rc<AboutPage>> = PAGES.with(|p| {
        let mut v = p.borrow_mut();
        v.retain(|w| w.strong_count() > 0);
        v.iter().filter_map(Weak::upgrade).collect()
    });
    for p in pages {
        if !p.busy.get() {
            p.render(r);
        }
    }
}

struct AboutPage {
    /// 「当前版本 · 上次检查」与结果
    status: gtk::Label,
    check_btn: gtk::Button,
    spinner: gtk::Spinner,
    /// 新版本卡片
    card: gtk::Box,
    /// 下载 / 安装过程中（自动检查的结果不覆盖卡片）
    busy: Cell<bool>,
    dl_req: Cell<u64>,
}

/// 设置 → 关于。
pub fn page() -> gtk::Widget {
    let root = util::vbox(8);
    let hello = ctx().hello.borrow().clone();
    // 标题：图标、名称、一句介绍
    let head = util::hbox(14);
    head.set_margin_bottom(10);
    let logo = icons::image("logo", 44);
    logo.add_css_class("lemi-accent");
    head.append(&logo);
    let titles = util::vbox(2);
    titles.set_valign(gtk::Align::Center);
    let name = util::label("Lemi");
    name.add_css_class("lemi-title");
    titles.append(&name);
    titles.append(&util::muted(&tr("linux.about.comments")));
    head.append(&titles);
    root.append(&head);

    root.append(&section(&tr("client.about.version")));
    let g = group();
    let core = api::s(&hello, "version").to_string();
    g.add(&tr("client.about.version"), "", &util::label(&format!("{} · core {core}", crate::app::VERSION)));
    g.add(&tr("client.about.protocol"), "", &util::label(&hello.get("protocol").map(|v| v.to_string()).unwrap_or_default()));
    g.add("GTK", "", &util::label(&format!("{}.{}.{}", gtk::major_version(), gtk::minor_version(), gtk::micro_version())));
    let data_dir = api::s(&hello, "data_dir").to_string();
    let drow = util::hbox(6);
    let dl = util::label(&data_dir);
    dl.set_selectable(true);
    dl.set_ellipsize(gtk::pango::EllipsizeMode::Middle);
    dl.set_hexpand(true);
    drow.append(&dl);
    let open_dir = util::icon_button("folder", &tr("client.about.open_data_dir"));
    {
        let dir = data_dir.clone();
        open_dir.connect_clicked(move |b| {
            if !dir.is_empty() {
                let uri = gtk::gio::File::for_path(&dir).uri();
                util::open_uri(util::root_window(b).as_ref(), &uri);
            }
        });
    }
    drow.append(&open_dir);
    g.add(&tr("client.about.data_dir"), "", &drow);
    root.append(&g.grid);

    // 在线升级
    let uh = util::hbox(6);
    uh.append(&section(&tr("linux.about.update")));
    root.append(&uh);
    let srow = util::hbox(10);
    let spinner = util::spinner();
    spinner.set_visible(false);
    let status = util::label("");
    status.set_xalign(0.0);
    status.set_wrap(true);
    status.set_max_width_chars(60);
    status.set_hexpand(true);
    let check_btn = util::button(Some("refresh"), &tr("client.update.check"));
    srow.append(&spinner);
    srow.append(&status);
    srow.append(&check_btn);
    root.append(&srow);
    let card = util::vbox(10);
    card.set_margin_top(6);
    card.set_visible(false);
    root.append(&card);
    let auto = gtk::CheckButton::with_label(&tr("client.settings.check_update"));
    auto.set_active(ctx().setting_bool("check_update", true));
    auto.set_margin_top(4);
    auto.connect_toggled(|b| ctx().update_settings(json!({"check_update": b.is_active()})));
    root.append(&auto);

    // 诊断：复制核心日志
    root.append(&section(&tr("client.about.diagnostics")));
    let lrow = util::hbox(8);
    let ll = util::label(&tr("client.about.logs"));
    ll.set_hexpand(true);
    ll.set_xalign(0.0);
    lrow.append(&ll);
    let copy_logs = util::button(Some("copy"), &tr("client.about.copy_logs"));
    copy_logs.connect_clicked(|_| {
        glib::spawn_future_local(async {
            match call("core.logs", json!({"tail": 2000})).await {
                Ok(v) => {
                    let text: String = api::arr(&v, "lines")
                        .iter()
                        .map(|l| format!("{} {} {}", util::format_time(api::i(l, "at")), api::s(l, "level"), api::s(l, "text")))
                        .collect::<Vec<_>>()
                        .join("\n");
                    util::copy_text(&text);
                    util::toast_ok(&tr("common.copied"));
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    });
    lrow.append(&copy_logs);
    root.append(&lrow);

    let p = Rc::new(AboutPage { status, check_btn: check_btn.clone(), spinner, card, busy: Cell::new(false), dl_req: Cell::new(0) });
    PAGES.with(|v| v.borrow_mut().push(Rc::downgrade(&p)));
    {
        let w = Rc::downgrade(&p);
        check_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.run_check(true);
            }
        });
    }
    // 先显示上次的结果，再按设置自动检查（关着时只取上次的结果，不联网）
    let last = LAST.with(|l| l.borrow().clone());
    p.render(&last);
    p.run_check(false);
    // 页面挂在控件上（只引用子控件，不成环），关掉设置窗口时一起释放
    unsafe {
        root.set_data("lemi-about", p);
    }
    root.upcast()
}

impl AboutPage {
    fn run_check(self: &Rc<Self>, refresh: bool) {
        if self.busy.get() {
            return;
        }
        self.spinner.set_visible(true);
        self.spinner.start();
        self.check_btn.set_sensitive(false);
        if refresh {
            self.status.set_text(&tr("client.update.checking"));
        }
        let w = Rc::downgrade(self);
        glib::spawn_future_local(async move {
            let r = check(refresh).await;
            let Some(p) = w.upgrade() else { return };
            p.spinner.stop();
            p.spinner.set_visible(false);
            p.check_btn.set_sensitive(true);
            match r {
                Ok(v) => p.render(&v),
                Err(e) => {
                    p.status.set_text(&trf!("client.update.failed", error = e.text()));
                    p.status.add_css_class("lemi-danger");
                }
            }
        });
    }

    /// 按 update.check 的结果显示状态行与新版本卡片。
    fn render(self: &Rc<Self>, r: &Value) {
        self.status.remove_css_class("lemi-danger");
        let hello = ctx().hello.borrow().clone();
        let current = { let c = api::s(r, "current"); if c.is_empty() { api::s(&hello, "version").to_string() } else { c.to_string() } };
        let mut line = trf!("client.update.current", version = current);
        let checked = api::i(r, "checked_at");
        if !r.is_null() && !api::b(r, "newer") && checked > 0 && api::s(r, "error").is_empty() {
            line = format!("{line} · {}", tr("client.update.latest"));
        }
        if checked > 0 {
            line = format!("{line} · {}", trf!("client.update.last_checked", time = util::format_time(checked)));
        }
        self.status.set_text(&line);
        let err = api::s(r, "error");
        if !err.is_empty() && !api::b(r, "newer") {
            self.status.set_text(&format!("{line}\n{}", trf!("client.update.failed", error = err)));
        }
        util::clear_box(&self.card);
        if !api::b(r, "newer") {
            self.card.set_visible(false);
            return;
        }
        self.card.set_visible(true);
        self.card.add_css_class("lemi-card");
        let top = util::hbox(8);
        let t = util::label(&trf!("client.update.available", version = api::s(r, "latest")));
        t.add_css_class("lemi-heading");
        top.append(&t);
        let published = api::i(r, "published_at");
        if published > 0 {
            let d = util::muted(&util::format_time(published));
            d.set_wrap(false);
            top.append(&d);
        }
        top.append(&util::spacer());
        let url = api::s(r, "url").to_string();
        if !url.is_empty() {
            let view = util::button(Some("external-link"), &tr("client.update.view_release"));
            view.add_css_class("flat");
            view.connect_clicked(move |b| util::open_uri(util::root_window(b).as_ref(), &url));
            top.append(&view);
        }
        self.card.append(&top);
        let notes = api::s(r, "notes");
        if !notes.trim().is_empty() {
            let nl = util::muted(&tr("client.update.notes"));
            nl.add_css_class("lemi-small");
            self.card.append(&nl);
            // 发布说明直接排在卡片里（设置页本身可以滚动，不再套一层滚动区）
            let md = MarkdownView::new("local");
            md.set_text(notes, false);
            let holder = util::vbox(0);
            holder.append(&md.root);
            self.card.append(&holder);
            unsafe {
                holder.set_data("lemi-md", md);
            }
        }
        if !api::b(r, "can_install") {
            let reason = api::s(r, "reason");
            self.card.append(&util::message_box("hint", &trf!("client.update.cannot_install", reason = reason)));
            return;
        }
        // 能在线安装：下载（已下载并校验过的跳过）→ 安装并重启 / 包管理器命令
        let actions = util::hbox(8);
        let action = api::s(r, "action").to_string();
        let downloaded = api::s(r, "downloaded").to_string();
        let go = if !downloaded.is_empty() && action == "restart" { util::primary(&tr("client.update.install_restart")) } else { util::primary(&tr("client.update.download")) };
        actions.append(&go);
        if action == "restart" {
            actions.append(&util::info_tip(&tr("client.update.quit_notice")));
        }
        self.card.append(&actions);
        let progress = util::vbox(4);
        progress.set_visible(false);
        self.card.append(&progress);
        let state: Rc<RefCell<Option<String>>> = Rc::new(RefCell::new(if downloaded.is_empty() { None } else { Some(downloaded) }));
        let w = Rc::downgrade(self);
        go.connect_clicked(move |b| {
            let Some(p) = w.upgrade() else { return };
            b.set_sensitive(false);
            let (action, state, progress, b) = (action.clone(), state.clone(), progress.clone(), b.clone());
            glib::spawn_future_local(async move {
                p.busy.set(true);
                let known = state.borrow().clone();
                match known {
                    Some(path) => p.install(&path).await,
                    None => {
                        if let Some(path) = p.download(&progress).await {
                            *state.borrow_mut() = Some(path.clone());
                            if action == "restart" {
                                b.set_label(&tr("client.update.install_restart"));
                            } else {
                                p.install(&path).await;
                            }
                        }
                    }
                }
                b.set_sensitive(true);
                p.busy.set(false);
            });
        });
    }

    /// update.download：进度、可取消；签名或哈希不对时醒目提示。返回下载好的安装包路径。
    async fn download(self: &Rc<Self>, progress: &gtk::Box) -> Option<String> {
        util::clear_box(progress);
        progress.set_visible(true);
        let row = util::hbox(8);
        let text = util::label(&trf!("client.update.downloading", percent = 0));
        text.set_hexpand(true);
        text.set_xalign(0.0);
        let cancel = gtk::Button::with_label(&tr("client.update.cancel"));
        cancel.add_css_class("flat");
        row.append(&text);
        row.append(&cancel);
        let bar = gtk::ProgressBar::new();
        progress.append(&row);
        progress.append(&bar);
        let op = format!("linux-update-{}", glib::monotonic_time());
        let sub = {
            let (op, bar, text) = (op.clone(), bar.clone(), text.clone());
            rpc().on("file.progress", move |p| {
                if api::s(p, "op") != op {
                    return;
                }
                let total = api::i(p, "total");
                if total > 0 {
                    let f = (api::i(p, "done") as f64 / total as f64).clamp(0.0, 1.0);
                    bar.set_fraction(f);
                    text.set_text(&trf!("client.update.downloading", percent = (f * 100.0).floor() as i64));
                } else {
                    bar.pulse();
                }
            })
        };
        let (id, fut) = rpc().call_with_id("update.download", json!({"op": op}));
        self.dl_req.set(id);
        cancel.connect_clicked(move |b| {
            b.set_sensitive(false);
            rpc().cancel(id);
        });
        let r = fut.await;
        rpc().off(sub);
        util::clear_box(progress);
        match r {
            Ok(v) => {
                progress.set_visible(false);
                Some(api::s(&v, "path").to_string())
            }
            Err(e) if e.code == "canceled" => {
                progress.set_visible(false);
                None
            }
            Err(e) if e.code == "update_bad_signature" => {
                progress.append(&util::message_box("error", &tr("client.update.verify_failed")));
                None
            }
            Err(e) => {
                progress.append(&util::message_box("error", &trf!("client.update.download_failed", error = e.text())));
                None
            }
        }
    }

    /// update.apply：解压版先做退出前的确认，收到 quit 立即退出（替换程序已由核心启动）；
    /// deb / rpm 显示包管理器命令与「复制命令」，不退出。
    async fn install(self: &Rc<Self>, path: &str) {
        let manual = LAST.with(|l| api::s(&l.borrow(), "action") == "manual");
        let main = crate::app::main();
        if !manual {
            if let Some(m) = &main {
                if !crate::app::close::confirm_quit(m).await {
                    return;
                }
            }
        }
        match call("update.apply", json!({"path": path, "pid": std::process::id()})).await {
            Ok(r) if api::s(&r, "action") == "quit" => {
                if let Some(m) = &main {
                    crate::app::close::quit_now(m);
                }
            }
            Ok(r) => self.show_manual(&r),
            Err(e) if e.code == "update_bad_signature" => self.card.append(&util::message_box("error", &tr("client.update.verify_failed"))),
            Err(e) => self.card.append(&util::message_box("error", &e.text())),
        }
    }

    fn show_manual(&self, r: &Value) {
        // 再点一次只换掉上次显示的命令
        let mut c = self.card.first_child();
        while let Some(w) = c {
            c = w.next_sibling();
            if w.widget_name() == "lemi-update-manual" {
                self.card.remove(&w);
            }
        }
        let bx = util::vbox(6);
        bx.set_widget_name("lemi-update-manual");
        bx.set_margin_top(4);
        let t = util::label(&tr("client.update.manual_title"));
        t.add_css_class("lemi-heading");
        bx.append(&t);
        let hint = util::label(&tr("client.update.manual_hint"));
        hint.set_wrap(true);
        hint.set_max_width_chars(70);
        hint.set_xalign(0.0);
        bx.append(&hint);
        let command = api::s(r, "command").to_string();
        let row = util::hbox(8);
        let cmd = util::label(&command);
        cmd.add_css_class("lemi-mono");
        cmd.add_css_class("lemi-hintbox");
        cmd.set_selectable(true);
        cmd.set_wrap(true);
        cmd.set_wrap_mode(gtk::pango::WrapMode::Char);
        cmd.set_hexpand(true);
        cmd.set_xalign(0.0);
        row.append(&cmd);
        let copy = util::button(Some("copy"), &tr("client.update.copy_command"));
        copy.set_valign(gtk::Align::Center);
        copy.connect_clicked(move |_| {
            util::copy_text(&command);
            util::toast_ok(&tr("common.copied"));
        });
        row.append(&copy);
        bx.append(&row);
        self.card.append(&bx);
    }
}

/// 自测：关于页（不联网：先关掉自动检查，update.check 只回上次的结果）。
pub async fn selftest(rep: &mut Report, _env: &Env) {
    let before = ctx().setting_bool("check_update", true);
    ctx().update_settings(json!({"check_update": false}));
    // 等核心记下设置再查（否则 update.check 可能先到、按旧设置联网）
    let _ = call("core.settings.set", json!({"check_update": false})).await;
    let hello = ctx().hello.borrow().clone();
    let r = call("update.check", json!({})).await;
    rep.check(
        "update.check",
        match r {
            Ok(v) if api::s(&v, "current") == api::s(&hello, "version") => Ok(format!("current {} · can_install {} · {}", api::s(&v, "current"), api::b(&v, "can_install"), api::s(&v, "reason"))),
            Ok(v) => Err(format!("current {:?} != hello {:?}", api::s(&v, "current"), api::s(&hello, "version"))),
            Err(e) => Err(format!("{} ({})", e.text(), e.code)),
        },
    );
    if let Some((win, stack)) = crate::features::settings::window_for_selftest() {
        win.set_default_size(980, 700);
        stack.set_visible_child_name("about");
        crate::app::selftest::settle(win.upcast_ref(), 1200).await;
        rep.shot("settings-about", &win, None).await;
        win.close();
    }
    ctx().update_settings(json!({"check_update": before}));
}
