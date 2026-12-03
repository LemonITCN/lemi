//! 先预览后执行（同网页版 drivers/elasticsearch/PlanDialog.vue，docs/drivers/elasticsearch.md §8）：打开即用 execute=false
//! 预览将执行的请求，确认后 execute=true 执行（服务端重新生成计划、逐步执行、逐步记审计，遇错即停）。执行结果里有 result
//! （reindex 的任务 ID 等）时在这里显示一次。危险操作的执行按钮为红色，可以要求输入对象名确认；生产库执行前再确认一次。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::{devtools, kit};
use crate::core::api;
use crate::core::model::Conn;
use crate::core::rpc::call;
use crate::core::tr;
use crate::trf;
use crate::widgets::{dialogs, util};

/// 一次预览执行。
pub struct PlanReq {
    pub server: String,
    pub conn: Conn,
    pub title: String,
    /// /designer 或 /actions
    pub path: &'static str,
    /// 请求体（不含 execute）
    pub body: Value,
    /// 危险操作：执行按钮为红色
    pub danger: bool,
    /// 要求输入的确认文字（对象名）
    pub confirm_name: Option<String>,
    /// 自测：直接用这份预览，不请求服务器
    pub preloaded: Option<Value>,
}

impl PlanReq {
    pub fn new(server: &str, conn: &Conn, title: &str, path: &'static str, body: Value) -> Self {
        PlanReq { server: server.into(), conn: conn.clone(), title: title.into(), path, body, danger: false, confirm_name: None, preloaded: None }
    }

    fn url(&self) -> String {
        format!("/connections/{}{}", api::enc(&self.conn.id), self.path)
    }

    fn with_execute(&self, execute: bool) -> Value {
        let mut b = self.body.clone();
        b["execute"] = json!(execute);
        b
    }
}

fn failed_at(r: &Value) -> i64 {
    r.get("failed_at").and_then(Value::as_i64).unwrap_or(-1)
}

/// 执行完全成功。
pub fn succeeded(r: &Option<Value>) -> bool {
    matches!(r, Some(v) if failed_at(v) < 0)
}

/// 至少执行了一步（部分失败时界面也要刷新）。
pub fn touched(r: &Option<Value>) -> bool {
    match r {
        Some(v) => failed_at(v) < 0 || api::i(v, "applied") > 0,
        None => false,
    }
}

fn strs(v: &Value, k: &str) -> Vec<String> {
    api::arr(v, k).iter().map(|x| x.as_str().map(String::from).unwrap_or_else(|| x.to_string())).collect()
}

/// 将执行的请求（显示用：编码过的占位符还原）。
fn statements_text(v: &Value) -> String {
    strs(v, "statements").iter().map(|s| devtools::display_statement(s)).collect::<Vec<_>>().join("\n\n")
}

/// 预览视图：警告、影响数量、不在同一事务里的提示、将执行的请求（或「没有需要执行的操作」）、输入对象名确认。
fn plan_view(plan: &Value, confirm_name: Option<&str>, typed: &gtk::Entry) -> gtk::Box {
    let col = util::vbox(10);
    for w in strs(plan, "warnings") {
        col.append(&kit::note("warning", &w, true));
    }
    if let Some(n) = plan.get("count").filter(|c| !c.is_null()) {
        col.append(&kit::note("info", &trf!("explorer.actCount", n = kit::value_text(n)), false));
    }
    let st = strs(plan, "statements");
    if !api::b(plan, "atomic") && st.len() > 1 {
        col.append(&kit::note("warning", &tr("table.nonAtomic"), true));
    }
    if st.is_empty() {
        col.append(&kit::note("info", &tr("explorer.actNothing"), false));
        return col;
    }
    let text = statements_text(plan);
    let lines = text.lines().count() as i32;
    let (w, _) = kit::code_view(&text, (lines * 19 + 16).clamp(56, 380));
    col.append(&w);
    if let Some(name) = confirm_name {
        col.append(&kit::field(&trf!("explorer.actTypeName", name = name), false, typed));
    }
    col
}

