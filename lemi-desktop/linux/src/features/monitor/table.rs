//! 监控与账号页共用的只读表格：GtkColumnView（按需创建行，几千行也不卡），列按描述生成；
//! 点表头排序、文字筛选、右键或行尾「更多」按钮弹出行菜单、单元格可点（例如展开完整语句）、条形量表列；
//! 以及在它上面做的可搜索键值表（变量、全部状态值、编译选项）。

use std::cell::{Cell, RefCell};
use std::cmp::Ordering;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{gdk, gio, glib};
use serde_json::{json, Value};

use super::format;
use crate::app::theme;
use crate::core::{palette, tr};
use crate::trf;
use crate::widgets::util;

/// 行函数：由一行数据算出单元格的文字、提示、样式等。
pub type RowFn<T> = Rc<dyn Fn(&Value) -> T>;

/// 点单元格的回调。
pub type ClickFn = Rc<dyn Fn(&gtk::Widget, &gdk::Rectangle, &Value)>;

/// 行菜单的一项。危险操作放在菜单最后单独一节。
pub struct MenuItem {
    pub label: String,
    pub danger: bool,
    pub enabled: bool,
    pub run: Rc<dyn Fn()>,
}

impl MenuItem {
    pub fn new(label: &str, run: impl Fn() + 'static) -> Self {
        MenuItem { label: label.to_string(), danger: false, enabled: true, run: Rc::new(run) }
    }

    pub fn danger(mut self) -> Self {
        self.danger = true;
        self
    }

    pub fn enabled(mut self, on: bool) -> Self {
        self.enabled = on;
        self
    }
}

/// 在 `anchor` 上弹出菜单；`at` 为 anchor 坐标里的点（None 时指向整个控件）。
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
        a.set_enabled(it.enabled);
        let run = it.run.clone();
        // 菜单关闭后再执行（执行里可能弹对话框）
        a.connect_activate(move |_, _| {
            let run = run.clone();
            glib::idle_add_local_once(move || run());
        });
        group.add_action(&a);
        let target = if it.danger { &danger } else { &normal };
        target.append(Some(&it.label), Some(&format!("lemirow.{name}")));
    }
    let menu = gio::Menu::new();
    if normal.n_items() > 0 {
        menu.append_section(None, &normal);
    }
    if danger.n_items() > 0 {
        menu.append_section(None, &danger);
    }
    anchor.insert_action_group("lemirow", Some(&group));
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

/// 一列的描述。
pub struct Column {
    pub title: String,
    /// 固定宽度（按字符数估算像素；0 = 按内容）
    pub chars: i32,
    pub expand: bool,
    pub numeric: bool,
    pub mono: bool,
    pub text: RowFn<String>,
    pub tip: Option<RowFn<String>>,
    /// 动态样式类（空格分隔，例如 "lemi-danger lemi-bold"）
    pub style: Option<RowFn<&'static str>>,
    pub sort: Option<Rc<dyn Fn(&Value, &Value) -> Ordering>>,
    /// 条形量表（0~1），有它时这一列画条形而不是文字
    pub meter: Option<RowFn<f64>>,
    /// 点单元格：参数为弹出框的锚点（表格本身，刷新时不会被回收）与单元格在其中的位置
    pub click: Option<ClickFn>,
}

impl Column {
    pub fn new(title: &str, chars: i32, text: impl Fn(&Value) -> String + 'static) -> Self {
        Column { title: title.to_string(), chars, expand: false, numeric: false, mono: false, text: Rc::new(text), tip: None, style: None, sort: None, meter: None, click: None }
    }

    /// 取对象里某个键的文字（空为「—」），按文字排序。
    pub fn key(title: &str, chars: i32, key: &str) -> Self {
        let k = key.to_string();
        let k2 = key.to_string();
        Column::new(title, chars, move |r| {
            let t = r.get(&k).map(format::text).unwrap_or_default();
            if t.is_empty() {
                "—".into()
            } else {
                t
            }
        })
        .sort_text(move |r| r.get(&k2).map(format::text).unwrap_or_default())
    }

