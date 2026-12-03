//! Elasticsearch 连接的结构标签（替换通用结构页；同网页版 IndexStructure.vue，docs/drivers/elasticsearch.md §7、§8、§12）：
//!   索引：概览、映射（字段树，追加字段）、设置（动态设置可以直接改）、别名（添加、去掉）；
//!   别名：指向的索引与合并的映射；数据流：后备索引、模板、时间字段与映射；模板：定义（可编辑）。
//! 修改一律走 POST /designer 或 /actions 先预览再执行（plan.rs）；有没执行的修改时标签标为未保存，刷新前确认。
//! 结构改动执行后调用宿主的 `changed`（刷新对象树里的索引、别名、数据流、模板分组）并重新读结构。

use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::forms::{self, FieldRow, MappingNode};
use super::kit::{self, Col, Table};
use super::{action_form, plan, ui};
use crate::core::api;
use crate::core::tr;
use crate::features::drivers::{MenuItem, NodeCtx, StructureCtx};
use crate::trf;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, util};

const RAW_SKELETON: &str = "{\n  \"properties\": {\n  }\n}";

/// 对象树传来的分区 → 本页的分区。
fn section_of(s: &str) -> String {
    match s {
        "fields" | "stats" | "indexes" | "" => "overview".into(),
        other => other.to_string(),
    }
}

pub(super) struct Page {
    ctx: Rc<StructureCtx>,
    /// 结构是外面给的（自测）：不请求服务器
    offline: bool,
    /// 模板对象（_index_template/<名> 等）：（类型, 名称）
    tpl: Option<(String, String)>,
    info: RefCell<Option<Value>>,
    loading: Cell<bool>,
    error: RefCell<String>,
    section: RefCell<String>,
    toolbar: gtk::Box,
    subbar: gtk::Box,
    body: gtk::Box,
    // 映射
    map_view: RefCell<String>,
    tree: RefCell<Vec<MappingNode>>,
    adding: Cell<bool>,
    add_raw: Cell<bool>,
    field_rows: RefCell<Vec<FieldRow>>,
    raw_text: RefCell<String>,
    add_err: RefCell<String>,
    add_holder: RefCell<Option<gtk::Box>>,
    // 设置
    flat: RefCell<BTreeMap<String, String>>,
    edits: RefCell<BTreeMap<String, String>>,
    set_filter: RefCell<String>,
    settings_cap: RefCell<Option<gtk::Box>>,
    settings_table: RefCell<Option<Rc<Table>>>,
    // 模板定义
    tpl_original: RefCell<String>,
    tpl_editor: RefCell<Option<(gtk::Widget, Rc<SqlEditor>)>>,
    tpl_err: RefCell<String>,
    me: RefCell<Weak<Page>>,
}

/// 结构标签的内容（宿主调用）。
pub fn build(ctx: Rc<StructureCtx>) -> gtk::Widget {
    build_page(ctx, None).0
}

/// 建页面；`preloaded` 为 Some 时用它（GET …/tables/{name} 的 CollectionInfo），不请求服务器（自测）。
pub(super) fn build_page(ctx: Rc<StructureCtx>, preloaded: Option<Value>) -> (gtk::Widget, Rc<Page>) {
    kit::ensure_css();
    let root = util::vbox(0);
    let toolbar = util::hbox(6);
    toolbar.add_css_class("lemi-toolbar");
    let subbar = util::hbox(8);
    subbar.add_css_class("lemi-es-subbar");
    subbar.set_visible(false);
    let body = util::vbox(0);
    body.set_vexpand(true);
    root.append(&toolbar);
    root.append(&subbar);
    root.append(&body);
    let tpl = forms::template_ref(&ctx.table);
    let section = if tpl.is_some() { "definition".to_string() } else { section_of(&ctx.section.borrow()) };
    let page = Rc::new(Page {
        ctx: ctx.clone(),
        offline: preloaded.is_some(),
        tpl,
        info: RefCell::new(None),
        loading: Cell::new(false),
        error: RefCell::new(String::new()),
        section: RefCell::new(section),
        toolbar,
        subbar,
        body,
        map_view: RefCell::new("tree".into()),
        tree: RefCell::new(Vec::new()),
        adding: Cell::new(false),
        add_raw: Cell::new(false),
        field_rows: RefCell::new(vec![FieldRow::default()]),
        raw_text: RefCell::new(RAW_SKELETON.into()),
        add_err: RefCell::new(String::new()),
        add_holder: RefCell::new(None),
        flat: RefCell::new(BTreeMap::new()),
        edits: RefCell::new(BTreeMap::new()),
        set_filter: RefCell::new(String::new()),
        settings_cap: RefCell::new(None),
        settings_table: RefCell::new(None),
        tpl_original: RefCell::new(String::new()),
        tpl_editor: RefCell::new(None),
        tpl_err: RefCell::new(String::new()),
        me: RefCell::new(Weak::new()),
    });
    page.me.replace(Rc::downgrade(&page));
    {
        let w = Rc::downgrade(&page);
        ctx.on_section.replace(Some(Rc::new(move |s: &str| {
            if let Some(p) = w.upgrade() {
                p.go_to(s);
            }
        })));
    }
    match preloaded {
        Some(v) => page.apply(v),
        None => {
            page.render_all();
            let p = page.clone();
            glib::spawn_future_local(async move { p.load().await });
        }
    }
    // 页面挂在根控件上（页面只引用子控件，不成环），标签关闭时一起释放
    unsafe {
        root.set_data("lemi-es-structure", page.clone());
    }
    (root.upcast(), page)
}

fn pane_box() -> gtk::Box {
    let b = util::vbox(10);
    b.set_margin_top(12);
    b.set_margin_bottom(14);
    b.set_margin_start(16);
    b.set_margin_end(16);
    b.set_vexpand(true);
    b
}

impl Page {
    fn rc(&self) -> Option<Rc<Page>> {
        self.me.borrow().upgrade()
    }

    fn weak(&self) -> Weak<Page> {
        self.me.borrow().clone()
    }

    fn db(&self) -> String {
        if self.ctx.db.is_empty() {
            "_".into()
        } else {
            self.ctx.db.clone()
        }
    }

    fn kind(&self) -> String {
        let k = self.info.borrow().as_ref().map(|i| api::s(i, "kind").to_string()).unwrap_or_default();
        if !k.is_empty() {
            k
        } else if self.tpl.is_some() {
            "template".into()
        } else {
            "index".into()
        }
    }

