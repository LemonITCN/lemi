//! 设置 → 实例管理 → mysqldump 工具（同网页版 ToolsPage.vue）：本机平台与下载地址、清单里各版本的状态（镜像预装 / 已下载 /
//! 可下载 / 本平台没有）与占用，下载、删除；指定服务器上已安装的 mysqldump 与 mysql（要求二次验证，Lemi 读取版本号）。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::{fmt_bytes, notice};
use crate::core::{api, tr};
use crate::features::settings::{current, section, with_reauth};
use crate::trf;
use crate::widgets::{dialogs, util};

struct Tools {
    server: String,
    root: gtk::Box,
    table: gtk::Box,
    facts: gtk::Box,
    warn: gtk::Box,
    dump: gtk::Entry,
    mysql: gtk::Entry,
    custom_state: gtk::Box,
    save: gtk::Button,
    installing: RefCell<String>,
    pub loaded: std::cell::Cell<bool>,
}

thread_local! {
    /// 当前打开的工具页（自测等加载完再截图）
    static CURRENT: RefCell<Option<std::rc::Weak<Tools>>> = const { RefCell::new(None) };
}

/// 工具页是否已经读到状态（自测用）。
pub fn loaded() -> bool {
    CURRENT.with(|c| c.borrow().as_ref().and_then(|w| w.upgrade()).map(|t| t.loaded.get()).unwrap_or(false))
}

pub fn page() -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, _, _)) = current() else { return root.upcast() };
    let head = util::hbox(2);
    head.append(&section(&tr("backup.tools.title")));
    let tip = util::info_tip(&tr("backup.tools.intro"));
    tip.set_valign(gtk::Align::Start);
    head.append(&tip);
    root.append(&head);
    let facts = util::hbox(20);
    root.append(&facts);
    let warn = util::vbox(0);
    root.append(&warn);
    let table = util::vbox(0);
    table.set_margin_top(6);
    root.append(&table);

    let h2 = util::hbox(2);
    h2.set_margin_top(18);
    h2.append(&section(&tr("backup.tools.custom")));
    let tip = util::info_tip(&tr("backup.tools.customHelp"));
    tip.set_valign(gtk::Align::Start);
    h2.append(&tip);
    root.append(&h2);
    let g = util::FormGrid::new();
    let dump = util::entry("", "/usr/bin/mysqldump");
    dump.add_css_class("lemi-mono");
    let mysql = util::entry("", "/usr/bin/mysql");
    mysql.add_css_class("lemi-mono");
    g.add(&tr("backup.tools.mysqldump"), "", &dump);
    g.add(&tr("backup.tools.mysql"), "", &mysql);
    root.append(&g.grid);
    let custom_state = util::vbox(0);
    root.append(&custom_state);
    let save = util::primary(&tr("common.save"));
    save.set_halign(gtk::Align::Start);
    save.set_margin_top(8);
    root.append(&save);

    let t = Rc::new(Tools {
        server,
        root: root.clone(),
        table,
        facts,
        warn,
        dump,
        mysql,
        custom_state,
        save,
        installing: RefCell::new(String::new()),
        loaded: std::cell::Cell::new(false),
    });
    CURRENT.with(|c| *c.borrow_mut() = Some(Rc::downgrade(&t)));
    {
        let w = Rc::downgrade(&t);
        t.save.connect_clicked(move |_| {
            let Some(t) = w.upgrade() else { return };
            glib::spawn_future_local(async move { t.save_custom().await });
        });
    }
    {
        let t2 = t.clone();
        glib::spawn_future_local(async move { t2.load().await });
    }
    // 页面持有状态（按钮回调里只有弱引用）
    let keep = t.clone();
    root.connect_destroy(move |_| {
        let _ = &keep;
    });
    root.upcast()
}

impl Tools {
    async fn load(self: &Rc<Self>) {
        match api::get(&self.server, "/admin/dumptools").await {
            Ok(st) => self.render(&st),
            Err(e) => {
                util::clear_box(&self.table);
                self.table.append(&util::message_box("error", &e.text()));
            }
        }
        self.loaded.set(true);
    }

