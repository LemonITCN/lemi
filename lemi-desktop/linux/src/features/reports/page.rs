//! 报告标签（网页版 ReportTab.vue）：阅读（图表、表格、图按保存时的快照显示）、编辑（Markdown 源码 + 预览，
//! 插入引用块，未保存改动显示圆点、关闭前确认），公开链接，导出 HTML / PDF / Markdown、打印，删除。

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};
use std::time::Duration;

use gtk::prelude::*;
use gtk::{gio, glib};
use serde_json::{json, Value};
use sourceview5::prelude::*;

use super::clamp::Clamp;
use crate::app::theme;
use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::{icons, tr};
use crate::trf;
use crate::widgets::markdown::MarkdownView;
use crate::widgets::{dialogs, util};

pub struct ReportPage {
    me: RefCell<Weak<ReportPage>>,
    root: gtk::Box,
    server: String,
    id: String,
    title: RefCell<String>,
    report: RefCell<Option<Value>>,
    editing: Cell<bool>,
    saving: Cell<bool>,
    /// 加载完成后直接进入编辑（新建的空报告）
    edit_pending: Cell<bool>,
    /// 往编辑器里填内容时不算改动
    filling: Cell<bool>,
    read_bar: gtk::Box,
    edit_bar: gtk::Box,
    bar_title: gtk::Label,
    shared_badge: gtk::Box,
    missing_badge: gtk::Label,
    edit_btn: gtk::Button,
    share_btn: gtk::Button,
    export_btn: gtk::MenuButton,
    title_entry: gtk::Entry,
    save_btn: gtk::Button,
    stack: gtk::Stack,
    error_box: gtk::Box,
    doc_title: gtk::Label,
    doc_meta: gtk::Label,
    doc_md: Rc<MarkdownView>,
    doc_empty: gtk::Box,
    read_sw: gtk::ScrolledWindow,
    buffer: sourceview5::Buffer,
    view: sourceview5::View,
    preview: Rc<MarkdownView>,
    paned: gtk::Paned,
    edit_left: gtk::ScrolledWindow,
    edit_right: gtk::ScrolledWindow,
    layout: Rc<util::Segmented>,
    preview_snapshot: RefCell<Value>,
    preview_timer: RefCell<Option<glib::SourceId>>,
    sub: Cell<u64>,
    group: gio::SimpleActionGroup,
}

/// 打开（或切到）报告标签；`edit` 为真时加载完直接进入编辑。
pub fn open(server: &str, id: &str, title: &str, edit: bool) {
    let Some(wb) = crate::app::workbench() else { return };
    let key = format!("report:{server}:{id}");
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        if edit {
            if let Some(p) = ex.page.as_any().downcast_ref::<ReportPage>().and_then(|p| p.me()) {
                p.request_edit();
            }
        }
        return;
    }
    let page = ReportPage::new(server, id, title, edit);
    wb.open(&key, page, false, true);
}

/// 找到已打开的报告标签（自测与侧栏用）。
pub fn find(server: &str, id: &str) -> Option<Rc<ReportPage>> {
    let wb = crate::app::workbench()?;
    let ex = wb.find_key(&format!("report:{server}:{id}"))?;
    ex.page.as_any().downcast_ref::<ReportPage>().and_then(|p| p.me())
}

/// 删除报告（确认后），关掉它的标签。
pub async fn delete_report(parent: Option<&gtk::Window>, server: &str, id: &str, title: &str) -> bool {
    if !dialogs::confirm(parent, &tr("reports.deleteTitle"), &trf!("reports.deleteConfirm", name = title), &tr("common.delete"), true).await {
        return false;
    }
    match api::del(server, &format!("/reports/{}", api::enc(id))).await {
        Ok(_) => {
            if let Some(wb) = crate::app::workbench() {
                if let Some(ex) = wb.find_key(&format!("report:{server}:{id}")) {
                    wb.remove(&ex.id);
                }
            }
            super::notify_changed(server, "");
            true
        }
        Err(e) => {
            util::toast_error(&e.text());
            false
        }
    }
}

