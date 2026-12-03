//! 结构标签（非关系库的集合 / 索引 / 键，docs/drivers.md §7；网页版 modules/structure）：驱动登记了 `DriverUi.structure` 时
//! 承载驱动的结构页，否则显示通用的只读结构页——GET /connections/{cid}/databases/{db}/tables/{table} 返回的 CollectionInfo：
//! 字段（抽样推断的类型分布）、索引、校验规则、映射、设置、统计；统计数字与别名放在分区栏右侧。
//! 每个对象一个标签（同一对象再次打开时切到要看的分区），重启后恢复；驱动页面改了没提交时标签显示改动圆点，关闭前确认。

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::json::JsonView;
use super::nav;
use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::model::{Conn, ResultColumn};
use crate::core::{icons, tr};
use crate::features::drivers::{self, StructureCtx};
use crate::trf;
use crate::widgets::grid::DataGrid;
use crate::widgets::util;

/// 取 CollectionInfo（自测时换成写死的数据）。
pub type InfoLoader = Rc<dyn Fn() -> std::pin::Pin<Box<dyn std::future::Future<Output = Result<Value, crate::core::rpc::RpcError>>>>>;

pub fn key_of(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str) -> String {
    format!("structure:{server}:{}:{catalog}:{db}:{table}", conn.id)
}

/// 打开对象的结构标签（同一对象只开一个）；`section` 为定位到的分区（fields / indexes / validator / mapping / settings / stats）。
pub fn open(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, section: &str) -> Option<Rc<StructureTab>> {
    let wb = crate::app::workbench()?;
    let key = key_of(server, conn, catalog, db, table);
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        let page = ex.page.as_any().downcast_ref::<StructureTab>().and_then(|p| p.me.borrow().upgrade())?;
        if !section.is_empty() {
            page.show_section(section);
        }
        return Some(page);
    }
    let page = StructureTab::new(server, conn, catalog, db, table, section, None);
    wb.open(&key, page.clone(), false, true);
    Some(page)
}

/// 结构标签。
pub struct StructureTab {
    root: gtk::Box,
    server: String,
    conn: Conn,
    catalog: String,
    db: String,
    table: String,
    ctx: RefCell<Option<Rc<StructureCtx>>>,
    page: RefCell<Option<Rc<GenericStructure>>>,
    dirty: Cell<bool>,
    me: RefCell<Weak<StructureTab>>,
}

impl StructureTab {
    /// `loader` 为 None 时按接口取 CollectionInfo（自测传写死的数据）。
    pub fn new(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, section: &str, loader: Option<InfoLoader>) -> Rc<Self> {
        let root = util::vbox(0);
        root.set_vexpand(true);
        let tab = Rc::new(StructureTab {
            root: root.clone(),
            server: server.to_string(),
            conn: conn.clone(),
            catalog: catalog.to_string(),
            db: db.to_string(),
            table: table.to_string(),
            ctx: RefCell::new(None),
            page: RefCell::new(None),
            dirty: Cell::new(false),
            me: RefCell::new(Weak::new()),
        });
        tab.me.replace(Rc::downgrade(&tab));
        let section = if section.is_empty() { "fields" } else { section };
        let custom = if loader.is_none() { drivers::get(&conn.driver).and_then(|d| d.structure.clone()) } else { None };
        match custom {
            Some(f) => {
                let w = Rc::downgrade(&tab);
                let set_dirty: Rc<dyn Fn(bool)> = Rc::new(move |d| {
                    if let Some(t) = w.upgrade() {
                        if t.dirty.get() != d {
                            t.dirty.set(d);
                            crate::app::refresh_tabs();
                        }
                    }
                });
                let (srv, cid, cat, dbn, tbl) = (server.to_string(), conn.id.clone(), catalog.to_string(), db.to_string(), table.to_string());
                let changed: Rc<dyn Fn()> = Rc::new(move || {
                    if let Some(m) = crate::app::main() {
                        m.sidebar.explorer.reload_object(&srv, &cid, &cat, &dbn, &tbl);
                    }
                });
                let ctx = Rc::new(StructureCtx {
                    server: server.to_string(),
                    conn: conn.clone(),
                    catalog: catalog.to_string(),
                    db: db.to_string(),
                    table: table.to_string(),
                    section: RefCell::new(section.to_string()),
                    on_section: RefCell::new(None),
                    set_dirty,
                    changed,
                });
                let w = f(ctx.clone());
                w.set_vexpand(true);
                root.append(&w);
                tab.ctx.replace(Some(ctx));
            }
            None => {
                let page = GenericStructure::new(server, conn, catalog, db, table, section, loader);
                root.append(&page.root);
                tab.page.replace(Some(page));
            }
        }
        tab
    }

