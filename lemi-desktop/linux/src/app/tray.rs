//! 系统托盘（§9.5）：StatusNotifierItem + com.canonical.dbusmenu，经 zbus 注册到 org.kde.StatusNotifierWatcher。
//! 会话总线上没有 StatusNotifierWatcher 时托盘不可用（关窗选项「最小化到系统托盘」禁用并说明原因）。
//!
//! zbus 跑在自己的线程里；菜单点击经 async-channel 交回 GTK 主线程执行。图标用核心图标集里的 logo
//! 画成位图（IconPixmap），不依赖图标主题。菜单：显示主窗口、对外服务开关、复制访问地址、正在运行的任务数、退出。

use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Arc, Mutex};

use gtk::glib;
use gtk::prelude::*;
use serde_json::Value as Json;
use zbus::object_server::SignalEmitter;
use zbus::zvariant::{OwnedObjectPath, OwnedValue, StructureBuilder, Type, Value};

use crate::core::ctx::ctx;
use crate::core::{icons, palette, tr};

static AVAILABLE: AtomicBool = AtomicBool::new(false);

/// 桌面是否支持托盘（检测完成前为 false）。
pub fn available() -> bool {
    AVAILABLE.load(Ordering::SeqCst)
}

#[derive(Clone, Default)]
struct TrayState {
    title: String,
    tooltip: String,
    pixmaps: Vec<(i32, i32, Vec<u8>)>,
    service_on: bool,
    url: String,
    running: i64,
    l_show: String,
    l_service: String,
    l_copy: String,
    l_running: String,
    l_quit: String,
    revision: u32,
}

enum Cmd {
    Show,
    ToggleService,
    CopyUrl,
    Quit,
}

enum Update {
    Changed,
    Stop,
}

thread_local! {
    static SHARED: std::cell::RefCell<Option<(Arc<Mutex<TrayState>>, std::sync::mpsc::Sender<Update>)>> = const { std::cell::RefCell::new(None) };
}

// ---------- D-Bus 接口 ----------

struct Item {
    state: Arc<Mutex<TrayState>>,
    tx: async_channel::Sender<Cmd>,
}

#[zbus::interface(name = "org.kde.StatusNotifierItem")]
impl Item {
    #[zbus(property)]
    fn category(&self) -> String {
        "ApplicationStatus".into()
    }
    #[zbus(property)]
    fn id(&self) -> String {
        "lemi".into()
    }
    #[zbus(property)]
    fn title(&self) -> String {
        self.state.lock().map(|s| s.title.clone()).unwrap_or_default()
    }
    #[zbus(property)]
    fn status(&self) -> String {
        "Active".into()
    }
    #[zbus(property)]
    fn window_id(&self) -> i32 {
        0
    }
    #[zbus(property)]
    fn icon_name(&self) -> String {
        String::new()
    }
    #[zbus(property)]
    fn icon_pixmap(&self) -> Vec<(i32, i32, Vec<u8>)> {
        self.state.lock().map(|s| s.pixmaps.clone()).unwrap_or_default()
    }
    #[zbus(property)]
    fn overlay_icon_name(&self) -> String {
        String::new()
    }
    #[zbus(property)]
    fn attention_icon_name(&self) -> String {
        String::new()
    }
    #[zbus(property)]
    fn tool_tip(&self) -> (String, Vec<(i32, i32, Vec<u8>)>, String, String) {
        let s = self.state.lock().map(|s| s.clone()).unwrap_or_default();
        (String::new(), Vec::new(), s.title, s.tooltip)
    }
    #[zbus(property)]
    fn item_is_menu(&self) -> bool {
        false
    }
    #[zbus(property)]
    fn menu(&self) -> OwnedObjectPath {
        OwnedObjectPath::try_from("/MenuBar").expect("path")
    }

    fn activate(&self, _x: i32, _y: i32) {
        let _ = self.tx.send_blocking(Cmd::Show);
    }
    fn secondary_activate(&self, _x: i32, _y: i32) {
        let _ = self.tx.send_blocking(Cmd::Show);
    }
    fn context_menu(&self, _x: i32, _y: i32) {}
    fn scroll(&self, _delta: i32, _orientation: String) {}

