//! AI 智能体面板（与网页版 modules/agent 一致）：会话列表与新建、流式消息（Markdown 原生渲染）、思考、工具卡片、
//! 图表 / Mermaid / 结果表引用块、审批与提问卡片、计划清单、插话与排队、停止、用量圆环、模型与思考档位、计划模式。
//! 运行事件来自 `server.event` 的 `run_event`；打开或发起一轮时 `agent.watch` 登记，核心负责补发与续传。

pub mod wstools;

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::{Rc, Weak};
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use sourceview5::prelude::ViewExt;
use serde_json::{json, Value};

use crate::core::api;
use crate::core::ctx::{ctx, Topic};
use crate::core::model::ResultColumn;
use crate::core::rpc::call;
use crate::core::{icons, tr};
use crate::trf;
use crate::widgets::grid::DataGrid;
use crate::widgets::markdown::MarkdownView;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, lemi_block, util};

thread_local! {
    static PANEL: RefCell<Weak<AgentPanel>> = const { RefCell::new(Weak::new()) };
    static SELFTEST: Cell<bool> = const { Cell::new(false) };
}

/// 自测：没有配置模型供应商时也显示会话（回放的对话不需要模型）。
pub fn set_selftest(on: bool) {
    SELFTEST.with(|s| s.set(on));
}

/// 运行事件（由应用的事件分派调用）。
pub fn on_run_event(server: &str, d: &Value) {
    if let Some(p) = PANEL.with(|p| p.borrow().upgrade()) {
        p.handle_event(server, d);
    }
}

#[derive(Default, Clone)]
struct DraftTool {
    call_id: String,
    name: String,
    title: String,
    args_text: String,
    args: Value,
    status: String,
    text: String,
    data: Value,
    duration: i64,
}

#[derive(Default)]
struct Draft {
    text: String,
    reasoning: String,
    tools: Vec<DraftTool>,
}

pub struct AgentPanel {
    pub root: gtk::Box,
    title: gtk::Label,
    plan_badge: gtk::Label,
    scope: gtk::Label,
    stack: gtk::Stack,
    blocked: gtk::Box,
    list_box: gtk::Box,
    list_search: gtk::SearchEntry,
    todo_box: gtk::Box,
    msgs: gtk::Box,
    draft_box: gtk::Box,
    status: gtk::Box,
    scroller: gtk::ScrolledWindow,
    pending_box: gtk::Box,
    composer: gtk::TextView,
    composer_ph: gtk::Label,
    composer_frame: gtk::Box,
    stop_btn: gtk::Button,
    model_btn: gtk::MenuButton,
    effort_btn: gtk::MenuButton,
    plan_switch: gtk::Switch,
    ring: gtk::DrawingArea,
    ring_pop_label: gtk::Label,
    menu_btn: gtk::MenuButton,
    // 状态
    server: RefCell<String>,
    ws: RefCell<String>,
    conversations: RefCell<Vec<Value>>,
    conv: RefCell<Value>,
    messages: RefCell<Vec<Value>>,
    todos: RefCell<Vec<Value>>,
    usage: RefCell<Value>,
    run_id: RefCell<String>,
    run_state: RefCell<String>,
    run_error: RefCell<String>,
    last_seq: Cell<i64>,
    draft: RefCell<Option<Draft>>,
    draft_md: RefCell<Option<Rc<MarkdownView>>>,
    draft_timer: RefCell<Option<glib::SourceId>>,
    pending: RefCell<Vec<Value>>,
    notice: RefCell<String>,
    retrying: RefCell<Value>,
    compacting: Cell<bool>,
    queued: RefCell<Vec<String>>,
    models: RefCell<Vec<Value>>,
    default_model: RefCell<String>,
    configured: Cell<bool>,
    local: RefCell<Value>,
    loaded_for: RefCell<String>,
    reload_timer: RefCell<Option<glib::SourceId>>,
    todo_open: Cell<bool>,
    me: RefCell<Weak<AgentPanel>>,
}

