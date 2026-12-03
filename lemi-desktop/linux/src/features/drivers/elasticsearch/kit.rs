//! Elasticsearch 界面共用的小部件：本模块的样式、JSON / 请求文本编辑器、链接按钮、提示行、弹出菜单、带表头的表格
//! （GtkColumnView，行多时只建看得见的行）、映射树（GtkTreeListModel + GtkTreeExpander）与概览的事实栅格。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gdk, gio, glib};
use serde_json::Value;

use super::forms::{self, MappingNode};
use crate::core::model::Conn;
use crate::core::palette;
use crate::core::{icons, tr};
use crate::features::drivers::MenuItem;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

// ---------- 样式 ----------

thread_local! {
    static CSS: RefCell<Option<gtk::CssProvider>> = const { RefCell::new(None) };
}

/// 本模块用到的几个样式类（颜色取核心颜色表，换主题时重新生成）。第一次建界面时装上。
pub fn ensure_css() {
    if CSS.with(|c| c.borrow().is_some()) {
        return;
    }
    let Some(display) = gdk::Display::default() else { return };
    let p = gtk::CssProvider::new();
    p.load_from_data(&build_css());
    gtk::style_context_add_provider_for_display(&display, &p, gtk::STYLE_PROVIDER_PRIORITY_APPLICATION);
    CSS.with(|c| *c.borrow_mut() = Some(p));
    crate::app::theme::on_change(|| {
        CSS.with(|c| {
            if let Some(p) = c.borrow().as_ref() {
                p.load_from_data(&build_css());
            }
        });
        true
    });
}

fn build_css() -> String {
    let soft = |key: &str, base: &str, a: f32| palette::try_color(key).map(|c| palette::to_css(&c)).unwrap_or_else(|| palette::to_css(&palette::with_alpha(&palette::color(base), a)));
    let ty = palette::try_color("syntax.type").map(|c| palette::to_css(&c)).unwrap_or_else(|| palette::css("info"));
    let text2 = palette::css("text_secondary");
    let border = palette::css("border");
    let bg_alt = palette::css("bg_alt");
    let accent = palette::css("accent");
    let edited = soft("warning_soft", "warning", 0.14);
    format!(
        r#"
.lemi-es-type {{ color: {ty}; }}
.lemi-es-multi {{ font-style: italic; color: {text2}; }}
.lemi-es-table row.lemi-es-edited {{ background-color: {edited}; }}
.lemi-es-table row {{ min-height: 26px; }}
.lemi-es-table entry {{ min-height: 22px; padding-top: 0; padding-bottom: 0; margin-top: 1px; margin-bottom: 1px; }}
.lemi-es-fact {{ border-bottom: 1px solid {border}; padding: 6px 2px; }}
.lemi-es-subbar {{ padding: 4px 10px; border-bottom: 1px solid {border}; }}
.lemi-es-box {{ border: 1px solid {border}; border-radius: 8px; padding: 10px 12px; background: {bg_alt}; }}
button.lemi-es-link {{ padding: 0 2px; min-height: 0; }}
button.lemi-es-link label {{ color: {accent}; }}
.lemi-es-chip {{ border: 1px solid {border}; border-radius: 12px; padding: 0 6px; }}
.lemi-es-value {{ background: alpha(currentColor, 0.05); border-radius: 4px; padding: 4px 6px; }}
.lemi-es-warn {{ color: {warn}; }}
"#,
        warn = palette::css("warning"),
    )
}

// ---------- 权限 ----------

/// 能改结构：连接可写、驱动有 ddl 能力（同网页版 canWriteConn && hasCap('ddl')）。
pub fn can_write_ddl(server: &str, conn: &Conn) -> bool {
    conn.can_write() && crate::core::ctx::ctx().driver(server, &conn.driver).map(|d| d.has_cap("ddl")).unwrap_or(true)
}

// ---------- 编辑器 ----------

