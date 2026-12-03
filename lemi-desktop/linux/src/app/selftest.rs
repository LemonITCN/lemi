//! 自测（docs/desktop.md §10）：`Lemi --selftest <输出目录>`。
//!
//! 用临时数据目录启动真实核心，`selftest.seed` 建示例库、图表、报告与一段回放的智能体对话，依次打开各主要页面，
//! 用 `gtk::WidgetPaintable` + `GskRenderer::render_texture` 把窗口渲染成 PNG，最后写 `report.json`。
//! 只在 Xvfb（或 broadway）这类虚拟显示上跑：窗口要真正画过一帧才有内容可取，绝不截取真实屏幕。

use std::cell::Cell;
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::time::{Duration, Instant};

use gtk::prelude::*;
use gtk::{glib, graphene};
use serde_json::{json, Value};

use super::{MainWindow, VERSION};
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::rpc::{call, rpc};
use crate::core::strings;
use crate::core::tr;
use crate::widgets::lemi_block::ChartBox;
use crate::widgets::scene::{Fit, Scene, SceneView};
use crate::widgets::markdown::MarkdownView;
use crate::widgets::util;

const SERVER: &str = "local";

pub struct Report {
    pub out: PathBuf,
    pages: Vec<Value>,
    seed: Value,
    errors: Vec<String>,
    /// 页面上的错误提示框不算失败（Markdown 样例里故意引用了不存在的图表与结果）
    ignore_boxes: bool,
}

impl Report {
    fn new(out: PathBuf) -> Self {
        Report { out, pages: Vec::new(), seed: Value::Null, errors: Vec::new(), ignore_boxes: false }
    }

    /// 渲染一张图并登记结果；`err` 为页面自身检测到的错误（渲染引擎未接上、接口失败等）。
    pub async fn shot(&mut self, name: &str, w: &impl IsA<gtk::Widget>, err: Option<String>) {
        let t = Instant::now();
        let w = w.as_ref().clone();
        settle(&w, 0).await;
        let file = format!("{name}.png");
        let mut errors: Vec<String> = err.into_iter().collect();
        if !self.ignore_boxes {
            errors.extend(collect_error_boxes(&w));
        }
        errors.extend(util::take_error_log());
        let shot = capture(&w, &self.out.join(&file));
        let mut page = json!({"name": name, "file": file, "ms": t.elapsed().as_millis() as u64});
        match shot {
            Ok((pw, ph)) => {
                page["w"] = json!(pw);
                page["h"] = json!(ph);
                page["ok"] = json!(errors.is_empty());
            }
            Err(e) => {
                page["file"] = Value::Null;
                page["ok"] = json!(false);
                errors.insert(0, format!("capture: {e}"));
            }
        }
        if !errors.is_empty() {
            errors.dedup();
            page["error"] = json!(errors.join("\n"));
        }
        eprintln!("selftest: {name} {}", if page["ok"] == json!(true) { "ok" } else { "FAIL" });
        self.pages.push(page);
    }

    pub fn skip(&mut self, name: &str, why: &str) {
        self.pages.push(json!({"name": name, "file": Value::Null, "ok": false, "skipped": true, "error": why}));
    }

    /// 不截图的检查项（文件操作、远程接口等）。
    pub fn check(&mut self, name: &str, r: Result<String, String>) {
        let ok = r.is_ok();
        eprintln!("selftest: {name} {}", if ok { "ok" } else { "FAIL" });
        match r {
            Ok(detail) => self.pages.push(json!({"name": name, "kind": "check", "file": Value::Null, "ok": true, "detail": detail})),
            Err(e) => self.pages.push(json!({"name": name, "kind": "check", "file": Value::Null, "ok": false, "error": e})),
        }
    }

    fn write(&self, started: Instant, fatal: Option<&str>) -> bool {
        let failed: Vec<&str> = self.pages.iter().filter(|p| p["ok"] != json!(true) && p.get("skipped").is_none()).filter_map(|p| p["name"].as_str()).collect();
        let ok = fatal.is_none() && failed.is_empty();
        let rep = json!({
            "ok": ok,
            "ui": "linux",
            "version": VERSION,
            "gtk": format!("{}.{}.{}", gtk::major_version(), gtk::minor_version(), gtk::micro_version()),
            "renderer": std::env::var("GSK_RENDERER").unwrap_or_default(),
            "duration_ms": started.elapsed().as_millis() as u64,
            "error": fatal,
            "failed": failed,
            "seed": self.seed,
            "pages": self.pages,
            "missing_strings": strings::missing(),
            "errors": self.errors,
        });
        let _ = std::fs::create_dir_all(&self.out);
        if let Err(e) = std::fs::write(self.out.join("report.json"), serde_json::to_vec_pretty(&rep).unwrap_or_default()) {
            eprintln!("selftest: 写 report.json 失败：{e}");
        }
        ok
    }
}

/// 各功能模块自测用的环境（`selftest.seed` 建好的示例数据）。
pub struct Env {
    pub main: Rc<MainWindow>,
    /// `selftest.seed` 的返回（workspace_id、connection_id、report_id、chart_id……）
    pub seed: Value,
    /// 本机服务器（"local"）
    pub server: String,
    pub ws: String,
    /// 示例 SQLite 连接「示例库」
    pub conn: crate::core::model::Conn,
}

/// 只跑部分自测（开发时用）：环境变量 `LEMI_SELFTEST_ONLY=core,backup,…`；不设为全部。
/// 分区：core（第一轮各页）、backup、health、notify、tasks、monitor、accounts、reports、admin、about、
/// generic、postgres、mongodb、redis、elasticsearch、dark。
fn want(section: &str) -> bool {
    match std::env::var("LEMI_SELFTEST_ONLY") {
        Ok(v) if !v.trim().is_empty() => v.split(',').any(|x| x.trim() == section),
        _ => true,
    }
}

/// 启动失败（核心起不来、握手失败）：只写报告。
pub fn fail(out: &Path, e: &str) {
    let rep = Report::new(out.to_path_buf());
    rep.write(Instant::now(), Some(e));
    eprintln!("selftest: 启动失败：{e}");
    std::process::exit(2);
}

