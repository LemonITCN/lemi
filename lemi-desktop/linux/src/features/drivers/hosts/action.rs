//! 对象树上的管理动作（网页版 explorer/ActionDialog.vue，docs/drivers.md §3、§12.8）：填参数 → POST /connections/{cid}/actions
//! 预览将执行的命令（警告、影响的对象数、「不在同一事务里」）→ 确认后执行；执行失败时报告第几步失败、前面几步已执行。
//! 没有参数的动作打开就预览。危险动作（删除、清空、按模式删键、清空库）要输入对象名才能执行，生产库再确认一次。
//! 执行响应里的 result（新建 API Key 的密钥、reindex 的后台任务 ID…）只显示一次（`show_plan_result`，关掉就看不到）。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::future::Future;
use std::pin::Pin;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::nav;
use crate::core::api;
use crate::core::rpc::RpcError;
use crate::core::{icons, strings, tr};
use crate::features::drivers::{self, ActionField, NodeCtx};
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

/// 取计划：参数为 (execute, params)，返回 /actions 的响应（自测时换成写死的计划）。
pub type Planner = Rc<dyn Fn(bool, Value) -> Pin<Box<dyn Future<Output = Result<Value, RpcError>>>>>;

/// 动作的参数字段：驱动登记了 action_fields 且返回 Some 时用它，否则用通用字段。
pub fn fields_for(ctx: &NodeCtx, action: &str) -> Vec<ActionField> {
    drivers::get(&ctx.conn.driver).and_then(|d| d.action_fields.as_ref().and_then(|f| f(action, &ctx.node))).unwrap_or_else(|| ActionField::generic(action, &ctx.node))
}

/// 默认的取计划方式：POST /connections/{cid}/actions。
pub fn default_planner(ctx: &NodeCtx, action: &str) -> Planner {
    let (server, conn_id, action) = (ctx.server.clone(), ctx.conn.id.clone(), action.to_string());
    let (catalog, db, table) = (ctx.catalog(), ctx.db(), nav::ref_of(&ctx.node, "table"));
    Rc::new(move |execute: bool, params: Value| {
        let mut body = json!({"action": action, "db": db, "table": table, "params": params, "execute": execute});
        if !catalog.is_empty() {
            body["catalog"] = json!(catalog);
        }
        let (server, path) = (server.clone(), format!("/connections/{}/actions", api::enc(&conn_id)));
        Box::pin(async move { api::post(&server, &path, body).await })
    })
}

/// 打开通用的管理动作对话框；执行成功后（或部分执行后）刷新对象树，并把只给这一次看的结果显示出来。
pub fn run_action(ctx: &NodeCtx, action: &str, parent: Option<&gtk::Window>) {
    let fields = fields_for(ctx, action);
    let planner = default_planner(ctx, action);
    let dlg = ActionDialog::new(ctx.clone(), action, fields, planner, parent);
    let parent = parent.cloned();
    let ctx = ctx.clone();
    let action = action.to_string();
    glib::spawn_future_local(async move {
        let out = dlg.run().await;
        if !out.done {
            return;
        }
        if let Some(r) = out.result {
            show_plan_result(parent.as_ref(), &r);
        }
        close_tabs_after(&ctx, &action);
        (ctx.refresh)();
    });
}

/// 删除、改名、删库之后关掉这个对象（删库时是库里全部对象）的表格、数据视图与结构标签（网页版 afterAction）。
fn close_tabs_after(ctx: &NodeCtx, action: &str) {
    if !matches!(action, "drop" | "rename" | "drop_database") {
        return;
    }
    let Some(wb) = crate::app::workbench() else { return };
    let (db, object) = (ctx.db(), nav::object_of(&ctx.node));
    for t in wb.tabs() {
        let p = &t.page;
        if p.server() != ctx.server || p.conn_id() != ctx.conn.id || p.db() != db || !matches!(p.kind(), "table" | "structure") {
            continue;
        }
        if action == "drop_database" || p.table() == object {
            wb.remove(&t.id);
        }
    }
}

