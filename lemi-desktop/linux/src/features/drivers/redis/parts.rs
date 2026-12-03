//! 键视图、对话框与监控面板共用的小部件与接口调用：分段切换、键信息项、命令预览、字段 / 值成对的编辑行、
//! 带占位文字的多行输入、提示行、生产库确认，以及 /data/*、/actions 的请求。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::prelude::*;
use serde_json::{json, Value};

use crate::core::api;
use crate::core::icons;
use crate::core::model::Conn;
use crate::core::rpc::RpcResult;
use crate::core::tr;
use crate::trf;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, util};

/// 把 Rc 挂在控件上（控件销毁时一起释放）：页面对象只由控件持有时用。
pub fn keep<T: 'static>(w: &impl IsA<gtk::Widget>, key: &str, v: Rc<T>) {
    unsafe {
        w.as_ref().set_data(key, v);
    }
}

// ---------- 分段切换 ----------

/// 分段切换（一组互斥的切换按钮）：可以换选项、由程序静默地切换选中项。
pub struct Switch {
    pub widget: gtk::Box,
    buttons: RefCell<Vec<(String, gtk::ToggleButton)>>,
    on_change: Rc<RefCell<Option<Rc<dyn Fn(&str)>>>>,
    quiet: Rc<Cell<bool>>,
}

impl Switch {
    pub fn new(opts: &[(String, String)], selected: &str) -> Rc<Self> {
        let bx = util::hbox(0);
        bx.add_css_class("linked");
        bx.add_css_class("lemi-segmented");
        bx.set_valign(gtk::Align::Center);
        let s = Rc::new(Switch { widget: bx, buttons: RefCell::new(Vec::new()), on_change: Rc::new(RefCell::new(None)), quiet: Rc::new(Cell::new(false)) });
        s.set_options(opts, selected);
        s
    }

    pub fn set_options(&self, opts: &[(String, String)], selected: &str) {
        self.quiet.set(true);
        util::clear_box(&self.widget);
        let mut buttons = Vec::new();
        let mut first: Option<gtk::ToggleButton> = None;
        for (v, l) in opts {
            let b = gtk::ToggleButton::with_label(l);
            b.add_css_class("flat");
            if let Some(f) = &first {
                b.set_group(Some(f));
            } else {
                first = Some(b.clone());
            }
            b.set_active(v == selected);
            let v2 = v.clone();
            let cb = self.on_change.clone();
            let quiet = self.quiet.clone();
            b.connect_toggled(move |b| {
                if b.is_active() && !quiet.get() {
                    let f = cb.borrow().clone();
                    if let Some(f) = f {
                        f(&v2);
                    }
                }
            });
            self.widget.append(&b);
            buttons.push((v.clone(), b));
        }
        self.buttons.replace(buttons);
        self.quiet.set(false);
    }

    /// 由程序切换选中项（不触发回调）。
    pub fn set_value(&self, v: &str) {
        self.quiet.set(true);
        for (k, b) in self.buttons.borrow().iter() {
            if k == v {
                b.set_active(true);
            }
        }
        self.quiet.set(false);
    }

    pub fn connect_changed(&self, f: impl Fn(&str) + 'static) {
        self.on_change.replace(Some(Rc::new(f)));
    }
}

pub fn opts(list: &[(&str, String)]) -> Vec<(String, String)> {
    list.iter().map(|(v, l)| (v.to_string(), l.clone())).collect()
}

// ---------- 键信息项 ----------

/// 「编码 listpack」这样的一项：灰色的名称 + 等宽的值。返回整项与值标签。
pub fn fact(name: &str) -> (gtk::Box, gtk::Label) {
    let bx = util::hbox(4);
    bx.add_css_class("lemi-rd-fact");
    let k = gtk::Label::new(Some(name));
    k.add_css_class("lemi-rd-fact-k");
    let v = gtk::Label::new(None);
    v.add_css_class("lemi-rd-fact-v");
    v.add_css_class("numeric");
    bx.append(&k);
    bx.append(&v);
    (bx, v)
}

// ---------- 命令预览 ----------

