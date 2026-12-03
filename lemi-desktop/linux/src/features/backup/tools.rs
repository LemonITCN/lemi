//! 设置 → 实例管理 → 数据库工具（同网页版 ToolsPage.vue 与 tools.ts，spec §23.2）：按工具族（MySQL、PostgreSQL、MongoDB）
//! 分区，每族显示本机平台与下载地址、清单里各版本的状态（镜像预装 / 已下载 / 可下载 / 本平台没有）与占用，下载、删除；
//! 以及指定服务器上已安装的客户端（这一族的程序全部指定，全空为取消；要求二次验证，Lemi 运行 --version 读取版本号）。

use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::{fmt_bytes, heading_with_tip, notice, tr_or, Switcher};
use crate::core::{api, tr};
use crate::features::settings::{current, section, with_reauth};
use crate::trf;
use crate::widgets::{dialogs, util};

struct Tools {
    server: String,
    root: gtk::Box,
    switch_box: gtk::Box,
    switcher: RefCell<Option<Rc<Switcher>>>,
    facts: gtk::Box,
    downloads_head: gtk::Box,
    warn: gtk::Box,
    table: gtk::Box,
    custom_head: gtk::Box,
    form: gtk::Box,
    paths: RefCell<Vec<(String, gtk::Entry)>>,
    custom_state: gtk::Box,
    save: gtk::Button,
    families: RefCell<Vec<Value>>,
    base_url: RefCell<String>,
    /// 当前显示的族
    current: RefCell<String>,
    /// 正在下载的「族/版本」
    installing: RefCell<String>,
    loaded: Cell<bool>,
}

thread_local! {
    /// 当前打开的工具页（自测等加载完再截图、切换工具族）
    static CURRENT: RefCell<Option<Weak<Tools>>> = const { RefCell::new(None) };
}

fn current_tools() -> Option<Rc<Tools>> {
    CURRENT.with(|c| c.borrow().as_ref().and_then(|w| w.upgrade()))
}

/// 工具页是否已经读到状态（自测用）。
pub fn loaded() -> bool {
    current_tools().map(|t| t.loaded.get()).unwrap_or(false)
}

/// 切到某个工具族（自测用）；返回有没有这一族。
pub fn select_family(id: &str) -> bool {
    let Some(t) = current_tools() else { return false };
    if !t.families.borrow().iter().any(|f| api::s(f, "id") == id) {
        return false;
    }
    if let Some(sw) = t.switcher.borrow().as_ref() {
        sw.select(id);
    }
    t.show_family(id);
    true
}

/// 工具族的显示名：有词条（backup.tools.family.<id>）用词条，否则用服务端的名称。
fn family_label(f: &Value) -> String {
    let id = api::s(f, "id");
    let name = api::s(f, "name");
    tr_or(&format!("backup.tools.family.{id}"), if name.is_empty() { id } else { name })
}

pub fn page() -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, _, _)) = current() else { return root.upcast() };
    let head = util::hbox(2);
    head.append(&section(&tr("backup.tools.title")));
    let tip = util::info_tip(&tr("backup.tools.introAll"));
    tip.set_valign(gtk::Align::Start);
    head.append(&tip);
    root.append(&head);
    let switch_box = util::hbox(0);
    root.append(&switch_box);
    let facts = util::hbox(20);
    facts.set_margin_top(4);
    root.append(&facts);
    let downloads_head = util::hbox(0);
    downloads_head.set_margin_top(14);
    root.append(&downloads_head);
    let warn = util::vbox(0);
    root.append(&warn);
    let table = util::vbox(0);
    root.append(&table);
    let custom_head = util::hbox(0);
    custom_head.set_margin_top(18);
    root.append(&custom_head);
    let form = util::vbox(0);
    root.append(&form);
    let custom_state = util::vbox(0);
    root.append(&custom_state);
    let save = util::primary(&tr("common.save"));
    save.set_halign(gtk::Align::Start);
    save.set_margin_top(8);
    save.set_visible(false);
    root.append(&save);

    let t = Rc::new(Tools {
        server,
        root: root.clone(),
        switch_box,
        switcher: RefCell::new(None),
        facts,
        downloads_head,
        warn,
        table,
        custom_head,
        form,
        paths: RefCell::new(Vec::new()),
        custom_state,
        save,
        families: RefCell::new(Vec::new()),
        base_url: RefCell::new(String::new()),
        current: RefCell::new("mysql".into()),
        installing: RefCell::new(String::new()),
        loaded: Cell::new(false),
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
        glib::spawn_future_local(async move { t2.load(true).await });
    }
    // 页面持有状态（按钮回调里只有弱引用）
    let keep = t.clone();
    root.connect_destroy(move |_| {
        let _ = &keep;
    });
    root.upcast()
}