/// 带边框的 JSON 编辑器（核心着色）；`placeholder` 在内容为空时显示，`height` 为最小高度。
pub fn json_editor(text: &str, editable: bool, height: i32, placeholder: &str, line_numbers: bool) -> (gtk::Widget, Rc<SqlEditor>) {
    editor("json", text, editable, height, placeholder, line_numbers)
}

/// 只读的请求文本（Dev Tools 格式，es 着色），预览将执行的请求用；高度固定为 `height`，不分对话框的剩余高度。
pub fn code_view(text: &str, height: i32) -> (gtk::Widget, Rc<SqlEditor>) {
    let (w, ed) = editor("es", text, false, height, "", false);
    w.set_vexpand(false);
    (w, ed)
}

fn editor(lang: &str, text: &str, editable: bool, height: i32, placeholder: &str, line_numbers: bool) -> (gtk::Widget, Rc<SqlEditor>) {
    let ed = SqlEditor::new(lang, editable);
    ed.set_text(text);
    ed.set_line_numbers_fixed(line_numbers);
    ed.view.set_wrap_mode(gtk::WrapMode::WordChar);
    let frame = gtk::Box::new(gtk::Orientation::Vertical, 0);
    frame.add_css_class("lemi-code-block");
    frame.set_overflow(gtk::Overflow::Hidden);
    if height > 0 {
        frame.set_size_request(-1, height);
    }
    // 编辑器挂在外框上（着色等回调只持有弱引用）：调用方不必自己留着它
    unsafe {
        frame.set_data("lemi-es-editor", ed.clone());
    }
    if placeholder.is_empty() {
        frame.append(&ed.root);
        return (frame.upcast(), ed);
    }
    let ov = gtk::Overlay::new();
    ov.set_child(Some(&ed.root));
    let ph = util::label(placeholder);
    ph.add_css_class("lemi-placeholder");
    ph.add_css_class("lemi-mono");
    ph.set_halign(gtk::Align::Start);
    ph.set_valign(gtk::Align::Start);
    ph.set_margin_top(5);
    ph.set_margin_start(if line_numbers { 40 } else { 8 });
    ph.set_can_target(false);
    ph.set_ellipsize(gtk::pango::EllipsizeMode::End);
    ov.add_overlay(&ph);
    let update = {
        let ph = ph.clone();
        move |b: &sourceview5::Buffer| ph.set_visible(b.char_count() == 0)
    };
    update(&ed.buffer);
    ed.buffer.connect_changed(update);
    ov.set_vexpand(true);
    frame.append(&ov);
    (frame.upcast(), ed)
}

// ---------- 小部件 ----------

/// 看起来像链接的扁平按钮（打开另一个对象）。
pub fn link_button(text: &str, mono: bool) -> gtk::Button {
    let l = gtk::Label::new(Some(text));
    l.set_xalign(0.0);
    l.set_ellipsize(gtk::pango::EllipsizeMode::End);
    if mono {
        l.add_css_class("lemi-mono");
    }
    let b = gtk::Button::new();
    b.set_child(Some(&l));
    b.add_css_class("flat");
    b.add_css_class("lemi-es-link");
    b.set_halign(gtk::Align::Start);
    b.set_valign(gtk::Align::Center);
    b.set_tooltip_text(Some(text));
    b.set_cursor_from_name(Some("pointer"));
    b
}

/// 一行带图标的提示（kind：info / warning / lock）。
pub fn note(icon: &str, text: &str, warning: bool) -> gtk::Box {
    let row = util::hbox(6);
    let img = icons::image(icon, 14);
    img.set_valign(gtk::Align::Start);
    img.set_margin_top(2);
    let l = util::label(text);
    l.set_wrap(true);
    l.set_wrap_mode(gtk::pango::WrapMode::WordChar);
    l.set_max_width_chars(80);
    l.set_hexpand(true);
    l.set_selectable(true);
    if warning {
        img.add_css_class("lemi-es-warn");
        l.add_css_class("lemi-es-warn");
    } else {
        img.add_css_class("lemi-muted");
        l.add_css_class("lemi-muted");
    }
    row.append(&img);
    row.append(&l);
    row
}