    fn render(self: &Rc<Self>, st: &Value) {
        // 本机平台、下载地址
        util::clear_box(&self.facts);
        let fact = |k: &str, v: &str| {
            let bx = util::hbox(6);
            let kl = util::label(k);
            kl.add_css_class("lemi-muted");
            bx.append(&kl);
            let vl = util::label(if v.is_empty() { "—" } else { v });
            vl.add_css_class("lemi-mono");
            vl.set_selectable(true);
            util::ellipsize(&vl);
            bx.append(&vl);
            bx
        };
        self.facts.append(&fact(&tr("backup.tools.platform"), api::s(st, "platform")));
        let url = fact(&tr("backup.tools.baseUrl"), api::s(st, "base_url"));
        url.set_hexpand(true);
        self.facts.append(&url);
        util::clear_box(&self.warn);
        let pe = api::s(st, "platform_error");
        if !pe.is_empty() {
            self.warn.append(&notice("warning", "warning", pe));
        }
        // 各版本
        util::clear_box(&self.table);
        let versions = api::arr(st, "versions");
        if versions.is_empty() {
            let l = util::muted(&tr("backup.tools.none"));
            l.add_css_class("lemi-hintbox");
            self.table.append(&l);
        } else {
            let frame = gtk::Frame::new(None);
            let g = gtk::Grid::new();
            g.set_column_spacing(24);
            g.set_row_spacing(0);
            let heads = [tr("backup.tools.version"), tr("backup.tools.series"), tr("backup.tools.state"), tr("backup.tools.size"), String::new()];
            for (c, h) in heads.iter().enumerate() {
                let l = util::label(h);
                l.add_css_class("lemi-muted");
                l.add_css_class("lemi-small");
                l.set_margin_top(8);
                l.set_margin_bottom(6);
                if c == 0 {
                    l.set_margin_start(12);
                }
                g.attach(&l, c as i32, 0, 1, 1);
            }
            let installing = self.installing.borrow().clone();
            for (i, v) in versions.iter().enumerate() {
                let r = (i as i32) * 2 + 2;
                g.attach(&gtk::Separator::new(gtk::Orientation::Horizontal), 0, r - 1, 5, 1);
                let ver = api::s(v, "version").to_string();
                let vl = util::label(&ver);
                vl.add_css_class("lemi-mono");
                vl.set_margin_start(12);
                vl.set_margin_top(9);
                vl.set_margin_bottom(9);
                g.attach(&vl, 0, r, 1, 1);
                g.attach(&util::label(api::s(v, "series")), 1, r, 1, 1);
                let installed = api::b(v, "installed");
                let state: gtk::Widget = if installed {
                    let t = if api::s(v, "source") == "preinstalled" { tr("backup.tools.preinstalled") } else { tr("backup.tools.installed") };
                    let b = util::badge(&t, "success");
                    b.set_halign(gtk::Align::Start);
                    b.upcast()
                } else if api::b(v, "available") {
                    let b = util::badge(&tr("backup.tools.available"), "");
                    b.set_halign(gtk::Align::Start);
                    b.upcast()
                } else {
                    let l = util::label(&tr("backup.tools.unavailable"));
                    l.add_css_class("lemi-muted");
                    l.upcast()
                };
                g.attach(&state, 2, r, 1, 1);
                g.attach(&util::label(&if installed { fmt_bytes(api::i(v, "size_bytes")) } else { String::new() }), 3, r, 1, 1);
                let acts = util::hbox(4);
                acts.set_halign(gtk::Align::End);
                acts.set_hexpand(true);
                acts.set_margin_end(8);
                acts.set_margin_top(5);
                acts.set_margin_bottom(5);
                if api::b(v, "available") && !installed {
                    let busy = installing == ver;
                    let b = util::button(Some("download"), &if busy { tr("backup.tools.installing") } else { tr("backup.tools.install") });
                    b.set_sensitive(installing.is_empty());
                    let w = Rc::downgrade(self);
                    let ver2 = ver.clone();
                    b.connect_clicked(move |_| {
                        let Some(t) = w.upgrade() else { return };
                        let ver = ver2.clone();
                        glib::spawn_future_local(async move { t.install(&ver).await });
                    });
                    acts.append(&b);
                }
                if installed && api::s(v, "source") != "preinstalled" {
                    let b = gtk::Button::with_label(&tr("backup.tools.remove"));
                    b.add_css_class("flat");
                    let w = Rc::downgrade(self);
                    let ver2 = ver.clone();
                    b.connect_clicked(move |_| {
                        let Some(t) = w.upgrade() else { return };
                        let ver = ver2.clone();
                        glib::spawn_future_local(async move { t.remove(&ver).await });
                    });
                    acts.append(&b);
                }
                g.attach(&acts, 4, r, 1, 1);
            }
            frame.set_child(Some(&g));
            self.table.append(&frame);
        }
        // 指定的客户端
        let custom = st.get("custom").cloned().unwrap_or(Value::Null);
        self.dump.set_text(api::s(&custom, "mysqldump_path"));
        self.mysql.set_text(api::s(&custom, "mysql_path"));
        util::clear_box(&self.custom_state);
        let cv = api::s(st, "custom_version");
        if !cv.is_empty() {
            self.custom_state.append(&notice("success", "success", &trf!("backup.tools.customVersion", v = cv)));
        }
        let ce = api::s(st, "custom_error");
        if !ce.is_empty() {
            self.custom_state.append(&notice("warning", "warning", &trf!("backup.tools.customError", e = ce)));
        }
    }

    async fn install(self: &Rc<Self>, v: &str) {
        *self.installing.borrow_mut() = v.to_string();
        self.load().await;
        let r = api::post(&self.server, &format!("/admin/dumptools/{}/install", api::enc(v)), json!({})).await;
        self.installing.borrow_mut().clear();
        if let Err(e) = r {
            util::toast_error(&e.text());
        }
        self.load().await;
    }

    async fn remove(self: &Rc<Self>, v: &str) {
        let parent = super::parent_of(&self.root);
        let ok = dialogs::confirm(parent.as_ref(), &tr("backup.tools.remove"), &trf!("backup.tools.removeConfirm", v = v), &tr("common.delete"), true).await;
        if !ok {
            return;
        }
        match api::del(&self.server, &format!("/admin/dumptools/{}", api::enc(v))).await {
            Ok(_) => self.load().await,
            Err(e) => util::toast_error(&e.text()),
        }
    }

    async fn save_custom(self: &Rc<Self>) {
        self.save.set_sensitive(false);
        let body = json!({"mysqldump_path": self.dump.text().trim(), "mysql_path": self.mysql.text().trim()});
        let server = self.server.clone();
        let r = with_reauth(&server, || {
            let (s, b) = (server.clone(), body.clone());
            async move { api::put(&s, "/admin/dumptools/custom", b).await }
        })
        .await;
        self.save.set_sensitive(true);
        match r {
            Ok(_) => {
                util::toast_ok(&tr("common.saved"));
                self.load().await;
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }
}