/// 只给执行者看一次的结果（reindex 的任务 ID 等）：键值，每项可复制。
fn result_view(res: &Map<String, Value>) -> gtk::Box {
    let col = util::vbox(10);
    let task_only = res.len() == 1 && res.contains_key("task");
    let hint = if task_only { trf!("es.plan.task", task = res.get("task").map(kit::value_text).unwrap_or_default()) } else { tr("es.plan.resultHint") };
    col.append(&kit::note("info", &hint, false));
    let grid = gtk::Grid::new();
    grid.set_row_spacing(6);
    grid.set_column_spacing(10);
    for (i, (k, v)) in res.iter().enumerate() {
        let text = match v {
            Value::String(s) => s.clone(),
            other => other.to_string(),
        };
        grid.attach(&util::muted_line(k), 0, i as i32, 1, 1);
        let vl = util::label(&text);
        vl.add_css_class("lemi-mono");
        vl.add_css_class("lemi-es-value");
        vl.set_selectable(true);
        vl.set_wrap(true);
        vl.set_wrap_mode(gtk::pango::WrapMode::Char);
        vl.set_max_width_chars(60);
        vl.set_hexpand(true);
        grid.attach(&vl, 1, i as i32, 1, 1);
        let copy = util::icon_button("copy", &tr("common.copy"));
        copy.connect_clicked(move |_| {
            util::copy_text(&text);
            util::toast_info(&tr("common.copied"));
        });
        grid.attach(&copy, 2, i as i32, 1, 1);
    }
    col.append(&grid);
    col
}

/// 对话框的控件与状态（同步建好；异步部分只有取预览与执行）。
struct PlanUi {
    req: PlanReq,
    d: Rc<dialogs::Dialog>,
    body_box: gtk::Box,
    err: gtk::Label,
    copy: gtk::Button,
    cancel: gtk::Button,
    run: gtk::Button,
    typed: gtk::Entry,
    statements: RefCell<String>,
    finished: RefCell<Option<Value>>,
}

impl PlanUi {
    fn build(req: PlanReq) -> Rc<PlanUi> {
        kit::ensure_css();
        let d = dialogs::Dialog::new(None, &req.title, 640);
        let body_box = util::vbox(10);
        d.content.append(&body_box);
        let err = kit::error_box();
        d.content.append(&err);
        let copy = util::button(Some("copy"), &tr("common.copy"));
        copy.add_css_class("flat");
        copy.set_sensitive(false);
        d.footer_start.append(&copy);
        let cancel = d.add_button(&tr("common.cancel"), "cancel", "");
        let run = d.add_button(&tr("explorer.actRun"), "run", if req.danger || req.conn.is_prod() { "danger" } else { "primary" });
        run.set_sensitive(false);
        let typed = gtk::Entry::new();
        typed.add_css_class("lemi-mono");
        let loading = util::hbox(8);
        loading.append(&util::spinner());
        loading.append(&util::muted_line(&tr("common.loading")));
        body_box.append(&loading);
        let ui = Rc::new(PlanUi { req, d, body_box, err, copy, cancel, run, typed, statements: RefCell::new(String::new()), finished: RefCell::new(None) });
        let w = Rc::downgrade(&ui);
        ui.copy.connect_clicked(move |_| {
            if let Some(ui) = w.upgrade() {
                util::copy_text(&ui.statements.borrow());
                util::toast_info(&tr("common.copied"));
            }
        });
        let w = Rc::downgrade(&ui);
        ui.typed.connect_changed(move |_| {
            if let Some(ui) = w.upgrade() {
                ui.run.set_sensitive(ui.can_run());
            }
        });
        let w = Rc::downgrade(&ui);
        ui.typed.connect_activate(move |_| {
            if let Some(ui) = w.upgrade() {
                if ui.can_run() {
                    ui.d.respond("run");
                }
            }
        });
        ui
    }

