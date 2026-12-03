//! 对话框：统一外观的模态窗口（标题栏 + 内容 + 底部按钮），以及确认框、输入框、输入名称确认、文件选择。
//! 全部异步：`await` 得到用户的选择；Esc 与关闭按钮等同取消。

use std::cell::RefCell;
use std::path::PathBuf;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gdk, gio, glib};

use crate::core::tr;
use crate::widgets::util;

/// 一个模态对话框。
pub struct Dialog {
    pub window: gtk::Window,
    pub content: gtk::Box,
    pub footer: gtk::Box,
    pub footer_start: gtk::Box,
    tx: async_channel::Sender<Option<String>>,
    rx: async_channel::Receiver<Option<String>>,
}

impl Dialog {
    pub fn new(parent: Option<&gtk::Window>, title: &str, width: i32) -> Rc<Self> {
        let win = gtk::Window::builder().modal(true).title(title).default_width(width).destroy_with_parent(true).resizable(true).build();
        if let Some(p) = parent {
            win.set_transient_for(Some(p));
        } else if let Some(p) = active_window().or_else(crate::app::main_window) {
            // 没指定父窗口：挂在当前活动的窗口上（例如从设置窗口发起的二次验证），不被它挡住
            win.set_transient_for(Some(&p));
        }
        let hb = gtk::HeaderBar::new();
        hb.set_show_title_buttons(true);
        win.set_titlebar(Some(&hb));
        let outer = gtk::Box::new(gtk::Orientation::Vertical, 0);
        let content = gtk::Box::new(gtk::Orientation::Vertical, 10);
        content.set_margin_top(14);
        content.set_margin_bottom(14);
        content.set_margin_start(16);
        content.set_margin_end(16);
        content.set_vexpand(true);
        outer.append(&content);
        let footer_row = gtk::Box::new(gtk::Orientation::Horizontal, 8);
        footer_row.set_margin_start(16);
        footer_row.set_margin_end(16);
        footer_row.set_margin_bottom(14);
        let footer_start = gtk::Box::new(gtk::Orientation::Horizontal, 8);
        footer_start.set_hexpand(true);
        let footer = gtk::Box::new(gtk::Orientation::Horizontal, 8);
        footer.set_halign(gtk::Align::End);
        footer_row.append(&footer_start);
        footer_row.append(&footer);
        outer.append(&footer_row);
        win.set_child(Some(&outer));
        let (tx, rx) = async_channel::bounded(1);
        let d = Rc::new(Dialog { window: win.clone(), content, footer, footer_start, tx, rx });
        {
            let tx = d.tx.clone();
            win.connect_close_request(move |_| {
                let _ = tx.try_send(None);
                glib::Propagation::Proceed
            });
        }
        let key = gtk::EventControllerKey::new();
        {
            let w = win.downgrade();
            key.connect_key_pressed(move |_, k, _, _| {
                if k == gdk::Key::Escape {
                    if let Some(w) = w.upgrade() {
                        w.close();
                    }
                    return glib::Propagation::Stop;
                }
                glib::Propagation::Proceed
            });
        }
        win.add_controller(key);
        d
    }

    /// 底部加一个按钮；点了以后对话框以 `id` 结束（`close` 为 false 时只发出结果，由调用方决定何时关闭）。
    pub fn add_button(self: &Rc<Self>, label: &str, id: &str, style: &str) -> gtk::Button {
        let b = gtk::Button::with_label(label);
        match style {
            "primary" => b.add_css_class("suggested-action"),
            "danger" => b.add_css_class("destructive-action"),
            _ => {}
        }
        let tx = self.tx.clone();
        let id = id.to_string();
        b.connect_clicked(move |_| {
            let _ = tx.try_send(Some(id.clone()));
        });
        self.footer.append(&b);
        b
    }

    pub fn set_default(&self, b: &gtk::Button) {
        self.window.set_default_widget(Some(b));
    }

    /// 显示并等待一次结果（不关闭）。返回 None 表示取消 / 关闭。
    pub async fn run(&self) -> Option<String> {
        if !self.window.is_visible() {
            self.window.present();
        }
        self.rx.recv().await.ok().flatten()
    }

    /// 由程序结束对话框（例如异步操作完成后）。
    pub fn respond(&self, id: &str) {
        let _ = self.tx.try_send(Some(id.to_string()));
    }

    pub fn close(&self) {
        self.window.destroy();
    }
}

/// 确认框：返回用户是否点了确定。
/// 当前活动（有焦点）的可见窗口。
fn active_window() -> Option<gtk::Window> {
    gtk::Window::list_toplevels().into_iter().filter_map(|w| w.downcast::<gtk::Window>().ok()).find(|w| w.is_active() && w.is_visible())
}

pub async fn confirm(parent: Option<&gtk::Window>, title: &str, message: &str, ok_text: &str, danger: bool) -> bool {
    let d = Dialog::new(parent, title, 420);
    let l = gtk::Label::new(Some(message));
    l.set_wrap(true);
    l.set_xalign(0.0);
    l.set_max_width_chars(56);
    l.set_selectable(true);
    d.content.append(&l);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok_label = if ok_text.is_empty() { tr("common.ok") } else { ok_text.to_string() };
    let ok = d.add_button(&ok_label, "ok", if danger { "danger" } else { "primary" });
    d.set_default(&ok);
    // 焦点放在按钮上：可选中的正文拿到焦点时整段会被选中
    gtk::prelude::GtkWindowExt::set_focus(&d.window, Some(&ok));
    let r = d.run().await;
    d.close();
    r.as_deref() == Some("ok")
}

