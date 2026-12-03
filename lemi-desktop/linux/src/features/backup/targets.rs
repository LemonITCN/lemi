//! 存储目标（同网页版 TargetsPane.vue、TargetEditor.vue、BaiduAuth.vue、TargetsSettingsPage.vue）：
//!
//! - 卡片：类型、占用（Lemi 记录的汇总，可实际统计）、使用它的计划、测试连接、编辑、删除（被计划使用时不能删）；
//! - 编辑对话框：选类型（本地目录只对实例管理员开放）→ 按 `GET /backups/kinds` 的字段描述渲染配置（密钥只写不读、可清除）、
//!   测试连接（SFTP 首次连接确认主机指纹）、百度网盘扫码授权（设备码：二维码 + 用户码，按间隔轮询）；
//! - 设置 → 当前空间 → 存储目标：与备份页的「存储目标」是同一份数据。

use std::cell::{Cell, RefCell};
use std::rc::Rc;
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::{fmt_bytes, heading_with_tip, kind_icon, kind_name, notice, Scope};
use crate::core::model::FormField;
use crate::core::rpc::call;
use crate::core::{api, icons, tr};
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::form::{Custom, CustomFactory, FormRenderer};
use crate::widgets::util;

pub struct TargetsPane {
    pub root: gtk::Box,
    scope: Scope,
    flow: gtk::FlowBox,
    empty: gtk::Box,
    targets: RefCell<Vec<Value>>,
    kinds: RefCell<Vec<Value>>,
    plans: RefCell<Vec<Value>>,
    on_changed: Rc<dyn Fn()>,
}

impl TargetsPane {
    pub fn new(scope: Scope, on_changed: Rc<dyn Fn()>) -> Rc<Self> {
        let root = util::vbox(12);
        let flow = gtk::FlowBox::new();
        flow.set_selection_mode(gtk::SelectionMode::None);
        flow.set_homogeneous(true);
        flow.set_min_children_per_line(1);
        flow.set_max_children_per_line(3);
        flow.set_row_spacing(12);
        flow.set_column_spacing(12);
        flow.set_valign(gtk::Align::Start);
        root.append(&flow);
        let empty = util::vbox(10);
        root.append(&empty);
        Rc::new(TargetsPane { root, scope, flow, empty, targets: RefCell::new(Vec::new()), kinds: RefCell::new(Vec::new()), plans: RefCell::new(Vec::new()), on_changed })
    }

    pub fn set_data(self: &Rc<Self>, targets: &[Value], kinds: &[Value], plans: &[Value], loaded: bool) {
        *self.targets.borrow_mut() = targets.to_vec();
        *self.kinds.borrow_mut() = kinds.to_vec();
        *self.plans.borrow_mut() = plans.to_vec();
        self.render(loaded);
    }

    fn render(self: &Rc<Self>, loaded: bool) {
        while let Some(c) = self.flow.first_child() {
            self.flow.remove(&c);
        }
        util::clear_box(&self.empty);
        let targets = self.targets.borrow().clone();
        if targets.is_empty() {
            self.flow.set_visible(false);
            if loaded {
                let es = util::empty_state("cloud-up", &tr("backup.targets.empty"), &tr("backup.targets.emptyHint"));
                es.set_margin_top(40);
                if self.scope.at_least("admin") {
                    let b = util::button(Some("plus"), &tr("backup.targets.new"));
                    b.set_halign(gtk::Align::Center);
                    let w = Rc::downgrade(self);
                    b.connect_clicked(move |_| {
                        if let Some(me) = w.upgrade() {
                            me.open_editor(None);
                        }
                    });
                    es.append(&b);
                }
                self.empty.append(&es);
            }
            return;
        }
        self.flow.set_visible(true);
        for t in &targets {
            let card = self.card(t);
            self.flow.insert(&card, -1);
        }
    }

