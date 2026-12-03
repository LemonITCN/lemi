//! 定时任务编辑（同网页版 TaskEditor）：名称与提示词、计划（每天 / 每周 / 每月 / 每小时 / Cron / 仅手动、时区）、
//! 模型与思考档位、连接与档位（只能收紧，不高于运行身份的上限）、通知（什么时候、发到哪些渠道）、按计划运行。
//! 修改要空间管理员，其他人只读。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::schedule;
use crate::core::{api, tr};
use crate::features::health::kit;
use crate::trf;
use crate::widgets::channel_picker::ChannelPicker;
use crate::widgets::dialogs::Dialog;
use crate::widgets::util;

/// 档位从低到高。
const LEVELS: [&str; 4] = ["hidden", "read", "write_auto", "full"];

/// 某个连接可选的档位（不高于上限）。
fn level_options(max: &str) -> Vec<(String, String)> {
    let i = LEVELS.iter().position(|l| *l == max).unwrap_or(0);
    LEVELS[..=i].iter().map(|l| (l.to_string(), tr(&format!("agent.level.{l}")))).collect()
}

/// 表单网格里的一行（标签 + 控件），可以整体隐藏。
struct GridRow {
    label: gtk::Box,
    widget: gtk::Widget,
}

impl GridRow {
    fn set_visible(&self, v: bool) {
        self.label.set_visible(v);
        self.widget.set_visible(v);
    }
}

fn grid() -> gtk::Grid {
    let g = gtk::Grid::new();
    g.set_row_spacing(10);
    g.set_column_spacing(12);
    g
}

/// 各段表单的标签列用同一个 SizeGroup，上下对齐。
fn grid_row(g: &gtk::Grid, labels: &gtk::SizeGroup, row: i32, label: &str, tip: &str, w: &impl IsA<gtk::Widget>) -> GridRow {
    let l = util::label_with_tip(label, tip);
    labels.add_widget(&l);
    l.set_halign(gtk::Align::End);
    l.set_valign(gtk::Align::Center);
    g.attach(&l, 0, row, 1, 1);
    g.attach(w, 1, row, 1, 1);
    GridRow { label: l, widget: w.as_ref().clone() }
}

fn section(title: &str, tip: &str) -> gtk::Box {
    let row = util::hbox(4);
    let l = util::heading(title);
    row.append(&l);
    if !tip.is_empty() {
        row.append(&util::info_tip(tip));
    }
    row.set_margin_top(6);
    row
}

/// 下拉框 + 选项值（选项会变：思考档位随模型变化）。
struct Choice {
    dd: gtk::DropDown,
    opts: RefCell<Vec<(String, String)>>,
}

impl Choice {
    fn new(opts: Vec<(String, String)>, selected: &str) -> Rc<Choice> {
        let dd = util::dropdown(&opts, selected);
        Rc::new(Choice { dd, opts: RefCell::new(opts) })
    }
    fn value(&self) -> String {
        util::dropdown_value(&self.dd, &self.opts.borrow())
    }
    fn set_options(&self, opts: Vec<(String, String)>, selected: &str) {
        let labels: Vec<&str> = opts.iter().map(|(_, l)| l.as_str()).collect();
        self.dd.set_model(Some(&gtk::StringList::new(&labels)));
        self.dd.set_selected(opts.iter().position(|(v, _)| v == selected).unwrap_or(0) as u32);
        *self.opts.borrow_mut() = opts;
    }
}

/// 模型的思考档位（`model` 为空时取空间默认模型）。
fn efforts_of(models: &[Value], model: &str, default: &str) -> Vec<String> {
    let r = if model.is_empty() { default } else { model };
    models.iter().find(|m| api::s(m, "ref") == r).map(|m| api::arr(m, "efforts").iter().filter_map(|e| e.as_str().map(String::from)).collect()).unwrap_or_default()
}

fn effort_options(efforts: &[String]) -> Vec<(String, String)> {
    let mut o = vec![(String::new(), tr("agent.effort.default"))];
    for e in efforts {
        o.push((e.clone(), tr(&format!("agent.effort.{e}"))));
    }
    o
}

thread_local! {
    static OPEN: Cell<bool> = const { Cell::new(false) };
}