/// 消息框（只有「确定」）。
pub async fn alert(parent: Option<&gtk::Window>, title: &str, message: &str) {
    let d = Dialog::new(parent, title, 420);
    let l = gtk::Label::new(Some(message));
    l.set_wrap(true);
    l.set_xalign(0.0);
    l.set_selectable(true);
    l.set_max_width_chars(60);
    d.content.append(&l);
    let ok = d.add_button(&tr("common.ok"), "ok", "primary");
    d.set_default(&ok);
    let _ = d.run().await;
    d.close();
}

/// 单行输入框。
pub async fn prompt(parent: Option<&gtk::Window>, title: &str, label: &str, initial: &str) -> Option<String> {
    let d = Dialog::new(parent, title, 400);
    if !label.is_empty() {
        d.content.append(&util::label(label));
    }
    let e = gtk::Entry::new();
    e.set_text(initial);
    e.set_activates_default(true);
    d.content.append(&e);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok = d.add_button(&tr("common.ok"), "ok", "primary");
    d.set_default(&ok);
    e.grab_focus();
    let r = d.run().await;
    let v = e.text().to_string();
    d.close();
    if r.as_deref() == Some("ok") {
        Some(v)
    } else {
        None
    }
}

/// 输入对象名确认危险操作（删表、清空表），SQL 一并展示。
pub async fn type_confirm(parent: Option<&gtk::Window>, title: &str, message: &str, prompt_text: &str, expected: &str, sql: &str, ok_text: &str) -> bool {
    let d = Dialog::new(parent, title, 460);
    let l = gtk::Label::new(Some(message));
    l.set_wrap(true);
    l.set_xalign(0.0);
    d.content.append(&l);
    if !sql.is_empty() {
        let code = gtk::Label::new(Some(sql));
        code.add_css_class("lemi-mono");
        code.add_css_class("lemi-hintbox");
        code.set_xalign(0.0);
        code.set_wrap(true);
        code.set_selectable(true);
        d.content.append(&code);
    }
    d.content.append(&util::label(prompt_text));
    let e = gtk::Entry::new();
    e.set_placeholder_text(Some(expected));
    d.content.append(&e);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok = d.add_button(ok_text, "ok", "danger");
    ok.set_sensitive(false);
    {
        let ok = ok.clone();
        let want = expected.to_string();
        e.connect_changed(move |e| ok.set_sensitive(e.text() == want));
    }
    e.grab_focus();
    loop {
        let r = d.run().await;
        if r.as_deref() == Some("ok") && e.text() != expected {
            continue;
        }
        d.close();
        return r.as_deref() == Some("ok");
    }
}

// ---------- 文件选择（GTK 4.6 可用的 GtkFileChooserNative，走桌面门户） ----------

#[allow(deprecated)]
async fn choose(parent: Option<&gtk::Window>, title: &str, action: gtk::FileChooserAction, suggested: &str, filters: &[(&str, &[&str])]) -> Option<PathBuf> {
    let parent = parent.cloned().or_else(crate::app::main_window);
    let accept = match action {
        gtk::FileChooserAction::Save => tr("common.save"),
        _ => tr("common.open"),
    };
    let fc = gtk::FileChooserNative::new(Some(title), parent.as_ref(), action, Some(&accept), Some(&tr("common.cancel")));
    fc.set_modal(true);
    if action == gtk::FileChooserAction::Save && !suggested.is_empty() {
        fc.set_current_name(suggested);
    }
    for (name, patterns) in filters {
        let f = gtk::FileFilter::new();
        f.set_name(Some(name));
        for p in *patterns {
            f.add_pattern(p);
        }
        fc.add_filter(&f);
    }
    if !filters.is_empty() {
        let all = gtk::FileFilter::new();
        all.set_name(Some("*"));
        all.add_pattern("*");
        fc.add_filter(&all);
    }
    let (tx, rx) = async_channel::bounded::<Option<PathBuf>>(1);
    let keep: Rc<RefCell<Option<gtk::FileChooserNative>>> = Rc::new(RefCell::new(Some(fc.clone())));
    let keep2 = keep.clone();
    fc.connect_response(move |fc, resp| {
        let path = if resp == gtk::ResponseType::Accept { fc.file().and_then(|f: gio::File| f.path()) } else { None };
        let _ = tx.try_send(path);
        keep2.borrow_mut().take();
    });
    fc.show();
    let r = rx.recv().await.ok().flatten();
    drop(keep);
    r
}

pub async fn open_file(parent: Option<&gtk::Window>, title: &str, filters: &[(&str, &[&str])]) -> Option<PathBuf> {
    choose(parent, title, gtk::FileChooserAction::Open, "", filters).await
}

pub async fn save_file(parent: Option<&gtk::Window>, title: &str, suggested: &str, filters: &[(&str, &[&str])]) -> Option<PathBuf> {
    choose(parent, title, gtk::FileChooserAction::Save, suggested, filters).await
}
