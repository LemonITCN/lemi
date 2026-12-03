//! 两种账号页共用的部件：页面骨架（工具栏、左侧账号列表、右侧详情）、只读语句视图，
//! 以及「表单 → 预览语句（口令打码）→ 执行 →（新建账号时的完成页）」对话框流程。

use std::future::Future;
use std::pin::Pin;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use sourceview5::prelude::*;

use crate::core::model::Conn;
use crate::core::{icons, tr};
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

pub type Fut<T> = Pin<Box<dyn Future<Output = T>>>;

/// 页面骨架。
pub struct Shell {
    pub root: gtk::Box,
    /// 工具栏右侧的操作位（新建、只读账号、刷新）
    pub actions: gtk::Box,
    pub kind: gtk::Label,
    body: gtk::Stack,
    state: gtk::Box,
    pub search: gtk::SearchEntry,
    pub list: gtk::ListBox,
    list_stack: gtk::Stack,
    list_err: gtk::Label,
    pub placeholder: gtk::Label,
    pub foot: gtk::Label,
    detail_stack: gtk::Stack,
    pub detail: gtk::Box,
}

pub fn shell(conn: &Conn, title: &str) -> Shell {
    crate::features::monitor::style::ensure();
    let root = util::vbox(0);
    let bar = util::hbox(8);
    bar.add_css_class("lemi-toolbar");
    let icon = icons::image("users", 16);
    icon.add_css_class("lemi-muted");
    icon.set_margin_start(6);
    bar.append(&icon);
    let name = util::label(&conn.name);
    name.add_css_class("lemi-monitor-title");
    util::ellipsize(&name);
    name.set_max_width_chars(28);
    bar.append(&name);
    if conn.is_prod() {
        bar.append(&util::badge(&tr("explorer.env.prod"), "danger"));
    }
    let kind = util::label(title);
    kind.add_css_class("lemi-monitor-kind");
    bar.append(&kind);
    bar.append(&util::spacer());
    let actions = util::hbox(6);
    actions.set_margin_end(4);
    bar.append(&actions);
    root.append(&bar);

    // 左侧账号列表
    let side = util::vbox(0);
    side.set_size_request(280, -1);
    let search = gtk::SearchEntry::new();
    search.set_placeholder_text(Some(&tr("dbusers.search")));
    util::margin(&search, 8);
    side.append(&search);
    let list = gtk::ListBox::new();
    list.add_css_class("lemi-acct-list");
    list.set_selection_mode(gtk::SelectionMode::Single);
    let placeholder = util::muted_line("");
    placeholder.set_margin_top(16);
    placeholder.set_halign(gtk::Align::Center);
    list.set_placeholder(Some(&placeholder));
    let lsw = gtk::ScrolledWindow::new();
    lsw.set_hscrollbar_policy(gtk::PolicyType::Never);
    lsw.set_child(Some(&list));
    lsw.set_vexpand(true);
    let list_stack = gtk::Stack::new();
    let loading = util::vbox(8);
    loading.set_valign(gtk::Align::Start);
    loading.set_margin_top(24);
    loading.append(&util::spinner());
    list_stack.add_named(&loading, Some("loading"));
    let list_err = util::message_box("error", "");
    list_err.set_valign(gtk::Align::Start);
    list_err.set_margin_start(8);
    list_err.set_margin_end(8);
    list_err.set_max_width_chars(30);
    list_stack.add_named(&list_err, Some("error"));
    list_stack.add_named(&lsw, Some("list"));
    list_stack.set_vexpand(true);
    side.append(&list_stack);
    let foot = util::muted_line("");
    foot.add_css_class("lemi-acct-foot");
    foot.add_css_class("lemi-small");
    side.append(&foot);

    // 右侧详情
    let detail_stack = gtk::Stack::new();
    detail_stack.set_hhomogeneous(false);
    detail_stack.set_vhomogeneous(false);
    detail_stack.add_named(&util::empty_state("user", "", &tr("dbusers.pick")), Some("pick"));
    let detail = util::vbox(0);
    detail_stack.add_named(&detail, Some("detail"));
    detail_stack.set_hexpand(true);

    let paned = gtk::Paned::new(gtk::Orientation::Horizontal);
    paned.set_start_child(Some(&side));
    paned.set_end_child(Some(&detail_stack));
    paned.set_position(280);
    paned.set_resize_start_child(false);
    paned.set_shrink_start_child(false);
    paned.set_shrink_end_child(true);
    paned.set_vexpand(true);

    let body = gtk::Stack::new();
    let state = util::vbox(0);
    state.set_vexpand(true);
    body.add_named(&state, Some("state"));
    body.add_named(&paned, Some("main"));
    body.set_vexpand(true);
    root.append(&body);
    Shell { root, actions, kind, body, state, search, list, list_stack, list_err, placeholder, foot, detail_stack, detail }
}

