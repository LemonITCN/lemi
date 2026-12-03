//! 插入引用块：从本空间的图表 / 查询结果 / 图里选一个（来自我在这个空间里的智能体对话与定时任务的工具结果，
//! 以及这份报告已经引用的），右侧预览，可填说明；也可以直接按 ID 引用。查询结果只能引用自己的（保留 7 天）。

use std::cell::RefCell;
use std::collections::HashSet;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::core::api;
use crate::core::{icons, tr};
use crate::widgets::dialogs::Dialog;
use crate::widgets::{lemi_block, util};

/// 选中的引用块。`data` 是现取的内容（放进编辑预览的快照，保存前也能看到）。
pub struct Pick {
    pub kind: String,
    pub id: String,
    pub caption: String,
    pub data: Option<Value>,
}

#[derive(Clone)]
struct Cand {
    kind: String,
    id: String,
    title: String,
    origin: String,
    at: i64,
}

fn kind_icon(kind: &str) -> &'static str {
    match kind {
        "table" => "table",
        "chart" => "chart",
        _ => "flowchart",
    }
}

/// 从智能体对话的工具结果里找图表、查询结果与图（新的在前）。
async fn collect(server: &str, ws: &str, snapshot: &Value) -> Vec<Cand> {
    let mut convs: Vec<Value> = Vec::new();
    for (kind, limit) in [("chat", 30), ("task", 20)] {
        if let Ok(v) = api::get_q(server, &format!("/workspaces/{}/agent/conversations", api::enc(ws)), json!({"kind": kind, "limit": limit})).await {
            convs.extend(api::arr(&v, "conversations").iter().cloned());
        }
    }
    convs.sort_by_key(|c| -api::i(c, "updated_at"));
    convs.truncate(40);
    // 并发取每段对话
    let (tx, rx) = async_channel::unbounded::<(usize, Option<Value>)>();
    for (i, c) in convs.iter().enumerate() {
        let tx = tx.clone();
        let server = server.to_string();
        let id = api::s(c, "id").to_string();
        glib::spawn_future_local(async move {
            let r = api::get(&server, &format!("/agent/conversations/{}", api::enc(&id))).await.ok();
            let _ = tx.send((i, r)).await;
        });
    }
    drop(tx);
    let mut details: Vec<Option<Value>> = vec![None; convs.len()];
    while let Ok((i, r)) = rx.recv().await {
        details[i] = r;
    }
    let mut out = Vec::new();
    let mut seen = HashSet::new();
    for (c, d) in convs.iter().zip(details) {
        let Some(d) = d else { continue };
        let origin = {
            let t = api::s(c, "title");
            if t.is_empty() {
                tr("agent.title")
            } else {
                t.to_string()
            }
        };
        let mut found = Vec::new();
        for m in api::arr(&d, "messages") {
            let at = api::i(m, "created_at");
            for p in api::arr(m, "parts") {
                if api::s(p, "type") != "tool_result" {
                    continue;
                }
                let Some(data) = p.get("data").filter(|x| x.is_object()) else { continue };
                let title = api::s(data, "title").to_string();
                let (kind, id) = if !api::s(data, "chart_id").is_empty() {
                    ("chart", api::s(data, "chart_id"))
                } else if !api::s(data, "diagram_id").is_empty() {
                    ("diagram", api::s(data, "diagram_id"))
                } else if !api::s(data, "result_id").is_empty() && data.get("columns").is_some() {
                    ("table", api::s(data, "result_id"))
                } else {
                    continue;
                };
                let title = if title.is_empty() && kind == "table" { api::s(data, "sql").chars().take(80).collect() } else { title };
                found.push(Cand { kind: kind.into(), id: id.to_string(), title, origin: origin.clone(), at: if at > 0 { at } else { api::i(c, "updated_at") } });
            }
        }
        for f in found.into_iter().rev() {
            if seen.insert((f.kind.clone(), f.id.clone())) {
                out.push(f);
            }
        }
    }
    // 这份报告已经引用的
    for (key, kind) in [("charts", "chart"), ("tables", "table"), ("diagrams", "diagram")] {
        if let Some(m) = snapshot.get(key).and_then(Value::as_object) {
            for (id, v) in m {
                if seen.insert((kind.to_string(), id.clone())) {
                    out.push(Cand { kind: kind.into(), id: id.clone(), title: api::s(v, "title").to_string(), origin: tr("linux.reports.inThisReport"), at: 0 });
                }
            }
        }
    }
    out
}