/// 表单的一项：上面是标签（必填带 *），下面是控件。
pub fn field(label: &str, required: bool, w: &impl IsA<gtk::Widget>) -> gtk::Box {
    let bx = util::vbox(5);
    let text = if required { format!("{label} *") } else { label.to_string() };
    let l = util::label(&text);
    l.add_css_class("lemi-form-label");
    bx.append(&l);
    bx.append(w);
    bx
}

/// 隐藏着的错误提示框；`set_error` 显示或收起。
pub fn error_box() -> gtk::Label {
    let l = util::message_box("error", "");
    l.set_visible(false);
    l.set_max_width_chars(80);
    l
}

pub fn set_error(l: &gtk::Label, text: &str) {
    l.set_text(text);
    l.set_visible(!text.is_empty());
}

/// 小节标题（次要色、半粗）。
pub fn caption(text: &str) -> gtk::Label {
    let l = util::label(text);
    l.add_css_class("lemi-section-title");
    l
}

/// 单行等宽文字（省略时悬停可看全）。
pub fn mono(text: &str, muted: bool) -> gtk::Label {
    let l = util::label(text);
    l.add_css_class("lemi-mono");
    if muted {
        l.add_css_class("lemi-muted");
    }
    util::ellipsize(&l);
    if !text.is_empty() {
        l.set_tooltip_text(Some(text));
    }
    l
}

/// 健康状态的小标（green / yellow / red）。
pub fn health_badge(h: &str) -> Option<gtk::Label> {
    if h.is_empty() {
        return None;
    }
    let kind = match h {
        "green" => "success",
        "yellow" => "warning",
        "red" => "danger",
        _ => "",
    };
    Some(util::badge(h, kind))
}

/// 在 `anchor` 上弹出菜单；危险项单独放在最后一节，不能点的置灰。`at` 为 anchor 坐标里的点（None 时指向整个控件）。
pub fn popup_menu(anchor: &gtk::Widget, at: Option<(f64, f64)>, items: Vec<MenuItem>) {
    if items.is_empty() {
        return;
    }
    let group = gio::SimpleActionGroup::new();
    let normal = gio::Menu::new();
    let danger = gio::Menu::new();
    for (i, it) in items.into_iter().enumerate() {
        let name = format!("a{i}");
        let a = gio::SimpleAction::new(&name, None);
        a.set_enabled(it.sensitive);
        let run = it.run.clone();
        // 菜单收起后再执行（执行里会弹对话框）
        a.connect_activate(move |_, _| {
            let run = run.clone();
            glib::idle_add_local_once(move || run());
        });
        group.add_action(&a);
        let target = if it.danger { &danger } else { &normal };
        target.append(Some(&it.label), Some(&format!("lemies.{name}")));
    }
    let menu = gio::Menu::new();
    if normal.n_items() > 0 {
        menu.append_section(None, &normal);
    }
    if danger.n_items() > 0 {
        menu.append_section(None, &danger);
    }
    anchor.insert_action_group("lemies", Some(&group));
    let pop = gtk::PopoverMenu::from_model(Some(&menu));
    pop.set_parent(anchor);
    match at {
        Some((x, y)) => {
            pop.set_has_arrow(false);
            pop.set_pointing_to(Some(&gdk::Rectangle::new(x as i32, y as i32, 1, 1)));
        }
        None => pop.set_position(gtk::PositionType::Bottom),
    }
    pop.connect_closed(|p| {
        let p = p.clone();
        glib::idle_add_local_once(move || p.unparent());
    });
    pop.popup();
}

