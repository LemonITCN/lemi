//! 自绘数据表格（GtkWidget 子类 + GtkSnapshot）：行列双向虚拟化，只画可见的单元格；文字用 Pango 布局缓存，
//! 滚动时只为新露出的单元格排版。实现 GtkScrollable，放进 GtkScrolledWindow 就有原生滚动条与惯性滚动。
//!
//! 交互对标 spec §9.1：单击 / 拖动框选 / Shift 扩展 / Ctrl 多选；方向键、Tab、Home/End、PageUp/PageDown；
//! 直接打字、F2、回车、双击开始编辑，Esc 取消；Delete 置空；Ctrl+Z 撤销；Ctrl+A 全选；列宽拖动、双击边线自适应；
//! 表头排序；冻结列；转置（行列互换显示）。中文输入法：表格自己挂 IM 上下文，组字中的文字画在当前单元格里，
//! 提交后开始编辑；编辑框是真正的 GtkEntry，输入法在里面照常工作。
//!
//! 复制、粘贴、右键菜单、值面板这些要调用核心的操作由外层 `DataGrid` 处理（经 `GridEvent`）。

use std::cell::{Cell, RefCell};
use std::collections::{HashMap, HashSet};
use std::rc::Rc;

use gtk::prelude::*;
use gtk::subclass::prelude::*;
use gtk::{gdk, glib, graphene, gsk, pango};
use serde_json::{json, Value};

use super::cells;
use super::model::{is_default, plain_display, GridModel, RowState};
use crate::core::{icons, palette, tr};

/// 选区（显示坐标，闭区间）。
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Range {
    pub r0: usize,
    pub c0: usize,
    pub r1: usize,
    pub c1: usize,
}

impl Range {
    pub fn of(a: (usize, usize), b: (usize, usize)) -> Self {
        Range { r0: a.0.min(b.0), r1: a.0.max(b.0), c0: a.1.min(b.1), c1: a.1.max(b.1) }
    }
    pub fn contains(&self, r: usize, c: usize) -> bool {
        r >= self.r0 && r <= self.r1 && c >= self.c0 && c <= self.c1
    }
}

pub enum GridEvent {
    Changed,
    Selection,
    /// 点了表头的排序按钮（数据列号）
    Sort(usize),
    Submit,
    ContextMenu(f64, f64),
    HeaderMenu(usize, f64, f64),
    /// 需要值面板编辑（长文本、二进制、JSON、扩展类型）
    OpenValue(usize, usize),
    Copy,
    Paste,
}

#[derive(Clone, Copy, Debug, PartialEq)]
enum Hit {
    Corner,
    Header(usize),
    HeaderSort(usize),
    HeaderResize(usize),
    Gutter(usize),
    Cell(usize, usize),
    Empty,
}

#[derive(Clone, Copy, Debug)]
pub enum Drag {
    None,
    Cells,
    Rows,
    Cols,
    Resize { dc: usize, x0: f64, w0: f64 },
}

pub struct CachedLayout {
    text: String,
    width: i32,
    layout: pango::Layout,
}

pub struct Editing {
    r: usize,
    c: usize,
    widget: gtk::Widget,
    entry: Option<gtk::Entry>,
    choices: Vec<String>,
    dropdown: Option<gtk::DropDown>,
}

/// 计算好的几何信息（每次绘制、命中测试时取一份）。
struct Geo {
    transposed: bool,
    nrows: usize,
    ncols: usize,
    row_h: f64,
    head_h: f64,
    gutter_w: f64,
    vis: Rc<Vec<usize>>,
    lefts: Rc<Vec<f64>>,
    frozen: usize,
    frozen_w: f64,
    tw: f64,
    hv: f64,
    vv: f64,
    w: f64,
    h: f64,
}

impl Geo {
    fn data(&self, dr: usize, dc: usize) -> (usize, usize) {
        if self.transposed {
            (dc, self.vis.get(dr).copied().unwrap_or(0))
        } else {
            (dr, self.vis.get(dc).copied().unwrap_or(0))
        }
    }
    fn col_left_content(&self, dc: usize) -> f64 {
        if self.transposed {
            self.gutter_w + dc as f64 * self.tw
        } else {
            self.lefts.get(dc).copied().unwrap_or(self.gutter_w)
        }
    }
    fn col_w(&self, dc: usize) -> f64 {
        if self.transposed {
            self.tw
        } else {
            match (self.lefts.get(dc), self.lefts.get(dc + 1)) {
                (Some(a), Some(b)) => b - a,
                _ => 0.0,
            }
        }
    }
    fn is_frozen(&self, dc: usize) -> bool {
        !self.transposed && dc < self.frozen
    }
    /// 控件坐标里的列左边。
    fn col_x(&self, dc: usize) -> f64 {
        if self.is_frozen(dc) {
            self.col_left_content(dc)
        } else {
            self.col_left_content(dc) - self.hv
        }
    }
    fn row_y(&self, dr: usize) -> f64 {
        self.head_h + dr as f64 * self.row_h - self.vv
    }
    fn content_w(&self) -> f64 {
        if self.transposed {
            self.gutter_w + self.ncols as f64 * self.tw
        } else {
            self.lefts.last().copied().unwrap_or(self.gutter_w)
        }
    }
    fn content_h(&self) -> f64 {
        self.head_h + self.nrows as f64 * self.row_h
    }
    fn visible_rows(&self) -> (usize, usize) {
        if self.nrows == 0 {
            return (0, 0);
        }
        let a = (self.vv / self.row_h).floor().max(0.0) as usize;
        let b = (((self.vv + self.h - self.head_h) / self.row_h).ceil().max(0.0) as usize + 1).min(self.nrows);
        (a.min(self.nrows), b)
    }
    /// 可滚动部分的可见列（显示列号区间，左闭右开）。
    fn visible_scroll_cols(&self) -> (usize, usize) {
        if self.ncols == 0 {
            return (0, 0);
        }
        let left_edge = self.gutter_w + self.frozen_w + self.hv;
        let right_edge = self.hv + self.w;
        if self.transposed {
            let a = ((left_edge - self.gutter_w) / self.tw).floor().max(0.0) as usize;
            let b = (((right_edge - self.gutter_w) / self.tw).ceil().max(0.0) as usize + 1).min(self.ncols);
            return (a.min(self.ncols), b);
        }
        let start = self.frozen;
        // 二分找第一列右边 > left_edge
        let (mut lo, mut hi) = (start, self.ncols);
        while lo < hi {
            let mid = (lo + hi) / 2;
            if self.lefts[mid + 1] <= left_edge {
                lo = mid + 1;
            } else {
                hi = mid;
            }
        }
        let a = lo;
        let mut b = a;
        while b < self.ncols && self.lefts[b] < right_edge {
            b += 1;
        }
        (a, b)
    }
    fn hit_col(&self, x: f64) -> Option<usize> {
        if x < self.gutter_w || self.ncols == 0 {
            return None;
        }
        if !self.transposed {
            for dc in 0..self.frozen {
                let l = self.col_left_content(dc);
                if x >= l && x < l + self.col_w(dc) {
                    return Some(dc);
                }
            }
            if x < self.gutter_w + self.frozen_w {
                return None;
            }
        }
        let cx = x + self.hv;
        if self.transposed {
            let dc = ((cx - self.gutter_w) / self.tw).floor();
            return if dc >= 0.0 && (dc as usize) < self.ncols { Some(dc as usize) } else { None };
        }
        let (mut lo, mut hi) = (self.frozen, self.ncols);
        while lo < hi {
            let mid = (lo + hi) / 2;
            if self.lefts[mid + 1] <= cx {
                lo = mid + 1;
            } else {
                hi = mid;
            }
        }
        if lo < self.ncols && cx >= self.lefts[lo] {
            Some(lo)
        } else {
            None
        }
    }
    fn hit_row(&self, y: f64) -> Option<usize> {
        if y < self.head_h {
            return None;
        }
        let r = ((y - self.head_h + self.vv) / self.row_h).floor();
        if r >= 0.0 && (r as usize) < self.nrows {
            Some(r as usize)
        } else {
            None
        }
    }
}

mod imp {
    use super::*;

    pub struct GridView {
        pub model: RefCell<GridModel>,
        pub hadj: RefCell<Option<gtk::Adjustment>>,
        pub vadj: RefCell<Option<gtk::Adjustment>>,
        pub hpolicy: Cell<gtk::ScrollablePolicy>,
        pub vpolicy: Cell<gtk::ScrollablePolicy>,
        pub handlers: RefCell<Vec<(gtk::Adjustment, glib::SignalHandlerId)>>,

        pub widths: RefCell<Vec<f64>>,
        pub hidden: RefCell<Vec<bool>>,
        pub frozen: Cell<usize>,
        pub transposed: Cell<bool>,
        pub vis: RefCell<Rc<Vec<usize>>>,
        pub lefts: RefCell<Rc<Vec<f64>>>,
        pub geo_dirty: Cell<bool>,

        pub font_px: Cell<f64>,
        pub row_h_base: Cell<f64>,
        pub char_w: Cell<f64>,
        pub fonts_ready: Cell<bool>,
        pub cell_font: RefCell<pango::FontDescription>,
        pub head_font: RefCell<pango::FontDescription>,
        pub small_font: RefCell<pango::FontDescription>,

        pub ranges: RefCell<Vec<Range>>,
        pub anchor: Cell<(usize, usize)>,
        pub focus: Cell<(usize, usize)>,
        pub drag: Cell<Drag>,
        pub drag_start: Cell<(f64, f64)>,
        pub drag_point: Cell<(f64, f64)>,
        pub autoscroll: RefCell<Option<glib::SourceId>>,

        pub editing: RefCell<Option<Editing>>,
        pub ending: Cell<bool>,
        pub im: RefCell<Option<gtk::IMMulticontext>>,
        pub preedit: RefCell<String>,

        pub layouts: RefCell<HashMap<(usize, usize), CachedLayout>>,
        pub misc_layouts: RefCell<HashMap<String, pango::Layout>>,
        /// 扩展编码的显示文本缓存：值 → (显示文本, 是否按「特殊值」着色)
        pub display: Rc<RefCell<HashMap<String, (String, bool)>>>,
        pub pending: Rc<RefCell<HashSet<String>>>,

        pub sort: RefCell<Option<(String, bool)>>,
        pub row_offset: Cell<usize>,
        pub null_text: RefCell<String>,
        pub callback: RefCell<Option<Rc<dyn Fn(GridEvent)>>>,
    }

