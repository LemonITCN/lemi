//! JSON 部件（网页版 components/json/JsonTree.vue、JsonView.vue）：
//! - `JsonTree`：可折叠的树。根的下一层直接列出（对象的字段、数组的元素），折叠的对象与数组带一行预览；Extended JSON 的单键对象
//!   （`{"$oid": …}`、`{"$date": …}`）写成 `ObjectId("…")` 这样的简写；每层先列 200 项，其余点「显示更多」。
//!   用 GtkListView 画展平后的行（几百篇文档也流畅），展开状态按路径（JSON Pointer）记住；右键复制值或路径。
//! - `JsonView`：树 / 文本（格式化、只读、带着色）两种视图，可复制。控制台的命令结果、整篇文档、结构页的校验规则 / 映射 / 设置共用，
//!   驱动负责人的页面也可以直接用。
//! - `show_json_dialog`：在对话框里看一个 JSON 值（整篇文档等）。

use std::cell::{Cell, RefCell};
use std::collections::{HashMap, HashSet};
use std::rc::{Rc, Weak};

use gtk::prelude::*;
use gtk::subclass::prelude::*;
use gtk::{gdk, gio, glib, pango};
use serde_json::Value;

use crate::core::{icons, palette, tr};
use crate::trf;
use crate::widgets::grid::cells;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::{dialogs, util};

/// 每层先显示的项数。
const PAGE: usize = 200;

/// 展平后的一行。
#[derive(Clone, Debug, Default, PartialEq)]
pub struct LineData {
    /// JSON Pointer（RFC 6901）；「显示更多」行为「父路径#more」
    path: String,
    depth: usize,
    key: String,
    /// 数组下标（淡色）
    index: bool,
    /// object / array / string / number / boolean / null / ext
    kind: &'static str,
    text: String,
    size: usize,
    open: bool,
    preview: String,
    /// 「显示更多」行：还有几项
    more: usize,
    parent: String,
    /// 根本身是标量
    root: bool,
}

mod line_imp {
    use super::*;

    #[derive(Default)]
    pub struct JsonLine {
        pub data: RefCell<LineData>,
    }

    #[glib::object_subclass]
    impl ObjectSubclass for JsonLine {
        const NAME: &'static str = "LemiJsonLine";
        type Type = super::JsonLine;
    }

    impl ObjectImpl for JsonLine {}
}

glib::wrapper! {
    pub struct JsonLine(ObjectSubclass<line_imp::JsonLine>);
}

impl JsonLine {
    fn new(d: LineData) -> Self {
        let o: Self = glib::Object::new();
        o.imp().data.replace(d);
        o
    }

    fn data(&self) -> LineData {
        self.imp().data.borrow().clone()
    }
}

fn kind_of(v: &Value) -> &'static str {
    match v {
        Value::Null => "null",
        Value::Array(_) => "array",
        Value::Object(_) => {
            if cells::ext_label(v).is_some() {
                "ext"
            } else {
                "object"
            }
        }
        Value::String(_) => "string",
        Value::Number(_) => "number",
        Value::Bool(_) => "boolean",
    }
}

fn scalar(v: &Value, max: usize) -> String {
    match kind_of(v) {
        "null" => "null".into(),
        "ext" => cells::ext_label(v).unwrap_or_default(),
        "string" => {
            let s = v.to_string();
            if s.chars().count() > max {
                format!("{}…\"", s.chars().take(max).collect::<String>())
            } else {
                s
            }
        }
        _ => match v {
            Value::String(s) => s.clone(),
            other => other.to_string(),
        },
    }
}

/// 按给定的字段顺序排对象的字段（不在顺序里的放在后面，保持原来的相对顺序）。
fn ordered<'a>(o: &'a serde_json::Map<String, Value>, order: &[String]) -> Vec<(&'a String, &'a Value)> {
    let mut v: Vec<(&String, &Value)> = o.iter().collect();
    if !order.is_empty() {
        v.sort_by_key(|(k, _)| order.iter().position(|x| x == *k).unwrap_or(usize::MAX));
    }
    v
}

/// 折叠时的一行预览：{ a: 1, b: "x", … } / [1, 2, …]。
fn preview(v: &Value, max: usize) -> String {
    preview_ordered(v, max, &[])
}

