//! 通用表单渲染器：驱动 `Info.form`、存储目标与通知渠道的 kinds 都按字段描述渲染（与网页版 FieldsForm 一致）。
//! 字段类型：text / password / number / select / bool / textarea / list / file（选本机文件读入文本，例如证书）；
//! `show_if` 按其他字段的当前值决定是否显示；`group` 分组；`help` 放进「i」说明气泡；密钥字段只写不读
//! （已设置时占位提示「留空则保持不变」，可选密钥可以清除）。不认识的类型交给调用方的自定义构造。

use std::cell::RefCell;
use std::collections::HashMap;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use crate::core::model::{value_text, FormField};
use crate::core::rpc::call;
use crate::core::tr;
use crate::widgets::{dialogs, util};

/// 自定义字段：控件 + 取值函数。
pub struct Custom {
    pub widget: gtk::Widget,
    pub get: Box<dyn Fn() -> Value>,
}

pub type CustomFactory = Rc<dyn Fn(&FormField, &Value) -> Option<Custom>>;

enum Field {
    Entry(gtk::Entry),
    Password(gtk::PasswordEntry),
    Number(gtk::Entry),
    Select(gtk::DropDown, Vec<(String, String)>),
    Bool(gtk::Switch),
    Text(gtk::TextView),
    List(gtk::TextView),
    Custom(Custom),
}

pub struct FormRenderer {
    pub root: gtk::Grid,
    fields: Vec<FormField>,
    widgets: RefCell<HashMap<String, Field>>,
    rows: RefCell<HashMap<String, Vec<gtk::Widget>>>,
    secrets_set: Vec<String>,
    /// 用户点了「清除」的已设置密钥（保存时作为 `clear` 列表发给服务端）
    cleared: RefCell<Vec<String>>,
}

fn full_width(f: &FormField) -> bool {
    matches!(f.kind.as_str(), "textarea" | "list" | "bool" | "file") || matches!(f.key.as_str(), "url" | "host" | "endpoint" | "path" | "private_key")
}