    #[zbus(signal)]
    async fn new_tool_tip(emitter: &SignalEmitter<'_>) -> zbus::Result<()>;
    #[zbus(signal)]
    async fn new_title(emitter: &SignalEmitter<'_>) -> zbus::Result<()>;
}

type Props = HashMap<String, OwnedValue>;

#[derive(Type, serde::Serialize)]
struct Layout(i32, Props, Vec<OwnedValue>);

struct Menu {
    state: Arc<Mutex<TrayState>>,
    tx: async_channel::Sender<Cmd>,
}

fn ov<'a>(v: impl Into<Value<'a>>) -> OwnedValue {
    OwnedValue::try_from(v.into()).unwrap_or_else(|_| OwnedValue::from(0i32))
}

fn item_props(s: &TrayState, id: i32) -> Props {
    let mut p = Props::new();
    match id {
        1 => {
            p.insert("label".into(), ov(s.l_show.as_str()));
        }
        2 | 5 | 7 => {
            p.insert("type".into(), ov("separator"));
        }
        3 => {
            p.insert("label".into(), ov(s.l_service.as_str()));
        }
        4 => {
            p.insert("label".into(), ov(s.l_copy.as_str()));
            p.insert("enabled".into(), ov(s.service_on && !s.url.is_empty()));
        }
        6 => {
            p.insert("label".into(), ov(s.l_running.as_str()));
            p.insert("enabled".into(), ov(false));
            p.insert("visible".into(), ov(s.running > 0));
        }
        8 => {
            p.insert("label".into(), ov(s.l_quit.as_str()));
        }
        _ => {}
    }
    p
}

fn child(id: i32, props: Props) -> OwnedValue {
    let built = StructureBuilder::new().add_field(id).append_field(Value::from(props)).append_field(Value::from(Vec::<Value>::new())).build();
    match built {
        Ok(s) => ov(Value::Structure(s)),
        Err(_) => ov(0i32),
    }
}

#[zbus::interface(name = "com.canonical.dbusmenu")]
impl Menu {
    #[zbus(property)]
    fn version(&self) -> u32 {
        3
    }
    #[zbus(property)]
    fn text_direction(&self) -> String {
        "ltr".into()
    }
    #[zbus(property)]
    fn status(&self) -> String {
        "normal".into()
    }
    #[zbus(property)]
    fn icon_theme_path(&self) -> Vec<String> {
        Vec::new()
    }

    fn get_layout(&self, parent_id: i32, _depth: i32, _names: Vec<String>) -> (u32, Layout) {
        let s = self.state.lock().map(|s| s.clone()).unwrap_or_default();
        let mut root_props = Props::new();
        root_props.insert("children-display".into(), ov("submenu"));
        if parent_id != 0 {
            return (s.revision, Layout(parent_id, item_props(&s, parent_id), Vec::new()));
        }
        let kids: Vec<OwnedValue> = (1..=8).map(|i| child(i, item_props(&s, i))).collect();
        (s.revision, Layout(0, root_props, kids))
    }

    fn get_group_properties(&self, ids: Vec<i32>, _names: Vec<String>) -> Vec<(i32, Props)> {
        let s = self.state.lock().map(|s| s.clone()).unwrap_or_default();
        let ids = if ids.is_empty() { (1..=8).collect() } else { ids };
        ids.into_iter().map(|i| (i, item_props(&s, i))).collect()
    }

    fn get_property(&self, id: i32, name: String) -> OwnedValue {
        let s = self.state.lock().map(|s| s.clone()).unwrap_or_default();
        item_props(&s, id).remove(&name).unwrap_or_else(|| ov(""))
    }

    fn event(&self, id: i32, event_id: String, _data: OwnedValue, _timestamp: u32) {
        if event_id != "clicked" {
            return;
        }
        let cmd = match id {
            1 => Cmd::Show,
            3 => Cmd::ToggleService,
            4 => Cmd::CopyUrl,
            8 => Cmd::Quit,
            _ => return,
        };
        let _ = self.tx.send_blocking(cmd);
    }

    fn event_group(&self, events: Vec<(i32, String, OwnedValue, u32)>) -> Vec<i32> {
        for (id, ev, data, ts) in events {
            self.event(id, ev, data, ts);
        }
        Vec::new()
    }

    fn about_to_show(&self, _id: i32) -> bool {
        false
    }

    fn about_to_show_group(&self, _ids: Vec<i32>) -> (Vec<i32>, Vec<i32>) {
        (Vec::new(), Vec::new())
    }

