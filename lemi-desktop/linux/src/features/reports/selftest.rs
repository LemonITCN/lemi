//! 报告的自测：侧栏列表、阅读（引用块按快照画出图表 / 表格 / 图）、编辑、插入引用、公开链接，
//! 导出 HTML / PDF / Markdown 到临时目录并核对文件。

use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::selftest::{click_default, err_text, find_all, settle, wait_until, window_titled, Env, Report};
use crate::core::api;
use crate::core::tr;

/// 再建两份报告（列表里不止一项；其中一份带公开链接）。已经有同名的就不再建。
async fn seed_reports(server: &str, ws: &str) -> Result<String, String> {
    let list = api::get(server, &format!("/workspaces/{}/reports", api::enc(ws))).await.map_err(err_text)?;
    let have: Vec<String> = api::arr(&list, "reports").iter().map(|r| api::s(r, "title").to_string()).collect();
    let zh = crate::core::strings::is_zh();
    let samples = [
        (
            if zh { "库存周报" } else { "Weekly stock report" },
            if zh {
                "## 本周概况\n\n- 入库 **1,240** 件，出库 **1,118** 件\n- 低于安全库存的商品 3 个\n\n| 商品 | 库存 | 安全库存 |\n|---|---:|---:|\n| 机械键盘 | 12 | 20 |\n| 显示器支架 | 8 | 15 |\n| USB-C 扩展坞 | 5 | 10 |\n\n```sql\nSELECT p.name, SUM(s.delta) AS stock\nFROM stock_log s JOIN products p ON p.id = s.product_id\nGROUP BY p.name HAVING stock < 20;\n```\n"
            } else {
                "## This week\n\n- **1,240** items in, **1,118** items out\n- 3 products below the safety stock\n\n| Product | Stock | Safety stock |\n|---|---:|---:|\n| Mechanical keyboard | 12 | 20 |\n| Monitor arm | 8 | 15 |\n| USB-C dock | 5 | 10 |\n\n```sql\nSELECT p.name, SUM(s.delta) AS stock\nFROM stock_log s JOIN products p ON p.id = s.product_id\nGROUP BY p.name HAVING stock < 20;\n```\n"
            },
            false,
        ),
        (
            if zh { "客户分布分析" } else { "Customer distribution" },
            if zh {
                "## 客户按城市分布\n\n```mermaid\npie title 客户城市\n  \"上海\" : 38\n  \"北京\" : 27\n  \"深圳\" : 21\n  \"其他\" : 14\n```\n\n> 统计口径：近 12 个月有下单的客户。\n"
            } else {
                "## Customers by city\n\n```mermaid\npie title Customer cities\n  \"Shanghai\" : 38\n  \"Beijing\" : 27\n  \"Shenzhen\" : 21\n  \"Other\" : 14\n```\n\n> Customers with at least one order in the last 12 months.\n"
            },
            true,
        ),
    ];
    let mut made = 0;
    for (title, body, share) in samples {
        if have.iter().any(|t| t == title) {
            continue;
        }
        let v = api::post(server, &format!("/workspaces/{}/reports", api::enc(ws)), json!({"title": title, "body": body})).await.map_err(err_text)?;
        made += 1;
        if share {
            let id = api::s(v.get("report").unwrap_or(&v), "id").to_string();
            api::post(server, &format!("/reports/{}/share", api::enc(&id)), json!({"password": "", "expires_days": 7})).await.map_err(err_text)?;
        }
    }
    Ok(format!("{made} created"))
}

/// PDF 的页数（cairo 写出的每页对象都有 `/Type /Page`）。
fn pdf_pages(data: &[u8]) -> usize {
    let pat = b"/Type /Page";
    let mut n = 0;
    let mut i = 0;
    while i + pat.len() < data.len() {
        if &data[i..i + pat.len()] == pat && data[i + pat.len()] != b's' {
            n += 1;
            i += pat.len();
        } else {
            i += 1;
        }
    }
    n
}