    fn extra(&self) -> Value {
        self.info.borrow().as_ref().and_then(|i| i.get("extra").cloned()).filter(Value::is_object).unwrap_or_else(|| json!({}))
    }

    fn title(&self) -> String {
        self.tpl.as_ref().map(|t| t.1.clone()).unwrap_or_else(|| self.ctx.table.clone())
    }

    fn can_write(&self) -> bool {
        kit::can_write_ddl(&self.ctx.server, &self.ctx.conn)
    }

    fn can_add_fields(&self) -> bool {
        self.can_write() && matches!(self.kind().as_str(), "index" | "alias" | "datastream")
    }

    fn can_edit_settings(&self) -> bool {
        self.can_write() && self.kind() == "index"
    }

    fn dynamic_list(&self) -> Vec<String> {
        api::arr(&self.extra(), "dynamic_settings").iter().filter_map(|x| x.as_str().map(String::from)).collect()
    }

    fn tpl_kind(&self) -> String {
        let k = api::s(&self.extra(), "template_kind").to_string();
        if !k.is_empty() {
            return k;
        }
        self.tpl.as_ref().map(|t| t.0.clone()).unwrap_or_else(|| "index_template".into())
    }

    fn sections(&self) -> Vec<(&'static str, String)> {
        let o = |v: &'static str| (v, tr(&format!("es.st.{v}")));
        match self.kind().as_str() {
            "template" => vec![o("definition")],
            "alias" => vec![o("overview"), o("mapping")],
            "datastream" => vec![o("overview"), o("mapping"), o("settings")],
            "index" => vec![o("overview"), o("mapping"), o("settings"), o("aliases")],
            _ => vec![o("mapping"), o("settings")],
        }
    }

    /// 切到某个分区（不在本对象的分区里时用第一个），并写回宿主（标签恢复用）。
    fn set_section(&self, s: &str) {
        let mut s = section_of(s);
        if self.info.borrow().is_some() {
            let list = self.sections();
            if !list.iter().any(|(v, _)| *v == s) {
                s = list[0].0.to_string();
            }
        }
        *self.ctx.section.borrow_mut() = s.clone();
        self.section.replace(s);
    }

    /// 标签已开着时又从对象树打开了某个分区（例如「映射」「设置」）：切过去（模板只有定义一页）。
    fn go_to(&self, s: &str) {
        if self.tpl.is_some() {
            return;
        }
        self.set_section(s);
        self.render_subbar();
        self.render_body();
    }

    // ================= 状态 =================

    fn add_dirty(&self) -> bool {
        if !self.adding.get() {
            return false;
        }
        if self.add_raw.get() {
            self.raw_text.borrow().trim() != RAW_SKELETON.trim()
        } else {
            self.field_rows.borrow().iter().any(|r| !r.path.trim().is_empty() || !r.params.trim().is_empty())
        }
    }

    fn tpl_dirty(&self) -> bool {
        if self.kind() != "template" || self.info.borrow().is_none() {
            return false;
        }
        match self.tpl_editor.borrow().as_ref() {
            Some((_, ed)) => ed.text() != *self.tpl_original.borrow(),
            None => false,
        }
    }

    fn dirty(&self) -> bool {
        !self.edits.borrow().is_empty() || self.add_dirty() || self.tpl_dirty()
    }

    fn update_dirty(&self) {
        (self.ctx.set_dirty)(self.dirty());
    }

    // ================= 载入 =================

    async fn load(self: Rc<Self>) {
        if self.offline {
            return;
        }
        self.loading.set(true);
        self.error.borrow_mut().clear();
        self.render_toolbar();
        if self.info.borrow().is_none() {
            self.render_body();
        }
        let path = format!("/connections/{}/databases/{}/tables/{}", api::enc(&self.ctx.conn.id), api::enc(&self.db()), api::enc(&self.ctx.table));
        let r = if self.ctx.catalog.is_empty() { api::get(&self.ctx.server, &path).await } else { api::get_q(&self.ctx.server, &path, json!({"catalog": self.ctx.catalog})).await };
        self.loading.set(false);
        match r {
            Ok(v) => self.apply(v),
            Err(e) => {
                self.info.replace(None);
                self.error.replace(if e.status == 404 || e.code == "not_found" { tr("es.st.notFound") } else { e.text() });
                self.render_all();
            }
        }
    }

    /// 套用取到的结构（修改状态由调用方决定是否保留）。
    fn apply(&self, v: Value) {
        self.tree.replace(forms::mapping_tree(v.get("mapping").unwrap_or(&Value::Null)));
        self.flat.replace(forms::flatten_settings(v.get("settings").unwrap_or(&Value::Null)));
        self.info.replace(Some(v));
        self.error.borrow_mut().clear();
        let tpl_text = match self.extra().get("template") {
            Some(t) if !t.is_null() => serde_json::to_string_pretty(t).unwrap_or_default(),
            _ => String::new(),
        };
        self.tpl_original.replace(tpl_text.clone());
        if let Some((_, ed)) = self.tpl_editor.borrow().as_ref() {
            ed.set_text(&tpl_text);
        }
        self.tpl_err.borrow_mut().clear();
        let s = self.section.borrow().clone();
        self.set_section(&s);
        self.render_all();
        self.update_dirty();
    }

    /// 刷新：有没执行的修改时先确认，确认后丢掉修改。
    fn reload(&self) {
        let Some(me) = self.rc() else { return };
        if me.offline {
            return;
        }
        glib::spawn_future_local(async move {
            if me.dirty() {
                let parent = util::root_window(&me.body);
                if !dialogs::confirm(parent.as_ref(), &tr("designer.discardTitle"), &tr("reports.discardConfirm"), &tr("reports.discard"), true).await {
                    return;
                }
            }
            me.discard_edits();
            me.load().await;
        });
    }

    fn discard_edits(&self) {
        self.edits.borrow_mut().clear();
        self.adding.set(false);
        self.add_err.borrow_mut().clear();
        self.field_rows.replace(vec![FieldRow::default()]);
        self.raw_text.replace(RAW_SKELETON.into());
        self.tpl_err.borrow_mut().clear();
        if let Some((_, ed)) = self.tpl_editor.borrow().as_ref() {
            ed.set_text(&self.tpl_original.borrow());
        }
        self.update_dirty();
    }