impl AgentPanel {
    pub fn new() -> Rc<Self> {
        let root = util::vbox(0);
        root.add_css_class("lemi-pane");
        root.set_size_request(320, -1);
        // 顶栏
        let top = util::hbox(4);
        top.add_css_class("lemi-toolbar");
        let list_btn = gtk::ToggleButton::new();
        list_btn.set_child(Some(&icons::image("list", 16)));
        list_btn.add_css_class("flat");
        list_btn.set_tooltip_text(Some(&tr("agent.history")));
        let title = util::label(&tr("agent.newChat"));
        title.add_css_class("lemi-heading");
        util::ellipsize(&title);
        title.set_hexpand(true);
        let plan_badge = util::badge(&tr("agent.planMode"), "accent");
        plan_badge.set_visible(false);
        let menu_btn = gtk::MenuButton::new();
        menu_btn.set_child(Some(&icons::image("more", 16)));
        menu_btn.add_css_class("flat");
        menu_btn.set_visible(false);
        let new_btn = util::icon_button("plus", &tr("agent.newChat"));
        let close_btn = util::icon_button("close", &tr("common.close"));
        close_btn.set_action_name(Some("app.toggle-ai"));
        top.append(&list_btn);
        top.append(&title);
        top.append(&plan_badge);
        top.append(&menu_btn);
        top.append(&new_btn);
        top.append(&close_btn);
        root.append(&top);
        let scope = util::muted("");
        scope.add_css_class("lemi-small");
        scope.set_margin_start(10);
        scope.set_margin_top(2);
        util::ellipsize(&scope);
        root.append(&scope);

        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        // 不能用
        let blocked = util::vbox(8);
        stack.add_named(&blocked, Some("blocked"));
        // 会话列表
        let lb = util::vbox(6);
        util::margin(&lb, 8);
        let list_search = gtk::SearchEntry::new();
        list_search.set_placeholder_text(Some(&tr("agent.searchChats")));
        lb.append(&list_search);
        let list_box = util::vbox(2);
        let lsw = gtk::ScrolledWindow::new();
        lsw.set_child(Some(&list_box));
        lsw.set_vexpand(true);
        lb.append(&lsw);
        stack.add_named(&lb, Some("list"));
        // 对话
        let chat = util::vbox(0);
        let todo_box = util::vbox(2);
        todo_box.add_css_class("lemi-todo");
        todo_box.set_visible(false);
        chat.append(&todo_box);
        let inner = util::vbox(10);
        util::margin(&inner, 10);
        let msgs = util::vbox(10);
        let draft_box = util::vbox(10);
        let status = util::vbox(6);
        inner.append(&msgs);
        inner.append(&draft_box);
        inner.append(&status);
        let scroller = gtk::ScrolledWindow::new();
        scroller.set_child(Some(&inner));
        scroller.set_vexpand(true);
        scroller.set_hscrollbar_policy(gtk::PolicyType::Never);
        chat.append(&scroller);
        let pending_box = util::vbox(8);
        pending_box.set_margin_start(8);
        pending_box.set_margin_end(8);
        chat.append(&pending_box);
        // 输入框
        let composer_frame = util::vbox(4);
        composer_frame.add_css_class("lemi-composer");
        composer_frame.set_margin_start(8);
        composer_frame.set_margin_end(8);
        composer_frame.set_margin_bottom(8);
        composer_frame.set_margin_top(6);
        let composer = gtk::TextView::new();
        composer.set_wrap_mode(gtk::WrapMode::WordChar);
        composer.set_top_margin(6);
        composer.set_left_margin(6);
        composer.set_right_margin(6);
        composer.set_accepts_tab(false);
        let csw = gtk::ScrolledWindow::new();
        csw.set_child(Some(&composer));
        csw.set_min_content_height(48);
        csw.set_max_content_height(200);
        csw.set_propagate_natural_height(true);
        csw.set_hscrollbar_policy(gtk::PolicyType::Never);
        // 输入框的占位文字（GtkTextView 没有 placeholder）
        let composer_ph = gtk::Label::new(None);
        composer_ph.add_css_class("lemi-placeholder");
        composer_ph.set_halign(gtk::Align::Start);
        composer_ph.set_valign(gtk::Align::Start);
        composer_ph.set_margin_start(8);
        composer_ph.set_margin_top(6);
        composer_ph.set_can_target(false);
        composer_ph.set_ellipsize(gtk::pango::EllipsizeMode::End);
        let cov = gtk::Overlay::new();
        cov.set_child(Some(&csw));
        cov.add_overlay(&composer_ph);
        {
            let ph = composer_ph.clone();
            composer.buffer().connect_changed(move |b| ph.set_visible(b.char_count() == 0));
        }
        composer_frame.append(&cov);
        let bar = util::hbox(4);
        let model_btn = gtk::MenuButton::new();
        model_btn.add_css_class("flat");
        model_btn.set_tooltip_text(Some(&tr("agent.model")));
        let effort_btn = gtk::MenuButton::new();
        effort_btn.add_css_class("flat");
        effort_btn.set_tooltip_text(Some(&tr("agent.effort.label")));
        let plan_switch = gtk::Switch::new();
        plan_switch.set_valign(gtk::Align::Center);
        let plan_l = util::label(&tr("agent.planMode"));
        plan_l.add_css_class("lemi-small");
        bar.append(&model_btn);
        bar.append(&effort_btn);
        bar.append(&plan_switch);
        bar.append(&plan_l);
        bar.append(&util::info_tip(&tr("agent.planModeHint")));
        bar.append(&util::spacer());
        let ring = gtk::DrawingArea::new();
        ring.set_content_width(18);
        ring.set_content_height(18);
        let ring_btn = gtk::MenuButton::new();
        ring_btn.set_child(Some(&ring));
        ring_btn.add_css_class("flat");
        ring_btn.set_tooltip_text(Some(&tr("agent.usage.label")));
        let ring_pop = gtk::Popover::new();
        let ring_pop_label = gtk::Label::new(None);
        ring_pop_label.set_wrap(true);
        ring_pop_label.set_max_width_chars(36);
        util::margin(&ring_pop_label, 8);
        ring_pop.set_child(Some(&ring_pop_label));
        ring_btn.set_popover(Some(&ring_pop));
        bar.append(&ring_btn);
        let stop_btn = util::icon_button("stop", &tr("agent.stop"));
        stop_btn.add_css_class("lemi-danger");
        stop_btn.set_visible(false);
        let send_btn = util::icon_button("send", &tr("agent.send"));
        send_btn.add_css_class("suggested-action");
        send_btn.add_css_class("circular");
        bar.append(&stop_btn);
        bar.append(&send_btn);
        composer_frame.append(&bar);
        chat.append(&composer_frame);
        stack.add_named(&chat, Some("chat"));
        root.append(&stack);

        let p = Rc::new(AgentPanel {
            root,
            title,
            plan_badge,
            scope,
            stack: stack.clone(),
            blocked,
            list_box,
            list_search: list_search.clone(),
            todo_box,
            msgs,
            draft_box,
            status,
            scroller,
            pending_box,
            composer: composer.clone(),
            composer_ph,
            composer_frame,
            stop_btn: stop_btn.clone(),
            model_btn,
            effort_btn,
            plan_switch: plan_switch.clone(),
            ring: ring.clone(),
            ring_pop_label,
            menu_btn,
            server: RefCell::new(String::new()),
            ws: RefCell::new(String::new()),
            conversations: RefCell::new(Vec::new()),
            conv: RefCell::new(Value::Null),
            messages: RefCell::new(Vec::new()),
            todos: RefCell::new(Vec::new()),
            usage: RefCell::new(Value::Null),
            run_id: RefCell::new(String::new()),
            run_state: RefCell::new(String::new()),
            run_error: RefCell::new(String::new()),
            last_seq: Cell::new(0),
            draft: RefCell::new(None),
            draft_md: RefCell::new(None),
            draft_timer: RefCell::new(None),
            pending: RefCell::new(Vec::new()),
            notice: RefCell::new(String::new()),
            retrying: RefCell::new(Value::Null),
            compacting: Cell::new(false),
            queued: RefCell::new(Vec::new()),
            models: RefCell::new(Vec::new()),
            default_model: RefCell::new(String::new()),
            configured: Cell::new(true),
            local: RefCell::new(json!({"model": "", "effort": "", "mode": "normal"})),
            loaded_for: RefCell::new(String::new()),
            reload_timer: RefCell::new(None),
            todo_open: Cell::new(true),
            me: RefCell::new(Weak::new()),
        });
        p.me.replace(Rc::downgrade(&p));
        PANEL.with(|x| *x.borrow_mut() = Rc::downgrade(&p));
        stack.set_visible_child_name("chat");
        {
            let st = stack.clone();
            let w = Rc::downgrade(&p);
            list_btn.connect_toggled(move |b| {
                if let Some(p) = w.upgrade() {
                    if b.is_active() {
                        p.render_list();
                        st.set_visible_child_name("list");
                    } else {
                        st.set_visible_child_name(if p.blocked.first_child().is_some() { "blocked" } else { "chat" });
                    }
                }
            });
            let w = Rc::downgrade(&p);
            list_search.connect_search_changed(move |_| {
                if let Some(p) = w.upgrade() {
                    p.render_list();
                }
            });
            let w = Rc::downgrade(&p);
            let lb2 = list_btn.clone();
            new_btn.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    lb2.set_active(false);
                    p.new_chat();
                    p.composer.grab_focus();
                }
            });
            let w = Rc::downgrade(&p);
            send_btn.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.submit("steer");
                }
            });
            let w = Rc::downgrade(&p);
            stop_btn.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    p.stop();
                }
            });
            let keys = gtk::EventControllerKey::new();
            keys.set_propagation_phase(gtk::PropagationPhase::Capture);
            let w = Rc::downgrade(&p);
            keys.connect_key_pressed(move |_, k, _, st| {
                let Some(p) = w.upgrade() else { return glib::Propagation::Proceed };
                if (k == gtk::gdk::Key::Return || k == gtk::gdk::Key::KP_Enter) && !st.contains(gtk::gdk::ModifierType::SHIFT_MASK) {
                    let queue = st.contains(gtk::gdk::ModifierType::ALT_MASK) && p.running();
                    p.submit(if queue { "queue" } else { "steer" });
                    return glib::Propagation::Stop;
                }
                glib::Propagation::Proceed
            });
            composer.add_controller(keys);
            let w = Rc::downgrade(&p);
            plan_switch.connect_state_set(move |_, on| {
                if let Some(p) = w.upgrade() {
                    p.set_setting(json!({"mode": if on { "plan" } else { "normal" }}));
                }
                glib::Propagation::Proceed
            });
            let w = Rc::downgrade(&p);
            ring.set_draw_func(move |_, cr, w_, h_| {
                let Some(p) = w.upgrade() else { return };
                let pct = p.ctx_pct() as f64 / 100.0;
                let (cx, cy, r) = (w_ as f64 / 2.0, h_ as f64 / 2.0, (w_.min(h_) as f64 / 2.0) - 2.0);
                let b = crate::core::palette::color("border");
                cr.set_source_rgba(b.red() as f64, b.green() as f64, b.blue() as f64, 1.0);
                cr.set_line_width(3.0);
                cr.arc(cx, cy, r, 0.0, std::f64::consts::TAU);
                let _ = cr.stroke();
                let a = crate::core::palette::color("accent");
                cr.set_source_rgba(a.red() as f64, a.green() as f64, a.blue() as f64, 1.0);
                cr.arc(cx, cy, r, -std::f64::consts::FRAC_PI_2, -std::f64::consts::FRAC_PI_2 + std::f64::consts::TAU * pct);
                let _ = cr.stroke();
            });
        }
        {
            let w = Rc::downgrade(&p);
            ctx().on(Topic::Current, move || {
                if let Some(p) = w.upgrade() {
                    if p.root.is_visible() {
                        p.ensure_scope();
                    }
                }
            });
        }
        p.render_composer();
        p
    }

    pub fn is_running(&self) -> bool {
        self.running()
    }

    fn running(&self) -> bool {
        !self.run_id.borrow().is_empty() && !matches!(self.run_state.borrow().as_str(), "done" | "error" | "stopped")
    }

    /// 面板显示时：按当前服务器 / 工作空间加载。
    pub fn on_shown(self: &Rc<Self>) {
        self.ensure_scope();
    }

    fn ensure_scope(self: &Rc<Self>) {
        let Some((s, w)) = ctx().current_workspace() else { return };
        let key = format!("{}/{}", s.id, w.id);
        if *self.loaded_for.borrow() == key {
            return;
        }
        self.loaded_for.replace(key);
        self.server.replace(s.id.clone());
        self.ws.replace(w.id.clone());
        self.scope.set_text(&format!("{} · {}", s.display_name(), w.name));
        self.new_chat();
        util::clear_box(&self.blocked);
        if w.rank() < 2 {
            self.block("lock", &tr("agent.needMember"));
            return;
        }
        let me = self.clone();
        glib::spawn_future_local(async move {
            me.load_models().await;
            me.load_list().await;
            // 恢复这个空间最后打开的会话
            let last = ctx().setting("ui").get("linux_agent").and_then(|m| m.get(&*me.loaded_for.borrow())).and_then(Value::as_str).map(String::from);
            if let Some(id) = last {
                me.open(&id).await;
            }
        });
    }

    fn block(&self, icon: &str, text: &str) {
        util::clear_box(&self.blocked);
        let e = util::empty_state(icon, "", text);
        self.blocked.append(&e);
        self.stack.set_visible_child_name("blocked");
    }

    async fn load_models(&self) {
        let (server, ws) = (self.server.borrow().clone(), self.ws.borrow().clone());
        match api::get(&server, &format!("/workspaces/{}/ai/models", api::enc(&ws))).await {
            Ok(v) => {
                self.models.replace(api::arr(&v, "models").to_vec());
                self.default_model.replace(api::s(&v, "default").to_string());
                let configured = v.get("configured").and_then(Value::as_bool).unwrap_or(true) || SELFTEST.with(|s| s.get());
                self.configured.set(configured);
                if !configured {
                    self.block("plug", &tr("agent.notConfigured"));
                }
            }
            Err(e) => util::toast_error(&e.text()),
        }
        self.render_composer();
    }

    async fn load_list(&self) {
        let (server, ws) = (self.server.borrow().clone(), self.ws.borrow().clone());
        if let Ok(v) = api::get_q(&server, &format!("/workspaces/{}/agent/conversations", api::enc(&ws)), json!({"limit": "200"})).await {
            self.conversations.replace(api::arr(&v, "conversations").to_vec());
        }
    }

    fn render_list(self: &Rc<Self>) {
        util::clear_box(&self.list_box);
        let q = self.list_search.text().to_lowercase();
        let list: Vec<Value> = self.conversations.borrow().iter().filter(|c| q.is_empty() || api::s(c, "title").to_lowercase().contains(&q)).cloned().collect();
        if list.is_empty() {
            self.list_box.append(&util::muted(&tr("agent.noChats")));
        }
        for c in list {
            let b = gtk::Button::new();
            b.add_css_class("flat");
            let row = util::hbox(6);
            let t = util::label(&if api::s(&c, "title").is_empty() { tr("agent.untitled") } else { api::s(&c, "title").to_string() });
            util::ellipsize(&t);
            t.set_hexpand(true);
            row.append(&t);
            if api::b(&c, "running") {
                let dot = gtk::Box::new(gtk::Orientation::Horizontal, 0);
                dot.add_css_class("lemi-tab-dirty");
                dot.set_valign(gtk::Align::Center);
                row.append(&dot);
            }
            let d = util::muted(&util::format_time(api::i(&c, "updated_at")));
            d.add_css_class("lemi-small");
            row.append(&d);
            b.set_child(Some(&row));
            let id = api::s(&c, "id").to_string();
            let w = Rc::downgrade(self);
            b.connect_clicked(move |_| {
                if let Some(p) = w.upgrade() {
                    let id = id.clone();
                    glib::spawn_future_local(async move {
                        p.open(&id).await;
                    });
                }
            });
            self.list_box.append(&b);
        }
    }

    fn reset(&self) {
        let rid = self.run_id.borrow().clone();
        if !rid.is_empty() {
            let server = self.server.borrow().clone();
            glib::spawn_future_local(async move {
                let _ = call("agent.unwatch", json!({"server": server, "run_id": rid})).await;
            });
        }
        self.messages.borrow_mut().clear();
        self.todos.borrow_mut().clear();
        self.usage.replace(Value::Null);
        self.run_id.borrow_mut().clear();
        self.run_state.borrow_mut().clear();
        self.run_error.borrow_mut().clear();
        self.draft.replace(None);
        self.pending.borrow_mut().clear();
        self.notice.borrow_mut().clear();
        self.retrying.replace(Value::Null);
        self.compacting.set(false);
        self.queued.borrow_mut().clear();
        self.last_seq.set(0);
    }

    pub fn new_chat(&self) {
        self.reset();
        self.conv.replace(Value::Null);
        self.render_all();
        if self.configured.get() {
            self.stack.set_visible_child_name("chat");
        }
    }

    /// 打开会话；有正在执行的一轮时从当前这一步开头续传。
    pub async fn open(self: &Rc<Self>, id: &str) {
        self.reset();
        let server = self.server.borrow().clone();
        match api::get(&server, &format!("/agent/conversations/{}", api::enc(id))).await {
            Ok(v) => {
                self.conv.replace(v.get("conversation").cloned().unwrap_or(Value::Null));
                self.messages.replace(api::arr(&v, "messages").to_vec());
                self.todos.replace(api::arr(&v, "todos").to_vec());
                if let Some(c) = v.get("context").filter(|c| !c.is_null()) {
                    self.usage.replace(json!({"context": c, "total": v.get("conversation").and_then(|c| c.get("usage"))}));
                }
                if let Some(run) = v.get("active_run").filter(|r| !r.is_null()) {
                    self.pending.replace(api::arr(run, "pending").to_vec());
                    self.subscribe(api::s(run, "id"), api::i(run, "resume_from"));
                }
                let key = self.loaded_for.borrow().clone();
                ctx().update_settings(json!({"ui": {"linux_agent": {key: id}}}));
                self.stack.set_visible_child_name("chat");
            }
            Err(e) => util::toast_error(&e.text()),
        }
        self.render_all();
        self.scroll_bottom();
    }

    fn subscribe(&self, run_id: &str, after: i64) {
        self.run_id.replace(run_id.to_string());
        self.run_state.replace("running".into());
        self.run_error.borrow_mut().clear();
        self.last_seq.set(after);
        let server = self.server.borrow().clone();
        let conv_id = api::s(&self.conv.borrow(), "id").to_string();
        let rid = run_id.to_string();
        glib::spawn_future_local(async move {
            let _ = call("agent.watch", json!({"server": server, "run_id": rid, "after": after, "conversation_id": conv_id})).await;
        });
        self.render_composer();
    }

    async fn reload_messages(&self) {
        let id = api::s(&self.conv.borrow(), "id").to_string();
        if id.is_empty() {
            return;
        }
        let server = self.server.borrow().clone();
        if let Ok(v) = api::get(&server, &format!("/agent/conversations/{}", api::enc(&id))).await {
            if api::s(&self.conv.borrow(), "id") != id {
                return;
            }
            self.conv.replace(v.get("conversation").cloned().unwrap_or(Value::Null));
            self.messages.replace(api::arr(&v, "messages").to_vec());
            self.todos.replace(api::arr(&v, "todos").to_vec());
        }
    }

    fn schedule_reload(self: &Rc<Self>, clear_draft: bool) {
        if let Some(id) = self.reload_timer.borrow_mut().take() {
            id.remove();
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local_once(Duration::from_millis(60), move || {
            let Some(p) = w.upgrade() else { return };
            p.reload_timer.borrow_mut().take();
            glib::spawn_future_local(async move {
                p.reload_messages().await;
                if clear_draft {
                    p.draft.replace(None);
                }
                p.render_all();
                p.scroll_bottom();
            });
        });
        self.reload_timer.replace(Some(id));
    }

    // ---------- 事件 ----------

    fn handle_event(self: &Rc<Self>, server: &str, d: &Value) {
        if server != *self.server.borrow() {
            return;
        }
        let conv_id = api::s(&self.conv.borrow(), "id").to_string();
        if api::s(d, "conversation_id") != conv_id || conv_id.is_empty() {
            return;
        }
        let ty = api::s(d, "type").to_string();
        let rid = api::s(d, "run_id").to_string();
        // 别处发起的新一轮
        if ty == "run_start" && !rid.is_empty() && rid != *self.run_id.borrow() {
            self.subscribe(&rid, 0);
        }
        if !rid.is_empty() && rid != *self.run_id.borrow() {
            return;
        }
        let seq = api::i(d, "seq");
        if seq > 0 && seq <= self.last_seq.get() {
            return;
        }
        if seq > 0 {
            self.last_seq.set(seq);
        }
        let data = d.get("data").cloned().unwrap_or(Value::Null);
        let mut redraw_draft = false;
        let mut redraw_all = false;
        match ty.as_str() {
            "run_start" => {
                self.run_state.replace("running".into());
            }
            "user_message" => {
                let id = api::s(&data, "id").to_string();
                if !id.is_empty() && !self.messages.borrow().iter().any(|m| api::s(m, "id") == id) {
                    let txt: String = api::arr(&data, "parts").iter().map(|p| api::s(p, "text")).collect();
                    self.queued.borrow_mut().retain(|q| *q != txt);
                    self.messages.borrow_mut().push(data.clone());
                    redraw_all = true;
                }
            }
            "step_start" | "step_reset" => {
                self.retrying.replace(Value::Null);
                self.draft.replace(Some(Draft::default()));
                redraw_draft = true;
            }
            "assistant_start" => {
                if self.draft.borrow().is_none() {
                    self.draft.replace(Some(Draft::default()));
                }
            }
            "text" | "reasoning" => {
                let mut d = self.draft.borrow_mut();
                let dr = d.get_or_insert_with(Draft::default);
                if ty == "text" {
                    dr.text.push_str(api::s(&data, "text"));
                } else {
                    dr.reasoning.push_str(api::s(&data, "text"));
                }
                drop(d);
                self.retrying.replace(Value::Null);
                self.schedule_draft();
            }
            "tool_input_start" | "tool_input_delta" | "tool_call" | "tool_running" | "tool_result" => {
                let mut d = self.draft.borrow_mut();
                let dr = d.get_or_insert_with(Draft::default);
                let cid = api::s(&data, "call_id").to_string();
                let pos = dr.tools.iter().position(|t| t.call_id == cid);
                let t = match pos {
                    Some(i) => &mut dr.tools[i],
                    None => {
                        dr.tools.push(DraftTool { call_id: cid.clone(), status: "input".into(), ..Default::default() });
                        dr.tools.last_mut().unwrap()
                    }
                };
                match ty.as_str() {
                    "tool_input_start" => {
                        t.name = api::s(&data, "name").to_string();
                        t.title = api::s(&data, "title").to_string();
                    }
                    "tool_input_delta" => t.args_text.push_str(api::s(&data, "text")),
                    "tool_call" => {
                        t.name = api::s(&data, "name").to_string();
                        t.title = api::s(&data, "title").to_string();
                        t.args = data.get("args").cloned().unwrap_or(Value::Null);
                        t.status = "pending".into();
                    }
                    "tool_running" => t.status = "running".into(),
                    _ => {
                        t.status = api::s(&data, "status").to_string();
                        t.text = api::s(&data, "text").to_string();
                        t.data = data.get("data").cloned().unwrap_or(Value::Null);
                        t.duration = api::i(&data, "duration");
                    }
                }
                drop(d);
                redraw_draft = true;
            }
            "retry" => {
                self.retrying.replace(data.clone());
            }
            "message_saved" => {
                let role = api::s(&data, "role");
                let has_tools = self.draft.borrow().as_ref().map(|d| !d.tools.is_empty()).unwrap_or(false);
                if role == "tool" || (role == "assistant" && !has_tools) {
                    self.schedule_reload(true);
                } else if role == "user" {
                    self.schedule_reload(false);
                }
            }
            "usage" => {
                self.usage.replace(data.clone());
                self.ring.queue_draw();
            }
            "approval" | "question" | "doom_loop" => {
                let id = api::s(&data, "id").to_string();
                if !self.pending.borrow().iter().any(|p| api::s(p, "id") == id) {
                    let mut x = data.clone();
                    if x.get("kind").is_none() {
                        x["kind"] = json!(ty);
                    }
                    self.pending.borrow_mut().push(x);
                }
                self.render_pending();
            }
            "interaction_done" => {
                let id = api::s(&data, "id").to_string();
                self.pending.borrow_mut().retain(|p| api::s(p, "id") != id);
                self.render_pending();
            }
            "todos" => {
                self.todos.replace(api::arr(&data, "todos").to_vec());
                self.render_todos();
            }
            "compaction_start" => self.compacting.set(true),
            "compaction_done" => {
                self.compacting.set(false);
                if api::b(&data, "ok") {
                    self.notice.replace(tr("agent.compacted"));
                }
            }
            "notice" => {
                self.notice.replace(api::s(&data, "text").to_string());
            }
            "title" => {
                let t = api::s(&data, "title").to_string();
                if let Some(c) = self.conv.borrow_mut().as_object_mut() {
                    c.insert("title".into(), json!(t));
                }
                self.render_header();
            }
            "next_run" => {
                let r = api::s(&data, "run_id").to_string();
                if !r.is_empty() {
                    self.subscribe(&r, 0);
                }
            }
            "run_done" => {
                self.run_state.replace(api::s(&data, "status").to_string());
                self.run_error.replace(if api::s(&data, "status") == "error" { api::s(&data, "error").to_string() } else { String::new() });
                self.retrying.replace(Value::Null);
                self.compacting.set(false);
                self.pending.borrow_mut().clear();
                self.schedule_reload(true);
                let me = self.clone();
                glib::spawn_future_local(async move { me.load_list().await });
                redraw_all = true;
            }
            _ => {}
        }
        if redraw_all {
            self.render_all();
            self.scroll_bottom();
        } else if redraw_draft {
            self.render_draft();
            self.render_status();
            self.scroll_bottom();
        } else {
            self.render_status();
        }
        if let Some(m) = crate::app::main() {
            m.set_status(json!({"agent": if self.running() { 1 } else { 0 }}));
        }
        crate::app::tray::refresh();
    }

    /// 流式正文按约 100 ms 节流重新解析。
    fn schedule_draft(self: &Rc<Self>) {
        if self.draft_timer.borrow().is_some() {
            return;
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local_once(Duration::from_millis(100), move || {
            if let Some(p) = w.upgrade() {
                p.draft_timer.borrow_mut().take();
                p.render_draft();
                p.scroll_bottom();
            }
        });
        self.draft_timer.replace(Some(id));
    }

    // ---------- 发送 ----------

    fn settings(&self) -> Value {
        let c = self.conv.borrow();
        c.get("settings").cloned().filter(|s| !s.is_null()).unwrap_or_else(|| self.local.borrow().clone())
    }

    fn set_setting(self: &Rc<Self>, patch: Value) {
        let id = api::s(&self.conv.borrow(), "id").to_string();
        if id.is_empty() {
            crate::core::ctx::merge(&mut self.local.borrow_mut(), &patch);
            self.render_composer();
            self.render_header();
            return;
        }
        let mut s = self.settings();
        crate::core::ctx::merge(&mut s, &patch);
        let me = self.clone();
        glib::spawn_future_local(async move {
            let server = me.server.borrow().clone();
            match api::patch(&server, &format!("/agent/conversations/{}", api::enc(&id)), json!({"settings": s})).await {
                Ok(v) => {
                    me.conv.replace(v.get("conversation").cloned().unwrap_or(Value::Null));
                    me.render_composer();
                    me.render_header();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    fn submit(self: &Rc<Self>, delivery: &str) {
        let b = self.composer.buffer();
        let text = b.text(&b.start_iter(), &b.end_iter(), false).trim().to_string();
        if text.is_empty() {
            return;
        }
        b.set_text("");
        let me = self.clone();
        let delivery = delivery.to_string();
        glib::spawn_future_local(async move {
            if let Err(e) = me.send(&text, &delivery).await {
                util::toast_error(&e.text());
                me.composer.buffer().set_text(&text);
            }
        });
    }

    async fn send(self: &Rc<Self>, text: &str, delivery: &str) -> Result<(), crate::core::rpc::RpcError> {
        let server = self.server.borrow().clone();
        let ws = self.ws.borrow().clone();
        let s = self.settings();
        let mut id = api::s(&self.conv.borrow(), "id").to_string();
        if id.is_empty() {
            let r = api::post(&server, &format!("/workspaces/{}/agent/conversations", api::enc(&ws)), json!({"settings": s})).await?;
            let c = r.get("conversation").cloned().unwrap_or(Value::Null);
            id = api::s(&c, "id").to_string();
            self.conv.replace(c.clone());
            self.conversations.borrow_mut().insert(0, c);
            let key = self.loaded_for.borrow().clone();
            ctx().update_settings(json!({"ui": {"linux_agent": {key: id.clone()}}}));
        }
        let body = json!({
            "text": text, "delivery": delivery, "model": s.get("model").and_then(Value::as_str).filter(|x| !x.is_empty()),
            "effort": s.get("effort").and_then(Value::as_str).filter(|x| !x.is_empty()), "mode": s.get("mode"), "context": client_context(&server),
        });
        let r = api::post(&server, &format!("/agent/conversations/{}/messages", api::enc(&id)), body).await?;
        if let Some(m) = r.get("message").filter(|m| !m.is_null()) {
            let mid = api::s(m, "id").to_string();
            if !self.messages.borrow().iter().any(|x| api::s(x, "id") == mid) {
                self.messages.borrow_mut().push(m.clone());
            }
        }
        if api::b(&r, "steered") || api::b(&r, "queued") {
            self.queued.borrow_mut().push(text.to_string());
        } else {
            let rid = api::s(&r, "run_id").to_string();
            if !rid.is_empty() && rid != *self.run_id.borrow() {
                self.subscribe(&rid, 0);
            }
        }
        self.render_all();
        self.scroll_bottom();
        Ok(())
    }

    fn stop(&self) {
        let rid = self.run_id.borrow().clone();
        if rid.is_empty() {
            return;
        }
        let server = self.server.borrow().clone();
        glib::spawn_future_local(async move {
            if let Err(e) = api::post(&server, &format!("/agent/runs/{}/stop", api::enc(&rid)), json!({})).await {
                util::toast_error(&e.text());
            }
        });
    }

    async fn respond(&self, id: &str, reply: &str, message: &str, answers: Option<Value>) {
        let rid = self.run_id.borrow().clone();
        let server = self.server.borrow().clone();
        let mut body = json!({"id": id, "reply": reply, "message": message});
        if let Some(a) = answers {
            body["answers"] = a;
        }
        match api::post(&server, &format!("/agent/runs/{}/respond", api::enc(&rid)), body).await {
            Ok(_) => {
                self.pending.borrow_mut().retain(|p| api::s(p, "id") != id);
                self.render_pending();
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }

    // ---------- 渲染 ----------

    fn render_all(&self) {
        self.render_header();
        self.render_todos();
        self.render_messages();
        self.render_draft();
        self.render_status();
        self.render_pending();
        self.render_composer();
    }

    fn render_header(&self) {
        let c = self.conv.borrow();
        let t = api::s(&c, "title");
        self.title.set_text(&if t.is_empty() { tr("agent.newChat") } else { t.to_string() });
        self.plan_badge.set_visible(self.settings().get("mode").and_then(Value::as_str) == Some("plan"));
        let has = !api::s(&c, "id").is_empty();
        self.menu_btn.set_visible(has);
        if has {
            let pop = gtk::Popover::new();
            let bx = util::vbox(2);
            util::margin(&bx, 4);
            let w = self.me.borrow().clone();
            for (label, act) in [(tr("common.rename"), "rename"), (tr("agent.archive"), "archive"), (tr("common.delete"), "delete")] {
                let b = gtk::Button::with_label(&label);
                b.add_css_class("flat");
                if act == "delete" {
                    b.add_css_class("lemi-danger");
                }
                let w = w.clone();
                let pop2 = pop.clone();
                b.connect_clicked(move |_| {
                    pop2.popdown();
                    if let Some(p) = w.upgrade() {
                        glib::spawn_future_local(async move { p.conv_action(act).await });
                    }
                });
                bx.append(&b);
            }
            pop.set_child(Some(&bx));
            self.menu_btn.set_popover(Some(&pop));
        }
    }

    async fn conv_action(self: &Rc<Self>, act: &str) {
        let c = self.conv.borrow().clone();
        let id = api::s(&c, "id").to_string();
        let server = self.server.borrow().clone();
        match act {
            "rename" => {
                if let Some(t) = dialogs::prompt(None, &tr("common.rename"), "", api::s(&c, "title")).await {
                    if let Ok(v) = api::patch(&server, &format!("/agent/conversations/{}", api::enc(&id)), json!({"title": t})).await {
                        self.conv.replace(v.get("conversation").cloned().unwrap_or(Value::Null));
                        self.render_header();
                    }
                }
            }
            "archive" => {
                if api::patch(&server, &format!("/agent/conversations/{}", api::enc(&id)), json!({"archived": true})).await.is_ok() {
                    self.conversations.borrow_mut().retain(|x| api::s(x, "id") != id);
                    self.new_chat();
                }
            }
            _ => {
                if !dialogs::confirm(None, &tr("agent.deleteTitle"), &trf!("agent.deleteConfirm", name = api::s(&c, "title")), &tr("common.delete"), true).await {
                    return;
                }
                match api::del(&server, &format!("/agent/conversations/{}", api::enc(&id))).await {
                    Ok(_) => {
                        self.conversations.borrow_mut().retain(|x| api::s(x, "id") != id);
                        self.new_chat();
                    }
                    Err(e) => util::toast_error(&e.text()),
                }
            }
        }
    }

    fn render_todos(&self) {
        util::clear_box(&self.todo_box);
        let todos = self.todos.borrow().clone();
        self.todo_box.set_visible(!todos.is_empty());
        if todos.is_empty() {
            return;
        }
        let done = todos.iter().filter(|t| api::s(t, "status") == "completed").count();
        let head = gtk::Button::new();
        head.add_css_class("flat");
        let hb = util::hbox(6);
        hb.append(&icons::image("list-check", 14));
        hb.append(&util::label(&tr("agent.plan")));
        hb.append(&util::badge(&format!("{done}/{}", todos.len()), ""));
        head.set_child(Some(&hb));
        self.todo_box.append(&head);
        let list = util::vbox(3);
        list.set_margin_start(12);
        list.set_margin_end(10);
        list.set_margin_bottom(6);
        if done == todos.len() {
            self.todo_open.set(false);
        }
        list.set_visible(self.todo_open.get());
        for t in &todos {
            let row = util::hbox(6);
            let st = api::s(t, "status");
            let mark = match st {
                "completed" => "check",
                "in_progress" => "play",
                "cancelled" => "close",
                _ => "dot",
            };
            let img = icons::image(mark, 12);
            if st == "completed" {
                img.add_css_class("lemi-success");
            } else if st == "in_progress" {
                img.add_css_class("lemi-accent");
            }
            row.append(&img);
            let l = gtk::Label::new(None);
            let text = glib::markup_escape_text(api::s(t, "content"));
            l.set_markup(&match st {
                "completed" | "cancelled" => format!("<s>{text}</s>"),
                "in_progress" => format!("<b>{text}</b>"),
                _ => text.to_string(),
            });
            l.set_wrap(true);
            l.set_xalign(0.0);
            row.append(&l);
            list.append(&row);
        }
        self.todo_box.append(&list);
        let w = self.me.borrow().clone();
        head.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.todo_open.set(!p.todo_open.get());
                list.set_visible(p.todo_open.get());
            }
        });
    }

    fn render_messages(&self) {
        util::clear_box(&self.msgs);
        let msgs = self.messages.borrow().clone();
        if msgs.is_empty() && !self.running() {
            let e = util::empty_state("assistant", &tr("agent.emptyTitle"), &tr("agent.emptyDesc"));
            self.msgs.append(&e);
            return;
        }
        // 工具结果按 call_id 配对
        let mut results: HashMap<String, Value> = HashMap::new();
        for m in &msgs {
            if api::s(m, "role") == "tool" {
                for p in api::arr(m, "parts") {
                    if api::s(p, "type") == "tool_result" {
                        results.insert(api::s(p, "call_id").to_string(), p.clone());
                    }
                }
            }
        }
        let server = self.server.borrow().clone();
        for m in &msgs {
            match api::s(m, "role") {
                "user" => {
                    let text: String = api::arr(m, "parts").iter().filter(|p| api::s(p, "type") == "text").map(|p| api::s(p, "text")).collect::<Vec<_>>().join("\n");
                    if text.trim().is_empty() {
                        continue;
                    }
                    let l = gtk::Label::new(Some(&text));
                    l.set_wrap(true);
                    l.set_wrap_mode(gtk::pango::WrapMode::WordChar);
                    l.set_xalign(0.0);
                    l.set_selectable(true);
                    l.add_css_class("lemi-user-bubble");
                    if m.get("meta").and_then(|x| x.get("steer")).and_then(Value::as_bool).unwrap_or(false) {
                        l.add_css_class("steer");
                    }
                    l.set_halign(gtk::Align::End);
                    l.set_max_width_chars(48);
                    self.msgs.append(&l);
                }
                "assistant" => {
                    for p in api::arr(m, "parts") {
                        match api::s(p, "type") {
                            "text" => {
                                if api::s(p, "status") == "error" {
                                    let e = p.get("data").and_then(|d| d.get("error")).and_then(Value::as_str).unwrap_or("");
                                    self.msgs.append(&util::message_box("error", e));
                                } else if !api::s(p, "text").trim().is_empty() {
                                    let md = MarkdownView::new(&server);
                                    md.set_text(api::s(p, "text"), false);
                                    self.msgs.append(&md.root);
                                    keep(&md.root, md.clone());
                                }
                            }
                            "reasoning" if !api::s(p, "text").trim().is_empty() => self.msgs.append(&reasoning(api::s(p, "text"), false)),
                            "tool_call" => {
                                if api::s(p, "name") == "todo_write" {
                                    continue;
                                }
                                let res = results.get(api::s(p, "call_id"));
                                let t = DraftTool {
                                    call_id: api::s(p, "call_id").into(),
                                    name: api::s(p, "name").into(),
                                    title: api::s(p, "title").into(),
                                    args: p.get("args").cloned().unwrap_or(Value::Null),
                                    status: res.map(|r| { let s = api::s(r, "status"); if s.is_empty() { if api::b(r, "is_error") { "error".to_string() } else { "done".to_string() } } else { s.to_string() } }).unwrap_or_else(|| "lost".into()),
                                    text: res.map(|r| api::s(r, "text").to_string()).unwrap_or_default(),
                                    data: res.and_then(|r| r.get("data").cloned()).unwrap_or(Value::Null),
                                    duration: res.map(|r| api::i(r, "duration")).unwrap_or(0),
                                    ..Default::default()
                                };
                                self.msgs.append(&tool_card(&server, &t));
                            }
                            _ => {}
                        }
                    }
                }
                _ => {}
            }
        }
    }

    fn render_draft(&self) {
        let d = self.draft.borrow();
        let Some(d) = d.as_ref() else {
            util::clear_box(&self.draft_box);
            self.draft_md.replace(None);
            return;
        };
        // 正文复用同一个 Markdown 控件（只重建变化的块）
        let server = self.server.borrow().clone();
        util::clear_box(&self.draft_box);
        if !d.reasoning.trim().is_empty() {
            self.draft_box.append(&reasoning(&d.reasoning, true));
        }
        if !d.text.trim().is_empty() {
            let md = self.draft_md.borrow().clone().unwrap_or_else(|| MarkdownView::new(&server));
            md.set_text(&d.text, true);
            if let Some(parent) = md.root.parent() {
                if let Some(b) = parent.downcast_ref::<gtk::Box>() {
                    b.remove(&md.root);
                }
            }
            self.draft_box.append(&md.root);
            self.draft_md.replace(Some(md));
        }
        for t in &d.tools {
            if t.name == "todo_write" {
                continue;
            }
            self.draft_box.append(&tool_card(&server, t));
        }
    }

    fn render_status(&self) {
        util::clear_box(&self.status);
        if self.running() && self.pending.borrow().is_empty() {
            let row = util::hbox(6);
            row.append(&util::spinner());
            let r = self.retrying.borrow().clone();
            let text = if self.compacting.get() {
                tr("agent.compacting")
            } else if !r.is_null() {
                trf!("agent.retrying", n = api::i(&r, "attempt"), s = (api::i(&r, "wait_ms") as f64 / 1000.0).round(), why = api::s(&r, "label"))
            } else {
                tr("agent.working")
            };
            row.append(&util::muted(&text));
            self.status.append(&row);
        }
        let n = self.notice.borrow().clone();
        if !n.is_empty() {
            self.status.append(&util::muted(&n));
        }
        if self.run_state.borrow().as_str() == "stopped" {
            self.status.append(&util::muted(&tr("agent.stopped")));
        }
        let e = self.run_error.borrow().clone();
        if !e.is_empty() {
            self.status.append(&util::message_box("error", &e));
        }
        for q in self.queued.borrow().iter() {
            let row = util::hbox(6);
            row.add_css_class("lemi-card");
            row.append(&icons::image("clock", 12));
            row.append(&util::muted(q));
            self.status.append(&row);
        }
        self.render_composer();
    }

    fn render_pending(&self) {
        util::clear_box(&self.pending_box);
        let list = self.pending.borrow().clone();
        for it in list {
            self.pending_box.append(&self.interaction_card(&it));
        }
    }

    fn render_composer(&self) {
        let running = self.running();
        self.stop_btn.set_visible(running);
        let ph = if running { tr("agent.placeholderRunning") } else { tr("agent.placeholder") };
        self.composer_ph.set_text(&ph);
        let s = self.settings();
        let plan = s.get("mode").and_then(Value::as_str) == Some("plan");
        if self.plan_switch.is_active() != plan {
            self.plan_switch.set_active(plan);
        }
        if plan {
            self.composer_frame.add_css_class("plan");
        } else {
            self.composer_frame.remove_css_class("plan");
        }
        // 模型
        let models = self.models.borrow().clone();
        let cur_ref = s.get("model").and_then(Value::as_str).filter(|x| !x.is_empty()).map(String::from).unwrap_or_else(|| self.default_model.borrow().clone());
        let cur = models.iter().find(|m| api::s(m, "ref") == cur_ref).or_else(|| models.iter().find(|m| api::s(m, "ref") == *self.default_model.borrow())).cloned();
        let label = cur.as_ref().map(|m| api::s(m, "name").to_string()).unwrap_or_else(|| tr("agent.noModels"));
        let mb = util::hbox(4);
        mb.append(&icons::image("sparkle", 13));
        let ml = util::label(&label);
        util::ellipsize(&ml);
        ml.set_max_width_chars(16);
        mb.append(&ml);
        self.model_btn.set_child(Some(&mb));
        let pop = gtk::Popover::new();
        let bx = util::vbox(1);
        util::margin(&bx, 4);
        let mut prov = String::new();
        let w = self.me.borrow().clone();
        for m in &models {
            let pn = api::s(m, "provider_name").to_string();
            if pn != prov {
                prov = pn.clone();
                let h = util::muted(&pn);
                h.add_css_class("lemi-small");
                h.set_margin_top(4);
                bx.append(&h);
            }
            let b = gtk::Button::new();
            b.add_css_class("flat");
            let r = util::hbox(6);
            let n = util::label(api::s(m, "name"));
            n.set_hexpand(true);
            r.append(&n);
            let ctxn = api::i(m, "context");
            if ctxn > 0 {
                r.append(&util::muted(&format!("{}K", ctxn / 1000)));
            }
            b.set_child(Some(&r));
            let refv = api::s(m, "ref").to_string();
            let w = w.clone();
            let pop2 = pop.clone();
            b.connect_clicked(move |_| {
                pop2.popdown();
                if let Some(p) = w.upgrade() {
                    p.set_setting(json!({"model": refv, "effort": ""}));
                }
            });
            bx.append(&b);
        }
        if models.is_empty() {
            bx.append(&util::muted(&tr("agent.noModels")));
        }
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&bx));
        sw.set_max_content_height(360);
        sw.set_propagate_natural_height(true);
        sw.set_min_content_width(240);
        pop.set_child(Some(&sw));
        self.model_btn.set_popover(Some(&pop));
        // 思考档位
        let efforts: Vec<String> = cur.as_ref().map(|m| api::arr(m, "efforts").iter().filter_map(|e| e.as_str().map(String::from)).filter(|e| e != "default").collect()).unwrap_or_default();
        self.effort_btn.set_visible(!efforts.is_empty());
        let ce = s.get("effort").and_then(Value::as_str).unwrap_or("").to_string();
        self.effort_btn.set_label(&if ce.is_empty() { tr("agent.effort.default") } else { tr(&format!("agent.effort.{ce}")) });
        let epop = gtk::Popover::new();
        let ebx = util::vbox(1);
        util::margin(&ebx, 4);
        for e in std::iter::once(String::new()).chain(efforts) {
            let b = gtk::Button::with_label(&if e.is_empty() { tr("agent.effort.default") } else { tr(&format!("agent.effort.{e}")) });
            b.add_css_class("flat");
            let w = w.clone();
            let pop2 = epop.clone();
            b.connect_clicked(move |_| {
                pop2.popdown();
                if let Some(p) = w.upgrade() {
                    p.set_setting(json!({"effort": e}));
                }
            });
            ebx.append(&b);
        }
        epop.set_child(Some(&ebx));
        self.effort_btn.set_popover(Some(&epop));
        // 用量
        let u = self.usage.borrow().clone();
        let total = self.conv.borrow().get("usage").cloned().unwrap_or(Value::Null);
        let k = |n: i64| if n >= 10000 { format!("{}K", n / 1000) } else { n.to_string() };
        let mut txt = trf!("agent.usage.context", pct = self.ctx_pct(), n = k(api::i(&u, "context")));
        if !total.is_null() {
            txt.push('\n');
            txt.push_str(&trf!("agent.usage.total", i = k(api::i(&total, "input")), o = k(api::i(&total, "output")), c = k(api::i(&total, "cache_read")), r = api::i(&total, "requests")));
        }
        txt.push('\n');
        txt.push_str(&tr("agent.usage.hint"));
        self.ring_pop_label.set_text(&txt);
        self.ring.queue_draw();
    }

    fn ctx_pct(&self) -> i64 {
        let u = self.usage.borrow();
        let used = api::i(&u, "context") as f64;
        let model_ctx = {
            let s = self.settings();
            let cur = s.get("model").and_then(Value::as_str).filter(|x| !x.is_empty()).map(String::from).unwrap_or_else(|| self.default_model.borrow().clone());
            self.models.borrow().iter().find(|m| api::s(m, "ref") == cur).map(|m| api::i(m, "context")).unwrap_or(0) as f64
        };
        let win = if model_ctx > 0.0 { model_ctx } else { api::i(&u, "window") as f64 };
        if used <= 0.0 || win <= 0.0 {
            return 0;
        }
        let limit = {
            let l = api::i(&u, "limit") as f64;
            if l > 0.0 {
                l
            } else {
                (win - (win * 0.15).max(16000.0)).max(win * 0.75)
            }
        };
        ((used / limit) * 100.0).round().min(100.0) as i64
    }

    fn scroll_bottom(&self) {
        let sw = self.scroller.clone();
        glib::idle_add_local_once(move || {
            let adj = sw.vadjustment();
            adj.set_value(adj.upper() - adj.page_size());
        });
    }

    // ---------- 审批与提问 ----------

    fn interaction_card(&self, it: &Value) -> gtk::Box {
        let card = util::vbox(6);
        card.add_css_class("lemi-card");
        if api::b(it, "production") {
            card.add_css_class("prod");
        }
        let kind = api::s(it, "kind").to_string();
        let id = api::s(it, "id").to_string();
        let w = self.me.borrow().clone();
        let reply = move |r: &'static str, msg: String, ans: Option<Value>| {
            let w = w.clone();
            let id = id.clone();
            glib::spawn_future_local(async move {
                if let Some(p) = w.upgrade() {
                    p.respond(&id, r, &msg, ans).await;
                }
            });
        };
        let reply = Rc::new(reply);
        match kind.as_str() {
            "approval" => {
                let head = util::hbox(6);
                head.append(&icons::image("shield", 15));
                head.append(&util::heading(&tr("agent.approve.title")));
                if api::b(it, "production") {
                    head.append(&util::badge(&tr("agent.approve.prod"), "danger"));
                }
                head.append(&util::badge(&tr(&format!("agent.approve.class.{}", api::s(it, "class"))), ""));
                head.append(&util::spacer());
                if !api::s(it, "reason").is_empty() {
                    head.append(&util::info_tip(api::s(it, "reason")));
                }
                card.append(&head);
                let wh = format!("{}{}", api::s(it, "connection_name"), if api::s(it, "db").is_empty() { String::new() } else { format!(" · {}", api::s(it, "db")) });
                card.append(&util::muted(&wh));
                if !api::s(it, "explanation").is_empty() {
                    card.append(&util::label(api::s(it, "explanation")));
                }
                card.append(&sql_view(api::s(it, "sql"), api::s(it, "driver")));
                if !api::s(it, "dangerous").is_empty() {
                    card.append(&util::message_box("error", api::s(it, "dangerous")));
                }
                if !api::s(it, "estimate").is_empty() {
                    card.append(&util::muted(api::s(it, "estimate")));
                }
                let tables: Vec<String> = api::arr(it, "tables").iter().map(|t| [api::s(t, "database"), api::s(t, "table")].iter().filter(|x| !x.is_empty()).copied().collect::<Vec<_>>().join(".")).collect();
                if !tables.is_empty() {
                    card.append(&util::muted(&format!("{}：{}", tr("agent.approve.tables"), tables.join(", "))));
                }
                if let Some(ddl) = it.get("related_ddl").and_then(Value::as_object) {
                    if !ddl.is_empty() {
                        let exp = gtk::Expander::new(Some(&tr("agent.approve.showDDL")));
                        let bx = util::vbox(4);
                        for (k, v) in ddl {
                            bx.append(&util::muted(k));
                            bx.append(&sql_view(v.as_str().unwrap_or(""), api::s(it, "driver")));
                        }
                        exp.set_child(Some(&bx));
                        card.append(&exp);
                    }
                }
                let note = gtk::Entry::new();
                note.set_placeholder_text(Some(&tr("agent.approve.rejectHint")));
                note.set_visible(false);
                card.append(&note);
                let btns = util::hbox(6);
                let once = util::primary(&tr("agent.approve.once"));
                let always = gtk::Button::with_label(&tr("agent.approve.always"));
                let reject = gtk::Button::with_label(&tr("agent.approve.reject"));
                reject.add_css_class("flat");
                btns.append(&once);
                btns.append(&always);
                btns.append(&util::spacer());
                btns.append(&reject);
                card.append(&btns);
                let r1 = reply.clone();
                once.connect_clicked(move |_| r1("once", String::new(), None));
                let r2 = reply.clone();
                always.connect_clicked(move |_| r2("always", String::new(), None));
                let r3 = reply.clone();
                reject.connect_clicked(move |b| {
                    if !WidgetExt::is_visible(&note) {
                        note.set_visible(true);
                        b.set_label(&tr("agent.approve.rejectStop"));
                        b.add_css_class("destructive-action");
                        let nb = b.clone();
                        note.connect_changed(move |e| nb.set_label(&if e.text().trim().is_empty() { tr("agent.approve.rejectStop") } else { tr("agent.approve.rejectWithNote") }));
                        note.grab_focus();
                        return;
                    }
                    r3("reject", note.text().trim().to_string(), None);
                });
            }
            "doom_loop" => {
                let head = util::hbox(6);
                head.append(&icons::image("refresh", 15));
                head.append(&util::heading(&tr("agent.doom.title")));
                card.append(&head);
                card.append(&util::label(&trf!("agent.doom.desc", tool = api::s(it, "tool"))));
                let args = util::label(&serde_json::to_string_pretty(it.get("args").unwrap_or(&Value::Null)).unwrap_or_default());
                args.add_css_class("lemi-mono");
                args.add_css_class("lemi-small");
                args.set_wrap(true);
                card.append(&args);
                let note = gtk::Entry::new();
                note.set_placeholder_text(Some(&tr("agent.doom.rejectHint")));
                card.append(&note);
                let btns = util::hbox(6);
                let cont = util::primary(&tr("agent.doom.continue"));
                let stop = gtk::Button::with_label(&tr("agent.doom.stop"));
                btns.append(&cont);
                btns.append(&util::spacer());
                btns.append(&stop);
                card.append(&btns);
                let r1 = reply.clone();
                cont.connect_clicked(move |_| r1("once", String::new(), None));
                let r2 = reply.clone();
                stop.connect_clicked(move |_| r2("reject", note.text().trim().to_string(), None));
            }
            _ => {
                let head = util::hbox(6);
                head.append(&icons::image("question", 15));
                head.append(&util::heading(&tr("agent.ask.title")));
                card.append(&head);
                let qs = api::arr(it, "questions").to_vec();
                let answers: Rc<RefCell<Vec<(Vec<String>, gtk::Entry, bool)>>> = Rc::new(RefCell::new(Vec::new()));
                for q in &qs {
                    let multiple = api::b(q, "multiple");
                    let qt = util::hbox(6);
                    if !api::s(q, "header").is_empty() {
                        qt.append(&util::badge(api::s(q, "header"), "accent"));
                    }
                    let ql = util::label(api::s(q, "question"));
                    ql.set_wrap(true);
                    qt.append(&ql);
                    card.append(&qt);
                    let idx = answers.borrow().len();
                    let other = gtk::Entry::new();
                    other.set_placeholder_text(Some(&if api::arr(q, "options").is_empty() { tr("agent.ask.input") } else { tr("agent.ask.other") }));
                    let mut first: Option<gtk::CheckButton> = None;
                    for o in api::arr(q, "options") {
                        let label = api::s(o, "label").to_string();
                        let c = gtk::CheckButton::with_label(&label);
                        if !multiple {
                            if let Some(f) = &first {
                                c.set_group(Some(f));
                            } else {
                                first = Some(c.clone());
                            }
                        }
                        if !api::s(o, "description").is_empty() {
                            c.set_tooltip_text(Some(api::s(o, "description")));
                        }
                        let a = answers.clone();
                        c.connect_toggled(move |c| {
                            let mut a = a.borrow_mut();
                            if let Some(entry) = a.get_mut(idx) {
                                if c.is_active() {
                                    if !multiple {
                                        entry.0.clear();
                                    }
                                    entry.0.push(label.clone());
                                } else {
                                    entry.0.retain(|x| *x != label);
                                }
                            }
                        });
                        card.append(&c);
                    }
                    card.append(&other);
                    answers.borrow_mut().push((Vec::new(), other, multiple));
                }
                let submit = util::primary(&tr("agent.ask.submit"));
                submit.set_halign(gtk::Align::Start);
                card.append(&submit);
                let r = reply.clone();
                submit.connect_clicked(move |_| {
                    let list: Vec<Value> = answers
                        .borrow()
                        .iter()
                        .map(|(picked, other, multiple)| {
                            let mut vals = picked.clone();
                            if !other.text().trim().is_empty() {
                                vals.push(other.text().trim().to_string());
                            }
                            if *multiple {
                                json!(vals)
                            } else {
                                json!(vals.join("；"))
                            }
                        })
                        .collect();
                    r("once", String::new(), Some(Value::Array(list)));
                });
            }
        }
        card
    }
}

/// 工具卡片：一行摘要（状态、工具名、参数要点、耗时），展开后看 SQL、结果表格、图表、报告等。
fn tool_card(server: &str, t: &DraftTool) -> gtk::Box {
    let card = util::vbox(0);
    card.add_css_class("lemi-tool-card");
    let busy = matches!(t.status.as_str(), "input" | "pending" | "running" | "");
    if matches!(t.status.as_str(), "error") {
        card.add_css_class("error");
    }
    let args = if t.args.is_object() { t.args.clone() } else { serde_json::from_str(&t.args_text).unwrap_or(Value::Null) };
    let head = gtk::Button::new();
    head.add_css_class("flat");
    let row = util::hbox(6);
    if busy {
        row.append(&util::spinner());
    } else {
        let st = icons::image(match t.status.as_str() {
            "done" => "check",
            "denied" | "skipped" => "minus",
            _ => "close",
        }, 13);
        if t.status == "done" {
            st.add_css_class("lemi-success");
        } else {
            st.add_css_class("lemi-danger");
        }
        row.append(&st);
    }
    row.append(&icons::image(tool_icon(&t.name), 14));
    let name = util::label(if t.title.is_empty() { &t.name } else { &t.title });
    name.add_css_class("lemi-heading");
    row.append(&name);
    let brief = util::muted(&tool_brief(&t.name, &args, &t.args_text));
    util::ellipsize(&brief);
    brief.set_hexpand(true);
    row.append(&brief);
    let meta = match t.status.as_str() {
        "input" => tr("agent.tool.writing"),
        "pending" | "running" | "" => tr("agent.tool.running"),
        "denied" => tr("agent.tool.denied"),
        "interrupted" => tr("agent.tool.interrupted"),
        "skipped" => tr("agent.tool.skipped"),
        "lost" => tr("agent.tool.lost"),
        "error" => tr("agent.tool.failed"),
        _ => {
            if t.duration < 1000 {
                format!("{} ms", t.duration)
            } else {
                format!("{:.1} s", t.duration as f64 / 1000.0)
            }
        }
    };
    row.append(&util::muted(&meta));
    head.set_child(Some(&row));
    card.append(&head);
    let body = util::vbox(6);
    util::margin(&body, 8);
    let rich = matches!(t.name.as_str(), "create_chart" | "create_diagram" | "er_diagram" | "report_write");
    body.set_visible(rich && t.status == "done");
    let sql = args.get("sql").and_then(Value::as_str).unwrap_or("").to_string();
    let conn_id = args.get("connection_id").and_then(Value::as_str).unwrap_or("").to_string();
    let driver = ctx().conn(server, &conn_id).map(|c| c.driver).unwrap_or_default();
    if !sql.is_empty() {
        body.append(&sql_view(&sql, &driver));
    }
    if !busy {
        let data = &t.data;
        match t.name.as_str() {
            "run_query" if data.get("columns").is_some() => {
                let cols: Vec<ResultColumn> = serde_json::from_value(data.get("columns").cloned().unwrap_or(Value::Null)).unwrap_or_default();
                let rows: Vec<Vec<Value>> = serde_json::from_value(data.get("rows").cloned().unwrap_or(Value::Null)).unwrap_or_default();
                let n = rows.len();
                let grid = DataGrid::new();
                grid.set_data(&cols, rows, false, vec![]);
                grid.root.set_min_content_height(((n.min(8) as f64 + 1.6) * 24.0) as i32);
                grid.root.set_has_frame(true);
                body.append(&grid.root);
                let foot = util::hbox(6);
                foot.append(&util::badge(&format!("{}{}", trf!("agent.rowsN", n = api::i(data, "row_count")), if api::b(data, "truncated") { "+" } else { "" }), ""));
                let rid = util::muted(api::s(data, "result_id"));
                rid.add_css_class("lemi-mono");
                rid.add_css_class("lemi-small");
                foot.append(&rid);
                foot.append(&util::spacer());
                foot.append(&open_in_workspace(server, &conn_id, args.get("db").and_then(Value::as_str).unwrap_or(""), &sql));
                body.append(&foot);
            }
            "create_chart" if !api::s(data, "chart_id").is_empty() => body.append(&lemi_block::block(server, "chart", api::s(data, "chart_id"), api::s(data, "title"), None)),
            "create_diagram" | "er_diagram" if !api::s(data, "diagram_id").is_empty() => body.append(&lemi_block::block(server, "diagram", api::s(data, "diagram_id"), api::s(data, "title"), None)),
            "report_write" if !api::s(data, "report_id").is_empty() => {
                let r = util::hbox(8);
                r.add_css_class("lemi-card");
                r.append(&icons::image("report", 18));
                let col = util::vbox(2);
                col.append(&util::heading(api::s(data, "title")));
                col.append(&util::muted(&if api::b(data, "created") { tr("agent.reportCreated") } else { tr("agent.reportUpdated") }));
                r.append(&col);
                body.append(&r);
            }
            "task" => {
                let txt = t.text.trim_start_matches(|c: char| c != '>').trim_start_matches('>').replace("</task_result>", "");
                let md = MarkdownView::new(server);
                md.set_text(txt.trim(), false);
                body.append(&md.root);
                keep(&md.root, md.clone());
            }
            _ => {
                if !t.text.is_empty() {
                    let out = gtk::Label::new(Some(&t.text));
                    out.add_css_class("lemi-mono");
                    out.add_css_class("lemi-small");
                    out.set_wrap(true);
                    out.set_wrap_mode(gtk::pango::WrapMode::Char);
                    out.set_xalign(0.0);
                    out.set_selectable(true);
                    if t.status == "error" {
                        out.add_css_class("lemi-danger");
                    }
                    body.append(&out);
                }
                if (t.name == "execute_sql" || t.name == "explain_query") && !sql.is_empty() {
                    body.append(&open_in_workspace(server, &conn_id, args.get("db").and_then(Value::as_str).unwrap_or(""), &sql));
                }
            }
        }
    } else if !t.args_text.is_empty() && sql.is_empty() {
        let l = util::label(&t.args_text);
        l.add_css_class("lemi-mono");
        l.add_css_class("lemi-small");
        l.set_wrap(true);
        body.append(&l);
    }
    card.append(&body);
    let b2 = body.clone();
    head.connect_clicked(move |_| b2.set_visible(!b2.is_visible()));
    card
}

fn open_in_workspace(server: &str, conn_id: &str, db: &str, sql: &str) -> gtk::Button {
    let b = util::button(Some("terminal"), &tr("agent.openInWorkspace"));
    b.add_css_class("flat");
    let (server, conn_id, db, sql) = (server.to_string(), conn_id.to_string(), db.to_string(), sql.to_string());
    b.connect_clicked(move |_| {
        let (server, conn_id, db, sql) = (server.clone(), conn_id.clone(), db.clone(), sql.clone());
        glib::spawn_future_local(async move {
            match ctx().conn_fetch(&server, &conn_id).await {
                Ok(c) => {
                    crate::features::console::open(&server, &c, &db, &sql, true);
                }
                Err(_) => util::toast_error(&tr("agent.connGone")),
            }
        });
    });
    b
}

fn sql_view(sql: &str, driver: &str) -> gtk::Box {
    let ed = SqlEditor::new(&format!("sql:{}", if driver.is_empty() { "mysql" } else { driver }), false);
    ed.set_text(sql);
    ed.view.set_show_line_numbers(false);
    ed.root.add_css_class("lemi-code-block");
    let lines = sql.lines().count().clamp(1, 12) as i32;
    ed.root.set_size_request(-1, lines * 18 + 14);
    let holder = util::vbox(0);
    holder.append(&ed.root);
    keep(&holder, ed);
    holder
}

/// 让 Rc 控制器跟着控件活着（控件销毁时一起释放）。
fn keep<T: 'static>(w: &impl IsA<gtk::Widget>, v: Rc<T>) {
    unsafe {
        w.as_ref().set_data("lemi-keep", v);
    }
}

fn reasoning(text: &str, live: bool) -> gtk::Expander {
    let exp = gtk::Expander::new(Some(&if live { tr("agent.thinking") } else { tr("agent.thought") }));
    let l = gtk::Label::new(Some(text));
    l.set_wrap(true);
    l.set_xalign(0.0);
    l.add_css_class("lemi-muted");
    l.set_selectable(true);
    exp.set_child(Some(&l));
    exp
}

fn tool_icon(name: &str) -> &'static str {
    match name {
        "list_connections" => "server",
        "list_databases" => "database",
        "list_tables" | "read_result" | "workspace_open_table" => "table",
        "describe_tables" => "columns",
        "search_schema" => "search",
        "run_query" => "play",
        "explain_query" => "explain",
        "execute_sql" => "edit",
        "create_chart" => "chart",
        "create_diagram" => "flowchart",
        "er_diagram" => "erd",
        "report_write" | "report_read" => "report",
        "workspace_run_sql" => "terminal",
        "workspace_update_view" => "filter",
        "workspace_read_view" => "eye",
        "list_backups" | "backup_status" => "archive",
        "health_status" => "pulse",
        "task" => "robot",
        "ask_user" => "question",
        "todo_write" => "list-check",
        _ => "plug",
    }
}

