//! 值面板（spec §9.1）：查看与编辑单个单元格的完整值——文本、JSON（格式化与校验）、十六进制、图片预览、日期。
//! 扩展编码的显示与编辑文本经核心 `grid.cell_text`，保存时经 `grid.parse_value` 转回提交用的值。
//! 文档类结果（`open_ex` 的 doc_mode，同网页版 ValueEditor 的 docMode）：`$json` 按 JSON 编辑并以 `{"$json": 值}` 提交；
//! 特殊类型（`$ext`）只改文本、类型不变并按类型校验；可以勾选「没有这个字段」（提交 `{"$none": true}` 删掉字段），
//! 在没有的字段上输入即新增该字段。

use std::future::Future;
use std::pin::Pin;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gdk, glib};
use serde_json::{json, Value};

use crate::core::rpc::{call, RpcError};
use crate::core::tr;
use crate::widgets::dialogs::Dialog;
use crate::widgets::grid::cells;
use crate::widgets::grid::model::{is_default, Col};
use crate::widgets::util;

fn image_mime(bytes: &[u8]) -> bool {
    bytes.starts_with(&[0x89, 0x50, 0x4e, 0x47])
        || bytes.starts_with(&[0xff, 0xd8, 0xff])
        || bytes.starts_with(b"GIF8")
        || (bytes.len() > 12 && &bytes[0..4] == b"RIFF" && &bytes[8..12] == b"WEBP")
}

fn hex_of(bytes: &[u8]) -> String {
    let mut s = String::with_capacity(bytes.len() * 3);
    for (i, b) in bytes.iter().enumerate() {
        if i > 0 {
            s.push(if i % 16 == 0 { '\n' } else { ' ' });
        }
        s.push_str(&format!("{b:02X}"));
    }
    s
}

fn is_truncated(v: &Value) -> bool {
    if v.get("$trunc").is_some() {
        return true;
    }
    if let (Some(b), Some(len)) = (v.get("$bin").and_then(Value::as_str), v.get("len").and_then(Value::as_u64)) {
        return (glib::base64_decode(b).len() as u64) < len;
    }
    false
}

/// 编辑文本：普通值直接用，扩展编码问核心。
async fn edit_text(v: &Value, kind: &str) -> String {
    match v {
        Value::Null => String::new(),
        Value::String(s) => s.clone(),
        o if is_default(o) => String::new(),
        o => match call("grid.cell_text", json!({"value": o, "kind": kind})).await {
            Ok(r) => r.get("text").and_then(Value::as_str).unwrap_or("").to_string(),
            Err(_) => {
                if let Some(b) = o.get("$bin").and_then(Value::as_str) {
                    hex_of(&glib::base64_decode(b))
                } else if let Some(t) = o.get("$trunc").and_then(Value::as_str) {
                    t.to_string()
                } else if let Some(x) = o.get("v").and_then(Value::as_str) {
                    x.to_string()
                } else if let Some(j) = o.get("$json") {
                    serde_json::to_string_pretty(j).unwrap_or_default()
                } else {
                    o.to_string()
                }
            }
        },
    }
}

fn pretty_json(s: &str) -> Option<String> {
    serde_json::from_str::<Value>(s).ok().and_then(|v| serde_json::to_string_pretty(&v).ok())
}

/// 打开值面板；返回新值（None 表示取消或只读查看）。
#[allow(dead_code)] // 关系库的旧调用方与驱动页面用；表格用 open_ex
pub async fn open(parent: Option<&gtk::Window>, col: &Col, value: Value, editable: bool, loader: Option<Pin<Box<dyn Future<Output = Result<Value, RpcError>>>>>) -> Option<Value> {
    open_ex(parent, col, value, editable, loader, false).await
}