impl Tools {
    /// 读各工具族的状态。`reset_paths`：用已保存的路径重填表单（下载、删除之后不重填，免得丢掉正在填的路径）。
    async fn load(self: &Rc<Self>, reset_paths: bool) {
        match api::get(&self.server, "/admin/dumptools").await {
            Ok(st) => {
                let fams = api::arr(&st, "families").to_vec();
                *self.base_url.borrow_mut() = api::s(&st, "base_url").to_string();
                let cur = self.current.borrow().clone();
                if !fams.iter().any(|f| api::s(f, "id") == cur) {
                    if let Some(f) = fams.first() {
                        *self.current.borrow_mut() = api::s(f, "id").to_string();
                    }
                }
                *self.families.borrow_mut() = fams;
                self.render_switcher();
                self.render(reset_paths);
            }
            Err(e) => {
                util::clear_box(&self.table);
                self.table.append(&util::message_box("error", &e.text()));
            }
        }
        self.loaded.set(true);
    }

    /// 族的切换按钮（MySQL / PostgreSQL / MongoDB）。
    fn render_switcher(self: &Rc<Self>) {
        util::clear_box(&self.switch_box);
        let opts: Vec<(String, String)> = self.families.borrow().iter().map(|f| (api::s(f, "id").to_string(), family_label(f))).collect();
        if opts.len() < 2 {
            *self.switcher.borrow_mut() = None;
            return;
        }
        let sw = Switcher::new(&opts, &self.current.borrow());
        let w = Rc::downgrade(self);
        sw.connect_changed(move |id| {
            if let Some(t) = w.upgrade() {
                t.show_family(id);
            }
        });
        self.switch_box.append(&sw.widget);
        *self.switcher.borrow_mut() = Some(sw);
    }

    fn show_family(self: &Rc<Self>, id: &str) {
        *self.current.borrow_mut() = id.to_string();
        self.render(true);
    }

    fn family(&self) -> Option<Value> {
        let cur = self.current.borrow().clone();
        self.families.borrow().iter().find(|f| api::s(f, "id") == cur).cloned()
    }

    fn render(self: &Rc<Self>, reset_paths: bool) {
        let Some(f) = self.family() else { return };
        let fid = api::s(&f, "id").to_string();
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
        self.facts.append(&fact(&tr("backup.tools.platform"), api::s(&f, "platform")));
        let url = fact(&tr("backup.tools.baseUrl"), &self.base_url.borrow());
        url.set_hexpand(true);
        self.facts.append(&url);
        // 官方客户端：说明（这一族有哪些程序、怎么选版本）放进「i」气泡
        util::clear_box(&self.downloads_head);
        let help = tr_or(&format!("backup.tools.familyHelp.{fid}"), "");
        let h = heading_with_tip(&tr("backup.tools.downloads"), &help);
        self.downloads_head.append(&h);
        util::clear_box(&self.warn);
        let pe = api::s(&f, "platform_error");
        if !pe.is_empty() {
            self.warn.append(&notice("warning", "warning", pe));
        }
        self.render_versions(&f);
        // 指定服务器上的客户端：这一族的每个程序一个路径
        util::clear_box(&self.custom_head);
        let programs: Vec<String> = api::arr(&f, "programs").iter().filter_map(|x| x.as_str().map(String::from)).collect();
        let tip = trf!("backup.tools.customHelpFamily", programs = programs.join(" / "));
        self.custom_head.append(&heading_with_tip(&tr("backup.tools.custom"), &tip));
        let typed: Vec<(String, String)> = self.paths.borrow().iter().map(|(p, e)| (p.clone(), e.text().to_string())).collect();
        util::clear_box(&self.form);
        self.paths.borrow_mut().clear();
        let g = util::FormGrid::new();
        let custom = f.get("custom").cloned().unwrap_or(Value::Null);
        for p in &programs {
            let saved = api::s(&custom, p).to_string();
            let text = if reset_paths { saved } else { typed.iter().find(|(x, _)| x == p).map(|(_, v)| v.clone()).unwrap_or(saved) };
            let e = util::entry(&text, &format!("/usr/bin/{p}"));
            e.add_css_class("lemi-mono");
            g.add(&trf!("backup.tools.path", p = p), "", &e);
            self.paths.borrow_mut().push((p.clone(), e));
        }
        self.form.append(&g.grid);
        util::clear_box(&self.custom_state);
        let cv = api::s(&f, "custom_version");
        if !cv.is_empty() {
            self.custom_state.append(&notice("success", "success", &trf!("backup.tools.customVersion", v = cv)));
        }
        let ce = api::s(&f, "custom_error");
        if !ce.is_empty() {
            self.custom_state.append(&notice("warning", "warning", &trf!("backup.tools.customError", e = ce)));
        }
        self.save.set_visible(!programs.is_empty());
    }