    fn card(self: &Rc<Self>, t: &Value) -> gtk::Box {
        let kinds = self.kinds.borrow().clone();
        let card = util::vbox(8);
        card.add_css_class("lemi-card");
        let id = api::s(t, "id").to_string();
        let kind = api::s(t, "kind").to_string();
        let can = self.scope.at_least("admin") && (kind != "local" || self.scope.instance_admin());
        let used: Vec<String> = self.plans.borrow().iter().filter(|p| api::arr(p, "targets").iter().any(|x| x.as_str() == Some(&id))).map(|p| api::s(p, "name").to_string()).collect();
        // 头：图标、名称与类型、编辑、删除
        let head = util::hbox(10);
        let ic = icons::image(kind_icon(&kind), 20);
        ic.add_css_class("lemi-muted");
        head.append(&ic);
        let names = util::vbox(0);
        names.set_hexpand(true);
        let n = util::label(api::s(t, "name"));
        n.add_css_class("lemi-heading");
        util::ellipsize(&n);
        names.append(&n);
        let k = util::muted_line(&kind_name(&kinds, &kind));
        k.add_css_class("lemi-small");
        names.append(&k);
        head.append(&names);
        if can {
            let e = util::icon_button("edit", &tr("common.edit"));
            let w = Rc::downgrade(self);
            let tv = t.clone();
            e.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    me.open_editor(Some(tv.clone()));
                }
            });
            head.append(&e);
            let del = util::icon_button("trash", &if used.is_empty() { tr("common.delete") } else { tr("backup.targets.inUse") });
            del.set_sensitive(used.is_empty());
            let w = Rc::downgrade(self);
            let tv = t.clone();
            del.connect_clicked(move |b| {
                if let Some(me) = w.upgrade() {
                    me.remove(&tv, b);
                }
            });
            head.append(&del);
        }
        card.append(&head);
        // 占用
        let usage = t.get("usage").cloned().unwrap_or(Value::Null);
        let urow = util::hbox(8);
        let ul = util::label(&tr("backup.targets.usage"));
        ul.add_css_class("lemi-muted");
        ul.add_css_class("lemi-small");
        urow.append(&ul);
        let ub = util::label(&fmt_bytes(api::i(&usage, "bytes")));
        ub.add_css_class("lemi-bold");
        urow.append(&ub);
        let uf = util::label(&trf!("backup.summary.files", n = api::i(&usage, "files")));
        uf.add_css_class("lemi-muted");
        uf.add_css_class("lemi-small");
        urow.append(&uf);
        card.append(&urow);
        let actual = util::muted_line("");
        actual.add_css_class("lemi-small");
        actual.set_visible(false);
        card.append(&actual);
        if !used.is_empty() {
            let pr = util::hbox(4);
            let ai = icons::image("archive", 12);
            ai.add_css_class("lemi-muted");
            pr.append(&ai);
            let pl = util::muted_line(&used.join("、"));
            pl.add_css_class("lemi-small");
            pr.append(&pl);
            card.append(&pr);
        }
        // 测试连接、统计实际占用
        let acts = util::hbox(4);
        if self.scope.at_least("admin") {
            let test = util::button(Some("plug"), &tr("backup.targets.test"));
            test.add_css_class("flat");
            let w = Rc::downgrade(self);
            let tv = t.clone();
            test.connect_clicked(move |b| {
                let Some(me) = w.upgrade() else { return };
                let (tv, b) = (tv.clone(), b.clone());
                glib::spawn_future_local(async move { me.test(&tv, &b).await });
            });
            acts.append(&test);
        }
        let measure = gtk::Button::with_label(&tr("backup.targets.usageActual"));
        measure.add_css_class("flat");
        {
            let sc = self.scope.clone();
            let id = id.clone();
            let actual = actual.clone();
            measure.connect_clicked(move |b| {
                let (sc, id, actual, b) = (sc.clone(), id.clone(), actual.clone(), b.clone());
                b.set_sensitive(false);
                glib::spawn_future_local(async move {
                    let r = api::get_q(&sc.server, &sc.path(&format!("/targets/{}/usage", api::enc(&id))), json!({"actual": "1"})).await;
                    b.set_sensitive(true);
                    match r {
                        Ok(v) => {
                            let a = v.get("actual").cloned().unwrap_or(Value::Null);
                            actual.set_text(&trf!("backup.targets.usageActualResult", files = api::i(&a, "files"), size = fmt_bytes(api::i(&a, "bytes"))));
                            actual.set_visible(true);
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            });
        }
        acts.append(&measure);
        card.append(&acts);
        card
    }

    /// 测试已保存的目标；SFTP 指纹需要确认时打开编辑对话框（在那里确认）。
    async fn test(self: &Rc<Self>, t: &Value, b: &gtk::Button) {
        b.set_sensitive(false);
        let r = api::post(&self.scope.server, &self.scope.path(&format!("/targets/{}/test", api::enc(api::s(t, "id")))), json!({})).await;
        b.set_sensitive(true);
        match r {
            Ok(v) => util::toast_ok(&trf!("backup.targets.testOk", ms = api::i(&v, "latency_ms"))),
            Err(e) => {
                if e.code.starts_with("sftp_host_key") {
                    self.open_editor(Some(t.clone()));
                }
                util::toast_error(&e.text());
            }
        }
    }

    fn remove(self: &Rc<Self>, t: &Value, b: &gtk::Button) {
        let me = self.clone();
        let t = t.clone();
        let parent = super::parent_of(b);
        glib::spawn_future_local(async move {
            let msg = trf!("backup.targets.deleteConfirm", name = api::s(&t, "name"));
            if !dialogs::confirm(parent.as_ref(), &tr("common.delete"), &msg, &tr("common.delete"), true).await {
                return;
            }
            match api::del(&me.scope.server, &me.scope.path(&format!("/targets/{}", api::enc(api::s(&t, "id"))))).await {
                Ok(_) => (me.on_changed)(),
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 新建（None）或编辑存储目标。
    pub fn open_editor(self: &Rc<Self>, t: Option<Value>) {
        let on_changed = self.on_changed.clone();
        open_editor(&self.scope, t, self.kinds.borrow().clone(), Rc::new(move |_| on_changed()));
    }
}

// ---------- 编辑对话框 ----------

/// 打开存储目标编辑对话框（`kinds` 为空时自己读）；每次保存成功都调用 `on_saved`（参数是保存后的目标）。
pub fn open_editor(scope: &Scope, target: Option<Value>, kinds: Vec<Value>, on_saved: Rc<dyn Fn(Value)>) -> Rc<TargetEditor> {
    let ed = TargetEditor::new(scope.clone(), target, on_saved);
    let e2 = ed.clone();
    glib::spawn_future_local(async move {
        e2.d.window.present();
        let kinds = if kinds.is_empty() {
            match api::get(&e2.scope.server, &e2.scope.path("/kinds")).await {
                Ok(v) => api::arr(&v, "kinds").to_vec(),
                Err(e) => {
                    util::toast_error(&e.text());
                    Vec::new()
                }
            }
        } else {
            kinds
        };
        *e2.kinds.borrow_mut() = kinds;
        e2.render();
        let _ = e2.d.run().await;
        e2.close();
    });
    ed
}

/// SFTP 主机指纹待确认。
struct HostKey {
    fingerprint: String,
    key_type: String,
    mismatch: bool,
}

pub struct TargetEditor {
    scope: Scope,
    pub d: Rc<Dialog>,
    pub scroller: gtk::ScrolledWindow,
    body: gtk::Box,
    /// 已保存的目标（编辑时一开始就有；新建百度网盘目标保存后留在对话框里扫码授权）
    saved: RefCell<Option<Value>>,
    kinds: RefCell<Vec<Value>>,
    kind: RefCell<String>,
    name: gtk::Entry,
    auto_name: RefCell<String>,
    form: RefCell<Option<Rc<FormRenderer>>>,
    host_key_entry: RefCell<Option<gtk::Entry>>,
    host_key: RefCell<Option<HostKey>>,
    hk_box: gtk::Box,
    msg_box: gtk::Box,
    baidu_box: gtk::Box,
    baidu: RefCell<Option<Rc<BaiduAuth>>>,
    back: gtk::Button,
    test: gtk::Button,
    save: gtk::Button,
    on_saved: Rc<dyn Fn(Value)>,
    closed: Cell<bool>,
}

impl TargetEditor {
    fn new(scope: Scope, target: Option<Value>, on_saved: Rc<dyn Fn(Value)>) -> Rc<Self> {
        let title = if target.is_some() { tr("backup.targets.edit") } else { tr("backup.targets.new") };
        let d = Dialog::new(None, &title, 660);
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_vexpand(true);
        sw.set_min_content_height(160);
        let body = util::vbox(12);
        body.set_margin_end(8);
        sw.set_child(Some(&body));
        d.content.append(&sw);
        let back = gtk::Button::with_label(&tr("common.back"));
        back.add_css_class("flat");
        d.footer_start.append(&back);
        let test = util::button(Some("plug"), &tr("backup.targets.test"));
        let save = util::primary(&tr("common.save"));
        d.footer.append(&test);
        d.footer.append(&save);
        let kind = target.as_ref().map(|t| api::s(t, "kind").to_string()).unwrap_or_default();
        let name = util::entry(target.as_ref().map(|t| api::s(t, "name")).unwrap_or(""), "");
        let ed = Rc::new(TargetEditor {
            scope,
            d,
            scroller: sw,
            body,
            saved: RefCell::new(target),
            kinds: RefCell::new(Vec::new()),
            kind: RefCell::new(kind),
            name,
            auto_name: RefCell::new(String::new()),
            form: RefCell::new(None),
            host_key_entry: RefCell::new(None),
            host_key: RefCell::new(None),
            hk_box: util::vbox(8),
            msg_box: util::vbox(0),
            baidu_box: util::vbox(0),
            baidu: RefCell::new(None),
            back,
            test,
            save,
            on_saved,
            closed: Cell::new(false),
        });
        ed.body.append(&util::spinner());
        ed.wire();
        ed
    }

    fn wire(self: &Rc<Self>) {
        {
            let w = Rc::downgrade(self);
            self.back.connect_clicked(move |_| {
                if let Some(ed) = w.upgrade() {
                    // 返回重选类型：上一种类型的配置与测试结果不能带到新类型上
                    ed.kind.borrow_mut().clear();
                    *ed.host_key.borrow_mut() = None;
                    ed.render();
                }
            });
        }
        {
            let w = Rc::downgrade(self);
            self.test.connect_clicked(move |_| {
                let Some(ed) = w.upgrade() else { return };
                glib::spawn_future_local(async move {
                    let _ = ed.run_test().await;
                });
            });
        }
        {
            let w = Rc::downgrade(self);
            self.save.connect_clicked(move |_| {
                let Some(ed) = w.upgrade() else { return };
                glib::spawn_future_local(async move {
                    ed.do_save().await;
                });
            });
        }
        {
            let w = Rc::downgrade(self);
            self.name.connect_changed(move |e| {
                if let Some(ed) = w.upgrade() {
                    ed.save.set_sensitive(!e.text().trim().is_empty());
                }
            });
        }
    }

    fn kind_info(&self) -> Option<Value> {
        let k = self.kind.borrow().clone();
        self.kinds.borrow().iter().find(|x| api::s(x, "id") == k).cloned()
    }

    /// 滚动区按内容撑开（最多 520 像素高）。
    fn fit(&self) {
        super::fit_height(&self.scroller, 620, 520);
    }

    /// 没选类型时是类型选择，选了以后是配置表单。
    fn render(self: &Rc<Self>) {
        self.render_inner();
        self.fit();
    }

    fn render_inner(self: &Rc<Self>) {
        util::clear_box(&self.body);
        *self.form.borrow_mut() = None;
        *self.host_key_entry.borrow_mut() = None;
        *self.baidu.borrow_mut() = None;
        let kind = self.kind.borrow().clone();
        let has_saved = self.saved.borrow().is_some();
        if kind.is_empty() {
            self.back.set_visible(false);
            self.test.set_visible(false);
            self.save.set_visible(false);
            let admin = self.scope.instance_admin();
            let tip = if admin { String::new() } else { tr("backup.targets.adminOnly") };
            self.body.append(&heading_with_tip(&tr("backup.targets.chooseKind"), &tip));
            let flow = gtk::FlowBox::new();
            flow.set_selection_mode(gtk::SelectionMode::None);
            flow.set_homogeneous(true);
            flow.set_min_children_per_line(3);
            flow.set_max_children_per_line(5);
            flow.set_row_spacing(8);
            flow.set_column_spacing(8);
            let kinds = self.kinds.borrow().clone();
            for k in kinds.iter().filter(|k| !api::b(k, "admin_only") || admin) {
                let b = gtk::Button::new();
                let bx = util::vbox(8);
                util::margin(&bx, 8);
                let id = api::s(k, "id").to_string();
                let img = icons::image(kind_icon(&id), 20);
                bx.append(&img);
                let nl = gtk::Label::new(Some(&kind_name(&kinds, &id)));
                nl.set_wrap(true);
                nl.set_justify(gtk::Justification::Center);
                nl.set_max_width_chars(14);
                bx.append(&nl);
                b.set_child(Some(&bx));
                let w = Rc::downgrade(self);
                b.connect_clicked(move |_| {
                    if let Some(ed) = w.upgrade() {
                        ed.choose_kind(&id);
                    }
                });
                flow.insert(&b, -1);
            }
            self.body.append(&flow);
            return;
        }
        self.back.set_visible(!has_saved);
        self.test.set_visible(true);
        self.save.set_visible(true);
        self.save.set_sensitive(!self.name.text().trim().is_empty());
        let info = self.kind_info().unwrap_or(Value::Null);
        let kinds = self.kinds.borrow().clone();
        let head = util::hbox(6);
        let badge = util::hbox(4);
        badge.add_css_class("lemi-badge");
        badge.append(&icons::image(kind_icon(&kind), 12));
        badge.append(&util::label(&kind_name(&kinds, &kind)));
        head.append(&badge);
        self.body.append(&head);
        // 按字段描述渲染配置；主机指纹字段换成自己的输入框（确认指纹时要能写回去）
        let mut fields: Vec<FormField> = serde_json::from_value(info.get("fields").cloned().unwrap_or(Value::Null)).unwrap_or_default();
        for f in fields.iter_mut() {
            if f.key == "host_key_sha256" {
                f.kind = "lemi_host_key".into();
            }
        }
        let saved = self.saved.borrow().clone().unwrap_or(Value::Null);
        let values = saved.get("config").cloned().unwrap_or_else(|| json!({}));
        let secrets: Vec<String> = api::arr(&saved, "secrets_set").iter().filter_map(|x| x.as_str().map(String::from)).collect();
        let slot: Rc<RefCell<Option<gtk::Entry>>> = Rc::new(RefCell::new(None));
        let factory: CustomFactory = {
            let slot = slot.clone();
            Rc::new(move |f: &FormField, v: &Value| {
                if f.kind != "lemi_host_key" {
                    return None;
                }
                let e = util::entry(v.as_str().unwrap_or(""), &f.placeholder);
                e.add_css_class("lemi-mono");
                *slot.borrow_mut() = Some(e.clone());
                let e2 = e.clone();
                Some(Custom { widget: e.upcast(), get: Box::new(move || json!(e2.text().trim())) })
            })
        };
        let form = FormRenderer::new(&fields, &values, &secrets, None, Some(factory));
        // 名称放在表单网格的第一行（与配置字段的标签对齐）
        if let Some(p) = self.name.parent() {
            if let Some(gr) = p.downcast_ref::<gtk::Grid>() {
                gr.remove(&self.name);
            }
        }
        form.root.insert_row(0);
        let nl = util::label_with_tip(&format!("{} *", tr("common.name")), "");
        nl.set_halign(gtk::Align::End);
        nl.set_valign(gtk::Align::Center);
        self.name.set_hexpand(true);
        form.root.attach(&nl, 0, 0, 1, 1);
        form.root.attach(&self.name, 1, 0, 1, 1);
        self.body.append(&form.root);
        *self.form.borrow_mut() = Some(form);
        *self.host_key_entry.borrow_mut() = slot.borrow().clone();
        // 主机指纹确认、测试结果、百度网盘授权
        self.body.append(&self.hk_box);
        self.body.append(&self.msg_box);
        self.render_host_key();
        self.body.append(&self.baidu_box);
        self.render_baidu();
    }

    fn choose_kind(self: &Rc<Self>, id: &str) {
        *self.kind.borrow_mut() = id.to_string();
        // 名称默认取类型名；返回换了类型时，没改过的默认名跟着换，用户自己填的保留
        let def = kind_name(&self.kinds.borrow(), id);
        let cur = self.name.text().trim().to_string();
        if cur.is_empty() || cur == *self.auto_name.borrow() {
            self.name.set_text(&def);
        }
        *self.auto_name.borrow_mut() = def;
        util::clear_box(&self.msg_box);
        self.render();
    }

    fn body_json(&self) -> Value {
        let (config, clear) = match self.form.borrow().as_ref() {
            Some(f) => (f.values(), f.cleared()),
            None => (json!({}), Vec::new()),
        };
        json!({"name": self.name.text().trim(), "kind": self.kind.borrow().clone(), "config": config, "clear": clear})
    }

    fn show_msg(&self, ok: bool, text: &str) {
        util::clear_box(&self.msg_box);
        if !text.is_empty() {
            self.msg_box.append(&if ok { notice("success", "success", text) } else { notice("danger", "error", text) });
        }
        self.fit();
    }

    fn render_host_key(self: &Rc<Self>) {
        util::clear_box(&self.hk_box);
        let hk = self.host_key.borrow();
        let Some(hk) = hk.as_ref() else {
            self.hk_box.set_visible(false);
            return;
        };
        self.hk_box.set_visible(true);
        let card = util::vbox(8);
        card.add_css_class("lemi-card");
        if hk.mismatch {
            card.add_css_class("prod");
        } else {
            card.add_css_class("selected");
        }
        let h = util::hbox(6);
        let ic = icons::image(if hk.mismatch { "warning" } else { "shield" }, 15);
        ic.add_css_class(if hk.mismatch { "lemi-danger" } else { "lemi-accent" });
        h.append(&ic);
        // 首次连接：怎么核对指纹放进说明气泡；指纹变了是警告，直接写在卡片上
        let tip = if hk.mismatch { String::new() } else { tr("backup.targets.hostKeyUnknown") };
        h.append(&heading_with_tip(&tr("backup.targets.hostKeyTitle"), &tip));
        card.append(&h);
        if hk.mismatch {
            let p = util::label(&tr("backup.targets.hostKeyMismatch"));
            p.set_wrap(true);
            p.set_max_width_chars(70);
            p.add_css_class("lemi-danger");
            card.append(&p);
        }
        let fp = util::label(&if hk.key_type.is_empty() { hk.fingerprint.clone() } else { format!("{} · {}", hk.fingerprint, hk.key_type) });
        fp.add_css_class("lemi-mono");
        fp.add_css_class("lemi-hintbox");
        fp.set_selectable(true);
        fp.set_wrap(true);
        fp.set_wrap_mode(gtk::pango::WrapMode::Char);
        card.append(&fp);
        let accept = if hk.mismatch { util::danger_button(&tr("backup.targets.hostKeyAccept")) } else { util::primary(&tr("backup.targets.hostKeyAccept")) };
        accept.set_halign(gtk::Align::Start);
        let w = Rc::downgrade(self);
        let fpv = hk.fingerprint.clone();
        accept.connect_clicked(move |_| {
            let Some(ed) = w.upgrade() else { return };
            ed.accept_host_key(&fpv);
        });
        card.append(&accept);
        self.hk_box.append(&card);
        self.fit();
    }

    /// 确认指纹：写进表单的主机指纹字段，再测一次。
    pub fn accept_host_key(self: &Rc<Self>, fp: &str) {
        self.take_host_key(fp);
        let me = self.clone();
        glib::spawn_future_local(async move {
            let _ = me.run_test().await;
        });
    }

    /// 把确认的指纹写进表单（不测试）。
    pub fn take_host_key(&self, fp: &str) {
        if let Some(e) = self.host_key_entry.borrow().as_ref() {
            e.set_text(fp);
        }
        *self.host_key.borrow_mut() = None;
        util::clear_box(&self.hk_box);
        self.hk_box.set_visible(false);
    }

    fn set_host_key_from(&self, e: &crate::core::rpc::RpcError) {
        *self.host_key.borrow_mut() = Some(HostKey {
            fingerprint: api::s(&e.extra, "fingerprint").to_string(),
            key_type: api::s(&e.extra, "key_type").to_string(),
            mismatch: e.code == "sftp_host_key_mismatch",
        });
    }

    /// 用表单里的配置测试（带 id 时沿用已保存的密钥）。返回是否成功（自测用）。
    pub async fn run_test(self: &Rc<Self>) -> Result<i64, crate::core::rpc::RpcError> {
        self.test.set_sensitive(false);
        self.show_msg(true, "");
        *self.host_key.borrow_mut() = None;
        self.render_host_key();
        let mut body = self.body_json();
        if let Some(s) = self.saved.borrow().as_ref() {
            body["id"] = json!(api::s(s, "id"));
        }
        let r = api::post(&self.scope.server, &self.scope.path("/targets/test"), body).await;
        self.test.set_sensitive(true);
        match r {
            Ok(v) => {
                let ms = api::i(&v, "latency_ms");
                self.show_msg(true, &trf!("backup.targets.testOk", ms = ms));
                Ok(ms)
            }
            Err(e) => {
                if e.code == "sftp_host_key_unknown" || e.code == "sftp_host_key_mismatch" {
                    self.set_host_key_from(&e);
                    self.render_host_key();
                } else {
                    self.show_msg(false, &e.text());
                }
                Err(e)
            }
        }
    }

    /// 待确认的主机指纹（自测用）。
    pub fn pending_host_key(&self) -> Option<String> {
        self.host_key.borrow().as_ref().map(|h| h.fingerprint.clone())
    }

    /// 配置表单已经渲染（类型清单读到了；自测用）。
    pub fn has_form(&self) -> bool {
        self.form.borrow().is_some()
    }

    /// 保存（成功后关闭对话框；新建的百度网盘目标留在对话框里授权）。
    pub async fn do_save(self: &Rc<Self>) {
        if let Some(f) = self.form.borrow().as_ref() {
            if let Some(missing) = f.missing_required() {
                self.show_msg(false, &trf!("linux.backup.targets.required", name = missing));
                return;
            }
        }
        self.save.set_sensitive(false);
        let body = self.body_json();
        let saved = self.saved.borrow().clone();
        let r = match &saved {
            Some(t) => api::put(&self.scope.server, &self.scope.path(&format!("/targets/{}", api::enc(api::s(t, "id")))), body).await,
            None => api::post(&self.scope.server, &self.scope.path("/targets"), body).await,
        };
        self.save.set_sensitive(true);
        match r {
            Ok(t) => {
                util::toast_ok(&tr("common.saved"));
                (self.on_saved)(t.clone());
                if self.kind.borrow().as_str() == "baidu" && saved.is_none() {
                    // 留在对话框里扫码授权
                    *self.saved.borrow_mut() = Some(t);
                    self.back.set_visible(false);
                    self.render_baidu();
                    return;
                }
                self.d.window.close();
            }
            Err(e) => {
                if e.code.starts_with("sftp_host_key") {
                    self.set_host_key_from(&e);
                    self.render_host_key();
                } else {
                    util::toast_error(&e.text());
                }
            }
        }
    }

    fn render_baidu(self: &Rc<Self>) {
        util::clear_box(&self.baidu_box);
        *self.baidu.borrow_mut() = None;
        if self.kind.borrow().as_str() != "baidu" {
            return;
        }
        let saved = self.saved.borrow().clone();
        let ba = match &saved {
            Some(t) => {
                let authorized = api::arr(t, "secrets_set").iter().any(|x| x.as_str() == Some("access_token"));
                BaiduAuth::new(self.scope.clone(), Some(api::s(t, "id")), authorized)
            }
            None => BaiduAuth::new(self.scope.clone(), None, false),
        };
        self.baidu_box.append(&ba.root);
        *self.baidu.borrow_mut() = Some(ba);
        self.fit();
    }

    fn close(&self) {
        if self.closed.replace(true) {
            return;
        }
        if let Some(b) = self.baidu.borrow_mut().take() {
            b.stop();
        }
        self.d.close();
    }
}

// ---------- 百度网盘扫码授权 ----------

/// 设备码授权：取设备码 → 显示二维码（授权页地址，核心 `qr.encode` 生成）与用户码 → 按间隔轮询，
/// 授权后令牌加密写回目标配置。目标还没保存时只显示不可点的授权按钮（说明在「i」气泡里）。
pub struct BaiduAuth {
    pub root: gtk::Box,
    scope: Scope,
    target_id: String,
    state: RefCell<String>,
    content: gtk::Box,
    badge: gtk::Label,
    err: gtk::Label,
    btn: gtk::Button,
    device: RefCell<Value>,
    qr: RefCell<Value>,
    interval: Cell<u64>,
    deadline: Cell<i64>,
    timer: RefCell<Option<glib::SourceId>>,
}

impl BaiduAuth {
    /// `target_id` 为 None 表示目标还没保存（先保存才能授权）。
    fn new(scope: Scope, target_id: Option<&str>, authorized: bool) -> Rc<Self> {
        let root = util::vbox(10);
        root.add_css_class("lemi-card");
        root.set_margin_top(4);
        let h = util::hbox(6);
        h.append(&icons::image("cloud", 15));
        // 「用百度网盘 App 扫码，或打开下面的地址输入用户码：」放进气泡时去掉结尾的冒号
        let tip = if target_id.is_some() { tr("backup.targets.baiduScan").trim_end_matches(['：', ':']).to_string() } else { tr("backup.targets.saveFirst") };
        h.append(&heading_with_tip(&tr("backup.targets.baidu"), &tip));
        let badge = util::badge(&tr("backup.targets.baiduAuthorized"), "success");
        h.append(&badge);
        root.append(&h);
        let content = util::vbox(8);
        root.append(&content);
        let err = util::label("");
        err.add_css_class("lemi-danger");
        err.add_css_class("lemi-small");
        err.set_wrap(true);
        err.set_visible(false);
        root.append(&err);
        let btn = util::button(Some("key"), "");
        btn.set_halign(gtk::Align::Start);
        btn.set_sensitive(target_id.is_some());
        root.append(&btn);
        let me = Rc::new(BaiduAuth {
            root,
            scope,
            target_id: target_id.unwrap_or("").to_string(),
            state: RefCell::new(if authorized { "done".into() } else { "idle".into() }),
            content,
            badge,
            err,
            btn,
            device: RefCell::new(Value::Null),
            qr: RefCell::new(Value::Null),
            interval: Cell::new(5),
            deadline: Cell::new(0),
            timer: RefCell::new(None),
        });
        let w = Rc::downgrade(&me);
        me.btn.connect_clicked(move |_| {
            let Some(me) = w.upgrade() else { return };
            glib::spawn_future_local(async move { me.begin().await });
        });
        me.render();
        me
    }

    fn base(&self) -> String {
        self.scope.path(&format!("/targets/{}/baidu", api::enc(&self.target_id)))
    }

    fn render(&self) {
        util::clear_box(&self.content);
        let state = self.state.borrow().clone();
        self.badge.set_visible(state == "done");
        self.btn.set_visible(state != "waiting");
        if let Some(l) = self.btn.child().and_then(|c| c.last_child()).and_downcast::<gtk::Label>() {
            l.set_text(&if state == "done" { tr("backup.targets.baiduReauthorize") } else { tr("backup.targets.baiduAuthorize") });
        }
        match state.as_str() {
            "waiting" => {
                let d = self.device.borrow().clone();
                let url = api::s(&d, "verification_url").to_string();
                let row = util::hbox(16);
                let q = self.qr.borrow().clone();
                if api::i(&q, "size") > 0 {
                    let area = crate::widgets::qr::widget(&q, 168);
                    area.set_valign(gtk::Align::Start);
                    row.append(&area);
                }
                let info = util::vbox(8);
                info.set_hexpand(true);
                let link = gtk::LinkButton::with_label(&url, &url);
                link.set_halign(gtk::Align::Start);
                if let Some(l) = link.child().and_downcast::<gtk::Label>() {
                    l.set_wrap(true);
                    l.set_wrap_mode(gtk::pango::WrapMode::Char);
                    l.set_max_width_chars(40);
                }
                {
                    let url = url.clone();
                    link.connect_activate_link(move |b| {
                        util::open_uri(util::root_window(b).as_ref(), &url);
                        glib::Propagation::Stop
                    });
                }
                info.append(&link);
                let code = util::hbox(8);
                let cl = util::label(&tr("backup.targets.baiduCode"));
                cl.add_css_class("lemi-muted");
                code.append(&cl);
                let cv = util::label(api::s(&d, "user_code"));
                cv.add_css_class("lemi-mono");
                cv.add_css_class("lemi-title");
                cv.set_selectable(true);
                code.append(&cv);
                let copy = util::icon_button("copy", &tr("common.copy"));
                let uc = api::s(&d, "user_code").to_string();
                copy.connect_clicked(move |_| {
                    util::copy_text(&uc);
                    util::toast_info(&tr("common.copied"));
                });
                code.append(&copy);
                info.append(&code);
                let wait = util::hbox(6);
                wait.append(&util::spinner());
                let wl = util::muted_line(&tr("backup.targets.baiduWaiting"));
                wait.append(&wl);
                info.append(&wait);
                row.append(&info);
                self.content.append(&row);
            }
            "expired" => {
                let l = util::muted_line(&tr("backup.targets.baiduExpired"));
                self.content.append(&l);
            }
            _ => {}
        }
    }

    async fn begin(self: &Rc<Self>) {
        if self.target_id.is_empty() {
            return;
        }
        self.btn.set_sensitive(false);
        self.err.set_visible(false);
        let r = api::post(&self.scope.server, &format!("{}/device", self.base()), json!({})).await;
        self.btn.set_sensitive(true);
        match r {
            Ok(d) => {
                self.interval.set(api::i(&d, "interval").max(5) as u64);
                let exp = api::i(&d, "expires_in");
                self.deadline.set(glib::real_time() / 1000 + if exp > 0 { exp } else { 300 } * 1000);
                // 二维码：授权页地址（同网页版），核心生成位图；生成不了时仍可点链接输入用户码
                let url = api::s(&d, "verification_url").to_string();
                *self.qr.borrow_mut() = if url.is_empty() { Value::Null } else { call("qr.encode", json!({"text": url})).await.unwrap_or(Value::Null) };
                *self.device.borrow_mut() = d;
                *self.state.borrow_mut() = "waiting".into();
                self.render();
                self.schedule();
            }
            Err(e) => {
                self.err.set_text(&e.text());
                self.err.set_visible(true);
            }
        }
    }

    fn schedule(self: &Rc<Self>) {
        if let Some(t) = self.timer.borrow_mut().take() {
            t.remove();
        }
        let w = Rc::downgrade(self);
        let t = glib::timeout_add_local_once(Duration::from_secs(self.interval.get()), move || {
            let Some(me) = w.upgrade() else { return };
            me.timer.borrow_mut().take();
            glib::spawn_future_local(async move { me.poll().await });
        });
        *self.timer.borrow_mut() = Some(t);
    }

    async fn poll(self: &Rc<Self>) {
        if self.state.borrow().as_str() != "waiting" {
            return;
        }
        if glib::real_time() / 1000 > self.deadline.get() {
            *self.state.borrow_mut() = "expired".into();
            self.render();
            return;
        }
        let code = api::s(&self.device.borrow(), "device_code").to_string();
        match api::post(&self.scope.server, &format!("{}/poll", self.base()), json!({"device_code": code})).await {
            Ok(r) => {
                if api::b(&r, "authorized") {
                    *self.state.borrow_mut() = "done".into();
                    self.render();
                    util::toast_ok(&tr("backup.targets.baiduDone"));
                    return;
                }
                if api::b(&r, "slow_down") {
                    self.interval.set(self.interval.get() + 5);
                }
                if self.state.borrow().as_str() == "waiting" {
                    self.schedule();
                }
            }
            Err(e) => {
                self.err.set_text(&e.text());
                self.err.set_visible(true);
                *self.state.borrow_mut() = "idle".into();
                self.render();
            }
        }
    }

    /// 对话框关闭：停止轮询。
    fn stop(&self) {
        *self.state.borrow_mut() = "idle".into();
        if let Some(t) = self.timer.borrow_mut().take() {
            t.remove();
        }
    }
}

// ---------- 设置 → 当前空间 → 存储目标 ----------

/// 设置窗口里的「存储目标」页：查看要空间成员，修改要空间管理员。
pub fn settings_page() -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, ws, _)) = crate::features::settings::current() else { return root.upcast() };
    let scope = Scope::new(&server, &ws);
    let head = util::hbox(6);
    let title = crate::features::settings::section(&tr("backup.form.targets"));
    head.append(&title);
    let tip = util::info_tip(&tr("backup.targets.settingsIntro"));
    tip.set_valign(gtk::Align::Start);
    head.append(&tip);
    head.append(&util::spacer());
    let new_btn = util::button(Some("plus"), &tr("backup.targets.new"));
    new_btn.add_css_class("suggested-action");
    new_btn.set_valign(gtk::Align::Start);
    new_btn.set_visible(false);
    head.append(&new_btn);
    root.append(&head);
    let reload: Rc<RefCell<Option<Rc<dyn Fn()>>>> = Rc::new(RefCell::new(None));
    let changed: Rc<dyn Fn()> = {
        let reload = reload.clone();
        Rc::new(move || {
            let f = reload.borrow().clone();
            if let Some(f) = f {
                f();
            }
        })
    };
    let pane = TargetsPane::new(scope.clone(), changed);
    root.append(&pane.root);
    {
        let pw = Rc::downgrade(&pane);
        new_btn.connect_clicked(move |_| {
            if let Some(p) = pw.upgrade() {
                p.open_editor(None);
            }
        });
    }
    let load: Rc<dyn Fn()> = {
        let pw = Rc::downgrade(&pane);
        let nb = new_btn.clone();
        let kinds: Rc<RefCell<Vec<Value>>> = Rc::new(RefCell::new(Vec::new()));
        Rc::new(move || {
            let Some(pane) = pw.upgrade() else { return };
            let (sc, nb, kinds) = (scope.clone(), nb.clone(), kinds.clone());
            glib::spawn_future_local(async move {
                let need = kinds.borrow().is_empty();
                let ht = super::fetch(&sc.server, sc.path("/targets"), None);
                let hp = super::fetch(&sc.server, sc.path("/plans"), None);
                let hk = if need { Some(super::fetch(&sc.server, sc.path("/kinds"), None)) } else { None };
                let mut targets = Vec::new();
                let mut plans = Vec::new();
                match super::fetched(ht).await {
                    Ok(v) => targets = api::arr(&v, "targets").to_vec(),
                    Err(e) => util::toast_error(&e.text()),
                }
                if let Ok(v) = super::fetched(hp).await {
                    plans = api::arr(&v, "plans").to_vec();
                }
                if let Some(h) = hk {
                    if let Ok(v) = super::fetched(h).await {
                        *kinds.borrow_mut() = api::arr(&v, "kinds").to_vec();
                    }
                }
                nb.set_visible(sc.at_least("admin") && !targets.is_empty());
                pane.set_data(&targets, &kinds.borrow(), &plans, true);
            });
        })
    };
    *reload.borrow_mut() = Some(load.clone());
    load();
    // 页面持有面板（闭包里只有弱引用）
    let keep = pane.clone();
    root.connect_destroy(move |_| {
        let _ = &keep;
    });
    root.upcast()
}