/// 等界面排版并画完：先等 `ms` 毫秒，再等窗口画两帧（没映射的控件最多等 1 秒）。
pub async fn settle(w: &gtk::Widget, ms: u64) {
    if ms > 0 {
        glib::timeout_future(Duration::from_millis(ms)).await;
    }
    let (tx, rx) = async_channel::bounded::<()>(1);
    let n = Rc::new(Cell::new(0));
    let id = w.add_tick_callback(move |_, _| {
        n.set(n.get() + 1);
        if n.get() >= 2 {
            let _ = tx.try_send(());
            return glib::ControlFlow::Break;
        }
        glib::ControlFlow::Continue
    });
    if glib::future_with_timeout(Duration::from_millis(1000), rx.recv()).await.is_err() {
        id.remove();
    }
}

/// 轮询等待条件成立（最多 `secs` 秒）。
pub async fn wait_until(secs: u64, f: impl Fn() -> bool) -> bool {
    let end = Instant::now() + Duration::from_secs(secs);
    while Instant::now() < end {
        if f() {
            return true;
        }
        glib::timeout_future(Duration::from_millis(100)).await;
    }
    f()
}

/// 控件当前画面 → PNG。
fn capture(w: &gtk::Widget, path: &Path) -> Result<(i32, i32), String> {
    let (width, height) = (w.width(), w.height());
    if width <= 0 || height <= 0 {
        return Err("widget has no size (not mapped)".into());
    }
    let paintable = gtk::WidgetPaintable::new(Some(w));
    let snap = gtk::Snapshot::new();
    paintable.snapshot(&snap, width as f64, height as f64);
    let node = snap.to_node().ok_or("empty render node")?;
    let native = w.native().ok_or("widget has no native")?;
    let renderer = native.renderer().ok_or("no renderer")?;
    let tex = renderer.render_texture(&node, Some(&graphene::Rect::new(0.0, 0.0, width as f32, height as f32)));
    tex.save_to_png(path).map_err(|e| e.to_string())?;
    Ok((width, height))
}

/// 页面里显示出来的错误提示框（`util::message_box("error")`）。
fn collect_error_boxes(root: &gtk::Widget) -> Vec<String> {
    let mut out = Vec::new();
    let mut stack = vec![root.clone()];
    while let Some(w) = stack.pop() {
        if !w.is_mapped() {
            continue;
        }
        if w.has_css_class("lemi-errorbox") {
            if let Some(l) = w.downcast_ref::<gtk::Label>() {
                let t = l.text().to_string();
                if !t.trim().is_empty() {
                    out.push(t);
                }
            }
        }
        let mut c = w.first_child();
        while let Some(ch) = c {
            c = ch.next_sibling();
            stack.push(ch);
        }
    }
    out
}

pub fn test_window(title: &str, width: i32, height: i32, child: &impl IsA<gtk::Widget>) -> gtk::Window {
    let win = gtk::Window::builder().title(title).default_width(width).default_height(height).build();
    let sw = gtk::ScrolledWindow::new();
    sw.set_hscrollbar_policy(gtk::PolicyType::Never);
    let bx = util::vbox(8);
    util::margin(&bx, 16);
    bx.append(child);
    sw.set_child(Some(&bx));
    win.set_child(Some(&sw));
    win.present();
    win
}