/// 概览的事实栅格：每项「名称 …… 值」，宽度足够时排成几列。
pub fn facts(list: &[(String, String)]) -> gtk::FlowBox {
    let fb = gtk::FlowBox::new();
    fb.set_selection_mode(gtk::SelectionMode::None);
    fb.set_homogeneous(true);
    fb.set_column_spacing(20);
    fb.set_row_spacing(0);
    fb.set_min_children_per_line(1);
    fb.set_max_children_per_line(4);
    fb.set_activate_on_single_click(false);
    for (i, (k, v)) in list.iter().enumerate() {
        let row = util::hbox(12);
        row.add_css_class("lemi-es-fact");
        row.set_size_request(230, -1);
        let kl = util::muted_line(k);
        row.append(&kl);
        let vl = util::label(v);
        vl.add_css_class("lemi-mono");
        vl.set_xalign(1.0);
        vl.set_hexpand(true);
        vl.set_ellipsize(gtk::pango::EllipsizeMode::End);
        vl.set_tooltip_text(Some(v));
        vl.set_selectable(true);
        row.append(&vl);
        fb.append(&row);
        if let Some(c) = fb.child_at_index(i as i32) {
            c.set_can_focus(false);
        }
    }
    fb
}

/// 字段数、文档数等写成「1,234」；空值为空串。
pub fn value_text(v: &Value) -> String {
    match v {
        Value::Null => String::new(),
        Value::String(s) => s.clone(),
        Value::Number(_) => forms::fmt_int(v),
        other => forms::compact(other, 200),
    }
}

// ---------- 表格 ----------

/// 一列：标题、固定宽度（像素，0 = 按内容）、是否分剩余宽度、单元格（按行数据建控件）。
pub struct Col {
    pub title: String,
    pub width: i32,
    pub expand: bool,
    pub cell: Rc<dyn Fn(&Value) -> gtk::Widget>,
}

impl Col {
    pub fn new(title: &str, width: i32, expand: bool, cell: impl Fn(&Value) -> gtk::Widget + 'static) -> Self {
        Col { title: title.to_string(), width, expand, cell: Rc::new(cell) }
    }
}

type MenuFn = Rc<dyn Fn(&Value) -> Vec<MenuItem>>;
type TintFn = Rc<dyn Fn(&Value) -> bool>;

/// 带表头的只读或可就地编辑的表格（行数据为 JSON）。单元格在行出现时才建；可整行标色、右键弹出行菜单。
pub struct Table {
    /// 外层（带边框的滚动区，叠着空状态文字）
    pub root: gtk::Overlay,
    pub view: gtk::ColumnView,
    store: gio::ListStore,
    empty: gtk::Label,
    tint: Rc<RefCell<Option<TintFn>>>,
    menu: Rc<RefCell<Option<MenuFn>>>,
}

fn row_of(obj: &glib::Object) -> Option<Rc<Value>> {
    obj.downcast_ref::<glib::BoxedAnyObject>().and_then(|b| b.try_borrow::<Rc<Value>>().ok().map(|r| r.clone()))
}

/// 单元格所在的行控件（GtkColumnView 的 row 节点）。
fn row_widget(w: &gtk::Widget) -> Option<gtk::Widget> {
    let mut cur = w.parent();
    while let Some(p) = cur {
        let name = p.css_name();
        if name == "row" {
            return Some(p);
        }
        if name == "columnview" || name == "listview" {
            return None;
        }
        cur = p.parent();
    }
    None
}

/// 给单元格所在的整行加上或去掉样式类（改过的设置标色）。
pub fn set_row_class(cell: &impl IsA<gtk::Widget>, class: &str, on: bool) {
    if let Some(r) = row_widget(cell.as_ref()) {
        if on {
            r.add_css_class(class);
        } else {
            r.remove_css_class(class);
        }
    }
}