fn preview_ordered(v: &Value, max: usize, order: &[String]) -> String {
    let short = |x: &Value| match kind_of(x) {
        "object" => "{…}".to_string(),
        "array" => "[…]".to_string(),
        _ => scalar(x, 40),
    };
    let mut parts: Vec<String> = Vec::new();
    let mut len = 0;
    match v {
        Value::Array(a) => {
            for x in a {
                let s = short(x);
                len += s.chars().count() + 2;
                parts.push(s);
                if len >= max {
                    break;
                }
            }
            format!("[{}{}]", parts.join(", "), if parts.len() < a.len() { ", …" } else { "" })
        }
        Value::Object(o) => {
            for (k, x) in ordered(o, order) {
                let s = format!("{k}: {}", short(x));
                len += s.chars().count() + 2;
                parts.push(s);
                if len >= max {
                    break;
                }
            }
            format!("{{ {}{} }}", parts.join(", "), if parts.len() < o.len() { ", …" } else { "" })
        }
        _ => scalar(v, max),
    }
}

/// 路径写成点号形式（a.b[0].c），复制用。
fn dot_path(path: &str) -> String {
    let mut out = String::new();
    for seg in path.split('/').filter(|s| !s.is_empty()) {
        let k = seg.replace("~1", "/").replace("~0", "~");
        if !k.is_empty() && k.chars().all(|c| c.is_ascii_digit()) {
            out.push_str(&format!("[{k}]"));
        } else {
            if !out.is_empty() {
                out.push('.');
            }
            out.push_str(&k);
        }
    }
    out
}

fn set_color(label: &gtk::Label, color: Option<gdk::RGBA>) {
    match color {
        Some(c) => {
            let attrs = pango::AttrList::new();
            let to = |x: f32| (x.clamp(0.0, 1.0) * 65535.0).round() as u16;
            attrs.insert(pango::AttrColor::new_foreground(to(c.red()), to(c.green()), to(c.blue())));
            label.set_attributes(Some(&attrs));
        }
        None => label.set_attributes(None),
    }
}

struct Row {
    root: gtk::Box,
    chevron: gtk::Image,
    key: gtk::Label,
    colon: gtk::Label,
    size: gtk::Label,
    value: gtk::Label,
    path: RefCell<String>,
    copyable: Cell<bool>,
}

/// 可折叠的 JSON 树。
pub struct JsonTree {
    pub root: gtk::ScrolledWindow,
    list: gtk::ListView,
    store: gio::ListStore,
    value: RefCell<Value>,
    expand_depth: Cell<usize>,
    toggled: RefCell<HashSet<String>>,
    limits: RefCell<HashMap<String, usize>>,
    /// 根是数组时，数组里各个对象（文档）的字段顺序（serde_json 的对象按键排序，结果列的顺序由这里还原）
    root_order: RefCell<Vec<String>>,
    rows: RefCell<Vec<Rc<Row>>>,
    me: RefCell<Weak<JsonTree>>,
}