/// 打开编辑器（`task` 为 None 时新建）；保存成功返回服务端的任务。已经开着一个时直接返回 None。
pub async fn run(parent: Option<&gtk::Window>, server: &str, ws: &str, task: Option<&Value>, admin: bool) -> Option<Value> {
    let _open = kit::open_once(&OPEN)?;
    // 可授权的连接与可用模型
    let choices = match api::get_q(server, "/me/mcp/choices", json!({"workspace": ws})).await {
        Ok(v) => api::arr(&v, "connections").to_vec(),
        Err(e) => {
            util::toast_error(&e.text());
            Vec::new()
        }
    };
    let (models, default_model) = match api::get(server, &format!("/workspaces/{}/ai/models", api::enc(ws))).await {
        Ok(v) => (api::arr(&v, "models").to_vec(), api::s(&v, "default").to_string()),
        Err(e) => {
            util::toast_error(&e.text());
            (Vec::new(), String::new())
        }
    };
    let empty = json!({});
    let tk = task.unwrap_or(&empty);
    let title = if task.is_some() { tr("linux.tasks.editTitle") } else { tr("tasks.new") };
    let d = Dialog::new(parent, &title, 660);

    let body = util::vbox(12);
    body.set_margin_end(12);
    let lsg = gtk::SizeGroup::new(gtk::SizeGroupMode::Horizontal);
    // 名称与提示词
    let name = util::entry(api::s(tk, "name"), &tr("tasks.namePh"));
    let nb = util::vbox(4);
    nb.append(&util::label_with_tip(&tr("tasks.name"), ""));
    nb.append(&name);
    body.append(&nb);
    let (psw, prompt) = util::text_area(api::s(tk, "prompt"), false, 6);
    let pb = util::vbox(4);
    pb.append(&util::label_with_tip(&tr("tasks.prompt"), &format!("{}\n\n{}", tr("tasks.promptHint"), tr("tasks.promptPh"))));
    pb.append(&psw);
    body.append(&pb);

    // 计划
    let spec = Rc::new(RefCell::new(if task.is_some() { schedule::from_task(tk.get("schedule").unwrap_or(&Value::Null)) } else { schedule::default_spec() }));
    body.append(&section(&tr("tasks.schedule"), ""));
    let kind_labels: Vec<(String, String)> = schedule::KINDS.iter().map(|k| (k.to_string(), tr(&format!("tasks.kind.{k}")))).collect();
    let kind_refs: Vec<(&str, &str)> = kind_labels.iter().map(|(a, b)| (a.as_str(), b.as_str())).collect();
    let cur_kind = api::s(&spec.borrow(), "kind").to_string();
    let kinds = util::Segmented::new(&kind_refs, &cur_kind);
    body.append(&kinds.widget);
    let sg = grid();
    let minute = gtk::SpinButton::with_range(0.0, 59.0, 1.0);
    minute.set_value(api::i(&spec.borrow(), "minute") as f64);
    minute.set_numeric(true);
    minute.set_halign(gtk::Align::Start);
    let day_opts: Vec<(String, String)> = (1..=31).map(|n| (n.to_string(), trf!("tasks.dayN", n = n))).collect();
    let day = util::dropdown(&day_opts, &api::i(&spec.borrow(), "day").to_string());
    day.set_halign(gtk::Align::Start);
    let days_box = util::hbox(4);
    days_box.add_css_class("linked");
    let mut day_buttons = Vec::new();
    let cur_days: Vec<i64> = api::arr(&spec.borrow(), "weekdays").iter().filter_map(Value::as_i64).collect();
    for n in [1i64, 2, 3, 4, 5, 6, 0] {
        let b = gtk::ToggleButton::with_label(&schedule::weekday(n));
        b.set_active(cur_days.contains(&n));
        days_box.append(&b);
        day_buttons.push((n, b));
    }
    let time_box = util::hbox(4);
    let (hh, mm) = {
        let t = api::s(&spec.borrow(), "time").to_string();
        let (h, m) = t.split_once(':').unwrap_or(("9", "0"));
        (h.trim().parse::<f64>().unwrap_or(9.0), m.trim().parse::<f64>().unwrap_or(0.0))
    };
    let hour = kit::two_digit_spin(0.0, 23.0, hh);
    let min = kit::two_digit_spin(0.0, 59.0, mm);
    time_box.append(&hour);
    time_box.append(&util::label(":"));
    time_box.append(&min);
    time_box.set_halign(gtk::Align::Start);
    let cron = util::entry(api::s(&spec.borrow(), "cron"), "0 9 * * 1-5");
    cron.add_css_class("lemi-mono");
    let mut tz_opts = vec![(String::new(), tr("tasks.serverTz"))];
    tz_opts.extend(schedule::timezones().into_iter().map(|z| (z.clone(), z)));
    let cur_tz = api::s(&spec.borrow(), "timezone").to_string();
    if !cur_tz.is_empty() && !tz_opts.iter().any(|(v, _)| *v == cur_tz) {
        tz_opts.push((cur_tz.clone(), cur_tz.clone()));
    }
    let tz = util::dropdown(&tz_opts, &cur_tz);
    tz.set_enable_search(true);
    tz.set_expression(Some(gtk::PropertyExpression::new(gtk::StringObject::static_type(), None::<gtk::Expression>, "string")));
    let r_minute = grid_row(&sg, &lsg, 0, &tr("tasks.minute"), "", &minute);
    let r_day = grid_row(&sg, &lsg, 1, &tr("tasks.day"), &tr("tasks.dayHint"), &day);
    let r_days = grid_row(&sg, &lsg, 2, &tr("tasks.weekdays"), "", &days_box);
    let r_time = grid_row(&sg, &lsg, 3, &tr("tasks.time"), "", &time_box);
    let r_cron = grid_row(&sg, &lsg, 4, &tr("tasks.cron"), &tr("tasks.cronHint"), &cron);
    cron.set_hexpand(true);
    let r_tz = grid_row(&sg, &lsg, 5, &tr("tasks.timezone"), "", &tz);
    tz.set_hexpand(true);
    body.append(&sg);
    let preview = util::label("");
    preview.add_css_class("lemi-hintbox");
    preview.set_halign(gtk::Align::Start);
    body.append(&preview);
    // 计划控件 → spec
    let sync_spec: Rc<dyn Fn()> = {
        let spec = spec.clone();
        let (minute, day, hour, min, cron, tz, preview) = (minute.clone(), day.clone(), hour.clone(), min.clone(), cron.clone(), tz.clone(), preview.clone());
        let day_buttons = day_buttons.clone();
        let tz_opts = tz_opts.clone();
        let day_opts = day_opts.clone();
        Rc::new(move || {
            {
                let mut s = spec.borrow_mut();
                s["minute"] = json!(minute.value_as_int());
                s["day"] = json!(util::dropdown_value(&day, &day_opts).parse::<i64>().unwrap_or(1));
                s["time"] = json!(format!("{:02}:{:02}", hour.value_as_int(), min.value_as_int()));
                s["cron"] = json!(cron.text().to_string());
                s["timezone"] = json!(util::dropdown_value(&tz, &tz_opts));
                let days: Vec<i64> = day_buttons.iter().filter(|(_, b)| b.is_active()).map(|(n, _)| *n).collect();
                s["weekdays"] = json!(days);
            }
            preview.set_text(&schedule::describe(&schedule::clean(&spec.borrow())));
        })
    };
    let show_rows: Rc<dyn Fn()> = {
        let spec = spec.clone();
        let rows = Rc::new([r_minute, r_day, r_days, r_time, r_cron, r_tz]);
        Rc::new(move || {
            let k = api::s(&spec.borrow(), "kind").to_string();
            rows[0].set_visible(k == "hourly");
            rows[1].set_visible(k == "monthly");
            rows[2].set_visible(k == "weekly");
            rows[3].set_visible(matches!(k.as_str(), "daily" | "weekly" | "monthly"));
            rows[4].set_visible(k == "cron");
            rows[5].set_visible(k != "manual");
        })
    };
    {
        let (spec, sync_spec, show_rows) = (spec.clone(), sync_spec.clone(), show_rows.clone());
        kinds.connect_changed(move |k| {
            spec.borrow_mut()["kind"] = json!(k);
            show_rows();
            sync_spec();
        });
    }
    for s in [&minute, &hour, &min] {
        let f = sync_spec.clone();
        s.connect_value_changed(move |_| f());
    }
    for dd in [&day, &tz] {
        let f = sync_spec.clone();
        dd.connect_selected_notify(move |_| f());
    }
    {
        let f = sync_spec.clone();
        cron.connect_changed(move |_| f());
    }
    for (_, b) in &day_buttons {
        let f = sync_spec.clone();
        b.connect_toggled(move |_| f());
    }
    show_rows();
    sync_spec();

    // 模型与思考档位
    body.append(&section(&tr("tasks.model"), ""));
    let mg = grid();
    let mut model_opts = vec![(String::new(), tr("tasks.wsDefault"))];
    for m in &models {
        let p = api::s(m, "provider_name");
        let label = if p.is_empty() { api::s(m, "name").to_string() } else { format!("{p} · {}", api::s(m, "name")) };
        model_opts.push((api::s(m, "ref").to_string(), label));
    }
    let cur_model = api::s(tk, "model").to_string();
    if !cur_model.is_empty() && !model_opts.iter().any(|(v, _)| *v == cur_model) {
        model_opts.push((cur_model.clone(), cur_model.clone()));
    }
    let model = Choice::new(model_opts, &cur_model);
    let cur_effort = api::s(tk, "effort").to_string();
    let effs = efforts_of(&models, &cur_model, &default_model);
    let effort = Choice::new(effort_options(&effs), if effs.contains(&cur_effort) { &cur_effort } else { "" });
    effort.dd.set_sensitive(!effs.is_empty());
    grid_row(&mg, &lsg, 0, &tr("agent.model"), "", &model.dd);
    grid_row(&mg, &lsg, 1, &tr("agent.effort.label"), "", &effort.dd);
    model.dd.set_hexpand(true);
    body.append(&mg);
    {
        let (model2, effort2, models2, def) = (model.clone(), effort.clone(), models.clone(), default_model.clone());
        model.dd.connect_selected_notify(move |_| {
            let effs = efforts_of(&models2, &model2.value(), &def);
            let cur = effort2.value();
            effort2.set_options(effort_options(&effs), if effs.contains(&cur) { &cur } else { "" });
            effort2.dd.set_sensitive(!effs.is_empty());
        });
    }

    // 连接与档位
    body.append(&section(&tr("tasks.connections"), &tr("tasks.connectionsHint")));
    let (cframe, clist) = kit::framed_list(false);
    let mut levels: Vec<(String, Rc<Choice>)> = Vec::new();
    for c in &choices {
        let id = api::s(c, "id").to_string();
        let max = api::s(c, "max_level");
        let cur = if task.is_some() {
            tk.get("connections").and_then(|m| m.get(&id)).and_then(Value::as_str).unwrap_or("hidden").to_string()
        } else if max == "hidden" {
            "hidden".to_string()
        } else {
            "read".to_string()
        };
        let row = util::hbox(8);
        let n = util::label(api::s(c, "name"));
        util::ellipsize(&n);
        n.set_hexpand(true);
        row.append(&n);
        if api::s(c, "env") == "prod" {
            row.append(&util::badge(&tr("agent.prodTag"), "danger"));
        }
        let ch = Choice::new(level_options(max), &cur);
        ch.dd.set_size_request(180, -1);
        row.append(&ch.dd);
        clist.append(&kit::list_row(&row));
        levels.push((id, ch));
    }
    if choices.is_empty() {
        let l = util::muted(&tr("agent.noVisibleConns"));
        l.set_margin_top(8);
        l.set_margin_bottom(8);
        l.set_margin_start(8);
        clist.append(&l);
    }
    body.append(&cframe);
    let need = util::muted_line(&tr("tasks.needConn"));
    need.remove_css_class("lemi-muted");
    need.add_css_class("lemi-warning");
    body.append(&need);

    // 通知
    body.append(&section(&tr("tasks.notify"), ""));
    let ng = grid();
    let notify_opts = vec![("always".to_string(), tr("tasks.notifyAlways")), ("failure".to_string(), tr("tasks.notifyFailure")), ("never".to_string(), tr("tasks.notifyNever"))];
    let notify_on = Choice::new(notify_opts, {
        let n = api::s(tk, "notify_on");
        if n.is_empty() {
            "always"
        } else {
            n
        }
    });
    let chosen: Vec<String> = api::arr(tk, "channels").iter().filter_map(|v| v.as_str().map(String::from)).collect();
    let picker = ChannelPicker::new(server, ws, &chosen, !admin);
    grid_row(&ng, &lsg, 0, &tr("tasks.notifyOn"), "", &notify_on.dd);
    grid_row(&ng, &lsg, 1, &tr("notify.channels"), "", &picker.root);
    notify_on.dd.set_hexpand(true);
    body.append(&ng);
    let (rb, ric, rl) = kit::result_line();
    body.append(&rb);

    let sw = gtk::ScrolledWindow::new();
    sw.set_hscrollbar_policy(gtk::PolicyType::Never);
    sw.set_propagate_natural_height(true);
    sw.set_min_content_height(420);
    sw.set_max_content_height(560);
    sw.set_child(Some(&body));
    sw.set_vexpand(true);
    d.content.append(&sw);

    // 底部：按计划运行、取消、保存
    let en = gtk::Switch::new();
    en.set_active(tk.get("enabled").and_then(Value::as_bool).unwrap_or(true));
    en.set_valign(gtk::Align::Center);
    d.footer_start.append(&en);
    d.footer_start.append(&util::label(&tr("tasks.enabled")));
    let save = if admin {
        d.add_button(&tr("common.cancel"), "cancel", "");
        let b = d.add_button(&if task.is_some() { tr("common.save") } else { tr("tasks.create") }, "save", "primary");
        d.set_default(&b);
        Some(b)
    } else {
        d.add_button(&tr("common.close"), "cancel", "");
        None
    };
    // 只读：控件一律不可改
    if !admin {
        for w in [name.upcast_ref::<gtk::Widget>(), prompt.upcast_ref(), kinds.widget.upcast_ref(), sg.upcast_ref(), mg.upcast_ref(), cframe.upcast_ref(), notify_on.dd.upcast_ref(), en.upcast_ref()] {
            w.set_sensitive(false);
        }
    }
    // 名称、提示词、至少一个连接：缺一不能保存
    let levels = Rc::new(levels);
    let validate: Rc<dyn Fn()> = {
        let (name, prompt, levels, need, save) = (name.clone(), prompt.clone(), levels.clone(), need.clone(), save.clone());
        Rc::new(move || {
            let granted = levels.iter().filter(|(_, c)| c.value() != "hidden").count();
            need.set_visible(granted == 0);
            if let Some(s) = &save {
                s.set_sensitive(!name.text().trim().is_empty() && !util::text_of(&prompt).trim().is_empty() && granted > 0);
            }
        })
    };
    {
        let f = validate.clone();
        name.connect_changed(move |_| f());
    }
    {
        let f = validate.clone();
        prompt.buffer().connect_changed(move |_| f());
    }
    for (_, c) in levels.iter() {
        let f = validate.clone();
        c.dd.connect_selected_notify(move |_| f());
    }
    validate();

    let mut out = None;
    loop {
        match d.run().await.as_deref() {
            Some("save") => {
                sync_spec();
                let mut conns = Map::new();
                for (id, c) in levels.iter() {
                    let l = c.value();
                    if l != "hidden" {
                        conns.insert(id.clone(), json!(l));
                    }
                }
                let body = json!({
                    "name": name.text().trim(),
                    "prompt": util::text_of(&prompt),
                    "schedule": schedule::clean(&spec.borrow()),
                    "model": model.value(),
                    "effort": effort.value(),
                    "connections": Value::Object(conns),
                    "channels": picker.selected(),
                    "notify_on": notify_on.value(),
                    "enabled": en.is_active(),
                });
                if let Some(s) = &save {
                    s.set_sensitive(false);
                }
                let r = match task {
                    Some(t) => api::put(server, &format!("/agent-tasks/{}", api::enc(api::s(t, "id"))), body).await,
                    None => api::post(server, &format!("/workspaces/{}/agent-tasks", api::enc(ws)), body).await,
                };
                validate();
                match r {
                    Ok(v) => {
                        util::toast_ok(&tr("common.saved"));
                        out = Some(v.get("task").cloned().unwrap_or(v));
                        break;
                    }
                    Err(e) => {
                        kit::show_result(&rb, &ric, &rl, false, &e.text());
                        // 错误提示在表单最下面：滚过去
                        let adj = sw.vadjustment();
                        adj.set_value(adj.upper());
                    }
                }
            }
            _ => break,
        }
    }
    d.close();
    out
}