    pub fn mono(mut self) -> Self {
        self.mono = true;
        self
    }

    pub fn numeric(mut self) -> Self {
        self.numeric = true;
        self
    }

    pub fn expand(mut self) -> Self {
        self.expand = true;
        self
    }

    pub fn tip(mut self, f: impl Fn(&Value) -> String + 'static) -> Self {
        self.tip = Some(Rc::new(f));
        self
    }

    /// 提示与单元格文字相同（长文字省略时悬停可看全）。
    pub fn tip_text(mut self) -> Self {
        let t = self.text.clone();
        self.tip = Some(Rc::new(move |r| t(r)));
        self
    }

    pub fn style(mut self, f: impl Fn(&Value) -> &'static str + 'static) -> Self {
        self.style = Some(Rc::new(f));
        self
    }

    pub fn sort_num(mut self, f: impl Fn(&Value) -> f64 + 'static) -> Self {
        self.sort = Some(Rc::new(move |a, b| f(a).partial_cmp(&f(b)).unwrap_or(Ordering::Equal)));
        self
    }

    pub fn sort_text(mut self, f: impl Fn(&Value) -> String + 'static) -> Self {
        self.sort = Some(Rc::new(move |a, b| f(a).to_lowercase().cmp(&f(b).to_lowercase())));
        self
    }

    pub fn meter(mut self, f: impl Fn(&Value) -> f64 + 'static) -> Self {
        self.meter = Some(Rc::new(f));
        self
    }

    pub fn click(mut self, f: impl Fn(&gtk::Widget, &gdk::Rectangle, &Value) + 'static) -> Self {
        self.click = Some(Rc::new(f));
        self
    }
}

/// 动态样式里可能出现的类（重新绑定时先全部去掉）。
const DYN_CLASSES: [&str; 6] = ["lemi-warning", "lemi-danger", "lemi-success", "lemi-bold", "lemi-muted", "lemi-accent"];

type MenuFn = Rc<dyn Fn(&Value) -> Vec<MenuItem>>;
type MatchFn = Rc<dyn Fn(&Value) -> bool>;

pub struct DataTable {
    /// 表格外层（带边框的滚动区，上面叠加空状态文字）
    pub root: gtk::Overlay,
    pub view: gtk::ColumnView,
    scroll: gtk::ScrolledWindow,
    store: gio::ListStore,
    filter: gtk::CustomFilter,
    filtered: gtk::FilterListModel,
    matcher: Rc<RefCell<Option<MatchFn>>>,
    menu: Rc<RefCell<Option<MenuFn>>>,
    columns: RefCell<Vec<gtk::ColumnViewColumn>>,
    /// 行尾「更多」按钮列（有行菜单且没有关掉按钮时才有）
    menu_col: RefCell<Option<gtk::ColumnViewColumn>>,
    menu_button: Cell<bool>,
    empty: gtk::Label,
    empty_text: RefCell<String>,
    char_w: Cell<f64>,
}

fn row_of(obj: &glib::Object) -> Option<Rc<Value>> {
    obj.downcast_ref::<glib::BoxedAnyObject>().and_then(|b| b.try_borrow::<Rc<Value>>().ok().map(|r| r.clone()))
}

fn item_row(item: &gtk::ListItem) -> Option<Rc<Value>> {
    item.item().as_ref().and_then(row_of)
}