    #[zbus(signal)]
    async fn layout_updated(emitter: &SignalEmitter<'_>, revision: u32, parent: i32) -> zbus::Result<()>;
}

// ---------- 主线程这边 ----------

fn snapshot(rev: u32) -> TrayState {
    let svc = ctx().service();
    let on = svc.get("enabled").and_then(Json::as_bool).unwrap_or(false);
    let url = svc.get("urls").and_then(Json::as_array).and_then(|a| a.first()).and_then(Json::as_str).unwrap_or("").to_string();
    let running = crate::app::main().map(|m| if m.ai.is_running() { 1 } else { 0 }).unwrap_or(0);
    let accent = palette::color("accent");
    let white = gtk::gdk::RGBA::new(1.0, 1.0, 1.0, 1.0);
    let pixmaps = [16, 22, 24, 32, 48]
        .iter()
        .filter_map(|&s| icons::render_argb(if icons::has("logo") { "logo" } else { "database" }, s, &white, Some(&accent)).map(|d| (s, s, d)))
        .collect();
    TrayState {
        title: "Lemi".into(),
        tooltip: if on { format!("{}\n{url}", tr("service.enabled")) } else { tr("service.disabled") },
        pixmaps,
        service_on: on,
        url,
        running,
        l_show: tr("client.tray.show"),
        l_service: if on { tr("client.tray.service_off") } else { tr("client.tray.service_on") },
        l_copy: tr("client.tray.copy_url"),
        l_running: crate::trf!("client.tray.tasks", n = running),
        l_quit: tr("client.tray.quit"),
        revision: rev,
    }
}

/// 启动托盘线程：检测 StatusNotifierWatcher，有就注册。
pub fn init() {
    if SHARED.with(|s| s.borrow().is_some()) {
        return;
    }
    let state = Arc::new(Mutex::new(snapshot(1)));
    let (cmd_tx, cmd_rx) = async_channel::unbounded::<Cmd>();
    let (up_tx, up_rx) = std::sync::mpsc::channel::<Update>();
    SHARED.with(|s| *s.borrow_mut() = Some((state.clone(), up_tx)));
    let st = state.clone();
    let spawned = std::thread::Builder::new().name("lemi-tray".into()).spawn(move || {
        if let Err(e) = serve(st, cmd_tx, up_rx) {
            AVAILABLE.store(false, Ordering::SeqCst);
            if std::env::var_os("LEMI_DEBUG").is_some() {
                eprintln!("lemi: 托盘不可用：{e}");
            }
        }
    });
    if spawned.is_err() {
        return;
    }
    glib::spawn_future_local(async move {
        while let Ok(cmd) = cmd_rx.recv().await {
            let Some(m) = crate::app::main() else { continue };
            match cmd {
                Cmd::Show => {
                    m.window.set_visible(true);
                    m.window.present();
                }
                Cmd::ToggleService => crate::features::settings::toggle_service(),
                Cmd::CopyUrl => {
                    let url = ctx().service().get("urls").and_then(Json::as_array).and_then(|a| a.first()).and_then(Json::as_str).unwrap_or("").to_string();
                    crate::widgets::util::copy_text(&url);
                }
                Cmd::Quit => super::close::quit(&m),
            }
        }
    });
}

fn serve(state: Arc<Mutex<TrayState>>, tx: async_channel::Sender<Cmd>, updates: std::sync::mpsc::Receiver<Update>) -> zbus::Result<()> {
    let conn = zbus::blocking::Connection::session()?;
    // 没有 StatusNotifierWatcher（GNOME 默认不带托盘）时不注册
    let has: bool = conn
        .call_method(Some("org.freedesktop.DBus"), "/org/freedesktop/DBus", Some("org.freedesktop.DBus"), "NameHasOwner", &("org.kde.StatusNotifierWatcher",))?
        .body()
        .deserialize()?;
    if !has {
        return Err(zbus::Error::Failure("no StatusNotifierWatcher".into()));
    }
    let name = format!("org.kde.StatusNotifierItem-{}-1", std::process::id());
    let conn = zbus::blocking::connection::Builder::session()?
        .name(name.as_str())?
        .serve_at("/StatusNotifierItem", Item { state: state.clone(), tx: tx.clone() })?
        .serve_at("/MenuBar", Menu { state: state.clone(), tx })?
        .build()?;
    conn.call_method(Some("org.kde.StatusNotifierWatcher"), "/StatusNotifierWatcher", Some("org.kde.StatusNotifierWatcher"), "RegisterStatusNotifierItem", &(name.as_str(),))?;
    AVAILABLE.store(true, Ordering::SeqCst);
    while let Ok(u) = updates.recv() {
        match u {
            Update::Stop => break,
            Update::Changed => {
                let rev = state.lock().map(|s| s.revision).unwrap_or(1);
                if let Ok(iface) = conn.object_server().interface::<_, Menu>("/MenuBar") {
                    let _ = zbus::block_on(Menu::layout_updated(iface.signal_emitter(), rev, 0));
                }
                if let Ok(iface) = conn.object_server().interface::<_, Item>("/StatusNotifierItem") {
                    let _ = zbus::block_on(Item::new_tool_tip(iface.signal_emitter()));
                    let _ = zbus::block_on(Item::new_title(iface.signal_emitter()));
                }
            }
        }
    }
    Ok(())
}

/// 状态变了（对外服务、任务数）：更新菜单与提示。
pub fn refresh() {
    let shared = SHARED.with(|s| s.borrow().clone());
    let Some((state, tx)) = shared else { return };
    let rev = state.lock().map(|s| s.revision + 1).unwrap_or(1);
    let snap = snapshot(rev);
    if let Ok(mut s) = state.lock() {
        *s = snap;
    }
    let _ = tx.send(Update::Changed);
}

pub fn shutdown() {
    let shared = SHARED.with(|s| s.borrow_mut().take());
    if let Some((_, tx)) = shared {
        let _ = tx.send(Update::Stop);
    }
}