    fn can_run(&self) -> bool {
        !self.statements.borrow().is_empty() && self.finished.borrow().is_none() && self.req.confirm_name.as_ref().map(|w| self.typed.text().trim() == w.as_str()).unwrap_or(true)
    }

    /// 显示预览（取不到时显示错误）。
    fn show_plan(&self, plan: Result<Value, String>) {
        util::clear_box(&self.body_box);
        match plan {
            Ok(p) => {
                self.body_box.append(&plan_view(&p, self.req.confirm_name.as_deref(), &self.typed));
                self.statements.replace(statements_text(&p));
            }
            Err(e) => kit::set_error(&self.err, &e),
        }
        let has = !self.statements.borrow().is_empty();
        self.copy.set_sensitive(has);
        self.run.set_sensitive(self.can_run());
        if self.req.confirm_name.is_some() && has {
            self.typed.grab_focus();
        } else if self.run.is_sensitive() {
            self.d.set_default(&self.run);
        }
    }

    /// 只显示一次的结果：换成「完成」。
    fn show_result(&self, res: &Map<String, Value>) {
        util::clear_box(&self.body_box);
        self.body_box.append(&result_view(res));
        util::clear_box(&self.d.footer);
        util::clear_box(&self.d.footer_start);
        let ok = self.d.add_button(&tr("common.done"), "done", "primary");
        self.d.set_default(&ok);
    }

    /// 执行一次；返回 true 表示对话框可以结束（成功，或显示了一次性结果之后）。
    async fn execute(&self) -> bool {
        if !self.can_run() {
            return false;
        }
        let conn = &self.req.conn;
        if conn.is_prod() && !dialogs::confirm(Some(&self.d.window), &tr("dataio.prodDangerTitle"), &trf!("explorer.actProdHint", conn = conn.name), &tr("common.confirm"), true).await {
            return false;
        }
        self.run.set_sensitive(false);
        self.cancel.set_sensitive(false);
        kit::set_error(&self.err, "");
        let res = api::post(&self.req.server, &self.req.url(), self.req.with_execute(true)).await;
        self.cancel.set_sensitive(true);
        let v = match res {
            Ok(v) => v,
            Err(e) => {
                kit::set_error(&self.err, &e.text());
                self.run.set_sensitive(self.can_run());
                return false;
            }
        };
        self.finished.replace(Some(v.clone()));
        if touched(&Some(v.clone())) {
            // 结构变了：补全快照作废
            let _ = call("lang.invalidate", json!({"server": self.req.server, "connection_id": conn.id})).await;
        }
        if failed_at(&v) >= 0 {
            kit::set_error(&self.err, &trf!("explorer.actFailed", n = failed_at(&v) + 1, applied = api::i(&v, "applied"), err = api::s(&v, "error")));
            return false;
        }
        if let Some(res) = v.get("result").and_then(Value::as_object).filter(|m| !m.is_empty()) {
            self.show_result(res);
            let _ = self.d.run().await;
            return true;
        }
        util::toast_ok(&trf!("explorer.actDone", name = self.req.title));
        true
    }
}

/// 预览并执行 POST /connections/{cid}{path}。返回最后一次执行的响应（没执行为 None；是否成功用 succeeded / touched 判断）。
pub async fn open(req: PlanReq) -> Option<Value> {
    let ui = PlanUi::build(req);
    ui.d.window.present();
    let plan = match ui.req.preloaded.clone() {
        Some(p) => Ok(p),
        None => api::post(&ui.req.server, &ui.req.url(), ui.req.with_execute(false)).await.map_err(|e| e.text()),
    };
    ui.show_plan(plan);
    loop {
        if ui.d.run().await.as_deref() != Some("run") {
            break;
        }
        if ui.execute().await {
            break;
        }
    }
    ui.d.close();
    ui.finished.take()
}