impl FormRenderer {
    /// `group`：只渲染该分组的字段（None 为全部；空分组视为 basic）。
    pub fn new(fields: &[FormField], values: &Value, secrets_set: &[String], group: Option<&str>, custom: Option<CustomFactory>) -> Rc<Self> {
        let grid = gtk::Grid::new();
        grid.set_row_spacing(10);
        grid.set_column_spacing(12);
        let list: Vec<FormField> = fields
            .iter()
            .filter(|f| match group {
                None => true,
                Some(g) => {
                    let fg = if f.group.is_empty() { "basic" } else { f.group.as_str() };
                    fg == g
                }
            })
            .cloned()
            .collect();
        let me = Rc::new(FormRenderer {
            root: grid,
            fields: list.clone(),
            widgets: RefCell::new(HashMap::new()),
            rows: RefCell::new(HashMap::new()),
            secrets_set: secrets_set.to_vec(),
            cleared: RefCell::new(Vec::new()),
        });
        for (row, f) in list.iter().enumerate() {
            let row = row as i32;
            let value = values.get(&f.key).cloned().unwrap_or_else(|| f.default.clone());
            let kept = f.secret && me.secrets_set.contains(&f.key);
            let placeholder = if kept { tr("conn.secretKept") } else if !f.placeholder.is_empty() { f.placeholder.clone() } else { String::new() };
            let mut label_text = f.label();
            if f.required {
                label_text.push_str(" *");
            }
            let (field, widget): (Field, gtk::Widget) = match f.kind.as_str() {
                "password" => {
                    let e = util::password_entry(&placeholder);
                    if !kept {
                        e.set_text(&value_text(&value));
                    }
                    (Field::Password(e.clone()), e.upcast())
                }
                "number" => {
                    let e = util::entry(&value_text(&value), &placeholder);
                    e.set_input_purpose(gtk::InputPurpose::Number);
                    e.set_max_width_chars(12);
                    (Field::Number(e.clone()), e.upcast())
                }
                "select" => {
                    let opts = f.options();
                    let dd = util::dropdown(&opts, &value_text(&value));
                    (Field::Select(dd.clone(), opts), dd.upcast())
                }
                "bool" => {
                    let s = gtk::Switch::new();
                    s.set_active(value.as_bool().unwrap_or_else(|| value.as_str() == Some("true")));
                    s.set_valign(gtk::Align::Center);
                    (Field::Bool(s.clone()), s.upcast())
                }
                "textarea" | "file" => {
                    let initial = if kept { String::new() } else { value_text(&value) };
                    let (sw, tv) = util::text_area(&initial, f.secret || f.key.contains("key") || f.key.contains("cert") || f.kind == "file", 4);
                    if f.kind == "file" {
                        let bx = util::vbox(4);
                        let pick = util::button(Some("upload"), &tr("linux.form.chooseFile"));
                        pick.set_halign(gtk::Align::Start);
                        let tv2 = tv.clone();
                        pick.connect_clicked(move |b| {
                            let tv = tv2.clone();
                            let parent = util::root_window(b);
                            glib::spawn_future_local(async move {
                                if let Some(p) = dialogs::open_file(parent.as_ref(), &tr("linux.form.chooseFile"), &[]).await {
                                    match call("file.read_text", json!({"path": p.to_string_lossy()})).await {
                                        Ok(r) => tv.buffer().set_text(r.get("text").and_then(Value::as_str).unwrap_or("")),
                                        Err(e) => util::toast_error(&e.text()),
                                    }
                                }
                            });
                        });
                        bx.append(&sw);
                        bx.append(&pick);
                        (Field::Text(tv), bx.upcast())
                    } else {
                        (Field::Text(tv), sw.upcast())
                    }
                }
                "list" => {
                    let text = match &value {
                        Value::Array(a) => a.iter().map(value_text).collect::<Vec<_>>().join("\n"),
                        v => value_text(v),
                    };
                    let (sw, tv) = util::text_area(&text, false, 3);
                    (Field::List(tv), sw.upcast())
                }
                "text" | "" | "string" | "host" | "url" => {
                    let e = util::entry(&value_text(&value), &placeholder);
                    (Field::Entry(e.clone()), e.upcast())
                }
                _ => match custom.as_ref().and_then(|c| c(f, &value)) {
                    Some(c) => {
                        let w = c.widget.clone();
                        (Field::Custom(c), w)
                    }
                    None => {
                        let e = util::entry(&value_text(&value), &placeholder);
                        (Field::Entry(e.clone()), e.upcast())
                    }
                },
            };
            let widget: gtk::Widget = if kept && !f.required && matches!(field, Field::Password(_) | Field::Entry(_) | Field::Text(_)) {
                let bx = util::hbox(6);
                widget.set_hexpand(true);
                bx.append(&widget);
                let clear = gtk::Button::with_label(&tr("notify.clearSecret"));
                clear.add_css_class("flat");
                clear.set_valign(gtk::Align::Start);
                let (w, key, target) = (Rc::downgrade(&me), f.key.clone(), widget.clone());
                clear.connect_clicked(move |b| {
                    let Some(me) = w.upgrade() else { return };
                    if !me.cleared.borrow().contains(&key) {
                        me.cleared.borrow_mut().push(key.clone());
                    }
                    if let Some(e) = target.downcast_ref::<gtk::PasswordEntry>() {
                        e.set_placeholder_text(None);
                    } else if let Some(e) = target.downcast_ref::<gtk::Entry>() {
                        e.set_placeholder_text(None);
                    }
                    b.set_visible(false);
                });
                bx.append(&clear);
                bx.upcast()
            } else {
                widget
            };
            let mut row_widgets: Vec<gtk::Widget> = Vec::new();
            if f.kind == "bool" {
                let bx = util::hbox(8);
                bx.append(&widget);
                bx.append(&util::label(&label_text));
                if !f.help().is_empty() {
                    bx.append(&util::info_tip(&f.help()));
                }
                me.root.attach(&bx, 0, row, 2, 1);
                row_widgets.push(bx.upcast());
            } else {
                let lb = util::label_with_tip(&label_text, &f.help());
                if full_width(f) {
                    let bx = util::vbox(4);
                    bx.append(&lb);
                    widget.set_hexpand(true);
                    bx.append(&widget);
                    me.root.attach(&bx, 0, row, 2, 1);
                    row_widgets.push(bx.upcast());
                } else {
                    lb.set_halign(gtk::Align::End);
                    lb.set_valign(gtk::Align::Center);
                    widget.set_hexpand(true);
                    me.root.attach(&lb, 0, row, 1, 1);
                    me.root.attach(&widget, 1, row, 1, 1);
                    row_widgets.push(lb.upcast());
                    row_widgets.push(widget.clone());
                }
            }
            me.connect_field_changed(&field);
            me.widgets.borrow_mut().insert(f.key.clone(), field);
            me.rows.borrow_mut().insert(f.key.clone(), row_widgets);
        }
        me.update_visibility();
        me
    }

