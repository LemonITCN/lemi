//! 引用块（spec §16.7 / §24.8）：```lemi-chart <id>```、```lemi-table <结果ID>```、```lemi-diagram <id>```。
//! 聊天里按 ID 现取（图表可重新执行刷新）；报告里用保存时的快照。图表与图由核心排版（render.chart / render.mermaid），
//! 原生绘制；结果表用只读的数据表格。

use std::cell::{Cell, RefCell};
use std::rc::Rc;
use std::time::Duration;

use gtk::prelude::*;
use gtk::glib;
use serde_json::{json, Value};

use crate::app::theme;
use crate::core::api;
use crate::core::model::ResultColumn;
use crate::core::{icons, tr};
use crate::widgets::grid::DataGrid;
use crate::widgets::scene::{export_png, Fit, Scene, SceneView};
use crate::widgets::{dialogs, util};

pub struct ChartBox {
    pub root: gtk::Box,
    pub view: Rc<SceneView>,
    chart: RefCell<Value>,
    state: RefCell<Vec<Value>>,
    camera: RefCell<Option<Value>>,
    width: Cell<i32>,
    height: Cell<i32>,
    seq: Rc<Cell<u64>>,
    resize_timer: RefCell<Option<glib::SourceId>>,
    /// 最近一次渲染失败的原因（成功后清空；自测据此判断）。
    pub error: Rc<RefCell<Option<String>>>,
    /// 最近一次的绘制指令原文（自测导出 SVG 对照用）。
    pub raw: Rc<RefCell<Value>>,
}

impl ChartBox {
    /// 图表（ECharts option）或 Mermaid 图（chart.kind = mermaid / code）。
    pub fn new(chart: Value, height: i32) -> Rc<Self> {
        let view = SceneView::new(Fit::Width);
        view.area.set_content_height(height);
        let root = util::vbox(0);
        root.append(&view.area);
        let b = Rc::new(ChartBox {
            root,
            view,
            chart: RefCell::new(chart),
            state: RefCell::new(Vec::new()),
            camera: RefCell::new(None),
            width: Cell::new(560),
            height: Cell::new(height),
            seq: Rc::new(Cell::new(0)),
            resize_timer: RefCell::new(None),
            error: Rc::new(RefCell::new(None)),
            raw: Rc::new(RefCell::new(Value::Null)),
        });
        {
            let w = Rc::downgrade(&b);
            b.view.connect_act(move |a| {
                if let Some(b) = w.upgrade() {
                    // 图例开关等：把动作带回下一次渲染请求的 state（核心不保存界面状态）
                    let mut st = b.state.borrow_mut();
                    if let Some(i) = st.iter().position(|x| *x == a) {
                        st.remove(i);
                    } else {
                        st.push(a);
                    }
                    drop(st);
                    b.render();
                }
            });
            let w = Rc::downgrade(&b);
            b.view.connect_camera(move |cam| {
                if let Some(b) = w.upgrade() {
                    b.camera.replace(Some(cam));
                    b.render();
                }
            });
            let w = Rc::downgrade(&b);
            b.view.area.connect_resize(move |_, width, _| {
                let Some(b) = w.upgrade() else { return };
                if (width - b.width.get()).abs() < 40 || width < 50 {
                    return;
                }
                if let Some(id) = b.resize_timer.borrow_mut().take() {
                    id.remove();
                }
                let w2 = Rc::downgrade(&b);
                let id = glib::timeout_add_local_once(Duration::from_millis(250), move || {
                    if let Some(b) = w2.upgrade() {
                        b.resize_timer.borrow_mut().take();
                        b.width.set(width);
                        b.render();
                    }
                });
                b.resize_timer.replace(Some(id));
            });
            let w = Rc::downgrade(&b);
            theme::on_change(move || {
                let Some(b) = w.upgrade() else { return false };
                b.render();
                true
            });
        }
        b.render();
        b
    }

    pub fn set_chart(&self, chart: Value) {
        self.chart.replace(chart);
        self.state.borrow_mut().clear();
        self.render();
    }

    fn is_mermaid(chart: &Value) -> bool {
        chart.get("kind").and_then(Value::as_str) == Some("mermaid") || (chart.get("option").is_none() && chart.get("code").is_some())
    }