impl Table {
    /// `fit`：高度随内容（嵌在可滚动的页面里用），否则占满剩余高度、自己滚动。
    pub fn new(cols: Vec<Col>, empty_text: &str, fit: bool) -> Rc<Self> {
        let store = gio::ListStore::new::<glib::BoxedAnyObject>();
        let sel = gtk::NoSelection::new(Some(store.clone()));
        let view = gtk::ColumnView::new(Some(sel));
        view.add_css_class("data-table");
        view.add_css_class("lemi-es-table");
        view.set_show_row_separators(true);
        view.set_reorderable(false);
        let scroll = gtk::ScrolledWindow::new();
        scroll.set_child(Some(&view));
        scroll.set_has_frame(true);
        scroll.set_hexpand(true);
        if fit {
            scroll.set_propagate_natural_height(true);
            scroll.set_max_content_height(360);
            scroll.set_vscrollbar_policy(gtk::PolicyType::Automatic);
        } else {
            scroll.set_vexpand(true);
        }
        let root = gtk::Overlay::new();
        root.set_child(Some(&scroll));
        let empty = util::muted_line(empty_text);
        empty.set_halign(gtk::Align::Center);
        empty.set_valign(gtk::Align::Start);
        empty.set_margin_top(44);
        empty.set_can_target(false);
        empty.set_visible(false);
        root.add_overlay(&empty);
        let t = Rc::new(Table { root, view, store, empty, tint: Rc::new(RefCell::new(None)), menu: Rc::new(RefCell::new(None)) });
        for c in cols {
            let col = t.make_column(c);
            t.view.append_column(&col);
        }
        t
    }

    fn make_column(self: &Rc<Self>, c: Col) -> gtk::ColumnViewColumn {
        let factory = gtk::SignalListItemFactory::new();
        let menu = self.menu.clone();
        let anchor = self.root.downgrade();
        factory.connect_setup(move |_, obj| {
            let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
            let bx = gtk::Box::new(gtk::Orientation::Horizontal, 0);
            bx.set_hexpand(true);
            bx.set_valign(gtk::Align::Center);
            let rc = gtk::GestureClick::new();
            rc.set_button(3);
            let w = item.downgrade();
            let menu = menu.clone();
            let anchor = anchor.clone();
            rc.connect_pressed(move |g, _, x, y| {
                let (Some(item), Some(root)) = (w.upgrade(), anchor.upgrade()) else { return };
                let Some(f) = menu.borrow().clone() else { return };
                let Some(row) = item.item().as_ref().and_then(row_of) else { return };
                let Some(widget) = g.widget() else { return };
                // 弹出框挂在表格上（单元格控件会被回收复用）
                let (rx, ry) = widget.translate_coordinates(&root, x, y).unwrap_or((x, y));
                popup_menu(root.upcast_ref(), Some((rx, ry)), f(&row));
            });
            bx.add_controller(rc);
            item.set_child(Some(&bx));
        });
        let cell = c.cell.clone();
        let tint = self.tint.clone();
        factory.connect_bind(move |_, obj| {
            let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
            let Some(row) = item.item().as_ref().and_then(row_of) else { return };
            let Some(bx) = item.child().and_downcast::<gtk::Box>() else { return };
            util::clear_box(&bx);
            bx.append(&cell(&row));
            if let Some(f) = tint.borrow().as_ref() {
                set_row_class(&bx, "lemi-es-edited", f(&row));
            }
        });
        factory.connect_unbind(|_, obj| {
            let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
            if let Some(bx) = item.child().and_downcast::<gtk::Box>() {
                set_row_class(&bx, "lemi-es-edited", false);
                util::clear_box(&bx);
            }
        });
        let col = gtk::ColumnViewColumn::new(if c.title.is_empty() { None } else { Some(c.title.as_str()) }, Some(factory));
        col.set_resizable(!c.title.is_empty());
        if c.width > 0 {
            col.set_fixed_width(c.width);
        }
        col.set_expand(c.expand);
        col
    }

    /// 换全部数据（一次 splice）。
    pub fn set_rows(&self, rows: Vec<Value>) {
        let objs: Vec<glib::BoxedAnyObject> = rows.into_iter().map(|r| glib::BoxedAnyObject::new(Rc::new(r))).collect();
        let n = objs.len();
        self.store.splice(0, self.store.n_items(), &objs);
        self.empty.set_visible(n == 0);
    }