/// 对话框结束时的结果。
pub struct ActionOutcome {
    /// 执行过（全部成功，或失败前已执行了几步）：调用方据此刷新对象树
    pub done: bool,
    /// 执行响应里的 result（只给这一次看）
    pub result: Option<Value>,
}

enum Input {
    Entry(gtk::Entry),
    Text(gtk::TextView),
    Select(gtk::DropDown, Vec<String>),
}

impl Input {
    fn text(&self) -> String {
        match self {
            Input::Entry(e) => e.text().to_string(),
            Input::Text(t) => util::text_of(t),
            Input::Select(dd, opts) => opts.get(dd.selected() as usize).cloned().unwrap_or_default(),
        }
    }
}

/// 管理动作对话框。
pub struct ActionDialog {
    pub dialog: Rc<Dialog>,
    ctx: NodeCtx,
    action: String,
    fields: Vec<ActionField>,
    inputs: Vec<(String, Input)>,
    planner: Planner,
    danger: bool,
    expected: String,
    language: String,
    stack: gtk::Stack,
    preview: gtk::Box,
    form_err: gtk::Label,
    typed: gtk::Entry,
    step: RefCell<String>,
    plan: RefCell<Option<Value>>,
    params: RefCell<Value>,
    error: RefCell<String>,
    busy: Cell<bool>,
    executing: Cell<bool>,
    run_btn: RefCell<Option<gtk::Button>>,
}

/// 对话框标题（explorer.actTitle.<动作>，没有时用菜单文字）。
fn title_of(ctx: &NodeCtx, action: &str) -> String {
    let key = format!("explorer.actTitle.{action}");
    let name = api::s(&ctx.node, "name").to_string();
    if strings::has(&key) {
        trf!(&key, name = name)
    } else {
        nav::action_label(action).trim_end_matches('…').to_string()
    }
}

fn field_label(f: &ActionField) -> String {
    let key = if f.label.is_empty() { format!("explorer.actField.{}", f.key) } else { f.label.clone() };
    if strings::has(&key) {
        tr(&key)
    } else {
        f.key.clone()
    }
}

/// 一行提示（图标 + 可折行的文字）。
fn note(icon: &str, text: &str, warn: bool) -> gtk::Box {
    let row = util::hbox(6);
    let ic = icons::image(icon, 14);
    ic.set_valign(gtk::Align::Start);
    ic.set_margin_top(2);
    let l = gtk::Label::new(Some(text));
    l.set_xalign(0.0);
    l.set_wrap(true);
    l.set_wrap_mode(gtk::pango::WrapMode::WordChar);
    l.set_max_width_chars(64);
    l.set_hexpand(true);
    if warn {
        ic.add_css_class("lemi-warning");
        l.add_css_class("lemi-warning");
    } else {
        ic.add_css_class("lemi-muted");
        l.add_css_class("lemi-muted");
    }
    row.append(&ic);
    row.append(&l);
    row
}

