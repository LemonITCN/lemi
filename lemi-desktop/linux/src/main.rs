//! Lemi 原生客户端 · Linux 界面（Rust + GTK 4）。
//!
//! 全部逻辑在 Go 公共核心（`lemi-core desktop --rpc stdio`），界面经标准输入输出上的 NDJSON RPC 调用它
//! （docs/desktop.md）。代码结构：core（RPC / 文案 / 图标 / 颜色 / 模型）、widgets（表格、编辑器、绘制指令、
//! Markdown、表单）、features（各功能页）、app（窗口 / 托盘 / 主题 / 自测）。
//!
//! 用法：
//!   Lemi [文件…]                打开 .sql 或 SQLite 数据库文件（已运行时交给运行中的实例）
//!   Lemi --selftest <输出目录>   离屏把各主要页面渲染成 PNG 并写 report.json（§10）
//!   Lemi --lang zh-CN|en        这次启动用的界面语言（不改客户端设置；自测用）
//!   Lemi --version

#![allow(clippy::type_complexity, clippy::too_many_arguments)]

mod app;
mod core;
mod features;
mod widgets;

use std::path::PathBuf;

fn main() -> gtk::glib::ExitCode {
    let mut opts = app::application::Options::default();
    let mut args = std::env::args().skip(1);
    while let Some(a) = args.next() {
        match a.as_str() {
            "--version" | "-v" => {
                println!("Lemi {} (linux)", app::VERSION);
                return gtk::glib::ExitCode::SUCCESS;
            }
            "--selftest" => match args.next() {
                Some(dir) => opts.selftest = Some(PathBuf::from(dir)),
                None => {
                    eprintln!("--selftest <输出目录>");
                    return gtk::glib::ExitCode::FAILURE;
                }
            },
            s if s.starts_with("--selftest=") => opts.selftest = Some(PathBuf::from(&s["--selftest=".len()..])),
            "--lang" => {
                if let Some(l) = args.next() {
                    core::strings::set_lang_override(&l);
                }
            }
            s if s.starts_with("--lang=") => core::strings::set_lang_override(&s["--lang=".len()..]),
            s if s.starts_with('-') => {}
            file => opts.files.push(file.to_string()),
        }
    }
    app::application::run(opts)
}