fn flat_button(icon: &str, label: &str) -> gtk::Button {
    let b = util::button(Some(icon), label);
    b.add_css_class("flat");
    b
}

impl ReportPage {
    fn new(server: &str, id: &str, title: &str, edit: bool) -> Rc<Self> {
        let root = util::vbox(0);

        // ---------- 工具栏 ----------
        let bar = util::hbox(4);
        bar.add_css_class("lemi-toolbar");
        let read_bar = util::hbox(6);
        read_bar.set_hexpand(true);
        let ic = icons::image("report", 15);
        ic.set_margin_start(4);
        read_bar.append(&ic);
        let bar_title = util::label(title);
        bar_title.add_css_class("lemi-heading");
        util::ellipsize(&bar_title);
        read_bar.append(&bar_title);
        let shared_badge = util::hbox(3);
        shared_badge.add_css_class("lemi-badge");
        shared_badge.add_css_class("accent");
        shared_badge.set_valign(gtk::Align::Center);
        shared_badge.append(&icons::image("link", 11));
        shared_badge.append(&gtk::Label::new(Some(&tr("reports.shared"))));
        shared_badge.set_visible(false);
        read_bar.append(&shared_badge);
        let missing_badge = util::badge("", "warning");
        missing_badge.set_visible(false);
        read_bar.append(&missing_badge);
        read_bar.append(&util::spacer());
        let edit_btn = flat_button("edit", &tr("common.edit"));
        let share_btn = flat_button("share", &tr("reports.share"));
        let export_btn = gtk::MenuButton::new();
        export_btn.set_has_frame(false);
        {
            let b = util::hbox(6);
            b.append(&icons::image("download", 16));
            b.append(&gtk::Label::new(Some(&tr("reports.export"))));
            export_btn.set_child(Some(&b));
        }
        let export_menu = gio::Menu::new();
        let s1 = gio::Menu::new();
        s1.append(Some(&tr("reports.exportHTML")), Some("report.export-html"));
        s1.append(Some(&tr("linux.reports.exportPdf")), Some("report.export-pdf"));
        s1.append(Some(&tr("reports.exportMD")), Some("report.export-md"));
        export_menu.append_section(None, &s1);
        let s2 = gio::Menu::new();
        s2.append(Some(&tr("linux.reports.print")), Some("report.print"));
        export_menu.append_section(None, &s2);
        export_btn.set_menu_model(Some(&export_menu));
        export_btn.set_tooltip_text(Some(&tr("reports.export")));
        let more_btn = gtk::MenuButton::new();
        more_btn.set_has_frame(false);
        more_btn.set_child(Some(&icons::image("more", 16)));
        more_btn.set_tooltip_text(Some(&tr("common.more")));
        let more_menu = gio::Menu::new();
        let m1 = gio::Menu::new();
        m1.append(Some(&tr("common.refresh")), Some("report.refresh"));
        more_menu.append_section(None, &m1);
        let m2 = gio::Menu::new();
        m2.append(Some(&tr("common.delete")), Some("report.delete"));
        more_menu.append_section(None, &m2);
        more_btn.set_menu_model(Some(&more_menu));
        read_bar.append(&edit_btn);
        read_bar.append(&share_btn);
        read_bar.append(&export_btn);
        read_bar.append(&more_btn);
        bar.append(&read_bar);

        let edit_bar = util::hbox(6);
        edit_bar.set_hexpand(true);
        let title_entry = util::entry("", &tr("reports.titleLabel"));
        title_entry.set_hexpand(true);
        title_entry.set_max_width_chars(60);
        title_entry.set_width_chars(24);
        edit_bar.append(&title_entry);
        let insert_btn = gtk::MenuButton::new();
        insert_btn.set_has_frame(false);
        {
            let b = util::hbox(6);
            b.append(&icons::image("plus", 16));
            b.append(&gtk::Label::new(Some(&tr("linux.reports.insert"))));
            insert_btn.set_child(Some(&b));
        }
        let ins_menu = gio::Menu::new();
        let i1 = gio::Menu::new();
        i1.append(Some(&tr("linux.reports.insertChart")), Some("report.insert-chart"));
        i1.append(Some(&tr("linux.reports.insertTable")), Some("report.insert-table"));
        i1.append(Some(&tr("linux.reports.insertDiagram")), Some("report.insert-diagram"));
        ins_menu.append_section(None, &i1);
        let i2 = gio::Menu::new();
        i2.append(Some(&tr("linux.reports.insertMermaid")), Some("report.insert-mermaid"));
        ins_menu.append_section(None, &i2);
        insert_btn.set_menu_model(Some(&ins_menu));
        insert_btn.set_tooltip_text(Some(&tr("linux.reports.insertTip")));
        edit_bar.append(&insert_btn);
        let layout = util::Segmented::new(
            &[("split", &tr("linux.reports.view.split")), ("source", &tr("linux.reports.view.source")), ("preview", &tr("linux.reports.view.preview"))],
            "split",
        );
        layout.widget.set_valign(gtk::Align::Center);
        edit_bar.append(&layout.widget);
        edit_bar.append(&util::info_tip(&tr("reports.syntaxHint")));
        let cancel_btn = gtk::Button::with_label(&tr("common.cancel"));
        cancel_btn.add_css_class("flat");
        let save_btn = util::primary(&tr("common.save"));
        edit_bar.append(&cancel_btn);
        edit_bar.append(&save_btn);
        edit_bar.set_visible(false);
        bar.append(&edit_bar);
        root.append(&bar);

        // ---------- 阅读 ----------
        let doc = util::vbox(0);
        doc.set_margin_top(28);
        doc.set_margin_bottom(56);
        let doc_title = gtk::Label::new(None);
        doc_title.set_xalign(0.0);
        doc_title.set_wrap(true);
        doc_title.set_wrap_mode(gtk::pango::WrapMode::WordChar);
        doc_title.set_selectable(true);
        doc_title.set_can_focus(false);
        doc.append(&doc_title);
        let doc_meta = util::label("");
        doc_meta.add_css_class("lemi-muted");
        doc_meta.add_css_class("lemi-small");
        doc_meta.set_margin_top(4);
        doc_meta.set_margin_bottom(22);
        doc.append(&doc_meta);
        let doc_md = MarkdownView::new(server);
        doc_md.root.set_spacing(10);
        doc.append(&doc_md.root);
        let doc_empty = util::vbox(10);
        doc_empty.set_margin_top(30);
        doc.append(&doc_empty);
        let read_sw = gtk::ScrolledWindow::new();
        read_sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        read_sw.set_child(Some(&Clamp::new(&doc, 860, 32)));
        read_sw.add_css_class("view");
        read_sw.set_vexpand(true);

        // ---------- 编辑 ----------
        let buffer = sourceview5::Buffer::new(None);
        if let Some(l) = sourceview5::LanguageManager::default().language("markdown") {
            buffer.set_language(Some(&l));
        }
        buffer.set_highlight_syntax(true);
        let view = sourceview5::View::with_buffer(&buffer);
        view.set_monospace(true);
        view.set_wrap_mode(gtk::WrapMode::WordChar);
        view.set_top_margin(16);
        view.set_bottom_margin(40);
        view.set_left_margin(20);
        view.set_right_margin(20);
        view.set_tab_width(2);
        view.set_insert_spaces_instead_of_tabs(true);
        view.set_auto_indent(true);
        view.set_show_line_numbers(false);
        view.add_css_class("lemi-editor");
        let edit_left = gtk::ScrolledWindow::new();
        edit_left.set_hscrollbar_policy(gtk::PolicyType::Never);
        edit_left.set_child(Some(&view));
        edit_left.set_size_request(240, -1);
        let preview = MarkdownView::new(server);
        preview.root.set_spacing(10);
        let pbox = util::vbox(0);
        pbox.set_margin_top(18);
        pbox.set_margin_bottom(40);
        pbox.append(&preview.root);
        let edit_right = gtk::ScrolledWindow::new();
        edit_right.set_hscrollbar_policy(gtk::PolicyType::Never);
        edit_right.set_child(Some(&Clamp::new(&pbox, 760, 22)));
        edit_right.set_size_request(240, -1);
        let paned = gtk::Paned::new(gtk::Orientation::Horizontal);
        paned.set_start_child(Some(&edit_left));
        paned.set_end_child(Some(&edit_right));
        paned.set_shrink_start_child(false);
        paned.set_shrink_end_child(false);
        paned.set_wide_handle(false);
        paned.set_vexpand(true);

        let error_box = util::vbox(0);
        let stack = gtk::Stack::new();
        stack.set_vhomogeneous(false);
        stack.add_named(&util::spinner(), Some("loading"));
        stack.add_named(&error_box, Some("error"));
        stack.add_named(&read_sw, Some("read"));
        stack.add_named(&paned, Some("edit"));
        stack.set_visible_child_name("loading");
        stack.set_vexpand(true);
        root.append(&stack);

        let group = gio::SimpleActionGroup::new();
        root.insert_action_group("report", Some(&group));

        let p = Rc::new(ReportPage {
            me: RefCell::new(Weak::new()),
            root,
            server: server.to_string(),
            id: id.to_string(),
            title: RefCell::new(if title.is_empty() { id.to_string() } else { title.to_string() }),
            report: RefCell::new(None),
            editing: Cell::new(false),
            saving: Cell::new(false),
            edit_pending: Cell::new(edit),
            filling: Cell::new(false),
            read_bar,
            edit_bar,
            bar_title,
            shared_badge,
            missing_badge,
            edit_btn,
            share_btn,
            export_btn,
            title_entry,
            save_btn,
            stack,
            error_box,
            doc_title,
            doc_meta,
            doc_md,
            doc_empty,
            read_sw,
            buffer,
            view,
            preview,
            paned,
            edit_left,
            edit_right,
            layout,
            preview_snapshot: RefCell::new(json!({})),
            preview_timer: RefCell::new(None),
            sub: Cell::new(0),
            group,
        });
        p.me.replace(Rc::downgrade(&p));
        p.wire(&cancel_btn);
        p.apply_style();
        p.load();
        p
    }