    /// 执行了结构改动之后：通知宿主刷新对象树的分组，重新读结构。
    fn after_change(&self, res: &Option<Value>) {
        if !plan::touched(res) {
            return;
        }
        (self.ctx.changed)();
        if let Some(me) = self.rc() {
            glib::spawn_future_local(async move { me.load().await });
        }
    }

    /// 预览并执行一次设计器修改（table 为本对象）。
    async fn plan(&self, label: &str, spec: Value) -> Option<Value> {
        let mut body = json!({"db": self.db(), "table": self.ctx.table, "spec": spec});
        if !self.ctx.catalog.is_empty() {
            body["catalog"] = json!(self.ctx.catalog);
        }
        plan::open(plan::PlanReq::new(&self.ctx.server, &self.ctx.conn, label, "/designer", body)).await
    }

    /// 打开另一个对象（别名指向的索引、数据流的后备索引）的结构标签：交给对象树的通用动作 design。
    fn open_object(&self, name: &str, kind: &str) {
        if self.offline {
            return;
        }
        let node = json!({"key": name, "path": ["_", name], "kind": kind, "name": name, "ref": {"db": self.db(), "table": name, "type": kind}});
        crate::features::nav_action(&self.ctx.server, &self.ctx.conn, &node, "design", None);
    }

    /// 本对象作为对象树节点（打开数据、控制台、驱动菜单用）。
    fn node(&self) -> Value {
        let x = self.extra();
        let kind = self.kind();
        let status = api::s(&x, "status");
        let badge = if status == "close" || status == "closed" {
            "closed"
        } else if kind == "alias" && api::arr(&x, "indices").iter().any(|i| api::b(i, "is_write_index")) {
            "w"
        } else {
            ""
        };
        let t = &self.ctx.table;
        json!({"key": t, "path": ["_", t], "kind": kind, "name": t, "badge": badge, "ref": {"db": self.db(), "table": t, "type": kind}})
    }

    /// 索引操作菜单（与对象树上索引节点的驱动菜单相同）。
    fn action_menu(&self) -> Vec<MenuItem> {
        if self.info.borrow().is_none() || self.kind() == "template" {
            return Vec::new();
        }
        let w = self.weak();
        let ctx = NodeCtx {
            server: self.ctx.server.clone(),
            conn: self.ctx.conn.clone(),
            node: self.node(),
            can_write: self.can_write(),
            can_manage: self.ctx.conn.can_manage(),
            refresh: Rc::new(move || {
                if let Some(p) = w.upgrade() {
                    (p.ctx.changed)();
                    if !p.offline {
                        glib::spawn_future_local(async move { p.load().await });
                    }
                }
            }),
        };
        ui::node_menu(&ctx)
    }

    // ================= 渲染 =================

    fn render_all(&self) {
        self.render_toolbar();
        self.render_subbar();
        self.render_body();
    }

