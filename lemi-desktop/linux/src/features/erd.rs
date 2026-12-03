//! ER 图标签（§8.6）：勾选库里的表，按外键由核心排版（`render.erd`），原生绘制与交互：拖动表格、
//! 滚轮缩放、拖空白处平移、适应窗口；布局按「服务器/连接/库」存在客户端设置的 layouts 里；
//! 导出 SVG（`render.erd_svg`）/ PNG（同一份绘制指令画到位图）。

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::collections::{HashMap, HashSet};
use std::rc::{Rc, Weak};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use crate::app::theme;
use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::Conn;
use crate::core::rpc::call;
use crate::core::tr;
use crate::trf;
use crate::widgets::scene::{export_png, parse_items, Fit, Scene, SceneView};
use crate::widgets::{dialogs, util};

const DEFAULT_LIMIT: usize = 40;

pub struct ErdPage {
    root: gtk::Box,
    server: String,
    conn: Conn,
    /// PostgreSQL 的数据库（空 = 连接设置的默认数据库）
    catalog: String,
    db: String,
    view: Rc<SceneView>,
    tables: RefCell<Vec<String>>,
    selected: RefCell<HashSet<String>>,
    cache: RefCell<HashMap<String, Value>>,
    nodes: RefCell<Map<String, Value>>,
    /// render.erd 返回的外键（补齐了 from_y、to_y、nullable、label），拖动时原样交给 render.erd_edges
    fks: RefCell<Value>,
    /// 拖动中：正在请求连线时记下最新的位置，回来后再请求一次（同时只有一个请求）
    edges_busy: Cell<bool>,
    edges_next: RefCell<Option<(String, f64, f64)>>,
    list_box: gtk::Box,
    filter: gtk::SearchEntry,
    show_types: gtk::CheckButton,
    compact: gtk::CheckButton,
    progress: gtk::Label,
    seq: Cell<u64>,
    timer: RefCell<Option<glib::SourceId>>,
    me: RefCell<Weak<ErdPage>>,
}

pub fn open(server: &str, conn: &Conn, db: &str) {
    open_cat(server, conn, "", db);
}

/// 带 catalog 打开（PostgreSQL 非默认数据库里的模式）。
pub fn open_cat(server: &str, conn: &Conn, catalog: &str, db: &str) {
    let Some(wb) = crate::app::workbench() else { return };
    let key = if catalog.is_empty() { format!("erd:{server}:{}:{db}", conn.id) } else { format!("erd:{server}:{}:{catalog}:{db}", conn.id) };
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        return;
    }
    let page = ErdPage::new(server, conn, catalog, db);
    wb.open(&key, page, false, true);
}

/// 请求带上 catalog（有的话）。
fn with_catalog(path: String, catalog: &str) -> String {
    if catalog.is_empty() {
        path
    } else {
        format!("{path}?catalog={}", api::enc(catalog))
    }
}

fn layout_key(server: &str, conn: &str, db: &str) -> String {
    format!("{server}/{conn}/{db}")
}

