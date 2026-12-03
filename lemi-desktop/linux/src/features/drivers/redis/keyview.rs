//! Redis 键视图（docs/drivers/redis.md §8，同网页版 KeyView.vue）：表格标签的专用视图（DriverUi.data_view）。
//! 上方键信息（类型、TTL 可改、编码、内存、长度）与键操作（复制键名、刷新、改名、删除、导出导入、在控制台打开），下方按类型：
//! string 值编辑器；hash / list / set / zset 表格编辑（字段 / 成员模式过滤、按分数排序、列表插入首尾）；
//! stream 条目表格 + 消费组侧栏；ReJSON 树编辑；其他类型只读说明。修改一律走 /data/apply（WATCH + MULTI，带旧值核对），
//! 都可以先 dry_run 看将执行的命令再提交。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::groups::GroupsPanel;
use super::json_editor::JsonDocEditor;
use super::model;
use super::parts::{self, Switch};
use super::string_editor::StringEditor;
use crate::core::api;
use crate::core::model::{Conn, ResultColumn};
use crate::core::rpc::{RpcError, RpcResult};
use crate::core::tr;
use crate::features::drivers::DataViewCtx;
use crate::trf;
use crate::widgets::grid::{sample_text, DataGrid};
use crate::widgets::{dialogs, util};

/// 集合类型（hash / list / set / zset / stream）的表格区。
struct CollPane {
    root: gtk::Box,
    edit_box: gtk::Box,
    submit_btn: gtk::Button,
    revert_btn: gtk::Button,
    preview_btn: gtk::Button,
    list_box: gtk::Box,
    stream_box: gtk::Box,
    order: Option<Rc<Switch>>,
    groups_btn: Option<gtk::ToggleButton>,
    grid: Rc<DataGrid>,
    groups: Option<Rc<GroupsPanel>>,
    status_range: gtk::Label,
    status_dur: gtk::Label,
    status_pending: gtk::Label,
    page_dd: gtk::DropDown,
    prev: gtk::Button,
    next: gtk::Button,
}

const PAGE_SIZES: [i64; 4] = [100, 500, 1000, 5000];

pub struct KeyView {
    /// 视图的根控件（弱引用：根控件上挂着视图对象，互相强引用会泄漏）
    root: glib::WeakRef<gtk::Box>,
    ctx: Rc<DataViewCtx>,
    server: String,
    conn: Conn,
    db: String,
    key: RefCell<String>,
    /// 自测：数据由调用方给出，不发请求
    offline: bool,
    // 数据
    result: RefCell<Option<Value>>,
    info: RefCell<Option<Value>>,
    error: RefCell<String>,
    gone: Cell<bool>,
    loading: Cell<bool>,
    seq: Cell<u64>,
    built_kind: RefCell<String>,
    // 条件与分页
    where_: RefCell<String>,
    sort_dir: RefCell<String>,
    limit: Cell<i64>,
    offset: Cell<i64>,
    cursor: RefCell<String>,
    cursor_stack: RefCell<Vec<String>>,
    base_stack: RefCell<Vec<i64>>,
    row_base: Cell<i64>,
    changes: Cell<usize>,
    editor_dirty: Cell<bool>,
    submitting: Cell<bool>,
    show_groups: Cell<bool>,
    // 头部
    type_badge: gtk::Label,
    name_label: gtk::Label,
    head_sep: gtk::Separator,
    ttl_btn: gtk::Button,
    ttl_label: gtk::Label,
    enc: (gtk::Box, gtk::Label),
    mem: (gtk::Box, gtk::Label),
    len: (gtk::Box, gtk::Label),
    ro_badge: gtk::Label,
    spinner: gtk::Spinner,
    rename_btn: gtk::Button,
    delete_btn: gtk::Button,
    import_btn: gtk::Button,
    // 主体
    body: gtk::Box,
    string_ed: RefCell<Option<Rc<StringEditor>>>,
    json_ed: RefCell<Option<Rc<JsonDocEditor>>>,
    coll: RefCell<Option<Rc<CollPane>>>,
}

/// DriverUi.data_view：建键视图并开始加载；视图对象挂在返回的控件上。
pub fn build(ctx: Rc<DataViewCtx>) -> gtk::Widget {
    let (root, _) = KeyView::new(ctx, false);
    root.upcast()
}