    fn render_toolbar(&self) {
        let bar = &self.toolbar;
        util::clear_box(bar);
        let kind = self.kind();
        let icon = match kind.as_str() {
            "template" => "template",
            "alias" => "link",
            "datastream" => "datastream",
            _ => "index",
        };
        let img = crate::core::icons::image(icon, 16);
        img.add_css_class("lemi-muted");
        img.set_margin_start(4);
        bar.append(&img);
        let t = util::label(&self.title());
        t.add_css_class("lemi-bold");
        util::ellipsize(&t);
        bar.append(&t);
        let kind_key = format!("es.st.kind.{kind}");
        let kind_label = if crate::core::strings::has(&kind_key) { tr(&kind_key) } else { kind.clone() };
        bar.append(&util::badge(&kind_label, ""));
        if let Some(b) = kit::health_badge(api::s(&self.extra(), "health")) {
            bar.append(&b);
        }
        if self.loading.get() {
            let sp = util::spinner();
            sp.set_margin_start(4);
            bar.append(&sp);
        }
        bar.append(&util::spacer());
        let w = self.weak();
        if !self.action_menu().is_empty() {
            let more = util::icon_button("more", &tr("es.menu.more"));
            let w = w.clone();
            more.connect_clicked(move |b| {
                if let Some(p) = w.upgrade() {
                    kit::popup_menu(b.upcast_ref(), None, p.action_menu());
                }
            });
            bar.append(&more);
        }
        if kind != "template" {
            let data = util::icon_button("table", &tr("explorer.openData"));
            let w2 = w.clone();
            data.connect_clicked(move |_| {
                if let Some(p) = w2.upgrade() {
                    if !p.offline {
                        crate::features::nav_action(&p.ctx.server, &p.ctx.conn, &p.node(), "data", None);
                    }
                }
            });
            bar.append(&data);
            let console = util::icon_button("terminal", &tr("explorer.newConsole"));
            let w2 = w.clone();
            console.connect_clicked(move |_| {
                if let Some(p) = w2.upgrade() {
                    if !p.offline {
                        crate::features::nav_action(&p.ctx.server, &p.ctx.conn, &p.node(), "console", None);
                    }
                }
            });
            bar.append(&console);
        }
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        refresh.set_sensitive(!self.loading.get());
        refresh.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.reload();
            }
        });
        bar.append(&refresh);
    }

    fn render_subbar(&self) {
        let bar = &self.subbar;
        util::clear_box(bar);
        let Some(info) = self.info.borrow().clone() else {
            bar.set_visible(false);
            return;
        };
        bar.set_visible(true);
        let list = self.sections();
        let opts: Vec<(&str, &str)> = list.iter().map(|(v, l)| (*v, l.as_str())).collect();
        let seg = util::Segmented::new(&opts, &self.section.borrow());
        let w = self.weak();
        seg.connect_changed(move |v| {
            if let Some(p) = w.upgrade() {
                p.set_section(v);
                p.render_body();
            }
        });
        bar.append(&seg.widget);
        bar.append(&util::spacer());
        for a in api::arr(&info, "aliases").iter().filter_map(Value::as_str).take(8) {
            bar.append(&util::badge(a, "accent"));
        }
    }

    fn render_body(&self) {
        let body = &self.body;
        util::clear_box(body);
        self.settings_cap.replace(None);
        self.settings_table.replace(None);
        self.add_holder.replace(None);
        let err = self.error.borrow().clone();
        if !err.is_empty() {
            let b = util::message_box("error", &err);
            util::margin(&b, 16);
            b.set_valign(gtk::Align::Start);
            body.append(&b);
            return;
        }
        if self.info.borrow().is_none() {
            let sp = util::spinner();
            sp.set_vexpand(true);
            sp.set_valign(gtk::Align::Center);
            sp.set_halign(gtk::Align::Center);
            sp.set_size_request(24, 24);
            body.append(&sp);
            return;
        }
        let Some(me) = self.rc() else { return };
        let section = self.section.borrow().clone();
        let pane: gtk::Widget = match section.as_str() {
            "mapping" => me.mapping_pane(),
            "settings" => me.settings_pane(),
            "aliases" => me.aliases_pane(),
            "definition" => me.definition_pane(),
            _ => me.overview_pane(),
        };
        body.append(&pane);
    }

    // ---------- 概览 ----------

    fn overview_pane(self: &Rc<Self>) -> gtk::Widget {
        let info = self.info.borrow().clone().unwrap_or(Value::Null);
        let x = self.extra();
        let mut facts: Vec<(String, String)> = Vec::new();
        let mut add = |k: &str, v: String| {
            if !v.is_empty() {
                facts.push((tr(&format!("es.st.{k}")), v));
            }
        };
        let text = |k: &str| x.get(k).map(kit::value_text).unwrap_or_default();
        add("status", text("status"));
        if let Some(st) = info.get("stats").filter(|s| s.is_object()) {
            add("docs", st.get("count").map(forms::fmt_int).unwrap_or_default());
            add("size", st.get("size").map(forms::fmt_bytes).unwrap_or_default());
            if st.get("storage_size").and_then(Value::as_f64).unwrap_or(0.0) > 0.0 {
                add("storage", st.get("storage_size").map(forms::fmt_bytes).unwrap_or_default());
            }
        }
        add("shards", text("primaries"));
        add("replicas", text("replicas"));
        add("template", text("template"));
        add("timestampField", text("timestamp_field"));
        add("generation", text("generation"));
        add("uuid", text("uuid"));
        if let Some(c) = x.get("creation_date").filter(|c| !c.is_null()) {
            add("created", forms::fmt_date(c));
        }
        let col = pane_box();
        col.set_vexpand(false);
        col.append(&kit::facts(&facts));
        let kind = self.kind();
        if kind == "alias" {
            col.append(&kit::caption(&tr("es.st.indices")));
            let w = self.weak();
            let t = Table::new(
                vec![
                    Col::new(&tr("es.st.kind.index"), 0, true, move |r| {
                        let name = api::s(r, "index").to_string();
                        let b = kit::link_button(&name, true);
                        let w = w.clone();
                        b.connect_clicked(move |_| {
                            if let Some(p) = w.upgrade() {
                                p.open_object(&name, "index");
                            }
                        });
                        b.upcast()
                    }),
                    Col::new(&tr("es.st.writeIndex"), 90, false, |r| {
                        let t = if api::b(r, "is_write_index") { tr("common.yes") } else { String::new() };
                        util::label(&t).upcast()
                    }),
                    Col::new(&tr("es.st.routing"), 140, false, |r| {
                        let rt = if api::s(r, "routing").is_empty() { api::s(r, "index_routing") } else { api::s(r, "routing") };
                        kit::mono(rt, true).upcast()
                    }),
                    Col::new(&tr("es.st.filter"), 0, true, |r| match r.get("filter").filter(|f| !f.is_null()) {
                        Some(f) => {
                            let l = kit::mono(&forms::compact(f, 200), true);
                            l.set_tooltip_text(Some(&f.to_string()));
                            l.upcast()
                        }
                        None => util::label("").upcast(),
                    }),
                ],
                "",
                true,
            );
            let rows: Vec<Value> = api::arr(&x, "indices").iter().map(|v| if let Some(s) = v.as_str() { json!({"index": s}) } else { v.clone() }).collect();
            t.set_menu(|r| {
                let n = api::s(r, "index").to_string();
                vec![MenuItem::new(&tr("explorer.copyName"), "copy", move || {
                    util::copy_text(&n);
                    util::toast_info(&tr("common.copied"));
                })]
            });
            t.set_rows(rows);
            col.append(&t.root);
        }
        if kind == "datastream" {
            let backing: Vec<String> = api::arr(&x, "backing_indices")
                .iter()
                .map(|v| match v {
                    Value::String(s) => s.clone(),
                    o => {
                        let n = api::s(o, "index_name");
                        if n.is_empty() { api::s(o, "index").to_string() } else { n.to_string() }
                    }
                })
                .filter(|s| !s.is_empty())
                .collect();
            if !backing.is_empty() {
                col.append(&kit::caption(&tr("es.st.backing")));
                let fb = gtk::FlowBox::new();
                fb.set_selection_mode(gtk::SelectionMode::None);
                fb.set_column_spacing(6);
                fb.set_row_spacing(6);
                fb.set_max_children_per_line(12);
                for b in backing {
                    let btn = kit::link_button(&b, true);
                    btn.add_css_class("lemi-es-chip");
                    let w = self.weak();
                    btn.connect_clicked(move |_| {
                        if let Some(p) = w.upgrade() {
                            p.open_object(&b, "index");
                        }
                    });
                    fb.append(&btn);
                }
                col.append(&fb);
            }
        }
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_vexpand(true);
        sw.set_child(Some(&col));
        sw.upcast()
    }

    // ---------- 映射 ----------

    fn mapping_pane(self: &Rc<Self>) -> gtk::Widget {
        let pane = pane_box();
        let cap = util::hbox(8);
        let n = forms::count_fields(&self.tree.borrow());
        cap.append(&util::muted_line(&trf!("es.st.fieldCount", n = n)));
        cap.append(&util::spacer());
        let view = self.map_view.borrow().clone();
        let seg = util::Segmented::new(&[("tree", &tr("es.st.tree")), ("json", &tr("es.st.raw"))], &view);
        let w = self.weak();
        seg.connect_changed(move |v| {
            if let Some(p) = w.upgrade() {
                p.map_view.replace(v.to_string());
                p.render_body();
            }
        });
        cap.append(&seg.widget);
        if self.can_add_fields() && !self.adding.get() {
            let b = util::button(Some("plus"), &tr("es.st.addFields"));
            let w = self.weak();
            b.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.adding.set(true);
                    p.add_err.borrow_mut().clear();
                    p.field_rows.replace(vec![FieldRow::default()]);
                    p.render_body();
                }
            });
            cap.append(&b);
        }
        pane.append(&cap);
        if self.adding.get() {
            let holder = util::vbox(0);
            self.add_holder.replace(Some(holder.clone()));
            self.render_add_box();
            pane.append(&holder);
        }
        let mapping = self.info.borrow().as_ref().and_then(|i| i.get("mapping").cloned()).unwrap_or(Value::Null);
        if view == "tree" {
            let meta = forms::mapping_meta(&mapping);
            if !meta.is_empty() {
                let fb = gtk::FlowBox::new();
                fb.set_selection_mode(gtk::SelectionMode::None);
                fb.set_column_spacing(16);
                fb.set_row_spacing(2);
                fb.set_max_children_per_line(8);
                for (k, v) in &meta {
                    let item = util::hbox(6);
                    let kl = util::muted_line(k);
                    kl.add_css_class("lemi-mono");
                    kl.add_css_class("lemi-small");
                    item.append(&kl);
                    let text = match v {
                        Value::String(s) => s.clone(),
                        other => forms::compact(other, 120),
                    };
                    let vl = kit::mono(&text, false);
                    vl.add_css_class("lemi-small");
                    vl.set_tooltip_text(Some(&format!("{k} {v}")));
                    item.append(&vl);
                    fb.append(&item);
                }
                pane.append(&fb);
            }
            if self.tree.borrow().is_empty() {
                pane.append(&util::empty_state("index", &tr("es.st.noMapping"), ""));
            } else {
                pane.append(&kit::mapping_view(&self.tree.borrow()));
            }
        } else {
            let text = serde_json::to_string_pretty(&if mapping.is_null() { json!({}) } else { mapping }).unwrap_or_default();
            let (w, _) = kit::json_editor(&text, false, 0, "", true);
            w.set_vexpand(true);
            pane.append(&w);
        }
        pane.upcast()
    }

    /// 追加字段的卡片（只重建这一块，不动下面的字段树）。
    fn render_add_box(&self) {
        let Some(holder) = self.add_holder.borrow().clone() else { return };
        util::clear_box(&holder);
        let card = util::vbox(8);
        card.add_css_class("lemi-es-box");
        let head = util::hbox(4);
        let hl = util::label(&tr("es.st.addFields"));
        hl.add_css_class("lemi-bold");
        head.append(&hl);
        head.append(&util::info_tip(&tr("es.st.addFieldsHint")));
        head.append(&util::spacer());
        let toggle = gtk::Button::with_label(&tr(if self.add_raw.get() { "es.st.formMode" } else { "es.st.rawMode" }));
        toggle.add_css_class("flat");
        let w = self.weak();
        toggle.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.add_raw.set(!p.add_raw.get());
                p.render_add_box();
                p.update_dirty();
            }
        });
        head.append(&toggle);
        card.append(&head);
        if self.add_raw.get() {
            let (ew, ed) = kit::json_editor(&self.raw_text.borrow(), true, 180, "", false);
            let w = self.weak();
            let edw = Rc::downgrade(&ed);
            ed.connect_changed(move || {
                if let (Some(p), Some(ed)) = (w.upgrade(), edw.upgrade()) {
                    p.raw_text.replace(ed.text());
                    p.update_dirty();
                }
            });
            card.append(&ew);
        } else {
            let grid = gtk::Grid::new();
            grid.set_row_spacing(6);
            grid.set_column_spacing(6);
            let rows = self.field_rows.borrow().clone();
            let n = rows.len();
            for (i, r) in rows.iter().enumerate() {
                let path = util::entry(&r.path, &tr("es.st.fieldPath"));
                path.add_css_class("lemi-mono");
                path.set_hexpand(true);
                path.set_size_request(180, -1);
                let w = self.weak();
                path.connect_changed(move |e| {
                    if let Some(p) = w.upgrade() {
                        if let Some(row) = p.field_rows.borrow_mut().get_mut(i) {
                            row.path = e.text().to_string();
                        }
                        p.update_dirty();
                    }
                });
                let ty = gtk::ComboBoxText::with_entry();
                for t in forms::FIELD_TYPES {
                    ty.append_text(t);
                }
                ty.set_tooltip_text(Some(&tr("es.st.fieldType")));
                ty.set_size_request(170, -1);
                if let Some(e) = ty.child().and_downcast::<gtk::Entry>() {
                    e.set_text(&r.type_);
                    e.add_css_class("lemi-mono");
                    e.set_placeholder_text(Some(&tr("es.st.fieldType")));
                    let w = self.weak();
                    e.connect_changed(move |e| {
                        if let Some(p) = w.upgrade() {
                            if let Some(row) = p.field_rows.borrow_mut().get_mut(i) {
                                row.type_ = e.text().to_string();
                            }
                        }
                    });
                }
                let params = util::entry(&r.params, &tr("es.st.fieldParams"));
                params.add_css_class("lemi-mono");
                params.set_hexpand(true);
                params.set_size_request(220, -1);
                let w = self.weak();
                params.connect_changed(move |e| {
                    if let Some(p) = w.upgrade() {
                        if let Some(row) = p.field_rows.borrow_mut().get_mut(i) {
                            row.params = e.text().to_string();
                        }
                        p.update_dirty();
                    }
                });
                let remove = util::icon_button("minus", &tr("common.remove"));
                remove.set_sensitive(n > 1);
                let w = self.weak();
                remove.connect_clicked(move |_| {
                    if let Some(p) = w.upgrade() {
                        {
                            let mut rows = p.field_rows.borrow_mut();
                            if i < rows.len() && rows.len() > 1 {
                                rows.remove(i);
                            }
                        }
                        p.render_add_box();
                        p.update_dirty();
                    }
                });
                grid.attach(&path, 0, i as i32, 1, 1);
                grid.attach(&ty, 1, i as i32, 1, 1);
                grid.attach(&params, 2, i as i32, 1, 1);
                grid.attach(&remove, 3, i as i32, 1, 1);
            }
            card.append(&grid);
            let add_row = util::button(Some("plus"), &tr("es.st.addRow"));
            add_row.add_css_class("flat");
            add_row.set_halign(gtk::Align::Start);
            let w = self.weak();
            add_row.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.field_rows.borrow_mut().push(FieldRow::default());
                    p.render_add_box();
                }
            });
            card.append(&add_row);
        }
        let e = self.add_err.borrow().clone();
        if !e.is_empty() {
            card.append(&util::message_box("error", &e));
        }
        let foot = util::hbox(8);
        foot.append(&util::spacer());
        let cancel = gtk::Button::with_label(&tr("common.cancel"));
        let w = self.weak();
        cancel.connect_clicked(move |_| {
            let Some(p) = w.upgrade() else { return };
            glib::spawn_future_local(async move {
                if p.add_dirty() {
                    let parent = util::root_window(&p.body);
                    if !dialogs::confirm(parent.as_ref(), &tr("designer.discardTitle"), &tr("reports.discardConfirm"), &tr("reports.discard"), true).await {
                        return;
                    }
                }
                p.adding.set(false);
                p.add_err.borrow_mut().clear();
                p.raw_text.replace(RAW_SKELETON.into());
                p.field_rows.replace(vec![FieldRow::default()]);
                p.render_body();
                p.update_dirty();
            });
        });
        foot.append(&cancel);
        let preview = util::primary(&tr("es.st.previewChange"));
        let w = self.weak();
        preview.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move { p.preview_fields().await });
            }
        });
        foot.append(&preview);
        card.append(&foot);
        holder.append(&card);
    }

    async fn preview_fields(self: Rc<Self>) {
        self.add_err.borrow_mut().clear();
        let add_fields = if self.add_raw.get() {
            match forms::parse_object(&self.raw_text.borrow(), false) {
                Ok(Some(o)) => {
                    if o.contains_key("properties") {
                        Value::Object(o)
                    } else {
                        json!({ "properties": Value::Object(o) })
                    }
                }
                _ => {
                    self.add_err.replace(trf!("es.create.jsonBad", field = tr("es.st.addFields")));
                    self.render_add_box();
                    return;
                }
            }
        } else {
            match forms::build_properties(&self.field_rows.borrow()) {
                Ok(v) => {
                    if v.get("properties").and_then(Value::as_object).map(|m| m.is_empty()).unwrap_or(true) {
                        self.add_err.replace(trf!("es.st.fieldBad", n = 1));
                        self.render_add_box();
                        return;
                    }
                    v
                }
                Err((n, reason)) => {
                    self.add_err.replace(trf!(if reason == "field" { "es.st.fieldBad" } else { "es.st.paramsBad" }, n = n));
                    self.render_add_box();
                    return;
                }
            }
        };
        self.render_add_box();
        let res = self.plan(&format!("{} · {}", tr("es.st.addFields"), self.title()), json!({ "add_fields": add_fields })).await;
        if plan::succeeded(&res) {
            self.adding.set(false);
            self.raw_text.replace(RAW_SKELETON.into());
            self.field_rows.replace(vec![FieldRow::default()]);
            self.update_dirty();
        }
        self.after_change(&res);
    }

    // ---------- 设置 ----------

    fn settings_pane(self: &Rc<Self>) -> gtk::Widget {
        let pane = pane_box();
        let can_edit = self.can_edit_settings();
        let cap = util::hbox(8);
        let filter = gtk::SearchEntry::new();
        filter.set_placeholder_text(Some(&tr("es.st.filterSettings")));
        filter.set_text(&self.set_filter.borrow());
        filter.set_size_request(280, -1);
        cap.append(&filter);
        if can_edit {
            cap.append(&util::info_tip(&tr("es.st.settingsHint")));
        }
        cap.append(&util::spacer());
        let edits_cap = util::hbox(6);
        cap.append(&edits_cap);
        self.settings_cap.replace(Some(edits_cap));
        pane.append(&cap);

        let key_cell = |r: &Value| -> gtk::Widget { kit::mono(api::s(r, "k"), false).upcast() };
        let w = self.weak();
        let value_cell = move |r: &Value| -> gtk::Widget {
            let k = api::s(r, "k").to_string();
            let v = api::s(r, "v").to_string();
            let Some(p) = w.upgrade() else { return util::label("").upcast() };
            if api::b(r, "new") {
                return kit::mono(&v, false).upcast();
            }
            if can_edit && api::b(r, "dyn") {
                let e = gtk::Entry::new();
                e.add_css_class("lemi-mono");
                e.set_hexpand(true);
                let cur = p.edits.borrow().get(&k).cloned().unwrap_or_else(|| v.clone());
                e.set_text(&cur);
                let w = w.clone();
                e.connect_changed(move |e| {
                    let Some(p) = w.upgrade() else { return };
                    let t = e.text().to_string();
                    let on = {
                        let mut edits = p.edits.borrow_mut();
                        if t == v {
                            edits.remove(&k);
                        } else {
                            edits.insert(k.clone(), t);
                        }
                        edits.contains_key(&k)
                    };
                    kit::set_row_class(e, "lemi-es-edited", on);
                    p.render_settings_cap();
                    p.update_dirty();
                });
                return e.upcast();
            }
            let l = kit::mono(&v, false);
            if can_edit {
                l.set_tooltip_text(Some(&format!("{v}\n{}", tr("es.st.static"))));
            }
            l.upcast()
        };
        let w = self.weak();
        let badge_cell = move |r: &Value| -> gtk::Widget {
            if api::b(r, "new") {
                let k = api::s(r, "k").to_string();
                let b = util::icon_button("minus", &tr("common.remove"));
                b.set_halign(gtk::Align::Start);
                let w = w.clone();
                b.connect_clicked(move |_| {
                    if let Some(p) = w.upgrade() {
                        p.edits.borrow_mut().remove(&k);
                        p.render_settings_rows();
                        p.render_settings_cap();
                        p.update_dirty();
                    }
                });
                return b.upcast();
            }
            if api::b(r, "dyn") {
                let b = util::badge(&tr("es.st.dynamic"), "");
                b.set_halign(gtk::Align::Start);
                return b.upcast();
            }
            util::label("").upcast()
        };
        let table = Table::new(
            vec![
                Col::new(&tr("es.st.settingKey"), 0, true, key_cell),
                Col::new(&tr("es.st.settingValue"), 0, true, value_cell),
                Col::new("", 128, false, badge_cell),
            ],
            &tr("es.st.noSettings"),
            false,
        );
        let w = self.weak();
        table.set_tint(move |r| {
            let Some(p) = w.upgrade() else { return false };
            let on = p.edits.borrow().contains_key(api::s(r, "k"));
            on
        });
        let w = self.weak();
        table.set_menu(move |r| {
            let k = api::s(r, "k").to_string();
            let edited = match w.upgrade() {
                Some(p) => {
                    let v = p.edits.borrow().get(&k).cloned();
                    v
                }
                None => None,
            };
            let v = edited.unwrap_or_else(|| api::s(r, "v").to_string());
            vec![
                MenuItem::new(&tr("explorer.copyName"), "copy", move || {
                    util::copy_text(&k);
                    util::toast_info(&tr("common.copied"));
                }),
                MenuItem::new(&tr("linux.es.copyValue"), "code", move || {
                    util::copy_text(&v);
                    util::toast_info(&tr("common.copied"));
                }),
            ]
        });
        self.settings_table.replace(Some(table.clone()));
        pane.append(&table.root);
        {
            let w = self.weak();
            filter.connect_search_changed(move |e| {
                if let Some(p) = w.upgrade() {
                    p.set_filter.replace(e.text().to_string());
                    p.render_settings_rows();
                }
            });
        }
        if can_edit {
            pane.append(&self.add_setting_row());
        }
        self.render_settings_rows();
        self.render_settings_cap();
        pane.upcast()
    }

    /// 添加设置：可在线修改的设置名（下拉建议）、值、添加。
    fn add_setting_row(self: &Rc<Self>) -> gtk::Widget {
        let row = util::hbox(6);
        let flat = self.flat.borrow().clone();
        let key = gtk::ComboBoxText::with_entry();
        for d in self.dynamic_list().iter().filter(|d| !d.ends_with('*') && !flat.contains_key(d.as_str())) {
            key.append_text(d);
        }
        key.set_hexpand(true);
        let key_entry = key.child().and_downcast::<gtk::Entry>();
        if let Some(e) = &key_entry {
            e.add_css_class("lemi-mono");
            e.set_placeholder_text(Some(&tr("es.st.settingKey")));
        }
        let val = util::entry("", &tr("es.st.settingValue"));
        val.add_css_class("lemi-mono");
        val.set_hexpand(true);
        let add = util::button(Some("plus"), &tr("es.st.addSetting"));
        add.set_sensitive(false);
        if let Some(e) = &key_entry {
            let add = add.clone();
            e.connect_changed(move |e| add.set_sensitive(!e.text().trim().is_empty()));
        }
        let commit = {
            let w = self.weak();
            let key_entry = key_entry.clone();
            let val = val.clone();
            Rc::new(move || {
                let (Some(p), Some(ke)) = (w.upgrade(), key_entry.as_ref()) else { return };
                let k = ke.text().trim().to_string();
                if k.is_empty() {
                    return;
                }
                p.edits.borrow_mut().insert(k, val.text().to_string());
                ke.set_text("");
                val.set_text("");
                p.render_settings_rows();
                p.render_settings_cap();
                p.update_dirty();
            })
        };
        {
            let commit = commit.clone();
            add.connect_clicked(move |_| commit());
        }
        val.connect_activate(move |_| commit());
        row.append(&key);
        row.append(&val);
        row.append(&add);
        row.upcast()
    }

    fn render_settings_rows(&self) {
        let Some(table) = self.settings_table.borrow().clone() else { return };
        let q = self.set_filter.borrow().trim().to_lowercase();
        let dynamic = self.dynamic_list();
        let flat = self.flat.borrow();
        let edits = self.edits.borrow();
        let mut rows: Vec<Value> = flat
            .iter()
            .filter(|(k, v)| q.is_empty() || k.to_lowercase().contains(&q) || v.to_lowercase().contains(&q))
            .map(|(k, v)| json!({"k": k, "v": v, "dyn": forms::is_dynamic(k, &dynamic), "new": false}))
            .collect();
        // 新加的设置（不在现有设置里）
        for (k, v) in edits.iter().filter(|(k, _)| !flat.contains_key(*k)) {
            rows.push(json!({"k": k, "v": v, "dyn": true, "new": true}));
        }
        drop(flat);
        drop(edits);
        table.set_rows(rows);
    }

    fn render_settings_cap(&self) {
        let Some(cap) = self.settings_cap.borrow().clone() else { return };
        util::clear_box(&cap);
        let n = self.edits.borrow().len();
        if n == 0 {
            return;
        }
        cap.append(&util::muted_line(&trf!("es.st.edited", n = n)));
        let revert = gtk::Button::with_label(&tr("es.st.revert"));
        revert.add_css_class("flat");
        let w = self.weak();
        revert.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.edits.borrow_mut().clear();
                p.render_settings_rows();
                p.render_settings_cap();
                p.update_dirty();
            }
        });
        cap.append(&revert);
        let preview = util::primary(&tr("es.st.previewChange"));
        let w = self.weak();
        preview.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move { p.preview_settings().await });
            }
        });
        cap.append(&preview);
    }

    async fn preview_settings(self: Rc<Self>) {
        let mut s = serde_json::Map::new();
        {
            let flat = self.flat.borrow();
            for (k, v) in self.edits.borrow().iter() {
                s.insert(k.clone(), forms::setting_value(v, flat.get(k).map(String::as_str)));
            }
        }
        let res = self.plan(&format!("{} · {}", tr("es.st.settings"), self.title()), json!({ "settings": Value::Object(s) })).await;
        if plan::succeeded(&res) {
            self.edits.borrow_mut().clear();
            self.render_settings_rows();
            self.render_settings_cap();
            self.update_dirty();
        }
        self.after_change(&res);
    }

    // ---------- 别名 ----------

    fn aliases_pane(self: &Rc<Self>) -> gtk::Widget {
        let pane = pane_box();
        let can_write = self.can_write();
        let cap = util::hbox(8);
        cap.append(&util::muted_line(&tr("es.st.aliases")));
        cap.append(&util::spacer());
        if can_write {
            let b = util::button(Some("plus"), &tr("es.st.addAlias"));
            let w = self.weak();
            b.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    glib::spawn_future_local(async move {
                        let res = action_form::run_es_action(&p.ctx.server, &p.ctx.conn, &p.db(), &p.ctx.table, &p.title(), "es_add_alias", action_form::alias_fields()).await;
                        p.after_change(&res);
                    });
                }
            });
            cap.append(&b);
        }
        pane.append(&cap);
        let defs = self.extra().get("alias_defs").cloned().filter(Value::is_object).unwrap_or_else(|| json!({}));
        let rows: Vec<Value> = self
            .info
            .borrow()
            .as_ref()
            .map(|i| api::arr(i, "aliases").iter().filter_map(Value::as_str).map(|a| json!({"name": a, "def": defs.get(a).cloned().unwrap_or(Value::Null)})).collect())
            .unwrap_or_default();
        let w = self.weak();
        let name_cell = move |r: &Value| -> gtk::Widget {
            let name = api::s(r, "name").to_string();
            let b = kit::link_button(&name, true);
            let w = w.clone();
            b.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.open_object(&name, "alias");
                }
            });
            b.upcast()
        };
        let w = self.weak();
        let remove_cell = move |r: &Value| -> gtk::Widget {
            if !can_write {
                return util::label("").upcast();
            }
            let name = api::s(r, "name").to_string();
            let b = util::icon_button("trash", &tr("es.st.removeAlias"));
            b.add_css_class("lemi-danger");
            b.set_halign(gtk::Align::End);
            let w = w.clone();
            b.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.remove_alias(&name);
                }
            });
            b.upcast()
        };
        let table = Table::new(
            vec![
                Col::new(&tr("es.st.aliasName"), 0, true, name_cell),
                Col::new(&tr("es.st.writeIndex"), 96, false, |r| {
                    let yes = r.get("def").map(|d| api::b(d, "is_write_index")).unwrap_or(false);
                    util::label(&if yes { tr("common.yes") } else { String::new() }).upcast()
                }),
                Col::new(&tr("es.st.filter"), 0, true, |r| match r.get("def").and_then(|d| d.get("filter")).filter(|f| !f.is_null()) {
                    Some(f) => {
                        let l = kit::mono(&forms::compact(f, 200), true);
                        l.set_tooltip_text(Some(&f.to_string()));
                        l.upcast()
                    }
                    None => util::label("").upcast(),
                }),
                Col::new("", 52, false, remove_cell),
            ],
            &tr("es.st.noAliases"),
            false,
        );
        let w = self.weak();
        table.set_menu(move |r| {
            let name = api::s(r, "name").to_string();
            let n2 = name.clone();
            let mut items = vec![MenuItem::new(&tr("explorer.copyName"), "copy", move || {
                util::copy_text(&n2);
                util::toast_info(&tr("common.copied"));
            })];
            if can_write {
                let w = w.clone();
                let mut it = MenuItem::new(&tr("es.st.removeAlias"), "trash", move || {
                    if let Some(p) = w.upgrade() {
                        p.remove_alias(&name);
                    }
                });
                it.danger = true;
                items.push(it);
            }
            items
        });
        table.set_rows(rows);
        pane.append(&table.root);
        pane.upcast()
    }

    fn remove_alias(&self, a: &str) {
        let Some(p) = self.rc() else { return };
        let a = a.to_string();
        glib::spawn_future_local(async move {
            let title = format!("{} · {a}", trf!("es.act.es_remove_alias", name = p.title()));
            let body = json!({"action": "es_remove_alias", "db": p.db(), "table": p.ctx.table, "params": {"name": a}});
            let res = plan::open(plan::PlanReq::new(&p.ctx.server, &p.ctx.conn, &title, "/actions", body)).await;
            p.after_change(&res);
        });
    }

    // ---------- 模板定义 ----------

    fn definition_pane(self: &Rc<Self>) -> gtk::Widget {
        let pane = pane_box();
        let can_write = self.can_write();
        let cap = util::hbox(8);
        cap.append(&util::badge(&tr(&format!("es.template.{}", self.tpl_kind())), ""));
        cap.append(&util::spacer());
        if can_write {
            let save = util::primary(&tr("es.template.save"));
            let w = self.weak();
            save.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    glib::spawn_future_local(async move { p.save_template().await });
                }
            });
            cap.append(&save);
        }
        pane.append(&cap);
        if self.tpl_editor.borrow().is_none() {
            let (w, ed) = kit::json_editor(&self.tpl_original.borrow(), can_write, 0, "", true);
            w.set_vexpand(true);
            let pw = self.weak();
            ed.connect_changed(move || {
                if let Some(p) = pw.upgrade() {
                    p.update_dirty();
                }
            });
            self.tpl_editor.replace(Some((w, ed)));
        }
        if let Some((w, _)) = self.tpl_editor.borrow().as_ref() {
            if let Some(parent) = w.parent().and_downcast::<gtk::Box>() {
                parent.remove(w);
            }
            pane.append(w);
        }
        let e = self.tpl_err.borrow().clone();
        if !e.is_empty() {
            pane.append(&util::message_box("error", &e));
        }
        pane.upcast()
    }

    async fn save_template(self: Rc<Self>) {
        self.tpl_err.borrow_mut().clear();
        let text = self.tpl_editor.borrow().as_ref().map(|(_, ed)| ed.text()).unwrap_or_default();
        let Ok(Some(o)) = forms::parse_object(&text, false) else {
            self.tpl_err.replace(tr("es.template.bodyBad"));
            self.render_body();
            return;
        };
        self.render_body();
        let name = self.tpl.as_ref().map(|t| t.1.clone()).unwrap_or_else(|| self.title());
        let res = self.plan(&format!("{} · {}", tr("es.template.editTitle"), self.title()), json!({"kind": self.tpl_kind(), "name": name, "template": Value::Object(o)})).await;
        if plan::touched(&res) {
            self.tpl_original.replace(text);
            self.update_dirty();
        }
        self.after_change(&res);
    }

    // ================= 自测 =================

    /// 自测：结构读到了（或出错了）。
    pub(super) fn settled(&self) -> bool {
        !self.loading.get() && (self.info.borrow().is_some() || !self.error.borrow().is_empty())
    }

    /// 自测：改几项设置（显示改过的样子）。
    pub(super) fn selftest_edit_settings(&self, list: &[(&str, &str)]) {
        for (k, v) in list {
            self.edits.borrow_mut().insert(k.to_string(), v.to_string());
        }
        self.render_settings_rows();
        self.render_settings_cap();
        self.update_dirty();
    }

    /// 自测：打开「追加字段」并填上几行。
    pub(super) fn selftest_add_fields(&self, rows: &[(&str, &str, &str)]) {
        self.adding.set(true);
        self.field_rows.replace(rows.iter().map(|(p, t, x)| FieldRow { path: p.to_string(), type_: t.to_string(), params: x.to_string() }).collect());
        self.render_body();
        self.update_dirty();
    }
}
