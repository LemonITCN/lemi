//! 报告导出（网页版 export.ts）：单文件 HTML 由核心 `render.report_html` 生成（图表与图为内嵌 SVG、结果表为
//! HTML 表格）再用 `file.write_text` 保存；Markdown 由服务端 `/reports/{id}/export.md` 生成、`file.api_to_file`
//! 直接写盘；PDF 用 GtkPrintOperation 按页绘制（print.rs），也可以送打印机。

use std::path::{Path, PathBuf};

use serde_json::{json, Value};

use crate::core::api;
use crate::core::rpc::{call, RpcError};
use crate::core::tr;
use crate::trf;
use crate::widgets::{dialogs, util};

/// 导出到用户选的位置（`kind`：html / pdf / md / print）。
pub async fn run(parent: Option<&gtk::Window>, server: &str, report: &Value, kind: &str) {
    let title = api::s(report, "title");
    if kind == "print" {
        if let Err(e) = super::print::print_dialog(parent, server, report).await {
            util::toast_error(&e);
        }
        return;
    }
    let (ext, filter_name, pattern): (&str, &str, &str) = match kind {
        "html" => ("html", "HTML", "*.html"),
        "pdf" => ("pdf", "PDF", "*.pdf"),
        _ => ("md", "Markdown", "*.md"),
    };
    let name = format!("{}.{ext}", super::safe_name(title));
    let Some(dest) = dialogs::save_file(parent, &tr("reports.export"), &name, &[(filter_name, &[pattern])]).await else { return };
    let r = match kind {
        "html" => export_html(report, &dest).await,
        "pdf" => super::print::export_pdf(server, report, &dest).await,
        _ => export_md(server, api::s(report, "id"), &dest).await,
    };
    match r {
        Ok(()) => util::toast_ok(&trf!("linux.reports.exported", path = dest.display())),
        Err(e) => util::toast_error(&format!("{}：{e}", tr("reports.exportFailed"))),
    }
}

fn err_text(e: RpcError) -> String {
    e.text()
}

/// 单文件 HTML（与网页版导出一致，浅色）。
pub async fn export_html(report: &Value, dest: &Path) -> Result<(), String> {
    let v = call("render.report_html", json!({"report": report, "theme": "light", "lang": super::ui_lang()})).await.map_err(err_text)?;
    let html = api::s(&v, "html");
    if html.is_empty() {
        return Err("empty html".into());
    }
    call("file.write_text", json!({"path": dest, "text": html})).await.map_err(err_text)?;
    Ok(())
}

/// Markdown（服务端生成：表格内嵌为 Markdown 表格，图表附数据表，图为 mermaid 代码块）。
pub async fn export_md(server: &str, id: &str, dest: &Path) -> Result<(), String> {
    call("file.api_to_file", json!({"server": server, "method": "GET", "path": format!("/api/v1/reports/{}/export.md", api::enc(id)), "dest": dest}))
        .await
        .map_err(err_text)?;
    Ok(())
}

/// 自测用：导出到目录下的固定文件名。
pub async fn export_all_to(server: &str, report: &Value, dir: &Path) -> Vec<(String, Result<PathBuf, String>)> {
    let mut out = Vec::new();
    let html = dir.join("report.html");
    out.push(("html".to_string(), export_html(report, &html).await.map(|_| html)));
    let pdf = dir.join("report.pdf");
    out.push(("pdf".to_string(), super::print::export_pdf(server, report, &pdf).await.map(|_| pdf)));
    let md = dir.join("report.md");
    out.push(("md".to_string(), export_md(server, api::s(report, "id"), &md).await.map(|_| md)));
    out
}