    /// 切到某个分区（再次打开同一对象的结构时）。
    pub fn show_section(&self, section: &str) {
        let ctx = self.ctx.borrow().clone();
        if let Some(c) = ctx {
            c.section.replace(section.to_string());
            let cb = c.on_section.borrow().clone();
            if let Some(f) = cb {
                f(section);
            }
            return;
        }
        if let Some(p) = self.page.borrow().as_ref() {
            p.select(section);
        }
    }

    /// 当前分区：驱动页切换后写回 ctx.section，以它为准。
    pub fn section(&self) -> String {
        if let Some(c) = self.ctx.borrow().as_ref() {
            return c.section.borrow().clone();
        }
        self.page.borrow().as_ref().map(|p| p.section.borrow().clone()).unwrap_or_default()
    }

    /// 通用结构页（驱动登记了结构页时为 None；自测用）。
    pub fn generic(&self) -> Option<Rc<GenericStructure>> {
        self.page.borrow().clone()
    }
}

impl TabPage for StructureTab {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "structure"
    }
    fn title(&self) -> String {
        format!("{} · {}", self.table, tr("structure.title"))
    }
    fn icon(&self) -> &'static str {
        "columns"
    }
    fn server(&self) -> String {
        self.server.clone()
    }
    fn conn_id(&self) -> String {
        self.conn.id.clone()
    }
    fn db(&self) -> String {
        self.db.clone()
    }
    fn table(&self) -> String {
        self.table.clone()
    }
    fn is_prod(&self) -> bool {
        self.conn.is_prod()
    }
    fn dirty(&self) -> bool {
        self.dirty.get()
    }
    fn shortcut(&self, name: &str) -> bool {
        if name == "refresh" {
            if let Some(p) = self.page.borrow().clone() {
                p.load();
                return true;
            }
        }
        false
    }
    fn persist(&self) -> Value {
        json!({"kind": "structure", "server": self.server, "connection_id": self.conn.id, "catalog": self.catalog, "db": self.db, "table": self.table, "section": self.section()})
    }
    fn read_state(&self, _max_rows: usize) -> Value {
        let mut st = json!({"kind": "structure", "title": self.title(), "connection_id": self.conn.id, "db": self.db, "table": self.table, "section": self.section()});
        if !self.catalog.is_empty() {
            st["catalog"] = json!(self.catalog);
        }
        st
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}

// ---------- 通用的只读结构页 ----------

/// 通用的只读结构页（网页版 StructureTab.vue）。
pub struct GenericStructure {
    pub root: gtk::Box,
    server: String,
    conn: Conn,
    catalog: String,
    db: String,
    table: String,
    pub section: RefCell<String>,
    info: RefCell<Option<Value>>,
    error: RefCell<String>,
    loading: Cell<bool>,
    loader: Option<InfoLoader>,
    kind_badge: gtk::Label,
    spinner: gtk::Spinner,
    subbar: gtk::Box,
    body: gtk::Box,
    views: RefCell<Vec<Rc<JsonView>>>,
    grids: RefCell<Vec<Rc<DataGrid>>>,
    me: RefCell<Weak<GenericStructure>>,
}

