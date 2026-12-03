//! MongoDB 集合的结构页（网页版 drivers/mongodb/StructurePage.vue，替换通用的只读结构标签）：
//! 字段（抽样推断的类型分布）、索引、校验规则（级别与动作）、集合选项。改了以后先预览将执行的命令（POST /designer：
//! 服务端比对现状，只生成需要的 createIndex / dropIndex / collMod；spec 只放改了的部分，docs/drivers/mongodb.md §8），
//! 确认后执行；要删除索引时另外确认一次，生产库再确认一次。视图、GridFS 桶与只读连接只能查看。
//!
//! 索引在表格里只读显示，新增与修改在索引对话框里做（键按 JSON 原文保存，复合索引的键顺序有意义），删除先标记为「将删除」，
//! 可以撤回；这些都只是待执行的修改，预览命令时才发给服务端。CollectionInfo 按响应原文保序解析（net::fetch_tree），
//! 索引键的顺序与库里一致；发送设计器请求前检查索引键经过 serde_json 后顺序还在不在（net::order_survives），不在就不发，
//! 改为给出控制台里的等价语句，免得把复合索引按错误的顺序重建。

use std::cell::{Cell, RefCell};
use std::collections::HashSet;
use std::rc::{Rc, Weak};

use gtk::prelude::*;
use sourceview5::prelude::*;
use gtk::{glib, pango};
use serde_json::{json, Value};

use super::create::note;
use super::net;
use super::ojson::{self, JNode};
use crate::core::{api, icons, tr};
use crate::features::drivers::StructureCtx;
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

/// 索引对话框里编辑的内容（JSON 一律是原文）。
#[derive(Clone, Debug, Default, PartialEq)]
pub struct IxFields {
    pub name: String,
    pub keys: String,
    pub unique: bool,
    pub sparse: bool,
    pub hidden: bool,
    pub ttl: String,
    pub partial: String,
    pub collation: String,
    pub options: String,
}

/// 索引表的一行：orig 为库里现有的定义（新增的为 None），dropped 为标记了删除。
#[derive(Clone, Debug)]
struct IndexRow {
    id: u64,
    f: IxFields,
    orig: Option<IxFields>,
    dropped: bool,
}

impl IndexRow {
    fn is_id(&self) -> bool {
        self.f.name == "_id_"
    }

    fn modified(&self) -> bool {
        self.orig.as_ref().map(|o| *o != self.f).unwrap_or(false)
    }

    fn changed(&self) -> bool {
        self.orig.is_none() || self.dropped || self.modified()
    }
}

const LEVELS: [&str; 3] = ["strict", "moderate", "off"];
const ACTIONS: [&str; 3] = ["error", "warn", "errorAndLog"];

pub struct StructurePage {
    ctx: Rc<StructureCtx>,
    pub root: gtk::Box,
    info: RefCell<Option<JNode>>,
    rows: RefCell<Vec<IndexRow>>,
    seq: Cell<u64>,
    level: RefCell<String>,
    action: RefCell<String>,
    orig_validator: RefCell<String>,
    orig_level: RefCell<String>,
    orig_action: RefCell<String>,
    orig_options: RefCell<String>,
    section: RefCell<String>,
    loading: Cell<bool>,
    busy: Cell<bool>,
    dirty: Cell<bool>,
    initing: Cell<bool>,
    // 工具栏
    kind_badge: gtk::Label,
    unsaved: gtk::Label,
    spin: gtk::Spinner,
    edit_tools: gtk::Box,
    revert_btn: gtk::Button,
    preview_btn: gtk::Button,
    refresh_btn: gtk::Button,
    // 分区与统计
    subbar: gtk::Box,
    seg_holder: gtk::Box,
    stats_box: gtk::Box,
    // 表单错误
    notice: gtk::Box,
    notice_label: gtk::Label,
    notice_console: gtk::Button,
    // 内容
    stack: gtk::Stack,
    error_label: gtk::Label,
    fields_box: gtk::Box,
    idx_box: gtk::Box,
    level_dd: gtk::DropDown,
    action_dd: gtk::DropDown,
    validator_ed: Rc<SqlEditor>,
    options_edit: gtk::Box,
    options_ed: Rc<SqlEditor>,
    options_view: Rc<SqlEditor>,
    options_empty: gtk::Label,
    me: RefCell<Weak<StructurePage>>,
}

/// 对象树动作对应的分区（同网页版 SECTION_OF）。
fn map_section(s: &str) -> String {
    match s {
        "settings" => "options".into(),
        "" | "stats" | "mapping" | "design" => "fields".into(),
        other => other.into(),
    }
}

fn level_options() -> Vec<(String, String)> {
    LEVELS.iter().map(|l| (l.to_string(), format!("{l} · {}", tr(&format!("mongodb.st.levelOf.{l}"))))).collect()
}

fn action_options() -> Vec<(String, String)> {
    ACTIONS.iter().map(|a| (a.to_string(), format!("{a} · {}", tr(&format!("mongodb.st.actionOf.{a}"))))).collect()
}

impl StructurePage {
    /// 结构标签的内容（DriverUi.structure）：页面对象挂在外面一层容器上（页面只引用里面的控件，不成环），
    /// 标签关闭时一起释放。
    pub fn widget(ctx: Rc<StructureCtx>) -> gtk::Widget {
        let p = StructurePage::new(ctx, None);
        let holder = util::vbox(0);
        p.root.set_vexpand(true);
        p.root.set_hexpand(true);
        holder.append(&p.root);
        unsafe {
            holder.set_data("lemi-mongo-structure", p);
        }
        holder.upcast()
    }