impl ActionDialog {
    pub fn new(ctx: NodeCtx, action: &str, fields: Vec<ActionField>, planner: Planner, parent: Option<&gtk::Window>) -> Rc<Self> {
        super::style::ensure();
        let d = Dialog::new(parent, &title_of(&ctx, action), 600);
        let stack = gtk::Stack::new();
        stack.set_vhomogeneous(false);
        stack.set_hhomogeneous(false);
        stack.set_vexpand(true);
        // 参数表单
        let form = util::vbox(10);
        let grid = gtk::Grid::new();
        grid.set_row_spacing(10);
        grid.set_column_spacing(12);
        let mut inputs: Vec<(String, Input)> = Vec::new();
        for (i, f) in fields.iter().enumerate() {
            let r = i as i32;
            let label = util::label(&format!("{}{}", field_label(f), if f.required { " *" } else { "" }));
            label.add_css_class("lemi-form-label");
            label.set_halign(gtk::Align::End);
            let input = match f.kind.as_str() {
                "select" => {
                    let opts: Vec<(String, String)> = f.options.iter().map(|o| (o.clone(), o.clone())).collect();
                    let cur = if f.value.is_empty() { f.options.first().cloned().unwrap_or_default() } else { f.value.clone() };
                    let dd = util::dropdown(&opts, &cur);
                    dd.set_hexpand(true);
                    grid.attach(&dd, 1, r, 1, 1);
                    label.set_valign(gtk::Align::Center);
                    Input::Select(dd, f.options.clone())
                }
                "textarea" | "json" => {
                    let (sw, tv) = util::text_area(&f.value, true, 5);
                    sw.set_size_request(-1, if f.kind == "json" { 120 } else { 96 });
                    sw.set_hexpand(true);
                    sw.add_css_class("lemi-code-block");
                    let col = util::vbox(4);
                    col.append(&sw);
                    if !f.placeholder.is_empty() {
                        let ph = util::muted_line(&trf!("table.exampleShort", example = f.placeholder));
                        ph.add_css_class("lemi-small");
                        col.append(&ph);
                    }
                    grid.attach(&col, 1, r, 1, 1);
                    label.set_valign(gtk::Align::Start);
                    label.set_margin_top(4);
                    Input::Text(tv)
                }
                _ => {
                    let e = util::entry(&f.value, &f.placeholder);
                    e.add_css_class("lemi-mono");
                    e.set_hexpand(true);
                    e.set_activates_default(true);
                    if f.kind == "number" {
                        e.set_input_purpose(gtk::InputPurpose::Number);
                    }
                    grid.attach(&e, 1, r, 1, 1);
                    label.set_valign(gtk::Align::Center);
                    Input::Entry(e)
                }
            };
            grid.attach(&label, 0, r, 1, 1);
            inputs.push((f.key.clone(), input));
        }
        form.append(&grid);
        let form_err = util::message_box("error", "");
        form_err.set_visible(false);
        form.append(&form_err);
        stack.add_named(&form, Some("form"));
        // 预览
        let preview = util::vbox(10);
        stack.add_named(&preview, Some("preview"));
        d.content.append(&stack);
        let typed = gtk::Entry::new();
        typed.add_css_class("lemi-mono");
        typed.set_activates_default(true);
        let step = if fields.is_empty() { "preview" } else { "form" };
        let me = Rc::new(ActionDialog {
            dialog: d,
            danger: nav::is_danger(action),
            expected: api::s(&ctx.node, "name").to_string(),
            language: nav::language_of(&ctx.server, &ctx.conn),
            ctx,
            action: action.to_string(),
            fields,
            inputs,
            planner,
            stack,
            preview,
            form_err,
            typed: typed.clone(),
            step: RefCell::new(step.to_string()),
            plan: RefCell::new(None),
            params: RefCell::new(json!({})),
            error: RefCell::new(String::new()),
            busy: Cell::new(false),
            executing: Cell::new(false),
            run_btn: RefCell::new(None),
        });
        {
            let w = Rc::downgrade(&me);
            typed.connect_changed(move |_| {
                if let Some(me) = w.upgrade() {
                    me.update_run();
                }
            });
        }
        me.render();
        // 第一个输入框拿到焦点
        if let Some((_, Input::Entry(e))) = me.inputs.first() {
            e.grab_focus();
        }
        me
    }

    /// 显示对话框直到结束（取消、关闭或执行成功）。
    pub async fn run(self: &Rc<Self>) -> ActionOutcome {
        let mut out = ActionOutcome { done: false, result: None };
        if *self.step.borrow() == "preview" {
            let me = self.clone();
            glib::spawn_future_local(async move { me.preview().await });
        }
        loop {
            let r = self.dialog.run().await;
            match r.as_deref() {
                Some("preview") => self.preview().await,
                Some("back") => {
                    if !self.busy.get() {
                        self.step.replace("form".into());
                        self.error.replace(String::new());
                        self.render();
                    }
                }
                Some("run") => {
                    if let Some(res) = self.execute().await {
                        out.done = true;
                        if res.finished {
                            out.result = res.result;
                            break;
                        }
                    }
                }
                _ => {
                    if self.executing.get() {
                        // 执行中不能关
                        continue;
                    }
                    break;
                }
            }
        }
        self.dialog.close();
        out
    }

    /// 已经取到预览的计划（自测等待用）。
    pub fn has_plan(&self) -> bool {
        self.plan.borrow().is_some() && !self.busy.get()
    }