fn fmt_int(n: f64) -> String {
    let neg = n < 0.0;
    let s = format!("{}", n.abs().round() as u64);
    let mut out = String::new();
    for (i, ch) in s.chars().enumerate() {
        if i > 0 && (s.len() - i) % 3 == 0 {
            out.push(',');
        }
        out.push(ch);
    }
    if neg {
        format!("-{out}")
    } else {
        out
    }
}

fn pct(x: f64) -> String {
    if x >= 0.995 || x == 0.0 {
        format!("{}%", (x * 100.0).round())
    } else {
        let v = (x * 1000.0).round() / 10.0;
        format!("{}%", if v.fract() == 0.0 { format!("{v:.0}") } else { format!("{v:.1}") })
    }
}

fn col(name: &str, kind: &str) -> ResultColumn {
    ResultColumn { name: name.to_string(), type_name: String::new(), kind: kind.to_string(), ..Default::default() }
}

impl GenericStructure {
    pub fn new(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, section: &str, loader: Option<InfoLoader>) -> Rc<Self> {
        super::style::ensure();
        let root = util::vbox(0);
        root.set_vexpand(true);
        // 工具栏
        let bar = util::hbox(6);
        bar.add_css_class("lemi-toolbar");
        let ic = icons::image("columns", 16);
        ic.add_css_class("lemi-muted");
        ic.set_margin_start(6);
        bar.append(&ic);
        let title = util::label(table);
        title.add_css_class("lemi-heading");
        util::ellipsize(&title);
        title.set_max_width_chars(48);
        bar.append(&title);
        let kind_badge = util::badge("", "");
        kind_badge.set_visible(false);
        bar.append(&kind_badge);
        let model = nav::model_of(server, conn);
        let db_label = if model == "search" && db == "_" { String::new() } else { nav::db_label(conn, db) };
        let place: Vec<String> = [catalog.to_string(), db_label].into_iter().filter(|s| !s.is_empty()).collect();
        if !place.is_empty() {
            let w = util::muted_line(&place.join(" · "));
            w.add_css_class("lemi-small");
            bar.append(&w);
        }
        bar.append(&util::spacer());
        let spinner = gtk::Spinner::new();
        spinner.set_visible(false);
        bar.append(&spinner);
        let open_data = util::icon_button("table", &tr("explorer.openData"));
        let console = util::icon_button("terminal", &tr("explorer.newConsole"));
        let refresh = util::icon_button("refresh", &format!("{} (F5)", tr("common.refresh")));
        bar.append(&open_data);
        bar.append(&console);
        bar.append(&refresh);
        root.append(&bar);
        let subbar = util::hbox(12);
        subbar.add_css_class("lemi-host-subbar");
        subbar.set_visible(false);
        root.append(&subbar);
        let body = util::vbox(0);
        body.set_vexpand(true);
        root.append(&body);
        let p = Rc::new(GenericStructure {
            root,
            server: server.to_string(),
            conn: conn.clone(),
            catalog: catalog.to_string(),
            db: db.to_string(),
            table: table.to_string(),
            section: RefCell::new(if section.is_empty() { "fields".into() } else { section.to_string() }),
            info: RefCell::new(None),
            error: RefCell::new(String::new()),
            loading: Cell::new(false),
            loader,
            kind_badge,
            spinner,
            subbar,
            body,
            views: RefCell::new(Vec::new()),
            grids: RefCell::new(Vec::new()),
            me: RefCell::new(Weak::new()),
        });
        p.me.replace(Rc::downgrade(&p));
        {
            let w = Rc::downgrade(&p);
            open_data.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    super::open_data(&p.server, &p.conn, &p.catalog, &p.db, &p.table, &Value::Null);
                }
            });
            let w = Rc::downgrade(&p);
            console.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    crate::features::console::open_cat(&p.server, &p.conn, &p.catalog, &p.db, "", false);
                }
            });
            let w = Rc::downgrade(&p);
            refresh.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.load();
                }
            });
        }
        p.show_body();
        p.load();
        p
    }

    /// 取 CollectionInfo。
    pub fn load(self: &Rc<Self>) {
        if self.loading.get() {
            return;
        }
        self.loading.set(true);
        self.error.replace(String::new());
        self.spinner.set_visible(true);
        self.spinner.start();
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = match &me.loader {
                Some(f) => f().await,
                None => {
                    let mut q = json!({});
                    if !me.catalog.is_empty() {
                        q["catalog"] = json!(me.catalog);
                    }
                    api::get_q(&me.server, &format!("/connections/{}/databases/{}/tables/{}", api::enc(&me.conn.id), api::enc(&me.db), api::enc(&me.table)), q).await
                }
            };
            me.loading.set(false);
            me.spinner.stop();
            me.spinner.set_visible(false);
            match r {
                Ok(v) => {
                    me.info.replace(Some(v));
                    let ok = me.sections().iter().any(|(id, _)| *id == *me.section.borrow());
                    if !ok {
                        me.section.replace("fields".into());
                    }
                }
                Err(e) => {
                    me.error.replace(e.text());
                }
            }
            me.render_subbar();
            me.show_body();
        });
    }

    /// 切到某个分区。
    pub fn select(self: &Rc<Self>, s: &str) {
        let mut s = if s.is_empty() { "fields".to_string() } else { s.to_string() };
        if self.info.borrow().is_some() && !self.sections().iter().any(|(id, _)| *id == s) {
            s = "fields".into();
        }
        self.section.replace(s);
        self.render_subbar();
        self.show_body();
    }

    fn sections(&self) -> Vec<(String, String)> {
        let mut out = vec![("fields".to_string(), tr("structure.fields")), ("indexes".to_string(), tr("structure.indexes"))];
        let info = self.info.borrow();
        let Some(i) = info.as_ref() else { return out };
        let has = |k: &str| i.get(k).map(|v| !v.is_null()).unwrap_or(false);
        if has("validator") {
            out.push(("validator".into(), tr("structure.validator")));
        }
        if has("mapping") {
            out.push(("mapping".into(), tr("structure.mapping")));
        }
        if has("settings") {
            out.push(("settings".into(), tr("structure.settings")));
        }
        if i.get("stats").map(Value::is_object).unwrap_or(false) || i.get("extra").and_then(Value::as_object).map(|o| !o.is_empty()).unwrap_or(false) {
            out.push(("stats".into(), nav::action_label("stats")));
        }
        out
    }

    /// 统计数字：文档数、数据、存储、索引大小。
    fn stat_facts(&self) -> Vec<(String, String)> {
        let info = self.info.borrow();
        let Some(s) = info.as_ref().and_then(|i| i.get("stats")).filter(|s| s.is_object()) else { return Vec::new() };
        let num = |k: &str| s.get(k).and_then(Value::as_f64).unwrap_or(0.0);
        let mut out = vec![(tr("structure.count"), fmt_int(num("count"))), (tr("structure.size"), util::format_bytes(num("size")))];
        if num("storage_size") > 0.0 {
            out.push((tr("structure.storage"), util::format_bytes(num("storage_size"))));
        }
        if num("index_size") > 0.0 {
            out.push((tr("structure.indexSize"), util::format_bytes(num("index_size"))));
        }
        out
    }

    fn render_subbar(self: &Rc<Self>) {
        util::clear_box(&self.subbar);
        let info = self.info.borrow().clone();
        let Some(info) = info else {
            self.subbar.set_visible(false);
            return;
        };
        self.subbar.set_visible(true);
        let kind = api::s(&info, "kind");
        self.kind_badge.set_text(kind);
        self.kind_badge.set_visible(!kind.is_empty());
        let secs = self.sections();
        let opts: Vec<(&str, &str)> = secs.iter().map(|(a, b)| (a.as_str(), b.as_str())).collect();
        let seg = util::Segmented::new(&opts, &self.section.borrow());
        {
            let w = Rc::downgrade(self);
            // 标签恢复保存的是当前分区（退出时由 persist 取）
            seg.connect_changed(move |s| {
                if let Some(p) = w.upgrade() {
                    p.section.replace(s.to_string());
                    p.show_body();
                }
            });
        }
        self.subbar.append(&seg.widget);
        self.subbar.append(&util::spacer());
        for (k, v) in self.stat_facts() {
            let bx = util::hbox(4);
            let kl = util::muted_line(&k);
            kl.add_css_class("lemi-small");
            bx.append(&kl);
            let vl = util::label(&v);
            vl.add_css_class("lemi-small");
            bx.append(&vl);
            self.subbar.append(&bx);
        }
        for a in api::arr(&info, "aliases") {
            if let Some(s) = a.as_str() {
                self.subbar.append(&util::badge(s, "accent"));
            }
        }
    }

    fn show_body(self: &Rc<Self>) {
        util::clear_box(&self.body);
        self.views.borrow_mut().clear();
        self.grids.borrow_mut().clear();
        let err = self.error.borrow().clone();
        if !err.is_empty() {
            let b = util::message_box("error", &err);
            util::margin(&b, 16);
            b.set_valign(gtk::Align::Start);
            self.body.append(&b);
            return;
        }
        let info = self.info.borrow().clone();
        let Some(info) = info else {
            let sp = util::spinner();
            sp.set_size_request(24, 24);
            sp.set_halign(gtk::Align::Center);
            sp.set_valign(gtk::Align::Center);
            sp.set_vexpand(true);
            self.body.append(&sp);
            return;
        };
        let section = self.section.borrow().clone();
        match section.as_str() {
            "indexes" => self.indexes(&info),
            "validator" | "mapping" | "settings" => {
                let v = JsonView::new(info.get(&section).cloned().unwrap_or(Value::Null), "tree", 2);
                v.root.set_vexpand(true);
                self.body.append(&v.root);
                self.views.borrow_mut().push(v);
            }
            "stats" => self.stats(&info),
            _ => self.fields(&info),
        }
    }

    fn empty(&self, text: &str) {
        let l = util::muted_line(text);
        l.set_margin_start(16);
        l.set_margin_top(14);
        self.body.append(&l);
    }

    /// 字段：名称、类型分布（多于一种时带占比）、出现比例（抽样）或文档数、示例值。
    fn fields(&self, info: &Value) {
        let fields = api::arr(info, "fields").to_vec();
        let sampled = info.get("sampled").and_then(Value::as_f64).unwrap_or(0.0);
        let cap = util::hbox(4);
        cap.set_margin_start(12);
        cap.set_margin_top(8);
        cap.set_margin_bottom(6);
        let l = util::label(&trf!("structure.fieldCount", n = fields.len()));
        l.add_css_class("lemi-host-caption");
        cap.append(&l);
        if sampled > 0.0 {
            cap.append(&util::info_tip(&trf!("structure.sampled", n = fmt_int(sampled))));
        }
        // 表格编辑用的键（_id 等）写在说明行里
        let keys: Vec<String> = api::arr(info, "key").iter().filter_map(|k| k.as_str().map(String::from)).collect();
        if !keys.is_empty() {
            let k = util::muted_line(&format!("·  {} {}", tr("structure.keys"), keys.join(", ")));
            k.add_css_class("lemi-small");
            k.add_css_class("lemi-mono");
            cap.append(&k);
        }
        self.body.append(&cap);
        if fields.is_empty() {
            self.empty(&tr("structure.noFields"));
            return;
        }
        let cols = vec![col(&tr("structure.field"), "string"), col(&tr("structure.types"), "string"), col(&tr("structure.present"), "decimal"), col(&tr("structure.sample"), "other")];
        let rows: Vec<Vec<Value>> = fields
            .iter()
            .map(|f| {
                let mut types: Vec<(String, f64)> = f.get("types").and_then(Value::as_object).map(|o| o.iter().map(|(k, v)| (k.clone(), v.as_f64().unwrap_or(0.0))).collect()).unwrap_or_default();
                types.sort_by(|a, b| b.1.partial_cmp(&a.1).unwrap_or(std::cmp::Ordering::Equal));
                let n = types.len();
                let type_text = types.iter().map(|(t, s)| if n > 1 { format!("{t} {}", pct(*s)) } else { t.clone() }).collect::<Vec<_>>().join("   ");
                let count = f.get("count").and_then(Value::as_f64).unwrap_or(0.0);
                let present = if sampled > 0.0 { pct(count / sampled) } else { fmt_int(count) };
                vec![json!(api::s(f, "name")), json!(type_text), json!(present), f.get("sample").cloned().unwrap_or(json!({"$none": true}))]
            })
            .collect();
        let g = DataGrid::new();
        g.set_data_model("document");
        g.set_data(&cols, rows, false, Vec::new());
        g.root.set_vexpand(true);
        self.body.append(&g.root);
        self.grids.borrow_mut().push(g);
    }

    /// 索引：名称、键（有序）、属性（UNIQUE / SPARSE / TTL / PARTIAL）。
    fn indexes(&self, info: &Value) {
        let list = api::arr(info, "indexes").to_vec();
        if list.is_empty() {
            self.empty(&tr("structure.noIndexes"));
            return;
        }
        let cols = vec![col(&tr("structure.indexName"), "string"), col(&tr("structure.keys"), "string"), col(&tr("structure.props"), "string")];
        let rows: Vec<Vec<Value>> = list
            .iter()
            .map(|ix| {
                let keys = ix
                    .get("keys")
                    .and_then(Value::as_object)
                    .map(|o| o.iter().map(|(k, v)| format!("{k}: {}", match v { Value::String(s) => s.clone(), other => other.to_string() })).collect::<Vec<_>>().join(", "))
                    .unwrap_or_default();
                let mut props: Vec<String> = Vec::new();
                if api::b(ix, "unique") {
                    props.push("UNIQUE".into());
                }
                if api::b(ix, "sparse") {
                    props.push("SPARSE".into());
                }
                if let Some(t) = ix.get("ttl").filter(|t| !t.is_null()) {
                    props.push(format!("TTL {}s", crate::core::model::value_text(t)));
                }
                if let Some(p) = ix.get("partial").filter(|p| !p.is_null()) {
                    props.push(format!("PARTIAL {}", p));
                }
                vec![json!(api::s(ix, "name")), json!(keys), json!(props.join(" · "))]
            })
            .collect();
        let g = DataGrid::new();
        g.set_data(&cols, rows, false, Vec::new());
        g.root.set_vexpand(true);
        self.body.append(&g.root);
        self.grids.borrow_mut().push(g);
    }

    /// 统计与驱动特有的信息（键的类型、编码等）。
    fn stats(&self, info: &Value) {
        let mut facts = self.stat_facts();
        if let Some(o) = info.get("extra").and_then(Value::as_object) {
            for (k, v) in o {
                facts.push((k.clone(), match v { Value::String(s) => s.clone(), other => other.to_string() }));
            }
        }
        let c = api::s(info, "comment");
        if !c.is_empty() {
            facts.push((tr("common.description"), c.to_string()));
        }
        if facts.is_empty() {
            self.empty(&tr("common.empty"));
            return;
        }
        let g = gtk::Grid::new();
        g.set_row_spacing(6);
        g.set_column_spacing(24);
        util::margin(&g, 16);
        for (i, (k, v)) in facts.iter().enumerate() {
            let kl = util::label(k);
            kl.add_css_class("lemi-host-kv-key");
            kl.set_valign(gtk::Align::Start);
            g.attach(&kl, 0, i as i32, 1, 1);
            let vl = gtk::Label::new(Some(v));
            vl.set_xalign(0.0);
            vl.set_selectable(true);
            vl.set_wrap(true);
            vl.set_wrap_mode(gtk::pango::WrapMode::WordChar);
            vl.set_max_width_chars(80);
            vl.add_css_class("lemi-mono");
            g.attach(&vl, 1, i as i32, 1, 1);
        }
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&g));
        sw.set_vexpand(true);
        self.body.append(&sw);
    }
}