    fn connect_field_changed(self: &Rc<Self>, field: &Field) {
        let w = Rc::downgrade(self);
        let notify = move || {
            if let Some(me) = w.upgrade() {
                me.update_visibility();
            }
        };
        match field {
            Field::Entry(e) | Field::Number(e) => {
                e.connect_changed(move |_| notify());
            }
            Field::Password(e) => {
                e.connect_changed(move |_| notify());
            }
            Field::Select(dd, _) => {
                dd.connect_selected_notify(move |_| notify());
            }
            Field::Bool(s) => {
                s.connect_active_notify(move |_| notify());
            }
            Field::Text(tv) | Field::List(tv) => {
                tv.buffer().connect_changed(move |_| notify());
            }
            Field::Custom(_) => {}
        }
    }

    fn current_text(&self, key: &str) -> Option<String> {
        let ws = self.widgets.borrow();
        let f = ws.get(key)?;
        Some(match f {
            Field::Entry(e) | Field::Number(e) => e.text().to_string(),
            Field::Password(e) => e.text().to_string(),
            Field::Select(dd, opts) => util::dropdown_value(dd, opts),
            Field::Bool(s) => s.is_active().to_string(),
            Field::Text(tv) | Field::List(tv) => util::text_of(tv),
            Field::Custom(c) => value_text(&(c.get)()),
        })
    }

    /// 按 show_if 显示 / 隐藏字段。
    pub fn update_visibility(&self) {
        for f in &self.fields {
            let visible = match &f.show_if {
                None => true,
                Some(cond) => cond.iter().all(|(k, vals)| {
                    let cur = self.current_text(k).unwrap_or_else(|| self.fields.iter().find(|x| x.key == *k).map(|x| value_text(&x.default)).unwrap_or_default());
                    vals.as_array().map(|a| a.iter().any(|v| value_text(v) == cur)).unwrap_or(true)
                }),
            };
            if let Some(ws) = self.rows.borrow().get(&f.key) {
                for w in ws {
                    w.set_visible(visible);
                }
            }
        }
    }

    pub fn is_visible(&self, key: &str) -> bool {
        self.rows.borrow().get(key).and_then(|ws| ws.first().map(|w| w.is_visible())).unwrap_or(false)
    }

    /// 点了「清除」的已设置密钥（之后又填了新值的不算）。
    pub fn cleared(&self) -> Vec<String> {
        let vals = self.values();
        self.cleared.borrow().iter().filter(|k| vals.get(k.as_str()).and_then(Value::as_str).map(str::is_empty).unwrap_or(true)).cloned().collect()
    }

    /// 当前值：数字转成数，列表拆成数组；空着的已设置密钥不传（保持原值）。
    pub fn values(&self) -> Value {
        let mut out = Map::new();
        let ws = self.widgets.borrow();
        for f in &self.fields {
            let Some(w) = ws.get(&f.key) else { continue };
            let kept = f.secret && self.secrets_set.contains(&f.key);
            let v = match w {
                Field::Entry(e) => json!(e.text().to_string()),
                Field::Password(e) => json!(e.text().to_string()),
                Field::Number(e) => {
                    let t = e.text().trim().to_string();
                    if t.is_empty() {
                        continue;
                    }
                    t.parse::<i64>().map(Value::from).or_else(|_| t.parse::<f64>().map(Value::from)).unwrap_or(Value::String(t))
                }
                Field::Select(dd, opts) => json!(util::dropdown_value(dd, opts)),
                Field::Bool(s) => json!(s.is_active()),
                Field::Text(tv) => json!(util::text_of(tv)),
                Field::List(tv) => {
                    let t = util::text_of(tv);
                    Value::Array(t.split(['\n', ',', '，', ';', '；']).map(str::trim).filter(|s| !s.is_empty()).map(|s| json!(s)).collect())
                }
                Field::Custom(c) => (c.get)(),
            };
            if kept && v.as_str().map(str::is_empty).unwrap_or(false) {
                continue;
            }
            out.insert(f.key.clone(), v);
        }
        Value::Object(out)
    }

    /// 必填字段是否都填了（可见的才算）。
    pub fn missing_required(&self) -> Option<String> {
        let vals = self.values();
        for f in &self.fields {
            if !f.required || !self.is_visible(&f.key) {
                continue;
            }
            let kept = f.secret && self.secrets_set.contains(&f.key);
            let empty = match vals.get(&f.key) {
                None => !kept,
                Some(Value::String(s)) => s.trim().is_empty() && !kept,
                Some(Value::Array(a)) => a.is_empty(),
                _ => false,
            };
            if empty {
                return Some(f.label());
            }
        }
        None
    }
}