    pub fn render(&self) {
        let seq = self.seq.get() + 1;
        self.seq.set(seq);
        let chart = self.chart.borrow().clone();
        let width = self.width.get().max(240);
        let height = self.height.get();
        let theme = theme::theme_name();
        let (method, params) = if Self::is_mermaid(&chart) {
            let code = chart.get("code").and_then(Value::as_str).or_else(|| chart.get("diagram").and_then(|d| d.get("code")).and_then(Value::as_str)).unwrap_or("").to_string();
            ("render.mermaid", json!({"code": code, "theme": theme, "max_width": width}))
        } else {
            let mut p = json!({"chart": chart, "width": width, "height": height, "theme": theme});
            let st = self.state.borrow();
            if !st.is_empty() {
                p["state"] = Value::Array(st.clone());
            }
            if let Some(c) = self.camera.borrow().as_ref() {
                p["camera"] = c.clone();
            }
            ("render.chart", p)
        };
        let view = self.view.clone();
        let me_seq = self.seq.clone();
        let err = self.error.clone();
        let raw = self.raw.clone();
        crate::core::rpc::rpc().call(method, params, move |r| {
            if me_seq.get() != seq {
                return;
            }
            match r {
                Ok(v) => {
                    let s = v.get("scene").unwrap_or(&v);
                    // Mermaid 语法错误：场景里画出错误，另给 error
                    let syntax = v.get("error").filter(|e| !e.is_null()).map(|e| format!("{}: {}", e.get("line").and_then(Value::as_i64).unwrap_or(0), e.get("message").and_then(Value::as_str).unwrap_or("")));
                    err.replace(syntax);
                    raw.replace(s.clone());
                    view.set_scene(Scene::parse(s));
                }
                Err(e) => {
                    // 画一行错误
                    let msg = e.text();
                    err.replace(Some(format!("{} ({})", msg, e.code)));
                    view.set_scene(Scene::parse(&json!({"w": 400, "h": 40, "items": [{"t": "text", "x": 8, "y": 24, "s": msg, "size": 12, "color": crate::core::palette::css("danger")}]})));
                }
            }
        });
    }

    pub fn scene(&self) -> Option<Rc<Scene>> {
        self.view.scene()
    }
}