    /// 自测用：填一个参数框。
    pub fn set_input_for_test(&self, key: &str, text: &str) {
        for (k, i) in &self.inputs {
            if k == key {
                match i {
                    Input::Entry(e) => e.set_text(text),
                    Input::Text(t) => t.buffer().set_text(text),
                    Input::Select(dd, opts) => {
                        if let Some(p) = opts.iter().position(|o| o == text) {
                            dd.set_selected(p as u32);
                        }
                    }
                }
            }
        }
    }

    /// 自测用：在确认框里输入对象名。
    pub fn type_name_for_test(&self, text: &str) {
        self.typed.set_text(text);
    }

    /// 动作（action 词表里的词）。
    pub fn action(&self) -> &str {
        &self.action
    }

    fn params_from_form(&self) -> Result<Value, String> {
        let values: HashMap<String, String> = self.inputs.iter().map(|(k, i)| (k.clone(), i.text())).collect();
        ActionField::params(&self.fields, &values)
    }

    async fn preview(self: &Rc<Self>) {
        if self.busy.get() {
            return;
        }
        self.error.replace(String::new());
        self.form_err.set_visible(false);
        let params = match self.params_from_form() {
            Ok(p) => p,
            Err(key) => {
                let label = self.fields.iter().find(|f| f.key == key).map(field_label).unwrap_or(key);
                self.form_err.set_text(&trf!("explorer.actFieldBad", field = label));
                self.form_err.set_visible(true);
                return;
            }
        };
        self.params.replace(params.clone());
        self.busy.set(true);
        self.render();
        let r = (self.planner)(false, params).await;
        self.busy.set(false);
        match r {
            Ok(plan) => {
                self.plan.replace(Some(plan));
                self.typed.set_text("");
                self.step.replace("preview".into());
            }
            Err(e) => {
                // 有参数时停在表单上改参数
                if self.fields.is_empty() {
                    self.error.replace(e.text());
                    self.step.replace("preview".into());
                } else {
                    self.form_err.set_text(&e.text());
                    self.form_err.set_visible(true);
                }
            }
        }
        self.render();
    }

    fn statements(&self) -> Vec<String> {
        self.plan.borrow().as_ref().map(|p| api::arr(p, "statements").iter().filter_map(|s| s.as_str().map(String::from)).collect()).unwrap_or_default()
    }

    fn can_run(&self) -> bool {
        self.plan.borrow().is_some() && !self.statements().is_empty() && !self.busy.get() && (!self.danger || self.typed.text().trim() == self.expected)
    }

    fn update_run(&self) {
        if let Some(b) = self.run_btn.borrow().as_ref() {
            b.set_sensitive(self.can_run());
        }
    }

    /// 执行；返回 None 表示没有执行（用户取消了确认或请求失败）。
    async fn execute(self: &Rc<Self>) -> Option<ExecResult> {
        if !self.can_run() {
            return None;
        }
        let conn = self.ctx.conn.clone();
        if self.danger && conn.is_prod() {
            let parent = Some(self.dialog.window.clone());
            if !dialogs::confirm(parent.as_ref(), &tr("dataio.prodDangerTitle"), &trf!("explorer.actProdHint", conn = conn.name), &tr("common.confirm"), true).await {
                return None;
            }
        }
        self.busy.set(true);
        self.executing.set(true);
        self.error.replace(String::new());
        self.render();
        // 先取出参数再等待：借用不能跨 await（执行期间表单回调可能要改它）
        let params = self.params.borrow().clone();
        let r = (self.planner)(true, params).await;
        self.busy.set(false);
        self.executing.set(false);
        let out = match r {
            Ok(v) => {
                let failed = v.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
                if failed >= 0 {
                    self.error.replace(trf!("explorer.actFailed", n = failed + 1, applied = api::i(&v, "applied"), err = api::s(&v, "error")));
                    // 预览里的语句保留，补上执行的结果
                    let mut plan = self.plan.borrow().clone().unwrap_or(json!({}));
                    if let (Some(p), Some(o)) = (plan.as_object_mut(), v.as_object()) {
                        for (k, x) in o {
                            p.insert(k.clone(), x.clone());
                        }
                    }
                    self.plan.replace(Some(plan));
                    // 前面几步已经执行：关掉对话框后照样刷新对象树
                    if api::i(&v, "applied") > 0 {
                        Some(ExecResult { finished: false, result: None })
                    } else {
                        None
                    }
                } else {
                    util::toast_ok(&trf!("explorer.actDone", name = api::s(&self.ctx.node, "name")));
                    let result = v.get("result").cloned().filter(|r| !is_empty_result(r));
                    Some(ExecResult { finished: true, result })
                }
            }
            Err(e) => {
                self.error.replace(e.text());
                None
            }
        };
        self.render();
        out
    }