    impl Default for GridView {
        fn default() -> Self {
            GridView {
                model: RefCell::new(GridModel::default()),
                hadj: RefCell::new(None),
                vadj: RefCell::new(None),
                hpolicy: Cell::new(gtk::ScrollablePolicy::Minimum),
                vpolicy: Cell::new(gtk::ScrollablePolicy::Minimum),
                handlers: RefCell::new(Vec::new()),
                widths: RefCell::new(Vec::new()),
                hidden: RefCell::new(Vec::new()),
                frozen: Cell::new(0),
                transposed: Cell::new(false),
                vis: RefCell::new(Rc::new(Vec::new())),
                lefts: RefCell::new(Rc::new(Vec::new())),
                geo_dirty: Cell::new(true),
                font_px: Cell::new(12.0),
                row_h_base: Cell::new(24.0),
                char_w: Cell::new(7.2),
                fonts_ready: Cell::new(false),
                cell_font: RefCell::new(pango::FontDescription::new()),
                head_font: RefCell::new(pango::FontDescription::new()),
                small_font: RefCell::new(pango::FontDescription::new()),
                ranges: RefCell::new(Vec::new()),
                anchor: Cell::new((0, 0)),
                focus: Cell::new((0, 0)),
                drag: Cell::new(Drag::None),
                drag_start: Cell::new((0.0, 0.0)),
                drag_point: Cell::new((0.0, 0.0)),
                autoscroll: RefCell::new(None),
                editing: RefCell::new(None),
                ending: Cell::new(false),
                im: RefCell::new(None),
                preedit: RefCell::new(String::new()),
                layouts: RefCell::new(HashMap::new()),
                misc_layouts: RefCell::new(HashMap::new()),
                display: Rc::new(RefCell::new(HashMap::new())),
                pending: Rc::new(RefCell::new(HashSet::new())),
                sort: RefCell::new(None),
                row_offset: Cell::new(0),
                null_text: RefCell::new(String::from("NULL")),
                callback: RefCell::new(None),
            }
        }
    }

    #[glib::object_subclass]
    impl ObjectSubclass for GridView {
        const NAME: &'static str = "LemiGridView";
        type Type = super::GridView;
        type ParentType = gtk::Widget;
        type Interfaces = (gtk::Scrollable,);

        fn class_init(klass: &mut Self::Class) {
            klass.set_css_name("lemigrid");
            klass.set_accessible_role(gtk::AccessibleRole::Grid);
        }
    }

    impl ObjectImpl for GridView {
        fn properties() -> &'static [glib::ParamSpec] {
            use std::sync::OnceLock;
            static P: OnceLock<Vec<glib::ParamSpec>> = OnceLock::new();
            P.get_or_init(|| {
                vec![
                    glib::ParamSpecOverride::for_interface::<gtk::Scrollable>("hadjustment"),
                    glib::ParamSpecOverride::for_interface::<gtk::Scrollable>("vadjustment"),
                    glib::ParamSpecOverride::for_interface::<gtk::Scrollable>("hscroll-policy"),
                    glib::ParamSpecOverride::for_interface::<gtk::Scrollable>("vscroll-policy"),
                ]
            })
        }

        fn set_property(&self, _id: usize, value: &glib::Value, pspec: &glib::ParamSpec) {
            match pspec.name() {
                "hadjustment" => self.set_adjustment(true, value.get::<Option<gtk::Adjustment>>().ok().flatten()),
                "vadjustment" => self.set_adjustment(false, value.get::<Option<gtk::Adjustment>>().ok().flatten()),
                "hscroll-policy" => self.hpolicy.set(value.get().unwrap_or(gtk::ScrollablePolicy::Minimum)),
                "vscroll-policy" => self.vpolicy.set(value.get().unwrap_or(gtk::ScrollablePolicy::Minimum)),
                _ => {}
            }
        }

        fn property(&self, _id: usize, pspec: &glib::ParamSpec) -> glib::Value {
            match pspec.name() {
                "hadjustment" => self.hadj.borrow().to_value(),
                "vadjustment" => self.vadj.borrow().to_value(),
                "hscroll-policy" => self.hpolicy.get().to_value(),
                "vscroll-policy" => self.vpolicy.get().to_value(),
                _ => glib::Value::from_type(pspec.value_type()),
            }
        }

        fn constructed(&self) {
            self.parent_constructed();
            let obj = self.obj();
            obj.set_focusable(true);
            obj.set_can_focus(true);
            obj.set_overflow(gtk::Overflow::Hidden);
            obj.setup_controllers();
        }

        fn dispose(&self) {
            if let Some(ed) = self.editing.borrow_mut().take() {
                ed.widget.unparent();
            }
            if let Some(id) = self.autoscroll.borrow_mut().take() {
                id.remove();
            }
            for (adj, id) in self.handlers.borrow_mut().drain(..) {
                adj.disconnect(id);
            }
            let obj = self.obj();
            while let Some(c) = obj.first_child() {
                c.unparent();
            }
        }
    }

    impl WidgetImpl for GridView {
        fn measure(&self, orientation: gtk::Orientation, _for_size: i32) -> (i32, i32, i32, i32) {
            match orientation {
                gtk::Orientation::Horizontal => (60, 600, -1, -1),
                _ => (60, 300, -1, -1),
            }
        }

        fn size_allocate(&self, width: i32, height: i32, baseline: i32) {
            self.parent_size_allocate(width, height, baseline);
            self.obj().configure_adjustments();
            self.obj().place_editor();
            let mut c = self.obj().first_child();
            while let Some(w) = c {
                c = w.next_sibling();
                if let Some(p) = w.downcast_ref::<gtk::Popover>() {
                    p.present();
                }
            }
        }

        fn snapshot(&self, snapshot: &gtk::Snapshot) {
            self.obj().draw(snapshot);
        }
    }

    impl ScrollableImpl for GridView {}

    impl GridView {
        fn set_adjustment(&self, horizontal: bool, adj: Option<gtk::Adjustment>) {
            let slot = if horizontal { &self.hadj } else { &self.vadj };
            if let Some(old) = slot.borrow().as_ref() {
                let mut hs = self.handlers.borrow_mut();
                if let Some(i) = hs.iter().position(|(a, _)| a == old) {
                    let (a, id) = hs.remove(i);
                    a.disconnect(id);
                }
            }
            if let Some(a) = &adj {
                let w = self.obj().downgrade();
                let id = a.connect_value_changed(move |_| {
                    if let Some(w) = w.upgrade() {
                        w.on_scrolled();
                    }
                });
                self.handlers.borrow_mut().push((a.clone(), id));
            }
            slot.replace(adj);
            self.obj().configure_adjustments();
        }
    }
}

glib::wrapper! {
    pub struct GridView(ObjectSubclass<imp::GridView>)
        @extends gtk::Widget,
        @implements gtk::Scrollable, gtk::Accessible, gtk::Buildable, gtk::ConstraintTarget;
}

impl Default for GridView {
    fn default() -> Self {
        Self::new()
    }
}

fn rgba_alpha(c: gdk::RGBA, a: f32) -> gdk::RGBA {
    // 颜色表里已经带透明度的颜色照用；不透明的按给定透明度铺底
    if c.alpha() < 0.99 {
        c
    } else {
        gdk::RGBA::new(c.red(), c.green(), c.blue(), a)
    }
}

fn rect(x: f64, y: f64, w: f64, h: f64) -> graphene::Rect {
    graphene::Rect::new(x as f32, y as f32, w.max(0.0) as f32, h.max(0.0) as f32)
}

/// 粗略的显示宽度（中日韩字算 2 个字宽）。
fn text_units(s: &str) -> f64 {
    s.chars().map(|c| if c as u32 > 0x2e80 { 2.0 } else { 1.0 }).sum()
}

impl GridView {
    pub fn new() -> Self {
        glib::Object::new()
    }

    pub fn set_callback(&self, f: impl Fn(GridEvent) + 'static) {
        self.imp().callback.replace(Some(Rc::new(f)));
    }

    fn emit(&self, ev: GridEvent) {
        let cb = self.imp().callback.borrow().clone();
        if let Some(cb) = cb {
            cb(ev);
        }
    }

    // ---------- 数据 ----------