impl Shell {
    /// 整页状态（不支持、需要管理权限、加载中）。
    pub fn show_state(&self, icon: &str, text: &str) {
        util::clear_box(&self.state);
        if icon.is_empty() {
            let bx = util::vbox(10);
            bx.set_valign(gtk::Align::Center);
            bx.set_halign(gtk::Align::Center);
            bx.set_vexpand(true);
            bx.append(&util::spinner());
            bx.append(&util::muted_line(text));
            self.state.append(&bx);
        } else {
            self.state.append(&util::empty_state(icon, "", text));
        }
        self.body.set_visible_child_name("state");
    }

    pub fn show_main(&self) {
        self.body.set_visible_child_name("main");
    }

    pub fn list_loading(&self) {
        self.list_stack.set_visible_child_name("loading");
    }

    pub fn list_error(&self, text: &str) {
        self.list_err.set_text(text);
        self.list_stack.set_visible_child_name("error");
    }

    pub fn list_ready(&self) {
        self.list_stack.set_visible_child_name("list");
    }

    pub fn show_detail(&self, on: bool) {
        self.detail_stack.set_visible_child_name(if on { "detail" } else { "pick" });
    }

    pub fn clear_list(&self) {
        while let Some(c) = self.list.first_child() {
            self.list.remove(&c);
        }
    }
}

/// 一行账号：名称（加粗）+ 次要文字，可选的锁图标。
pub fn account_row(key: &str, main: &str, suffix: &str, sub: &str, locked: bool) -> gtk::ListBoxRow {
    let row = gtk::ListBoxRow::new();
    row.set_widget_name(key);
    let bx = util::hbox(6);
    let texts = util::vbox(1);
    texts.set_hexpand(true);
    let line = util::hbox(0);
    let m = util::label(main);
    m.add_css_class("lemi-bold");
    util::ellipsize(&m);
    line.append(&m);
    if !suffix.is_empty() {
        let s = util::muted_line(suffix);
        line.append(&s);
    }
    texts.append(&line);
    if !sub.is_empty() {
        let s = util::muted_line(sub);
        s.add_css_class("lemi-small");
        texts.append(&s);
    }
    bx.append(&texts);
    if locked {
        let i = icons::image("lock", 14);
        i.add_css_class("lemi-warning");
        i.set_tooltip_text(Some(&tr("dbusers.locked")));
        bx.append(&i);
    }
    row.set_child(Some(&bx));
    row
}

/// 只读的语句视图（与编辑器同一套着色，不显示行号）。
pub fn code_view(language: &str) -> Rc<SqlEditor> {
    let ed = SqlEditor::new(language, false);
    ed.set_line_numbers_fixed(false);
    ed.view.set_wrap_mode(gtk::WrapMode::WordChar);
    ed.view.set_highlight_current_line(false);
    ed.view.set_cursor_visible(false);
    ed.root.add_css_class("lemi-code-block");
    // 主题变化时编辑器按设置重设折行：只读视图始终折行
    let w = Rc::downgrade(&ed);
    crate::app::theme::on_change(move || {
        let Some(ed) = w.upgrade() else { return false };
        ed.view.set_wrap_mode(gtk::WrapMode::WordChar);
        true
    });
    ed
}

/// 详情区的小标题行（标题 + 刷新按钮）。
pub fn section_head(title: &str) -> (gtk::Box, gtk::Button) {
    let row = util::hbox(6);
    let l = util::label(title);
    l.add_css_class("lemi-section-title");
    l.set_hexpand(true);
    row.append(&l);
    let b = util::icon_button("refresh", &tr("common.refresh"));
    row.append(&b);
    (row, b)
}

/// 一行带图标的提示（警告用 lemi-warning / lemi-danger，说明用 lemi-muted）。
pub fn note_line(icon: &str, text: &str, class: &str) -> gtk::Box {
    let row = util::hbox(6);
    let i = icons::image(icon, 14);
    i.set_valign(gtk::Align::Start);
    i.set_margin_top(2);
    let l = util::label(text);
    l.set_wrap(true);
    l.set_max_width_chars(64);
    l.set_hexpand(true);
    if !class.is_empty() {
        i.add_css_class(class);
        l.add_css_class(class);
    }
    row.append(&i);
    row.append(&l);
    row
}

// ---------- 操作对话框 ----------

/// 预览结果。
pub struct PreviewData {
    pub statements: Vec<String>,
    pub warnings: Vec<String>,
    pub atomic: bool,
}

/// 执行结果：关闭对话框，或显示完成页。
pub enum ExecResult {
    Close,
    Done(gtk::Widget),
}