pub async fn run(main: Rc<MainWindow>, out: PathBuf, data: PathBuf) {
    let started = Instant::now();
    let _ = std::fs::create_dir_all(&out);
    let mut rep = Report::new(out.clone());
    main.window.set_default_size(1280, 800);
    main.window.unmaximize();
    main.window.present();
    settle(main.window.upcast_ref(), 600).await;

    // 示例数据
    let seed = match call("selftest.seed", json!({})).await {
        Ok(v) => v,
        Err(e) => {
            let msg = format!("selftest.seed: {} ({})", e.text(), e.code);
            rep.errors.push(msg.clone());
            rep.shot("startup", &main.window, Some(msg.clone())).await;
            finish(&rep, started, Some(&msg), &data);
            return;
        }
    };
    rep.seed = seed.clone();
    let ws = api::s(&seed, "workspace_id").to_string();
    let conn_id = api::s(&seed, "connection_id").to_string();
    let db = { let d = api::s(&seed, "db"); if d.is_empty() { "main".to_string() } else { d.to_string() } };
    ctx().set_current(SERVER, &ws);
    ctx().invalidate_conns(SERVER);
    let _ = ctx().reload_servers().await;
    main.sidebar.explorer.reload();
    settle(main.window.upcast_ref(), 800).await;
    main.sidebar.explorer.expand_for_selftest().await;
    rep.shot("explorer", &main.window, None).await;

    let conn = match ctx().conn_fetch(SERVER, &conn_id).await {
        Ok(c) => c,
        Err(e) => {
            let msg = format!("GET /connections/{conn_id}: {} ({})", e.text(), e.code);
            finish(&rep, started, Some(&msg), &data);
            return;
        }
    };

    let samples = match call("selftest.samples", json!({})).await {
        Ok(v) => v,
        Err(e) => {
            rep.check("selftest.samples", Err(err_text(e)));
            Value::Null
        }
    };
    if want("core") {
        // 控制台：两条语句、多结果标签
        let sql = "SELECT status, COUNT(*) AS orders, SUM(total) AS revenue\nFROM orders\nGROUP BY status\nORDER BY orders DESC;\n\nSELECT * FROM customers LIMIT 200;\n";
        match crate::features::console::open_ex(SERVER, &conn, &db, sql, false, "", false) {
            Some(p) => {
                let r = p.run(true, None).await;
                let err = if r.is_none() { Some("console run failed".to_string()) } else { None };
                rep.shot("console", &main.window, err).await;
                // 执行计划（explain.parse 统一成树）
                if let Some(p2) = crate::features::console::open_ex(SERVER, &conn, &db, "SELECT o.id, c.name FROM orders o JOIN customers c ON c.id = o.customer_id WHERE o.status = 'paid' ORDER BY o.total DESC", false, "", false) {
                    p2.explain().await;
                    settle(main.window.upcast_ref(), 400).await;
                    rep.shot("console-explain", &main.window, None).await;
                }
            }
            None => rep.shot("console", &main.window, Some("console did not open".into())).await,
        }

        // 取消：慢语句执行中发 cancel（新的正整数请求 id），很快回 canceled
        cancel_check(&mut rep, &conn, &db).await;

        // 表格带改动：改两个单元格、加一行、删一行
        match crate::features::table::open(SERVER, &conn, &db, "customers", &json!({}), false) {
            Some(t) => {
                t.wait_loaded().await;
                let g = t.grid();
                let rows = g.view.model().rows.len();
                if rows > 4 {
                    g.view.set_value(0, 1, json!("Selftest"));
                    g.view.set_value(1, 2, json!("selftest@example.com"));
                    g.view.select_data(3, None);
                    g.view.delete_selected_rows();
                    g.view.add_row(None);
                    // 回到顶部，让改动的行出现在画面里
                    g.view.select_data(1, Some(2));
                    g.view.scroll_to(0, 0);
                }
                settle(main.window.upcast_ref(), 300).await;
                let err = if rows == 0 { Some("table loaded no rows".to_string()) } else { None };
                rep.shot("table-edits", &main.window, err).await;
                // 提交前的变更集（grid.changeset）与将执行的 SQL（/data/apply 的 dry_run）
                let r = match g.build_changes().await {
                    Ok(mut body) => {
                        body["dry_run"] = json!(true);
                        api::post(SERVER, &format!("/connections/{}/data/apply", api::enc(&conn.id)), body)
                            .await
                            .map_err(err_text)
                            .and_then(|v| {
                                let n = api::arr(&v, "statements").len();
                                if n > 0 { Ok(format!("{n} statements")) } else { Err(format!("no statements: {v}")) }
                            })
                    }
                    Err(e) => Err(err_text(e)),
                };
                rep.check("grid.changeset", r);
                // 复制为 UPDATE（grid.copy：查询语言、键列与每行原始键值）
                g.view.select_data(2, None);
                g.copy("update");
                glib::timeout_future(Duration::from_millis(600)).await;
                let text = match gtk::gdk::Display::default() {
                    Some(d) => d.clipboard().read_text_future().await.ok().flatten().map(|t| t.to_string()).unwrap_or_default(),
                    None => String::new(),
                };
                rep.check("grid.copy", if text.starts_with("UPDATE") && text.contains("WHERE") && !text.contains("\"id\" = '") { Ok(text.lines().next().unwrap_or("").chars().take(100).collect()) } else { Err(format!("unexpected: {}", text.chars().take(200).collect::<String>())) });
                // 转置视图
                g.view.set_transposed(true);
                rep.shot("table-transposed", &main.window, None).await;
                g.view.set_transposed(false);
            }
            None => rep.shot("table-edits", &main.window, Some("table did not open".into())).await,
        }

        crate::features::designer::open(SERVER, &conn, &db, "orders");
        settle(main.window.upcast_ref(), 1500).await;
        rep.shot("designer", &main.window, None).await;

        crate::features::ddl::open(SERVER, &conn, &db, "table", "orders");
        settle(main.window.upcast_ref(), 1000).await;
        rep.shot("ddl", &main.window, None).await;

        crate::features::erd::open(SERVER, &conn, &db);
        settle(main.window.upcast_ref(), 2500).await;
        rep.shot("erd", &main.window, None).await;

        // AI 面板：回放的对话
        main.show_ai();
        settle(main.window.upcast_ref(), 600).await;
        let conv = api::s(&seed, "conversation_id").to_string();
        if conv.is_empty() {
            rep.skip("ai-panel", "seed has no conversation_id");
        } else {
            main.ai.open(&conv).await;
            settle(main.window.upcast_ref(), 2000).await;
            rep.shot("ai-panel", &main.window, None).await;
        }

        // 公共样例（§8.12，三端同一套，也是核心金样测试的输入）：图表、Mermaid、Markdown、ER 图
        for (i, s) in api::arr(&samples, "charts").iter().enumerate() {
            let title = api::s(s, "title").to_string();
            let name = format!("chart-{:02}", i + 1);
            let chart = s.get("chart").cloned().unwrap_or(Value::Null);
            let err = chart_shot(&mut rep, &name, &title, chart.clone(), 760, 420).await;
            let _ = err;
            // 带数值格式与按坐标轴提示的样例（监控、延迟、百分比、数值格式）：再出一张悬停在中间分段的图，核对指示线与提示框
            if chart.to_string().contains("lemi_format") {
                chart_hover_shot(&mut rep, &format!("{name}-hover"), &title, chart, 760, 420).await;
            }
        }
        for (i, s) in api::arr(&samples, "mermaid").iter().enumerate() {
            let title = api::s(s, "title").to_string();
            let chart = json!({"kind": "mermaid", "code": api::s(s, "code")});
            chart_shot(&mut rep, &format!("mermaid-{}", i + 1), &title, chart, 860, 560).await;
        }
        {
            let md = MarkdownView::new(SERVER);
            let text = samples.get("markdown").and_then(Value::as_str).map(String::from).unwrap_or_default();
            md.set_text(&text, false);
            let win = test_window("markdown", 860, 1100, &md.root);
            let m2 = md.clone();
            wait_until(8, move || m2.parsed.get()).await;
            settle(win.upcast_ref(), 2500).await;
            let err = md.error.borrow().clone().or_else(|| if text.is_empty() { Some("no markdown sample".into()) } else { None });
            rep.ignore_boxes = true;
            rep.shot("markdown", &win, err).await;
            rep.ignore_boxes = false;
            win.destroy();
        }
        for (i, s) in api::arr(&samples, "erd").iter().enumerate() {
            let title = api::s(s, "title").to_string();
            let req = s.get("request").cloned().unwrap_or(Value::Null);
            let view = SceneView::new(Fit::Width);
            view.area.set_content_height(560);
            let win = test_window(&title, 1000, 640, &view.area);
            let mut raw = Value::Null;
            let err = match call("render.erd", req).await {
                Ok(v) => {
                    raw = v.get("scene").cloned().unwrap_or(Value::Null);
                    view.set_scene(Scene::parse(&raw));
                    None
                }
                Err(e) => Some(err_text(e)),
            };
            settle(win.upcast_ref(), 300).await;
            let name = format!("erd-sample-{}", i + 1);
            rep.shot(&name, &win, err).await;
            set_title(&mut rep, &title);
            save_scene_svg(&rep, &name, raw).await;
            win.destroy();
        }

        // 文件操作（§7）
        file_checks(&mut rep, &main, &seed, &conn, &db).await;

        // 连接表单（按驱动 Info.form 通用渲染）：编辑示例库
        crate::features::connection::open_dialog(SERVER, &ws, Some(conn.clone()), "");
        let prefix = format!("{} · ", tr("conn.editTitle"));
        let p2 = prefix.clone();
        let found = wait_until(8, move || {
            gtk::Window::list_toplevels().into_iter().filter_map(|w| w.downcast::<gtk::Window>().ok()).any(|w| w.is_visible() && w.title().map(|t| t.starts_with(&p2)).unwrap_or(false))
        })
        .await;
        match gtk::Window::list_toplevels().into_iter().filter_map(|w| w.downcast::<gtk::Window>().ok()).find(|w| w.is_visible() && w.title().map(|t| t.starts_with(&prefix)).unwrap_or(false)) {
            Some(win) if found => {
                settle(win.upcast_ref(), 600).await;
                rep.shot("connection-dialog", &win, None).await;
                win.close();
            }
            _ => rep.shot("connection-dialog", &main.window, Some("connection dialog did not open".into())).await,
        }

        // 本机 SQLite 文件（§5.3）：就地新建一个空库并在对象树里展开
        local_sqlite_check(&mut rep, &main, &ws).await;

        // 远程服务器：本机打开对外服务、建管理员，再把它当远程服务器添加并走完整的登录界面（含绑定两步验证）
        remote_phase(&mut rep, &main).await;

        // 核心崩溃：显示提示条，点「重新启动」后重新握手（§2.1）
        core_crash_check(&mut rep, &main).await;

        // 设置各页
        if let Some((win, stack)) = crate::features::settings::window_for_selftest() {
            win.set_default_size(980, 700);
            for id in ["general", "editor", "grid", "service", "servers", "account", "security", "workspace", "members"] {
                stack.set_visible_child_name(id);
                settle(win.upcast_ref(), 1200).await;
                rep.shot(&format!("settings-{id}"), &win, None).await;
            }
            win.close();
        }

    }

    // 第二轮各模块（每个模块自己出页面截图与检查项）：先收起 AI 面板，各页按完整的工作区宽度截图
    main.hide_ai();
    settle(main.window.upcast_ref(), 300).await;
    let env = Env { main: main.clone(), seed: seed.clone(), server: SERVER.to_string(), ws: ws.clone(), conn: conn.clone() };
    if want("backup") {
        crate::features::backup::selftest(&mut rep, &env).await;
    }
    if want("health") {
        crate::features::health::selftest(&mut rep, &env).await;
    }
    if want("notify") {
        crate::features::notify::selftest(&mut rep, &env).await;
    }
    if want("tasks") {
        crate::features::tasks::selftest(&mut rep, &env).await;
    }
    if want("monitor") {
        crate::features::monitor::selftest(&mut rep, &env).await;
    }
    if want("accounts") {
        crate::features::accounts::selftest(&mut rep, &env).await;
    }
    if want("reports") {
        crate::features::reports::selftest(&mut rep, &env).await;
    }
    if want("admin") {
        crate::features::admin::selftest(&mut rep, &env).await;
    }
    if want("about") {
        crate::features::settings::selftest_about(&mut rep, &env).await;
    }
    // 第三轮：通用宿主（generic）与四种新库（postgres、mongodb、redis、elasticsearch）的样例页，写死数据、不联网
    crate::features::drivers::selftest(&mut rep, &env, want).await;

    if want("dark") {
        // 深色模式
        ctx().update_settings(json!({"theme": "dark"}));
        settle(main.window.upcast_ref(), 2000).await;
        if let Some(wb) = super::workbench() {
            if let Some(first) = wb.tabs().first() {
                wb.activate(&first.id);
            }
        }
        settle(main.window.upcast_ref(), 500).await;
        rep.shot("dark-console", &main.window, None).await;
        if let Some(wb) = super::workbench() {
            if let Some(t) = wb.tabs().iter().find(|t| t.page.kind() == "table") {
                wb.activate(&t.id);
            }
        }
        rep.shot("dark-table", &main.window, None).await;
        if let Some(s) = api::arr(&samples, "charts").first() {
            chart_shot(&mut rep, "dark-chart", api::s(s, "title"), s.get("chart").cloned().unwrap_or(Value::Null), 760, 420).await;
        }
        for (i, s) in api::arr(&samples, "mermaid").iter().enumerate().filter(|(i, _)| [0usize, 3].contains(i)) {
            chart_shot(&mut rep, &format!("dark-mermaid-{}", i + 1), api::s(s, "title"), json!({"kind": "mermaid", "code": api::s(s, "code")}), 860, 560).await;
        }
        if let Some((win, stack)) = crate::features::settings::window_for_selftest() {
            stack.set_visible_child_name("general");
            settle(win.upcast_ref(), 1000).await;
            rep.shot("dark-settings", &win, None).await;
            win.close();
        }

    }
    finish(&rep, started, None, &data);
}