impl DataTable {
    pub fn new(columns: Vec<Column>) -> Rc<Self> {
        let store = gio::ListStore::new::<glib::BoxedAnyObject>();
        let matcher: Rc<RefCell<Option<MatchFn>>> = Rc::new(RefCell::new(None));
        let m2 = matcher.clone();
        let filter = gtk::CustomFilter::new(move |obj| {
            let Some(row) = row_of(obj) else { return true };
            match m2.borrow().as_ref() {
                Some(f) => f(&row),
                None => true,
            }
        });
        let filtered = gtk::FilterListModel::new(Some(store.clone()), Some(filter.clone()));
        let view = gtk::ColumnView::new(None::<gtk::SingleSelection>);
        let sorted = gtk::SortListModel::new(Some(filtered.clone()), view.sorter());
        let sel = gtk::SingleSelection::new(Some(sorted));
        sel.set_autoselect(false);
        sel.set_can_unselect(true);
        view.set_model(Some(&sel));
        view.add_css_class("data-table");
        view.set_show_row_separators(true);
        view.set_reorderable(false);
        let scroll = gtk::ScrolledWindow::new();
        scroll.set_child(Some(&view));
        scroll.set_has_frame(true);
        scroll.set_vexpand(true);
        scroll.set_hexpand(true);
        let root = gtk::Overlay::new();
        root.set_child(Some(&scroll));
        let empty = util::muted_line("");
        empty.set_halign(gtk::Align::Center);
        empty.set_valign(gtk::Align::Center);
        empty.set_margin_top(28);
        empty.set_visible(false);
        empty.set_can_target(false);
        root.add_overlay(&empty);
        let t = Rc::new(DataTable {
            root,
            view,
            scroll,
            store,
            filter,
            filtered,
            matcher,
            menu: Rc::new(RefCell::new(None)),
            columns: RefCell::new(Vec::new()),
            menu_col: RefCell::new(None),
            menu_button: Cell::new(true),
            empty,
            empty_text: RefCell::new(String::new()),
            char_w: Cell::new(0.0),
        });
        t.set_columns(columns);
        t
    }

    /// 平均字符宽度（按当前字体量，换算列宽）。
    fn char_width(&self) -> f64 {
        if self.char_w.get() <= 0.0 {
            let l = self.view.create_pango_layout(Some("0123456789abcdefghij"));
            let w = l.pixel_size().0 as f64 / 20.0;
            self.char_w.set(if w > 0.0 { w } else { 7.5 });
        }
        self.char_w.get()
    }

    /// 换一套列（通用监控的表格按返回的列生成）。
    pub fn set_columns(self: &Rc<Self>, columns: Vec<Column>) {
        for c in self.columns.borrow_mut().drain(..) {
            self.view.remove_column(&c);
        }
        if let Some(c) = self.menu_col.borrow_mut().take() {
            self.view.remove_column(&c);
        }
        let cw = self.char_width();
        let mut cols = Vec::new();
        for c in columns {
            let col = self.make_column(c, cw);
            self.view.append_column(&col);
            cols.push(col);
        }
        self.columns.replace(cols);
        self.sync_menu_column();
    }

    /// 有行菜单时最后一列放「更多」按钮（隐藏的列在 GTK 4.6 里仍占宽度，所以按需增删而不是隐藏）。
    fn sync_menu_column(self: &Rc<Self>) {
        let want = self.menu.borrow().is_some() && self.menu_button.get();
        let has = self.menu_col.borrow().is_some();
        if want && !has {
            let c = self.make_menu_column();
            self.view.append_column(&c);
            self.menu_col.replace(Some(c));
        } else if !want && has {
            if let Some(c) = self.menu_col.borrow_mut().take() {
                self.view.remove_column(&c);
            }
        }
    }

    /// 不要行尾的「更多」按钮（菜单只在右键时弹出，行更紧凑）。
    pub fn set_menu_button(self: &Rc<Self>, on: bool) {
        self.menu_button.set(on);
        self.sync_menu_column();
    }