/// 打开值面板；`doc_mode` 为文档类结果（非关系库）。
pub async fn open_ex(parent: Option<&gtk::Window>, col: &Col, value: Value, editable: bool, loader: Option<Pin<Box<dyn Future<Output = Result<Value, RpcError>>>>>, doc_mode: bool) -> Option<Value> {
    let title = if col.type_name.is_empty() { col.name.clone() } else { format!("{} · {}", col.name, col.type_name.to_lowercase()) };
    // 特殊类型（ObjectId、Date…）：编辑时类型不变
    let ext_type = if doc_mode { cells::ext_of(&value).map(|(t, _)| t) } else { None };
    let d = Dialog::new(parent, &title, 680);
    // 特殊类型只改一行文本：对话框按内容高度
    if ext_type.is_none() {
        d.window.set_default_height(520);
    }
    let binary = value.get("$bin").is_some() || col.kind == "binary";
    let is_date = matches!(col.kind.as_str(), "date" | "datetime" | "timestamp");
    // 原始值交给 grid.parse_value 当 orig：扩展类型（ObjectId、Date…）按类型校验并包回原来的编码
    let orig = value.clone();

    let mut modes: Vec<(&str, String)> = Vec::new();
    if binary {
        modes.push(("hex", "HEX".into()));
    } else {
        modes.push(("text", tr("grid.text")));
        modes.push(("json", "JSON".into()));
        if is_date {
            modes.push(("date", tr("client.value.date")));
        }
    }
    let initial_mode = if binary {
        "hex"
    } else if col.kind == "json" || value.get("$json").is_some() {
        "json"
    } else {
        "text"
    };
    let opts: Vec<(&str, &str)> = modes.iter().map(|(v, l)| (*v, l.as_str())).collect();
    let seg = util::Segmented::new(&opts, initial_mode);

    let bar = util::hbox(10);
    match &ext_type {
        Some(t) => bar.append(&util::badge(t, "accent")),
        None => bar.append(&seg.widget),
    }
    bar.append(&util::spacer());
    let trunc_badge = util::badge(&tr("grid.truncated"), "warning");
    trunc_badge.set_visible(false);
    bar.append(&trunc_badge);
    let loading = util::spinner();
    loading.set_visible(false);
    bar.append(&loading);
    // 文档没有这个字段（提交为 {"$none": true}）
    let absent = gtk::CheckButton::with_label(&tr("grid.noField"));
    absent.set_active(cells::is_none_cell(&value));
    absent.set_visible(doc_mode && editable);
    bar.append(&absent);
    let null_check = gtk::CheckButton::with_label("NULL");
    null_check.add_css_class("lemi-mono");
    null_check.set_active(value.is_null());
    null_check.set_visible(editable && col.nullable != Some(false));
    bar.append(&null_check);
    d.content.append(&bar);
    if doc_mode && !editable && cells::is_none_cell(&value) {
        d.content.append(&util::muted_line(&tr("grid.noFieldHint")));
    }

    let stack = gtk::Stack::new();
    stack.set_vexpand(ext_type.is_none());
    // 日期页（日历）不撑高文本页
    stack.set_vhomogeneous(false);
    // 文本 / JSON / 十六进制共用一个文本框
    let (sw, tv) = util::text_area("", true, if ext_type.is_some() { 3 } else { 14 });
    sw.set_vexpand(ext_type.is_none());
    tv.set_editable(editable);
    stack.add_named(&sw, Some("text"));
    {
        // 在没有的字段上输入即新增该字段
        let absent = absent.clone();
        tv.buffer().connect_changed(move |b| {
            if absent.is_active() && b.char_count() > 0 && absent.is_visible() {
                absent.set_active(false);
            }
        });
    }
    // 日期
    let date_box = util::vbox(8);
    let cal = gtk::Calendar::new();
    date_box.append(&cal);
    let time_entry = util::entry("", "HH:MM:SS");
    time_entry.set_max_width_chars(12);
    time_entry.set_halign(gtk::Align::Start);
    if col.kind != "date" {
        date_box.append(&time_entry);
    }
    stack.add_named(&date_box, Some("date"));
    let image = gtk::Picture::new();
    image.set_can_shrink(true);
    image.set_size_request(-1, 200);
    image.set_visible(false);
    d.content.append(&image);
    d.content.append(&stack);
    let err = gtk::Label::new(None);
    err.add_css_class("lemi-error");
    err.set_xalign(0.0);
    err.set_wrap(true);
    err.set_visible(false);
    d.content.append(&err);

    let copy_btn = util::button(Some("copy"), &tr("common.copy"));
    copy_btn.add_css_class("flat");
    d.footer_start.append(&copy_btn);
    {
        let tv = tv.clone();
        copy_btn.connect_clicked(move |_| {
            util::copy_text(&util::text_of(&tv));
            util::toast_info(&tr("common.copied"));
        });
    }
    d.add_button(&if editable { tr("common.cancel") } else { tr("common.close") }, "cancel", "");
    let apply = if editable { Some(d.add_button(&tr("common.apply"), "apply", "primary")) } else { None };

    // 装入值
    let cur = Rc::new(std::cell::RefCell::new(value.clone()));
    let fill = {
        let tv = tv.clone();
        let image = image.clone();
        let trunc_badge = trunc_badge.clone();
        let kind = col.kind.clone();
        move |v: Value, mode: String| {
            let tv = tv.clone();
            let image = image.clone();
            let trunc_badge = trunc_badge.clone();
            let kind = kind.clone();
            glib::spawn_future_local(async move {
                trunc_badge.set_visible(is_truncated(&v));
                if let Some(b) = v.get("$bin").and_then(Value::as_str) {
                    let bytes = glib::base64_decode(b);
                    if image_mime(&bytes) {
                        if let Ok(tex) = gdk::Texture::from_bytes(&glib::Bytes::from(&bytes[..])) {
                            image.set_paintable(Some(&tex));
                            image.set_visible(true);
                        }
                    }
                }
                let mut text = edit_text(&v, &kind).await;
                if mode == "json" {
                    if let Some(p) = pretty_json(&text) {
                        text = p;
                    }
                }
                tv.buffer().set_text(&text);
            });
        }
    };
    fill(value.clone(), initial_mode.to_string());
    if is_date {
        if let Value::String(s) = &value {
            set_date(&cal, &time_entry, s);
        }
    }
    {
        let tv = tv.clone();
        let stack = stack.clone();
        let cal = cal.clone();
        let time_entry = time_entry.clone();
        let kind = col.kind.clone();
        seg.connect_changed(move |m| {
            if m == "date" {
                set_date(&cal, &time_entry, &util::text_of(&tv));
                stack.set_visible_child_name("date");
            } else {
                if stack.visible_child_name().as_deref() == Some("date") {
                    tv.buffer().set_text(&date_text(&cal, &time_entry, &kind));
                }
                stack.set_visible_child_name("text");
                if m == "json" {
                    if let Some(p) = pretty_json(&util::text_of(&tv)) {
                        tv.buffer().set_text(&p);
                    }
                }
            }
        });
    }
    {
        let sw2 = sw.clone();
        null_check.connect_toggled(move |c| sw2.set_sensitive(!c.is_active()));
        sw.set_sensitive(!value.is_null());
    }

    // 截断的值自动加载完整内容
    if is_truncated(&value) {
        if let Some(fut) = loader {
            loading.set_visible(true);
            loading.start();
            if let Some(a) = &apply {
                a.set_sensitive(false);
            }
            let fill = fill.clone();
            let cur = cur.clone();
            let loading = loading.clone();
            let apply = apply.clone();
            let mode = seg.value();
            glib::spawn_future_local(async move {
                match fut.await {
                    Ok(v) => {
                        *cur.borrow_mut() = v.clone();
                        fill(v, mode);
                        if let Some(a) = &apply {
                            a.set_sensitive(true);
                        }
                    }
                    Err(e) => util::toast_error(&e.text()),
                }
                loading.set_visible(false);
            });
        }
    }

    loop {
        let r = d.run().await;
        if r.as_deref() != Some("apply") {
            d.close();
            return None;
        }
        if doc_mode && absent.is_active() {
            d.close();
            return Some(json!({"$none": true}));
        }
        if null_check.is_active() {
            d.close();
            return Some(Value::Null);
        }
        let mode = seg.value();
        if let Some(t) = &ext_type {
            let text = util::text_of(&tv);
            let bad = cells::validate_ext(t, &text);
            if !bad.is_empty() {
                err.set_text(&tr(&format!("grid.extErr.{bad}")).replace("{type}", t));
                err.set_visible(true);
                continue;
            }
        }
        let text = if mode == "date" { date_text(&cal, &time_entry, &col.kind) } else { util::text_of(&tv) };
        let kind = if mode == "hex" {
            "binary".to_string()
        } else if mode == "json" && doc_mode && ext_type.is_none() {
            // 文档的 JSON 值以 {"$json": 值} 提交
            "document".to_string()
        } else if mode == "json" && ext_type.is_none() {
            "json".to_string()
        } else {
            col.kind.clone()
        };
        let nullable = col.nullable != Some(false);
        let text_for = if mode == "hex" { text.split_whitespace().collect::<String>() } else { text };
        match call("grid.parse_value", json!({"text": text_for, "kind": kind, "nullable": nullable, "orig": orig})).await {
            Ok(r) => {
                d.close();
                return Some(r.get("value").cloned().unwrap_or(Value::Null));
            }
            Err(e) => {
                err.set_text(&e.text());
                err.set_visible(true);
            }
        }
    }
}

fn set_date(cal: &gtk::Calendar, time: &gtk::Entry, s: &str) {
    let s = s.trim();
    let (date, t) = s.split_once([' ', 'T']).unwrap_or((s, ""));
    let parts: Vec<i32> = date.split('-').filter_map(|x| x.parse().ok()).collect();
    if parts.len() == 3 {
        if let Ok(dt) = glib::DateTime::from_local(parts[0], parts[1], parts[2], 0, 0, 0.0) {
            cal.select_day(&dt);
        }
    }
    time.set_text(if t.is_empty() { "00:00:00" } else { t });
}

fn date_text(cal: &gtk::Calendar, time: &gtk::Entry, kind: &str) -> String {
    let d = cal.date();
    let date = format!("{:04}-{:02}-{:02}", d.year(), d.month(), d.day_of_month());
    if kind == "date" {
        date
    } else {
        let t = time.text().to_string();
        format!("{date} {}", if t.trim().is_empty() { "00:00:00".to_string() } else { t.trim().to_string() })
    }
}