/// 写报告、停核心、删临时数据目录、退出（全部成功 0，否则 1）。
fn finish(rep: &Report, started: Instant, fatal: Option<&str>, data: &Path) {
    let ok = rep.write(started, fatal);
    rpc().shutdown_blocking();
    if data.starts_with(std::env::temp_dir()) {
        let _ = std::fs::remove_dir_all(data);
    }
    eprintln!("selftest: {} ({} pages) → {}", if ok { "ok" } else { "FAILED" }, rep.pages.len(), rep.out.display());
    std::process::exit(if ok { 0 } else { 1 });
}

pub fn err_text(e: crate::core::rpc::RpcError) -> String {
    format!("{} ({})", e.text(), e.code)
}

/// §7 的文件方法：写读 .sql（带 BOM）、用界面打开 .sql、上传 CSV 做导入预览、导出后一次性链接下载、接口直接写文件。
async fn file_checks(rep: &mut Report, main: &Rc<MainWindow>, seed: &Value, conn: &crate::core::model::Conn, db: &str) {
    let dir = std::env::temp_dir().join(format!("lemi-selftest-files-{}", std::process::id()));
    let _ = std::fs::create_dir_all(&dir);
    let sql_path = dir.join("selftest.sql");
    let text = "-- Lemi 自测\nSELECT id, name, city FROM customers WHERE id < 10;\n";
    let r = call("file.write_text", json!({"path": sql_path, "text": text, "bom": true})).await;
    rep.check("file.write_text", r.map(|v| format!("{} bytes", api::i(&v, "size"))).map_err(err_text));
    let r = call("file.read_text", json!({"path": sql_path})).await;
    rep.check(
        "file.read_text",
        match r {
            Ok(v) if api::s(&v, "text") == text && api::b(&v, "bom") && v.get("valid_utf8").and_then(Value::as_bool) == Some(true) => Ok(format!("{} bytes, bom", api::i(&v, "size"))),
            Ok(v) => Err(format!("unexpected result: {v}")),
            Err(e) => Err(err_text(e)),
        },
    );
    crate::features::console::open_sql_file(sql_path.clone());
    settle(main.window.upcast_ref(), 1200).await;
    rep.shot("console-sql-file", &main.window, None).await;

    let csv = dir.join("import.csv");
    let _ = std::fs::write(&csv, "name,qty\n苹果,3\n香蕉,5\n");
    let r = call("file.upload", json!({"server": SERVER, "path": format!("/api/v1/connections/{}/import/preview", conn.id), "file": csv, "op": "selftest-upload"})).await;
    rep.check(
        "file.upload",
        r.map(|v| {
            let s = v.to_string();
            s.chars().take(120).collect()
        })
        .map_err(err_text),
    );

    let dest = dir.join("orders.csv");
    let r = match api::post(SERVER, &format!("/connections/{}/export", api::enc(&conn.id)), json!({"db": db, "format": "csv", "header": true, "table": "orders"})).await {
        Ok(v) => call("file.download", json!({"server": SERVER, "url": api::s(&v, "url"), "dest": dest, "op": "selftest-download"})).await.map_err(err_text),
        Err(e) => Err(format!("export: {}", err_text(e))),
    };
    rep.check(
        "file.download",
        r.and_then(|v| {
            let size = std::fs::metadata(&dest).map(|m| m.len()).unwrap_or(0);
            if size > 0 && api::i(&v, "size") as u64 == size {
                Ok(format!("{size} bytes {}", api::s(&v, "filename")))
            } else {
                Err(format!("size mismatch: {v} vs {size}"))
            }
        }),
    );

    let rid = api::s(seed, "report_id");
    let dest = dir.join("report.md");
    let r = call("file.api_to_file", json!({"server": SERVER, "method": "GET", "path": format!("/api/v1/reports/{rid}/export.md"), "dest": dest})).await;
    rep.check(
        "file.api_to_file",
        r.map_err(err_text).and_then(|v| {
            let size = std::fs::metadata(&dest).map(|m| m.len()).unwrap_or(0);
            if size > 0 {
                Ok(format!("{size} bytes {}", api::s(&v, "filename")))
            } else {
                Err(format!("empty file: {v}"))
            }
        }),
    );
    let _ = std::fs::remove_dir_all(&dir);
}