    fn make_column(self: &Rc<Self>, c: Column, cw: f64) -> gtk::ColumnViewColumn {
        let factory = gtk::SignalListItemFactory::new();
        let numeric = c.numeric;
        let mono = c.mono;
        let is_meter = c.meter.is_some();
        let chars = c.chars;
        let click = c.click.clone();
        let menu = self.menu.clone();
        let anchor = self.root.downgrade();
        factory.connect_setup(move |_, obj| {
            let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
            let child: gtk::Widget = if is_meter {
                let area = gtk::DrawingArea::new();
                area.set_content_height(6);
                area.set_valign(gtk::Align::Center);
                area.set_hexpand(true);
                area.set_draw_func(|a, cr, w, h| draw_meter(a, cr, w, h));
                area.upcast()
            } else {
                let l = gtk::Label::new(None);
                l.set_xalign(if numeric { 1.0 } else { 0.0 });
                l.set_ellipsize(gtk::pango::EllipsizeMode::End);
                l.set_single_line_mode(true);
                if numeric {
                    l.add_css_class("numeric");
                }
                if mono {
                    l.add_css_class("lemi-mono");
                }
                if chars > 0 {
                    l.set_max_width_chars(chars);
                } else {
                    l.set_max_width_chars(48);
                }
                l.upcast()
            };
            // 右键弹出行菜单
            let rc = gtk::GestureClick::new();
            rc.set_button(3);
            {
                let w = item.downgrade();
                let menu = menu.clone();
                let anchor = anchor.clone();
                rc.connect_pressed(move |g, _, x, y| {
                    let (Some(item), Some(f), Some(root)) = (w.upgrade(), menu.borrow().clone(), anchor.upgrade()) else { return };
                    let Some(row) = item_row(&item) else { return };
                    let Some(widget) = g.widget() else { return };
                    // 弹出框挂在表格上（单元格控件刷新时会被回收复用）
                    let (rx, ry) = widget.translate_coordinates(&root, x, y).unwrap_or((x, y));
                    popup_menu(root.upcast_ref(), Some((rx, ry)), f(&row));
                });
            }
            child.add_controller(rc);
            if let Some(cf) = click.clone() {
                let g = gtk::GestureClick::new();
                g.set_button(1);
                let w = item.downgrade();
                let anchor = anchor.clone();
                g.connect_released(move |g, n, _, _| {
                    if n != 1 {
                        return;
                    }
                    let (Some(item), Some(root)) = (w.upgrade(), anchor.upgrade()) else { return };
                    let Some(row) = item_row(&item) else { return };
                    let Some(widget) = g.widget() else { return };
                    cf(root.upcast_ref(), &bounds_in(&widget, root.upcast_ref()), &row);
                });
                child.add_controller(g);
                child.set_cursor_from_name(Some("pointer"));
            }
            item.set_child(Some(&child));
        });
        let text = c.text.clone();
        let tip = c.tip.clone();
        let style = c.style.clone();
        let meter = c.meter.clone();
        factory.connect_bind(move |_, obj| {
            let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
            let Some(row) = item_row(item) else { return };
            let Some(child) = item.child() else { return };
            if let Some(m) = &meter {
                let f = m(&row).clamp(0.0, 1.0);
                child.set_widget_name(&format!("{f}"));
                child.set_tooltip_text(Some(&format!("{:.1}%", f * 100.0)));
                child.queue_draw();
                return;
            }
            let Some(l) = child.downcast_ref::<gtk::Label>() else { return };
            l.set_text(&text(&row));
            let t = tip.as_ref().map(|f| f(&row)).unwrap_or_default();
            l.set_tooltip_text(if t.is_empty() { None } else { Some(t.as_str()) });
            for cls in DYN_CLASSES {
                l.remove_css_class(cls);
            }
            if let Some(s) = &style {
                for cls in s(&row).split_whitespace() {
                    l.add_css_class(cls);
                }
            }
        });
        let col = gtk::ColumnViewColumn::new(Some(&c.title), Some(factory));
        col.set_resizable(true);
        // 固定宽度 + 占满：以固定宽度为下限，有富余时再加宽
        if c.chars > 0 {
            col.set_fixed_width((c.chars as f64 * cw + 14.0).round() as i32);
        }
        if c.expand {
            col.set_expand(true);
        }
        if let Some(s) = c.sort {
            let sorter = gtk::CustomSorter::new(move |a, b| {
                let (Some(a), Some(b)) = (row_of(a), row_of(b)) else { return gtk::Ordering::Equal };
                s(&a, &b).into()
            });
            col.set_sorter(Some(&sorter));
        }
        col
    }