    /// `preloaded`：CollectionInfo 的响应原文（自测用，不访问网络）。
    pub fn new(ctx: Rc<StructureCtx>, preloaded: Option<&str>) -> Rc<Self> {
        let root = util::vbox(0);
        if ctx.conn.is_prod() {
            root.add_css_class("lemi-prod-top");
        }

        // ---- 工具栏 ----
        let bar = util::hbox(6);
        bar.add_css_class("lemi-toolbar");
        let ic = icons::image("collection", 16);
        ic.add_css_class("lemi-muted");
        ic.set_margin_start(4);
        bar.append(&ic);
        let title = gtk::Label::new(Some(&ctx.table));
        title.add_css_class("lemi-bold");
        util::ellipsize(&title);
        bar.append(&title);
        let kind_badge = util::badge("", "");
        kind_badge.set_visible(false);
        bar.append(&kind_badge);
        let where_ = util::muted_line(&ctx.db);
        where_.add_css_class("lemi-small");
        bar.append(&where_);
        let unsaved = util::badge(&tr("designer.unsaved"), "warning");
        unsaved.set_visible(false);
        bar.append(&unsaved);
        let spin = util::spinner();
        spin.set_visible(false);
        bar.append(&spin);
        bar.append(&util::spacer());
        if ctx.conn.is_prod() {
            bar.append(&util::badge(&tr("explorer.env.prod"), "danger"));
        }
        let edit_tools = util::hbox(4);
        let revert_btn = util::icon_button("undo", &tr("designer.resetChanges"));
        let preview_btn = util::button(Some("code"), &tr("table.previewCmd"));
        edit_tools.append(&revert_btn);
        edit_tools.append(&preview_btn);
        edit_tools.append(&gtk::Separator::new(gtk::Orientation::Vertical));
        edit_tools.set_visible(false);
        bar.append(&edit_tools);
        let data_btn = util::icon_button("table", &tr("explorer.openData"));
        let console_btn = util::icon_button("terminal", &tr("explorer.newConsole"));
        let refresh_btn = util::icon_button("refresh", &tr("common.refresh"));
        bar.append(&data_btn);
        bar.append(&console_btn);
        bar.append(&refresh_btn);
        root.append(&bar);

        // ---- 分区与统计 ----
        let subbar = util::hbox(16);
        subbar.add_css_class("lemi-filterbar");
        let seg_holder = util::hbox(0);
        subbar.append(&seg_holder);
        subbar.append(&util::spacer());
        let stats_box = util::hbox(14);
        subbar.append(&stats_box);
        subbar.set_visible(false);
        root.append(&subbar);

        // ---- 表单错误（预览前的本地检查、服务端拒绝） ----
        let notice = util::hbox(8);
        notice.set_margin_top(10);
        notice.set_margin_start(16);
        notice.set_margin_end(16);
        let notice_label = util::message_box("error", "");
        notice_label.set_hexpand(true);
        notice.append(&notice_label);
        let notice_console = util::button(Some("terminal"), &tr("linux.mongo.st.toConsole"));
        notice_console.set_valign(gtk::Align::Center);
        notice_console.set_visible(false);
        notice.append(&notice_console);
        notice.set_visible(false);
        root.append(&notice);

        // ---- 内容 ----
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        stack.set_hexpand(true);
        stack.set_vhomogeneous(false);
        let loading = util::hbox(8);
        loading.set_halign(gtk::Align::Center);
        loading.set_valign(gtk::Align::Center);
        loading.append(&util::spinner());
        loading.append(&util::muted_line(&tr("common.loading")));
        stack.add_named(&loading, Some("loading"));
        let error_label = util::message_box("error", "");
        error_label.set_valign(gtk::Align::Start);
        util::margin(&error_label, 16);
        stack.add_named(&error_label, Some("error"));
        let scrolled = |child: &gtk::Box| {
            let sw = gtk::ScrolledWindow::new();
            sw.set_child(Some(child));
            sw.set_vexpand(true);
            sw
        };
        let fields_box = util::vbox(8);
        fields_box.set_margin_top(12);
        fields_box.set_margin_bottom(24);
        fields_box.set_margin_start(16);
        fields_box.set_margin_end(16);
        stack.add_named(&scrolled(&fields_box), Some("fields"));
        let idx_box = util::vbox(8);
        idx_box.set_margin_top(12);
        idx_box.set_margin_bottom(24);
        idx_box.set_margin_start(16);
        idx_box.set_margin_end(16);
        stack.add_named(&scrolled(&idx_box), Some("indexes"));

        // 校验规则：级别、动作 + JSON 编辑器
        let vpane = util::vbox(10);
        util::margin(&vpane, 14);
        vpane.set_margin_start(16);
        vpane.set_margin_end(16);
        let vrow = util::hbox(16);
        let level_dd = util::dropdown(&level_options(), "strict");
        let action_dd = util::dropdown(&action_options(), "error");
        for (label, dd) in [(tr("mongodb.st.level"), &level_dd), (tr("mongodb.st.action"), &action_dd)] {
            let col = util::vbox(4);
            let l = util::label(&label);
            l.add_css_class("lemi-form-label");
            col.append(&l);
            dd.set_size_request(260, -1);
            col.append(dd);
            vrow.append(&col);
        }
        vpane.append(&vrow);
        let validator_ed = SqlEditor::new("json", true);
        validator_ed.root.add_css_class("lemi-code-block");
        validator_ed.root.set_vexpand(true);
        vpane.append(&validator_ed.root);
        stack.add_named(&vpane, Some("validator"));

        // 集合选项：可改时是 JSON 编辑器（带说明），只读时是只读的 JSON
        let opane = util::vbox(8);
        util::margin(&opane, 14);
        opane.set_margin_start(16);
        opane.set_margin_end(16);
        let options_edit = util::vbox(8);
        options_edit.set_vexpand(true);
        let cap = util::hbox(2);
        let cl = util::label(&tr("mongodb.st.options"));
        cl.add_css_class("lemi-form-label");
        cap.append(&cl);
        cap.append(&util::info_tip(&tr("mongodb.st.optionsHint")));
        options_edit.append(&cap);
        let options_ed = SqlEditor::new("json", true);
        options_ed.root.add_css_class("lemi-code-block");
        options_ed.root.set_vexpand(true);
        options_edit.append(&options_ed.root);
        opane.append(&options_edit);
        let options_view = SqlEditor::new("json", false);
        options_view.view.set_highlight_current_line(false);
        options_view.view.set_cursor_visible(false);
        options_view.root.add_css_class("lemi-code-block");
        options_view.root.set_vexpand(true);
        opane.append(&options_view.root);
        let options_empty = util::muted_line(&tr("mongodb.st.noOptions"));
        opane.append(&options_empty);
        stack.add_named(&opane, Some("options"));
        stack.set_visible_child_name("loading");
        root.append(&stack);

        let section = map_section(&ctx.section.borrow());
        let p = Rc::new(StructurePage {
            ctx: ctx.clone(),
            root,
            info: RefCell::new(None),
            rows: RefCell::new(Vec::new()),
            seq: Cell::new(0),
            level: RefCell::new("strict".into()),
            action: RefCell::new("error".into()),
            orig_validator: RefCell::new(String::new()),
            orig_level: RefCell::new("strict".into()),
            orig_action: RefCell::new("error".into()),
            orig_options: RefCell::new(String::new()),
            section: RefCell::new(section),
            loading: Cell::new(false),
            busy: Cell::new(false),
            dirty: Cell::new(false),
            initing: Cell::new(false),
            kind_badge,
            unsaved,
            spin,
            edit_tools,
            revert_btn: revert_btn.clone(),
            preview_btn: preview_btn.clone(),
            refresh_btn: refresh_btn.clone(),
            subbar,
            seg_holder,
            stats_box,
            notice,
            notice_label,
            notice_console: notice_console.clone(),
            stack,
            error_label,
            fields_box,
            idx_box,
            level_dd: level_dd.clone(),
            action_dd: action_dd.clone(),
            validator_ed: validator_ed.clone(),
            options_edit,
            options_ed: options_ed.clone(),
            options_view,
            options_empty,
            me: RefCell::new(Weak::new()),
        });
        *p.me.borrow_mut() = Rc::downgrade(&p);

        // ---- 事件 ----
        let w = Rc::downgrade(&p);
        revert_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.revert();
            }
        });
        let w = Rc::downgrade(&p);
        preview_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move { p.preview().await });
            }
        });
        let w = Rc::downgrade(&p);
        refresh_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                glib::spawn_future_local(async move { p.load(false).await });
            }
        });
        let w = Rc::downgrade(&p);
        data_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                crate::features::table::open(&p.ctx.server, &p.ctx.conn, &p.ctx.db, &p.ctx.table, &json!({}), false);
            }
        });
        let w = Rc::downgrade(&p);
        console_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                let sql = format!("db.getCollection({}).getIndexes()", ojson::quote(&p.ctx.table));
                crate::features::console::open(&p.ctx.server, &p.ctx.conn, &p.ctx.db, &sql, false);
            }
        });
        let w = Rc::downgrade(&p);
        notice_console.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                let sql = p.console_statements().join("\n");
                crate::features::console::open(&p.ctx.server, &p.ctx.conn, &p.ctx.db, &sql, false);
            }
        });
        let w = Rc::downgrade(&p);
        level_dd.connect_selected_notify(move |dd| {
            if let Some(p) = w.upgrade() {
                if !p.initing.get() {
                    *p.level.borrow_mut() = util::dropdown_value(dd, &level_options());
                    p.update_dirty();
                }
            }
        });
        let w = Rc::downgrade(&p);
        action_dd.connect_selected_notify(move |dd| {
            if let Some(p) = w.upgrade() {
                if !p.initing.get() {
                    *p.action.borrow_mut() = util::dropdown_value(dd, &action_options());
                    p.update_dirty();
                }
            }
        });
        let w = Rc::downgrade(&p);
        validator_ed.connect_changed(move || {
            if let Some(p) = w.upgrade() {
                p.update_dirty();
            }
        });
        let w = Rc::downgrade(&p);
        options_ed.connect_changed(move || {
            if let Some(p) = w.upgrade() {
                p.update_dirty();
            }
        });
        // 标签已经开着时又从对象树打开了某个分区：切过去
        let w = Rc::downgrade(&p);
        *ctx.on_section.borrow_mut() = Some(Rc::new(move |s: &str| {
            if let Some(p) = w.upgrade() {
                p.goto(s);
            }
        }));

        match preloaded {
            Some(text) => match ojson::parse(text) {
                Ok(info) => {
                    *p.info.borrow_mut() = Some(info);
                    p.init_edit();
                    p.render_all();
                }
                Err(e) => p.show_load_error(&e.text()),
            },
            None => {
                let p2 = p.clone();
                glib::spawn_future_local(async move { p2.load(true).await });
            }
        }
        p
    }

    // ---------- 数据 ----------

    fn kind(&self) -> String {
        self.info.borrow().as_ref().map(|i| i.str_of("kind")).unwrap_or_default()
    }

    /// 结构已经取到（自测等待用）。
    pub(super) fn is_loaded(&self) -> bool {
        self.info.borrow().is_some() && !self.loading.get()
    }

    /// 能不能改：可写连接上的普通集合与时序集合。
    fn can_edit(&self) -> bool {
        self.info.borrow().is_some() && self.ctx.conn.can_write() && matches!(self.kind().as_str(), "collection" | "timeseries")
    }

    async fn load(self: &Rc<Self>, force: bool) {
        if self.dirty.get()
            && !force
            && !dialogs::confirm(util::root_window(&self.root).as_ref(), &tr("table.discardTitle"), &tr("mongodb.st.discardHint"), &tr("table.discard"), true).await
        {
            return;
        }
        self.loading.set(true);
        self.sync_toolbar();
        if self.info.borrow().is_none() {
            self.stack.set_visible_child_name("loading");
        }
        let c = &self.ctx;
        let mut path = format!("/connections/{}/databases/{}/tables/{}", api::enc(&c.conn.id), api::enc(&c.db), api::enc(&c.table));
        if !c.catalog.is_empty() {
            path.push_str(&format!("?catalog={}", api::enc(&c.catalog)));
        }
        let r = net::fetch_tree(&c.server, "GET", &path, None).await;
        self.loading.set(false);
        match r {
            Ok(info) => {
                *self.info.borrow_mut() = Some(info);
                self.init_edit();
                self.render_all();
            }
            Err(e) => self.show_load_error(&e.text()),
        }
        self.sync_toolbar();
    }

    fn show_load_error(&self, msg: &str) {
        self.error_label.set_text(msg);
        self.stack.set_visible_child_name("error");
        self.sync_toolbar();
    }

    /// 按 CollectionInfo 回填编辑状态：索引原样回填（不改动时提交不产生任何命令），hidden、collation 从 options 里拿出来。
    fn init_edit(&self) {
        let Some(info) = self.info.borrow().clone() else { return };
        self.initing.set(true);
        let mut rows = Vec::new();
        for ix in info.get("indexes").map(JNode::items).unwrap_or(&[]) {
            let opts = ix.get_some("options").cloned().unwrap_or_else(JNode::obj);
            let rest = opts.without(&["hidden", "collation"]);
            let f = IxFields {
                name: ix.str_of("name"),
                keys: ix.get("keys").map(JNode::inline).unwrap_or_default(),
                unique: ix.bool_of("unique"),
                sparse: ix.bool_of("sparse"),
                hidden: opts.bool_of("hidden"),
                ttl: match ix.get_some("ttl") {
                    Some(JNode::Num(raw)) => raw.clone(),
                    _ => String::new(),
                },
                partial: ix.get_some("partial").map(JNode::inline).unwrap_or_default(),
                collation: opts.get_some("collation").map(JNode::inline).unwrap_or_default(),
                options: if rest.fields().is_empty() { String::new() } else { rest.inline() },
            };
            rows.push(IndexRow { id: self.next_id(), f: f.clone(), orig: Some(f), dropped: false });
        }
        *self.rows.borrow_mut() = rows;
        let st = info.get_some("settings").cloned().unwrap_or_else(JNode::obj);
        let level = st.get("validationLevel").and_then(JNode::as_string).unwrap_or_else(|| "strict".into());
        let action = st.get("validationAction").and_then(JNode::as_string).unwrap_or_else(|| "error".into());
        let validator = info.get_some("validator").map(|v| v.print("  ")).unwrap_or_default();
        let rest = st.without(&["validationLevel", "validationAction"]);
        let options = if rest.fields().is_empty() { String::new() } else { rest.print("  ") };
        self.validator_ed.set_text(&validator);
        self.options_ed.set_text(&options);
        self.options_view.set_text(&if st.fields().is_empty() { String::new() } else { st.print("  ") });
        if let Some(i) = LEVELS.iter().position(|l| *l == level) {
            self.level_dd.set_selected(i as u32);
        }
        if let Some(i) = ACTIONS.iter().position(|a| *a == action) {
            self.action_dd.set_selected(i as u32);
        }
        *self.level.borrow_mut() = level.clone();
        *self.action.borrow_mut() = action.clone();
        *self.orig_validator.borrow_mut() = validator;
        *self.orig_level.borrow_mut() = level;
        *self.orig_action.borrow_mut() = action;
        *self.orig_options.borrow_mut() = options;
        let can = self.can_edit();
        self.validator_ed.view.set_editable(can);
        self.level_dd.set_sensitive(can);
        self.action_dd.set_sensitive(can);
        self.initing.set(false);
        self.hide_notice();
        if !self.sections().iter().any(|(v, _)| *v == *self.section.borrow()) {
            *self.section.borrow_mut() = "fields".into();
        }
        self.update_dirty();
    }

    fn next_id(&self) -> u64 {
        self.seq.set(self.seq.get() + 1);
        self.seq.get()
    }

    fn indexes_changed(&self) -> bool {
        self.rows.borrow().iter().any(IndexRow::changed)
    }

    fn validator_changed(&self) -> bool {
        self.validator_ed.text().trim() != self.orig_validator.borrow().trim()
    }

    fn level_changed(&self) -> bool {
        *self.level.borrow() != *self.orig_level.borrow()
    }

    fn action_changed(&self) -> bool {
        *self.action.borrow() != *self.orig_action.borrow()
    }

    fn options_changed(&self) -> bool {
        self.can_edit() && self.options_ed.text().trim() != self.orig_options.borrow().trim()
    }

    fn update_dirty(&self) {
        if self.initing.get() {
            return;
        }
        let d = self.info.borrow().is_some() && (self.indexes_changed() || self.validator_changed() || self.level_changed() || self.action_changed() || self.options_changed());
        if d != self.dirty.get() {
            self.dirty.set(d);
            (self.ctx.set_dirty)(d);
        }
        self.sync_toolbar();
    }

    fn revert(&self) {
        if self.info.borrow().is_none() {
            return;
        }
        self.init_edit();
        self.render_all();
    }

    // ---------- 界面 ----------

    fn sections(&self) -> Vec<(String, String)> {
        let info = self.info.borrow();
        let kind = self.kind();
        let mut out = vec![("fields".to_string(), tr("structure.fields"))];
        if info.is_some() && kind != "view" {
            out.push(("indexes".into(), tr("structure.indexes")));
        }
        if info.is_some() && (kind == "collection" || info.as_ref().and_then(|i| i.get_some("validator")).is_some()) {
            out.push(("validator".into(), tr("structure.validator")));
        }
        out.push(("options".into(), tr("mongodb.st.options")));
        out
    }

    /// 切到某个分区（对象树打开的分区名会先映射，例如 settings → options）。
    pub fn goto(&self, s: &str) {
        let mut s = map_section(s);
        if self.info.borrow().is_some() && !self.sections().iter().any(|(v, _)| *v == s) {
            s = "fields".into();
        }
        *self.section.borrow_mut() = s;
        if self.info.borrow().is_some() {
            self.render_subbar();
            self.show_section();
        }
    }

    fn show_section(&self) {
        let s = self.section.borrow().clone();
        *self.ctx.section.borrow_mut() = s.clone();
        if self.info.borrow().is_some() {
            self.stack.set_visible_child_name(&s);
        }
        self.sync_toolbar();
    }

    fn render_all(&self) {
        let kind = self.kind();
        self.kind_badge.set_text(&kind);
        self.kind_badge.set_visible(!kind.is_empty());
        self.render_subbar();
        self.render_fields();
        self.render_indexes();
        self.render_options();
        self.show_section();
    }

    fn render_subbar(&self) {
        util::clear_box(&self.seg_holder);
        let secs = self.sections();
        let opts: Vec<(&str, &str)> = secs.iter().map(|(v, l)| (v.as_str(), l.as_str())).collect();
        let seg = util::Segmented::new(&opts, &self.section.borrow());
        let w = self.me.borrow().clone();
        seg.connect_changed(move |v| {
            if let Some(p) = w.upgrade() {
                *p.section.borrow_mut() = v.to_string();
                p.show_section();
            }
        });
        self.seg_holder.append(&seg.widget);
        util::clear_box(&self.stats_box);
        if let Some(s) = self.info.borrow().as_ref().and_then(|i| i.get_some("stats").cloned()) {
            let mut items = vec![(tr("structure.count"), fmt_int(s.f64_of("count"))), (tr("structure.size"), util::format_bytes(s.f64_of("size")))];
            if s.f64_of("storage_size") > 0.0 {
                items.push((tr("structure.storage"), util::format_bytes(s.f64_of("storage_size"))));
            }
            if s.f64_of("index_size") > 0.0 {
                items.push((tr("structure.indexSize"), util::format_bytes(s.f64_of("index_size"))));
            }
            for (k, v) in items {
                let b = util::hbox(5);
                let kl = util::muted_line(&k);
                kl.add_css_class("lemi-small");
                b.append(&kl);
                b.append(&gtk::Label::new(Some(&v)));
                self.stats_box.append(&b);
            }
        }
        self.subbar.set_visible(true);
    }

    fn sync_toolbar(&self) {
        let busy = self.loading.get() || self.busy.get();
        self.spin.set_visible(busy);
        self.unsaved.set_visible(self.dirty.get());
        self.edit_tools.set_visible(self.can_edit() && *self.section.borrow() != "fields");
        self.revert_btn.set_sensitive(self.dirty.get() && !busy);
        self.preview_btn.set_sensitive(self.dirty.get() && !busy);
        if self.dirty.get() {
            self.preview_btn.add_css_class("suggested-action");
        } else {
            self.preview_btn.remove_css_class("suggested-action");
        }
        self.refresh_btn.set_sensitive(!busy);
    }

    /// 页面上方的提示：本地检查与服务端拒绝是错误；键顺序保不住而没有发送是提醒（带「在控制台打开」）。
    fn show_notice(&self, msg: &str, console: bool) {
        self.notice_label.set_text(msg);
        let (on, off) = if console { ("lemi-hintbox", "lemi-errorbox") } else { ("lemi-errorbox", "lemi-hintbox") };
        self.notice_label.remove_css_class(off);
        self.notice_label.add_css_class(on);
        self.notice_console.set_visible(console);
        self.notice.set_visible(true);
    }

    fn hide_notice(&self) {
        self.notice.set_visible(false);
    }

    // ---------- 字段 ----------

    fn render_fields(&self) {
        util::clear_box(&self.fields_box);
        let Some(info) = self.info.borrow().clone() else { return };
        let fields = info.get("fields").map(JNode::items).unwrap_or(&[]).to_vec();
        let sampled = info.f64_of("sampled");
        let keys: Vec<String> = info.get("key").map(JNode::items).unwrap_or(&[]).iter().filter_map(JNode::as_string).collect();
        let cap = util::hbox(2);
        cap.append(&util::muted_line(&trf!("structure.fieldCount", n = fields.len())));
        if sampled > 0.0 {
            cap.append(&util::info_tip(&trf!("structure.sampled", n = sampled as i64)));
        }
        self.fields_box.append(&cap);
        if fields.is_empty() {
            self.fields_box.append(&util::muted_line(&tr("structure.noFields")));
            return;
        }
        let t = Table::new(&[(tr("structure.field"), 0.0, false), (tr("structure.types"), 0.0, false), (tr("structure.present"), 1.0, false), (tr("structure.sample"), 0.0, true)]);
        for f in &fields {
            let name = f.str_of("name");
            let is_key = keys.contains(&name);
            let nb = util::hbox(4);
            if is_key {
                let k = icons::image("key", 12);
                k.add_css_class("lemi-warning");
                nb.append(&k);
            }
            let nl = cell(&name, true, 14, 34);
            if is_key {
                nl.add_css_class("lemi-bold");
            }
            if name.contains('.') {
                nl.add_css_class("lemi-muted");
            }
            nb.append(&nl);
            // 类型：按占比从高到低，多于一种时带百分比
            let mut types: Vec<(String, f64)> = f.get("types").map(JNode::fields).unwrap_or(&[]).iter().map(|(_, k, v)| (k.clone(), v.as_f64().unwrap_or(0.0))).collect();
            types.sort_by(|a, b| b.1.partial_cmp(&a.1).unwrap_or(std::cmp::Ordering::Equal));
            let tb = util::hbox(12);
            for (ty, share) in &types {
                let one = util::hbox(4);
                let tl = gtk::Label::new(Some(ty));
                tl.add_css_class("lemi-mono");
                one.append(&tl);
                if types.len() > 1 {
                    let pl = gtk::Label::new(Some(&pct(*share)));
                    pl.add_css_class("lemi-muted");
                    pl.add_css_class("lemi-small");
                    one.append(&pl);
                }
                tb.append(&one);
            }
            let count = f.f64_of("count");
            let present = gtk::Label::new(Some(&if sampled > 0.0 { pct(count / sampled) } else { fmt_int(count) }));
            present.set_xalign(1.0);
            let sample = f.get("sample").map(ojson::display).unwrap_or_default();
            let sl = cell(&sample, true, 16, 60);
            sl.add_css_class("lemi-muted");
            t.add(vec![nb.upcast(), tb.upcast(), present.upcast(), sl.upcast()]);
        }
        self.fields_box.append(&t.widget());
    }

    // ---------- 索引 ----------

    fn render_indexes(&self) {
        util::clear_box(&self.idx_box);
        if self.info.borrow().is_none() {
            return;
        }
        let can = self.can_edit();
        // 唯一、稀疏、隐藏、TTL、排序规则、其他选项放在「属性」一列里显示成标签（详情在悬停提示与索引对话框里），
        // 部分索引条件单独一列：窗口不宽时键与条件也不至于挤成省略号
        let mut heads = vec![
            (tr("structure.indexName"), 0.0, false),
            (tr("structure.keys"), 0.0, true),
            (tr("linux.mongo.ix.props"), 0.0, false),
            (tr("mongodb.st.partial"), 0.0, false),
        ];
        if can {
            heads.push((String::new(), 0.0, false));
        }
        let t = Table::new(&heads);
        let rows = self.rows.borrow().clone();
        for (i, r) in rows.iter().enumerate() {
            let strike = r.dropped;
            let nb = util::hbox(6);
            let name = if r.f.name.is_empty() { tr("mongodb.st.autoName") } else { r.f.name.clone() };
            let nl = cell(&name, true, 14, 26);
            if r.f.name.is_empty() {
                nl.add_css_class("lemi-muted");
            }
            nb.append(&nl);
            if r.orig.is_none() {
                nb.append(&util::badge(&tr("designer.newBadge"), "accent"));
            } else if r.dropped {
                nb.append(&util::badge(&tr("linux.mongo.ix.willDrop"), "danger"));
            } else if r.modified() {
                nb.append(&util::badge(&tr("linux.mongo.ix.changed"), "warning"));
            }
            let keys = cell(&r.f.keys, true, 26, 44);
            let partial = cell(&r.f.partial, true, 14, 34);
            let props = props_of(&r.f);
            if strike {
                for l in [&nl, &keys, &partial] {
                    strikethrough(l);
                }
                props.set_opacity(0.5);
            }
            let mut cells: Vec<gtk::Widget> = vec![nb.upcast(), keys.upcast(), props.upcast(), partial.upcast()];
            if can {
                let acts = util::hbox(2);
                acts.set_halign(gtk::Align::End);
                if !r.is_id() {
                    let w = self.me.borrow().clone();
                    if !r.dropped {
                        let edit = util::icon_button("edit", &tr("common.edit"));
                        let w2 = w.clone();
                        edit.connect_clicked(move |_| {
                            if let Some(p) = w2.upgrade() {
                                glib::spawn_future_local(async move { p.edit_index(Some(i), None).await });
                            }
                        });
                        acts.append(&edit);
                    }
                    let (icon, tip) = if r.dropped { ("undo", tr("linux.mongo.ix.restore")) } else { ("trash", tr("common.delete")) };
                    let del = util::icon_button(icon, &tip);
                    let id = r.id;
                    del.connect_clicked(move |_| {
                        if let Some(p) = w.upgrade() {
                            p.toggle_drop(id);
                        }
                    });
                    acts.append(&del);
                }
                cells.push(acts.upcast());
            }
            t.add(cells);
        }
        self.idx_box.append(&t.widget());
        if can {
            let add = util::button(Some("plus"), &tr("mongodb.st.addIndex"));
            add.add_css_class("flat");
            add.set_halign(gtk::Align::Start);
            let w = self.me.borrow().clone();
            add.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    glib::spawn_future_local(async move { p.edit_index(None, None).await });
                }
            });
            self.idx_box.append(&add);
        }
    }

    /// 删除：新增的直接去掉；已有的标记为「将删除」（再点一次撤回）。
    fn toggle_drop(&self, id: u64) {
        {
            let mut rows = self.rows.borrow_mut();
            if let Some(i) = rows.iter().position(|r| r.id == id) {
                if rows[i].orig.is_none() {
                    rows.remove(i);
                } else {
                    rows[i].dropped = !rows[i].dropped;
                }
            }
        }
        self.render_indexes();
        self.update_dirty();
    }

    /// 自测：按名称把一个现有索引标记为删除，或改它的内容。
    pub(super) fn tweak_index(&self, name: &str, drop: bool, edit: impl FnOnce(&mut IxFields)) {
        let id = self.rows.borrow().iter().find(|r| r.f.name == name).map(|r| r.id);
        let Some(id) = id else { return };
        if drop {
            self.toggle_drop(id);
            return;
        }
        if let Some(r) = self.rows.borrow_mut().iter_mut().find(|r| r.id == id) {
            edit(&mut r.f);
        }
        self.render_indexes();
        self.update_dirty();
    }

    /// 新增（idx 为 None）或修改一个索引；`prefill` 为新增时预先填好的内容（自测用）。
    pub async fn edit_index(self: &Rc<Self>, idx: Option<usize>, prefill: Option<IxFields>) {
        let row = idx.and_then(|i| self.rows.borrow().get(i).cloned());
        let existing = row.as_ref().map(|r| r.orig.is_some()).unwrap_or(false);
        let f = row.as_ref().map(|r| r.f.clone()).or(prefill).unwrap_or_default();
        let title = match &row {
            Some(r) => trf!("linux.mongo.ix.editTitle", name = if r.f.name.is_empty() { tr("mongodb.st.autoName") } else { r.f.name.clone() }),
            None => tr("mongodb.st.addIndex"),
        };
        let dlg = IndexDialog::new(&title, &f, existing, row.is_none());
        loop {
            match dlg.d.run().await.as_deref() {
                Some("ok") => {
                    let nf = match dlg.collect() {
                        Ok(nf) => nf,
                        Err(e) => {
                            dlg.show_err(&e);
                            continue;
                        }
                    };
                    let id = row.as_ref().map(|r| r.id);
                    let dup = !nf.name.is_empty() && self.rows.borrow().iter().any(|r| Some(r.id) != id && !r.dropped && r.f.name == nf.name);
                    if dup {
                        dlg.show_err(&trf!("mongodb.st.dupName", name = nf.name));
                        continue;
                    }
                    {
                        let mut rows = self.rows.borrow_mut();
                        match id.and_then(|id| rows.iter().position(|r| r.id == id)) {
                            Some(i) => rows[i].f = nf,
                            None => rows.push(IndexRow { id: self.next_id(), f: nf, orig: None, dropped: false }),
                        }
                    }
                    dlg.d.close();
                    self.render_indexes();
                    self.update_dirty();
                    return;
                }
                _ => {
                    dlg.d.close();
                    return;
                }
            }
        }
    }

    /// 自测：直接加一行待新增的索引。
    pub fn add_index_row(&self, f: IxFields) {
        let id = self.next_id();
        self.rows.borrow_mut().push(IndexRow { id, f, orig: None, dropped: false });
        self.render_indexes();
        self.update_dirty();
    }

    // ---------- 集合选项 ----------

    fn render_options(&self) {
        let can = self.can_edit();
        let has = self.info.borrow().as_ref().and_then(|i| i.get_some("settings")).map(|s| !s.fields().is_empty()).unwrap_or(false);
        self.options_edit.set_visible(can);
        self.options_view.root.set_visible(!can && has);
        self.options_empty.set_visible(!can && !has);
    }

    // ---------- 生成 spec ----------

    /// 只把改了的部分放进 spec（同网页版）；索引是期望的全部索引（不含 _id_），不在里面的现有索引会被删除。
    pub(super) fn spec(&self) -> Result<JNode, String> {
        let mut out = JNode::obj();
        if self.indexes_changed() {
            let mut list = Vec::new();
            let mut names = HashSet::new();
            let mut n = 0;
            for r in self.rows.borrow().iter().filter(|r| !r.dropped && !r.is_id()) {
                n += 1;
                let name = r.f.name.trim().to_string();
                let what = if name.is_empty() { trf!("mongodb.st.indexN", n = n) } else { name.clone() };
                let keys_what = trf!("mongodb.st.keysOf", name = what);
                let keys = obj_of(&r.f.keys, &keys_what, true)?.unwrap_or_else(JNode::obj);
                if keys.fields().is_empty() {
                    return Err(trf!("mongodb.st.required", what = keys_what));
                }
                if !name.is_empty() && !names.insert(name.clone()) {
                    return Err(trf!("mongodb.st.dupName", name = name));
                }
                let ttl = match r.f.ttl.trim() {
                    "" => JNode::null(),
                    t if t.chars().all(|c| c.is_ascii_digit()) && t.len() <= 15 => JNode::num(t.parse::<u64>().unwrap_or(0).to_string()),
                    _ => return Err(trf!("mongodb.st.badTTL", name = what)),
                };
                let partial = obj_of(&r.f.partial, &trf!("mongodb.st.partialOf", name = what), false)?;
                let mut options = obj_of(&r.f.options, &trf!("mongodb.st.optionsOf", name = what), false)?;
                if let Some(c) = obj_of(&r.f.collation, &trf!("linux.mongo.st.collationOf", name = what), false)? {
                    let mut o = options.unwrap_or_else(JNode::obj);
                    o.set("collation", c);
                    options = Some(o);
                }
                list.push(
                    JNode::obj()
                        .with("name", JNode::str(&name))
                        .with("keys", keys)
                        .with("unique", JNode::bool(r.f.unique))
                        .with("sparse", JNode::bool(r.f.sparse))
                        .with("hidden", JNode::bool(r.f.hidden))
                        .with("ttl", ttl)
                        .with("partial", partial.unwrap_or_else(JNode::null))
                        .with("options", options.unwrap_or_else(JNode::null)),
                );
            }
            out.set("indexes", JNode::Arr(list));
        }
        let vch = self.validator_changed();
        if vch {
            out.set("validator", obj_of(&self.validator_ed.text(), &tr("structure.validator"), false)?.unwrap_or_else(JNode::null));
        }
        if self.level_changed() || vch {
            out.set("validation_level", JNode::str(&self.level.borrow()));
        }
        if self.action_changed() || vch {
            out.set("validation_action", JNode::str(&self.action.borrow()));
        }
        if self.options_changed() {
            out.set("options", obj_of(&self.options_ed.text(), &tr("mongodb.st.options"), false)?.unwrap_or_else(JNode::obj));
        }
        Ok(out)
    }

    pub(super) fn body(&self, execute: bool, spec: &JNode) -> Value {
        let c = &self.ctx;
        let mut b = json!({"db": c.db, "table": c.table, "spec": spec.to_value(), "execute": execute});
        if !c.catalog.is_empty() {
            b["catalog"] = json!(c.catalog);
        }
        b
    }

    /// spec 里经过 serde_json 后键顺序会乱的索引（名称；没写名称的用键）。
    pub(super) fn order_lost(spec: &JNode) -> Vec<String> {
        spec.get("indexes")
            .map(JNode::items)
            .unwrap_or(&[])
            .iter()
            .filter(|ix| ix.get("keys").map(|k| !net::order_survives(k)).unwrap_or(false))
            .map(|ix| {
                let n = ix.str_of("name");
                if n.is_empty() {
                    ix.get("keys").map(JNode::inline).unwrap_or_default()
                } else {
                    n
                }
            })
            .collect()
    }

    // ---------- 预览与执行 ----------

    pub(super) async fn preview(self: &Rc<Self>) {
        if self.busy.get() || self.info.borrow().is_none() || !self.dirty.get() {
            return;
        }
        self.hide_notice();
        let spec = match self.spec() {
            Ok(s) => s,
            Err(e) => {
                self.show_notice(&e, false);
                return;
            }
        };
        let lost = Self::order_lost(&spec);
        if !lost.is_empty() {
            let sep = if crate::core::strings::is_zh() { "、" } else { ", " };
            self.show_notice(&trf!("linux.mongo.st.orderLost", names = lost.join(sep)), true);
            return;
        }
        self.busy.set(true);
        self.sync_toolbar();
        let r = api::post(&self.ctx.server, &format!("/connections/{}/designer", api::enc(&self.ctx.conn.id)), self.body(false, &spec)).await;
        self.busy.set(false);
        self.sync_toolbar();
        match r {
            Ok(v) => {
                let stmts = strs(&v, "statements");
                let warnings = strs(&v, "warnings");
                self.show_plan(spec, stmts, warnings).await;
            }
            Err(e) => self.show_notice(&e.text(), false),
        }
    }

    /// 将执行的命令（含警告），确认后执行；要删除索引时另外确认，生产库再确认一次。
    pub async fn show_plan(self: &Rc<Self>, spec: JNode, stmts: Vec<String>, warnings: Vec<String>) {
        let d = Dialog::new(util::root_window(&self.root).as_ref(), &tr("table.previewCmd"), 760);
        for w in &warnings {
            d.content.append(&note("warning", w, "lemi-warning"));
        }
        if stmts.len() > 1 {
            d.content.append(&note("warning", &tr("table.nonAtomic"), "lemi-warning"));
        }
        if stmts.is_empty() {
            d.content.append(&note("info", &tr("mongodb.st.noChanges"), "lemi-muted"));
            let ok = d.add_button(&tr("common.close"), "cancel", "primary");
            d.set_default(&ok);
            let _ = d.run().await;
            d.close();
            return;
        }
        // 高度随命令条数变化（一两条时不留大片空白）
        d.window.set_default_height((200 + 50 * stmts.len() as i32 + 24 * warnings.len() as i32).clamp(280, 520));
        let text = stmts.join("\n");
        let ed = SqlEditor::new("mongo", false);
        super::read_only_view(&ed);
        ed.set_text(&text);
        ed.root.add_css_class("lemi-code-block");
        ed.root.set_vexpand(true);
        ed.root.set_size_request(-1, 96);
        d.content.append(&ed.root);
        let err = util::message_box("error", "");
        err.set_visible(false);
        d.content.append(&err);
        let copy = util::button(Some("copy"), &tr("common.copy"));
        copy.add_css_class("flat");
        {
            let text = text.clone();
            copy.connect_clicked(move |_| {
                util::copy_text(&text);
                util::toast_info(&tr("common.copied"));
            });
        }
        d.footer_start.append(&copy);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let prod = self.ctx.conn.is_prod();
        let run = d.add_button(&tr("designer.execute"), "run", if prod { "danger" } else { "primary" });
        run.set_sensitive(self.can_edit());
        // 执行进行中不让关（等结果回来再决定关不关）
        let executing = Rc::new(Cell::new(false));
        {
            let ex = executing.clone();
            d.window.connect_close_request(move |_| if ex.get() { glib::Propagation::Stop } else { glib::Propagation::Proceed });
        }
        loop {
            if d.run().await.as_deref() != Some("run") {
                d.close();
                return;
            }
            let drops = drop_names(&stmts);
            if !drops.is_empty() {
                let sep = if crate::core::strings::is_zh() { "、" } else { ", " };
                if !dialogs::confirm(Some(&d.window), &trf!("linux.mongo.st.dropTitle", n = drops.len()), &trf!("linux.mongo.st.dropHint", names = drops.join(sep)), &tr("designer.execute"), true).await {
                    continue;
                }
            }
            if prod && !dialogs::confirm(Some(&d.window), &tr("table.prodTitle"), &trf!("mongodb.st.prodHint", name = self.ctx.conn.name), &tr("designer.execute"), true).await {
                continue;
            }
            run.set_sensitive(false);
            err.set_visible(false);
            self.busy.set(true);
            executing.set(true);
            self.sync_toolbar();
            let r = api::post(&self.ctx.server, &format!("/connections/{}/designer", api::enc(&self.ctx.conn.id)), self.body(true, &spec)).await;
            self.busy.set(false);
            executing.set(false);
            self.sync_toolbar();
            run.set_sensitive(true);
            match r {
                Ok(v) => {
                    let failed = v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
                    let applied = api::i(&v, "applied");
                    if failed >= 0 {
                        err.set_text(&trf!("explorer.actFailed", n = failed + 1, applied = applied, err = api::s(&v, "error")));
                        err.set_visible(true);
                        if applied > 0 {
                            (self.ctx.changed)();
                        }
                        continue;
                    }
                    util::toast_ok(&trf!("mongodb.st.applied", n = applied));
                    // 补全里的字段与索引缓存作废
                    let _ = crate::core::rpc::call("lang.invalidate", json!({"server": self.ctx.server, "connection_id": self.ctx.conn.id})).await;
                    d.close();
                    (self.ctx.changed)();
                    self.load(true).await;
                    return;
                }
                Err(e) => {
                    err.set_text(&e.text());
                    err.set_visible(true);
                }
            }
        }
    }

    /// 控制台里与待执行的索引修改等价的语句（设计器请求保不住键顺序时给用户的替代做法）。
    fn console_statements(&self) -> Vec<String> {
        let c = &self.ctx;
        let ns = format!("db.getSiblingDB({}).getCollection({})", ojson::quote(&c.db), ojson::quote(&c.table));
        let mut drops = Vec::new();
        let mut mods = Vec::new();
        let mut creates = Vec::new();
        for r in self.rows.borrow().iter().filter(|r| !r.is_id() && r.changed()) {
            let create = |f: &IxFields| -> String {
                let mut o: Vec<String> = Vec::new();
                if !f.name.trim().is_empty() {
                    o.push(format!("\"name\": {}", ojson::quote(f.name.trim())));
                }
                if f.unique {
                    o.push("\"unique\": true".into());
                }
                if f.sparse {
                    o.push("\"sparse\": true".into());
                }
                if f.hidden {
                    o.push("\"hidden\": true".into());
                }
                if !f.ttl.trim().is_empty() {
                    o.push(format!("\"expireAfterSeconds\": {}", f.ttl.trim()));
                }
                if !f.partial.trim().is_empty() {
                    o.push(format!("\"partialFilterExpression\": {}", f.partial.trim()));
                }
                if !f.collation.trim().is_empty() {
                    o.push(format!("\"collation\": {}", f.collation.trim()));
                }
                if let Ok(n) = ojson::parse(f.options.trim()) {
                    for (raw, _, v) in n.fields() {
                        o.push(format!("{raw}: {}", v.inline()));
                    }
                }
                format!("{ns}.createIndex({}, {{{}}})", f.keys.trim(), o.join(", "))
            };
            match &r.orig {
                None => creates.push(create(&r.f)),
                Some(_) if r.dropped => drops.push(format!("{ns}.dropIndex({})", ojson::quote(&r.f.name))),
                Some(o) => {
                    let same_def = IxFields { hidden: o.hidden, ttl: o.ttl.clone(), ..r.f.clone() } == *o;
                    if same_def && !(o.ttl.is_empty() ^ r.f.ttl.is_empty()) {
                        // 只改了 hidden 或 TTL：collMod
                        let mut ix = format!("\"name\": {}", ojson::quote(&r.f.name));
                        if o.hidden != r.f.hidden {
                            ix.push_str(&format!(", \"hidden\": {}", r.f.hidden));
                        }
                        if o.ttl != r.f.ttl && !r.f.ttl.trim().is_empty() {
                            ix.push_str(&format!(", \"expireAfterSeconds\": {}", r.f.ttl.trim()));
                        }
                        mods.push(format!("db.getSiblingDB({}).runCommand({{\"collMod\": {}, \"index\": {{{ix}}}}})", ojson::quote(&c.db), ojson::quote(&c.table)));
                    } else {
                        drops.push(format!("{ns}.dropIndex({})", ojson::quote(&o.name)));
                        creates.push(create(&r.f));
                    }
                }
            }
        }
        drops.into_iter().chain(mods).chain(creates).collect()
    }
}

