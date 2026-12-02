//! 应用外壳：GApplication 单实例、启动握手、主窗口、标签工作区、侧栏、状态栏、托盘、关闭行为、自测。

pub mod application;
pub mod close;
pub mod selftest;
pub mod sidebar;
pub mod statusbar;
pub mod theme;
pub mod tray;
pub mod uistate;
pub mod window;
pub mod workbench;

use std::cell::RefCell;
use std::rc::Rc;

use gtk::prelude::*;

pub use window::MainWindow;
pub use workbench::Workbench;

thread_local! {
    static MAIN: RefCell<Option<Rc<MainWindow>>> = const { RefCell::new(None) };
}

pub fn set_main(w: Option<Rc<MainWindow>>) {
    MAIN.with(|m| *m.borrow_mut() = w);
}

/// 主窗口（对话框的默认父窗口）。
pub fn main_window() -> Option<gtk::Window> {
    MAIN.with(|m| m.borrow().as_ref().map(|w| w.window.clone().upcast()))
}

pub fn main() -> Option<Rc<MainWindow>> {
    MAIN.with(|m| m.borrow().clone())
}

/// 主工作区（打开标签用）。
pub fn workbench() -> Option<Rc<Workbench>> {
    main().map(|m| m.workbench.clone())
}

/// 标签标题、改动圆点变了：刷新标签栏与窗口标题。
pub fn refresh_tabs() {
    if let Some(m) = main() {
        m.workbench.refresh_labels();
        m.update_title();
    }
}

/// 版本号：打包时由构建脚本经环境变量 LEMI_VERSION 传入，开发构建用 Cargo.toml 里的。
pub const VERSION: &str = match option_env!("LEMI_VERSION") {
    Some(v) => v,
    None => env!("CARGO_PKG_VERSION"),
};
pub const APP_ID: &str = "cn.lemonit.Lemi";