pub struct OpFlow {
    pub title: String,
    pub width: i32,
    /// 表单（None 时直接预览）
    pub form: Option<gtk::Widget>,
    /// 表单校验：返回要提示的错误
    pub validate: Rc<dyn Fn() -> Option<String>>,
    pub preview: Rc<dyn Fn() -> Fut<Result<PreviewData, String>>>,
    pub execute: Rc<dyn Fn() -> Fut<Result<ExecResult, String>>>,
    /// 预览语句的语言（着色用）
    pub language: String,
    pub can_exec: bool,
    /// 不能执行时的说明（只读连接、需要管理权限）
    pub exec_note: String,
    /// 执行按钮用危险样式
    pub danger: bool,
    /// 生产连接名：执行前再确认一次
    pub prod_name: Option<String>,
    /// 预览上方的警告（删除账号）
    pub top_warning: Option<String>,
}

fn set_buttons_sensitive(d: &Dialog, on: bool) {
    for bx in [&d.footer, &d.footer_start] {
        let mut c = bx.first_child();
        while let Some(w) = c {
            w.set_sensitive(on);
            c = w.next_sibling();
        }
    }
}

/// 带警示色的说明气泡（与「i」气泡同一种控件，图标换成警示）。
pub fn warn_tip(text: &str) -> gtk::MenuButton {
    let mb = util::info_tip(text);
    mb.set_child(Some(&icons::image("warning", 14)));
    mb.add_css_class("lemi-warn-tip");
    mb
}

fn render_preview(page: &gtk::Box, f: &OpFlow, p: &PreviewData, err: Option<&str>) {
    util::clear_box(page);
    // 执行前的注意事项（删除的后果、服务端的提示、不在同一事务里）都是说明：收进标题旁的警示气泡，不铺在界面上
    let mut notes: Vec<String> = Vec::new();
    if let Some(w) = &f.top_warning {
        if !p.statements.is_empty() {
            notes.push(w.clone());
        }
    }
    notes.extend(p.warnings.iter().cloned());
    if !p.atomic && p.statements.len() > 1 {
        notes.push(tr("table.nonAtomic"));
    }
    if !p.statements.is_empty() {
        let head = util::hbox(2);
        let t = util::label(&tr("dbusers.previewSql"));
        t.add_css_class("lemi-section-title");
        t.set_margin_top(0);
        head.append(&t);
        if !notes.is_empty() {
            head.append(&warn_tip(&notes.join("\n\n")));
        }
        page.append(&head);
    }
    if !p.statements.is_empty() {
        let text = p.statements.join("\n");
        let ed = code_view(&f.language);
        ed.set_text(&text);
        // 估算折行后的行数（对话框里一行约 64 个字符）
        let per = ((f.width - 60) as f64 / 7.5).max(20.0) as usize;
        let lines: usize = text.lines().map(|l| l.chars().count().div_ceil(per).max(1)).sum();
        ed.root.set_size_request(-1, (lines as i32 * 19 + 18).clamp(64, 320));
        page.append(&ed.root);
        crate::features::accounts::keep(&ed.root, ed.clone());
    }
    if !f.can_exec {
        page.append(&note_line("info", &f.exec_note, "lemi-muted"));
    }
    if let Some(e) = err {
        page.append(&util::message_box("error", e));
    }
}