impl ErdPage {
    fn new(server: &str, conn: &Conn, catalog: &str, db: &str) -> Rc<Self> {
        let root = util::vbox(0);
        let bar = util::hbox(2);
        bar.add_css_class("lemi-toolbar");
        let zoom_in = util::icon_button("zoom-in", &tr("erd.zoomIn"));
        let zoom_out = util::icon_button("zoom-out", &tr("erd.zoomOut"));
        let fit = util::icon_button("fit", &tr("erd.fit"));
        let reset = util::button(None, "100%");
        reset.add_css_class("flat");
        reset.set_tooltip_text(Some(&tr("erd.resetZoom")));
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        let svg = util::button(Some("download"), &tr("erd.exportSvg"));
        svg.add_css_class("flat");
        let png = util::button(Some("image"), &tr("erd.exportPng"));
        png.add_css_class("flat");
        for w in [refresh.upcast_ref::<gtk::Widget>(), zoom_out.upcast_ref(), reset.upcast_ref(), zoom_in.upcast_ref(), fit.upcast_ref()] {
            bar.append(w);
        }
        bar.append(&util::spacer());
        let progress = util::muted_line("");
        bar.append(&progress);
        bar.append(&svg);
        bar.append(&png);
        root.append(&bar);
        let paned = gtk::Paned::new(gtk::Orientation::Horizontal);
        let side = util::vbox(6);
        util::margin(&side, 8);
        side.set_size_request(220, -1);
        let filter = gtk::SearchEntry::new();
        filter.set_placeholder_text(Some(&tr("erd.filter")));
        side.append(&filter);
        let sel_row = util::hbox(4);
        let all = gtk::Button::with_label(&tr("erd.selectAll"));
        all.add_css_class("flat");
        let none = gtk::Button::with_label(&tr("erd.selectNone"));
        none.add_css_class("flat");
        sel_row.append(&all);
        sel_row.append(&none);
        side.append(&sel_row);
        let list_box = util::vbox(1);
        let lsw = gtk::ScrolledWindow::new();
        lsw.set_child(Some(&list_box));
        lsw.set_vexpand(true);
        side.append(&lsw);
        side.append(&util::heading(&tr("erd.display")));
        let show_types = gtk::CheckButton::with_label(&tr("linux.erd.showTypes"));
        show_types.set_active(true);
        let compact = gtk::CheckButton::with_label(&tr("erd.keysOnly"));
        side.append(&show_types);
        side.append(&compact);
        paned.set_start_child(Some(&side));
        let view = SceneView::new(Fit::Free);
        view.area.set_vexpand(true);
        view.area.set_hexpand(true);
        paned.set_end_child(Some(&view.area));
        paned.set_position(240);
        // 侧栏保持宽度、不被压到最小宽度以下（否则左边被裁掉），变窄时缩画布
        paned.set_resize_start_child(false);
        paned.set_shrink_start_child(false);
        paned.set_shrink_end_child(true);
        paned.set_vexpand(true);
        root.append(&paned);
        let page = Rc::new(ErdPage {
            root,
            server: server.into(),
            conn: conn.clone(),
            catalog: catalog.into(),
            db: db.into(),
            view: view.clone(),
            tables: RefCell::new(Vec::new()),
            selected: RefCell::new(HashSet::new()),
            cache: RefCell::new(HashMap::new()),
            nodes: RefCell::new(Map::new()),
            fks: RefCell::new(Value::Array(vec![])),
            edges_busy: Cell::new(false),
            edges_next: RefCell::new(None),
            list_box,
            filter: filter.clone(),
            show_types: show_types.clone(),
            compact: compact.clone(),
            progress,
            seq: Cell::new(0),
            timer: RefCell::new(None),
            me: RefCell::new(Weak::new()),
        });
        page.me.replace(Rc::downgrade(&page));
        let v = view.clone();
        zoom_in.connect_clicked(move |_| v.zoom_by(1.2));
        let v = view.clone();
        zoom_out.connect_clicked(move |_| v.zoom_by(1.0 / 1.2));
        let v = view.clone();
        fit.connect_clicked(move |_| v.fit_view());
        let v = view.clone();
        reset.connect_clicked(move |_| v.reset_zoom());
        let w = Rc::downgrade(&page);
        refresh.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.cache.borrow_mut().clear();
                p.load_list();
            }
        });
        let w = Rc::downgrade(&page);
        filter.connect_search_changed(move |_| {
            if let Some(p) = w.upgrade() {
                p.render_list();
            }
        });
        let w = Rc::downgrade(&page);
        all.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                let vis = p.visible_tables();
                p.selected.borrow_mut().extend(vis);
                p.render_list();
                p.schedule();
            }
        });
        let w = Rc::downgrade(&page);
        none.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                let vis: HashSet<String> = p.visible_tables().into_iter().collect();
                p.selected.borrow_mut().retain(|t| !vis.contains(t));
                p.render_list();
                p.schedule();
            }
        });
        for c in [&show_types, &compact] {
            let w = Rc::downgrade(&page);
            c.connect_toggled(move |_| {
                if let Some(p) = w.upgrade() {
                    p.schedule();
                }
            });
        }
        let w = Rc::downgrade(&page);
        view.connect_node_drag(move |id, dx, dy, end| {
            let Some(p) = w.upgrade() else { return };
            if end {
                p.save_position(id, dx, dy);
            } else {
                p.drag_edges(id, dx, dy);
            }
        });
        let w = Rc::downgrade(&page);
        svg.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.export_svg();
            }
        });
        let w = Rc::downgrade(&page);
        png.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.export_png();
            }
        });
        let w = Rc::downgrade(&page);
        theme::on_change(move || {
            let Some(p) = w.upgrade() else { return false };
            p.schedule();
            true
        });
        page.load_list();
        page
    }

    fn visible_tables(&self) -> Vec<String> {
        let q = self.filter.text().to_lowercase();
        self.tables.borrow().iter().filter(|t| q.is_empty() || t.to_lowercase().contains(&q)).cloned().collect()
    }

    fn load_list(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            match api::get(&me.server, &with_catalog(format!("/connections/{}/databases/{}/objects", api::enc(&me.conn.id), api::enc(&me.db)), &me.catalog)).await {
                Ok(v) => {
                    let names: Vec<String> = api::arr(&v, "tables").iter().map(|t| api::s(t, "name").to_string()).collect();
                    if me.selected.borrow().is_empty() {
                        me.selected.replace(names.iter().take(DEFAULT_LIMIT).cloned().collect());
                        if names.len() > DEFAULT_LIMIT {
                            util::toast_info(&trf!("erd.limited", total = names.len(), n = DEFAULT_LIMIT));
                        }
                    }
                    me.tables.replace(names);
                    me.render_list();
                    me.schedule();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn render_list(self: &Rc<Self>) {
        util::clear_box(&self.list_box);
        let vis = self.visible_tables();
        if vis.is_empty() {
            self.list_box.append(&util::muted(&tr(if self.tables.borrow().is_empty() { "erd.noTables" } else { "erd.noMatch" })));
        }
        for t in vis {
            let c = gtk::CheckButton::with_label(&t);
            c.set_active(self.selected.borrow().contains(&t));
            let w = Rc::downgrade(self);
            c.connect_toggled(move |c| {
                if let Some(p) = w.upgrade() {
                    if c.is_active() {
                        p.selected.borrow_mut().insert(t.clone());
                    } else {
                        p.selected.borrow_mut().remove(&t);
                    }
                    p.schedule();
                }
            });
            self.list_box.append(&c);
        }
    }

    fn schedule(self: &Rc<Self>) {
        if let Some(id) = self.timer.borrow_mut().take() {
            id.remove();
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local_once(std::time::Duration::from_millis(300), move || {
            if let Some(p) = w.upgrade() {
                p.timer.borrow_mut().take();
                glib::spawn_future_local(async move { p.build().await });
            }
        });
        self.timer.replace(Some(id));
    }

    /// 取表结构（并发 6 个）后请求排版。
    async fn build(self: &Rc<Self>) {
        let seq = self.seq.get() + 1;
        self.seq.set(seq);
        let order: Vec<String> = self.tables.borrow().iter().filter(|t| self.selected.borrow().contains(*t)).cloned().collect();
        let need: Vec<String> = order.iter().filter(|t| !self.cache.borrow().contains_key(*t)).cloned().collect();
        let total = need.len();
        let mut done = 0;
        let mut failed = 0;
        for chunk in need.chunks(6) {
            let futs: Vec<_> = chunk
                .iter()
                .map(|t| {
                    let path = with_catalog(format!("/connections/{}/databases/{}/tables/{}", api::enc(&self.conn.id), api::enc(&self.db), api::enc(t)), &self.catalog);
                    let server = self.server.clone();
                    let t = t.clone();
                    async move { (t, api::get(&server, &path).await) }
                })
                .collect();
            for f in futs {
                let (t, r) = f.await;
                done += 1;
                match r {
                    Ok(v) => {
                        self.cache.borrow_mut().insert(t, v);
                    }
                    Err(_) => failed += 1,
                }
                if seq == self.seq.get() {
                    self.progress.set_text(&trf!("erd.fetching", done = done, total = total));
                }
            }
            if seq != self.seq.get() {
                return;
            }
        }
        self.progress.set_text(&if failed > 0 { trf!("erd.failed", n = failed) } else { String::new() });
        let cache = self.cache.borrow().clone();
        let infos: Vec<&Value> = order.iter().filter_map(|t| cache.get(t)).collect();
        if infos.is_empty() {
            self.view.set_scene(Scene::default());
            return;
        }
        let params = self.request(&infos, &order);
        match call("render.erd", params).await {
            Ok(v) => {
                if seq != self.seq.get() {
                    return;
                }
                self.nodes.replace(v.get("nodes").and_then(Value::as_object).cloned().unwrap_or_default());
                self.fks.replace(v.get("fks").cloned().unwrap_or(Value::Array(vec![])));
                self.view.offsets.borrow_mut().clear();
                let mut scene = Scene::parse(v.get("scene").unwrap_or(&Value::Null));
                if scene.w <= 0.0 {
                    scene.w = v.get("w").and_then(Value::as_f64).unwrap_or(800.0);
                    scene.h = v.get("h").and_then(Value::as_f64).unwrap_or(600.0);
                }
                let first = self.view.scene().is_none();
                self.view.set_scene(scene);
                if first {
                    let vv = self.view.clone();
                    glib::idle_add_local_once(move || vv.fit_view());
                }
            }
            Err(e) => {
                self.progress.set_text(&e.text());
                self.view.set_scene(Scene::parse(&json!({"w": 480, "h": 60, "items": [{"t": "text", "x": 16, "y": 32, "s": e.text(), "size": 13, "color": crate::core::palette::css("text_secondary")}]})));
            }
        }
    }

    /// render.erd / render.erd_svg 的请求：选中的表、它们之间的外键、保存的位置、显示选项。
    fn request(&self, infos: &[&Value], order: &[String]) -> Value {
        let in_set: HashSet<&str> = order.iter().map(String::as_str).collect();
        let tables: Vec<Value> = infos
            .iter()
            .map(|ti| {
                let fk_cols: HashSet<String> = api::arr(ti, "foreign_keys").iter().flat_map(|f| api::arr(f, "columns").iter().filter_map(|c| c.as_str().map(String::from)).collect::<Vec<_>>()).collect();
                json!({
                    "key": api::s(ti, "name"), "name": api::s(ti, "name"),
                    "columns": api::arr(ti, "columns").iter().map(|c| json!({
                        "name": api::s(c, "name"), "type": api::s(c, "type"), "pk": api::b(c, "primary_key"), "fk": fk_cols.contains(api::s(c, "name")), "nullable": api::b(c, "nullable"),
                    })).collect::<Vec<_>>(),
                })
            })
            .collect();
        let fks: Vec<Value> = infos
            .iter()
            .flat_map(|ti| {
                let from = api::s(ti, "name").to_string();
                api::arr(ti, "foreign_keys")
                    .iter()
                    .filter(|f| in_set.contains(api::s(f, "ref_table")))
                    .map(|f| json!({"from": from, "from_cols": f.get("columns"), "to": api::s(f, "ref_table"), "to_cols": f.get("ref_columns"), "name": api::s(f, "name")}))
                    .collect::<Vec<_>>()
            })
            .collect();
        let positions = ctx().setting("layouts").get(layout_key(&self.server, &self.conn.id, &self.db)).and_then(|l| l.get("erd")).cloned().unwrap_or_else(|| json!({}));
        json!({"tables": tables, "fks": fks, "positions": positions, "theme": theme::theme_name(), "options": {"show_types": self.show_types.is_active(), "compact": self.compact.is_active()}})
    }

    /// 拖动中：按新位置只重算连线（render.erd_edges），替换场景里的 __edges 组。
    fn drag_edges(self: &Rc<Self>, id: &str, dx: f64, dy: f64) {
        if self.edges_busy.get() {
            self.edges_next.replace(Some((id.to_string(), dx, dy)));
            return;
        }
        let mut nodes = self.nodes.borrow().clone();
        if let Some(Value::Array(a)) = nodes.get_mut(id) {
            if a.len() >= 2 {
                let x = a[0].as_f64().unwrap_or(0.0) + dx;
                let y = a[1].as_f64().unwrap_or(0.0) + dy;
                a[0] = json!(x);
                a[1] = json!(y);
            }
        }
        self.edges_busy.set(true);
        let me = self.clone();
        let params = json!({"nodes": nodes, "fks": *self.fks.borrow(), "theme": theme::theme_name()});
        glib::spawn_future_local(async move {
            if let Ok(v) = call("render.erd_edges", params).await {
                let items = parse_items(v.get("scene").and_then(|s| s.get("items")).unwrap_or(&Value::Null));
                me.view.replace_group("__edges", items);
            }
            me.edges_busy.set(false);
            if let Some((id, dx, dy)) = me.edges_next.borrow_mut().take() {
                me.drag_edges(&id, dx, dy);
            }
        });
    }

    /// 拖动结束：把这张表的新位置存进客户端设置，再按位置重新排版（连线重新走）。
    fn save_position(self: &Rc<Self>, id: &str, dx: f64, dy: f64) {
        let base = self.nodes.borrow().get(id).and_then(Value::as_array).cloned().unwrap_or_default();
        let x = base.first().and_then(Value::as_f64).unwrap_or(0.0) + dx;
        let y = base.get(1).and_then(Value::as_f64).unwrap_or(0.0) + dy;
        let key = layout_key(&self.server, &self.conn.id, &self.db);
        let mut cur = ctx().setting("layouts").get(&key).cloned().unwrap_or_else(|| json!({}));
        if !cur.is_object() {
            cur = json!({});
        }
        let mut erd = cur.get("erd").cloned().unwrap_or_else(|| json!({}));
        if !erd.is_object() {
            erd = json!({});
        }
        // 第一次拖动时把其他表的当前位置也记下（之后排版保持不动）
        for (k, v) in self.nodes.borrow().iter() {
            if erd.get(k).is_none() {
                if let Some(a) = v.as_array() {
                    erd[k] = json!([a.first(), a.get(1)]);
                }
            }
        }
        erd[id] = json!([x.round(), y.round()]);
        cur["erd"] = erd;
        ctx().update_settings(json!({"layouts": {key: cur}}));
        let me = self.clone();
        glib::spawn_future_local(async move { me.build().await });
    }

    fn export_svg(self: &Rc<Self>) {
        if self.view.scene().is_none() {
            return;
        }
        let me = self.clone();
        glib::spawn_future_local(async move {
            let Some(path) = dialogs::save_file(None, &tr("erd.exportSvg"), &format!("{}-er.svg", me.db), &[("SVG", &["*.svg"])]).await else { return };
            // 用当前的布局与选项重新请求 SVG
            let cache = me.cache.borrow().clone();
            let order: Vec<String> = me.tables.borrow().iter().filter(|t| me.selected.borrow().contains(*t)).cloned().collect();
            let infos: Vec<&Value> = order.iter().filter_map(|t| cache.get(t)).collect();
            let r = call("render.erd_svg", me.request(&infos, &order)).await;
            match r {
                Ok(v) => match call("file.write_text", json!({"path": path.to_string_lossy(), "text": api::s(&v, "svg")})).await {
                    Ok(_) => util::toast_ok(&tr("common.saved")),
                    Err(e) => util::toast_error(&e.text()),
                },
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn export_png(self: &Rc<Self>) {
        let Some(scene) = self.view.scene() else { return };
        let db = self.db.clone();
        glib::spawn_future_local(async move {
            if let Some(path) = dialogs::save_file(None, &tr("erd.exportPng"), &format!("{db}-er.png"), &[("PNG", &["*.png"])]).await {
                match export_png(&scene, &path, 2.0) {
                    Ok(()) => util::toast_ok(&tr("common.saved")),
                    Err(e) => util::toast_error(&format!("{}：{e}", tr("erd.pngFailed"))),
                }
            }
        });
    }
}

impl TabPage for ErdPage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "erd"
    }
    fn title(&self) -> String {
        format!("{} · ER", self.db)
    }
    fn icon(&self) -> &'static str {
        "erd"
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
    fn is_prod(&self) -> bool {
        self.conn.is_prod()
    }
    fn persist(&self) -> Value {
        json!({"kind": "erd", "server": self.server, "connection_id": self.conn.id, "catalog": self.catalog, "db": self.db})
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}