    fn make_menu_column(self: &Rc<Self>) -> gtk::ColumnViewColumn {
        let factory = gtk::SignalListItemFactory::new();
        let menu = self.menu.clone();
        let anchor = self.root.downgrade();
        factory.connect_setup(move |_, obj| {
            let Some(item) = obj.downcast_ref::<gtk::ListItem>() else { return };
            let b = util::icon_button("more", &tr("common.more"));
            b.add_css_class("lemi-row-more");
            b.set_halign(gtk::Align::End);
            let w = item.downgrade();
            let menu = menu.clone();
            let anchor = anchor.clone();
            b.connect_clicked(move |b| {
                let (Some(item), Some(f), Some(root)) = (w.upgrade(), menu.borrow().clone(), anchor.upgrade()) else { return };
                let Some(row) = item_row(&item) else { return };
                let r = bounds_in(b.upcast_ref(), root.upcast_ref());
                popup_menu(root.upcast_ref(), Some(((r.x() + r.width() / 2) as f64, (r.y() + r.height()) as f64)), f(&row));
            });
            item.set_child(Some(&b));
        });
        let col = gtk::ColumnViewColumn::new(None, Some(factory));
        col.set_fixed_width(36);
        col
    }

    /// 行菜单（None 为没有菜单）。
    pub fn set_menu(self: &Rc<Self>, f: Option<MenuFn>) {
        self.menu.replace(f);
        self.sync_menu_column();
    }

    /// 换全部数据（一次 splice，排序与筛选条件保留）。
    pub fn set_rows(&self, rows: Vec<Value>) {
        let objs: Vec<glib::BoxedAnyObject> = rows.into_iter().map(|r| glib::BoxedAnyObject::new(Rc::new(r))).collect();
        self.store.splice(0, self.store.n_items(), &objs);
        self.update_empty();
    }

    /// 筛选条件（None 为全部显示）；条件里用到的外部状态变了时调 `refilter`。
    pub fn set_match(&self, f: Option<MatchFn>) {
        self.matcher.replace(f);
        self.refilter();
    }

    pub fn refilter(&self) {
        self.filter.changed(gtk::FilterChange::Different);
        self.update_empty();
    }

    pub fn total(&self) -> u32 {
        self.store.n_items()
    }

    pub fn visible_count(&self) -> u32 {
        self.filtered.n_items()
    }

    /// 没有行时在表格中间显示的文字。
    pub fn set_empty_text(&self, text: &str) {
        self.empty_text.replace(text.to_string());
        self.update_empty();
    }

    fn update_empty(&self) {
        let t = self.empty_text.borrow();
        self.empty.set_text(&t);
        self.empty.set_visible(!t.is_empty() && self.filtered.n_items() == 0);
    }

    /// 按第 `index` 列排序。
    pub fn sort_by(&self, index: usize, desc: bool) {
        if let Some(c) = self.columns.borrow().get(index) {
            self.view.sort_by_column(Some(c), if desc { gtk::SortType::Descending } else { gtk::SortType::Ascending });
        }
    }

    /// 固定高度（放在可滚动页面里时）；0 为填满。
    pub fn set_height(&self, h: i32) {
        if h > 0 {
            self.scroll.set_vexpand(false);
            self.scroll.set_min_content_height(h);
            self.scroll.set_max_content_height(h);
            self.root.set_vexpand(false);
        } else {
            self.scroll.set_vexpand(true);
            self.root.set_vexpand(true);
        }
    }
}