/// §5.3：用 file_mode = local_path 就地新建一个 SQLite 库（文件不存在时内核建空库），能列出对象即算通过。
async fn local_sqlite_check(rep: &mut Report, main: &Rc<MainWindow>, ws: &str) {
    let dir = std::env::temp_dir().join(format!("lemi-selftest-sqlite-{}", std::process::id()));
    let _ = std::fs::create_dir_all(&dir);
    let path = dir.join("local.sqlite");
    let _ = call("file.write_text", json!({"path": path, "text": ""})).await;
    let body = json!({"name": "local.sqlite", "driver": "sqlite", "params": {"file_mode": "local_path", "path": path}});
    let url = format!("/workspaces/{}/connections", api::enc(ws));
    let r = match api::post(SERVER, &url, body.clone()).await {
        Ok(v) => {
            let view = v.get("connection").unwrap_or(&v).clone();
            let id = api::s(&view, "id").to_string();
            ctx().invalidate_conns(SERVER);
            let again = api::post(SERVER, &url, body).await.map(|v| v.get("connection").unwrap_or(&v).clone());
            match api::get(SERVER, &format!("/connections/{}/nav", api::enc(&id))).await {
                Ok(n) => match again {
                    Ok(a) if api::s(&a, "id") == id && api::b(&a, "reused") && api::b(&view, "local_only") => {
                        main.sidebar.explorer.reload_workspace(SERVER, ws);
                        main.sidebar.explorer.reveal_connection(SERVER, ws, &id);
                        Ok(format!("{} nodes, reused", api::arr(&n, "nodes").len()))
                    }
                    Ok(a) => Err(format!("second open should reuse the connection: {a}")),
                    Err(e) => Err(format!("reopen: {}", err_text(e))),
                },
                Err(e) => Err(format!("nav: {}", err_text(e))),
            }
        }
        Err(e) => Err(err_text(e)),
    };
    rep.check("sqlite.local_path", r);
    let _ = std::fs::remove_dir_all(&dir);
}