impl JsonTree {
    /// `expand_depth`：默认展开到第几层（0 = 全部折叠，1 = 展开根的下一层……）。
    pub fn new(value: Value, expand_depth: usize) -> Rc<Self> {
        super::style::ensure();
        let store = gio::ListStore::new::<JsonLine>();
        let sel = gtk::NoSelection::new(Some(store.clone()));
        let factory = gtk::SignalListItemFactory::new();
        let list = gtk::ListView::new(Some(sel), Some(factory.clone()));
        list.add_css_class("lemi-jsontree");
        list.set_single_click_activate(true);
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&list));
        sw.set_vexpand(true);
        sw.set_hexpand(true);
        let t = Rc::new(JsonTree {
            root: sw,
            list: list.clone(),
            store,
            value: RefCell::new(value),
            expand_depth: Cell::new(expand_depth),
            toggled: RefCell::new(HashSet::new()),
            limits: RefCell::new(HashMap::new()),
            root_order: RefCell::new(Vec::new()),
            rows: RefCell::new(Vec::new()),
            me: RefCell::new(Weak::new()),
        });
        t.me.replace(Rc::downgrade(&t));
        t.setup_factory(&factory);
        t.install_actions();
        {
            let w = Rc::downgrade(&t);
            list.connect_activate(move |_, pos| {
                let Some(t) = w.upgrade() else { return };
                // 激活回调里不改模型（列表正在处理事件），放到空闲时做
                glib::idle_add_local_once(move || t.toggle_at(pos));
            });
        }
        {
            // 深浅色切换：重新绑定所有行（颜色取颜色表）
            let w = Rc::downgrade(&t);
            crate::app::theme::on_change(move || {
                let Some(t) = w.upgrade() else { return false };
                let n = t.store.n_items();
                t.store.items_changed(0, n, n);
                true
            });
        }
        t.rebuild();
        t
    }

    /// 根是文档数组时各篇文档的字段顺序（例如结果列的顺序）。
    pub fn set_root_order(&self, order: Vec<String>) {
        self.root_order.replace(order);
        self.rebuild();
    }

    /// 换一个值（展开状态清空）。
    pub fn set_value(&self, v: Value) {
        self.value.replace(v);
        self.toggled.borrow_mut().clear();
        self.limits.borrow_mut().clear();
        self.rebuild();
    }

    #[allow(dead_code)] // 给驱动负责人的页面用
    pub fn set_expand_depth(&self, d: usize) {
        self.expand_depth.set(d);
        self.toggled.borrow_mut().clear();
        self.rebuild();
    }

    /// 当前显示的行数。
    #[allow(dead_code)] // 给驱动负责人的页面用
    pub fn line_count(&self) -> u32 {
        self.store.n_items()
    }

    /// 切换某个路径（JSON Pointer）的展开状态（自测用）。
    pub fn toggle_path(&self, path: &str) {
        {
            let mut t = self.toggled.borrow_mut();
            if !t.remove(path) {
                t.insert(path.to_string());
            }
        }
        self.rebuild();
    }

    fn is_open(&self, path: &str, depth: usize) -> bool {
        let def = depth < self.expand_depth.get();
        if self.toggled.borrow().contains(path) {
            !def
        } else {
            def
        }
    }

    fn build(&self) -> Vec<LineData> {
        let root = self.value.borrow();
        let mut out = Vec::new();
        let k = kind_of(&root);
        if k == "object" || k == "array" {
            self.walk(&root, "", 0, &mut out);
        } else {
            out.push(LineData { path: String::new(), kind: k, text: scalar(&root, 100_000), root: true, ..Default::default() });
        }
        out
    }

    fn walk(&self, v: &Value, path: &str, depth: usize, out: &mut Vec<LineData>) {
        let root_is_array = self.value.borrow().is_array();
        let order = if depth == 1 && root_is_array { self.root_order.borrow().clone() } else { Vec::new() };
        let entries: Vec<(String, &Value, bool)> = match v {
            Value::Array(a) => a.iter().enumerate().map(|(i, x)| (i.to_string(), x, true)).collect(),
            Value::Object(o) => ordered(o, &order).into_iter().map(|(k, x)| (k.clone(), x, false)).collect(),
            _ => Vec::new(),
        };
        let limit = self.limits.borrow().get(path).copied().unwrap_or(PAGE);
        for (k, x, index) in entries.iter().take(limit) {
            let p = format!("{path}/{}", k.replace('~', "~0").replace('/', "~1"));
            let kind = kind_of(x);
            if kind == "object" || kind == "array" {
                let size = match x {
                    Value::Array(a) => a.len(),
                    Value::Object(o) => o.len(),
                    _ => 0,
                };
                let open = size > 0 && self.is_open(&p, depth);
                // 根数组里的文档按字段顺序预览
                let pv = if open {
                    String::new()
                } else if depth == 0 && root_is_array {
                    preview_ordered(x, 110, &self.root_order.borrow())
                } else {
                    preview(x, 110)
                };
                out.push(LineData { path: p.clone(), depth, key: k.clone(), index: *index, kind, size, open, preview: pv, ..Default::default() });
                if open {
                    self.walk(x, &p, depth + 1, out);
                }
            } else {
                out.push(LineData { path: p, depth, key: k.clone(), index: *index, kind, text: scalar(x, 300), ..Default::default() });
            }
        }
        if entries.len() > limit {
            out.push(LineData { path: format!("{path}#more"), depth, more: entries.len() - limit, parent: path.to_string(), ..Default::default() });
        }
    }

    /// 重新展平；只替换变了的一段（前后相同的行不动），展开 / 收起时列表不跳回顶部。
    fn rebuild(&self) {
        let new = self.build();
        let n = self.store.n_items() as usize;
        let old: Vec<LineData> = (0..n).filter_map(|i| self.store.item(i as u32).and_downcast::<JsonLine>()).map(|l| l.data()).collect();
        let mut start = 0;
        while start < old.len() && start < new.len() && old[start] == new[start] {
            start += 1;
        }
        let (mut eo, mut en) = (old.len(), new.len());
        while eo > start && en > start && old[eo - 1] == new[en - 1] {
            eo -= 1;
            en -= 1;
        }
        let add: Vec<glib::Object> = new[start..en].iter().map(|d| JsonLine::new(d.clone()).upcast()).collect();
        self.store.splice(start as u32, (eo - start) as u32, &add);
    }

    fn toggle_at(&self, pos: u32) {
        let Some(l) = self.store.item(pos).and_downcast::<JsonLine>() else { return };
        let d = l.data();
        if d.more > 0 {
            let cur = self.limits.borrow().get(&d.parent).copied().unwrap_or(PAGE);
            self.limits.borrow_mut().insert(d.parent.clone(), cur + PAGE * 5);
            self.rebuild();
            return;
        }
        if d.size == 0 {
            return;
        }
        {
            let mut t = self.toggled.borrow_mut();
            if !t.remove(&d.path) {
                t.insert(d.path.clone());
            }
        }
        self.rebuild();
    }

    fn setup_factory(self: &Rc<Self>, factory: &gtk::SignalListItemFactory) {
        let w = Rc::downgrade(self);
        factory.connect_setup(move |_, obj| {
            let Some(t) = w.upgrade() else { return };
            let li = obj.downcast_ref::<gtk::ListItem>().expect("ListItem");
            let row = t.make_row();
            li.set_child(Some(&row.root));
            t.rows.borrow_mut().push(row);
        });
        let w = Rc::downgrade(self);
        factory.connect_bind(move |_, obj| {
            let Some(t) = w.upgrade() else { return };
            let li = obj.downcast_ref::<gtk::ListItem>().expect("ListItem");
            let Some(line) = li.item().and_downcast::<JsonLine>() else { return };
            let Some(child) = li.child() else { return };
            let row = t.rows.borrow().iter().find(|r| r.root.upcast_ref::<gtk::Widget>() == &child).cloned();
            if let Some(row) = row {
                fill(&row, &line.data());
            }
        });
        let w = Rc::downgrade(self);
        factory.connect_teardown(move |_, obj| {
            let Some(t) = w.upgrade() else { return };
            let li = obj.downcast_ref::<gtk::ListItem>().expect("ListItem");
            if let Some(child) = li.child() {
                t.rows.borrow_mut().retain(|r| r.root.upcast_ref::<gtk::Widget>() != &child);
            }
        });
    }

    fn make_row(self: &Rc<Self>) -> Rc<Row> {
        let root = util::hbox(6);
        root.set_margin_end(12);
        let chevron = icons::image("chevron-right", 12);
        chevron.add_css_class("lemi-muted");
        let key = gtk::Label::new(None);
        key.set_xalign(0.0);
        key.add_css_class("lemi-mono");
        let colon = gtk::Label::new(Some(":"));
        colon.add_css_class("lemi-muted");
        let size = gtk::Label::new(None);
        size.add_css_class("lemi-json-size");
        size.add_css_class("lemi-mono");
        let value = gtk::Label::new(None);
        value.set_xalign(0.0);
        value.add_css_class("lemi-mono");
        value.set_single_line_mode(true);
        value.set_ellipsize(pango::EllipsizeMode::End);
        value.set_hexpand(true);
        root.append(&chevron);
        // 键与冒号之间不留空
        let kb = util::hbox(0);
        kb.append(&key);
        kb.append(&colon);
        root.append(&kb);
        root.append(&size);
        root.append(&value);
        let row = Rc::new(Row { root, chevron, key, colon, size, value, path: RefCell::new(String::new()), copyable: Cell::new(false) });
        let click = gtk::GestureClick::new();
        click.set_button(gdk::BUTTON_SECONDARY);
        {
            let w = Rc::downgrade(self);
            let r = Rc::downgrade(&row);
            click.connect_pressed(move |_, _, x, y| {
                let (Some(t), Some(row)) = (w.upgrade(), r.upgrade()) else { return };
                if row.copyable.get() {
                    t.popup_menu(&row, x, y);
                }
            });
        }
        row.root.add_controller(click);
        row
    }

    fn install_actions(self: &Rc<Self>) {
        let group = gio::SimpleActionGroup::new();
        let copy = gio::SimpleAction::new("copy", Some(glib::VariantTy::STRING));
        let w = Rc::downgrade(self);
        copy.connect_activate(move |_, p| {
            let (Some(t), Some(path)) = (w.upgrade(), p.and_then(|v| v.get::<String>())) else { return };
            let text = {
                let root = t.value.borrow();
                match root.pointer(&path) {
                    Some(Value::String(s)) => s.clone(),
                    Some(v @ (Value::Object(_) | Value::Array(_))) => serde_json::to_string_pretty(v).unwrap_or_default(),
                    Some(v) => v.to_string(),
                    None => return,
                }
            };
            util::copy_text(&text);
            util::toast_info(&tr("common.copied"));
        });
        group.add_action(&copy);
        let copy_path = gio::SimpleAction::new("copy-path", Some(glib::VariantTy::STRING));
        copy_path.connect_activate(move |_, p| {
            let Some(path) = p.and_then(|v| v.get::<String>()) else { return };
            util::copy_text(&dot_path(&path));
            util::toast_info(&tr("common.copied"));
        });
        group.add_action(&copy_path);
        self.list.insert_action_group("json", Some(&group));
    }

    fn popup_menu(&self, row: &Rc<Row>, x: f64, y: f64) {
        let path = row.path.borrow().clone();
        let menu = gio::Menu::new();
        let it = gio::MenuItem::new(Some(&tr("common.copy")), None);
        it.set_action_and_target_value(Some("json.copy"), Some(&path.to_variant()));
        menu.append_item(&it);
        if !path.is_empty() {
            let it = gio::MenuItem::new(Some(&tr("linux.drivers.copyPath")), None);
            it.set_action_and_target_value(Some("json.copy-path"), Some(&path.to_variant()));
            menu.append_item(&it);
        }
        let pop = gtk::PopoverMenu::from_model(Some(&menu));
        pop.set_parent(&row.root);
        pop.set_has_arrow(false);
        pop.set_halign(gtk::Align::Start);
        pop.set_pointing_to(Some(&gdk::Rectangle::new(x as i32, y as i32, 1, 1)));
        pop.connect_closed(|p| {
            let p = p.clone();
            glib::idle_add_local_once(move || p.unparent());
        });
        pop.popup();
    }
}