/// 现取引用的内容（与快照同样的结构）。
async fn fetch(server: &str, kind: &str, id: &str) -> Option<Value> {
    if kind == "table" {
        let r = api::get_q(server, &format!("/agent/results/{}", api::enc(id)), json!({"limit": "500"})).await.ok()?;
        let res = r.get("result").cloned().unwrap_or(Value::Null);
        Some(json!({"title": res.get("title"), "sql": res.get("sql"), "columns": r.get("columns"), "rows": r.get("rows"), "total": r.get("total"), "truncated": res.get("truncated")}))
    } else {
        let r = api::get(server, &format!("/charts/{}", api::enc(id))).await.ok()?;
        Some(r.get("chart").cloned().unwrap_or(r))
    }
}

/// 打开选择对话框；`kind` 为一开始显示的种类（chart / table / diagram）。
pub async fn run(parent: Option<&gtk::Window>, server: &str, ws: &str, kind: &str, snapshot: &Value) -> Option<Pick> {
    let d = Dialog::new(parent, &tr("linux.reports.insertTitle"), 820);
    d.window.set_default_height(640);
    let kinds = util::Segmented::new(&[("chart", &tr("agent.block.chart")), ("table", &tr("agent.block.table")), ("diagram", &tr("agent.block.diagram"))], kind);
    let top = util::hbox(8);
    top.append(&kinds.widget);
    top.append(&util::spacer());
    top.append(&util::info_tip(&tr("linux.reports.insertHint")));
    d.content.append(&top);

    let list = gtk::ListBox::new();
    list.add_css_class("navigation-sidebar");
    list.set_selection_mode(gtk::SelectionMode::Single);
    let lsw = gtk::ScrolledWindow::new();
    lsw.set_hscrollbar_policy(gtk::PolicyType::Never);
    lsw.set_child(Some(&list));
    lsw.set_has_frame(true);
    lsw.set_size_request(300, -1);
    let left = gtk::Stack::new();
    left.add_named(&lsw, Some("list"));
    let loading = util::vbox(8);
    loading.set_valign(gtk::Align::Center);
    let sp = util::spinner();
    loading.append(&sp);
    left.add_named(&loading, Some("loading"));
    let empty = util::vbox(0);
    left.add_named(&empty, Some("empty"));
    left.set_visible_child_name("loading");
    let preview = util::vbox(0);
    let psw = gtk::ScrolledWindow::new();
    psw.set_hscrollbar_policy(gtk::PolicyType::Never);
    psw.set_child(Some(&preview));
    psw.set_hexpand(true);
    psw.set_vexpand(true);
    let body = util::hbox(12);
    body.append(&left);
    body.append(&psw);
    body.set_vexpand(true);
    d.content.append(&body);

    let g = util::FormGrid::new();
    let caption = util::entry("", &tr("common.optional"));
    g.add(&tr("linux.reports.caption"), &tr("linux.reports.captionTip"), &caption);
    let manual = util::entry("", &tr("common.optional"));
    manual.add_css_class("lemi-mono");
    g.add(&tr("linux.reports.byId"), &tr("linux.reports.byIdPh"), &manual);
    d.content.append(&g.grid);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok = d.add_button(&tr("linux.reports.insertDo"), "ok", "primary");
    d.set_default(&ok);
    ok.set_sensitive(false);

    let cands: Rc<RefCell<Vec<Cand>>> = Rc::new(RefCell::new(Vec::new()));
    let shown: Rc<RefCell<Vec<Cand>>> = Rc::new(RefCell::new(Vec::new()));
    let server_s = server.to_string();
    let render: Rc<dyn Fn()> = {
        let (list, left, empty, cands, shown, kinds) = (list.clone(), left.clone(), empty.clone(), cands.clone(), shown.clone(), kinds.clone());
        Rc::new(move || {
            util::clear_box_list(&list);
            let k = kinds.value();
            let items: Vec<Cand> = cands.borrow().iter().filter(|c| c.kind == k).cloned().collect();
            for c in &items {
                let row = gtk::ListBoxRow::new();
                let bx = util::hbox(8);
                bx.set_margin_top(4);
                bx.set_margin_bottom(4);
                let ic = icons::image(kind_icon(&c.kind), 16);
                ic.set_valign(gtk::Align::Start);
                bx.append(&ic);
                let col = util::vbox(2);
                col.set_hexpand(true);
                let t = util::label(if c.title.is_empty() { &c.id } else { &c.title });
                util::ellipsize(&t);
                col.append(&t);
                let when = if c.at > 0 { super::format_relative(c.at) } else { String::new() };
                let meta = [c.origin.clone(), when].into_iter().filter(|s| !s.is_empty()).collect::<Vec<_>>().join(" · ");
                let m = util::muted_line(&meta);
                m.add_css_class("lemi-small");
                col.append(&m);
                bx.append(&col);
                row.set_child(Some(&bx));
                row.set_tooltip_text(Some(&c.id));
                list.append(&row);
            }
            if items.is_empty() {
                util::clear_box(&empty);
                let e = util::empty_state(kind_icon(&k), &tr("linux.reports.noRefs"), &tr("linux.reports.noRefsHint"));
                empty.append(&e);
                left.set_visible_child_name("empty");
            } else {
                left.set_visible_child_name("list");
            }
            shown.replace(items);
        })
    };
    let update_ok: Rc<dyn Fn()> = {
        let (ok, list, manual) = (ok.clone(), list.clone(), manual.clone());
        Rc::new(move || ok.set_sensitive(!manual.text().trim().is_empty() || list.selected_row().is_some()))
    };
    {
        let (render, preview, update_ok) = (render.clone(), preview.clone(), update_ok.clone());
        kinds.connect_changed(move |_| {
            render();
            util::clear_box(&preview);
            update_ok();
        });
    }
    {
        let (shown, preview, update_ok, server, caption) = (shown.clone(), preview.clone(), update_ok.clone(), server_s.clone(), caption.clone());
        list.connect_row_selected(move |_, row| {
            update_ok();
            util::clear_box(&preview);
            let Some(row) = row else { return };
            let Some(c) = shown.borrow().get(row.index().max(0) as usize).cloned() else { return };
            preview.append(&lemi_block::block(&server, &c.kind, &c.id, caption.text().trim(), None));
        });
    }
    {
        let update_ok = update_ok.clone();
        manual.connect_changed(move |_| update_ok());
    }
    {
        let d2 = Rc::downgrade(&d);
        list.connect_row_activated(move |_, _| {
            if let Some(d) = d2.upgrade() {
                d.respond("ok");
            }
        });
    }
    // 后台收集候选
    {
        let (cands, render, server, ws, snapshot) = (cands.clone(), render.clone(), server_s.clone(), ws.to_string(), snapshot.clone());
        glib::spawn_future_local(async move {
            let found = collect(&server, &ws, &snapshot).await;
            cands.replace(found);
            render();
        });
    }
    loop {
        let r = d.run().await;
        if r.as_deref() != Some("ok") {
            d.close();
            return None;
        }
        let k = kinds.value();
        let manual_id = manual.text().trim().to_lowercase();
        let picked = if !manual_id.is_empty() {
            Some((k.clone(), manual_id))
        } else {
            list.selected_row().and_then(|row| shown.borrow().get(row.index().max(0) as usize).map(|c| (c.kind.clone(), c.id.clone())))
        };
        let Some((kind, id)) = picked else { continue };
        ok.set_sensitive(false);
        let data = fetch(server, &kind, &id).await;
        let cap = caption.text().trim().to_string();
        d.close();
        return Some(Pick { kind, id, caption: cap, data });
    }
}