/// 条形量表：底轨 + 按比例的实心条（比例存在控件名里，绑定时写入）。
pub fn draw_meter(a: &gtk::DrawingArea, cr: &gtk::cairo::Context, w: i32, h: i32) {
    let f: f64 = a.widget_name().parse().unwrap_or(0.0);
    let (w, h) = (w as f64, h as f64);
    let r = h / 2.0;
    let c = palette::color("info");
    let track = palette::with_alpha(&c, 0.16);
    crate::core::icons::rounded_rect(cr, 0.0, 0.0, w, h, r);
    cr.set_source_rgba(track.red() as f64, track.green() as f64, track.blue() as f64, track.alpha() as f64);
    let _ = cr.fill();
    let bw = (w * f).max(if f > 0.0 { h } else { 0.0 }).min(w);
    if bw > 0.0 {
        crate::core::icons::rounded_rect(cr, 0.0, 0.0, bw, h, r);
        cr.set_source_rgba(c.red() as f64, c.green() as f64, c.blue() as f64, c.alpha() as f64);
        let _ = cr.fill();
    }
}

/// 控件在 `root` 坐标系里的位置。
fn bounds_in(w: &gtk::Widget, root: &gtk::Widget) -> gdk::Rectangle {
    match w.compute_bounds(root) {
        Some(b) => gdk::Rectangle::new(b.x() as i32, b.y() as i32, (b.width() as i32).max(1), (b.height() as i32).max(1)),
        None => gdk::Rectangle::new(0, 0, 1, 1),
    }
}

/// 只读的大段文字（完整语句）弹出框：等宽、可选中，带复制按钮。`at` 为它指向的位置（anchor 坐标）。
pub fn text_popover(anchor: &gtk::Widget, at: Option<&gdk::Rectangle>, text: &str) {
    let pop = gtk::Popover::new();
    let bx = util::vbox(6);
    util::margin(&bx, 4);
    let tv = gtk::TextView::new();
    tv.set_editable(false);
    tv.set_cursor_visible(false);
    tv.set_monospace(true);
    tv.set_wrap_mode(gtk::WrapMode::WordChar);
    tv.buffer().set_text(text);
    tv.set_top_margin(4);
    tv.set_bottom_margin(4);
    tv.set_left_margin(6);
    tv.set_right_margin(6);
    let sw = gtk::ScrolledWindow::new();
    sw.set_child(Some(&tv));
    sw.set_hscrollbar_policy(gtk::PolicyType::Never);
    sw.set_min_content_width(520);
    let lines = text.lines().count().max(text.chars().count() / 70 + 1).clamp(2, 14) as i32;
    sw.set_min_content_height(lines * 18 + 10);
    sw.set_has_frame(true);
    bx.append(&sw);
    let row = util::hbox(6);
    row.append(&util::spacer());
    let copy = util::button(Some("copy"), &tr("common.copy"));
    copy.add_css_class("flat");
    let t = text.to_string();
    let p2 = pop.downgrade();
    copy.connect_clicked(move |_| {
        util::copy_text(&t);
        util::toast_info(&tr("common.copied"));
        if let Some(p) = p2.upgrade() {
            p.popdown();
        }
    });
    row.append(&copy);
    bx.append(&row);
    pop.set_child(Some(&bx));
    pop.set_parent(anchor);
    if let Some(r) = at {
        pop.set_pointing_to(Some(r));
    }
    pop.set_position(gtk::PositionType::Bottom);
    pop.connect_closed(|p| {
        let p = p.clone();
        glib::idle_add_local_once(move || p.unparent());
    });
    pop.popup();
}

// ---------- 可搜索的键值表 ----------

pub struct KvTable {
    pub root: gtk::Box,
    /// 搜索栏右侧的工具位（更新时间、刷新按钮）
    pub tools: gtk::Box,
    pub table: Rc<DataTable>,
    count: gtk::Label,
    query: Rc<RefCell<String>>,
}