/// 一行的内容。
fn fill(row: &Row, d: &LineData) {
    let z = crate::app::theme::zoom();
    row.path.replace(d.path.clone());
    row.copyable.set(d.more == 0);
    row.value.remove_css_class("lemi-json-more");
    row.value.remove_css_class("lemi-muted");
    set_color(&row.value, None);
    set_color(&row.key, None);
    if d.more > 0 {
        row.root.set_margin_start(((8 + d.depth * 16 + 18) as f64 * z) as i32);
        row.chevron.set_visible(false);
        row.key.set_visible(false);
        row.colon.set_visible(false);
        row.size.set_visible(false);
        row.value.set_visible(true);
        row.value.set_text(&trf!("common.showMore", n = d.more));
        row.value.add_css_class("lemi-json-more");
        return;
    }
    row.root.set_margin_start(((8 + d.depth * 16) as f64 * z) as i32);
    let container = d.kind == "object" || d.kind == "array";
    row.chevron.set_visible(true);
    row.chevron.set_opacity(if container && d.size > 0 { 1.0 } else { 0.0 });
    icons::set_image(&row.chevron, if d.open { "chevron-down" } else { "chevron-right" });
    row.key.set_visible(!d.root);
    row.colon.set_visible(!d.root);
    row.key.set_text(&d.key);
    if d.index {
        set_color(&row.key, Some(palette::color("text_secondary")));
    }
    if container {
        row.size.set_visible(true);
        row.size.set_text(&if d.kind == "array" { format!("[{}]", d.size) } else { format!("{{{}}}", d.size) });
        row.value.set_visible(!d.open);
        row.value.set_text(&d.preview);
        row.value.add_css_class("lemi-muted");
        return;
    }
    row.size.set_visible(false);
    row.value.set_visible(true);
    row.value.set_text(&d.text);
    let key = match d.kind {
        "string" => "syntax.string",
        "number" => "syntax.number",
        "ext" => "syntax.function",
        _ => "syntax.keyword",
    };
    set_color(&row.value, palette::try_color(key));
}