    pub fn model(&self) -> std::cell::Ref<'_, GridModel> {
        self.imp().model.borrow()
    }

    pub fn model_mut(&self) -> std::cell::RefMut<'_, GridModel> {
        self.imp().model.borrow_mut()
    }

    /// 换一份数据：清空改动、选区、缓存，按内容估算列宽。
    pub fn set_model(&self, m: GridModel) {
        let imp = self.imp();
        self.cancel_edit();
        let ncols = m.cols.len();
        imp.model.replace(m);
        imp.layouts.borrow_mut().clear();
        imp.hidden.replace(vec![false; ncols]);
        if imp.frozen.get() > ncols {
            imp.frozen.set(0);
        }
        imp.ranges.replace(vec![Range { r0: 0, c0: 0, r1: 0, c1: 0 }]);
        imp.anchor.set((0, 0));
        imp.focus.set((0, 0));
        self.ensure_fonts();
        self.init_widths();
        imp.geo_dirty.set(true);
        if let Some(a) = imp.vadj.borrow().as_ref() {
            a.set_value(0.0);
        }
        self.configure_adjustments();
        self.queue_draw();
        self.emit(GridEvent::Changed);
    }

    /// 只替换行（续取更多行时），保留改动与选区。
    pub fn append_rows(&self, rows: Vec<Vec<Value>>) {
        {
            let mut m = self.imp().model.borrow_mut();
            m.rows.extend(rows);
        }
        self.imp().geo_dirty.set(true);
        self.configure_adjustments();
        self.queue_draw();
    }

    pub fn set_row_offset(&self, n: usize) {
        self.imp().row_offset.set(n);
        self.imp().misc_layouts.borrow_mut().clear();
        self.imp().geo_dirty.set(true);
        self.queue_draw();
    }

    pub fn set_sort(&self, sort: Option<(String, bool)>) {
        self.imp().sort.replace(sort);
        self.queue_draw();
    }

    /// 当前排序（列名，是否降序）。
    pub fn imp_sort(&self) -> Option<(String, bool)> {
        self.imp().sort.borrow().clone()
    }

    pub fn set_null_text(&self, s: &str) {
        self.imp().null_text.replace(if s.is_empty() { "NULL".into() } else { s.to_string() });
        self.imp().layouts.borrow_mut().clear();
        self.queue_draw();
    }

    /// 字号与行高（客户端设置 grid.font_size / grid.row_height，已乘缩放）。
    pub fn set_metrics(&self, font_px: f64, row_h: f64) {
        let imp = self.imp();
        imp.font_px.set(font_px.max(8.0));
        imp.row_h_base.set(row_h.max(16.0));
        imp.fonts_ready.set(false);
        self.ensure_fonts();
        imp.layouts.borrow_mut().clear();
        imp.misc_layouts.borrow_mut().clear();
        imp.geo_dirty.set(true);
        self.configure_adjustments();
        self.queue_draw();
    }

    /// 单元格的值变了（外部改动后调用）。
    pub fn invalidate_cell(&self, r: usize, c: usize) {
        self.imp().layouts.borrow_mut().remove(&(r, c));
        self.queue_draw();
    }

    pub fn refresh(&self) {
        let imp = self.imp();
        imp.layouts.borrow_mut().clear();
        imp.misc_layouts.borrow_mut().clear();
        imp.geo_dirty.set(true);
        self.configure_adjustments();
        self.queue_draw();
    }

    // ---------- 列 ----------

    fn ensure_fonts(&self) {
        let imp = self.imp();
        if imp.fonts_ready.get() {
            return;
        }
        let fonts = crate::core::metrics::fonts();
        let px = imp.font_px.get() * crate::app::theme::zoom();
        let mut cell = pango::FontDescription::new();
        cell.set_family(&fonts.mono_family);
        cell.set_absolute_size(px * pango::SCALE as f64);
        let mut head = pango::FontDescription::new();
        head.set_family(&fonts.family);
        head.set_weight(pango::Weight::Semibold);
        head.set_absolute_size(px * pango::SCALE as f64);
        let mut small = pango::FontDescription::new();
        small.set_family(&fonts.family);
        small.set_absolute_size((px * 0.86).round() * pango::SCALE as f64);
        let l = self.create_pango_layout(Some("0000000000"));
        l.set_font_description(Some(&cell));
        let (w, _) = l.pixel_size();
        imp.char_w.set((w as f64 / 10.0).max(4.0));
        imp.cell_font.replace(cell);
        imp.head_font.replace(head);
        imp.small_font.replace(small);
        imp.fonts_ready.set(true);
    }

    fn row_h(&self) -> f64 {
        (self.imp().row_h_base.get() * crate::app::theme::zoom()).round()
    }

    fn init_widths(&self) {
        let imp = self.imp();
        let m = imp.model.borrow();
        let cw = imp.char_w.get();
        let z = crate::app::theme::zoom();
        let null_text = imp.null_text.borrow().clone();
        let widths: Vec<f64> = m
            .cols
            .iter()
            .enumerate()
            .map(|(c, col)| {
                // 表头：列名、类型，加排序按钮的位置；键列另有钥匙图标
                let mut units = text_units(&col.name) + text_units(&col.type_name.to_lowercase()) * 0.75 + 6.0 + if col.pk || m.key_cols.contains(&col.origin) { 2.5 } else { 0.0 };
                for row in m.rows.iter().take(60) {
                    let u = match row.get(c) {
                        Some(Value::String(s)) => text_units(&plain_display(s)),
                        Some(Value::Null) | None => text_units(&null_text),
                        // 文档字段（$json、$ext）按显示的文字估宽
                        Some(other) => text_units(&super::cells::display_text(other)).min(40.0),
                    };
                    units = units.max(u.min(48.0));
                }
                (units * cw + 18.0 * z).clamp(64.0 * z, 380.0 * z).round()
            })
            .collect();
        drop(m);
        imp.widths.replace(widths);
    }

    pub fn column_count(&self) -> usize {
        self.imp().model.borrow().cols.len()
    }

    pub fn is_hidden(&self, c: usize) -> bool {
        self.imp().hidden.borrow().get(c).copied().unwrap_or(false)
    }

    pub fn set_hidden(&self, c: usize, hidden: bool) {
        let imp = self.imp();
        {
            let mut h = imp.hidden.borrow_mut();
            if c < h.len() {
                // 至少留一列
                if hidden && h.iter().filter(|x| !**x).count() <= 1 {
                    return;
                }
                h[c] = hidden;
            }
        }
        imp.geo_dirty.set(true);
        self.clamp_selection();
        self.configure_adjustments();
        self.queue_draw();
    }

    pub fn show_all_columns(&self) {
        let imp = self.imp();
        let n = imp.hidden.borrow().len();
        imp.hidden.replace(vec![false; n]);
        imp.geo_dirty.set(true);
        self.configure_adjustments();
        self.queue_draw();
    }

    /// 只显示给定的列（智能体的 columns 参数）。
    pub fn show_only(&self, names: &[String]) {
        let imp = self.imp();
        let m = imp.model.borrow();
        let wanted: Vec<bool> = m.cols.iter().map(|c| !names.iter().any(|n| n.eq_ignore_ascii_case(&c.name))).collect();
        drop(m);
        if wanted.iter().all(|h| *h) {
            return;
        }
        imp.hidden.replace(wanted);
        imp.geo_dirty.set(true);
        self.configure_adjustments();
        self.queue_draw();
    }

    /// 冻结到第几个显示列（0 = 不冻结）。
    pub fn set_frozen(&self, n: usize) {
        self.imp().frozen.set(n);
        self.imp().geo_dirty.set(true);
        self.configure_adjustments();
        self.queue_draw();
    }

    pub fn frozen(&self) -> usize {
        self.imp().frozen.get()
    }

    pub fn set_transposed(&self, t: bool) {
        self.cancel_edit();
        let imp = self.imp();
        if imp.transposed.get() == t {
            return;
        }
        imp.transposed.set(t);
        // 焦点保持在同一个单元格
        let (fr, fc) = imp.focus.get();
        let nf = (fc, fr);
        imp.focus.set(nf);
        imp.anchor.set(nf);
        imp.ranges.replace(vec![Range::of(nf, nf)]);
        imp.geo_dirty.set(true);
        imp.misc_layouts.borrow_mut().clear();
        self.configure_adjustments();
        self.scroll_to(nf.0, nf.1);
        self.queue_draw();
    }

    pub fn transposed(&self) -> bool {
        self.imp().transposed.get()
    }

    /// 数据列号 → 显示列号（转置时是显示行号）。
    pub fn display_index_of_col(&self, c: usize) -> Option<usize> {
        self.geo().vis.iter().position(|x| *x == c)
    }

    fn rebuild_columns(&self) {
        let imp = self.imp();
        if !imp.geo_dirty.get() {
            return;
        }
        imp.geo_dirty.set(false);
        let hidden = imp.hidden.borrow();
        let widths = imp.widths.borrow();
        let n = imp.model.borrow().cols.len();
        let vis: Vec<usize> = (0..n).filter(|c| !hidden.get(*c).copied().unwrap_or(false)).collect();
        let gutter = self.gutter_width(&vis);
        let mut lefts = Vec::with_capacity(vis.len() + 1);
        let mut x = gutter;
        for c in &vis {
            lefts.push(x);
            x += widths.get(*c).copied().unwrap_or(120.0);
        }
        lefts.push(x);
        imp.vis.replace(Rc::new(vis));
        imp.lefts.replace(Rc::new(lefts));
    }

    fn gutter_width(&self, vis: &[usize]) -> f64 {
        let imp = self.imp();
        let z = crate::app::theme::zoom();
        if imp.transposed.get() {
            let m = imp.model.borrow();
            let mut units: f64 = 8.0;
            for c in vis {
                if let Some(col) = m.cols.get(*c) {
                    units = units.max(text_units(&col.name));
                }
            }
            (units * imp.char_w.get() * 1.05 + 34.0 * z).clamp(90.0 * z, 280.0 * z)
        } else {
            let total = imp.model.borrow().total() + imp.row_offset.get();
            let digits = total.max(1).to_string().len() as f64;
            (digits * imp.char_w.get() + 28.0 * z).max(44.0 * z).round()
        }
    }

    fn geo(&self) -> Geo {
        self.rebuild_columns();
        let imp = self.imp();
        let m = imp.model.borrow();
        let transposed = imp.transposed.get();
        let vis = imp.vis.borrow().clone();
        let lefts = imp.lefts.borrow().clone();
        let row_h = self.row_h();
        let head_h = (row_h + 6.0 * crate::app::theme::zoom()).round();
        let gutter_w = lefts.first().copied().unwrap_or(44.0);
        let (nrows, ncols) = if transposed { (vis.len(), m.total()) } else { (m.total(), vis.len()) };
        let frozen = if transposed { 0 } else { imp.frozen.get().min(ncols) };
        let frozen_w = if frozen > 0 { lefts[frozen] - lefts[0] } else { 0.0 };
        let hv = imp.hadj.borrow().as_ref().map(|a| a.value()).unwrap_or(0.0);
        let vv = imp.vadj.borrow().as_ref().map(|a| a.value()).unwrap_or(0.0);
        Geo {
            transposed,
            nrows,
            ncols,
            row_h,
            head_h,
            gutter_w,
            vis,
            lefts,
            frozen,
            frozen_w,
            tw: (220.0 * crate::app::theme::zoom()).round(),
            hv,
            vv,
            w: self.width() as f64,
            h: self.height() as f64,
        }
    }

    pub fn configure_adjustments(&self) {
        let g = self.geo();
        let imp = self.imp();
        let (w, h) = (g.w.max(1.0), g.h.max(1.0));
        if let Some(a) = imp.hadj.borrow().as_ref() {
            let upper = g.content_w().max(w);
            let v = a.value().min(upper - w).max(0.0);
            a.configure(v, 0.0, upper, 24.0, w * 0.9, w);
        }
        if let Some(a) = imp.vadj.borrow().as_ref() {
            let upper = g.content_h().max(h);
            let v = a.value().min(upper - h).max(0.0);
            a.configure(v, 0.0, upper, g.row_h * 3.0, (h - g.head_h).max(g.row_h), h);
        }
    }

    fn on_scrolled(&self) {
        self.place_editor();
        self.update_im_cursor();
        self.queue_draw();
    }

    // ---------- 选区 ----------

    pub fn focus_cell(&self) -> (usize, usize) {
        self.imp().focus.get()
    }

    /// 焦点所在的数据单元格。
    pub fn focus_data(&self) -> Option<(usize, usize)> {
        let g = self.geo();
        let (dr, dc) = self.imp().focus.get();
        if dr < g.nrows && dc < g.ncols {
            Some(g.data(dr, dc))
        } else {
            None
        }
    }

    pub fn ranges(&self) -> Vec<Range> {
        self.imp().ranges.borrow().clone()
    }

    fn in_selection(&self, dr: usize, dc: usize) -> bool {
        self.imp().ranges.borrow().iter().any(|r| r.contains(dr, dc))
    }

    /// 选中的数据单元格（行优先，去重）。
    pub fn selected_cells(&self) -> Vec<(usize, usize)> {
        let g = self.geo();
        let mut seen = HashSet::new();
        let mut out = Vec::new();
        for rg in self.imp().ranges.borrow().iter() {
            for dr in rg.r0..=rg.r1.min(g.nrows.saturating_sub(1)) {
                for dc in rg.c0..=rg.c1.min(g.ncols.saturating_sub(1)) {
                    if dr < g.nrows && dc < g.ncols && seen.insert((dr, dc)) {
                        out.push(g.data(dr, dc));
                    }
                }
            }
        }
        out
    }

    /// 选中的数据行与数据列（各自排序去重）：复制、导出选区用。
    pub fn selected_matrix(&self) -> (Vec<usize>, Vec<usize>) {
        let mut rows: Vec<usize> = Vec::new();
        let mut cols: Vec<usize> = Vec::new();
        for (r, c) in self.selected_cells() {
            rows.push(r);
            cols.push(c);
        }
        rows.sort_unstable();
        rows.dedup();
        // 列保持显示顺序
        let vis = self.geo().vis.clone();
        let set: HashSet<usize> = cols.into_iter().collect();
        let cols: Vec<usize> = vis.iter().copied().filter(|c| set.contains(c)).collect();
        (rows, cols)
    }

    pub fn selected_rows(&self) -> Vec<usize> {
        self.selected_matrix().0
    }

    pub fn select_all(&self) {
        let g = self.geo();
        if g.nrows == 0 || g.ncols == 0 {
            return;
        }
        let imp = self.imp();
        imp.anchor.set((0, 0));
        imp.focus.set((g.nrows - 1, g.ncols - 1));
        imp.ranges.replace(vec![Range { r0: 0, c0: 0, r1: g.nrows - 1, c1: g.ncols - 1 }]);
        self.queue_draw();
        self.emit(GridEvent::Selection);
    }

    /// 选中某个数据单元格并滚到可见（智能体定位到行用）。
    pub fn select_data(&self, r: usize, c: Option<usize>) {
        let g = self.geo();
        let dc_of = |c: usize| g.vis.iter().position(|x| *x == c).unwrap_or(0);
        let (dr, dc) = if g.transposed {
            (c.map(dc_of).unwrap_or(self.imp().focus.get().0), r)
        } else {
            (r, c.map(dc_of).unwrap_or(self.imp().focus.get().1))
        };
        if dr >= g.nrows || dc >= g.ncols {
            return;
        }
        let imp = self.imp();
        imp.anchor.set((dr, dc));
        imp.focus.set((dr, dc));
        imp.ranges.replace(vec![Range::of((dr, dc), (dr, dc))]);
        self.scroll_to(dr, dc);
        self.queue_draw();
        self.emit(GridEvent::Selection);
    }

    fn clamp_selection(&self) {
        let g = self.geo();
        let imp = self.imp();
        let clamp = |p: (usize, usize)| (p.0.min(g.nrows.saturating_sub(1)), p.1.min(g.ncols.saturating_sub(1)));
        imp.focus.set(clamp(imp.focus.get()));
        imp.anchor.set(clamp(imp.anchor.get()));
        let r = Range::of(imp.anchor.get(), imp.focus.get());
        imp.ranges.replace(vec![r]);
    }

    fn set_active_range(&self, anchor: (usize, usize), focus: (usize, usize), add: bool) {
        let imp = self.imp();
        imp.anchor.set(anchor);
        imp.focus.set(focus);
        let r = Range::of(anchor, focus);
        let mut rs = imp.ranges.borrow_mut();
        if add || rs.is_empty() {
            rs.push(r);
        } else {
            let last = rs.len() - 1;
            rs[last] = r;
        }
    }

    fn select_single(&self, p: (usize, usize)) {
        let imp = self.imp();
        imp.anchor.set(p);
        imp.focus.set(p);
        imp.ranges.replace(vec![Range::of(p, p)]);
    }

    /// 让显示单元格 (dr, dc) 进入可见区域。
    pub fn scroll_to(&self, dr: usize, dc: usize) {
        let g = self.geo();
        let imp = self.imp();
        if let Some(a) = imp.vadj.borrow().as_ref() {
            let top = dr as f64 * g.row_h;
            let view = (g.h - g.head_h).max(g.row_h);
            if top < a.value() {
                a.set_value(top);
            } else if top + g.row_h > a.value() + view {
                a.set_value(top + g.row_h - view);
            }
        }
        if !g.is_frozen(dc) {
            if let Some(a) = imp.hadj.borrow().as_ref() {
                let left = g.col_left_content(dc) - g.gutter_w - g.frozen_w;
                let right = left + g.col_w(dc);
                let view = (g.w - g.gutter_w - g.frozen_w).max(10.0);
                if left < a.value() {
                    a.set_value(left.max(0.0));
                } else if right > a.value() + view {
                    a.set_value(right - view);
                }
            }
        }
    }

    // ---------- 命中测试 ----------

    fn hit(&self, x: f64, y: f64) -> Hit {
        let g = self.geo();
        let z = crate::app::theme::zoom();
        if y < g.head_h {
            if x < g.gutter_w {
                return Hit::Corner;
            }
            // 列边线 ±4 像素：调列宽（转置时不调）
            if !g.transposed {
                let edges: Vec<usize> = (0..g.ncols).collect();
                for dc in edges {
                    let right = g.col_x(dc) + g.col_w(dc);
                    if (x - right).abs() <= 4.0 * z && (g.is_frozen(dc) || right > g.gutter_w + g.frozen_w) {
                        return Hit::HeaderResize(dc);
                    }
                    if g.col_x(dc) > g.w {
                        break;
                    }
                }
            }
            if let Some(dc) = g.hit_col(x) {
                let right = g.col_x(dc) + g.col_w(dc);
                if !g.transposed && x > right - 20.0 * z {
                    return Hit::HeaderSort(dc);
                }
                return Hit::Header(dc);
            }
            return Hit::Empty;
        }
        let Some(dr) = g.hit_row(y) else { return Hit::Empty };
        if x < g.gutter_w {
            return Hit::Gutter(dr);
        }
        match g.hit_col(x) {
            Some(dc) => Hit::Cell(dr, dc),
            None => Hit::Empty,
        }
    }

    /// 拖动框选时，把控件外的点夹到最近的单元格。
    fn clamp_point(&self, x: f64, y: f64) -> (usize, usize) {
        let g = self.geo();
        let dr = if y < g.head_h {
            (g.vv / g.row_h).floor().max(0.0) as usize
        } else {
            g.hit_row(y.min(g.h - 1.0)).unwrap_or(g.nrows.saturating_sub(1))
        };
        let dc = if x < g.gutter_w {
            if g.frozen > 0 {
                0
            } else {
                g.visible_scroll_cols().0
            }
        } else {
            g.hit_col(x.min(g.w - 1.0)).unwrap_or(g.ncols.saturating_sub(1))
        };
        (dr.min(g.nrows.saturating_sub(1)), dc.min(g.ncols.saturating_sub(1)))
    }

    // ---------- 事件 ----------

    fn setup_controllers(&self) {
        // 输入法
        let im = gtk::IMMulticontext::new();
        im.set_client_widget(Some(self));
        im.set_use_preedit(true);
        {
            let w = self.downgrade();
            im.connect_commit(move |_, text| {
                if let Some(w) = w.upgrade() {
                    w.imp().preedit.borrow_mut().clear();
                    w.on_text_typed(text);
                }
            });
        }
        {
            let w = self.downgrade();
            im.connect_preedit_changed(move |im| {
                if let Some(w) = w.upgrade() {
                    let (s, _, _) = im.preedit_string();
                    w.imp().preedit.replace(s.to_string());
                    w.queue_draw();
                }
            });
        }
        let key = gtk::EventControllerKey::new();
        key.set_im_context(Some(&im));
        {
            let w = self.downgrade();
            key.connect_key_pressed(move |_, k, _, state| match w.upgrade() {
                Some(w) => w.on_key(k, state),
                None => glib::Propagation::Proceed,
            });
        }
        self.add_controller(key);
        self.imp().im.replace(Some(im));

        let focus = gtk::EventControllerFocus::new();
        {
            let w = self.downgrade();
            focus.connect_notify_local(Some("is-focus"), move |f, _| {
                if let Some(w) = w.upgrade() {
                    if let Some(im) = w.imp().im.borrow().as_ref() {
                        if f.is_focus() {
                            im.focus_in();
                            w.update_im_cursor();
                        } else {
                            im.focus_out();
                        }
                    }
                    w.queue_draw();
                }
            });
        }
        self.add_controller(focus);

        // 左键拖动：框选、选行列、调列宽
        let drag = gtk::GestureDrag::new();
        drag.set_button(gdk::BUTTON_PRIMARY);
        {
            let w = self.downgrade();
            drag.connect_drag_begin(move |g, x, y| {
                if let Some(w) = w.upgrade() {
                    let st = g.current_event_state();
                    w.on_press(x, y, st);
                }
            });
        }
        {
            let w = self.downgrade();
            drag.connect_drag_update(move |g, dx, dy| {
                if let Some(w) = w.upgrade() {
                    if let Some((sx, sy)) = g.start_point() {
                        w.on_drag(sx + dx, sy + dy);
                    }
                }
            });
        }
        {
            let w = self.downgrade();
            drag.connect_drag_end(move |_, _, _| {
                if let Some(w) = w.upgrade() {
                    w.on_release();
                }
            });
        }
        self.add_controller(drag);

        // 双击编辑 / 自适应列宽；右键菜单
        let click = gtk::GestureClick::new();
        click.set_button(0);
        {
            let w = self.downgrade();
            click.connect_pressed(move |g, n, x, y| {
                let Some(w) = w.upgrade() else { return };
                let button = g.current_button();
                if button == gdk::BUTTON_SECONDARY {
                    w.on_secondary(x, y);
                    g.set_state(gtk::EventSequenceState::Claimed);
                } else if button == gdk::BUTTON_PRIMARY && n == 2 {
                    w.on_double(x, y);
                }
            });
        }
        self.add_controller(click);

        let motion = gtk::EventControllerMotion::new();
        {
            let w = self.downgrade();
            motion.connect_motion(move |_, x, y| {
                if let Some(w) = w.upgrade() {
                    let resize = matches!(w.imp().drag.get(), Drag::Resize { .. }) || matches!(w.hit(x, y), Hit::HeaderResize(_));
                    let name = if resize { "col-resize" } else { "default" };
                    w.set_cursor_from_name(Some(name));
                }
            });
        }
        self.add_controller(motion);
    }

    fn on_press(&self, x: f64, y: f64, st: gdk::ModifierType) {
        self.commit_edit(None);
        self.grab_focus();
        let imp = self.imp();
        let shift = st.contains(gdk::ModifierType::SHIFT_MASK);
        let ctrl = st.contains(gdk::ModifierType::CONTROL_MASK);
        imp.drag_start.set((x, y));
        imp.drag_point.set((x, y));
        let g = self.geo();
        match self.hit(x, y) {
            Hit::Corner => {
                self.select_all();
                imp.drag.set(Drag::None);
            }
            Hit::HeaderResize(dc) => {
                imp.drag.set(Drag::Resize { dc, x0: x, w0: g.col_w(dc) });
            }
            Hit::HeaderSort(dc) => {
                let (_, c) = g.data(0, dc);
                imp.drag.set(Drag::None);
                self.emit(GridEvent::Sort(c));
            }
            Hit::Header(dc) => {
                if g.nrows == 0 {
                    return;
                }
                let anchor = if shift { (0, imp.anchor.get().1) } else { (0, dc) };
                self.set_active_range(anchor, (g.nrows - 1, dc), ctrl && !shift);
                imp.drag.set(Drag::Cols);
                self.queue_draw();
                self.emit(GridEvent::Selection);
            }
            Hit::Gutter(dr) => {
                if g.ncols == 0 {
                    return;
                }
                let anchor = if shift { (imp.anchor.get().0, 0) } else { (dr, 0) };
                self.set_active_range(anchor, (dr, g.ncols - 1), ctrl && !shift);
                imp.drag.set(Drag::Rows);
                self.queue_draw();
                self.emit(GridEvent::Selection);
            }
            Hit::Cell(dr, dc) => {
                if shift {
                    let a = imp.anchor.get();
                    self.set_active_range(a, (dr, dc), false);
                } else {
                    self.set_active_range((dr, dc), (dr, dc), ctrl);
                }
                imp.drag.set(Drag::Cells);
                self.update_im_cursor();
                self.queue_draw();
                self.emit(GridEvent::Selection);
            }
            Hit::Empty => imp.drag.set(Drag::None),
        }
    }

    fn on_drag(&self, x: f64, y: f64) {
        let imp = self.imp();
        imp.drag_point.set((x, y));
        match imp.drag.get() {
            Drag::Resize { dc, x0, w0 } => {
                let g = self.geo();
                let (_, c) = g.data(0, dc);
                let z = crate::app::theme::zoom();
                let nw = (w0 + x - x0).clamp(36.0 * z, 1600.0 * z);
                if let Some(w) = imp.widths.borrow_mut().get_mut(c) {
                    *w = nw;
                }
                if let Some(cache) = Some(&imp.layouts) {
                    cache.borrow_mut().retain(|(_, cc), _| *cc != c);
                }
                imp.geo_dirty.set(true);
                self.configure_adjustments();
                self.queue_draw();
            }
            Drag::Cells | Drag::Rows | Drag::Cols => {
                self.extend_drag(x, y);
                self.ensure_autoscroll();
            }
            Drag::None => {}
        }
    }

    fn extend_drag(&self, x: f64, y: f64) {
        let imp = self.imp();
        let g = self.geo();
        if g.nrows == 0 || g.ncols == 0 {
            return;
        }
        let (dr, dc) = self.clamp_point(x, y);
        let a = imp.anchor.get();
        match imp.drag.get() {
            Drag::Cells => self.set_active_range(a, (dr, dc), false),
            Drag::Rows => self.set_active_range((a.0, 0), (dr, g.ncols - 1), false),
            Drag::Cols => self.set_active_range((0, a.1), (g.nrows - 1, dc), false),
            _ => return,
        }
        self.queue_draw();
    }

    /// 拖动到边缘外时自动滚动。
    fn ensure_autoscroll(&self) {
        let imp = self.imp();
        if imp.autoscroll.borrow().is_some() {
            return;
        }
        let w = self.downgrade();
        let id = glib::timeout_add_local(std::time::Duration::from_millis(40), move || {
            let Some(w) = w.upgrade() else { return glib::ControlFlow::Break };
            let imp = w.imp();
            if matches!(imp.drag.get(), Drag::None | Drag::Resize { .. }) {
                imp.autoscroll.replace(None);
                return glib::ControlFlow::Break;
            }
            let (x, y) = imp.drag_point.get();
            let g = w.geo();
            let mut moved = false;
            if let Some(a) = imp.vadj.borrow().as_ref() {
                let dy = if y < g.head_h { y - g.head_h } else if y > g.h { y - g.h } else { 0.0 };
                if dy != 0.0 {
                    a.set_value(a.value() + dy.clamp(-60.0, 60.0));
                    moved = true;
                }
            }
            if let Some(a) = imp.hadj.borrow().as_ref() {
                let left = g.gutter_w + g.frozen_w;
                let dx = if x < left { x - left } else if x > g.w { x - g.w } else { 0.0 };
                if dx != 0.0 {
                    a.set_value(a.value() + dx.clamp(-60.0, 60.0));
                    moved = true;
                }
            }
            if moved {
                w.extend_drag(x, y);
            }
            glib::ControlFlow::Continue
        });
        imp.autoscroll.replace(Some(id));
    }

    fn on_release(&self) {
        let imp = self.imp();
        let was = imp.drag.replace(Drag::None);
        if let Some(id) = imp.autoscroll.borrow_mut().take() {
            id.remove();
        }
        if !matches!(was, Drag::None | Drag::Resize { .. }) {
            self.emit(GridEvent::Selection);
        }
    }

    fn on_double(&self, x: f64, y: f64) {
        match self.hit(x, y) {
            Hit::Cell(dr, dc) => self.start_edit(dr, dc, None),
            Hit::HeaderResize(dc) => self.autofit(dc),
            _ => {}
        }
    }

    fn on_secondary(&self, x: f64, y: f64) {
        self.commit_edit(None);
        self.grab_focus();
        match self.hit(x, y) {
            Hit::Cell(dr, dc) => {
                if !self.in_selection(dr, dc) {
                    self.select_single((dr, dc));
                } else {
                    self.imp().focus.set((dr, dc));
                }
                self.queue_draw();
                self.emit(GridEvent::ContextMenu(x, y));
            }
            Hit::Gutter(dr) => {
                let g = self.geo();
                if !self.in_selection(dr, 0) && g.ncols > 0 {
                    self.set_active_range((dr, 0), (dr, g.ncols - 1), false);
                    self.imp().ranges.replace(vec![Range::of((dr, 0), (dr, g.ncols - 1))]);
                }
                self.queue_draw();
                self.emit(GridEvent::ContextMenu(x, y));
            }
            Hit::Header(dc) | Hit::HeaderSort(dc) | Hit::HeaderResize(dc) => {
                let g = self.geo();
                let (_, c) = g.data(0, dc);
                self.emit(GridEvent::HeaderMenu(if g.transposed { usize::MAX } else { c }, x, y));
            }
            Hit::Corner => self.emit(GridEvent::HeaderMenu(usize::MAX, x, y)),
            Hit::Empty => {
                if self.model().total() > 0 {
                    self.emit(GridEvent::ContextMenu(x, y));
                }
            }
        }
    }

    /// 按内容自适应列宽（双击表头边线）。
    pub fn autofit(&self, dc: usize) {
        let g = self.geo();
        if g.transposed {
            return;
        }
        let (_, c) = g.data(0, dc);
        let imp = self.imp();
        let m = imp.model.borrow();
        let Some(col) = m.cols.get(c) else { return };
        let mut units = text_units(&col.name) + text_units(&col.type_name.to_lowercase()) * 0.75 + 4.0;
        let (a, b) = g.visible_rows();
        for r in a..b.max(a + 200).min(m.total()) {
            if let Some(Value::String(s)) = m.value(r, c) {
                units = units.max(text_units(&plain_display(s)));
            }
        }
        drop(m);
        let z = crate::app::theme::zoom();
        let w = (units * imp.char_w.get() + 20.0 * z).clamp(40.0 * z, 900.0 * z);
        if let Some(x) = imp.widths.borrow_mut().get_mut(c) {
            *x = w.round();
        }
        imp.layouts.borrow_mut().retain(|(_, cc), _| *cc != c);
        imp.geo_dirty.set(true);
        self.configure_adjustments();
        self.queue_draw();
    }

    fn on_key(&self, k: gdk::Key, st: gdk::ModifierType) -> glib::Propagation {
        if self.imp().editing.borrow().is_some() {
            return glib::Propagation::Proceed;
        }
        let g = self.geo();
        let ctrl = st.contains(gdk::ModifierType::CONTROL_MASK);
        let shift = st.contains(gdk::ModifierType::SHIFT_MASK);
        let lower = k.to_lower();
        // 快捷键
        if ctrl {
            if lower == gdk::Key::a {
                self.select_all();
                return glib::Propagation::Stop;
            }
            if lower == gdk::Key::c || lower == gdk::Key::Insert {
                self.emit(GridEvent::Copy);
                return glib::Propagation::Stop;
            }
            if lower == gdk::Key::v {
                self.emit(GridEvent::Paste);
                return glib::Propagation::Stop;
            }
            if lower == gdk::Key::z {
                self.undo();
                return glib::Propagation::Stop;
            }
            if k == gdk::Key::Return || k == gdk::Key::KP_Enter {
                self.emit(GridEvent::Submit);
                return glib::Propagation::Stop;
            }
        }
        if shift && k == gdk::Key::Insert {
            self.emit(GridEvent::Paste);
            return glib::Propagation::Stop;
        }
        if g.nrows == 0 || g.ncols == 0 {
            return glib::Propagation::Proceed;
        }
        let imp = self.imp();
        let (fr, fc) = imp.focus.get();
        let page = (((g.h - g.head_h) / g.row_h).floor() as i64 - 1).max(1);
        let target: Option<(i64, i64)> = match k {
            gdk::Key::Up | gdk::Key::KP_Up => Some(if ctrl { (0, fc as i64) } else { (fr as i64 - 1, fc as i64) }),
            gdk::Key::Down | gdk::Key::KP_Down => Some(if ctrl { (g.nrows as i64 - 1, fc as i64) } else { (fr as i64 + 1, fc as i64) }),
            gdk::Key::Left | gdk::Key::KP_Left => Some(if ctrl { (fr as i64, 0) } else { (fr as i64, fc as i64 - 1) }),
            gdk::Key::Right | gdk::Key::KP_Right => Some(if ctrl { (fr as i64, g.ncols as i64 - 1) } else { (fr as i64, fc as i64 + 1) }),
            gdk::Key::Page_Up | gdk::Key::KP_Page_Up => Some((fr as i64 - page, fc as i64)),
            gdk::Key::Page_Down | gdk::Key::KP_Page_Down => Some((fr as i64 + page, fc as i64)),
            gdk::Key::Home | gdk::Key::KP_Home => Some(if ctrl { (0, 0) } else { (fr as i64, 0) }),
            gdk::Key::End | gdk::Key::KP_End => Some(if ctrl { (g.nrows as i64 - 1, g.ncols as i64 - 1) } else { (fr as i64, g.ncols as i64 - 1) }),
            gdk::Key::Tab => Some((fr as i64, fc as i64 + 1)),
            gdk::Key::ISO_Left_Tab => Some((fr as i64, fc as i64 - 1)),
            _ => None,
        };
        if let Some((r, c)) = target {
            let r = r.clamp(0, g.nrows as i64 - 1) as usize;
            let c = c.clamp(0, g.ncols as i64 - 1) as usize;
            let tab = k == gdk::Key::Tab || k == gdk::Key::ISO_Left_Tab;
            if shift && !tab {
                let a = imp.anchor.get();
                self.set_active_range(a, (r, c), false);
            } else {
                self.select_single((r, c));
            }
            self.scroll_to(r, c);
            self.update_im_cursor();
            self.queue_draw();
            self.emit(GridEvent::Selection);
            return glib::Propagation::Stop;
        }
        match k {
            gdk::Key::Return | gdk::Key::KP_Enter | gdk::Key::F2 => {
                self.start_edit(fr, fc, None);
                glib::Propagation::Stop
            }
            gdk::Key::Escape => {
                self.select_single((fr, fc));
                self.queue_draw();
                glib::Propagation::Stop
            }
            gdk::Key::Delete | gdk::Key::KP_Delete | gdk::Key::BackSpace => {
                self.set_null_selected();
                glib::Propagation::Stop
            }
            _ => glib::Propagation::Proceed,
        }
    }

    /// 输入法提交的文字（包括普通按键）：开始编辑并带上这段文字。
    fn on_text_typed(&self, text: &str) {
        if self.imp().editing.borrow().is_some() || text.is_empty() {
            return;
        }
        if text.chars().all(|c| c.is_control()) {
            return;
        }
        let (fr, fc) = self.imp().focus.get();
        let g = self.geo();
        if fr < g.nrows && fc < g.ncols {
            self.start_edit(fr, fc, Some(text.to_string()));
        }
    }

    fn update_im_cursor(&self) {
        let imp = self.imp();
        let Some(im) = imp.im.borrow().clone() else { return };
        let g = self.geo();
        let (fr, fc) = imp.focus.get();
        if fr >= g.nrows || fc >= g.ncols {
            return;
        }
        let x = g.col_x(fc);
        let y = g.row_y(fr);
        im.set_cursor_location(&gdk::Rectangle::new(x as i32, y as i32, g.col_w(fc) as i32, g.row_h as i32));
    }

    // ---------- 改值 ----------

    pub fn set_value(&self, r: usize, c: usize, v: Value) -> bool {
        let ok = self.imp().model.borrow_mut().set_value(r, c, v, true);
        if ok {
            self.invalidate_cell(r, c);
            self.emit(GridEvent::Changed);
        }
        ok
    }

    /// 把选中的单元格置为 NULL（不可空的列置为空串）。
    pub fn set_null_selected(&self) {
        let cells = self.selected_cells();
        let mut changed = false;
        {
            let mut m = self.imp().model.borrow_mut();
            for (r, c) in &cells {
                let v = if m.cols.get(*c).and_then(|col| col.nullable) == Some(false) { Value::String(String::new()) } else { Value::Null };
                changed |= m.set_value(*r, *c, v, true);
            }
        }
        if changed {
            self.imp().layouts.borrow_mut().clear();
            self.queue_draw();
            self.emit(GridEvent::Changed);
        }
    }

    /// 置为默认值；文档结果里是「删除字段」（提交为 {"$none": true}）。
    pub fn set_default_selected(&self) {
        let cells = self.selected_cells();
        let mut changed = false;
        {
            let mut m = self.imp().model.borrow_mut();
            let v = if m.doc_mode() { json!({"$none": true}) } else { json!({"$default": true}) };
            for (r, c) in &cells {
                changed |= m.set_value(*r, *c, v.clone(), true);
            }
        }
        if changed {
            self.imp().layouts.borrow_mut().clear();
            self.queue_draw();
            self.emit(GridEvent::Changed);
        }
    }

    pub fn revert_selected(&self) {
        let cells = self.selected_cells();
        {
            let mut m = self.imp().model.borrow_mut();
            for (r, c) in &cells {
                m.revert_cell(*r, *c);
            }
        }
        self.imp().layouts.borrow_mut().clear();
        self.queue_draw();
        self.emit(GridEvent::Changed);
    }

    pub fn undo(&self) {
        let pos = self.imp().model.borrow_mut().undo();
        if let Some((r, c)) = pos {
            self.imp().layouts.borrow_mut().remove(&(r, c));
            let g = self.geo();
            let dc = g.vis.iter().position(|x| *x == c).unwrap_or(0);
            let p = if g.transposed { (dc, r) } else { (r, dc) };
            self.select_single(p);
            self.scroll_to(p.0, p.1);
            self.queue_draw();
            self.emit(GridEvent::Changed);
        }
    }

    pub fn add_row(&self, copy_from: Option<usize>) -> Option<usize> {
        let r = self.imp().model.borrow_mut().add_row(copy_from)?;
        self.imp().geo_dirty.set(true);
        self.configure_adjustments();
        let g = self.geo();
        let p = if g.transposed { (0, r) } else { (r, 0) };
        self.select_single(p);
        self.scroll_to(p.0, p.1);
        self.queue_draw();
        self.emit(GridEvent::Changed);
        Some(r)
    }

    pub fn delete_selected_rows(&self) {
        let rows = self.selected_rows();
        self.imp().model.borrow_mut().delete_rows(&rows);
        self.imp().layouts.borrow_mut().clear();
        self.imp().geo_dirty.set(true);
        self.clamp_selection();
        self.configure_adjustments();
        self.queue_draw();
        self.emit(GridEvent::Changed);
    }

    pub fn revert_all(&self) {
        self.cancel_edit();
        self.imp().model.borrow_mut().revert_all();
        self.imp().layouts.borrow_mut().clear();
        self.imp().geo_dirty.set(true);
        self.clamp_selection();
        self.configure_adjustments();
        self.queue_draw();
        self.emit(GridEvent::Changed);
    }

    /// 从表格软件粘贴的二维文本：单个值且选了一块区域时填满选区，否则从选区左上角开始铺，超出现有行时追加新行。
    pub fn paste_matrix(&self, data: Vec<Vec<String>>) -> usize {
        if data.is_empty() {
            return 0;
        }
        let g = self.geo();
        let rg = self.imp().ranges.borrow().last().copied().unwrap_or(Range { r0: 0, c0: 0, r1: 0, c1: 0 });
        if data.len() == 1 && data[0].len() == 1 && (rg.r1 > rg.r0 || rg.c1 > rg.c0) {
            let v = data[0][0].clone();
            let sel = self.selected_cells();
            let mut skipped = 0;
            {
                let mut m = self.imp().model.borrow_mut();
                for (r, c) in sel {
                    if !paste_one(&mut m, r, c, &v) {
                        skipped += 1;
                    }
                }
            }
            if skipped > 0 {
                crate::widgets::util::toast_error(&crate::trf!("grid.pasteSkipped", n = skipped));
            }
            self.imp().layouts.borrow_mut().clear();
            self.queue_draw();
            self.emit(GridEvent::Changed);
            return 1;
        }
        let mut skipped = 0;
        if g.transposed {
            // 转置时按显示方向铺：显示行 = 列
            let mut m = self.imp().model.borrow_mut();
            for (i, line) in data.iter().enumerate() {
                let dr = rg.r0 + i;
                if dr >= g.nrows {
                    break;
                }
                for (j, v) in line.iter().enumerate() {
                    let r = rg.c0 + j;
                    if r >= m.total() {
                        break;
                    }
                    let c = g.vis[dr];
                    paste_one(&mut m, r, c, v);
                }
            }
        } else {
            let mut m = self.imp().model.borrow_mut();
            for (i, line) in data.iter().enumerate() {
                let mut r = rg.r0 + i;
                if r >= m.total() {
                    match m.add_row(None) {
                        Some(nr) => r = nr,
                        None => break,
                    }
                }
                for (j, v) in line.iter().enumerate() {
                    let dc = rg.c0 + j;
                    if dc >= g.ncols {
                        break;
                    }
                    let c = g.vis[dc];
                    if !paste_one(&mut m, r, c, v) {
                        skipped += 1;
                    }
                }
            }
        }
        if skipped > 0 {
            crate::widgets::util::toast_error(&crate::trf!("grid.pasteSkipped", n = skipped));
        }
        let rows = data.len();
        let cols = data.iter().map(|d| d.len()).max().unwrap_or(1);
        self.imp().layouts.borrow_mut().clear();
        self.imp().geo_dirty.set(true);
        self.configure_adjustments();
        let g = self.geo();
        let end = ((rg.r0 + rows - 1).min(g.nrows.saturating_sub(1)), (rg.c0 + cols - 1).min(g.ncols.saturating_sub(1)));
        self.set_active_range((rg.r0, rg.c0), end, false);
        self.queue_draw();
        self.emit(GridEvent::Changed);
        rows
    }

    // ---------- 编辑 ----------

    pub fn is_editing(&self) -> bool {
        self.imp().editing.borrow().is_some()
    }

    /// 在显示单元格 (dr, dc) 开始编辑；`initial` 为直接打字带来的文字。
    pub fn start_edit(&self, dr: usize, dc: usize, initial: Option<String>) {
        let g = self.geo();
        if dr >= g.nrows || dc >= g.ncols {
            return;
        }
        let (r, c) = g.data(dr, dc);
        let (editable, v, kind, enums, doc) = {
            let m = self.imp().model.borrow();
            let deleted = m.row_state(r) == RowState::Deleted;
            let col = m.cols.get(c).cloned().unwrap_or_default();
            (m.cell_editable(r, c) && !deleted, m.value(r, c).cloned().unwrap_or(Value::Null), col.kind.clone(), col.enum_values.clone(), m.doc_mode())
        };
        if !editable {
            return;
        }
        // 文档结果：特殊类型（$ext）、没有的字段（$none）、$json 的标量在格子里直接改；$json 的对象与数组在值面板里按 JSON 改
        let doc_inline = doc
            && (cells::is_ext_cell(&v) || cells::is_none_cell(&v) || v.as_object().and_then(|o| o.get("$json")).map(|j| !j.is_object() && !j.is_array()).unwrap_or(false));
        let needs_panel = !doc_inline
            && (match &v {
                Value::Object(_) => !is_default(&v),
                Value::String(s) => s.contains('\n') || (kind == "text" && s.chars().count() > 200),
                _ => false,
            } || kind == "json"
                || kind == "binary");
        if needs_panel {
            self.emit(GridEvent::OpenValue(r, c));
            return;
        }
        self.select_single((dr, dc));
        self.scroll_to(dr, dc);
        if let Some(im) = self.imp().im.borrow().as_ref() {
            im.reset();
            im.focus_out();
        }
        self.imp().preedit.borrow_mut().clear();
        let current = if doc {
            cells::edit_text(&v)
        } else {
            match &v {
                Value::Null => String::new(),
                Value::String(s) => s.clone(),
                o if is_default(o) => String::new(),
                o => o.to_string(),
            }
        };
        let ed = if !enums.is_empty() {
            let mut choices = enums.clone();
            if !choices.contains(&current) && !current.is_empty() {
                choices.insert(0, current.clone());
            }
            let labels: Vec<&str> = choices.iter().map(String::as_str).collect();
            let dd = gtk::DropDown::from_strings(&labels);
            if let Some(i) = choices.iter().position(|x| *x == current) {
                dd.set_selected(i as u32);
            }
            let w = self.downgrade();
            dd.connect_selected_notify(move |_| {
                if let Some(w) = w.upgrade() {
                    glib::idle_add_local_once(move || w.commit_edit(None));
                }
            });
            Editing { r, c, widget: dd.clone().upcast(), entry: None, choices, dropdown: Some(dd) }
        } else {
            let e = gtk::Entry::new();
            e.add_css_class("lemi-grid-editor");
            e.set_has_frame(false);
            let text = initial.clone().unwrap_or(current);
            e.set_text(&text);
            let w = self.downgrade();
            let keys = gtk::EventControllerKey::new();
            keys.set_propagation_phase(gtk::PropagationPhase::Capture);
            keys.connect_key_pressed(move |_, k, _, st| {
                let Some(w) = w.upgrade() else { return glib::Propagation::Proceed };
                let shift = st.contains(gdk::ModifierType::SHIFT_MASK);
                match k {
                    gdk::Key::Return | gdk::Key::KP_Enter => {
                        if st.contains(gdk::ModifierType::CONTROL_MASK) {
                            w.commit_edit(None);
                            w.emit(GridEvent::Submit);
                        } else {
                            w.commit_edit(Some(if shift { (-1, 0) } else { (1, 0) }));
                        }
                        glib::Propagation::Stop
                    }
                    gdk::Key::Tab => {
                        w.commit_edit(Some((0, 1)));
                        glib::Propagation::Stop
                    }
                    gdk::Key::ISO_Left_Tab => {
                        w.commit_edit(Some((0, -1)));
                        glib::Propagation::Stop
                    }
                    gdk::Key::Escape => {
                        w.cancel_edit();
                        glib::Propagation::Stop
                    }
                    _ => glib::Propagation::Proceed,
                }
            });
            e.add_controller(keys);
            let focus = gtk::EventControllerFocus::new();
            let w = self.downgrade();
            focus.connect_leave(move |_| {
                if let Some(w) = w.upgrade() {
                    glib::idle_add_local_once(move || {
                        // 焦点去了别处（不是回到表格本身）时提交
                        if w.imp().editing.borrow().is_some() {
                            w.commit_edit(None);
                        }
                    });
                }
            });
            e.add_controller(focus);
            Editing { r, c, widget: e.clone().upcast(), entry: Some(e), choices: Vec::new(), dropdown: None }
        };
        ed.widget.set_parent(self);
        let widget = ed.widget.clone();
        let entry = ed.entry.clone();
        self.imp().editing.replace(Some(ed));
        self.place_editor();
        widget.grab_focus();
        if let Some(e) = entry {
            if initial.is_some() {
                e.set_position(-1);
            } else {
                e.select_region(0, -1);
            }
        }
        self.queue_draw();
    }

    /// 编辑框跟着单元格走（滚动、调列宽时）。
    pub fn place_editor(&self) {
        let imp = self.imp();
        let ed = imp.editing.borrow();
        let Some(ed) = ed.as_ref() else { return };
        let g = self.geo();
        let dc = g.vis.iter().position(|x| *x == ed.c);
        let (dr, dc) = match (g.transposed, dc) {
            (false, Some(dc)) => (ed.r, dc),
            (true, Some(dc)) => (dc, ed.r),
            _ => return,
        };
        let x = g.col_x(dc);
        let y = g.row_y(dr);
        let z = crate::app::theme::zoom();
        let w = g.col_w(dc).max(140.0 * z);
        let (_, nat_h, _, _) = ed.widget.measure(gtk::Orientation::Vertical, w as i32);
        let h = (g.row_h as i32).max(nat_h.min(g.row_h as i32 + 8));
        let yy = y - ((h as f64 - g.row_h) / 2.0).max(0.0);
        let (min_w, _, _, _) = ed.widget.measure(gtk::Orientation::Horizontal, -1);
        ed.widget.size_allocate(&gtk::Allocation::new(x as i32, yy as i32, (w as i32).max(min_w), h), -1);
    }

    pub fn commit_edit(&self, move_by: Option<(i32, i32)>) {
        let imp = self.imp();
        if imp.ending.get() {
            return;
        }
        let Some(ed) = imp.editing.borrow_mut().take() else { return };
        imp.ending.set(true);
        let text = if let Some(e) = &ed.entry {
            Some(e.text().to_string())
        } else {
            ed.dropdown.as_ref().and_then(|dd| ed.choices.get(dd.selected() as usize).cloned())
        };
        ed.widget.unparent();
        let doc = imp.model.borrow().doc_mode();
        if let (Some(text), true) = (text.clone(), doc) {
            let cur = imp.model.borrow().value(ed.r, ed.c).cloned().unwrap_or(Value::Null);
            match cells::doc_edited_value(&cur, &text) {
                Ok(Some(v)) => {
                    self.set_value(ed.r, ed.c, v);
                }
                Ok(None) => {}
                Err((key, typ)) => crate::widgets::util::toast_error(&crate::core::tr(&key).replace("{type}", &typ)),
            }
        } else if let Some(text) = text {
            let (cur, is_enum) = {
                let m = imp.model.borrow();
                (m.value(ed.r, ed.c).cloned().unwrap_or(Value::Null), ed.dropdown.is_some())
            };
            let was: Option<String> = match &cur {
                Value::Null => None,
                v if is_default(v) => None,
                Value::String(s) => Some(s.clone()),
                o => Some(o.to_string()),
            };
            let unchanged = was.as_deref() == Some(text.as_str()) || (was.is_none() && text.is_empty() && !is_enum);
            if !unchanged {
                self.set_value(ed.r, ed.c, Value::String(text));
            }
        }
        imp.ending.set(false);
        if let Some((dr, dc)) = move_by {
            let g = self.geo();
            let (fr, fc) = imp.focus.get();
            let r = (fr as i64 + dr as i64).clamp(0, g.nrows.saturating_sub(1) as i64) as usize;
            let c = (fc as i64 + dc as i64).clamp(0, g.ncols.saturating_sub(1) as i64) as usize;
            self.select_single((r, c));
            self.scroll_to(r, c);
        }
        self.grab_focus();
        self.queue_draw();
    }

    pub fn cancel_edit(&self) {
        let imp = self.imp();
        let ed = imp.editing.borrow_mut().take();
        if let Some(ed) = ed {
            imp.ending.set(true);
            ed.widget.unparent();
            imp.ending.set(false);
            self.grab_focus();
            self.queue_draw();
        }
    }

    // ---------- 显示文本 ----------

    /// 单元格的显示文本；扩展编码向核心要（`grid.cell_text`），回来之前先显示「…」。
    fn display_text(&self, v: &Value, kind: &str) -> (String, bool, bool) {
        match v {
            Value::Null => (self.imp().null_text.borrow().clone(), true, false),
            Value::String(s) => (plain_display(s), false, false),
            Value::Bool(b) => (b.to_string(), false, false),
            Value::Number(n) => (n.to_string(), false, false),
            o if is_default(o) => ("DEFAULT".into(), false, true),
            o => {
                let key = format!("{kind}\u{0}{o}");
                if let Some((s, special)) = self.imp().display.borrow().get(&key) {
                    return (s.clone(), false, *special);
                }
                self.request_display(key, o.clone(), kind);
                ("…".into(), false, true)
            }
        }
    }

    fn request_display(&self, key: String, v: Value, kind: &str) {
        let imp = self.imp();
        if !imp.pending.borrow_mut().insert(key.clone()) {
            return;
        }
        let display = imp.display.clone();
        let pending = imp.pending.clone();
        let w = self.downgrade();
        crate::core::rpc::rpc().call("grid.cell_text", json!({"value": v, "kind": kind}), move |res| {
            pending.borrow_mut().remove(&key);
            // style：null（灰色斜体）/ special（紫色）/ none（文档里没有这个字段，显示为空）/ 空串（普通）
            let (text, special) = match res {
                Ok(r) => (
                    r.get("display").and_then(Value::as_str).or_else(|| r.get("text").and_then(Value::as_str)).unwrap_or("").to_string(),
                    r.get("style").and_then(Value::as_str).map(|s| s == "special").unwrap_or(true),
                ),
                Err(_) => (v.to_string(), true),
            };
            let mut d = display.borrow_mut();
            if d.len() > 20000 {
                d.clear();
            }
            d.insert(key, (plain_display(&text), special));
            drop(d);
            if let Some(w) = w.upgrade() {
                w.imp().layouts.borrow_mut().clear();
                w.queue_draw();
            }
        });
    }

    // ---------- 绘制 ----------

    fn layout_for(&self, key: (usize, usize), text: &str, max_w: i32, font: &pango::FontDescription) -> pango::Layout {
        let imp = self.imp();
        let mut cache = imp.layouts.borrow_mut();
        if let Some(cl) = cache.get_mut(&key) {
            if cl.text == text {
                if cl.width != max_w {
                    cl.layout.set_width(max_w * pango::SCALE);
                    cl.width = max_w;
                }
                return cl.layout.clone();
            }
        }
        if cache.len() > 30000 {
            cache.clear();
        }
        let l = self.create_pango_layout(Some(text));
        l.set_font_description(Some(font));
        l.set_single_paragraph_mode(true);
        l.set_ellipsize(pango::EllipsizeMode::End);
        l.set_width(max_w * pango::SCALE);
        cache.insert(key, CachedLayout { text: text.to_string(), width: max_w, layout: l.clone() });
        l
    }

    fn misc_layout(&self, key: &str, text: &str, font: &pango::FontDescription, max_w: i32) -> pango::Layout {
        let imp = self.imp();
        let mut cache = imp.misc_layouts.borrow_mut();
        let k = format!("{key}\u{0}{max_w}");
        if let Some(l) = cache.get(&k) {
            return l.clone();
        }
        if cache.len() > 4000 {
            cache.clear();
        }
        let l = self.create_pango_layout(Some(text));
        l.set_font_description(Some(font));
        l.set_single_paragraph_mode(true);
        if max_w > 0 {
            l.set_ellipsize(pango::EllipsizeMode::End);
            l.set_width(max_w * pango::SCALE);
        }
        cache.insert(k, l.clone());
        l
    }

    fn draw_layout(snapshot: &gtk::Snapshot, l: &pango::Layout, x: f64, y: f64, color: &gdk::RGBA) {
        snapshot.save();
        snapshot.translate(&graphene::Point::new(x as f32, y as f32));
        snapshot.append_layout(l, color);
        snapshot.restore();
    }

    fn draw(&self, snapshot: &gtk::Snapshot) {
        self.ensure_fonts();
        let g = self.geo();
        let imp = self.imp();
        let z = crate::app::theme::zoom();
        let bg = palette::color("bg");
        let text = palette::color("text");
        let text2 = palette::color("text_secondary");
        let border = palette::color("border");
        let head_bg = palette::color("bg_alt");
        let sel = rgba_alpha(palette::color("selection"), 0.25);
        let accent = palette::color("accent");
        let modified = rgba_alpha(palette::color("grid_modified"), 0.22);
        let inserted = rgba_alpha(palette::color("grid_inserted"), 0.14);
        let deleted = rgba_alpha(palette::color("grid_deleted"), 0.12);
        let null_c = palette::color("grid_null");
        let special_c = palette::try_color("syntax.string").unwrap_or_else(|| palette::color("info"));
        let zebra = gdk::RGBA::new(text.red(), text.green(), text.blue(), 0.022);
        let none_bg = gdk::RGBA::new(text.red(), text.green(), text.blue(), 0.05);
        let pad = (8.0 * z).round();

        snapshot.append_color(&bg, &rect(0.0, 0.0, g.w, g.h));

        let cell_font = imp.cell_font.borrow().clone();
        let head_font = imp.head_font.borrow().clone();
        let small_font = imp.small_font.borrow().clone();
        let (r0, r1) = g.visible_rows();
        let (sc0, sc1) = g.visible_scroll_cols();
        let focused = self.has_focus() || self.is_editing();
        let (fr, fc) = imp.focus.get();
        let m = imp.model.borrow();

        // 单元格：先画可滚动列，再画冻结列（盖在上面）
        let body = rect(g.gutter_w, g.head_h, g.w - g.gutter_w, g.h - g.head_h);
        snapshot.push_clip(&body);
        let draw_cols = |cols: &mut dyn Iterator<Item = usize>| {
            for dc in cols {
                let x = g.col_x(dc);
                let cw = g.col_w(dc);
                for dr in r0..r1 {
                    let y = g.row_y(dr);
                    let (r, c) = g.data(dr, dc);
                    let state = m.row_state(r);
                    // 底色
                    if r % 2 == 1 && !g.transposed {
                        snapshot.append_color(&zebra, &rect(x, y, cw, g.row_h));
                    }
                    match state {
                        RowState::Inserted => snapshot.append_color(&inserted, &rect(x, y, cw, g.row_h)),
                        RowState::Deleted => snapshot.append_color(&deleted, &rect(x, y, cw, g.row_h)),
                        _ => {}
                    }
                    if m.is_edited(r, c) {
                        snapshot.append_color(&modified, &rect(x, y, cw, g.row_h));
                    }
                    if self.in_selection(dr, dc) {
                        snapshot.append_color(&sel, &rect(x, y, cw, g.row_h));
                    }
                    // 文字
                    let v = m.value(r, c).cloned().unwrap_or(Value::Null);
                    let kind = m.cols.get(c).map(|x| x.kind.as_str()).unwrap_or("");
                    let numeric = m.cols.get(c).map(|x| x.numeric).unwrap_or(false) || cells::is_numeric_cell(&v);
                    if cells::is_none_cell(&v) {
                        // 文档里没有这个字段：淡淡的凹陷底色，与 NULL 区分
                        snapshot.append_color(&none_bg, &rect(x, y, cw, g.row_h));
                    }
                    let (t, is_null, special) = self.display_text(&v, kind);
                    let maxw = (cw - pad * 2.0).max(4.0) as i32;
                    let layout = self.layout_for((r, c), &t, maxw, &cell_font);
                    let (lw, lh) = layout.pixel_size();
                    let ty = y + ((g.row_h - lh as f64) / 2.0).floor();
                    let tx = if numeric && (lw as f64) < cw - pad * 2.0 { x + cw - pad - lw as f64 } else { x + pad };
                    let color = if state == RowState::Deleted {
                        text2
                    } else if is_null {
                        null_c
                    } else if special {
                        special_c
                    } else {
                        text
                    };
                    snapshot.push_clip(&rect(x + 1.0, y, cw - 2.0, g.row_h));
                    Self::draw_layout(snapshot, &layout, tx, ty, &color);
                    if state == RowState::Deleted {
                        snapshot.append_color(&text2, &rect(tx, y + (g.row_h / 2.0).floor(), (lw as f64).min(cw - pad * 2.0), 1.0));
                    }
                    snapshot.pop();
                    // 格线
                    snapshot.append_color(&border, &rect(x + cw - 1.0, y, 1.0, g.row_h));
                    snapshot.append_color(&border, &rect(x, y + g.row_h - 1.0, cw, 1.0));
                }
            }
        };
        draw_cols(&mut (sc0..sc1));
        if g.frozen > 0 {
            snapshot.append_color(&bg, &rect(g.gutter_w, g.head_h, g.frozen_w, g.h - g.head_h));
            draw_cols(&mut (0..g.frozen));
            // 冻结分隔线
            snapshot.append_color(&palette::with_alpha(&text2, 0.5), &rect(g.gutter_w + g.frozen_w - 1.0, g.head_h, 1.0, g.h - g.head_h));
        }
        // 焦点框与组字
        if fr < g.nrows && fc < g.ncols && fr >= r0 && fr < r1 {
            let x = g.col_x(fc);
            let y = g.row_y(fr);
            let cw = g.col_w(fc);
            let visible = g.is_frozen(fc) || x + cw > g.gutter_w + g.frozen_w;
            if visible {
                let color = if focused { accent } else { palette::with_alpha(&accent, 0.45) };
                let rr = gsk::RoundedRect::from_rect(rect(x, y, cw - 1.0, g.row_h - 1.0), 0.0);
                snapshot.append_border(&rr, &[2.0, 2.0, 2.0, 2.0], &[color, color, color, color]);
                let pre = imp.preedit.borrow().clone();
                if !pre.is_empty() {
                    snapshot.append_color(&bg, &rect(x + 2.0, y + 2.0, cw - 5.0, g.row_h - 5.0));
                    let l = self.create_pango_layout(Some(&pre));
                    l.set_font_description(Some(&cell_font));
                    let (lw, lh) = l.pixel_size();
                    let ty = y + ((g.row_h - lh as f64) / 2.0).floor();
                    Self::draw_layout(snapshot, &l, x + pad, ty, &text);
                    snapshot.append_color(&text, &rect(x + pad, ty + lh as f64, lw as f64, 1.0));
                }
            }
        }
        snapshot.pop();

        // 行号栏
        snapshot.push_clip(&rect(0.0, g.head_h, g.gutter_w, g.h - g.head_h));
        snapshot.append_color(&head_bg, &rect(0.0, g.head_h, g.gutter_w, g.h - g.head_h));
        let sel_rows: Vec<Range> = imp.ranges.borrow().clone();
        for dr in r0..r1 {
            let y = g.row_y(dr);
            let row_sel = sel_rows.iter().any(|r| dr >= r.r0 && dr <= r.r1);
            if row_sel {
                snapshot.append_color(&sel, &rect(0.0, y, g.gutter_w, g.row_h));
            }
            if g.transposed {
                let c = g.vis[dr];
                if let Some(col) = m.cols.get(c) {
                    let l = self.misc_layout(&format!("g{c}"), &col.name, &head_font, (g.gutter_w - pad * 2.0) as i32);
                    let (_, lh) = l.pixel_size();
                    let color = if m.cols.get(c).map(|x| x.pk).unwrap_or(false) { accent } else { text };
                    Self::draw_layout(snapshot, &l, pad, y + ((g.row_h - lh as f64) / 2.0).floor(), &color);
                }
            } else {
                let r = dr;
                let state = m.row_state(r);
                let num = if r < m.n0() { (r + 1 + imp.row_offset.get()).to_string() } else { String::new() };
                let l = self.misc_layout(&format!("n{num}"), &num, &small_font, 0);
                let (lw, lh) = l.pixel_size();
                let color = if dr == fr { text } else { text2 };
                Self::draw_layout(snapshot, &l, g.gutter_w - pad - lw as f64, y + ((g.row_h - lh as f64) / 2.0).floor(), &color);
                let mark = match state {
                    RowState::Inserted => Some(("+", palette::color("grid_inserted"))),
                    RowState::Deleted => Some(("−", palette::color("grid_deleted"))),
                    RowState::Modified => Some(("*", palette::color("grid_modified"))),
                    RowState::Clean => None,
                };
                if let Some((s, col)) = mark {
                    let col = gdk::RGBA::new(col.red(), col.green(), col.blue(), 1.0);
                    let l = self.misc_layout(&format!("m{s}"), s, &head_font, 0);
                    let (_, lh) = l.pixel_size();
                    Self::draw_layout(snapshot, &l, 5.0 * z, y + ((g.row_h - lh as f64) / 2.0).floor(), &col);
                }
            }
            snapshot.append_color(&border, &rect(0.0, y + g.row_h - 1.0, g.gutter_w, 1.0));
        }
        snapshot.pop();
        snapshot.append_color(&palette::with_alpha(&text2, 0.45), &rect(g.gutter_w - 1.0, 0.0, 1.0, g.h));

        // 表头
        snapshot.append_color(&head_bg, &rect(0.0, 0.0, g.w, g.head_h));
        let draw_head = |dc: usize| {
            let x = g.col_x(dc);
            let cw = g.col_w(dc);
            let col_sel = sel_rows.iter().any(|r| dc >= r.c0 && dc <= r.c1);
            if col_sel {
                snapshot.append_color(&sel, &rect(x, 0.0, cw, g.head_h));
            }
            if g.transposed {
                let r = dc;
                let num = if r < m.n0() { (r + 1 + imp.row_offset.get()).to_string() } else { "+".to_string() };
                let l = self.misc_layout(&format!("h{num}"), &num, &head_font, 0);
                let (_, lh) = l.pixel_size();
                Self::draw_layout(snapshot, &l, x + pad, ((g.head_h - lh as f64) / 2.0).floor(), &text2);
            } else {
                let (_, c) = g.data(0, dc);
                if let Some(col) = m.cols.get(c) {
                    let mut tx = x + pad;
                    snapshot.push_clip(&rect(x, 0.0, cw - 1.0, g.head_h));
                    let isz = (12.0 * z).round();
                    if col.pk {
                        let cr = snapshot.append_cairo(&rect(tx, (g.head_h - isz) / 2.0, isz, isz));
                        icons::draw(&cr, "key", tx, (g.head_h - isz) / 2.0, isz, &palette::color("warning"));
                        tx += isz + 4.0 * z;
                    }
                    let avail = (x + cw - pad - 18.0 * z - tx).max(8.0);
                    let name = self.misc_layout(&format!("c{c}"), &col.name, &head_font, (avail * 0.75).max(avail.min(60.0)) as i32);
                    let (nw, nh) = name.pixel_size();
                    let ny = ((g.head_h - nh as f64) / 2.0).floor();
                    Self::draw_layout(snapshot, &name, tx, ny, &text);
                    let rest = avail - nw as f64 - 6.0 * z;
                    if rest > 16.0 && !col.type_name.is_empty() {
                        let ty_l = self.misc_layout(&format!("t{c}"), &col.type_name.to_lowercase(), &small_font, rest as i32);
                        let (_, th) = ty_l.pixel_size();
                        Self::draw_layout(snapshot, &ty_l, tx + nw as f64 + 6.0 * z, ny + (nh - th) as f64 - 1.0, &text2);
                    }
                    // 排序标记
                    let sorted = imp.sort.borrow().as_ref().and_then(|(n, d)| if *n == col.origin { Some(*d) } else { None });
                    let ix = x + cw - 16.0 * z;
                    let iy = (g.head_h - isz) / 2.0;
                    let cr = snapshot.append_cairo(&rect(ix, iy, isz, isz));
                    match sorted {
                        Some(desc) => icons::draw(&cr, if desc { "arrow-down" } else { "arrow-up" }, ix, iy, isz, &accent),
                        None => icons::draw(&cr, "sort", ix, iy, isz, &palette::with_alpha(&text2, 0.55)),
                    }
                    snapshot.pop();
                }
            }
            snapshot.append_color(&border, &rect(x + cw - 1.0, 0.0, 1.0, g.head_h));
        };
        snapshot.push_clip(&rect(g.gutter_w + g.frozen_w, 0.0, (g.w - g.gutter_w - g.frozen_w).max(0.0), g.head_h));
        for dc in sc0..sc1 {
            draw_head(dc);
        }
        snapshot.pop();
        if g.frozen > 0 {
            snapshot.push_clip(&rect(g.gutter_w, 0.0, g.frozen_w, g.head_h));
            for dc in 0..g.frozen {
                draw_head(dc);
            }
            snapshot.pop();
        }
        snapshot.append_color(&palette::with_alpha(&text2, 0.45), &rect(0.0, g.head_h - 1.0, g.w, 1.0));
        // 左上角
        snapshot.append_color(&head_bg, &rect(0.0, 0.0, g.gutter_w - 1.0, g.head_h - 1.0));

        // 空表
        if m.total() == 0 && !m.cols.is_empty() {
            let l = self.create_pango_layout(Some(&tr("grid.noRows")));
            let (lw, _) = l.pixel_size();
            Self::draw_layout(snapshot, &l, ((g.w - lw as f64) / 2.0).max(8.0), g.head_h + 40.0 * z, &text2);
        }
        drop(m);

        // 编辑框
        if let Some(ed) = imp.editing.borrow().as_ref() {
            self.snapshot_child(&ed.widget, snapshot);
        }
    }
}

/// 粘贴一个值：文档结果的特殊类型与 $json 按编辑框的规则保持类型，不合法时跳过（返回 false）。
fn paste_one(m: &mut GridModel, r: usize, c: usize, text: &str) -> bool {
    if m.doc_mode() {
        let cur = m.value(r, c).cloned().unwrap_or(Value::Null);
        if cells::is_ext_cell(&cur) || cells::is_json_cell(&cur) {
            return match cells::doc_edited_value(&cur, text) {
                Ok(Some(v)) => {
                    m.set_value(r, c, v, true);
                    true
                }
                Ok(None) => true,
                Err(_) => false,
            };
        }
    }
    m.set_value(r, c, Value::String(text.to_string()), true);
    true
}