    fn render(&self) {
        let step = self.step.borrow().clone();
        self.stack.set_visible_child_name(&step);
        // 底部按钮
        util::clear_box(&self.dialog.footer);
        util::clear_box(&self.dialog.footer_start);
        self.run_btn.replace(None);
        if step == "form" {
            let cancel = self.dialog.add_button(&tr("common.cancel"), "cancel", "");
            cancel.set_sensitive(!self.busy.get());
            let pv = self.dialog.add_button(&tr("explorer.actPreview"), "preview", "primary");
            pv.set_sensitive(!self.busy.get());
            self.dialog.set_default(&pv);
            return;
        }
        if !self.fields.is_empty() {
            let back = util::button(Some("chevron-left"), &tr("common.back"));
            back.add_css_class("flat");
            back.set_sensitive(!self.busy.get());
            let d = Rc::downgrade(&self.dialog);
            back.connect_clicked(move |_| {
                if let Some(d) = d.upgrade() {
                    d.respond("back");
                }
            });
            self.dialog.footer_start.append(&back);
        }
        let cancel = self.dialog.add_button(&tr("common.cancel"), "cancel", "");
        cancel.set_sensitive(!self.executing.get());
        let style = if self.danger || self.ctx.conn.is_prod() { "danger" } else { "primary" };
        let run = self.dialog.add_button(&tr("explorer.actRun"), "run", style);
        run.set_sensitive(self.can_run());
        self.dialog.set_default(&run);
        self.run_btn.replace(Some(run));
        self.render_preview();
    }

    fn render_preview(&self) {
        let pv = &self.preview;
        // 输入确认名的框在重建时保留（只是挪个位置）
        if self.typed.parent().is_some() {
            self.typed.unparent();
        }
        util::clear_box(pv);
        let plan = self.plan.borrow().clone();
        if self.busy.get() && plan.is_none() {
            let row = util::hbox(8);
            row.append(&util::spinner());
            row.append(&util::muted_line(&tr("common.loading")));
            pv.append(&row);
        }
        if let Some(p) = &plan {
            for w in api::arr(p, "warnings") {
                if let Some(s) = w.as_str() {
                    pv.append(&note("warning", s, true));
                }
            }
            if let Some(n) = p.get("count").filter(|c| !c.is_null()) {
                pv.append(&note("info", &trf!("explorer.actCount", n = crate::core::model::value_text(n)), false));
            }
            let stmts = self.statements();
            if !p.get("atomic").and_then(Value::as_bool).unwrap_or(false) && stmts.len() > 1 {
                pv.append(&note("warning", &tr("table.nonAtomic"), true));
            }
            if !stmts.is_empty() {
                let text = stmts.join("\n");
                let ed = SqlEditor::new(&self.language, false);
                ed.set_line_numbers_fixed(false);
                ed.view.set_wrap_mode(gtk::WrapMode::WordChar);
                ed.set_text(&text);
                let lines = text.lines().count().max(1) as i32;
                let z = crate::app::theme::zoom();
                ed.root.set_size_request(-1, ((lines * 19 + 14).clamp(60, 300) as f64 * z) as i32);
                ed.root.set_vexpand(false);
                ed.root.add_css_class("lemi-code-block");
                pv.append(&ed.root);
            } else if !self.busy.get() {
                pv.append(&note("info", &tr("explorer.actNothing"), false));
            }
            if self.danger && !stmts.is_empty() {
                let l = util::label(&trf!("explorer.actTypeName", name = self.expected));
                l.add_css_class("lemi-form-label");
                pv.append(&l);
                self.typed.set_placeholder_text(Some(&self.expected));
                pv.append(&self.typed);
            }
            if self.executing.get() {
                let row = util::hbox(8);
                row.append(&util::spinner());
                row.append(&util::muted_line(&tr("common.loading")));
                pv.append(&row);
            }
        }
        let err = self.error.borrow().clone();
        if !err.is_empty() {
            let b = util::message_box("error", &err);
            b.set_max_width_chars(64);
            pv.append(&b);
        }
    }
}

