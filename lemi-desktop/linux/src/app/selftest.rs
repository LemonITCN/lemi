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
use crate::widgets::markdown::MarkdownView;
use crate::widgets::util;

const SERVER: &str = "local";

struct Report {
    out: PathBuf,
    pages: Vec<Value>,
    seed: Value,
    errors: Vec<String>,
}

impl Report {
    fn new(out: PathBuf) -> Self {
        Report { out, pages: Vec::new(), seed: Value::Null, errors: Vec::new() }
    }

    /// 渲染一张图并登记结果；`err` 为页面自身检测到的错误（渲染引擎未接上、接口失败等）。
    async fn shot(&mut self, name: &str, w: &impl IsA<gtk::Widget>, err: Option<String>) {
        let t = Instant::now();
        let w = w.as_ref().clone();
        settle(&w, 0).await;
        let file = format!("{name}.png");
        let mut errors: Vec<String> = err.into_iter().collect();
        errors.extend(collect_error_boxes(&w));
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

    fn skip(&mut self, name: &str, why: &str) {
        self.pages.push(json!({"name": name, "file": Value::Null, "ok": false, "skipped": true, "error": why}));
    }

    /// 不截图的检查项（文件操作、远程接口等）。
    fn check(&mut self, name: &str, r: Result<String, String>) {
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

/// 启动失败（核心起不来、握手失败）：只写报告。
pub fn fail(out: &Path, e: &str) {
    let rep = Report::new(out.to_path_buf());
    rep.write(Instant::now(), Some(e));
    eprintln!("selftest: 启动失败：{e}");
    std::process::exit(2);
}

/// 等界面排版并画完：先等 `ms` 毫秒，再等窗口画两帧（没映射的控件最多等 1 秒）。
async fn settle(w: &gtk::Widget, ms: u64) {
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
async fn wait_until(secs: u64, f: impl Fn() -> bool) -> bool {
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

fn test_window(title: &str, width: i32, height: i32, child: &impl IsA<gtk::Widget>) -> gtk::Window {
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

    // 控制台：两条语句、多结果标签
    let sql = "SELECT status, COUNT(*) AS orders, SUM(total) AS revenue\nFROM orders\nGROUP BY status\nORDER BY orders DESC;\n\nSELECT * FROM customers LIMIT 200;\n";
    match crate::features::console::open_ex(SERVER, &conn, &db, sql, false, "", false) {
        Some(p) => {
            let r = p.run(true, None).await;
            let err = if r.is_none() { Some("console run failed".to_string()) } else { None };
            rep.shot("console", &main.window, err).await;
        }
        None => rep.shot("console", &main.window, Some("console did not open".into())).await,
    }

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

    // 图表 19 种
    for (i, (name, chart)) in chart_samples().into_iter().enumerate() {
        let cb = ChartBox::new(json!({"kind": "echarts", "title": name, "option": chart}), 380);
        let win = test_window(name, 760, 460, &cb.root);
        let c2 = cb.clone();
        wait_until(8, move || c2.scene().is_some() || c2.error.borrow().is_some()).await;
        settle(win.upcast_ref(), 200).await;
        let err = cb.error.borrow().clone();
        rep.shot(&format!("chart-{:02}-{name}", i + 1), &win, err).await;
        win.destroy();
    }

    // Mermaid 7 种
    for (i, (name, code)) in mermaid_samples().into_iter().enumerate() {
        let cb = ChartBox::new(json!({"kind": "mermaid", "code": code}), 420);
        let win = test_window(name, 860, 560, &cb.root);
        let c2 = cb.clone();
        wait_until(8, move || c2.scene().is_some() || c2.error.borrow().is_some()).await;
        settle(win.upcast_ref(), 200).await;
        let err = cb.error.borrow().clone();
        rep.shot(&format!("mermaid-{}-{name}", i + 1), &win, err).await;
        win.destroy();
    }

    // Markdown（含引用块）
    {
        let md = MarkdownView::new(SERVER);
        md.set_text(&markdown_sample(&seed), false);
        let win = test_window("markdown", 860, 900, &md.root);
        let m2 = md.clone();
        wait_until(8, move || m2.parsed.get()).await;
        settle(win.upcast_ref(), 2500).await;
        let err = md.error.borrow().clone();
        rep.shot("markdown", &win, err).await;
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
    if let Some((name, chart)) = chart_samples().into_iter().next() {
        let cb = ChartBox::new(json!({"kind": "echarts", "title": name, "option": chart}), 380);
        let win = test_window(name, 760, 460, &cb.root);
        let c2 = cb.clone();
        wait_until(8, move || c2.scene().is_some() || c2.error.borrow().is_some()).await;
        settle(win.upcast_ref(), 200).await;
        let err = cb.error.borrow().clone();
        rep.shot("dark-chart", &win, err).await;
        win.destroy();
    }
    if let Some((win, stack)) = crate::features::settings::window_for_selftest() {
        stack.set_visible_child_name("general");
        settle(win.upcast_ref(), 1000).await;
        rep.shot("dark-settings", &win, None).await;
        win.close();
    }

    // 第二轮的页面（监控、备份、健康、报告）：本轮没有原生页面
    for p in ["monitor", "backup", "health", "report"] {
        rep.skip(p, "round 2");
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

fn err_text(e: crate::core::rpc::RpcError) -> String {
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
fn find_all<T: IsA<gtk::Widget>>(root: &gtk::Widget) -> Vec<T> {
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

fn window_titled(title: &str) -> Option<gtk::Window> {
    gtk::Window::list_toplevels().into_iter().filter_map(|w| w.downcast::<gtk::Window>().ok()).find(|w| w.title().as_deref() == Some(title) && w.is_visible())
}

/// 登录框当前的步骤（栈的可见页）。
fn login_page(win: &gtk::Window) -> String {
    find_all::<gtk::Stack>(win.upcast_ref()).first().and_then(|s| s.visible_child_name()).map(|s| s.to_string()).unwrap_or_default()
}

fn click_default(win: &gtk::Window) {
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


fn months() -> Value {
    json!(["1月", "2月", "3月", "4月", "5月", "6月", "7月", "8月", "9月", "10月", "11月", "12月"])
}

/// spec §16.6 的 19 种图表（ECharts option 常用写法）。
fn chart_samples() -> Vec<(&'static str, Value)> {
    let m = months();
    let s1 = json!([120, 132, 101, 134, 90, 230, 210, 182, 191, 234, 290, 330]);
    let s2 = json!([220, 182, 191, 234, 290, 330, 310, 123, 442, 321, 90, 149]);
    let mut heat = Vec::new();
    for d in 0..7 {
        for h in 0..24 {
            heat.push(json!([h, d, ((d * 7 + h * 13) % 50) + if (9..18).contains(&h) { 40 } else { 0 }]));
        }
    }
    let mut sc3 = Vec::new();
    let mut bar3 = Vec::new();
    let mut surf = Vec::new();
    for i in 0..12 {
        for j in 0..8 {
            let (x, y) = (i as f64, j as f64);
            sc3.push(json!([x, y, ((x * 0.7).sin() + (y * 0.9).cos()) * 10.0 + 20.0]));
            bar3.push(json!([i, j, ((i * 31 + j * 17) % 40) + 5]));
        }
    }
    for i in -10..=10 {
        for j in -10..=10 {
            let (x, y) = (i as f64 / 3.0, j as f64 / 3.0);
            surf.push(json!([x, y, (x * x + y * y).sqrt().sin()]));
        }
    }
    vec![
        ("bar", json!({"title": {"text": "月度订单"}, "tooltip": {"trigger": "axis"}, "legend": {}, "xAxis": {"type": "category", "data": m}, "yAxis": {"type": "value"}, "series": [{"name": "线上", "type": "bar", "data": s1}, {"name": "门店", "type": "bar", "data": s2}]})),
        ("hbar-stacked", json!({"title": {"text": "渠道构成"}, "legend": {}, "xAxis": {"type": "value"}, "yAxis": {"type": "category", "data": ["华东", "华南", "华北", "西南", "西北"]}, "series": [{"name": "直销", "type": "bar", "stack": "a", "data": [320, 302, 301, 334, 390]}, {"name": "分销", "type": "bar", "stack": "a", "data": [120, 132, 101, 134, 90]}, {"name": "电商", "type": "bar", "stack": "a", "data": [220, 182, 191, 234, 290]}]})),
        ("line", json!({"title": {"text": "日活"}, "tooltip": {"trigger": "axis"}, "xAxis": {"type": "category", "data": m}, "yAxis": {"type": "value"}, "series": [{"name": "日活", "type": "line", "data": s1, "markLine": {"data": [{"type": "average"}]}, "markPoint": {"data": [{"type": "max"}, {"type": "min"}]}}]})),
        ("area-stacked", json!({"title": {"text": "流量来源"}, "legend": {}, "xAxis": {"type": "category", "boundaryGap": false, "data": m}, "yAxis": {"type": "value"}, "series": [{"name": "搜索", "type": "line", "stack": "t", "smooth": true, "areaStyle": {}, "data": s1}, {"name": "直接", "type": "line", "stack": "t", "smooth": true, "areaStyle": {}, "data": s2}]})),
        ("doughnut", json!({"title": {"text": "订单状态"}, "tooltip": {"trigger": "item"}, "legend": {"orient": "vertical", "left": "left"}, "series": [{"type": "pie", "radius": ["40%", "70%"], "data": [{"name": "已完成", "value": 1048}, {"name": "已发货", "value": 735}, {"name": "待付款", "value": 580}, {"name": "已取消", "value": 484}, {"name": "退款", "value": 300}]}]})),
        ("scatter", json!({"title": {"text": "价格与销量"}, "xAxis": {"type": "value", "name": "价格"}, "yAxis": {"type": "value", "name": "销量"}, "series": [{"type": "scatter", "data": [[10.0, 8.04], [8.07, 6.95], [13.0, 7.58], [9.05, 8.81], [11.0, 8.33], [14.0, 7.66], [13.4, 6.81], [10.0, 6.33], [14.0, 8.96], [12.5, 6.82], [9.15, 7.2], [11.5, 7.2], [3.03, 4.23], [12.2, 7.83], [2.02, 4.47], [1.05, 3.33], [4.05, 4.96], [6.03, 7.24], [12.0, 6.26], [12.0, 8.84], [7.08, 5.82], [5.02, 5.68]]}]})),
        ("bubble", json!({"title": {"text": "城市规模"}, "xAxis": {"type": "value"}, "yAxis": {"type": "value"}, "series": [{"type": "scatter", "symbolSize": 20, "data": [[28604, 77, 17096869], [31163, 77.4, 27662440], [1516, 68, 1154605773], [13670, 74.7, 10582082], [28599, 75, 4986705], [29476, 77.1, 56943299], [31476, 75.4, 78958237], [28666, 78.1, 254830], [1777, 57.7, 870601776], [29550, 79.1, 122249285]]}]})),
        ("heatmap", json!({"title": {"text": "每周时段"}, "xAxis": {"type": "category", "data": (0..24).map(|h| format!("{h}时")).collect::<Vec<_>>()}, "yAxis": {"type": "category", "data": ["周一", "周二", "周三", "周四", "周五", "周六", "周日"]}, "visualMap": {"min": 0, "max": 90, "calculable": true, "orient": "horizontal", "left": "center", "bottom": 0}, "series": [{"type": "heatmap", "data": heat}]})),
        ("funnel", json!({"title": {"text": "转化漏斗"}, "series": [{"type": "funnel", "data": [{"value": 100, "name": "访问"}, {"value": 80, "name": "咨询"}, {"value": 60, "name": "下单"}, {"value": 40, "name": "付款"}, {"value": 20, "name": "复购"}]}]})),
        ("radar", json!({"title": {"text": "能力评估"}, "legend": {}, "radar": {"indicator": [{"name": "销售", "max": 6500}, {"name": "管理", "max": 16000}, {"name": "技术", "max": 30000}, {"name": "客服", "max": 38000}, {"name": "研发", "max": 52000}, {"name": "市场", "max": 25000}]}, "series": [{"type": "radar", "data": [{"value": [4200, 3000, 20000, 35000, 50000, 18000], "name": "预算"}, {"value": [5000, 14000, 28000, 26000, 42000, 21000], "name": "实际"}]}]})),
        ("sankey", json!({"title": {"text": "资金流向"}, "series": [{"type": "sankey", "data": [{"name": "收入"}, {"name": "工资"}, {"name": "房租"}, {"name": "营销"}, {"name": "线上"}, {"name": "线下"}], "links": [{"source": "收入", "target": "工资", "value": 5}, {"source": "收入", "target": "房租", "value": 3}, {"source": "收入", "target": "营销", "value": 4}, {"source": "营销", "target": "线上", "value": 3}, {"source": "营销", "target": "线下", "value": 1}]}]})),
        ("treemap", json!({"title": {"text": "磁盘占用"}, "series": [{"type": "treemap", "data": [{"name": "orders", "value": 40, "children": [{"name": "data", "value": 30}, {"name": "index", "value": 10}]}, {"name": "customers", "value": 20}, {"name": "products", "value": 12}, {"name": "stock_log", "value": 8}, {"name": "events_raw", "value": 6}]}]})),
        ("sunburst", json!({"title": {"text": "品类"}, "series": [{"type": "sunburst", "radius": [0, "90%"], "data": [{"name": "数码", "children": [{"name": "手机", "value": 15}, {"name": "电脑", "value": 10}]}, {"name": "家居", "children": [{"name": "厨具", "value": 8}, {"name": "家纺", "value": 6}]}, {"name": "食品", "value": 12}]}]})),
        ("boxplot", json!({"title": {"text": "响应时间"}, "xAxis": {"type": "category", "data": ["A", "B", "C", "D"]}, "yAxis": {"type": "value"}, "series": [{"type": "boxplot", "data": [[850, 940, 980, 1070, 1200], [760, 800, 845, 885, 960], [780, 840, 855, 880, 940], [720, 767, 815, 865, 920]]}]})),
        ("candlestick", json!({"title": {"text": "K 线"}, "xAxis": {"type": "category", "data": ["12-01", "12-02", "12-03", "12-04", "12-05", "12-06", "12-07", "12-08"]}, "yAxis": {"type": "value", "scale": true}, "series": [{"type": "candlestick", "data": [[20, 34, 10, 38], [40, 35, 30, 50], [31, 38, 33, 44], [38, 15, 5, 42], [15, 22, 12, 26], [22, 30, 20, 35], [30, 26, 24, 33], [26, 36, 25, 40]]}]})),
        ("gauge", json!({"title": {"text": "CPU"}, "series": [{"type": "gauge", "detail": {"formatter": "{value}%"}, "data": [{"value": 63, "name": "使用率"}]}]})),
        ("bar3d", json!({"title": {"text": "3D 柱"}, "xAxis3D": {"type": "category"}, "yAxis3D": {"type": "category"}, "zAxis3D": {"type": "value"}, "grid3D": {}, "visualMap": {"max": 45, "inRange": {"color": ["#313695", "#4575b4", "#abd9e9", "#fee090", "#f46d43", "#a50026"]}}, "series": [{"type": "bar3D", "data": bar3, "shading": "lambert"}]})),
        ("scatter3d", json!({"title": {"text": "3D 散点"}, "xAxis3D": {"type": "value"}, "yAxis3D": {"type": "value"}, "zAxis3D": {"type": "value"}, "grid3D": {}, "series": [{"type": "scatter3D", "data": sc3, "symbolSize": 6}]})),
        ("surface", json!({"title": {"text": "3D 曲面"}, "xAxis3D": {"type": "value"}, "yAxis3D": {"type": "value"}, "zAxis3D": {"type": "value"}, "grid3D": {}, "visualMap": {"show": false, "min": -1, "max": 1, "inRange": {"color": ["#313695", "#74add1", "#ffffbf", "#f46d43", "#a50026"]}}, "series": [{"type": "surface", "data": surf}]})),
    ]
}

/// §8.6 的 7 种 Mermaid 图。
fn mermaid_samples() -> Vec<(&'static str, &'static str)> {
    vec![
        ("flowchart", "flowchart LR\n  A[下单] --> B{库存充足?}\n  B -- 是 --> C(扣减库存)\n  B -- 否 --> D([通知补货])\n  C --> E[[生成发货单]]\n  D -.-> B\n  subgraph 支付\n    P1>发起支付] --> P2{{回调}}\n  end\n  E --> P1\n  P2 ==> F((完成))"),
        ("sequence", "sequenceDiagram\n  participant U as 用户\n  participant A as 应用\n  participant D as 数据库\n  U->>A: 提交订单\n  activate A\n  A->>D: BEGIN\n  loop 每个商品\n    A->>D: UPDATE stock\n  end\n  alt 库存不足\n    D-->>A: 失败\n    A-->>U: 提示缺货\n  else 成功\n    A->>D: COMMIT\n    A-->>U: 下单成功\n  end\n  deactivate A\n  Note over U,A: 全程 300 ms 内"),
        ("er", "erDiagram\n  CUSTOMERS ||--o{ ORDERS : places\n  ORDERS ||--|{ ORDER_ITEMS : contains\n  PRODUCTS ||--o{ ORDER_ITEMS : \"sold as\"\n  CUSTOMERS {\n    int id PK\n    string name\n    string email UK\n  }\n  ORDERS {\n    int id PK\n    int customer_id FK\n    decimal total\n  }"),
        ("class", "classDiagram\n  class Driver {\n    <<interface>>\n    +Open(dsn) Conn\n    +Info() Info\n  }\n  class MySQL\n  class SQLite\n  Driver <|.. MySQL\n  Driver <|.. SQLite\n  class Conn {\n    -pool\n    +Query(sql) Result\n  }\n  MySQL --> Conn"),
        ("state", "stateDiagram-v2\n  [*] --> 待付款\n  待付款 --> 已付款: 支付\n  待付款 --> 已取消: 超时\n  已付款 --> 已发货\n  已发货 --> 已完成: 签收\n  已发货 --> 退款中: 申请退款\n  退款中 --> [*]\n  已完成 --> [*]"),
        ("pie", "pie title 订单状态\n  \"已完成\" : 1048\n  \"已发货\" : 735\n  \"待付款\" : 580\n  \"已取消\" : 484"),
        ("gantt", "gantt\n  title 发布计划\n  dateFormat YYYY-MM-DD\n  section 核心\n  RPC 与本机通道 :done, a1, 2026-11-20, 7d\n  公共引擎 :active, a2, after a1, 10d\n  section 客户端\n  主框架 :b1, 2026-11-25, 12d\n  联调 :b2, after b1, 5d"),
    ]
}

fn markdown_sample(seed: &Value) -> String {
    let mut s = String::from(
        "# 月度经营概览\n\n本月共有 **2,500** 笔订单，比上月增长 *12.4%*；退款率维持在 `1.8%`。详见 [Lemi 文档](https://github.com/LemonITCN/lemi)。\n\n\
## 要点\n\n- [x] 订单数据已核对\n- [ ] 渠道拆分待补充\n- 普通列表项，含 ~~删除线~~\n\n1. 第一项\n2. 第二项\n\n\
| 状态 | 订单数 | 占比 |\n|:---|---:|:---:|\n| 已完成 | 1,048 | 41.9% |\n| 已发货 | 735 | 29.4% |\n| 待付款 | 580 | 23.2% |\n\n\
> 数据截止到 2026-12-01，金额单位为元。\n\n\
```sql\nSELECT status, COUNT(*) AS n\nFROM orders\nGROUP BY status;\n```\n\n---\n\n\
```mermaid\nflowchart LR\n  A[订单] --> B[发货] --> C[完成]\n```\n",
    );
    let chart = api::s(seed, "chart_id");
    let result = api::s(seed, "result_id");
    let diagram = api::s(seed, "diagram_id");
    if !chart.is_empty() {
        s.push_str(&format!("\n```lemi-chart {chart}\n```\n"));
    }
    if !result.is_empty() {
        s.push_str(&format!("\n```lemi-table {result}\n```\n"));
    }
    if !diagram.is_empty() {
        s.push_str(&format!("\n```lemi-diagram {diagram}\n```\n"));
    }
    s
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