pub async fn run(rep: &mut Report, env: &Env) {
    let server = env.server.clone();
    let ws = env.ws.clone();
    let rid = api::s(&env.seed, "report_id").to_string();
    let Some(main) = crate::app::main() else {
        rep.check("reports", Err("no main window".into()));
        return;
    };
    if rid.is_empty() {
        rep.check("reports", Err("seed has no report_id".into()));
        return;
    }
    rep.check("reports.seed", seed_reports(&server, &ws).await);

    // 侧栏列表 + 打开示例报告
    super::open(&server, &rid, "");
    let (s2, r2) = (server.clone(), rid.clone());
    let loaded = wait_until(10, move || super::page::find(&s2, &r2).map(|p| p.report().is_some() && p.doc_view().parsed.get()).unwrap_or(false)).await;
    let Some(page) = super::page::find(&server, &rid) else {
        rep.check("reports-read", Err("report tab did not open".into()));
        return;
    };
    main.sidebar.show_panel("reports");
    settle(main.window.upcast_ref(), 2500).await;
    let panel_rows = find_all::<gtk::ListBoxRow>(&main.sidebar.reports.root).len();
    let err = if panel_rows < 3 { Some(format!("expected at least 3 reports in the panel, got {panel_rows}")) } else { None };
    rep.shot("reports-panel", &main.window, err).await;

    // 阅读：引用块（结果表、图表、图）按快照显示
    let md_err = page.doc_view().error.borrow().clone();
    let charts = find_all::<gtk::DrawingArea>(page.doc_view().root.upcast_ref()).len();
    let err = if !loaded {
        Some("report did not load".to_string())
    } else if md_err.is_some() {
        md_err
    } else if charts < 2 {
        Some(format!("expected a chart and a diagram, found {charts} drawing areas"))
    } else {
        None
    };
    // 滚到图表：结果表的下半部分、图表完整可见
    let sw = page.read_scroller();
    if let (Some(content), Some(chart)) = (sw.child().and_then(|vp| vp.first_child()), find_all::<gtk::DrawingArea>(page.doc_view().root.upcast_ref()).into_iter().next()) {
        if let Some((_, y)) = chart.translate_coordinates(&content, 0.0, 0.0) {
            sw.vadjustment().set_value((y - 150.0).max(0.0));
        }
    }
    settle(main.window.upcast_ref(), 600).await;
    rep.shot("reports-read", &main.window, err).await;
    // 滚到正文末尾：图与 Markdown 表格
    let adj = page.read_scroller().vadjustment();
    adj.set_value(adj.upper() - adj.page_size());
    settle(main.window.upcast_ref(), 800).await;
    rep.shot("reports-read-end", &main.window, None).await;
    // 深色：阅读视图跟随主题（正文底色、引用块、图表重新按深色排版）
    let theme_before = crate::core::ctx::ctx().setting_str("theme", "system");
    crate::core::ctx::ctx().update_settings(serde_json::json!({"theme": "dark"}));
    adj.set_value(0.0);
    settle(main.window.upcast_ref(), 2500).await;
    rep.shot("reports-read-dark", &main.window, None).await;
    crate::core::ctx::ctx().update_settings(serde_json::json!({"theme": theme_before}));
    settle(main.window.upcast_ref(), 1500).await;

    // 编辑：源码 + 预览
    page.start_edit();
    settle(main.window.upcast_ref(), 2500).await;
    rep.shot("reports-edit", &main.window, if page.is_editing() { None } else { Some("did not enter edit mode".into()) }).await;

    // 插入引用：候选来自示例对话里的图表、查询结果与图
    {
        let parent = crate::app::main_window();
        let (s, w) = (server.clone(), ws.clone());
        let snap = page.report().and_then(|r| r.get("snapshot").cloned()).unwrap_or(Value::Null);
        glib::spawn_future_local(async move {
            let _ = super::insert::run(parent.as_ref(), &s, &w, "chart", &snap).await;
        });
        let title = tr("linux.reports.insertTitle");
        let t2 = title.clone();
        let opened = wait_until(8, move || window_titled(&t2).is_some()).await;
        match window_titled(&title) {
            Some(win) if opened => {
                let w2 = win.clone();
                wait_until(10, move || find_all::<gtk::ListBox>(w2.upcast_ref()).iter().any(|l| l.row_at_index(0).is_some())).await;
                if let Some(l) = find_all::<gtk::ListBox>(win.upcast_ref()).into_iter().find(|l| l.row_at_index(0).is_some()) {
                    l.select_row(l.row_at_index(0).as_ref());
                }
                settle(win.upcast_ref(), 1500).await;
                let rows = find_all::<gtk::ListBoxRow>(win.upcast_ref()).len();
                rep.shot("reports-insert", &win, if rows == 0 { Some("no chart candidates found".into()) } else { None }).await;
                win.close();
            }
            _ => rep.check("reports-insert", Err("insert dialog did not open".into())),
        }
    }
    // 没有改动：直接回到阅读
    page.cancel_edit();
    settle(main.window.upcast_ref(), 300).await;

    // 公开链接：生成一个
    if let Some(report) = page.report() {
        let parent = crate::app::main_window();
        let s = server.clone();
        glib::spawn_future_local(async move {
            super::share::run(parent.as_ref(), &s, &report).await;
        });
        let title = tr("reports.shareTitle");
        let t2 = title.clone();
        let opened = wait_until(8, move || window_titled(&t2).is_some()).await;
        match window_titled(&title) {
            Some(win) if opened => {
                settle(win.upcast_ref(), 300).await;
                click_default(&win);
                let w2 = win.clone();
                let ok = wait_until(10, move || find_all::<gtk::Label>(w2.upcast_ref()).iter().any(|l| l.has_css_class("lemi-mono") && l.text().contains("/share/reports/"))).await;
                settle(win.upcast_ref(), 400).await;
                rep.shot("reports-share", &win, if ok { None } else { Some("no public link was generated".into()) }).await;
                win.close();
            }
            _ => rep.check("reports-share", Err("share dialog did not open".into())),
        }
        settle(main.window.upcast_ref(), 600).await;
    }

    // 改名（侧栏右键菜单走的同一条路）：标签标题随之更新，再改回来
    if let Some(report) = page.report() {
        let old = api::s(&report, "title").to_string();
        let new_title = format!("{old} (2)");
        let path = format!("/reports/{}", api::enc(&rid));
        let r = api::put(&server, &path, json!({"title": new_title})).await;
        super::notify_changed(&server, &rid);
        let (s2, r2, t2) = (server.clone(), rid.clone(), new_title.clone());
        let ok = r.is_ok() && wait_until(6, move || super::page::find(&s2, &r2).map(|p| crate::app::workbench::TabPage::title(&*p) == t2).unwrap_or(false)).await;
        let _ = api::put(&server, &path, json!({"title": old})).await;
        super::notify_changed(&server, &rid);
        rep.check("reports.rename", if ok { Ok(new_title) } else { Err(format!("tab title not updated: {r:?}")) });
    }

    // 导出
    page.load();
    glib::timeout_future(Duration::from_millis(600)).await;
    if let Some(report) = page.report() {
        let dir = std::env::temp_dir().join(format!("lemi-selftest-reports-{}", std::process::id()));
        let _ = std::fs::create_dir_all(&dir);
        let title = api::s(&report, "title").to_string();
        for (kind, r) in super::export::export_all_to(&server, &report, &dir).await {
            let check = r.and_then(|p| {
                let data = std::fs::read(&p).map_err(|e| e.to_string())?;
                let text = String::from_utf8_lossy(&data);
                match kind.as_str() {
                    "html" if data.len() > 10_000 && text.contains("<svg") && text.contains(&title) => Ok(format!("{} bytes, inline svg", data.len())),
                    "pdf" => {
                        let pages = pdf_pages(&data);
                        if data.starts_with(b"%PDF") && data.len() > 8_000 && pages >= 1 {
                            Ok(format!("{} bytes, {pages} pages", data.len()))
                        } else {
                            Err(format!("{} bytes, {pages} pages", data.len()))
                        }
                    }
                    "md" if data.len() > 100 && text.contains(&title) => Ok(format!("{} bytes", data.len())),
                    _ => Err(format!("unexpected {kind}: {} bytes", data.len())),
                }
            });
            rep.check(&format!("reports-export-{kind}"), check);
        }
        // 导出的文件放在截图旁边，便于人工核对
        for (src, dst) in [("report.pdf", "reports-export.pdf"), ("report.html", "reports-export.html"), ("report.md", "reports-export.md")] {
            let _ = std::fs::copy(dir.join(src), rep.out.join(dst));
        }
        let _ = std::fs::remove_dir_all(&dir);
    }
    // 另外两份报告（列表、代码块、Markdown 表格、Mermaid 饼图）也导出 PDF，核对分页排版
    if let Ok(list) = api::get(&server, &format!("/workspaces/{}/reports", api::enc(&ws))).await {
        let mut n = 0;
        for r in api::arr(&list, "reports").iter().filter(|r| api::s(r, "id") != rid) {
            let Ok(v) = api::get(&server, &format!("/reports/{}", api::enc(api::s(r, "id")))).await else { continue };
            let report = v.get("report").cloned().unwrap_or(Value::Null);
            n += 1;
            let dest = rep.out.join(format!("reports-export-{n}.pdf"));
            let check = super::print::export_pdf(&server, &report, &dest).await.and_then(|_| {
                let data = std::fs::read(&dest).map_err(|e| e.to_string())?;
                let pages = pdf_pages(&data);
                if pages >= 1 {
                    Ok(format!("{}: {} bytes, {pages} pages", api::s(&report, "title"), data.len()))
                } else {
                    Err(format!("no pages: {} bytes", data.len()))
                }
            });
            rep.check(&format!("reports-export-pdf-{n}"), check);
        }
    }
    main.sidebar.show_panel("explorer");
    settle(main.window.upcast_ref(), 300).await;
}