/// 只读的命令文本（按 Redis 命令着色），固定高度、带边框。
pub fn code_view(text: &str, height: i32) -> gtk::Widget {
    let ed = SqlEditor::new("redis", false);
    ed.set_line_numbers_fixed(false);
    ed.set_text(text);
    ed.view.set_wrap_mode(gtk::WrapMode::WordChar);
    ed.root.set_size_request(-1, height);
    ed.root.set_vexpand(false);
    ed.root.add_css_class("lemi-code-block");
    keep(&ed.root, "lemi-rd-code", ed.clone());
    ed.root.clone().upcast()
}

/// 命令预览的高度：按行数（每行约 20 像素，加上下边距），不超过 `max`。
pub fn code_height(lines: usize, max: i32) -> i32 {
    (lines as i32 * 20 + 16).clamp(44, max.max(44))
}

/// 一行提示（图标 + 文字，按 kind 着色：warning / danger / 空为普通）。
pub fn note_line(icon: &str, text: &str, kind: &str) -> gtk::Box {
    let bx = util::hbox(6);
    let img = icons::image(icon, 14);
    img.set_valign(gtk::Align::Start);
    img.set_margin_top(2);
    let l = gtk::Label::new(Some(text));
    l.set_xalign(0.0);
    l.set_wrap(true);
    l.set_wrap_mode(gtk::pango::WrapMode::WordChar);
    l.set_max_width_chars(70);
    l.set_hexpand(true);
    l.set_selectable(true);
    if !kind.is_empty() {
        let cls = format!("lemi-{kind}");
        img.add_css_class(&cls);
        l.add_css_class(&cls);
    }
    bx.append(&img);
    bx.append(&l);
    bx
}

// ---------- 带占位文字的多行输入 ----------

/// 多行输入（等宽、带边框）；`placeholder` 在内容为空时显示在左上角。
pub fn text_input(placeholder: &str, rows: i32) -> (gtk::Overlay, gtk::TextView) {
    let tv = gtk::TextView::new();
    tv.set_monospace(true);
    tv.set_wrap_mode(gtk::WrapMode::WordChar);
    tv.set_top_margin(6);
    tv.set_bottom_margin(6);
    tv.set_left_margin(8);
    tv.set_right_margin(8);
    let sw = gtk::ScrolledWindow::new();
    sw.set_child(Some(&tv));
    sw.set_min_content_height(rows * 20);
    sw.set_has_frame(true);
    sw.set_hscrollbar_policy(gtk::PolicyType::Never);
    let ov = gtk::Overlay::new();
    ov.set_child(Some(&sw));
    if !placeholder.is_empty() {
        let ph = gtk::Label::new(Some(placeholder));
        ph.add_css_class("lemi-rd-placeholder");
        ph.set_halign(gtk::Align::Start);
        ph.set_valign(gtk::Align::Start);
        ph.set_margin_top(7);
        ph.set_margin_start(10);
        ph.set_can_target(false);
        ov.add_overlay(&ph);
        let ph2 = ph.clone();
        tv.buffer().connect_changed(move |b| ph2.set_visible(b.char_count() == 0));
    }
    (ov, tv)
}

// ---------- 字段 / 值成对的编辑行 ----------

/// 成对的输入行（hash / stream 的字段与值、zset 的成员与分数）：每行两个输入框与删除按钮，底下「添加一行」。
pub struct PairsEditor {
    pub root: gtk::Box,
    rows_box: gtk::Box,
    rows: RefCell<Vec<(gtk::Box, gtk::Entry, gtk::Entry, gtk::Button)>>,
    ph: RefCell<(String, String)>,
}

impl PairsEditor {
    pub fn new(ph_a: &str, ph_b: &str, add_label: &str) -> Rc<Self> {
        let root = util::vbox(6);
        root.add_css_class("lemi-rd-pairs");
        let rows_box = util::vbox(6);
        root.append(&rows_box);
        let add = util::button(Some("plus"), add_label);
        add.add_css_class("flat");
        add.set_halign(gtk::Align::Start);
        root.append(&add);
        let me = Rc::new(PairsEditor { root, rows_box, rows: RefCell::new(Vec::new()), ph: RefCell::new((ph_a.to_string(), ph_b.to_string())) });
        let w = Rc::downgrade(&me);
        add.connect_clicked(move |_| {
            if let Some(me) = w.upgrade() {
                me.add_row("", "");
                if let Some((_, a, _, _)) = me.rows.borrow().last() {
                    a.grab_focus();
                }
            }
        });
        me.add_row("", "");
        me
    }