    pub(crate) fn me(&self) -> Option<Rc<ReportPage>> {
        self.me.borrow().upgrade()
    }

    pub fn report_id(&self) -> &str {
        &self.id
    }

    /// 当前加载的报告（`GET /reports/{id}` 的 report）。
    pub fn report(&self) -> Option<Value> {
        self.report.borrow().clone()
    }

    pub fn is_editing(&self) -> bool {
        self.editing.get()
    }

    /// 阅读视图里的 Markdown（自测检查渲染结果用）。
    pub fn doc_view(&self) -> Rc<MarkdownView> {
        self.doc_md.clone()
    }

    pub fn read_scroller(&self) -> gtk::ScrolledWindow {
        self.read_sw.clone()
    }

    fn wire(self: &Rc<Self>, cancel_btn: &gtk::Button) {
        let add = |name: &str, f: Box<dyn Fn(&Rc<ReportPage>)>| {
            let a = gio::SimpleAction::new(name, None);
            let w = Rc::downgrade(self);
            a.connect_activate(move |_, _| {
                if let Some(p) = w.upgrade() {
                    f(&p);
                }
            });
            self.group.add_action(&a);
        };
        add("export-html", Box::new(|p| p.export("html")));
        add("export-pdf", Box::new(|p| p.export("pdf")));
        add("export-md", Box::new(|p| p.export("md")));
        add("print", Box::new(|p| p.export("print")));
        add("refresh", Box::new(|p| p.load()));
        add("delete", Box::new(|p| p.delete()));
        add("insert-chart", Box::new(|p| p.insert("chart")));
        add("insert-table", Box::new(|p| p.insert("table")));
        add("insert-diagram", Box::new(|p| p.insert("diagram")));
        add("insert-mermaid", Box::new(|p| p.insert_text(&format!("```mermaid\n{}\n```", tr("linux.reports.mermaidTemplate")))));

        let w = Rc::downgrade(self);
        self.edit_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.start_edit();
            }
        });
        let w = Rc::downgrade(self);
        self.share_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.open_share();
            }
        });
        let w = Rc::downgrade(self);
        cancel_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.cancel_edit();
            }
        });
        let w = Rc::downgrade(self);
        self.save_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.save();
            }
        });
        let w = Rc::downgrade(self);
        self.buffer.connect_changed(move |_| {
            let Some(p) = w.upgrade() else { return };
            if p.filling.get() {
                return;
            }
            crate::app::refresh_tabs();
            p.schedule_preview();
        });
        let w = Rc::downgrade(self);
        self.title_entry.connect_changed(move |_| {
            if let Some(p) = w.upgrade() {
                if !p.filling.get() {
                    crate::app::refresh_tabs();
                }
            }
        });
        let w = Rc::downgrade(self);
        self.title_entry.connect_activate(move |_| {
            if let Some(p) = w.upgrade() {
                p.view.grab_focus();
            }
        });
        let w = Rc::downgrade(self);
        self.layout.connect_changed(move |v| {
            if let Some(p) = w.upgrade() {
                p.apply_layout(v);
            }
        });
        // 别处改了这份报告（侧栏改名、别的入口保存）：没在编辑时重新加载
        let w = Rc::downgrade(self);
        let sub = super::on_changed(move |server, id| {
            let Some(p) = w.upgrade() else { return };
            if server == p.server && id == p.id && !p.editing.get() {
                p.load();
            }
        });
        self.sub.set(sub);
        let w = Rc::downgrade(self);
        theme::on_change(move || {
            let Some(p) = w.upgrade() else { return false };
            p.apply_style();
            true
        });
    }

    fn apply_style(&self) {
        let mgr = sourceview5::StyleSchemeManager::default();
        let id = if theme::is_dark() { "Adwaita-dark" } else { "Adwaita" };
        if let Some(s) = mgr.scheme(id).or_else(|| mgr.scheme(if theme::is_dark() { "classic-dark" } else { "classic" })) {
            self.buffer.set_style_scheme(Some(&s));
        }
    }

    // ---------- 加载与显示 ----------

    pub fn load(&self) {
        let w = self.me.borrow().clone();
        let (server, id) = (self.server.clone(), self.id.clone());
        glib::spawn_future_local(async move {
            let r = api::get(&server, &format!("/reports/{}", api::enc(&id))).await;
            let Some(p) = w.upgrade() else { return };
            match r {
                Ok(v) => {
                    let rp = v.get("report").cloned().unwrap_or(Value::Null);
                    p.title.replace(api::s(&rp, "title").to_string());
                    p.report.replace(Some(rp));
                    p.render_read();
                    if !p.editing.get() {
                        p.stack.set_visible_child_name("read");
                    }
                    crate::app::refresh_tabs();
                    if p.edit_pending.replace(false) {
                        p.start_edit();
                    }
                }
                Err(e) => {
                    if p.report.borrow().is_none() {
                        util::clear_box(&p.error_box);
                        let es = util::empty_state("warning", &tr("linux.reports.loadFailed"), &e.text());
                        p.error_box.append(&es);
                        p.stack.set_visible_child_name("error");
                    } else {
                        util::toast_error(&e.text());
                    }
                }
            }
        });
    }

    /// 已打开的标签被要求进入编辑（报告还在加载时等加载完）。
    fn request_edit(&self) {
        if self.report.borrow().is_some() {
            self.start_edit();
        } else {
            self.edit_pending.set(true);
        }
    }

    fn render_read(&self) {
        let Some(rp) = self.report.borrow().clone() else { return };
        let title = api::s(&rp, "title").to_string();
        self.bar_title.set_text(&title);
        self.bar_title.set_tooltip_text(Some(&title));
        self.doc_title.set_markup(&format!("<span size=\"xx-large\" weight=\"bold\">{}</span>", glib::markup_escape_text(&title)));
        self.doc_meta.set_text(&trf!("reports.updatedAt", t = util::format_time(api::i(&rp, "updated_at"))));
        let snapshot = rp.get("snapshot").cloned().filter(|s| s.is_object()).unwrap_or_else(|| json!({}));
        let missing = api::arr(&snapshot, "missing").len();
        self.missing_badge.set_text(&trf!("reports.missingN", n = missing));
        self.missing_badge.set_visible(missing > 0);
        self.shared_badge.set_visible(rp.get("share").map(|s| !s.is_null()).unwrap_or(false));
        self.doc_md.set_snapshot(Some(snapshot));
        let body = api::s(&rp, "body").to_string();
        util::clear_box(&self.doc_empty);
        if body.trim().is_empty() {
            self.doc_md.set_text("", false);
            self.doc_md.root.set_visible(false);
            let hint = util::muted(&tr("reports.emptyBody"));
            hint.set_halign(gtk::Align::Start);
            self.doc_empty.append(&hint);
            if self.can_edit() {
                let b = util::button(Some("edit"), &tr("common.edit"));
                b.set_halign(gtk::Align::Start);
                let w = self.me.borrow().clone();
                b.connect_clicked(move |_| {
                    if let Some(p) = w.upgrade() {
                        p.start_edit();
                    }
                });
                self.doc_empty.append(&b);
            }
            self.doc_empty.set_visible(true);
        } else {
            self.doc_md.root.set_visible(true);
            self.doc_empty.set_visible(false);
            self.doc_md.set_text(&body, false);
        }
        let manage = super::can_manage(&self.server, &rp);
        self.edit_btn.set_visible(self.can_edit());
        self.share_btn.set_visible(manage);
        if let Some(a) = self.group.lookup_action("delete").and_downcast::<gio::SimpleAction>() {
            a.set_enabled(manage);
        }
    }

    fn workspace_id(&self) -> String {
        self.report.borrow().as_ref().map(|r| api::s(r, "workspace_id").to_string()).unwrap_or_default()
    }

    fn can_edit(&self) -> bool {
        super::ws_rank(&self.server, &self.workspace_id()) >= 2
    }

    // ---------- 编辑 ----------

    pub fn start_edit(&self) {
        let Some(rp) = self.report.borrow().clone() else { return };
        if self.editing.get() {
            return;
        }
        self.filling.set(true);
        self.title_entry.set_text(api::s(&rp, "title"));
        self.buffer.set_text(api::s(&rp, "body"));
        self.buffer.place_cursor(&self.buffer.start_iter());
        self.filling.set(false);
        let snap = rp.get("snapshot").cloned().filter(|s| s.is_object()).unwrap_or_else(|| json!({}));
        self.preview_snapshot.replace(snap.clone());
        self.preview.set_snapshot(Some(snap));
        self.preview.set_text(api::s(&rp, "body"), false);
        self.editing.set(true);
        self.read_bar.set_visible(false);
        self.edit_bar.set_visible(true);
        self.stack.set_visible_child_name("edit");
        self.apply_layout(&self.layout.value());
        // 分栏默认对半
        let paned = self.paned.clone();
        glib::idle_add_local_once(move || {
            let w = paned.width();
            if w > 0 {
                paned.set_position(w / 2);
            }
        });
        self.view.grab_focus();
        crate::app::refresh_tabs();
    }

    fn apply_layout(&self, v: &str) {
        self.edit_left.set_visible(v != "preview");
        self.edit_right.set_visible(v != "source");
        if v == "split" {
            let w = self.paned.width();
            if w > 0 {
                self.paned.set_position(w / 2);
            }
        }
    }

    fn end_edit(&self) {
        self.editing.set(false);
        if let Some(id) = self.preview_timer.borrow_mut().take() {
            id.remove();
        }
        self.edit_bar.set_visible(false);
        self.read_bar.set_visible(true);
        self.stack.set_visible_child_name("read");
        crate::app::refresh_tabs();
    }

    /// 退出编辑（有改动时先确认放弃）。
    pub fn cancel_edit(&self) {
        if !self.dirty() {
            self.end_edit();
            return;
        }
        let w = self.me.borrow().clone();
        let parent = util::root_window(&self.root);
        glib::spawn_future_local(async move {
            if dialogs::confirm(parent.as_ref(), &tr("reports.discardTitle"), &tr("reports.discardConfirm"), &tr("reports.discard"), true).await {
                if let Some(p) = w.upgrade() {
                    p.end_edit();
                }
            }
        });
    }

    fn body_text(&self) -> String {
        self.buffer.text(&self.buffer.start_iter(), &self.buffer.end_iter(), false).to_string()
    }

    fn schedule_preview(&self) {
        if let Some(id) = self.preview_timer.borrow_mut().take() {
            id.remove();
        }
        let w = self.me.borrow().clone();
        let id = glib::timeout_add_local_once(Duration::from_millis(250), move || {
            if let Some(p) = w.upgrade() {
                p.preview_timer.borrow_mut().take();
                p.preview.set_text(&p.body_text(), false);
            }
        });
        self.preview_timer.replace(Some(id));
    }

    /// 保存：服务端重做引用块快照；有警告（引用不到的块）时提示。
    pub fn save(&self) {
        if !self.editing.get() || self.saving.get() {
            return;
        }
        self.saving.set(true);
        self.save_btn.set_sensitive(false);
        let body = json!({"title": self.title_entry.text().trim(), "body": self.body_text()});
        let w = self.me.borrow().clone();
        let (server, id) = (self.server.clone(), self.id.clone());
        glib::spawn_future_local(async move {
            let r = api::put(&server, &format!("/reports/{}", api::enc(&id)), body).await;
            let Some(p) = w.upgrade() else { return };
            p.saving.set(false);
            p.save_btn.set_sensitive(true);
            match r {
                Ok(v) => {
                    let rp = v.get("report").cloned().unwrap_or(Value::Null);
                    p.title.replace(api::s(&rp, "title").to_string());
                    p.report.replace(Some(rp));
                    p.render_read();
                    p.end_edit();
                    let warns: Vec<String> = api::arr(&v, "warnings").iter().filter_map(|x| x.as_str().map(String::from)).collect();
                    if warns.is_empty() {
                        util::toast_ok(&tr("common.saved"));
                    } else {
                        util::toast_info(&warns.join("；"));
                    }
                    super::notify_changed(&server, "");
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 在光标处插入一段（单独成行）。
    fn insert_text(&self, text: &str) {
        if !self.editing.get() {
            return;
        }
        let b = &self.buffer;
        let mut it = b.iter_at_mark(&b.get_insert());
        // 光标在一行中间时插到这一行之后；引用块前后与正文各空一行
        if !it.starts_line() && !it.ends_line() {
            it.forward_to_line_end();
        }
        let mut s = String::new();
        if !it.starts_line() {
            s.push_str("\n\n");
        } else if it.line() > 0 {
            let mut prev = it;
            prev.backward_line();
            if !b.text(&prev, &it, false).trim().is_empty() {
                s.push('\n');
            }
        }
        s.push_str(text);
        s.push('\n');
        if !it.is_end() {
            let mut eol = it;
            if !eol.ends_line() {
                eol.forward_to_line_end();
            }
            if !b.text(&it, &eol, false).trim().is_empty() {
                s.push('\n');
            }
        }
        b.begin_user_action();
        b.insert(&mut it, &s);
        b.end_user_action();
        b.place_cursor(&it);
        self.view.scroll_mark_onscreen(&b.get_insert());
        self.view.grab_focus();
    }

    /// 从本空间的图表 / 查询结果 / 图里选一个插入（同时把它的数据放进预览快照，保存前也能看到）。
    fn insert(&self, kind: &str) {
        let w = self.me.borrow().clone();
        let parent = util::root_window(&self.root);
        let (server, ws) = (self.server.clone(), self.workspace_id());
        let kind = kind.to_string();
        let snapshot = self.preview_snapshot.borrow().clone();
        glib::spawn_future_local(async move {
            let Some(pick) = super::insert::run(parent.as_ref(), &server, &ws, &kind, &snapshot).await else { return };
            let Some(p) = w.upgrade() else { return };
            let text = if pick.caption.trim().is_empty() {
                format!("```lemi-{} {}```", pick.kind, pick.id)
            } else {
                format!("```lemi-{} {}\n{}\n```", pick.kind, pick.id, pick.caption.trim())
            };
            if let Some(data) = pick.data {
                let key = match pick.kind.as_str() {
                    "chart" => "charts",
                    "table" => "tables",
                    _ => "diagrams",
                };
                let mut snap = p.preview_snapshot.borrow().clone();
                if !snap.is_object() {
                    snap = json!({});
                }
                if !snap.get(key).map(Value::is_object).unwrap_or(false) {
                    snap[key] = json!({});
                }
                snap[key][&pick.id] = data;
                p.preview_snapshot.replace(snap.clone());
                p.preview.set_snapshot(Some(snap));
            }
            p.insert_text(&text);
        });
    }

    // ---------- 分享、导出、删除 ----------

    fn open_share(&self) {
        let Some(rp) = self.report.borrow().clone() else { return };
        let parent = util::root_window(&self.root);
        let server = self.server.clone();
        glib::spawn_future_local(async move {
            super::share::run(parent.as_ref(), &server, &rp).await;
        });
    }

    fn export(&self, kind: &str) {
        let Some(rp) = self.report.borrow().clone() else { return };
        let parent = util::root_window(&self.root);
        let server = self.server.clone();
        let kind = kind.to_string();
        let btn = self.export_btn.clone();
        glib::spawn_future_local(async move {
            btn.set_sensitive(false);
            super::export::run(parent.as_ref(), &server, &rp, &kind).await;
            btn.set_sensitive(true);
        });
    }

    fn delete(&self) {
        let parent = util::root_window(&self.root);
        let (server, id, title) = (self.server.clone(), self.id.clone(), self.title.borrow().clone());
        glib::spawn_future_local(async move {
            delete_report(parent.as_ref(), &server, &id, &title).await;
        });
    }
}

impl TabPage for ReportPage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "report"
    }
    fn title(&self) -> String {
        self.title.borrow().clone()
    }
    fn icon(&self) -> &'static str {
        "report"
    }
    fn server(&self) -> String {
        self.server.clone()
    }
    fn dirty(&self) -> bool {
        if !self.editing.get() {
            return false;
        }
        let Some(rp) = self.report.borrow().clone() else { return false };
        self.title_entry.text().as_str() != api::s(&rp, "title") || self.body_text() != api::s(&rp, "body")
    }
    fn busy_reason(&self) -> Option<String> {
        if self.saving.get() {
            Some(tr("linux.reports.saving"))
        } else {
            None
        }
    }
    fn on_close(&self) {
        super::off_changed(self.sub.get());
        if let Some(id) = self.preview_timer.borrow_mut().take() {
            id.remove();
        }
    }
    fn shortcut(&self, name: &str) -> bool {
        match name {
            "save" if self.editing.get() => {
                self.save();
                true
            }
            "refresh" if !self.editing.get() => {
                self.load();
                true
            }
            _ => false,
        }
    }
    fn persist(&self) -> Value {
        json!({"kind": "report", "server": self.server, "id": self.id, "title": self.title.borrow().clone()})
    }
    fn read_state(&self, _max_rows: usize) -> Value {
        json!({"kind": "report", "title": self.title(), "report_id": self.id, "editing": self.editing.get()})
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}