impl KvTable {
    pub fn new(placeholder: &str) -> Rc<Self> {
        let root = util::vbox(8);
        let bar = util::hbox(8);
        let search = gtk::SearchEntry::new();
        search.set_placeholder_text(Some(if placeholder.is_empty() { tr("common.search") } else { placeholder.to_string() }.as_str()));
        search.set_width_chars(32);
        bar.append(&search);
        let count = util::muted_line("");
        count.add_css_class("numeric");
        bar.append(&count);
        bar.append(&util::spacer());
        let tools = util::hbox(6);
        bar.append(&tools);
        root.append(&bar);
        let name_col = Column::new(&tr("common.name"), 34, |r| format::text(r.get("k").unwrap_or(&Value::Null)))
            .mono()
            .style(|_| "lemi-muted")
            .tip_text()
            .sort_text(|r| format::text(r.get("k").unwrap_or(&Value::Null)));
        let value_col = Column::new(&tr("client.monitor.value"), 0, |r| {
            let v = format::text(r.get("v").unwrap_or(&Value::Null));
            if v.is_empty() {
                "—".into()
            } else {
                v.replace('\n', " ")
            }
        })
        .mono()
        .expand()
        .tip(|r| {
            let v = format::text(r.get("v").unwrap_or(&Value::Null));
            if v.chars().count() > 40 {
                v
            } else {
                String::new()
            }
        });
        let table = DataTable::new(vec![name_col, value_col]);
        table.set_menu_button(false);
        table.set_empty_text(&tr("common.empty"));
        table.set_menu(Some(Rc::new(|r: &Value| {
            let k = format::text(r.get("k").unwrap_or(&Value::Null));
            let v = format::text(r.get("v").unwrap_or(&Value::Null));
            vec![
                MenuItem::new(&tr("linux.monitor.copyValue"), move || {
                    util::copy_text(&v);
                    util::toast_info(&tr("common.copied"));
                }),
                MenuItem::new(&tr("linux.monitor.copyName"), move || {
                    util::copy_text(&k);
                    util::toast_info(&tr("common.copied"));
                }),
            ]
        })));
        root.append(&table.root);
        let query = Rc::new(RefCell::new(String::new()));
        let q2 = query.clone();
        table.set_match(Some(Rc::new(move |r: &Value| {
            let q = q2.borrow();
            if q.is_empty() {
                return true;
            }
            format::text(r.get("k").unwrap_or(&Value::Null)).to_lowercase().contains(q.as_str()) || format::text(r.get("v").unwrap_or(&Value::Null)).to_lowercase().contains(q.as_str())
        })));
        table.sort_by(0, false);
        let kv = Rc::new(KvTable { root, tools, table, count, query });
        let w = Rc::downgrade(&kv);
        search.connect_search_changed(move |e| {
            if let Some(kv) = w.upgrade() {
                kv.query.replace(e.text().trim().to_lowercase());
                kv.table.refilter();
                kv.update_count();
            }
        });
        kv
    }

    /// 换数据（键值对象）。
    pub fn set_data(&self, data: &serde_json::Map<String, Value>) {
        let rows: Vec<Value> = data.iter().map(|(k, v)| json!({"k": k, "v": v})).collect();
        self.table.set_empty_text(&if rows.is_empty() { tr("common.empty") } else { tr("monitor.noMatch") });
        self.table.set_rows(rows);
        self.update_count();
    }

    fn update_count(&self) {
        let total = self.table.total();
        let shown = self.table.visible_count();
        self.count.set_text(&if self.query.borrow().is_empty() { format!("{total}") } else { format!("{shown} / {total}") });
    }

    pub fn total(&self) -> u32 {
        self.table.total()
    }
}

/// 表格上方的提示行（共几项、合计多少）。
pub fn count_line() -> gtk::Label {
    let l = util::muted_line("");
    l.add_css_class("lemi-small");
    l.add_css_class("numeric");
    l
}

/// 主题变化时重画量表（DrawingArea 的颜色取自颜色表）。
pub fn redraw_on_theme(w: &impl IsA<gtk::Widget>) {
    let weak = w.as_ref().downgrade();
    theme::on_change(move || {
        let Some(w) = weak.upgrade() else { return false };
        w.queue_draw();
        true
    });
}

/// 「n 行（共 m 行）」之类的计数文字。
pub fn row_count(n: u32, total: u32) -> String {
    trf!("monitor.rowCount", n = n, total = total)
}
