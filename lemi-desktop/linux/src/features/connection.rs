//! 连接新建 / 编辑（与网页版 ConnectionDialog 一致）：按驱动 `Info.form` 通用渲染（常规、SSL/TLS、高级分组），
//! SSH 隧道、代理、AI 档位与库表白名单、环境、文件夹、颜色、只读、备注；测试连接（SSH 主机指纹首次确认 / 变化警告）。
//! SQLite：上传的文件（`file.upload`）、服务器白名单目录里的文件，本机服务器另可直接打开电脑上的文件（§5.3）。

use std::cell::RefCell;
use std::path::PathBuf;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::{Conn, DriverInfo, FormField};
use crate::core::rpc::call;
use crate::core::{icons, tr};
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::form::{Custom, CustomFactory, FormRenderer};
use crate::widgets::util;

/// SQLite 文件选择：上传的文件 / 服务器目录 / 本机文件（仅本机服务器）。
struct SqlitePicker {
    root: gtk::Box,
    mode: Rc<util::Segmented>,
    uploads: gtk::Box,
    server_files: gtk::Box,
    local_path: gtk::Entry,
    choice: Rc<RefCell<String>>,
}

impl SqlitePicker {
    fn new(server: &str, ws: &str, current: &str, local_path: &str) -> Rc<Self> {
        let is_local = ctx().server(server).map(|s| s.is_local()).unwrap_or(false);
        let mut opts: Vec<(&str, String)> = vec![("upload", tr("conn.sqliteUploaded")), ("server", tr("conn.sqliteServer"))];
        if is_local {
            opts.insert(0, ("local", tr("client.local_file")));
        }
        let initial = if !local_path.is_empty() {
            "local"
        } else if current.starts_with("upload:") || current.is_empty() {
            if is_local && current.is_empty() {
                "local"
            } else {
                "upload"
            }
        } else {
            "server"
        };
        let o: Vec<(&str, &str)> = opts.iter().map(|(a, b)| (*a, b.as_str())).collect();
        let mode = util::Segmented::new(&o, initial);
        let root = util::vbox(8);
        root.append(&mode.widget);
        let stack = gtk::Stack::new();
        stack.set_vhomogeneous(false);
        let uploads = util::vbox(4);
        let server_files = util::vbox(4);
        let local_box = util::vbox(4);
        let local_row = util::hbox(6);
        let local_path_e = util::entry(local_path, &tr("client.local_file_path"));
        local_path_e.set_hexpand(true);
        let browse = util::button(Some("folder"), &tr("linux.form.chooseFile"));
        local_row.append(&local_path_e);
        local_row.append(&browse);
        local_box.append(&local_row);
        local_box.append(&util::muted(&tr("client.local_file_desc")));
        let up_sw = gtk::ScrolledWindow::new();
        up_sw.set_child(Some(&uploads));
        up_sw.set_max_content_height(200);
        up_sw.set_propagate_natural_height(true);
        let up_box = util::vbox(6);
        up_box.append(&up_sw);
        let upload_btn = util::button(Some("upload"), &tr("conn.sqliteUpload"));
        upload_btn.set_halign(gtk::Align::Start);
        up_box.append(&upload_btn);
        let sv_sw = gtk::ScrolledWindow::new();
        sv_sw.set_child(Some(&server_files));
        sv_sw.set_max_content_height(220);
        sv_sw.set_propagate_natural_height(true);
        stack.add_named(&local_box, Some("local"));
        stack.add_named(&up_box, Some("upload"));
        stack.add_named(&sv_sw, Some("server"));
        stack.set_visible_child_name(initial);
        root.append(&stack);
        let p = Rc::new(SqlitePicker { root, mode: mode.clone(), uploads, server_files, local_path: local_path_e.clone(), choice: Rc::new(RefCell::new(current.to_string())) });
        {
            let stack = stack.clone();
            mode.connect_changed(move |m| stack.set_visible_child_name(m));
        }
        {
            let e = local_path_e.clone();
            browse.connect_clicked(move |b| {
                let e = e.clone();
                let parent = util::root_window(b);
                glib::spawn_future_local(async move {
                    let (fs, fa) = sqlite_filter_names();
                    if let Some(path) = dialogs::open_file(parent.as_ref(), &tr("client.open_sqlite_title"), &[(&fs, SQLITE_GLOBS), (&fa, &["*"])]).await {
                        e.set_text(&path.to_string_lossy());
                    }
                });
            });
        }
        {
            let w = Rc::downgrade(&p);
            let server = server.to_string();
            let ws = ws.to_string();
            upload_btn.connect_clicked(move |b| {
                let Some(p) = w.upgrade() else { return };
                let server = server.clone();
                let ws = ws.clone();
                let parent = util::root_window(b);
                let b = b.clone();
                glib::spawn_future_local(async move {
                    let Some(path) = dialogs::open_file(parent.as_ref(), &tr("conn.sqliteUpload"), &[("SQLite", &["*.sqlite", "*.sqlite3", "*.db", "*.db3"])]).await else { return };
                    b.set_sensitive(false);
                    let r = call("file.upload", json!({"server": server, "path": format!("/api/v1/workspaces/{}/sqlite-files", api::enc(&ws)), "file": path.to_string_lossy()})).await;
                    b.set_sensitive(true);
                    match r {
                        Ok(v) => {
                            p.choice.replace(api::s(&v, "ref").to_string());
                            p.load(&server, &ws).await;
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            });
        }
        let w = Rc::downgrade(&p);
        let server = server.to_string();
        let ws = ws.to_string();
        glib::spawn_future_local(async move {
            if let Some(p) = w.upgrade() {
                p.load(&server, &ws).await;
            }
        });
        p
    }

    async fn load(self: &Rc<Self>, server: &str, ws: &str) {
        let files = api::get(server, &format!("/workspaces/{}/sqlite-files", api::enc(ws))).await;
        let dirs = api::get(server, &format!("/workspaces/{}/sqlite-dirs", api::enc(ws))).await;
        util::clear_box(&self.uploads);
        util::clear_box(&self.server_files);
        let mut first: Option<gtk::CheckButton> = None;
        let size = |n: i64| util::format_bytes(n as f64);
        let mut radio = |label: &str, meta: &str, value: String, target: &gtk::Box| {
            let row = util::hbox(8);
            let rb = gtk::CheckButton::with_label(label);
            if let Some(f) = &first {
                rb.set_group(Some(f));
            } else {
                first = Some(rb.clone());
            }
            rb.set_active(*self.choice.borrow() == value);
            let choice = self.choice.clone();
            rb.connect_toggled(move |b| {
                if b.is_active() {
                    choice.replace(value.clone());
                }
            });
            rb.set_hexpand(true);
            row.append(&rb);
            let m = util::muted(meta);
            m.add_css_class("lemi-small");
            row.append(&m);
            target.append(&row);
        };
        match files {
            Ok(v) => {
                let list = api::arr(&v, "files");
                if list.is_empty() {
                    self.uploads.append(&util::muted(&tr("conn.sqliteNoUploads")));
                }
                for f in list {
                    radio(api::s(f, "name"), &size(api::i(f, "size")), format!("upload:{}", api::s(f, "id")), &self.uploads);
                }
            }
            Err(e) => self.uploads.append(&util::message_box("error", &e.text())),
        }
        match dirs {
            Ok(v) => {
                let list = api::arr(&v, "dirs");
                if list.is_empty() {
                    self.server_files.append(&util::muted(&tr("conn.sqliteNoDirs")));
                }
                for d in list {
                    let base = api::s(d, "path").to_string();
                    let h = util::label(&base);
                    h.add_css_class("lemi-mono");
                    h.add_css_class("lemi-muted");
                    self.server_files.append(&h);
                    let err = api::s(d, "error");
                    if !err.is_empty() {
                        self.server_files.append(&util::message_box("error", err));
                    }
                    for f in api::arr(d, "files") {
                        let path = api::s(f, "path").to_string();
                        let rel = path.strip_prefix(&base).map(|s| s.trim_start_matches('/').to_string()).unwrap_or(path.clone());
                        radio(&rel, &size(api::i(f, "size")), path, &self.server_files);
                    }
                }
            }
            Err(e) => self.server_files.append(&util::message_box("error", &e.text())),
        }
    }

    /// 写进连接参数：本机文件用 file_mode=local_path + path，其余写 file。
    fn apply(&self, params: &mut Map<String, Value>) {
        if self.mode.value() == "local" {
            params.insert("file_mode".into(), json!("local_path"));
            params.insert("path".into(), json!(self.local_path.text().trim()));
            params.insert("file".into(), json!(""));
        } else {
            params.remove("file_mode");
            params.remove("path");
            params.insert("file".into(), json!(self.choice.borrow().clone()));
        }
    }
}

struct DialogState {
    server: String,
    ws: String,
    conn: Option<Conn>,
    driver: DriverInfo,
    name: gtk::Entry,
    env: gtk::DropDown,
    env_opts: Vec<(String, String)>,
    folder: gtk::Entry,
    color: gtk::DropDown,
    color_opts: Vec<(String, String)>,
    forms: Vec<Rc<FormRenderer>>,
    sqlite: RefCell<Option<Rc<SqlitePicker>>>,
    ssh: Rc<SshForm>,
    proxy: Rc<ProxyForm>,
    ai_level: RefCell<String>,
    ai_allow: gtk::TextView,
    read_only: gtk::Switch,
    notes: gtk::TextView,
}

struct SshForm {
    enabled: gtk::Switch,
    host: gtk::Entry,
    port: gtk::Entry,
    user: gtk::Entry,
    auth: gtk::DropDown,
    password: gtk::PasswordEntry,
    key: gtk::TextView,
    passphrase: gtk::PasswordEntry,
    host_key: gtk::Label,
    host_key_value: RefCell<String>,
    confirm: gtk::Box,
    root: gtk::Box,
}

struct ProxyForm {
    kind: gtk::DropDown,
    host: gtk::Entry,
    port: gtk::Entry,
    user: gtk::Entry,
    password: gtk::PasswordEntry,
    root: gtk::Box,
}

fn s_of(v: &Value, k: &str) -> String {
    match v.get(k) {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Number(n)) => n.to_string(),
        _ => String::new(),
    }
}

/// 新建（conn 为 None）或编辑连接。
pub fn open_dialog(server: &str, ws: &str, conn: Option<Conn>, folder: &str) {
    let server = server.to_string();
    let ws = ws.to_string();
    let folder = folder.to_string();
    glib::spawn_future_local(async move {
        let drivers = match ctx().drivers(&server).await {
            Ok(d) => d,
            Err(e) => {
                util::toast_error(&e.text());
                return;
            }
        };
        let driver = match &conn {
            Some(c) => drivers.iter().find(|d| d.id == c.driver).cloned(),
            None => pick_driver(&drivers).await,
        };
        let Some(driver) = driver else { return };
        edit(&server, &ws, conn, driver, &folder).await;
    });
}

/// 选数据库类型。
async fn pick_driver(drivers: &[DriverInfo]) -> Option<DriverInfo> {
    let d = Dialog::new(None, &tr("conn.newTitle"), 560);
    d.content.append(&util::muted(&tr("conn.chooseType")));
    let flow = gtk::FlowBox::new();
    flow.set_selection_mode(gtk::SelectionMode::None);
    flow.set_max_children_per_line(4);
    flow.set_column_spacing(10);
    flow.set_row_spacing(10);
    let picked: Rc<RefCell<Option<DriverInfo>>> = Rc::new(RefCell::new(None));
    for dr in drivers {
        let b = gtk::Button::new();
        let bx = util::vbox(6);
        bx.set_margin_top(10);
        bx.set_margin_bottom(10);
        let icon = if icons::has(&dr.id) { dr.id.as_str() } else if dr.file_based { "file" } else { "server" };
        bx.append(&icons::image(icon, 24));
        bx.append(&gtk::Label::new(Some(&dr.name)));
        b.set_child(Some(&bx));
        b.set_size_request(120, -1);
        let p = picked.clone();
        let dr2 = dr.clone();
        let dd = d.clone();
        b.connect_clicked(move |_| {
            p.replace(Some(dr2.clone()));
            dd.respond("ok");
        });
        flow.insert(&b, -1);
    }
    d.content.append(&flow);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let r = d.run().await;
    d.close();
    if r.as_deref() == Some("ok") {
        picked.borrow().clone()
    } else {
        None
    }
}

async fn edit(server: &str, ws: &str, conn: Option<Conn>, driver: DriverInfo, folder: &str) {
    let title = if conn.is_some() { tr("conn.editTitle") } else { tr("conn.newTitle") };
    let d = Dialog::new(None, &format!("{title} · {}", driver.name), 680);
    d.window.set_default_height(560);
    let params = conn.as_ref().map(|c| c.params.clone()).unwrap_or_else(|| json!({}));
    let secrets: Vec<String> = conn.as_ref().map(|c| c.secrets_set.clone()).unwrap_or_default();
    // 新建时填默认值
    let mut values = params.clone();
    if conn.is_none() {
        if let Some(obj) = values.as_object_mut() {
            for f in &driver.form {
                if !obj.contains_key(&f.key) && !f.default.is_null() {
                    obj.insert(f.key.clone(), f.default.clone());
                }
            }
        }
    }
    let stack = gtk::Stack::new();
    stack.set_vexpand(true);
    let switcher = gtk::StackSwitcher::new();
    switcher.set_stack(Some(&stack));
    switcher.set_halign(gtk::Align::Center);
    d.content.append(&switcher);
    let sw = gtk::ScrolledWindow::new();
    sw.set_child(Some(&stack));
    sw.set_vexpand(true);
    sw.set_hscrollbar_policy(gtk::PolicyType::Never);
    d.content.append(&sw);

    // 常规
    let general = util::vbox(12);
    util::margin(&general, 4);
    let gtop = util::FormGrid::new();
    let name = util::entry(&conn.as_ref().map(|c| c.name.clone()).unwrap_or_else(|| driver.name.split(' ').next().unwrap_or("").to_string()), "");
    gtop.add(&tr("common.name"), "", &name);
    general.append(&gtop.grid);
    let sqlite_slot: Rc<RefCell<Option<Rc<SqlitePicker>>>> = Rc::new(RefCell::new(None));
    let custom: CustomFactory = {
        let slot = sqlite_slot.clone();
        let server = server.to_string();
        let ws = ws.to_string();
        let local_path = s_of(&params, "path");
        Rc::new(move |f: &FormField, v: &Value| {
            if f.kind == "sqlite_file" {
                let p = SqlitePicker::new(&server, &ws, v.as_str().unwrap_or(""), &local_path);
                slot.replace(Some(p.clone()));
                let pp = p.clone();
                return Some(Custom { widget: p.root.clone().upcast(), get: Box::new(move || json!(pp.choice.borrow().clone())) });
            }
            None
        })
    };
    let basic = FormRenderer::new(&driver.form, &values, &secrets, Some("basic"), Some(custom.clone()));
    general.append(&basic.root);
    let g2 = util::FormGrid::new();
    let env_opts: Vec<(String, String)> = vec![("".into(), tr("common.none")), ("prod".into(), tr("explorer.env.prod")), ("test".into(), tr("explorer.env.test")), ("dev".into(), tr("explorer.env.dev"))];
    let env = util::dropdown(&env_opts, &conn.as_ref().map(|c| c.env.clone()).unwrap_or_default());
    g2.add(&tr("conn.env"), &tr("conn.envHelp"), &env);
    let folder_e = util::entry(&conn.as_ref().map(|c| c.folder.clone()).unwrap_or_else(|| folder.to_string()), "");
    g2.add(&tr("conn.folder"), "", &folder_e);
    let colors = ["", "#d44c47", "#d9730d", "#cb912f", "#448361", "#337ea9", "#9065b0", "#c14c8a"];
    let color_opts: Vec<(String, String)> = colors.iter().map(|c| (c.to_string(), if c.is_empty() { tr("common.none") } else { c.to_string() })).collect();
    let color = util::dropdown(&color_opts, &conn.as_ref().map(|c| c.color.clone()).unwrap_or_default());
    g2.add(&tr("conn.color"), "", &color);
    general.append(&g2.grid);
    stack.add_titled(&general, Some("general"), &tr("conn.tabGeneral"));

    let mut forms = vec![basic.clone()];
    // SSL / TLS
    if driver.form.iter().any(|f| f.group == "tls") {
        let tls = FormRenderer::new(&driver.form, &values, &secrets, Some("tls"), Some(custom.clone()));
        let b = util::vbox(8);
        util::margin(&b, 4);
        b.append(&tls.root);
        stack.add_titled(&b, Some("tls"), "SSL / TLS");
        forms.push(tls);
    }
    // SSH 与代理
    let net = conn.as_ref().map(|c| c.network.clone()).unwrap_or(Value::Null);
    let ssh = ssh_form(net.get("ssh").cloned().unwrap_or(Value::Null), &secrets);
    let proxy = proxy_form(net.get("proxy").cloned().unwrap_or(Value::Null), &secrets);
    if driver.network {
        stack.add_titled(&ssh.root, Some("ssh"), &tr("conn.tabSSH"));
        stack.add_titled(&proxy.root, Some("proxy"), &tr("conn.tabProxy"));
    }
    // AI
    let ai = util::vbox(8);
    util::margin(&ai, 4);
    ai.append(&util::muted(&tr("conn.aiIntro")));
    let ai_level = Rc::new(RefCell::new(conn.as_ref().map(|c| c.ai_level.clone()).filter(|s| !s.is_empty()).unwrap_or_else(|| "read".into())));
    let full_ok = ctx().server(server).map(|s| s.system_flag("allow_ai_full_access")).unwrap_or(false);
    let mut first: Option<gtk::CheckButton> = None;
    for (v, l, desc) in [
        ("hidden", "conn.ai.hidden", "conn.ai.hiddenDesc"),
        ("read", "conn.ai.read", "conn.ai.readDesc"),
        ("write_confirm", "conn.ai.writeConfirm", "conn.ai.writeConfirmDesc"),
        ("write_auto", "conn.ai.writeAuto", "conn.ai.writeAutoDesc"),
        ("full", "conn.ai.full", "conn.ai.fullDesc"),
    ] {
        let row = util::vbox(2);
        row.add_css_class("lemi-card");
        let rb = gtk::CheckButton::with_label(&tr(l));
        if let Some(f) = &first {
            rb.set_group(Some(f));
        } else {
            first = Some(rb.clone());
        }
        rb.set_active(*ai_level.borrow() == v);
        if v == "full" && !full_ok {
            rb.set_sensitive(false);
        }
        let lv = ai_level.clone();
        rb.connect_toggled(move |b| {
            if b.is_active() {
                lv.replace(v.to_string());
            }
        });
        row.append(&rb);
        let dl = util::muted(&tr(desc));
        dl.add_css_class("lemi-small");
        dl.set_margin_start(26);
        row.append(&dl);
        ai.append(&row);
    }
    ai.append(&util::label_with_tip(&tr("conn.aiAllow"), &tr("conn.aiAllowHelp")));
    let (allow_sw, allow) = util::text_area(&conn.as_ref().map(|c| c.ai_allow.join("\n")).unwrap_or_default(), true, 3);
    ai.append(&allow_sw);
    stack.add_titled(&ai, Some("ai"), "AI");
    // 高级
    let adv = util::vbox(10);
    util::margin(&adv, 4);
    let advf = FormRenderer::new(&driver.form, &values, &secrets, Some("advanced"), Some(custom.clone()));
    adv.append(&advf.root);
    forms.push(advf);
    let ro_row = util::hbox(8);
    let read_only = gtk::Switch::new();
    read_only.set_active(conn.as_ref().map(|c| c.read_only).unwrap_or(false));
    ro_row.append(&read_only);
    ro_row.append(&util::label(&tr("conn.readOnly")));
    ro_row.append(&util::info_tip(&tr("conn.readOnlyHelp")));
    adv.append(&ro_row);
    adv.append(&util::label(&tr("conn.notes")));
    let (notes_sw, notes) = util::text_area(&conn.as_ref().map(|c| c.notes.clone()).unwrap_or_default(), false, 3);
    adv.append(&notes_sw);
    stack.add_titled(&adv, Some("advanced"), &tr("common.advanced"));

    let msg = util::message_box("error", "");
    msg.set_visible(false);
    d.content.append(&msg);
    let test_btn = util::button(Some("plug"), &tr("conn.test"));
    d.footer_start.append(&test_btn);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let save = d.add_button(&tr("common.save"), "save", "primary");
    d.set_default(&save);

    let st = Rc::new(DialogState {
        server: server.to_string(),
        ws: ws.to_string(),
        conn: conn.clone(),
        driver: driver.clone(),
        name,
        env,
        env_opts,
        folder: folder_e,
        color,
        color_opts,
        forms,
        sqlite: RefCell::new(sqlite_slot.borrow().clone()),
        ssh,
        proxy,
        ai_level: RefCell::new(ai_level.borrow().clone()),
        ai_allow: allow,
        read_only,
        notes,
    });
    {
        let st2 = st.clone();
        let lv = ai_level.clone();
        let d2 = d.clone();
        let msg2 = msg.clone();
        let stack2 = stack.clone();
        test_btn.connect_clicked(move |b| {
            st2.ai_level.replace(lv.borrow().clone());
            let st = st2.clone();
            let msg = msg2.clone();
            let stack = stack2.clone();
            let b = b.clone();
            let _ = &d2;
            glib::spawn_future_local(async move {
                b.set_sensitive(false);
                test(&st, &msg, &stack).await;
                b.set_sensitive(true);
            });
        });
    }
    loop {
        let r = d.run().await;
        if r.as_deref() != Some("save") {
            d.close();
            return;
        }
        st.ai_level.replace(ai_level.borrow().clone());
        if let Some(missing) = st.forms.iter().find_map(|f| f.missing_required()) {
            msg.set_text(&format!("{}：{}", tr("common.required"), missing));
            msg.set_visible(true);
            continue;
        }
        save.set_sensitive(false);
        let body = payload(&st);
        let res = match &st.conn {
            Some(c) => api::put(&st.server, &format!("/connections/{}", api::enc(&c.id)), body).await,
            None => api::post(&st.server, &format!("/workspaces/{}/connections", api::enc(&st.ws)), body).await,
        };
        save.set_sensitive(true);
        match res {
            Ok(_) => {
                d.close();
                ctx().invalidate_conns(&st.server);
                if let Some(m) = crate::app::main() {
                    m.sidebar.explorer.reload_workspace(&st.server, &st.ws);
                }
                let _ = call("lang.invalidate", json!({"server": st.server, "connection_id": st.conn.as_ref().map(|c| c.id.clone()).unwrap_or_default()})).await;
                return;
            }
            Err(e) => {
                msg.remove_css_class("lemi-okbox");
                msg.add_css_class("lemi-errorbox");
                msg.set_text(&e.text());
                msg.set_visible(true);
            }
        }
    }
}

fn ssh_form(v: Value, secrets: &[String]) -> Rc<SshForm> {
    let root = util::vbox(10);
    util::margin(&root, 4);
    let row = util::hbox(8);
    let enabled = gtk::Switch::new();
    enabled.set_active(v.get("enabled").and_then(Value::as_bool).unwrap_or(false));
    row.append(&enabled);
    row.append(&util::label(&tr("conn.sshEnable")));
    row.append(&util::info_tip(&tr("conn.sshHelp")));
    root.append(&row);
    let g = util::FormGrid::new();
    let host = util::entry(&s_of(&v, "host"), "");
    let port = util::entry(&{
        let p = s_of(&v, "port");
        if p.is_empty() {
            "22".into()
        } else {
            p
        }
    }, "22");
    let user = util::entry(&s_of(&v, "user"), "");
    let auth_opts: Vec<(String, String)> = vec![("password".into(), tr("auth.password")), ("key".into(), tr("conn.sshKey"))];
    let auth = util::dropdown(&auth_opts, &{
        let a = s_of(&v, "auth_type");
        if a.is_empty() {
            "password".into()
        } else {
            a
        }
    });
    let kept = |k: &str| if secrets.iter().any(|s| s == k) { tr("conn.secretKept") } else { String::new() };
    let password = util::password_entry(&kept("ssh.password"));
    let (key_sw, key) = util::text_area("", true, 4);
    let passphrase = util::password_entry(&kept("ssh.passphrase"));
    g.add(&tr("conn.sshHost"), "", &host);
    g.add(&tr("conn.port"), "", &port);
    g.add(&tr("auth.username"), "", &user);
    g.add(&tr("conn.sshAuth"), "", &auth);
    g.add(&tr("auth.password"), "", &password);
    g.add(&tr("conn.sshKey"), "", &key_sw);
    g.add(&tr("conn.sshPassphrase"), "", &passphrase);
    let hk_value = s_of(&v, "host_key");
    let host_key = gtk::Label::new(Some(&if hk_value.is_empty() { tr("conn.sshHostKeyNone") } else { hk_value.clone() }));
    host_key.add_css_class("lemi-mono");
    host_key.set_wrap(true);
    host_key.set_wrap_mode(gtk::pango::WrapMode::Char);
    host_key.set_xalign(0.0);
    host_key.set_selectable(true);
    g.add(&tr("conn.sshHostKey"), &tr("conn.sshHostKeyHelp"), &host_key);
    root.append(&g.grid);
    let confirm = util::vbox(6);
    confirm.set_visible(false);
    root.append(&confirm);
    let f = Rc::new(SshForm { enabled, host, port, user, auth, password, key, passphrase, host_key, host_key_value: RefCell::new(hk_value), confirm, root });
    {
        let grid = g.grid.clone();
        let sw = f.enabled.clone();
        let upd = move || grid.set_sensitive(sw.is_active());
        upd();
        let grid = g.grid.clone();
        f.enabled.connect_active_notify(move |s| grid.set_sensitive(s.is_active()));
    }
    f
}

fn proxy_form(v: Value, secrets: &[String]) -> Rc<ProxyForm> {
    let root = util::vbox(10);
    util::margin(&root, 4);
    let g = util::FormGrid::new();
    let kind_opts: Vec<(String, String)> = vec![("".into(), tr("conn.proxyNone")), ("socks5".into(), "SOCKS5".into()), ("http".into(), "HTTP CONNECT".into())];
    let kind = util::dropdown(&kind_opts, &s_of(&v, "type"));
    let host = util::entry(&s_of(&v, "host"), "");
    let port = util::entry(&{
        let p = s_of(&v, "port");
        if p.is_empty() || p == "0" {
            "1080".into()
        } else {
            p
        }
    }, "");
    let user = util::entry(&s_of(&v, "username"), "");
    let password = util::password_entry(&if secrets.iter().any(|s| s == "proxy.password") { tr("conn.secretKept") } else { String::new() });
    g.add(&tr("conn.proxyType"), &tr("conn.proxyHelp"), &kind);
    g.add(&tr("conn.proxyHost"), "", &host);
    g.add(&tr("conn.port"), "", &port);
    g.add(&format!("{} ({})", tr("auth.username"), tr("common.optional")), "", &user);
    g.add(&tr("auth.password"), "", &password);
    root.append(&g.grid);
    Rc::new(ProxyForm { kind, host, port, user, password, root })
}

fn payload(st: &DialogState) -> Value {
    let mut params = Map::new();
    for f in &st.forms {
        if let Value::Object(m) = f.values() {
            params.extend(m);
        }
    }
    if let Some(p) = st.sqlite.borrow().as_ref() {
        p.apply(&mut params);
    }
    let mut network = Map::new();
    if st.driver.network {
        let s = &st.ssh;
        let auth_opts = ["password", "key"];
        let auth = auth_opts.get(s.auth.selected() as usize).copied().unwrap_or("password");
        network.insert(
            "ssh".into(),
            json!({
                "enabled": s.enabled.is_active(), "host": s.host.text().trim(), "port": s.port.text().trim().parse::<i64>().unwrap_or(22),
                "user": s.user.text().trim(), "auth_type": auth, "password": s.password.text().to_string(),
                "private_key": util::text_of(&s.key), "passphrase": s.passphrase.text().to_string(), "host_key": s.host_key_value.borrow().clone(),
            }),
        );
        let p = &st.proxy;
        let kinds = ["", "socks5", "http"];
        network.insert(
            "proxy".into(),
            json!({
                "type": kinds.get(p.kind.selected() as usize).copied().unwrap_or(""), "host": p.host.text().trim(),
                "port": p.port.text().trim().parse::<i64>().unwrap_or(0), "username": p.user.text().trim(), "password": p.password.text().to_string(),
            }),
        );
    }
    let allow: Vec<String> = util::text_of(&st.ai_allow).split(['\n', ',']).map(|s| s.trim().to_string()).filter(|s| !s.is_empty()).collect();
    json!({
        "name": st.name.text().trim(), "driver": st.driver.id, "params": params, "network": network,
        "color": util::dropdown_value(&st.color, &st.color_opts), "folder": st.folder.text().trim(),
        "env": util::dropdown_value(&st.env, &st.env_opts), "read_only": st.read_only.is_active(),
        "ai_level": st.ai_level.borrow().clone(), "ai_allow": allow, "notes": util::text_of(&st.notes),
    })
}

/// 测试连接；SSH 主机指纹未知或变化时在 SSH 页显示确认。
async fn test(st: &Rc<DialogState>, msg: &gtk::Label, stack: &gtk::Stack) {
    let mut body = payload(st);
    body["id"] = json!(st.conn.as_ref().map(|c| c.id.clone()).unwrap_or_default());
    msg.set_visible(false);
    match api::post(&st.server, &format!("/workspaces/{}/connections/test", api::enc(&st.ws)), body).await {
        Ok(r) => {
            let sv = r.get("server").cloned().unwrap_or(Value::Null);
            msg.remove_css_class("lemi-errorbox");
            msg.add_css_class("lemi-okbox");
            msg.set_text(&trf!("explorer.testOk", product = api::s(&sv, "product"), version = api::s(&sv, "version"), ms = api::i(&r, "latency_ms")));
            msg.set_visible(true);
        }
        Err(e) if api::is_host_key_error(&e) => {
            let fp = api::s(&e.extra, "fingerprint").to_string();
            let kt = api::s(&e.extra, "key_type").to_string();
            let mismatch = e.code == "ssh_host_key_mismatch";
            let c = &st.ssh.confirm;
            util::clear_box(c);
            let box_ = util::message_box(if mismatch { "error" } else { "info" }, &format!("{}\n{kt} {fp}", if mismatch { tr("conn.hostKeyMismatch") } else { tr("conn.hostKeyFirst") }));
            c.append(&box_);
            let trust = if mismatch { util::danger_button(&tr("conn.trustHostKey")) } else { util::primary(&tr("conn.trustHostKey")) };
            trust.set_halign(gtk::Align::Start);
            c.append(&trust);
            c.set_visible(true);
            stack.set_visible_child_name("ssh");
            let st2 = st.clone();
            let msg = msg.clone();
            let stack = stack.clone();
            trust.connect_clicked(move |_| {
                st2.ssh.host_key_value.replace(fp.clone());
                st2.ssh.host_key.set_text(&fp);
                st2.ssh.confirm.set_visible(false);
                let st = st2.clone();
                let msg = msg.clone();
                let stack = stack.clone();
                glib::spawn_future_local(async move {
                    Box::pin(test(&st, &msg, &stack)).await;
                });
            });
        }
        Err(e) => {
            msg.remove_css_class("lemi-okbox");
            msg.add_css_class("lemi-errorbox");
            msg.set_text(&e.text());
            msg.set_visible(true);
        }
    }
}

/// 打开电脑上的 SQLite 文件（§5.3）：在本机建（或复用同路径的）连接并在对象树里展开。
const SQLITE_GLOBS: &[&str] = &["*.sqlite", "*.sqlite3", "*.db", "*.db3"];

/// SQLite 文件对话框的两个过滤器名称（SQLite 数据库、所有文件）。
fn sqlite_filter_names() -> (String, String) {
    (tr("client.sqlite_filter"), tr("client.all_files"))
}

/// 「打开 / 新建 SQLite 文件」菜单：选好路径后就地建（或复用）本机连接（§5.3）。
pub fn open_sqlite_dialog(create: bool) {
    glib::spawn_future_local(async move {
        let parent = crate::app::main_window();
        let (fs, fa) = sqlite_filter_names();
        let filters: [(&str, &[&str]); 2] = [(&fs, SQLITE_GLOBS), (&fa, &["*"])];
        let path = if create {
            dialogs::save_file(parent.as_ref(), &tr("client.new_sqlite_title"), "data.sqlite", &filters).await
        } else {
            dialogs::open_file(parent.as_ref(), &tr("client.open_sqlite_title"), &filters).await
        };
        if let Some(p) = path {
            open_sqlite_file(p);
        }
    });
}

/// 就地打开本机的 SQLite 文件：同一路径已有本机连接就复用，否则新建（file_mode = local_path），然后在对象树里展开它。
pub fn open_sqlite_file(path: PathBuf) {
    glib::spawn_future_local(async move {
        let Some(s) = ctx().server("local") else { return };
        let Some(ws) = s.workspaces().into_iter().find(|w| w.my_role == "owner").or_else(|| s.workspaces().into_iter().next()) else { return };
        let p = std::fs::canonicalize(&path).unwrap_or(path.clone()).to_string_lossy().to_string();
        let list = match ctx().load_conns("local", &ws.id).await {
            Ok(l) => l,
            Err(e) => {
                util::toast_error(&e.text());
                return;
            }
        };
        let reveal = |conn_id: &str| {
            if let Some(m) = crate::app::main() {
                m.sidebar.explorer.reload_workspace("local", &ws.id);
                m.sidebar.explorer.reveal_connection("local", &ws.id, conn_id);
            }
        };
        if let Some(c) = list.conns.iter().find(|c| c.driver == "sqlite" && api::s(&c.params, "file_mode") == "local_path" && api::s(&c.params, "path") == p) {
            util::toast_info(&tr("client.sqlite_reused"));
            reveal(&c.id);
            return;
        }
        let name = path.file_name().map(|n| n.to_string_lossy().to_string()).unwrap_or_else(|| "SQLite".into());
        let body = json!({"name": name, "driver": "sqlite", "params": {"file_mode": "local_path", "path": p}, "network": {}, "ai_level": "read", "ai_allow": [], "env": "", "folder": "", "color": "", "read_only": false, "notes": ""});
        match api::post("local", &format!("/workspaces/{}/connections", api::enc(&ws.id)), body).await {
            Ok(v) => {
                ctx().invalidate_conns("local");
                let id = api::s(v.get("connection").unwrap_or(&v), "id").to_string();
                util::toast_ok(&crate::trf!("client.sqlite_opened", name = name));
                reveal(&id);
            }
            Err(e) => util::toast_error(&e.text()),
        }
    });
}