fn tool_brief(name: &str, a: &Value, args_text: &str) -> String {
    let s = |k: &str| a.get(k).and_then(Value::as_str).unwrap_or("").to_string();
    let one = |x: String| x.split_whitespace().collect::<Vec<_>>().join(" ").chars().take(120).collect::<String>();
    match name {
        "run_query" | "execute_sql" | "explain_query" | "workspace_run_sql" => {
            let t = s("title");
            one(if !t.is_empty() { t } else if !s("sql").is_empty() { s("sql") } else { args_text.to_string() })
        }
        "describe_tables" => [s("db"), a.get("tables").and_then(Value::as_array).map(|x| x.iter().filter_map(Value::as_str).collect::<Vec<_>>().join(", ")).unwrap_or_default()].iter().filter(|x| !x.is_empty()).cloned().collect::<Vec<_>>().join(" · "),
        "list_tables" => [s("db"), s("pattern")].iter().filter(|x| !x.is_empty()).cloned().collect::<Vec<_>>().join(" · "),
        "search_schema" => s("query"),
        "create_chart" | "create_diagram" | "report_write" => s("title"),
        "er_diagram" => s("db"),
        "task" => s("description"),
        "workspace_open_table" => [s("db"), s("table")].iter().filter(|x| !x.is_empty()).cloned().collect::<Vec<_>>().join("."),
        "read_result" => s("result_id"),
        _ => String::new(),
    }
}

/// 发消息时带上的界面上下文：打开的标签与当前标签（同网页版 clientContext）。
fn client_context(server: &str) -> Value {
    let Some(wb) = crate::app::workbench() else { return json!({}) };
    let tabs: Vec<Value> = wb
        .tabs()
        .iter()
        .filter(|t| t.page.server() == server)
        .take(20)
        .map(|t| json!({"id": t.id, "kind": t.page.kind(), "connection_id": t.page.conn_id(), "db": t.page.db(), "table": t.page.table(), "title": t.page.title()}))
        .collect();
    json!({"open_tabs": tabs, "active_tab": wb.active().map(|t| t.id.clone()).unwrap_or_default()})
}