impl KeyView {
    /// 建视图；`offline` 为 true 时不发请求（自测用 `show_response` 给数据）。返回根控件与视图对象。
    pub fn new(ctx: Rc<DataViewCtx>, offline: bool) -> (gtk::Box, Rc<KeyView>) {
        super::style::ensure();
        let root = util::vbox(0);
        root.set_hexpand(true);
        root.set_vexpand(true);
        if ctx.conn.is_prod() {
            root.add_css_class("lemi-prod-top");
        }
        // 键信息条
        let bar = util::hbox(6);
        bar.add_css_class("lemi-toolbar");
        let type_badge = util::badge("", "accent");
        type_badge.set_visible(false);
        type_badge.set_margin_start(6);
        bar.append(&type_badge);
        let name_label = util::label(&ctx.table);
        name_label.add_css_class("lemi-rd-keyname");
        name_label.set_ellipsize(gtk::pango::EllipsizeMode::Middle);
        name_label.set_max_width_chars(48);
        name_label.set_selectable(true);
        name_label.set_tooltip_text(Some(&ctx.table));
        bar.append(&name_label);
        let copy_btn = util::icon_button("copy", &tr("explorer.copyName"));
        bar.append(&copy_btn);
        let head_sep = gtk::Separator::new(gtk::Orientation::Vertical);
        head_sep.set_visible(false);
        bar.append(&head_sep);
        let ttl_btn = gtk::Button::new();
        ttl_btn.add_css_class("lemi-rd-ttl");
        let ttl_box = util::hbox(4);
        let clock = crate::core::icons::image("clock", 14);
        clock.add_css_class("lemi-muted");
        ttl_box.append(&clock);
        let ttl_label = gtk::Label::new(None);
        ttl_box.append(&ttl_label);
        ttl_btn.set_child(Some(&ttl_box));
        ttl_btn.set_valign(gtk::Align::Center);
        ttl_btn.set_visible(false);
        bar.append(&ttl_btn);
        let enc = parts::fact(&tr("redis.key.encoding"));
        let mem = parts::fact(&tr("redis.key.memory"));
        let len = parts::fact(&tr("redis.key.length"));
        for f in [&enc.0, &mem.0, &len.0] {
            f.set_visible(false);
            f.set_margin_start(4);
            bar.append(f);
        }
        bar.append(&util::spacer());
        if ctx.conn.is_prod() {
            bar.append(&util::badge(&tr("explorer.env.prod"), "danger"));
        }
        let ro_badge = util::badge(&tr("table.readOnly"), "");
        ro_badge.set_visible(false);
        bar.append(&ro_badge);
        let spinner = gtk::Spinner::new();
        spinner.set_visible(false);
        bar.append(&spinner);
        let refresh_btn = util::icon_button("refresh", &tr("common.refresh"));
        let rename_btn = util::icon_button("edit", &tr("redis.key.rename"));
        let delete_btn = util::icon_button("trash", &tr("redis.key.delete"));
        let export_btn = util::icon_button("download", &tr("table.export"));
        let import_btn = util::icon_button("upload", &tr("table.import"));
        let console_btn = util::icon_button("terminal", &tr("table.openConsole"));
        for b in [&refresh_btn, &rename_btn, &delete_btn, &export_btn, &import_btn, &console_btn] {
            bar.append(b);
        }
        rename_btn.set_visible(false);
        delete_btn.set_visible(false);
        import_btn.set_visible(false);
        root.append(&bar);
        let body = util::vbox(0);
        body.set_vexpand(true);
        body.set_hexpand(true);
        let sp = util::spinner();
        sp.set_halign(gtk::Align::Center);
        sp.set_valign(gtk::Align::Center);
        sp.set_vexpand(true);
        sp.set_size_request(24, 24);
        body.append(&sp);
        root.append(&body);

        let limit = ctx_limit();
        let v = Rc::new(KeyView {
            root: root.downgrade(),
            server: ctx.server.clone(),
            conn: ctx.conn.clone(),
            db: ctx.db.clone(),
            key: RefCell::new(ctx.table.clone()),
            ctx: ctx.clone(),
            offline,
            result: RefCell::new(None),
            info: RefCell::new(None),
            error: RefCell::new(String::new()),
            gone: Cell::new(false),
            loading: Cell::new(false),
            seq: Cell::new(0),
            built_kind: RefCell::new(String::new()),
            where_: RefCell::new(String::new()),
            sort_dir: RefCell::new("asc".into()),
            limit: Cell::new(limit),
            offset: Cell::new(0),
            cursor: RefCell::new(String::new()),
            cursor_stack: RefCell::new(Vec::new()),
            base_stack: RefCell::new(Vec::new()),
            row_base: Cell::new(0),
            changes: Cell::new(0),
            editor_dirty: Cell::new(false),
            submitting: Cell::new(false),
            show_groups: Cell::new(true),
            type_badge,
            name_label,
            head_sep,
            ttl_btn: ttl_btn.clone(),
            ttl_label,
            enc,
            mem,
            len,
            ro_badge,
            spinner,
            rename_btn: rename_btn.clone(),
            delete_btn: delete_btn.clone(),
            import_btn: import_btn.clone(),
            body,
            string_ed: RefCell::new(None),
            json_ed: RefCell::new(None),
            coll: RefCell::new(None),
        });
        parts::keep(&root, "lemi-rd-keyview", v.clone());
        // 键操作
        let act = |b: &gtk::Button, f: fn(&Rc<KeyView>)| {
            let w = Rc::downgrade(&v);
            b.connect_clicked(move |_| {
                if let Some(v) = w.upgrade() {
                    f(&v);
                }
            });
        };
        act(&copy_btn, |v| {
            util::copy_text(&v.key.borrow());
            util::toast_info(&tr("common.copied"));
        });
        act(&ttl_btn, |v| v.ttl_dialog());
        act(&refresh_btn, |v| v.reload(true));
        act(&rename_btn, |v| v.rename_dialog());
        act(&delete_btn, |v| v.delete_key());
        act(&export_btn, |v| {
            let key = v.key.borrow().clone();
            crate::features::dataio::export_dialog(&v.server, &v.conn, &v.db, Some(&key), "", "", None);
        });
        act(&import_btn, |v| {
            let key = v.key.borrow().clone();
            crate::features::dataio::import_dialog(&v.server, &v.conn, &v.db, &key);
        });
        act(&console_btn, |v| v.open_console());
        // 智能体读视图状态
        {
            let w = Rc::downgrade(&v);
            ctx.read_state.replace(Some(Rc::new(move |n| w.upgrade().map(|v| v.state(n)).unwrap_or(Value::Null))));
        }
        if !offline {
            v.reload(true);
        }
        (root, v)
    }

    fn parent(&self) -> Option<gtk::Window> {
        self.root.upgrade().and_then(|r| util::root_window(&r))
    }

    fn info_v(&self) -> Value {
        self.info.borrow().clone().unwrap_or(Value::Null)
    }

    fn result_v(&self) -> Value {
        self.result.borrow().clone().unwrap_or(Value::Null)
    }