/// 杀掉核心进程，等界面显示「核心已退出」，再点提示条上的「重新启动」。
/// RPC 取消（§4.2）：在会话里跑一条要好几秒的递归查询，400 毫秒后取消，应在 3 秒内回 canceled。
async fn cancel_check(rep: &mut Report, conn: &crate::core::model::Conn, db: &str) {
    let r = async {
        let sess = api::post(SERVER, &format!("/connections/{}/sessions", api::enc(&conn.id)), json!({"db": db})).await.map_err(err_text)?;
        let sid = api::s(&sess, "id").to_string();
        let sql = "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < 500000000) SELECT count(*) FROM c";
        let (id, fut) = api::api_cancellable(SERVER, "POST", &format!("/sessions/{}/execute", api::enc(&sid)), Some(json!({"text": sql})));
        let started = Instant::now();
        glib::timeout_future(Duration::from_millis(400)).await;
        rpc().cancel(id);
        let res = glib::future_with_timeout(Duration::from_secs(10), fut).await;
        let ms = started.elapsed().as_millis();
        let _ = api::del(SERVER, &format!("/sessions/{}", api::enc(&sid))).await;
        match res {
            Ok(Err(e)) if e.code == "canceled" && ms < 3400 => Ok(format!("canceled after {ms} ms")),
            Ok(Err(e)) => Err(format!("{} ({}) after {ms} ms", e.text(), e.code)),
            Ok(Ok(_)) => Err(format!("finished instead of canceled ({ms} ms)")),
            Err(_) => Err("no response 10 s after cancel".to_string()),
        }
    }
    .await;
    rep.check("rpc.cancel", r);
}

async fn core_crash_check(rep: &mut Report, main: &Rc<MainWindow>) {
    let Some(pid) = rpc().child_pid() else {
        rep.check("core.restart", Err("no core process".into()));
        return;
    };
    unsafe {
        libc::kill(pid as libc::pid_t, libc::SIGKILL);
    }
    let m2 = main.clone();
    if !wait_until(10, move || m2.banner_shown()).await {
        rep.check("core.restart", Err("no banner after the core was killed".into()));
        return;
    }
    settle(main.window.upcast_ref(), 400).await;
    rep.shot("core-exited", &main.window, None).await;
    let label = tr("client.core.restart");
    let Some(btn) = find_all::<gtk::Button>(main.window.upcast_ref()).into_iter().find(|b| b.label().as_deref() == Some(label.as_str())) else {
        rep.check("core.restart", Err("restart button not found".into()));
        return;
    };
    btn.emit_clicked();
    let m2 = main.clone();
    let ok = wait_until(30, move || !m2.banner_shown() && ctx().server(SERVER).map(|s| s.state == "connected").unwrap_or(false)).await;
    let api_ok = api::get(SERVER, "/me").await.is_ok();
    rep.check(
        "core.restart",
        if ok && api_ok { Ok(format!("pid {} -> {}", pid, rpc().child_pid().unwrap_or(0))) } else { Err(format!("banner {} api {}", main.banner_shown(), api_ok)) },
    );
    settle(main.window.upcast_ref(), 1500).await;
    main.sidebar.explorer.expand_for_selftest().await;
    rep.shot("core-restarted", &main.window, None).await;
}

/// 找某种控件（深度优先，按出现顺序）。
pub fn find_all<T: IsA<gtk::Widget>>(root: &gtk::Widget) -> Vec<T> {
    let mut out = Vec::new();
    let mut stack = vec![root.clone()];
    while let Some(w) = stack.pop() {
        if let Ok(t) = w.clone().downcast::<T>() {
            out.push(t);
        }
        let mut kids = Vec::new();
        let mut c = w.first_child();
        while let Some(ch) = c {
            c = ch.next_sibling();
            kids.push(ch);
        }
        stack.extend(kids.into_iter().rev());
    }
    out
}

pub fn window_titled(title: &str) -> Option<gtk::Window> {
    gtk::Window::list_toplevels().into_iter().filter_map(|w| w.downcast::<gtk::Window>().ok()).find(|w| w.title().as_deref() == Some(title) && w.is_visible())
}

/// 登录框当前的步骤（栈的可见页）。
fn login_page(win: &gtk::Window) -> String {
    find_all::<gtk::Stack>(win.upcast_ref()).first().and_then(|s| s.visible_child_name()).map(|s| s.to_string()).unwrap_or_default()
}

pub fn click_default(win: &gtk::Window) {
    if let Some(b) = find_all::<gtk::Button>(win.upcast_ref()).into_iter().rev().find(|b| b.has_css_class("suggested-action")) {
        b.emit_clicked();
    }
}