// ---------- 索引对话框 ----------

struct IndexDialog {
    d: Rc<Dialog>,
    name: gtk::Entry,
    keys: Rc<SqlEditor>,
    unique: gtk::CheckButton,
    sparse: gtk::CheckButton,
    hidden: gtk::CheckButton,
    ttl: gtk::Entry,
    partial: Rc<SqlEditor>,
    collation: Rc<SqlEditor>,
    options: Rc<SqlEditor>,
    err: gtk::Label,
}

impl IndexDialog {
    fn new(title: &str, f: &IxFields, existing: bool, adding: bool) -> IndexDialog {
        let d = Dialog::new(None, title, 620);
        let form = util::FormGrid::new();
        let name = util::entry(&f.name, &tr("mongodb.st.autoName"));
        name.add_css_class("lemi-mono");
        name.set_editable(!existing);
        form.add(&tr("structure.indexName"), "", &name);
        let (keys_w, keys) = json_field(&f.keys, r#"{"user": 1, "created": -1}"#, 2);
        form.add(&tr("structure.keys"), &tr("linux.mongo.ix.keysTip"), &keys_w);
        let flags = util::hbox(16);
        let unique = gtk::CheckButton::with_label(&tr("mongodb.st.unique"));
        unique.set_active(f.unique);
        let sparse = gtk::CheckButton::with_label(&tr("mongodb.st.sparse"));
        sparse.set_active(f.sparse);
        let hidden = gtk::CheckButton::with_label(&tr("mongodb.st.hidden"));
        hidden.set_active(f.hidden);
        flags.append(&unique);
        flags.append(&sparse);
        flags.append(&hidden);
        form.add("", "", &flags);
        let ttl = util::entry(&f.ttl, "86400");
        ttl.add_css_class("lemi-mono");
        ttl.set_hexpand(false);
        ttl.set_width_chars(14);
        let ttl_row = util::hbox(0);
        ttl_row.append(&ttl);
        form.add(&tr("mongodb.st.ttl"), &tr("linux.mongo.ix.ttlTip"), &ttl_row);
        let (partial_w, partial) = json_field(&f.partial, r#"{"status": {"$eq": "paid"}}"#, 2);
        form.add(&tr("mongodb.st.partial"), "", &partial_w);
        let (coll_w, collation) = json_field(&f.collation, r#"{"locale": "zh", "strength": 2}"#, 2);
        form.add(&tr("designer.col.collation"), "", &coll_w);
        let (opt_w, options) = json_field(&f.options, r#"{"wildcardProjection": {"a": 1}}"#, 2);
        form.add(&tr("mongodb.st.more"), "", &opt_w);
        d.content.append(&form.grid);
        let err = util::message_box("error", "");
        err.set_visible(false);
        d.content.append(&err);
        d.add_button(&tr("common.cancel"), "cancel", "");
        let ok = d.add_button(&tr(if adding { "common.add" } else { "common.ok" }), "ok", "primary");
        d.set_default(&ok);
        d.window.present();
        if existing {
            keys.grab_focus();
        } else {
            name.grab_focus();
        }
        IndexDialog { d, name, keys, unique, sparse, hidden, ttl, partial, collation, options, err }
    }

    fn show_err(&self, msg: &str) {
        self.err.set_text(msg);
        self.err.set_visible(!msg.is_empty());
    }

    /// 校验并收集；不合法时返回给用户看的原因。
    fn collect(&self) -> Result<IxFields, String> {
        let name = self.name.text().trim().to_string();
        let what = if name.is_empty() { tr("mongodb.st.autoName") } else { name.clone() };
        let keys = self.keys.text().trim().to_string();
        let keys_what = trf!("mongodb.st.keysOf", name = what);
        match obj_of(&keys, &keys_what, true)? {
            Some(k) if !k.fields().is_empty() => {}
            _ => return Err(trf!("mongodb.st.required", what = keys_what)),
        }
        let ttl = self.ttl.text().trim().to_string();
        if !ttl.is_empty() && !(ttl.chars().all(|c| c.is_ascii_digit()) && ttl.len() <= 15) {
            return Err(trf!("mongodb.st.badTTL", name = what));
        }
        let partial = self.partial.text().trim().to_string();
        obj_of(&partial, &trf!("mongodb.st.partialOf", name = what), false)?;
        let collation = self.collation.text().trim().to_string();
        obj_of(&collation, &trf!("linux.mongo.st.collationOf", name = what), false)?;
        let options = self.options.text().trim().to_string();
        obj_of(&options, &trf!("mongodb.st.optionsOf", name = what), false)?;
        Ok(IxFields {
            name,
            keys,
            unique: self.unique.is_active(),
            sparse: self.sparse.is_active(),
            hidden: self.hidden.is_active(),
            ttl,
            partial,
            collation,
            options,
        })
    }
}

/// 小的 JSON 编辑框（不显示行号，空的时候显示示例）。
fn json_field(text: &str, placeholder: &str, lines: i32) -> (gtk::Widget, Rc<SqlEditor>) {
    let ed = SqlEditor::new("json", true);
    ed.set_line_numbers_fixed(false);
    ed.view.set_wrap_mode(gtk::WrapMode::WordChar);
    ed.view.set_highlight_current_line(false);
    ed.set_text(text);
    ed.root.add_css_class("lemi-code-block");
    ed.root.set_size_request(-1, 14 + lines * 20);
    ed.root.set_vexpand(false);
    ed.root.set_hexpand(true);
    let ov = gtk::Overlay::new();
    ov.set_child(Some(&ed.root));
    let ph = gtk::Label::new(Some(placeholder));
    ph.add_css_class("lemi-placeholder");
    ph.add_css_class("lemi-mono");
    ph.set_halign(gtk::Align::Start);
    ph.set_valign(gtk::Align::Start);
    ph.set_margin_start(6);
    ph.set_margin_top(5);
    ph.set_can_target(false);
    ov.add_overlay(&ph);
    ph.set_visible(text.is_empty());
    let b = ed.buffer.clone();
    let ph2 = ph.clone();
    b.connect_changed(move |b| ph2.set_visible(b.char_count() == 0));
    (ov.upcast(), ed)
}

/// JSON 对象（空为 None）；不合法时返回带名称的错误。
fn obj_of(text: &str, what: &str, required: bool) -> Result<Option<JNode>, String> {
    let s = text.trim();
    if s.is_empty() {
        if required {
            return Err(trf!("mongodb.st.required", what = what));
        }
        return Ok(None);
    }
    match ojson::parse(s) {
        Ok(n) if n.is_obj() => Ok(Some(n)),
        _ => Err(trf!("mongodb.st.badJSON", what = what)),
    }
}

fn strs(v: &Value, k: &str) -> Vec<String> {
    api::arr(v, k).iter().filter_map(|x| x.as_str().map(String::from)).collect()
}

/// 计划里要删除的索引名（`….dropIndex("名称")`）。
fn drop_names(stmts: &[String]) -> Vec<String> {
    let mut out = Vec::new();
    for s in stmts {
        let Some(at) = s.find(".dropIndex(") else { continue };
        let rest = &s[at + ".dropIndex(".len()..];
        if !rest.starts_with('"') {
            continue;
        }
        // 找到字符串的结尾（跳过转义）
        let mut esc = false;
        for (i, ch) in rest.char_indices().skip(1) {
            if esc {
                esc = false;
            } else if ch == '\\' {
                esc = true;
            } else if ch == '"' {
                out.push(ojson::unquote(&rest[..=i]));
                break;
            }
        }
    }
    out
}

/// 排序规则的简短写法：locale（完整的规则在悬停提示里）。
fn collation_locale(text: &str) -> String {
    match ojson::parse(text) {
        Ok(n) if n.is_obj() && !n.str_of("locale").is_empty() => n.str_of("locale"),
        _ => String::new(),
    }
}

/// TTL 的简短写法（整天、整小时、整分钟时换算）。
fn ttl_text(ttl: &str) -> String {
    match ttl.parse::<u64>() {
        Ok(n) if n >= 86400 && n % 86400 == 0 => trf!("linux.mongo.ix.ttlDays", n = n / 86400),
        Ok(n) if n >= 3600 && n % 3600 == 0 => trf!("linux.mongo.ix.ttlHours", n = n / 3600),
        Ok(n) if n >= 60 && n % 60 == 0 => trf!("linux.mongo.ix.ttlMinutes", n = n / 60),
        _ => trf!("linux.mongo.ix.ttlSeconds", n = ttl),
    }
}

/// 索引的属性标签：唯一、稀疏、隐藏、TTL、排序规则、其他选项（后三个悬停显示原文）。
fn props_of(f: &IxFields) -> gtk::Box {
    let b = util::hbox(4);
    let add = |text: String, kind: &str, tip: &str| {
        let l = util::badge(&text, kind);
        if !tip.is_empty() {
            l.set_tooltip_text(Some(tip));
        }
        b.append(&l);
    };
    if f.unique {
        add(tr("mongodb.st.unique"), "accent", "");
    }
    if f.sparse {
        add(tr("mongodb.st.sparse"), "", "");
    }
    if f.hidden {
        add(tr("mongodb.st.hidden"), "warning", "");
    }
    let ttl = f.ttl.trim();
    if !ttl.is_empty() {
        add(ttl_text(ttl), "", &format!("expireAfterSeconds: {ttl}"));
    }
    if !f.collation.trim().is_empty() {
        let loc = collation_locale(&f.collation);
        let text = if loc.is_empty() { tr("designer.col.collation") } else { format!("{} {loc}", tr("designer.col.collation")) };
        add(text, "", f.collation.trim());
    }
    if !f.options.trim().is_empty() {
        add(tr("mongodb.st.more"), "", f.options.trim());
    }
    b
}

/// 整数加千分位（与网页版 toLocaleString 相同）。
fn fmt_int(n: f64) -> String {
    let v = n.round() as i64;
    let s = v.abs().to_string();
    let mut out = String::new();
    for (i, c) in s.chars().enumerate() {
        if i > 0 && (s.len() - i) % 3 == 0 {
            out.push(',');
        }
        out.push(c);
    }
    if v < 0 {
        format!("-{out}")
    } else {
        out
    }
}

/// 占比（同网页版：整数或一位小数）。
fn pct(x: f64) -> String {
    if x >= 0.995 || x == 0.0 {
        format!("{}%", (x * 100.0).round() as i64)
    } else {
        let v = (x * 1000.0).round() / 10.0;
        if v.fract() == 0.0 {
            format!("{}%", v as i64)
        } else {
            format!("{v:.1}%")
        }
    }
}

// ---------- 表格 ----------

/// 简单的只读表格：表头 + 行（行间细线），外面套卡片。列的 xalign 与是否占满剩余宽度在表头里给。
struct Table {
    grid: gtk::Grid,
    cols: Vec<(f32, bool)>,
    row: Cell<i32>,
}

impl Table {
    fn new(heads: &[(String, f32, bool)]) -> Table {
        let grid = gtk::Grid::new();
        grid.set_column_spacing(14);
        for (i, (h, x, grow)) in heads.iter().enumerate() {
            let l = gtk::Label::new(Some(h));
            l.set_xalign(*x);
            l.add_css_class("lemi-muted");
            l.add_css_class("lemi-small");
            l.add_css_class("lemi-bold");
            l.set_margin_top(2);
            l.set_margin_bottom(6);
            l.set_hexpand(*grow);
            grid.attach(&l, i as i32, 0, 1, 1);
        }
        Table { grid, cols: heads.iter().map(|(_, x, g)| (*x, *g)).collect(), row: Cell::new(1) }
    }

    fn add(&self, cells: Vec<gtk::Widget>) {
        let r = self.row.get();
        let sep = gtk::Separator::new(gtk::Orientation::Horizontal);
        self.grid.attach(&sep, 0, r, self.cols.len() as i32, 1);
        for (i, c) in cells.into_iter().enumerate() {
            c.set_margin_top(6);
            c.set_margin_bottom(6);
            c.set_valign(gtk::Align::Center);
            if let Some((x, _)) = self.cols.get(i) {
                if *x >= 0.99 {
                    c.set_halign(gtk::Align::End);
                } else if (*x - 0.5).abs() < 0.01 {
                    c.set_halign(gtk::Align::Center);
                }
            }
            self.grid.attach(&c, i as i32, r + 1, 1, 1);
        }
        self.row.set(r + 2);
    }

    fn widget(self) -> gtk::Widget {
        let card = util::vbox(0);
        card.add_css_class("lemi-card");
        card.append(&self.grid);
        card.upcast()
    }
}

/// 单元格文字：至少留 `min_chars` 个字符宽（重要的列在窄窗口里也不被挤成省略号），最多 `max_chars`，
/// 放不下时末尾省略，被省略时悬停显示全文。
fn cell(text: &str, mono: bool, min_chars: i32, max_chars: i32) -> gtk::Label {
    let l = gtk::Label::new(Some(text));
    l.set_xalign(0.0);
    if mono {
        l.add_css_class("lemi-mono");
    }
    let n = text.chars().count();
    l.set_ellipsize(pango::EllipsizeMode::End);
    l.set_max_width_chars(max_chars);
    l.set_width_chars(n.min(min_chars.max(0) as usize) as i32);
    if n > min_chars as usize {
        l.set_tooltip_text(Some(text));
    }
    l
}

fn strikethrough(l: &gtk::Label) {
    let attrs = pango::AttrList::new();
    attrs.insert(pango::AttrInt::new_strikethrough(true));
    l.set_attributes(Some(&attrs));
    l.add_css_class("lemi-muted");
}