/// 一个引用块：标题栏 + 内容。
pub fn block(server: &str, kind: &str, id: &str, caption: &str, snapshot: Option<&Value>) -> gtk::Box {
    let card = util::vbox(6);
    card.add_css_class("lemi-card");
    let head = util::hbox(6);
    let icon = match kind {
        "table" => "table",
        "chart" => "chart",
        _ => "flowchart",
    };
    head.append(&icons::image(icon, 14));
    let title = util::label(if !caption.is_empty() {
        caption.to_string()
    } else {
        tr(match kind {
            "table" => "agent.block.table",
            "chart" => "agent.block.chart",
            _ => "agent.block.diagram",
        })
    }
    .as_str());
    title.add_css_class("lemi-heading");
    util::ellipsize(&title);
    title.set_hexpand(true);
    head.append(&title);
    card.append(&head);
    let body = util::vbox(0);
    body.append(&util::spinner());
    card.append(&body);

    let server = server.to_string();
    let kind = kind.to_string();
    let id = id.to_string();
    let snapshot = snapshot.cloned();
    let head2 = head.clone();
    glib::spawn_future_local(async move {
        let data: Result<Value, String> = match &snapshot {
            Some(snap) => {
                let key = match kind.as_str() {
                    "chart" => "charts",
                    "table" => "tables",
                    _ => "diagrams",
                };
                snap.get(key).and_then(|m| m.get(&id)).cloned().ok_or_else(|| tr("agent.block.missing"))
            }
            None => {
                if kind == "table" {
                    api::get_q(&server, &format!("/agent/results/{}", api::enc(&id)), json!({"limit": "500"}))
                        .await
                        .map(|r| {
                            let res = r.get("result").cloned().unwrap_or(Value::Null);
                            json!({"title": res.get("title"), "sql": res.get("sql"), "connection_id": res.get("connection_id"), "db": res.get("db"),
                                "columns": r.get("columns"), "rows": r.get("rows"), "total": r.get("total"), "truncated": res.get("truncated")})
                        })
                        .map_err(|e| e.text())
                } else {
                    api::get(&server, &format!("/charts/{}", api::enc(&id))).await.map(|r| r.get("chart").cloned().unwrap_or(r)).map_err(|e| e.text())
                }
            }
        };
        util::clear_box(&body);
        match data {
            Err(e) => {
                body.append(&util::message_box("error", &e));
            }
            Ok(d) => {
                if let Some(t) = d.get("title").and_then(Value::as_str) {
                    if !t.is_empty() {
                        title.set_text(t);
                    }
                }
                if kind == "table" {
                    let cols: Vec<ResultColumn> = serde_json::from_value(d.get("columns").cloned().unwrap_or(Value::Null)).unwrap_or_default();
                    let rows: Vec<Vec<Value>> = serde_json::from_value(d.get("rows").cloned().unwrap_or(Value::Null)).unwrap_or_default();
                    let n = rows.len();
                    let grid = DataGrid::new();
                    grid.set_data(&cols, rows, false, vec![]);
                    let h = ((n.min(10) as f64 + 1.6) * 24.0 * theme::zoom()).max(80.0);
                    grid.root.set_min_content_height(h as i32);
                    grid.root.set_max_content_height(300);
                    grid.root.set_propagate_natural_height(true);
                    grid.root.set_has_frame(true);
                    body.append(&grid.root);
                    let total = d.get("total").and_then(Value::as_i64).unwrap_or(n as i64);
                    if total as usize > n {
                        body.append(&util::muted(&crate::trf!("agent.moreRows", n = total as usize - n)));
                    }
                } else {
                    let chart = ChartBox::new(d.clone(), 300);
                    body.append(&chart.root);
                    // 导出 PNG、重新执行刷新
                    let png = util::icon_button("download", &tr("linux.chart.exportPng"));
                    {
                        let chart = chart.clone();
                        let title = title.clone();
                        png.connect_clicked(move |b| {
                            let Some(scene) = chart.scene() else { return };
                            let parent = util::root_window(b);
                            let name = format!("{}.png", title.text());
                            glib::spawn_future_local(async move {
                                if let Some(p) = dialogs::save_file(parent.as_ref(), &tr("linux.chart.exportPng"), &name, &[("PNG", &["*.png"])]).await {
                                    match export_png(&scene, &p, 2.0) {
                                        Ok(()) => util::toast_info(&tr("common.saved")),
                                        Err(e) => util::toast_error(&e),
                                    }
                                }
                            });
                        });
                    }
                    head2.append(&png);
                    if snapshot.is_none() && kind == "chart" && d.get("refreshable").and_then(Value::as_bool).unwrap_or(false) {
                        let rb = util::icon_button("refresh", &tr("agent.block.refresh"));
                        let server = server.clone();
                        let id = id.clone();
                        let chart = chart.clone();
                        rb.connect_clicked(move |_| {
                            let server = server.clone();
                            let id = id.clone();
                            let chart = chart.clone();
                            glib::spawn_future_local(async move {
                                match api::post(&server, &format!("/charts/{}/refresh", api::enc(&id)), json!({})).await {
                                    Ok(r) => {
                                        chart.set_chart(r.get("chart").cloned().unwrap_or(r));
                                        util::toast_info(&tr("agent.block.refreshed"));
                                    }
                                    Err(e) => util::toast_error(&e.text()),
                                }
                            });
                        });
                        head2.append(&rb);
                    }
                    // 保持 ChartBox 存活
                    unsafe {
                        body.set_data("lemi-chart", chart);
                    }
                }
            }
        }
    });
    card
}

/// 独立的 Mermaid 图（Markdown 里的 ```mermaid 代码块）。
pub fn mermaid(code: &str) -> gtk::Box {
    let card = util::vbox(0);
    let chart = ChartBox::new(json!({"kind": "mermaid", "code": code}), 260);
    card.append(&chart.root);
    unsafe {
        card.set_data("lemi-chart", chart);
    }
    card
}