struct ExecResult {
    /// 全部执行成功（对话框可以关了）
    finished: bool,
    result: Option<Value>,
}

fn is_empty_result(v: &Value) -> bool {
    match v {
        Value::Null => true,
        Value::Object(o) => o.is_empty(),
        Value::Array(a) => a.is_empty(),
        Value::String(s) => s.is_empty(),
        _ => false,
    }
}

/// Plan 执行后的结果（新建 API Key 的密钥、reindex 的后台任务 ID…）：只显示这一次，每项可复制（网页版 dbusers 的执行结果窗）。
/// 只有后台任务 ID 时提示到监控里看进度。
pub fn show_plan_result(parent: Option<&gtk::Window>, result: &Value) {
    if is_empty_result(result) {
        return;
    }
    let d = Dialog::new(parent, &tr("dbusers.resultTitle"), 560);
    let rows: Vec<(String, String)> = match result.as_object() {
        Some(o) => o.iter().map(|(k, v)| (k.clone(), match v { Value::String(s) => s.clone(), other => other.to_string() })).collect(),
        None => vec![(String::new(), match result { Value::String(s) => s.clone(), other => serde_json::to_string_pretty(other).unwrap_or_default() })],
    };
    let task_only = result.as_object().map(|o| o.len() == 1 && o.contains_key("task")).unwrap_or(false);
    if task_only {
        d.content.append(&note("info", &trf!("es.plan.task", task = api::s(result, "task")), false));
    } else {
        d.content.append(&note("warning", &tr("dbusers.resultHint"), true));
    }
    let g = gtk::Grid::new();
    g.set_row_spacing(6);
    g.set_column_spacing(10);
    g.set_margin_top(6);
    for (i, (k, v)) in rows.iter().enumerate() {
        let r = i as i32;
        let kl = util::label(k);
        kl.add_css_class("lemi-host-kv-key");
        kl.set_valign(gtk::Align::Start);
        kl.set_margin_top(4);
        g.attach(&kl, 0, r, 1, 1);
        let vl = gtk::Label::new(Some(v));
        vl.set_xalign(0.0);
        vl.set_selectable(true);
        vl.set_wrap(true);
        vl.set_wrap_mode(gtk::pango::WrapMode::Char);
        // 最小宽度给足，按宽度量高度时不会被量成一列一个字（对话框被撑得很高）
        vl.set_width_chars(44);
        vl.set_max_width_chars(56);
        vl.set_hexpand(true);
        vl.add_css_class("lemi-mono");
        vl.add_css_class("lemi-hintbox");
        g.attach(&vl, 1, r, 1, 1);
        let copy = util::icon_button("copy", &tr("common.copy"));
        copy.set_valign(gtk::Align::Start);
        let text = v.clone();
        copy.connect_clicked(move |_| {
            util::copy_text(&text);
            util::toast_info(&tr("common.copied"));
        });
        g.attach(&copy, 2, r, 1, 1);
    }
    let sw = gtk::ScrolledWindow::new();
    sw.set_child(Some(&g));
    sw.set_propagate_natural_height(true);
    sw.set_max_content_height(420);
    sw.set_hscrollbar_policy(gtk::PolicyType::Never);
    d.content.append(&sw);
    let done = d.add_button(&tr("common.done"), "ok", "primary");
    d.set_default(&done);
    // 焦点放在「完成」上：可选中的值不会一打开就整段选中
    GtkWindowExt::set_focus(&d.window, Some(&done));
    glib::spawn_future_local(async move {
        let _ = d.run().await;
        d.close();
    });
}