async fn remote_phase(rep: &mut Report, main: &Rc<MainWindow>) {
    let user = "selftest-admin";
    let pass = format!("Lemi-Selftest-{}x!", std::process::id());
    if let Err(e) = call("service.create_admin", json!({"username": user, "password": pass})).await {
        rep.check("service.create_admin", Err(err_text(e)));
        return;
    }
    rep.check("service.create_admin", Ok(user.into()));
    let svc = match call("service.set", json!({"enabled": true, "listen": "127.0.0.1:0"})).await {
        Ok(v) => v,
        Err(e) => {
            rep.check("service.set", Err(err_text(e)));
            return;
        }
    };
    let addr = api::s(&svc, "address").to_string();
    rep.check("service.set", if api::b(&svc, "running") && !addr.is_empty() { Ok(addr.clone()) } else { Err(svc.to_string()) });
    let url = format!("http://{addr}");
    let id = match call("servers.add", json!({"name": "Selftest", "url": url})).await {
        Ok(v) => api::s(v.get("server").unwrap_or(&v), "id").to_string(),
        Err(e) => {
            rep.check("servers.add", Err(err_text(e)));
            return;
        }
    };
    rep.check("servers.add", Ok(id.clone()));
    let _ = ctx().reload_servers().await;
    crate::features::servers::prompt_login(&id);
    let name = ctx().server(&id).map(|s| s.display_name()).unwrap_or_default();
    let title = crate::trf!("server.login_title", name = name);
    let t2 = title.clone();
    if !wait_until(10, move || window_titled(&t2).is_some()).await {
        rep.check("login-dialog", Err("login dialog did not open".into()));
        return;
    }
    let Some(win) = window_titled(&title) else { return };
    // 口令页：填用户名与口令
    if let Some(e) = find_all::<gtk::Entry>(win.upcast_ref()).first() {
        e.set_text(user);
    }
    if let Some(p) = find_all::<gtk::PasswordEntry>(win.upcast_ref()).first() {
        p.set_text(&pass);
    }
    rep.shot("login-password", &win, None).await;
    click_default(&win);
    let w2 = win.clone();
    if !wait_until(10, move || login_page(&w2) == "totp_setup" && !find_all::<gtk::DrawingArea>(w2.upcast_ref()).is_empty()).await {
        let page = login_page(&win);
        rep.shot("login-totp-setup", &win, Some(format!("expected totp_setup, got {page}"))).await;
        win.close();
        return;
    }
    settle(win.upcast_ref(), 300).await;
    rep.shot("login-totp-setup", &win, None).await;
    // 读出界面上的密钥，算验证码填进去
    let Some(stack) = find_all::<gtk::Stack>(win.upcast_ref()).into_iter().next() else { return };
    let Some(page) = stack.child_by_name("totp_setup") else { return };
    // 「手动输入密钥」折叠着时子控件不在控件树里：展开再读
    for e in find_all::<gtk::Expander>(&page) {
        e.set_expanded(true);
    }
    let secret = find_all::<gtk::Label>(&page).into_iter().find(|l| l.has_css_class("lemi-mono")).map(|l| l.text().to_string()).unwrap_or_default();
    let code = totp_now(&secret);
    if let Some(e) = find_all::<gtk::Entry>(&page).last() {
        e.set_text(&code);
    }
    click_default(&win);
    let w2 = win.clone();
    if !wait_until(10, move || login_page(&w2) == "recovery").await {
        rep.shot("login-recovery", &win, Some(format!("expected recovery codes, got {}", login_page(&win)))).await;
        win.close();
        return;
    }
    rep.shot("login-recovery", &win, None).await;
    click_default(&win);
    let id2 = id.clone();
    let connected = wait_until(15, move || ctx().server(&id2).map(|s| s.state == "connected").unwrap_or(false)).await;
    rep.check("servers.login", if connected { Ok("connected".into()) } else { Err(format!("state {:?}", ctx().server(&id).map(|s| (s.state, s.stage, s.error)))) });
    if !connected {
        return;
    }
    // 远程接口：建一个工作空间，对象树里应出现
    let r = api::post(&id, "/workspaces", json!({"name": "Selftest"})).await;
    rep.check("api(remote)", r.map(|v| api::s(v.get("workspace").unwrap_or(&v), "id").to_string()).map_err(err_text));
    let _ = ctx().reload_servers().await;
    main.sidebar.explorer.reload();
    settle(main.window.upcast_ref(), 1500).await;
    main.sidebar.explorer.expand_for_selftest().await;
    rep.shot("remote-explorer", &main.window, None).await;
    // 退出登录（走界面的退出登录）：状态回到需要登录，不自动弹登录框
    crate::features::servers::logout(&id);
    let id2 = id.clone();
    let out = wait_until(10, move || ctx().server(&id2).map(|s| s.state == "auth_required").unwrap_or(false)).await;
    settle(main.window.upcast_ref(), 500).await;
    // 主动退出登录后不应该自动弹登录框
    let popped = window_titled(&title);
    if let Some(w) = &popped {
        w.close();
    }
    rep.check(
        "servers.logout",
        if !out {
            Err(format!("state {:?}", ctx().server(&id).map(|s| s.state)))
        } else if popped.is_some() {
            Err("login dialog popped up after an explicit logout".into())
        } else {
            Ok("auth_required".into())
        },
    );
    settle(main.window.upcast_ref(), 800).await;
    rep.shot("remote-logged-out", &main.window, None).await;
    // 移除服务器（之后核心重启时对外服务换了端口，留着它只会一直连不上）
    let r = call("servers.remove", json!({"id": id})).await;
    let _ = ctx().reload_servers().await;
    rep.check("servers.remove", r.map_err(err_text).and_then(|_| if ctx().server(&id).is_none() { Ok("removed".into()) } else { Err("still listed".into()) }));
}

// ---------- 两步验证码（RFC 6238，自测里给自己算验证码用） ----------

fn base32_decode(s: &str) -> Vec<u8> {
    let mut out = Vec::new();
    let (mut buf, mut bits) = (0u32, 0u32);
    for c in s.chars().filter(|c| !c.is_whitespace() && *c != '=') {
        let v = match c.to_ascii_uppercase() {
            c @ 'A'..='Z' => c as u32 - 'A' as u32,
            c @ '2'..='7' => c as u32 - '2' as u32 + 26,
            _ => continue,
        };
        buf = (buf << 5) | v;
        bits += 5;
        if bits >= 8 {
            bits -= 8;
            out.push((buf >> bits) as u8);
            buf &= (1 << bits) - 1;
        }
    }
    out
}

fn sha1(data: &[u8]) -> [u8; 20] {
    let mut h: [u32; 5] = [0x67452301, 0xEFCDAB89, 0x98BADCFE, 0x10325476, 0xC3D2E1F0];
    let mut msg = data.to_vec();
    let bit_len = (data.len() as u64) * 8;
    msg.push(0x80);
    while msg.len() % 64 != 56 {
        msg.push(0);
    }
    msg.extend_from_slice(&bit_len.to_be_bytes());
    for chunk in msg.chunks(64) {
        let mut w = [0u32; 80];
        for i in 0..16 {
            w[i] = u32::from_be_bytes([chunk[i * 4], chunk[i * 4 + 1], chunk[i * 4 + 2], chunk[i * 4 + 3]]);
        }
        for i in 16..80 {
            w[i] = (w[i - 3] ^ w[i - 8] ^ w[i - 14] ^ w[i - 16]).rotate_left(1);
        }
        let (mut a, mut b, mut c, mut d, mut e) = (h[0], h[1], h[2], h[3], h[4]);
        for (i, wi) in w.iter().enumerate() {
            let (f, k) = match i {
                0..=19 => ((b & c) | (!b & d), 0x5A827999),
                20..=39 => (b ^ c ^ d, 0x6ED9EBA1),
                40..=59 => ((b & c) | (b & d) | (c & d), 0x8F1BBCDC),
                _ => (b ^ c ^ d, 0xCA62C1D6),
            };
            let t = a.rotate_left(5).wrapping_add(f).wrapping_add(e).wrapping_add(k).wrapping_add(*wi);
            e = d;
            d = c;
            c = b.rotate_left(30);
            b = a;
            a = t;
        }
        h[0] = h[0].wrapping_add(a);
        h[1] = h[1].wrapping_add(b);
        h[2] = h[2].wrapping_add(c);
        h[3] = h[3].wrapping_add(d);
        h[4] = h[4].wrapping_add(e);
    }
    let mut out = [0u8; 20];
    for (i, v) in h.iter().enumerate() {
        out[i * 4..i * 4 + 4].copy_from_slice(&v.to_be_bytes());
    }
    out
}