/// 跑一次操作对话框（表单 → 预览 → 执行 → 完成页）。窗口标题就是 `title`（自测按标题找窗口）。
pub async fn run_flow(parent: Option<gtk::Window>, f: OpFlow) {
    let d = Dialog::new(parent.as_ref(), &f.title, f.width);
    let stack = gtk::Stack::new();
    stack.set_hhomogeneous(false);
    stack.set_vhomogeneous(false);
    let form_page = util::vbox(12);
    let form_err = util::vbox(0);
    if let Some(w) = &f.form {
        form_page.append(w);
    }
    form_page.append(&form_err);
    let preview_page = util::vbox(10);
    let done_page = util::vbox(12);
    stack.add_named(&form_page, Some("form"));
    stack.add_named(&preview_page, Some("preview"));
    stack.add_named(&done_page, Some("done"));
    d.content.append(&stack);
    let has_form = f.form.is_some();
    let mut step = if has_form { "form" } else { "preview" };
    let mut preview: Option<PreviewData> = None;
    if !has_form {
        let sp = util::vbox(8);
        sp.append(&util::spinner());
        sp.append(&util::muted_line(&tr("common.loading")));
        preview_page.append(&sp);
        stack.set_visible_child_name("preview");
        d.window.present();
        match (f.preview)().await {
            Ok(p) => {
                render_preview(&preview_page, &f, &p, None);
                preview = Some(p);
            }
            Err(e) => render_preview(&preview_page, &f, &PreviewData { statements: vec![], warnings: vec![], atomic: true }, Some(&e)),
        }
    }
    loop {
        util::clear_box(&d.footer);
        util::clear_box(&d.footer_start);
        match step {
            "form" => {
                d.add_button(&tr("common.cancel"), "cancel", "");
                let b = d.add_button(&tr("dbusers.previewSql"), "preview", "primary");
                d.set_default(&b);
            }
            "preview" => {
                if has_form {
                    let back = util::button(Some("chevron-left"), &tr("common.back"));
                    back.add_css_class("flat");
                    let dw = Rc::downgrade(&d);
                    back.connect_clicked(move |_| {
                        if let Some(d) = dw.upgrade() {
                            d.respond("back");
                        }
                    });
                    d.footer_start.append(&back);
                }
                d.add_button(&tr("common.cancel"), "cancel", "");
                if f.can_exec && preview.as_ref().map(|p| !p.statements.is_empty()).unwrap_or(false) {
                    let b = d.add_button(&tr("dbusers.execute"), "execute", if f.danger || f.prod_name.is_some() { "danger" } else { "primary" });
                    d.set_default(&b);
                }
            }
            _ => {
                let b = d.add_button(&tr("common.done"), "done", "primary");
                d.set_default(&b);
                // 焦点放在「完成」上（否则可选中的账号文字拿到焦点会被整段选中）
                b.grab_focus();
            }
        }
        stack.set_visible_child_name(step);
        let r = d.run().await;
        match (step, r.as_deref()) {
            (_, None) | (_, Some("cancel")) | ("done", _) => break,
            ("form", Some("preview")) => {
                util::clear_box(&form_err);
                if let Some(e) = (f.validate)() {
                    form_err.append(&util::message_box("error", &e));
                    continue;
                }
                set_buttons_sensitive(&d, false);
                let r = (f.preview)().await;
                set_buttons_sensitive(&d, true);
                match r {
                    Ok(p) => {
                        render_preview(&preview_page, &f, &p, None);
                        preview = Some(p);
                        step = "preview";
                    }
                    Err(e) => form_err.append(&util::message_box("error", &e)),
                }
            }
            ("preview", Some("back")) => step = "form",
            ("preview", Some("execute")) => {
                if let Some(name) = &f.prod_name {
                    if !dialogs::confirm(Some(&d.window), &tr("dbusers.prodTitle"), &trf!("dbusers.prodHint", name = name), &tr("dbusers.execute"), true).await {
                        continue;
                    }
                }
                set_buttons_sensitive(&d, false);
                let r = (f.execute)().await;
                set_buttons_sensitive(&d, true);
                match r {
                    Ok(ExecResult::Close) => break,
                    Ok(ExecResult::Done(w)) => {
                        util::clear_box(&done_page);
                        done_page.append(&w);
                        step = "done";
                    }
                    Err(e) => {
                        if let Some(p) = &preview {
                            render_preview(&preview_page, &f, p, Some(&e));
                        }
                    }
                }
            }
            _ => {}
        }
    }
    d.close();
    // 等对话框真正销毁后再回到页面（避免焦点落回已销毁的窗口）
    glib::timeout_future(std::time::Duration::from_millis(10)).await;
}

/// 完成页（新建账号）：账号与口令（只显示这一次），都可以复制。
pub fn created_page(account: &str, password: &str) -> gtk::Widget {
    let bx = util::vbox(10);
    let ok = note_line("success", &tr("dbusers.createdHint"), "");
    if let Some(i) = ok.first_child() {
        i.add_css_class("lemi-success");
    }
    bx.append(&ok);
    for (label, value) in [(tr("dbusers.account"), account.to_string()), (tr("dbusers.password"), password.to_string())] {
        let l = util::label(&label);
        l.add_css_class("lemi-form-label");
        l.set_margin_top(4);
        bx.append(&l);
        let row = util::hbox(6);
        row.add_css_class("lemi-hintbox");
        let v = util::label(&value);
        v.add_css_class("lemi-mono");
        v.set_selectable(true);
        v.set_can_focus(false);
        v.set_hexpand(true);
        v.set_wrap(true);
        v.set_wrap_mode(gtk::pango::WrapMode::Char);
        v.set_max_width_chars(48);
        row.append(&v);
        let c = util::icon_button("copy", &tr("common.copy"));
        let value2 = value.clone();
        c.connect_clicked(move |_| {
            util::copy_text(&value2);
            util::toast_info(&tr("common.copied"));
        });
        row.append(&c);
        bx.append(&row);
    }
    bx.upcast()
}