/// JSON 查看器：树（可折叠）/ 文本（格式化、只读、带着色）两种视图，可复制。
#[allow(dead_code)] // tools、tree 给驱动负责人的页面用
pub struct JsonView {
    pub root: gtk::Box,
    /// 工具栏左侧（视图切换之后）追加控件的位置
    pub tools: gtk::Box,
    value: RefCell<Value>,
    pub tree: Rc<JsonTree>,
    text: RefCell<Option<Rc<SqlEditor>>>,
    stack: gtk::Stack,
    seg: Rc<util::Segmented>,
}

impl JsonView {
    /// `initial`：tree 或 text；`expand_depth` 同 `JsonTree::new`。
    pub fn new(value: Value, initial: &str, expand_depth: usize) -> Rc<Self> {
        super::style::ensure();
        let root = util::vbox(0);
        let bar = util::hbox(8);
        bar.add_css_class("lemi-jsonbar");
        let mode = if initial == "text" { "text" } else { "tree" };
        let seg = util::Segmented::new(&[("tree", &tr("json.tree")), ("text", &tr("json.text"))], mode);
        bar.append(&seg.widget);
        let tools = util::hbox(6);
        bar.append(&tools);
        bar.append(&util::spacer());
        let copy = util::icon_button("copy", &tr("common.copy"));
        bar.append(&copy);
        root.append(&bar);
        let stack = gtk::Stack::new();
        stack.set_vexpand(true);
        stack.set_hexpand(true);
        let tree = JsonTree::new(value.clone(), expand_depth);
        stack.add_named(&tree.root, Some("tree"));
        root.append(&stack);
        let v = Rc::new(JsonView { root, tools, value: RefCell::new(value), tree, text: RefCell::new(None), stack, seg: seg.clone() });
        {
            let w = Rc::downgrade(&v);
            seg.connect_changed(move |m| {
                if let Some(v) = w.upgrade() {
                    v.show(m);
                }
            });
            let w = Rc::downgrade(&v);
            copy.connect_clicked(move |_| {
                if let Some(v) = w.upgrade() {
                    util::copy_text(&v.pretty());
                    util::toast_info(&tr("common.copied"));
                }
            });
        }
        v.show(mode);
        // 调用方持有返回的 Rc（控件里的回调只拿 Weak）
        v
    }