    pub fn kind(&self) -> &'static str {
        match self.info.borrow().as_ref() {
            Some(i) => model::key_kind(api::s(i, "type")),
            None => "",
        }
    }

    /// 能编辑：结果可编辑且用户对连接有写权限。
    fn editable(&self) -> bool {
        self.result.borrow().as_ref().and_then(|r| r.get("editable")).and_then(|e| e.get("ok")).and_then(Value::as_bool).unwrap_or(false) && self.conn.can_write()
    }

    fn supports_where(&self) -> bool {
        matches!(self.kind(), "hash" | "set" | "zset")
    }

    fn supports_order(&self) -> bool {
        let k = self.kind();
        k == "stream" || (k == "zset" && self.where_.borrow().trim().is_empty())
    }

    fn order_by(&self) -> String {
        let dir = self.sort_dir.borrow().clone();
        match self.kind() {
            "stream" => format!("id:{dir}"),
            "zset" if self.where_.borrow().trim().is_empty() => format!("score:{dir}"),
            _ => String::new(),
        }
    }

    fn cols(&self) -> Vec<ResultColumn> {
        self.result.borrow().as_ref().and_then(|r| r.get("columns")).and_then(|c| serde_json::from_value(c.clone()).ok()).unwrap_or_default()
    }

    fn rows(&self) -> Vec<Vec<Value>> {
        self.result.borrow().as_ref().and_then(|r| r.get("rows")).and_then(|c| serde_json::from_value(c.clone()).ok()).unwrap_or_default()
    }

    fn result_cursor(&self) -> String {
        self.result.borrow().as_ref().map(|r| api::s(r, "cursor").to_string()).unwrap_or_default()
    }

    fn cursor_paging(&self) -> bool {
        !self.cursor.borrow().is_empty() || !self.result_cursor().is_empty()
    }

    fn row_offset(&self) -> i64 {
        if self.cursor_paging() {
            self.row_base.get()
        } else {
            self.offset.get()
        }
    }

    fn sync_dirty(&self) {
        (self.ctx.set_dirty)(self.changes.get() > 0 || self.editor_dirty.get());
    }

    // ---------- 加载 ----------

    /// 有没提交的修改时先确认放弃。
    async fn confirm_discard(&self) -> bool {
        if self.changes.get() == 0 && !self.editor_dirty.get() {
            return true;
        }
        dialogs::confirm(self.parent().as_ref(), &tr("table.discardTitle"), &trf!("table.discardHint", n = self.changes.get().max(1)), &tr("table.discard"), true).await
    }

    /// 重新加载（有未提交的修改时先确认）；`keep` 保留当前页。
    pub fn reload(self: &Rc<Self>, keep: bool) {
        let me = self.clone();
        glib::spawn_future_local(async move { me.load(keep, false).await });
    }

    pub async fn load(self: &Rc<Self>, keep: bool, force: bool) {
        if self.offline {
            return;
        }
        if !force && !self.confirm_discard().await {
            return;
        }
        if !keep {
            self.offset.set(0);
            self.cursor.replace(String::new());
            self.cursor_stack.borrow_mut().clear();
            self.base_stack.borrow_mut().clear();
            self.row_base.set(0);
        }
        let seq = self.seq.get() + 1;
        self.seq.set(seq);
        self.set_loading(true);
        let mut body = json!({"db": self.db, "table": *self.key.borrow(), "limit": self.limit.get(), "offset": self.offset.get()});
        // 第一次加载还不知道类型：按类型才有的过滤与排序等拿到类型后再带
        if self.info.borrow().is_some() {
            let w = self.where_.borrow().trim().to_string();
            if self.supports_where() && !w.is_empty() {
                body["where"] = json!(w);
            }
            let ob = self.order_by();
            if !ob.is_empty() {
                body["order_by"] = json!(ob);
            }
        }
        let cur = self.cursor.borrow().clone();
        if !cur.is_empty() {
            body["cursor"] = json!(cur);
        }
        let r = api::post(&self.server, &format!("/connections/{}/data/query", api::enc(&self.conn.id)), body).await;
        if seq != self.seq.get() {
            return;
        }
        self.set_loading(false);
        match r {
            Ok(v) => {
                let first = self.info.borrow().is_none();
                self.show_response(&v);
                // 恢复的标签带着过滤或倒序：知道类型以后按它重新取
                if first && ((self.supports_where() && !self.where_.borrow().trim().is_empty()) || self.order_by().ends_with(":desc")) {
                    Box::pin(self.load(false, true)).await;
                }
            }
            Err(e) if e.status == 404 => {
                self.gone.set(true);
                self.error.replace(String::new());
                self.result.replace(None);
                self.render();
            }
            Err(e) => {
                self.error.replace(e.text());
                self.render();
            }
        }
    }

    fn set_loading(&self, on: bool) {
        self.loading.set(on);
        self.spinner.set_visible(on);
        if on {
            self.spinner.start();
        } else {
            self.spinner.stop();
        }
    }

    /// 装入 /data/query 的响应（`{result, key_info}`）并重画；自测直接调用。
    pub fn show_response(self: &Rc<Self>, v: &Value) {
        self.result.replace(v.get("result").cloned());
        self.info.replace(v.get("key_info").cloned().filter(|i| !i.is_null()));
        self.gone.set(false);
        self.error.replace(String::new());
        self.editor_dirty.set(false);
        self.changes.set(0);
        self.render();
        self.sync_dirty();
    }

    fn page(self: &Rc<Self>, dir: i32) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            if !me.confirm_discard().await {
                return;
            }
            if dir > 0 {
                let rc = me.result_cursor();
                if !rc.is_empty() {
                    let cur = me.cursor.borrow().clone();
                    me.cursor_stack.borrow_mut().push(cur);
                    me.base_stack.borrow_mut().push(me.row_base.get());
                    me.row_base.set(me.row_base.get() + me.rows().len() as i64);
                    me.cursor.replace(rc);
                } else {
                    me.offset.set(me.offset.get() + me.limit.get());
                }
            } else if !me.cursor_stack.borrow().is_empty() {
                let c = me.cursor_stack.borrow_mut().pop().unwrap_or_default();
                me.cursor.replace(c);
                let b = me.base_stack.borrow_mut().pop().unwrap_or(0);
                me.row_base.set(b);
            } else {
                me.offset.set((me.offset.get() - me.limit.get()).max(0));
            }
            me.load(true, true).await;
        });
    }

    // ---------- 显示 ----------

    fn render(self: &Rc<Self>) {
        self.render_head();
        let err = self.error.borrow().clone();
        if !err.is_empty() {
            let bx = util::vbox(10);
            let l = util::message_box("error", &err);
            util::margin(&l, 16);
            bx.append(&l);
            let retry = util::button(Some("refresh"), &tr("common.refresh"));
            retry.set_halign(gtk::Align::Center);
            let w = Rc::downgrade(self);
            retry.connect_clicked(move |_| {
                if let Some(v) = w.upgrade() {
                    v.reload(true);
                }
            });
            bx.append(&retry);
            self.show_body(bx.upcast(), "");
            return;
        }
        if self.gone.get() {
            let bx = util::empty_state("key", "", &tr("redis.key.gone"));
            let b = util::button(Some("refresh"), &tr("common.refresh"));
            b.set_halign(gtk::Align::Center);
            let w = Rc::downgrade(self);
            b.connect_clicked(move |_| {
                if let Some(v) = w.upgrade() {
                    glib::spawn_future_local(async move { v.load(false, true).await });
                }
            });
            bx.append(&b);
            self.show_body(bx.upcast(), "");
            return;
        }
        if self.info.borrow().is_none() {
            return;
        }
        let kind = self.kind();
        let editable = self.editable();
        let rows = self.rows();
        let first_cell = rows.first().and_then(|r| r.first()).cloned().unwrap_or(Value::Null);
        match kind {
            "string" => {
                let ed = self.string_editor();
                ed.set_editable(editable);
                ed.set_value(first_cell);
                self.show_body(ed.root.clone().upcast(), kind);
            }
            "json" => {
                let ed = self.json_editor();
                ed.set_editable(editable);
                ed.set_value(first_cell);
                self.show_body(ed.root.clone().upcast(), kind);
            }
            k if model::is_collection(k) => {
                let pane = self.coll_pane(k);
                self.update_coll(&pane);
                self.show_body(pane.root.clone().upcast(), kind);
            }
            _ => {
                let t = api::s(&self.info_v(), "type").to_string();
                let bx = util::empty_state("key", "", &tr("redis.key.otherType").replace("{type}", &t));
                let b = util::button(Some("terminal"), &tr("table.openConsole"));
                b.set_halign(gtk::Align::Center);
                let w = Rc::downgrade(self);
                b.connect_clicked(move |_| {
                    if let Some(v) = w.upgrade() {
                        v.open_console();
                    }
                });
                bx.append(&b);
                self.show_body(bx.upcast(), "other");
            }
        }
    }

    /// 换主体内容（同一个控件已经在里面时不动）。
    fn show_body(&self, w: gtk::Widget, kind: &str) {
        if self.body.first_child().as_ref() != Some(&w) {
            util::clear_box(&self.body);
            w.set_vexpand(true);
            self.body.append(&w);
        }
        self.built_kind.replace(kind.to_string());
    }

    fn render_head(&self) {
        let key = self.key.borrow().clone();
        self.name_label.set_text(&key);
        self.name_label.set_tooltip_text(Some(&key));
        let info = self.info.borrow().clone();
        let editable = self.editable();
        let has = info.is_some() && !self.gone.get();
        self.type_badge.set_visible(has);
        self.head_sep.set_visible(has);
        self.ttl_btn.set_visible(has);
        if let Some(i) = info.as_ref().filter(|_| has) {
            let t = api::s(i, "type");
            self.type_badge.set_text(&model::kind_label(model::key_kind(t), t));
            self.ttl_label.set_text(&model::ttl_text(api::i(i, "ttl")));
            self.ttl_btn.set_sensitive(editable);
            self.ttl_btn.set_tooltip_text(if editable { Some(tr("redis.key.setTtl")) } else { None }.as_deref());
            let enc = api::s(i, "encoding");
            self.enc.1.set_text(enc);
            self.enc.0.set_visible(!enc.is_empty());
            let mem = api::i(i, "memory");
            self.mem.1.set_text(&util::format_bytes(mem as f64));
            self.mem.0.set_visible(mem > 0);
            self.len.1.set_text(&model::int(api::i(i, "length")));
            self.len.0.set_visible(true);
        } else {
            self.enc.0.set_visible(false);
            self.mem.0.set_visible(false);
            self.len.0.set_visible(false);
        }
        let res = self.result.borrow().clone();
        let ro = res.is_some() && !editable && !self.gone.get();
        self.ro_badge.set_visible(ro);
        let reason = res.as_ref().and_then(|r| r.get("editable")).map(|e| api::s(e, "reason").to_string()).unwrap_or_default();
        self.ro_badge.set_tooltip_text(if reason.is_empty() { None } else { Some(reason.as_str()) });
        self.rename_btn.set_visible(editable);
        self.delete_btn.set_visible(editable);
        self.import_btn.set_visible(editable && model::is_collection(self.kind()));
    }

    fn string_editor(self: &Rc<Self>) -> Rc<StringEditor> {
        if let Some(ed) = self.string_ed.borrow().clone() {
            return ed;
        }
        let ed = StringEditor::new(self.editable());
        let w = Rc::downgrade(self);
        ed.connect_save(Rc::new(move |v, old, dry| {
            if let Some(kv) = w.upgrade() {
                let mut ch = json!({"op": "update", "key": {}, "set": {"value": v}});
                if let Some(o) = old {
                    ch["old"] = json!({"value": o});
                }
                kv.spawn_commit(vec![ch], dry, true);
            }
        }));
        let w = Rc::downgrade(self);
        ed.connect_dirty(move |d| {
            if let Some(kv) = w.upgrade() {
                kv.editor_dirty.set(d);
                kv.sync_dirty();
            }
        });
        let w = Rc::downgrade(self);
        ed.set_load_full(Rc::new(move || {
            let w = w.clone();
            Box::pin(async move {
                let Some(kv) = w.upgrade() else { return Err(RpcError::canceled()) };
                kv.load_cell("value", json!({})).await
            })
        }));
        self.string_ed.replace(Some(ed.clone()));
        ed
    }

    fn json_editor(self: &Rc<Self>) -> Rc<JsonDocEditor> {
        if let Some(ed) = self.json_ed.borrow().clone() {
            return ed;
        }
        let ed = JsonDocEditor::new(self.editable());
        let w = Rc::downgrade(self);
        ed.connect_save(Rc::new(move |doc, old, dry| {
            if let Some(kv) = w.upgrade() {
                let mut ch = json!({"op": "update", "key": {}, "set": {"json": {"$json": doc}}});
                if let Some(o) = old {
                    ch["old"] = json!({"json": o});
                }
                kv.spawn_commit(vec![ch], dry, true);
            }
        }));
        let w = Rc::downgrade(self);
        ed.connect_dirty(move |d| {
            if let Some(kv) = w.upgrade() {
                kv.editor_dirty.set(d);
                kv.sync_dirty();
            }
        });
        let w = Rc::downgrade(self);
        ed.set_load_full(Rc::new(move || {
            let w = w.clone();
            Box::pin(async move {
                let Some(kv) = w.upgrade() else { return Err(RpcError::canceled()) };
                kv.load_cell("json", json!({})).await
            })
        }));
        self.json_ed.replace(Some(ed.clone()));
        ed
    }

    // ---------- 集合类型的表格区 ----------

    fn coll_pane(self: &Rc<Self>, kind: &str) -> Rc<CollPane> {
        if self.built_kind.borrow().as_str() == kind {
            if let Some(p) = self.coll.borrow().clone() {
                return p;
            }
        }
        let p = self.build_coll(kind);
        self.coll.replace(Some(p.clone()));
        p
    }

    fn build_coll(self: &Rc<Self>, kind: &str) -> Rc<CollPane> {
        let root = util::vbox(0);
        let sub = util::hbox(4);
        sub.add_css_class("lemi-rd-sub");
        // 表格编辑
        let edit_box = util::hbox(2);
        let add = util::icon_button("row-add", &tr("grid.addRow"));
        let del = util::icon_button("row-remove", &tr("grid.deleteRows"));
        let revert_btn = util::icon_button("undo", &tr("table.revertAll"));
        let preview_btn = util::icon_button("code", &tr("table.previewCmd"));
        let submit_btn = util::button(Some("check"), &tr("table.submit"));
        for b in [&add, &del, &revert_btn, &preview_btn, &submit_btn] {
            edit_box.append(b);
        }
        sub.append(&edit_box);
        // 列表：插入首尾
        let list_box = util::hbox(2);
        list_box.append(&gtk::Separator::new(gtk::Orientation::Vertical));
        let push_head = util::button(Some("arrow-up"), &tr("redis.table.pushHead"));
        let push_tail = util::button(Some("arrow-down"), &tr("redis.table.pushTail"));
        push_head.add_css_class("flat");
        push_tail.add_css_class("flat");
        list_box.append(&push_head);
        list_box.append(&push_tail);
        sub.append(&list_box);
        // Stream：添加 / 删除条目
        let stream_box = util::hbox(2);
        let add_entry = util::button(Some("plus"), &tr("redis.table.addEntry"));
        let del_entries = util::button(Some("trash"), &tr("redis.table.deleteEntries"));
        add_entry.add_css_class("flat");
        del_entries.add_css_class("flat");
        stream_box.append(&add_entry);
        stream_box.append(&del_entries);
        sub.append(&stream_box);
        // 字段 / 成员模式
        if matches!(kind, "hash" | "set" | "zset") {
            let fb = util::hbox(0);
            fb.add_css_class("lemi-rd-filter");
            fb.set_hexpand(true);
            fb.set_valign(gtk::Align::Center);
            let kw = gtk::Label::new(Some(&tr(if kind == "hash" { "redis.table.filterField" } else { "redis.table.filterMember" })));
            kw.add_css_class("lemi-rd-filter-kw");
            fb.append(&kw);
            let fe = util::entry(&self.where_.borrow(), &tr("redis.table.filterPh"));
            fe.add_css_class("lemi-mono");
            fe.set_hexpand(true);
            fb.append(&fe);
            let tip = util::info_tip(&tr("redis.table.filterHelp"));
            tip.set_margin_end(4);
            fb.append(&tip);
            sub.append(&fb);
            let w = Rc::downgrade(self);
            fe.connect_activate(move |e| {
                if let Some(v) = w.upgrade() {
                    v.where_.replace(e.text().to_string());
                    v.reload(false);
                }
            });
        } else {
            sub.append(&util::spacer());
        }
        // 排序
        let order = if matches!(kind, "zset" | "stream") {
            let o = if kind == "stream" {
                parts::opts(&[("asc", tr("redis.table.idAsc")), ("desc", tr("redis.table.idDesc"))])
            } else {
                parts::opts(&[("asc", tr("redis.table.scoreAsc")), ("desc", tr("redis.table.scoreDesc"))])
            };
            let s = Switch::new(&o, &self.sort_dir.borrow());
            s.widget.set_margin_start(6);
            sub.append(&s.widget);
            let w = Rc::downgrade(self);
            s.connect_changed(move |val| {
                let Some(v) = w.upgrade() else { return };
                let val = val.to_string();
                glib::spawn_future_local(async move {
                    if !v.confirm_discard().await {
                        let cur = v.sort_dir.borrow().clone();
                        if let Some(p) = v.coll.borrow().as_ref().and_then(|p| p.order.clone()) {
                            p.set_value(&cur);
                        }
                        return;
                    }
                    v.sort_dir.replace(val);
                    v.load(false, true).await;
                });
            });
            Some(s)
        } else {
            None
        };
        // 消费组侧栏开关
        let groups_btn = if kind == "stream" {
            let b = gtk::ToggleButton::new();
            b.set_child(Some(&crate::core::icons::image("panel-right", 16)));
            b.add_css_class("flat");
            b.set_tooltip_text(Some(&tr("redis.groups.title")));
            b.set_active(self.show_groups.get());
            sub.append(&b);
            Some(b)
        } else {
            None
        };
        root.append(&sub);
        // 表格 + 侧栏
        let area = util::hbox(0);
        area.set_vexpand(true);
        let grid = DataGrid::new();
        grid.set_context("redis", "redis", &self.db, &self.key.borrow());
        area.append(&grid.root);
        let groups = if kind == "stream" {
            let g = GroupsPanel::new();
            g.root.set_visible(self.show_groups.get());
            area.append(&g.root);
            let w = Rc::downgrade(self);
            g.connect_create(move || {
                if let Some(v) = w.upgrade() {
                    v.group_dialog();
                }
            });
            let w = Rc::downgrade(self);
            g.connect_destroy(move |name| {
                if let Some(v) = w.upgrade() {
                    v.destroy_group(name);
                }
            });
            Some(g)
        } else {
            None
        };
        root.append(&area);
        // 状态栏
        let status = util::hbox(6);
        status.add_css_class("lemi-resultbar");
        let status_range = util::label("");
        status_range.add_css_class("numeric");
        let status_dur = util::muted_line("");
        let status_pending = util::label("");
        status_pending.add_css_class("lemi-warning");
        status.append(&status_range);
        status.append(&status_dur);
        status.append(&status_pending);
        status.append(&util::spacer());
        let sizes: Vec<(String, String)> = PAGE_SIZES.iter().map(|s| (s.to_string(), s.to_string())).collect();
        let page_dd = util::dropdown(&sizes, &self.limit.get().to_string());
        page_dd.set_tooltip_text(Some(&tr("redis.table.pageSize")));
        status.append(&page_dd);
        let prev = util::icon_button("chevron-left", &tr("table.prev"));
        let next = util::icon_button("chevron-right", &tr("table.next"));
        status.append(&prev);
        status.append(&next);
        root.append(&status);

        let pane = Rc::new(CollPane {
            root,
            edit_box,
            submit_btn: submit_btn.clone(),
            revert_btn: revert_btn.clone(),
            preview_btn: preview_btn.clone(),
            list_box,
            stream_box,
            order,
            groups_btn: groups_btn.clone(),
            grid: grid.clone(),
            groups: groups.clone(),
            status_range,
            status_dur,
            status_pending,
            page_dd: page_dd.clone(),
            prev: prev.clone(),
            next: next.clone(),
        });
        // 事件
        let act = |b: &gtk::Button, f: fn(&Rc<KeyView>)| {
            let w = Rc::downgrade(self);
            b.connect_clicked(move |_| {
                if let Some(v) = w.upgrade() {
                    f(&v);
                }
            });
        };
        act(&add, |v| {
            if let Some(p) = v.coll.borrow().clone() {
                p.grid.add_row();
            }
        });
        act(&del, |v| {
            if let Some(p) = v.coll.borrow().clone() {
                p.grid.delete_selected();
            }
        });
        act(&revert_btn, |v| {
            if let Some(p) = v.coll.borrow().clone() {
                p.grid.revert_all();
            }
        });
        act(&preview_btn, |v| v.spawn_submit_grid(true));
        act(&submit_btn, |v| v.spawn_submit_grid(false));
        act(&push_head, |v| v.push_dialog(true));
        act(&push_tail, |v| v.push_dialog(false));
        act(&add_entry, |v| v.entry_dialog());
        act(&del_entries, |v| v.delete_entries());
        act(&prev, |v| v.page(-1));
        act(&next, |v| v.page(1));
        if let Some(b) = &groups_btn {
            let w = Rc::downgrade(self);
            b.connect_toggled(move |b| {
                if let Some(v) = w.upgrade() {
                    v.show_groups.set(b.is_active());
                    if let Some(g) = v.coll.borrow().as_ref().and_then(|p| p.groups.clone()) {
                        g.root.set_visible(b.is_active());
                    }
                }
            });
        }
        let w = Rc::downgrade(self);
        page_dd.connect_selected_notify(move |dd| {
            if let Some(v) = w.upgrade() {
                let n = PAGE_SIZES[(dd.selected() as usize).min(PAGE_SIZES.len() - 1)];
                if n != v.limit.get() {
                    v.limit.set(n);
                    v.reload(false);
                }
            }
        });
        let w = Rc::downgrade(self);
        grid.connect_changed(move |n| {
            if let Some(v) = w.upgrade() {
                v.changes.set(n);
                v.render_status();
                v.sync_dirty();
            }
        });
        let w = Rc::downgrade(self);
        grid.connect_submit(move || {
            if let Some(v) = w.upgrade() {
                v.spawn_submit_grid(false);
            }
        });
        let w = Rc::downgrade(self);
        grid.set_load_full(Rc::new(move |r, c| {
            let w = w.clone();
            Box::pin(async move {
                let Some(v) = w.upgrade() else { return Err(RpcError::canceled()) };
                v.load_full(r, c).await
            })
        }));
        pane
    }

    fn update_coll(&self, pane: &CollPane) {
        let kind = self.kind();
        let editable = self.editable();
        let grid_editable = editable && matches!(kind, "hash" | "list" | "set" | "zset");
        let res = self.result_v();
        let key_cols: Vec<String> = res.get("editable").and_then(|e| e.get("key")).and_then(Value::as_array).map(|a| a.iter().filter_map(|x| x.as_str().map(String::from)).collect()).unwrap_or_default();
        pane.grid.set_context("redis", "redis", &self.db, &self.key.borrow());
        pane.grid.set_row_offset(self.row_offset().max(0) as usize);
        pane.grid.set_data(&self.cols(), self.rows(), grid_editable, key_cols);
        if kind == "list" {
            // 列表的位置列不能改
            let mut m = pane.grid.view.model_mut();
            for c in m.cols.iter_mut() {
                if c.origin == "index" {
                    c.readonly = true;
                }
            }
            drop(m);
            pane.grid.view.refresh();
        }
        pane.edit_box.set_visible(grid_editable);
        pane.list_box.set_visible(kind == "list" && editable);
        pane.stream_box.set_visible(kind == "stream" && editable);
        if let Some(o) = &pane.order {
            o.widget.set_visible(self.supports_order());
            o.set_value(&self.sort_dir.borrow());
        }
        if let Some(g) = &pane.groups {
            let groups = self.info_v().get("extra").and_then(|e| e.get("groups")).and_then(Value::as_array).cloned().unwrap_or_default();
            g.set_groups(groups, editable);
            g.root.set_visible(self.show_groups.get());
        }
        if let Some(b) = &pane.groups_btn {
            b.set_active(self.show_groups.get());
        }
        let li = PAGE_SIZES.iter().position(|s| *s == self.limit.get()).unwrap_or(1);
        if pane.page_dd.selected() as usize != li {
            pane.page_dd.set_selected(li as u32);
        }
        self.render_status();
    }

    fn render_status(&self) {
        let Some(pane) = self.coll.borrow().clone() else { return };
        let res = self.result_v();
        let n = api::arr(&res, "rows").len() as i64;
        let more = api::b(&res, "has_more");
        let base = self.row_offset();
        let range = if n == 0 { "0".to_string() } else { format!("{}–{}", model::int(base + 1), model::int(base + n)) };
        pane.status_range.set_text(&format!("{range}{} {}", if more { "+" } else { "" }, tr("table.rows")));
        pane.status_dur.set_text(&format!("· {} ms", api::i(&res, "duration_ms")));
        let c = self.changes.get();
        pane.status_pending.set_text(&if c > 0 { format!("· {}", trf!("table.pending", n = c)) } else { String::new() });
        pane.status_pending.set_visible(c > 0);
        let can_prev = if self.cursor_paging() { !self.cursor_stack.borrow().is_empty() } else { self.offset.get() > 0 };
        pane.prev.set_sensitive(can_prev);
        pane.next.set_sensitive(more);
        let busy = self.submitting.get();
        pane.submit_btn.set_sensitive(c > 0 && !busy);
        pane.preview_btn.set_sensitive(c > 0 && !busy);
        pane.revert_btn.set_sensitive(c > 0);
        if let Some(l) = pane.submit_btn.child().and_then(|b| b.last_child()).and_downcast::<gtk::Label>() {
            l.set_text(&if c > 0 { format!("{} {c}", tr("table.submit")) } else { tr("table.submit") });
        }
        if c > 0 {
            pane.submit_btn.add_css_class("suggested-action");
        } else {
            pane.submit_btn.remove_css_class("suggested-action");
        }
    }

    // ---------- 提交 ----------

    async fn request(&self, changes: &[Value], dry: bool) -> RpcResult {
        let body = json!({"db": self.db, "table": *self.key.borrow(), "changes": changes, "dry_run": dry});
        api::post(&self.server, &format!("/connections/{}/data/apply", api::enc(&self.conn.id)), body).await
    }

    fn set_submitting(&self, on: bool) {
        self.submitting.set(on);
        if let Some(ed) = self.string_ed.borrow().as_ref() {
            ed.set_saving(on);
        }
        if let Some(ed) = self.json_ed.borrow().as_ref() {
            ed.set_saving(on);
        }
        self.render_status();
    }

    /// 提交一组修改；成功返回 true（`reload` 时重新加载当前页）。
    async fn apply_now(self: &Rc<Self>, changes: Vec<Value>, reload: bool) -> bool {
        if changes.is_empty() || self.submitting.get() {
            return false;
        }
        self.set_submitting(true);
        let r = self.request(&changes, false).await;
        self.set_submitting(false);
        match r {
            Ok(v) => {
                let atomic = v.get("atomic").and_then(Value::as_bool) != Some(false);
                let failed = v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
                if failed >= 0 {
                    let applied = api::i(&v, "applied");
                    let err = api::s(&v, "error").to_string();
                    if !atomic && applied > 0 {
                        util::toast_error(&trf!("table.applyFailedPartial", n = failed + 1, applied = applied, err = err));
                        Box::pin(self.load(true, true)).await;
                    } else {
                        util::toast_error(&trf!(if atomic { "table.applyFailed" } else { "table.applyFailedNone" }, n = failed + 1, err = err));
                    }
                    return false;
                }
                util::toast_ok(&trf!("table.applied", n = api::i(&v, "applied")));
                if reload {
                    Box::pin(self.load(true, true)).await;
                }
                true
            }
            Err(e) => {
                util::toast_error(&e.text());
                false
            }
        }
    }

    /// 将执行的命令（dry_run 的结果）；用户点「提交」时返回 true。
    async fn preview(&self, v: &Value) -> bool {
        let stmts = parts::statements(v);
        let atomic = v.get("atomic").and_then(Value::as_bool) != Some(false);
        let d = dialogs::Dialog::new(self.parent().as_ref(), &tr("table.previewCmd"), 720);
        d.window.set_default_height(440);
        if !atomic && stmts.len() > 1 {
            d.content.append(&parts::note_line("warning", &tr("table.nonAtomic"), "warning"));
        }
        let code = parts::code_view(&stmts.join("\n"), 300);
        code.set_vexpand(true);
        d.content.append(&code);
        d.add_button(&tr("common.close"), "close", "");
        let sub = d.add_button(&tr("table.submit"), "submit", "primary");
        d.set_default(&sub);
        let r = d.run().await;
        d.close();
        r.as_deref() == Some("submit")
    }

    async fn prod_ok(&self, n: usize) -> bool {
        if !self.conn.is_prod() {
            return true;
        }
        dialogs::confirm(self.parent().as_ref(), &tr("table.prodTitle"), &trf!("table.prodHint", n = n, name = self.conn.name), &tr("table.submit"), true).await
    }

    /// 提交：`dry` 时先看将执行的命令，确认后再提交；`prod` 时生产库再确认一次。
    async fn commit(self: &Rc<Self>, changes: Vec<Value>, dry: bool, prod: bool) -> bool {
        if changes.is_empty() {
            return false;
        }
        if dry {
            match self.request(&changes, true).await {
                Ok(v) => {
                    if !self.preview(&v).await {
                        return false;
                    }
                }
                Err(e) => {
                    util::toast_error(&e.text());
                    return false;
                }
            }
        }
        if prod && !self.prod_ok(changes.len()).await {
            return false;
        }
        self.apply_now(changes, true).await
    }

    fn spawn_commit(self: &Rc<Self>, changes: Vec<Value>, dry: bool, prod: bool) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            me.commit(changes, dry, prod).await;
        });
    }

    fn spawn_submit_grid(self: &Rc<Self>, dry: bool) {
        let me = self.clone();
        glib::spawn_future_local(async move { me.submit_grid(dry).await });
    }

    /// 表格的修改：核心生成变更集，列表的删除补上旧值，再提交（或先预览）。
    async fn submit_grid(self: &Rc<Self>, dry: bool) {
        let Some(pane) = self.coll.borrow().clone() else { return };
        if pane.grid.change_count() == 0 {
            return;
        }
        let body = match pane.grid.build_changes().await {
            Ok(b) => b,
            Err(e) => {
                util::toast_error(&e.text());
                return;
            }
        };
        let changes = body.get("changes").and_then(Value::as_array).cloned().unwrap_or_default();
        let changes = model::prepare_changes(self.kind(), changes, &self.cols(), &self.rows());
        self.commit(changes, dry, true).await;
    }

    async fn load_cell(&self, column: &str, key: Value) -> Result<Value, RpcError> {
        let body = json!({"db": self.db, "table": *self.key.borrow(), "column": column, "key": key});
        let v = api::post(&self.server, &format!("/connections/{}/data/cell", api::enc(&self.conn.id)), body).await?;
        Ok(v.get("value").cloned().unwrap_or(Value::Null))
    }

    /// 值面板「加载完整值」：按键列取这一格。
    async fn load_full(&self, r: usize, c: usize) -> Result<Value, RpcError> {
        let Some(pane) = self.coll.borrow().clone() else { return Err(RpcError::canceled()) };
        let (col, key) = {
            let m = pane.grid.view.model();
            let col = m.cols.get(c).map(|x| x.origin.clone()).unwrap_or_default();
            let mut key = serde_json::Map::new();
            for (k, v) in m.key_cols.iter().zip(m.key_values(r)) {
                key.insert(k.clone(), v);
            }
            (col, Value::Object(key))
        };
        self.load_cell(&col, key).await
    }

    // ---------- 键操作 ----------

    fn ttl_dialog(self: &Rc<Self>) {
        if !self.editable() {
            return;
        }
        let me = self.clone();
        glib::spawn_future_local(async move {
            let cur = api::i(&me.info_v(), "ttl");
            let d = dialogs::Dialog::new(me.parent().as_ref(), &tr("redis.key.setTtl"), 380);
            let e = util::entry(&if cur > 0 { cur.to_string() } else { String::new() }, "");
            e.add_css_class("lemi-mono");
            e.set_input_purpose(gtk::InputPurpose::Digits);
            e.set_activates_default(true);
            d.content.append(&parts::field(&tr("redis.key.ttlSeconds"), "", &e));
            let persist = util::button(Some("clock"), &tr("redis.key.persist"));
            persist.add_css_class("flat");
            d.footer_start.append(&persist);
            {
                let d2 = Rc::downgrade(&d);
                persist.connect_clicked(move |_| {
                    if let Some(d) = d2.upgrade() {
                        d.respond("persist");
                    }
                });
            }
            d.add_button(&tr("common.cancel"), "cancel", "");
            let ok = d.add_button(&tr("common.apply"), "ok", "primary");
            ok.set_sensitive(!e.text().trim().is_empty());
            {
                let ok = ok.downgrade();
                e.connect_changed(move |e| {
                    if let Some(ok) = ok.upgrade() {
                        ok.set_sensitive(!e.text().trim().is_empty());
                    }
                });
            }
            d.set_default(&ok);
            e.grab_focus();
            loop {
                let r = d.run().await;
                let sec: f64 = match r.as_deref() {
                    Some("persist") => -1.0,
                    Some("ok") => e.text().trim().parse().unwrap_or(f64::NAN),
                    _ => break,
                };
                if !sec.is_finite() || sec == 0.0 || (sec < 0.0 && sec != -1.0) {
                    util::toast_error(&tr("redis.key.badTtl"));
                    continue;
                }
                let ch = if sec < 0.0 { json!({"op": "persist"}) } else { json!({"op": "expire", "args": {"ttl": sec.floor() as i64}}) };
                if me.apply_now(vec![ch], true).await {
                    break;
                }
            }
            d.close();
        });
    }

    fn rename_dialog(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let key = me.key.borrow().clone();
            let d = dialogs::Dialog::new(me.parent().as_ref(), &tr("redis.key.renameTitle"), 460);
            let e = util::entry(&key, "");
            e.add_css_class("lemi-mono");
            e.set_activates_default(true);
            d.content.append(&parts::field(&tr("redis.key.newName"), "", &e));
            d.add_button(&tr("common.cancel"), "cancel", "");
            let ok = d.add_button(&tr("redis.key.rename"), "ok", "primary");
            {
                let ok = ok.downgrade();
                let k2 = key.clone();
                e.connect_changed(move |e| {
                    if let Some(ok) = ok.upgrade() {
                        ok.set_sensitive(!e.text().is_empty() && e.text() != k2);
                    }
                });
            }
            ok.set_sensitive(false);
            d.set_default(&ok);
            e.grab_focus();
            loop {
                if d.run().await.as_deref() != Some("ok") {
                    break;
                }
                let name = e.text().to_string();
                if name.is_empty() || name == key {
                    break;
                }
                if !me.prod_ok(1).await {
                    continue;
                }
                if !me.apply_now(vec![json!({"op": "rename", "args": {"new_name": name}})], false).await {
                    continue;
                }
                let old = me.key.replace(name.clone());
                (me.ctx.set_title)(&name);
                // 对象树里的键随之更新
                (me.ctx.changed)(&old);
                if let Some(p) = me.coll.borrow().as_ref() {
                    p.grid.set_context("redis", "redis", &me.db, &name);
                }
                me.render_head();
                d.close();
                me.load(false, true).await;
                return;
            }
            d.close();
        });
    }

    fn delete_key(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let key = me.key.borrow().clone();
            let parent = me.parent();
            // 先取将执行的命令（/actions drop 预览），显示在确认框里
            let sql = match parts::post_action(&me.server, &me.conn.id, "drop", &me.db, &key, None, false).await {
                Ok(v) => parts::statements(&v).join("\n"),
                Err(_) => String::new(),
            };
            let ok = dialogs::type_confirm(parent.as_ref(), &trf!("redis.key.deleteTitle", name = key), &tr("redis.key.deleteHint"), &tr("redis.key.typeToConfirm"), &key, &sql, &tr("redis.key.delete")).await;
            if !ok || !parts::confirm_prod(parent.as_ref(), &me.conn).await {
                return;
            }
            match parts::post_action(&me.server, &me.conn.id, "drop", &me.db, &key, None, true).await {
                Ok(r) => {
                    if r.get("failed_at").and_then(Value::as_i64).unwrap_or(-1) >= 0 {
                        let e = api::s(&r, "error");
                        util::toast_error(&if e.is_empty() { tr("redis.key.deleteFailed") } else { e.to_string() });
                        return;
                    }
                    util::toast_ok(&trf!("redis.key.deleted", name = key));
                    (me.ctx.changed)(&key);
                    me.changes.set(0);
                    me.editor_dirty.set(false);
                    me.sync_dirty();
                    me.close_own_tab();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 关掉自己所在的标签（键已删除）。
    fn close_own_tab(&self) {
        let (Some(wb), Some(root)) = (crate::app::workbench(), self.root.upgrade()) else { return };
        for t in wb.tabs() {
            let w = t.page.widget();
            if root.is_ancestor(&w) || w == root.clone().upcast::<gtk::Widget>() {
                wb.remove(&t.id);
                return;
            }
        }
    }

    fn open_console(&self) {
        let cmd = model::read_command(self.kind(), &self.key.borrow());
        crate::features::console::open(&self.server, &self.conn, &self.db, &cmd, false);
    }

    fn push_dialog(self: &Rc<Self>, head: bool) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let title = tr(if head { "redis.table.pushHead" } else { "redis.table.pushTail" });
            let d = dialogs::Dialog::new(me.parent().as_ref(), &title, 480);
            let (ov, tv) = parts::text_input("", 5);
            d.content.append(&parts::field(&tr("redis.table.element"), "", &ov));
            d.add_button(&tr("common.cancel"), "cancel", "");
            let ok = d.add_button(&tr("common.confirm"), "ok", "primary");
            d.set_default(&ok);
            tv.grab_focus();
            loop {
                if d.run().await.as_deref() != Some("ok") {
                    break;
                }
                let v = util::text_of(&tv);
                let op = if head { "lpush" } else { "rpush" };
                if me.apply_now(vec![json!({"op": op, "args": {"value": v}})], true).await {
                    break;
                }
            }
            d.close();
        });
    }

    fn entry_dialog(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let d = dialogs::Dialog::new(me.parent().as_ref(), &tr("redis.table.addEntry"), 560);
            let id = util::entry("*", &tr("redis.table.entryIdPh"));
            id.add_css_class("lemi-mono");
            d.content.append(&parts::field(&tr("redis.table.entryId"), "", &id));
            let pairs = parts::PairsEditor::new(&tr("redis.table.field"), &tr("redis.table.value"), &tr("redis.table.addField"));
            d.content.append(&pairs.root);
            d.add_button(&tr("common.cancel"), "cancel", "");
            let ok = d.add_button(&tr("redis.table.addEntry"), "ok", "primary");
            d.set_default(&ok);
            loop {
                if d.run().await.as_deref() != Some("ok") {
                    break;
                }
                // [[字段, 值], …]：按填写的顺序写入，同名字段也都保留
                let mut fields: Vec<Value> = Vec::new();
                let mut bad = "";
                for (a, b) in pairs.values() {
                    if a.is_empty() && b.is_empty() {
                        continue;
                    }
                    if a.is_empty() {
                        bad = "redis.newKey.needField";
                        break;
                    }
                    fields.push(json!([a, b]));
                }
                if bad.is_empty() && fields.is_empty() {
                    bad = "redis.newKey.needValue";
                }
                if !bad.is_empty() {
                    util::toast_error(&tr(bad));
                    continue;
                }
                let idv = id.text().trim().to_string();
                let ch = json!({"op": "xadd", "args": {"id": if idv.is_empty() { "*".to_string() } else { idv }, "fields": fields}});
                if me.apply_now(vec![ch], true).await {
                    break;
                }
            }
            d.close();
        });
    }

    fn delete_entries(self: &Rc<Self>) {
        let Some(pane) = self.coll.borrow().clone() else { return };
        let ids: Vec<String> = {
            let m = pane.grid.view.model();
            let Some(idc) = m.cols.iter().position(|c| c.origin == "id") else { return };
            pane.grid.view.selected_rows().into_iter().filter_map(|r| m.value(r, idc).and_then(Value::as_str).map(String::from)).collect()
        };
        if ids.is_empty() {
            return;
        }
        let me = self.clone();
        glib::spawn_future_local(async move {
            let mut msg = ids.iter().take(5).cloned().collect::<Vec<_>>().join("\n");
            if ids.len() > 5 {
                msg.push_str("\n…");
            }
            if !dialogs::confirm(me.parent().as_ref(), &trf!("redis.table.deleteEntriesTitle", n = ids.len()), &msg, &tr("common.delete"), true).await {
                return;
            }
            if !me.prod_ok(ids.len()).await {
                return;
            }
            me.apply_now(ids.iter().map(|id| json!({"op": "xdel", "args": {"id": id}})).collect(), true).await;
        });
    }

    fn group_dialog(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let d = dialogs::Dialog::new(me.parent().as_ref(), &tr("redis.groups.create"), 440);
            let name = util::entry("", "");
            name.add_css_class("lemi-mono");
            d.content.append(&parts::field(&tr("redis.groups.name"), "", &name));
            let id = util::entry("$", "");
            id.add_css_class("lemi-mono");
            id.set_activates_default(true);
            d.content.append(&parts::field(&tr("redis.groups.startId"), &tr("redis.groups.startIdHelp"), &id));
            d.add_button(&tr("common.cancel"), "cancel", "");
            let ok = d.add_button(&tr("redis.groups.create"), "ok", "primary");
            ok.set_sensitive(false);
            {
                let ok = ok.downgrade();
                name.connect_changed(move |e| {
                    if let Some(ok) = ok.upgrade() {
                        ok.set_sensitive(!e.text().trim().is_empty());
                    }
                });
            }
            d.set_default(&ok);
            name.grab_focus();
            loop {
                if d.run().await.as_deref() != Some("ok") {
                    break;
                }
                let g = name.text().trim().to_string();
                if g.is_empty() {
                    continue;
                }
                let start = id.text().trim().to_string();
                let ch = json!({"op": "xgroup_create", "args": {"group": g, "id": if start.is_empty() { "$".to_string() } else { start }}});
                if me.apply_now(vec![ch], true).await {
                    break;
                }
            }
            d.close();
        });
    }

    fn destroy_group(self: &Rc<Self>, name: String) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            if !dialogs::confirm(me.parent().as_ref(), &trf!("redis.groups.destroyTitle", name = name), &tr("redis.groups.destroyHint"), &tr("common.delete"), true).await {
                return;
            }
            me.apply_now(vec![json!({"op": "xgroup_destroy", "args": {"group": name}})], true).await;
        });
    }

    // ---------- 智能体 ----------

    /// workspace_read_view：类型、TTL、长度、条件、样例行等（同网页版 registerTabState 的字段）。
    fn state(&self, n: usize) -> Value {
        let info = self.info_v();
        let res = self.result_v();
        let kind = self.kind();
        let cols: Vec<String> = api::arr(&res, "columns").iter().map(|c| api::s(c, "name").to_string()).collect();
        let rows = api::arr(&res, "rows");
        let clip = |s: String| sample_text(Some(&Value::String(s)));
        let sample: Vec<Vec<String>> = match kind {
            "string" => self.string_ed.borrow().as_ref().map(|e| vec![vec![clip(e.current_text())]]).unwrap_or_default(),
            "json" => self.json_ed.borrow().as_ref().map(|e| vec![vec![clip(e.current_text())]]).unwrap_or_default(),
            _ => rows.iter().take(n).map(|r| r.as_array().map(|a| a.iter().map(|v| sample_text(Some(v))).collect()).unwrap_or_default()).collect(),
        };
        let mut o = json!({
            "model": "keyvalue",
            "db": self.db,
            "table": *self.key.borrow(),
            "where": *self.where_.borrow(),
            "order_by": self.order_by(),
            "offset": self.row_offset(),
            "total_loaded": rows.len(),
            "has_more": api::b(&res, "has_more"),
            "pending_changes": self.changes.get() + usize::from(self.editor_dirty.get()),
            "columns": cols,
            "visible_rows_sample": sample,
            "key_type": info.get("type").cloned().unwrap_or(Value::Null),
            "ttl": info.get("ttl").cloned().unwrap_or(Value::Null),
            "length": info.get("length").cloned().unwrap_or(Value::Null),
            "encoding": info.get("encoding").cloned().unwrap_or(Value::Null),
            "memory": info.get("memory").cloned().unwrap_or(Value::Null),
        });
        if let Some(p) = self.coll.borrow().as_ref() {
            o["selection"] = p.grid.selection_info();
        }
        if self.gone.get() {
            o["error"] = json!(tr("redis.key.gone"));
        } else if !self.error.borrow().is_empty() {
            o["error"] = json!(*self.error.borrow());
        }
        o
    }

    // ---------- 自测 ----------

    /// 自测：打开键操作的对话框（ttl / rename / push / entry / group）。
    pub fn open_dialog_for_test(self: &Rc<Self>, which: &str) {
        match which {
            "ttl" => self.ttl_dialog(),
            "rename" => self.rename_dialog(),
            "push" => self.push_dialog(true),
            "entry" => self.entry_dialog(),
            "group" => self.group_dialog(),
            _ => {}
        }
    }

    /// 自测：展开 Stream 某个消费组的消费者、选中表格第一行。
    pub fn expand_group_for_test(&self, name: &str) {
        if let Some(p) = self.coll.borrow().as_ref() {
            if let Some(g) = &p.groups {
                g.expand(name);
            }
        }
    }

    /// 自测：按「提交」（与按钮同一路径：核心生成变更集，再 /data/apply）。
    pub async fn submit_for_test(self: &Rc<Self>) {
        self.submit_grid(false).await;
    }

    /// 自测：提交一组 Redis 专用修改（TTL、改名等对话框用的同一个函数）。
    pub async fn apply_for_test(self: &Rc<Self>, changes: Vec<Value>) -> bool {
        self.apply_now(changes, true).await
    }

    /// 自测：当前的键信息与第一页的行。
    pub fn snapshot_for_test(&self) -> (Value, Vec<Vec<Value>>, usize) {
        (self.info_v(), self.rows(), self.changes.get())
    }

    /// 自测：在表格里改一格并加一行（看「提交 N」与未提交提示）。
    pub fn edit_for_test(&self, r: usize, c: usize, v: Value) {
        if let Some(p) = self.coll.borrow().as_ref() {
            p.grid.view.set_value(r, c, v);
        }
    }
}

/// 每页条数：客户端设置里的表格每页行数（100 / 500 / 1000 / 5000 之一）。
fn ctx_limit() -> i64 {
    let n = crate::core::ctx::ctx().setting_f64("grid.page_size", 500.0) as i64;
    if PAGE_SIZES.contains(&n) {
        n
    } else {
        500
    }
}