    /// 清单里的各版本：状态、占用、下载 / 删除。
    fn render_versions(self: &Rc<Self>, f: &Value) {
        util::clear_box(&self.table);
        let fid = api::s(f, "id").to_string();
        let versions = api::arr(f, "versions");
        if versions.is_empty() {
            let l = util::muted(&tr("backup.tools.none"));
            l.add_css_class("lemi-hintbox");
            self.table.append(&l);
            return;
        }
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
                let key = format!("{fid}/{ver}");
                let busy = installing == key;
                let b = util::button(Some("download"), &if busy { tr("backup.tools.installing") } else { tr("backup.tools.install") });
                b.set_sensitive(installing.is_empty());
                let w = Rc::downgrade(self);
                let (fid2, ver2) = (fid.clone(), ver.clone());
                b.connect_clicked(move |_| {
                    let Some(t) = w.upgrade() else { return };
                    let (fid, ver) = (fid2.clone(), ver2.clone());
                    glib::spawn_future_local(async move { t.install(&fid, &ver).await });
                });
                acts.append(&b);
            }
            if installed && api::s(v, "source") != "preinstalled" {
                let b = gtk::Button::with_label(&tr("backup.tools.remove"));
                b.add_css_class("flat");
                let w = Rc::downgrade(self);
                let (fid2, ver2) = (fid.clone(), ver.clone());
                b.connect_clicked(move |_| {
                    let Some(t) = w.upgrade() else { return };
                    let (fid, ver) = (fid2.clone(), ver2.clone());
                    glib::spawn_future_local(async move { t.remove(&fid, &ver).await });
                });
                acts.append(&b);
            }
            g.attach(&acts, 4, r, 1, 1);
        }
        frame.set_child(Some(&g));
        self.table.append(&frame);
    }

    fn version_path(f: &str, v: &str) -> String {
        format!("/admin/dumptools/{}/{}", api::enc(f), api::enc(v))
    }

    async fn install(self: &Rc<Self>, f: &str, v: &str) {
        *self.installing.borrow_mut() = format!("{f}/{v}");
        if let Some(fam) = self.family() {
            self.render_versions(&fam);
        }
        let r = api::post(&self.server, &format!("{}/install", Self::version_path(f, v)), json!({})).await;
        self.installing.borrow_mut().clear();
        if let Err(e) = r {
            util::toast_error(&e.text());
        }
        self.load(false).await;
    }

    async fn remove(self: &Rc<Self>, f: &str, v: &str) {
        let name = self.families.borrow().iter().find(|x| api::s(x, "id") == f).map(family_label).unwrap_or_else(|| f.to_string());
        let parent = super::parent_of(&self.root);
        let msg = trf!("backup.tools.removeConfirmFamily", name = name, v = v);
        if !dialogs::confirm(parent.as_ref(), &tr("backup.tools.remove"), &msg, &tr("common.delete"), true).await {
            return;
        }
        match api::del(&self.server, &Self::version_path(f, v)).await {
            Ok(_) => self.load(false).await,
            Err(e) => util::toast_error(&e.text()),
        }
    }

    /// 保存这一族的程序路径（全部为空表示取消）；会被执行，所以要二次验证。
    async fn save_custom(self: &Rc<Self>) {
        let Some(f) = self.family() else { return };
        let fid = api::s(&f, "id").to_string();
        let mut body = Map::new();
        for (p, e) in self.paths.borrow().iter() {
            body.insert(p.clone(), json!(e.text().trim()));
        }
        let body = Value::Object(body);
        self.save.set_sensitive(false);
        let server = self.server.clone();
        let path = format!("/admin/dumptools/{}/custom", api::enc(&fid));
        let r = with_reauth(&server, || {
            let (s, p, b) = (server.clone(), path.clone(), body.clone());
            async move { api::put(&s, &p, b).await }
        })
        .await;
        self.save.set_sensitive(true);
        match r {
            Ok(_) => {
                util::toast_ok(&tr("common.saved"));
                self.load(true).await;
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }
}