    /// 两空格缩进的 JSON 文本。
    pub fn pretty(&self) -> String {
        serde_json::to_string_pretty(&*self.value.borrow()).unwrap_or_default()
    }

    #[allow(dead_code)] // 给驱动负责人的页面用
    pub fn set_value(&self, v: Value) {
        self.value.replace(v.clone());
        self.tree.set_value(v);
        if let Some(ed) = self.text.borrow().as_ref() {
            ed.set_text(&self.pretty());
        }
    }

    /// 当前视图：tree / text。
    #[allow(dead_code)] // 给驱动负责人的页面用
    pub fn mode(&self) -> String {
        self.seg.value()
    }

    fn show(&self, mode: &str) {
        if mode == "text" && self.text.borrow().is_none() {
            let ed = SqlEditor::new("json", false);
            ed.set_text(&self.pretty());
            self.stack.add_named(&ed.root, Some("text"));
            self.text.replace(Some(ed));
        }
        self.stack.set_visible_child_name(if mode == "text" { "text" } else { "tree" });
    }
}

/// 在对话框里显示一个 JSON 值（整篇文档等）。
pub fn show_json_dialog(parent: Option<&gtk::Window>, title: &str, value: Value, expand_depth: usize) {
    let d = dialogs::Dialog::new(parent, title, 720);
    d.window.set_default_height(560);
    let view = JsonView::new(value, "tree", expand_depth);
    view.root.add_css_class("lemi-code-block");
    view.root.set_vexpand(true);
    d.content.append(&view.root);
    let close = d.add_button(&tr("common.close"), "close", "primary");
    d.set_default(&close);
    glib::spawn_future_local(async move {
        let _ = d.run().await;
        d.close();
        drop(view);
    });
}