    pub fn set_tint(&self, f: impl Fn(&Value) -> bool + 'static) {
        self.tint.replace(Some(Rc::new(f)));
    }

    pub fn set_menu(&self, f: impl Fn(&Value) -> Vec<MenuItem> + 'static) {
        self.menu.replace(Some(Rc::new(f)));
    }
}

// ---------- 映射树 ----------

type MenuAt = Rc<dyn Fn(&gtk::Widget, &gtk::ListItem, f64, f64)>;

/// 控件上的右键：按控件所在的行弹出菜单。
fn add_menu(w: &gtk::Widget, item: &gtk::ListItem, menu_for: MenuAt) {
    let rc = gtk::GestureClick::new();
    rc.set_button(3);
    let it = item.downgrade();
    rc.connect_pressed(move |g, _, x, y| {
        let (Some(item), Some(widget)) = (it.upgrade(), g.widget()) else { return };
        menu_for(&widget, &item, x, y);
    });
    w.add_controller(rc);
}

fn node_of(obj: &glib::Object) -> Option<Rc<MappingNode>> {
    obj.downcast_ref::<glib::BoxedAnyObject>().and_then(|b| b.try_borrow::<Rc<MappingNode>>().ok().map(|r| r.clone()))
}

fn store_of(nodes: &[MappingNode]) -> gio::ListStore {
    let s = gio::ListStore::new::<glib::BoxedAnyObject>();
    let objs: Vec<glib::BoxedAnyObject> = nodes.iter().map(|n| glib::BoxedAnyObject::new(Rc::new(n.clone()))).collect();
    s.splice(0, 0, &objs);
    s
}