fn hmac_sha1(key: &[u8], msg: &[u8]) -> [u8; 20] {
    let mut k = [0u8; 64];
    if key.len() > 64 {
        k[..20].copy_from_slice(&sha1(key));
    } else {
        k[..key.len()].copy_from_slice(key);
    }
    let mut inner: Vec<u8> = k.iter().map(|b| b ^ 0x36).collect();
    inner.extend_from_slice(msg);
    let mut outer: Vec<u8> = k.iter().map(|b| b ^ 0x5c).collect();
    outer.extend_from_slice(&sha1(&inner));
    sha1(&outer)
}

fn hotp(key: &[u8], counter: u64) -> String {
    let h = hmac_sha1(key, &counter.to_be_bytes());
    let off = (h[19] & 0x0f) as usize;
    let bin = (u32::from_be_bytes([h[off], h[off + 1], h[off + 2], h[off + 3]]) & 0x7fff_ffff) % 1_000_000;
    format!("{bin:06}")
}

fn totp_now(secret: &str) -> String {
    let t = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_secs()).unwrap_or(0) / 30;
    hotp(&base32_decode(secret), t)
}


/// 在单独的窗口里画一张图（图表或 Mermaid），等渲染完成后取图；返回渲染错误。
pub async fn chart_shot(rep: &mut Report, name: &str, title: &str, chart: Value, w: i32, h: i32) -> Option<String> {
    let cb = ChartBox::new(chart, h - 60);
    let win = test_window(title, w, h, &cb.root);
    let c2 = cb.clone();
    wait_until(10, move || c2.scene().is_some() || c2.error.borrow().is_some()).await;
    if let Some(s) = cb.scene() {
        let inner = (w - 32) as f64;
        let k = if s.w > 0.0 { (inner / s.w).min(1.0) } else { 1.0 };
        let want = (s.h * k + 48.0).ceil() as i32;
        if want > h {
            win.set_default_size(w, want.min(1800));
        }
    }
    settle(win.upcast_ref(), 400).await;
    let err = cb.error.borrow().clone();
    rep.shot(name, &win, err.clone()).await;
    set_title(rep, title);
    let raw = cb.raw.borrow().clone();
    save_scene_svg(rep, name, raw).await;
    win.destroy();
    err
}

/// 画一张图表后让鼠标停在按坐标轴提示的中间一段（axis_tips，§8.4），截下指示器与提示框。
pub async fn chart_hover_shot(rep: &mut Report, name: &str, title: &str, chart: Value, w: i32, h: i32) {
    let cb = ChartBox::new(chart, h - 60);
    let win = test_window(title, w, h, &cb.root);
    let c2 = cb.clone();
    wait_until(10, move || c2.scene().is_some() || c2.error.borrow().is_some()).await;
    settle(win.upcast_ref(), 300).await;
    let n = cb.scene().map(|s| s.axis_tips.len()).unwrap_or(0);
    let err = if n == 0 {
        Some("no axis_tips in scene".to_string())
    } else {
        cb.view.hover_axis_segment(n / 2);
        None
    };
    settle(win.upcast_ref(), 200).await;
    rep.shot(name, &win, err.or_else(|| cb.error.borrow().clone())).await;
    set_title(rep, title);
    win.destroy();
}

/// 同一份绘制指令经 render.scene_svg 转成 SVG 放在截图旁边（<名称>.scene.svg），用来与界面画出来的 PNG 对照。
async fn save_scene_svg(rep: &Report, name: &str, scene: Value) {
    if scene.is_null() {
        return;
    }
    if let Ok(v) = call("render.scene_svg", json!({"scene": scene})).await {
        let _ = std::fs::write(rep.out.join(format!("{name}.scene.svg")), api::s(&v, "svg"));
    }
}

/// 给最后一页记上样例标题（报告里对照用）。
pub fn set_title(rep: &mut Report, title: &str) {
    if let Some(p) = rep.pages.last_mut() {
        p["title"] = json!(title);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn hex(b: &[u8]) -> String {
        b.iter().map(|x| format!("{x:02x}")).collect()
    }

    #[test]
    fn sha1_vectors() {
        assert_eq!(hex(&sha1(b"")), "da39a3ee5e6b4b0d3255bfef95601890afd80709");
        assert_eq!(hex(&sha1(b"abc")), "a9993e364706816aba3e25717850c26c9cd0d89d");
        assert_eq!(hex(&sha1(b"abcdbcdecdefdefgefghfghighijhijkijkljklmklmnlmnomnopnopq")), "84983e441c3bd26ebaae4aa1f95129e5e54670f1");
    }

    #[test]
    fn hmac_vector() {
        // RFC 2202 test case 1
        assert_eq!(hex(&hmac_sha1(&[0x0b; 20], b"Hi There")), "b617318655057264e28bc0b6fb378c8ef146be00");
    }

    #[test]
    fn totp_vector() {
        // RFC 6238：密钥 "12345678901234567890"，T = 59 秒 → 94287082（取后 6 位）
        let key = base32_decode("GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ");
        assert_eq!(key, b"12345678901234567890");
        assert_eq!(hotp(&key, 59 / 30), "287082");
        assert_eq!(hotp(&key, 1111111109 / 30), "081804");
    }
}