    pub fn add_row(self: &Rc<Self>, a: &str, b: &str) {
        let row = util::hbox(6);
        let (pa, pb) = self.ph.borrow().clone();
        let ea = util::entry(a, &pa);
        ea.set_hexpand(true);
        ea.set_width_chars(14);
        let eb = util::entry(b, &pb);
        eb.set_hexpand(true);
        eb.set_width_chars(20);
        let del = util::icon_button("close", &tr("common.delete"));
        row.append(&ea);
        row.append(&eb);
        row.append(&del);
        self.rows_box.append(&row);
        let w = Rc::downgrade(self);
        let row2 = row.clone();
        del.connect_clicked(move |_| {
            if let Some(me) = w.upgrade() {
                if me.rows.borrow().len() < 2 {
                    return;
                }
                me.rows_box.remove(&row2);
                me.rows.borrow_mut().retain(|(r, _, _, _)| r != &row2);
                me.sync();
            }
        });
        self.rows.borrow_mut().push((row, ea, eb, del));
        self.sync();
    }

    /// 只剩一行时不能删。
    fn sync(&self) {
        let rows = self.rows.borrow();
        let one = rows.len() < 2;
        for (_, _, _, d) in rows.iter() {
            d.set_sensitive(!one);
        }
    }

    /// 换占位文字（zset 为成员 / 分数）。
    pub fn set_placeholders(&self, a: &str, b: &str) {
        self.ph.replace((a.to_string(), b.to_string()));
        for (_, ea, eb, _) in self.rows.borrow().iter() {
            ea.set_placeholder_text(Some(a));
            eb.set_placeholder_text(Some(b));
        }
    }

    pub fn values(&self) -> Vec<(String, String)> {
        self.rows.borrow().iter().map(|(_, a, b, _)| (a.text().to_string(), b.text().to_string())).collect()
    }

    /// 换成给定的行（自测预填）。
    pub fn set_values(self: &Rc<Self>, pairs: &[(&str, &str)]) {
        for (r, _, _, _) in self.rows.borrow_mut().drain(..) {
            self.rows_box.remove(&r);
        }
        for (a, b) in pairs {
            self.add_row(a, b);
        }
        if pairs.is_empty() {
            self.add_row("", "");
        }
    }
}

// ---------- 表单 ----------

/// 标签在上、控件在下的一项（对话框里的表单项）。
pub fn field(label: &str, tip: &str, w: &impl IsA<gtk::Widget>) -> gtk::Box {
    let bx = util::vbox(4);
    let l = util::label_with_tip(label, tip);
    bx.append(&l);
    bx.append(w);
    bx
}

// ---------- 确认 ----------

/// 生产库的危险操作再确认一次（同网页版 dataio.prodDangerTitle + explorer.actProdHint）。
pub async fn confirm_prod(parent: Option<&gtk::Window>, conn: &Conn) -> bool {
    if !conn.is_prod() {
        return true;
    }
    dialogs::confirm(parent, &tr("dataio.prodDangerTitle"), &trf!("explorer.actProdHint", conn = conn.name), &tr("common.confirm"), true).await
}

// ---------- 接口 ----------

/// POST /connections/{cid}/actions（对象树动作：先 execute=false 预览，确认后 execute=true 执行）。
pub async fn post_action(server: &str, conn_id: &str, action: &str, db: &str, table: &str, params: Option<Value>, execute: bool) -> RpcResult {
    let mut body = json!({"action": action, "db": db, "table": table, "execute": execute});
    if let Some(p) = params {
        body["params"] = p;
    }
    api::post(server, &format!("/connections/{}/actions", api::enc(conn_id)), body).await
}

/// 动作执行结果里的失败（failed_at ≥ 0）：返回给用户看的说明。
pub fn action_failure(r: &Value) -> Option<String> {
    let failed = r.get("failed_at").and_then(Value::as_i64).unwrap_or(-1);
    if failed < 0 {
        return None;
    }
    Some(trf!("explorer.actFailed", n = failed + 1, applied = api::i(r, "applied"), err = api::s(r, "error")))
}

/// 预览里的命令文本。
pub fn statements(r: &Value) -> Vec<String> {
    api::arr(r, "statements").iter().filter_map(|s| s.as_str().map(String::from)).collect()
}

/// 预览里的提醒。
pub fn warnings(r: &Value) -> Vec<String> {
    api::arr(r, "warnings").iter().filter_map(|s| s.as_str().map(String::from)).collect()
}