/// 映射树：字段（可展开的对象、nested 与多字段）、类型、其他参数；默认全部展开。右键复制字段路径或参数。
pub fn mapping_view(nodes: &[MappingNode]) -> gtk::Widget {
    let tree = gtk::TreeListModel::new(store_of(nodes), false, true, |obj| {
        let n = node_of(obj)?;
        if n.children.is_empty() {
            None
        } else {
            Some(store_of(&n.children).upcast())
        }
    });
    let view = gtk::ColumnView::new(Some(gtk::NoSelection::new(Some(tree))));
    view.add_css_class("data-table");
    view.add_css_class("lemi-es-table");
    view.set_show_row_separators(true);
    let scroll = gtk::ScrolledWindow::new();
    scroll.set_child(Some(&view));
    scroll.set_has_frame(true);
    scroll.set_vexpand(true);
    scroll.set_hexpand(true);
    let anchor = scroll.downgrade();

    // 右键：复制字段路径、复制参数
    let menu_for = move |widget: &gtk::Widget, item: &gtk::ListItem, x: f64, y: f64| {
        let Some(root) = anchor.upgrade() else { return };
        let Some(n) = item.item().and_downcast::<gtk::TreeListRow>().and_then(|r| r.item()).as_ref().and_then(node_of) else { return };
        let path = n.path.clone();
        let mut items = vec![MenuItem::new(&tr("linux.es.copyPath"), "copy", move || {
            util::copy_text(&path);
            util::toast_info(&tr("common.copied"));
        })];
        if !n.params.is_empty() {
            let p = Value::Object(n.params.clone()).to_string();
            items.push(MenuItem::new(&tr("linux.es.copyValue"), "code", move || {
                util::copy_text(&p);
                util::toast_info(&tr("common.copied"));
            }));
        }
        let (rx, ry) = widget.translate_coordinates(&root, x, y).unwrap_or((x, y));
        popup_menu(root.upcast_ref(), Some((rx, ry)), items);
    };
    let menu_for: MenuAt = Rc::new(menu_for);

    // 字段
    let f = gtk::SignalListItemFactory::new();
    {
        let menu_for = menu_for.clone();
        f.connect_setup(move |_, obj| {
            let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
            let ex = gtk::TreeExpander::new();
            let l = gtk::Label::new(None);
            l.set_xalign(0.0);
            l.add_css_class("lemi-mono");
            l.set_ellipsize(gtk::pango::EllipsizeMode::End);
            ex.set_child(Some(&l));
            add_menu(ex.upcast_ref(), item, menu_for.clone());
            item.set_child(Some(&ex));
        });
    }
    f.connect_bind(|_, obj| {
        let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
        let Some(ex) = item.child().and_downcast::<gtk::TreeExpander>() else { return };
        let Some(tlr) = item.item().and_downcast::<gtk::TreeListRow>() else { return };
        ex.set_list_row(Some(&tlr));
        let Some(n) = tlr.item().as_ref().and_then(node_of) else { return };
        if let Some(l) = ex.child().and_downcast::<gtk::Label>() {
            l.set_text(&n.name);
            l.set_tooltip_text(Some(&n.path));
            if n.multi {
                l.add_css_class("lemi-es-multi");
            } else {
                l.remove_css_class("lemi-es-multi");
            }
        }
    });
    f.connect_unbind(|_, obj| {
        if let Some(ex) = obj.downcast_ref::<gtk::ListItem>().and_then(|i| i.child()).and_downcast::<gtk::TreeExpander>() {
            ex.set_list_row(None);
        }
    });
    let c1 = gtk::ColumnViewColumn::new(Some(&tr("structure.field")), Some(f));
    c1.set_resizable(true);
    c1.set_expand(true);
    view.append_column(&c1);

    // 类型
    let f = gtk::SignalListItemFactory::new();
    {
        let menu_for = menu_for.clone();
        f.connect_setup(move |_, obj| {
            let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
            let l = gtk::Label::new(None);
            l.set_xalign(0.0);
            l.add_css_class("lemi-mono");
            l.add_css_class("lemi-es-type");
            l.set_ellipsize(gtk::pango::EllipsizeMode::End);
            add_menu(l.upcast_ref(), item, menu_for.clone());
            item.set_child(Some(&l));
        });
    }
    f.connect_bind(|_, obj| {
        let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
        let Some(l) = item.child().and_downcast::<gtk::Label>() else { return };
        let n = item.item().and_downcast::<gtk::TreeListRow>().and_then(|r| r.item()).as_ref().and_then(node_of);
        l.set_text(n.as_ref().map(|n| n.type_.as_str()).unwrap_or(""));
    });
    let c2 = gtk::ColumnViewColumn::new(Some(&tr("es.st.type")), Some(f));
    c2.set_resizable(true);
    c2.set_fixed_width(170);
    view.append_column(&c2);

    // 参数
    let f = gtk::SignalListItemFactory::new();
    {
        let menu_for = menu_for.clone();
        f.connect_setup(move |_, obj| {
            let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
            let l = gtk::Label::new(None);
            l.set_xalign(0.0);
            l.add_css_class("lemi-mono");
            l.add_css_class("lemi-muted");
            l.add_css_class("lemi-small");
            l.set_ellipsize(gtk::pango::EllipsizeMode::End);
            add_menu(l.upcast_ref(), item, menu_for.clone());
            item.set_child(Some(&l));
        });
    }
    f.connect_bind(|_, obj| {
        let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
        let Some(l) = item.child().and_downcast::<gtk::Label>() else { return };
        let n = item.item().and_downcast::<gtk::TreeListRow>().and_then(|r| r.item()).as_ref().and_then(node_of);
        match n {
            Some(n) if !n.params.is_empty() => {
                let v = Value::Object(n.params.clone());
                l.set_text(&forms::compact(&v, 300));
                l.set_tooltip_text(Some(&v.to_string()));
            }
            _ => {
                l.set_text("");
                l.set_tooltip_text(None);
            }
        }
    });
    let c3 = gtk::ColumnViewColumn::new(Some(&tr("es.st.params")), Some(f));
    c3.set_resizable(true);
    c3.set_expand(true);
    view.append_column(&c3);
    scroll.upcast()
}
