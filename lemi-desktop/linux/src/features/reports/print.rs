//! 报告的 PDF 导出与打印（docs/desktop.md §8.10：PDF 由界面经系统打印输出原生排版的报告）。
//!
//! 先异步准备好全部内容（`md.parse` 的块结构、浅色主题下图表与图的绘制指令、浅色的代码配色），
//! 再在 GtkPrintOperation 的 begin-print 里按打印上下文（单位：点）排版分页，draw-page 逐页绘制：
//! 段落、列表、引用、代码块按行分页；表格按行分页并在每页重复表头；图表与图整体放在一页里（放不下时缩小）。
//! 导出文件用 `PrintOperationAction::Export` + `set_export_filename`，打印用系统的打印对话框。颜色一律用浅色（纸面）。

use std::cell::RefCell;
use std::collections::HashMap;
use std::path::Path;
use std::rc::Rc;

use gtk::prelude::*;
use gtk::{cairo, pango};
use serde_json::{json, Value};

use crate::core::api;
use crate::core::rpc::call;
use crate::core::tr;
use crate::trf;
use crate::widgets::scene::{self, Scene};

type Frag = Box<dyn Fn(&cairo::Context)>;

#[derive(Clone, Copy)]
struct Rgb(f64, f64, f64, f64);

const TEXT: Rgb = Rgb(0.169, 0.169, 0.165, 1.0);
const MUTED: Rgb = Rgb(0.42, 0.42, 0.40, 1.0);
const FAINT: Rgb = Rgb(0.60, 0.60, 0.58, 1.0);
const BORDER: Rgb = Rgb(0.216, 0.208, 0.184, 0.16);
const SOFT_BG: Rgb = Rgb(0.973, 0.973, 0.969, 1.0);
const QUOTE_BAR: Rgb = Rgb(0.216, 0.208, 0.184, 0.22);
const DANGER: Rgb = Rgb(0.83, 0.30, 0.28, 1.0);

fn set_rgb(cr: &cairo::Context, c: Rgb) {
    cr.set_source_rgba(c.0, c.1, c.2, c.3);
}

/// 排版前准备好的内容。
struct Doc {
    title: String,
    meta: String,
    blocks: Vec<Value>,
    snapshot: Value,
    /// 顶层块下标 → 图表 / 图的绘制指令（浅色）
    figures: HashMap<usize, Result<Scene, String>>,
    /// 浅色主题下的代码配色（syntax.<类型> → 颜色）
    syntax: HashMap<String, Rgb>,
    sans: String,
    mono: String,
}

fn parse_color(s: &str) -> Option<Rgb> {
    crate::core::palette::parse(s).map(|c| Rgb(c.red() as f64, c.green() as f64, c.blue() as f64, c.alpha() as f64))
}

/// 图表或图（kind = mermaid）的绘制指令，浅色、按导出 HTML 的 760 宽。
async fn render_scene(chart: &Value) -> Result<Scene, String> {
    let mermaid = chart.get("kind").and_then(Value::as_str) == Some("mermaid") || (chart.get("option").is_none() && chart.get("code").is_some());
    let r = if mermaid {
        let code = chart.get("code").and_then(Value::as_str).or_else(|| chart.get("diagram").and_then(|d| d.get("code")).and_then(Value::as_str)).unwrap_or("");
        call("render.mermaid", json!({"code": code, "theme": "light", "max_width": 760})).await
    } else {
        call("render.chart", json!({"chart": chart, "width": 760, "height": 380, "theme": "light"})).await
    };
    match r {
        Ok(v) => {
            let s = v.get("scene").unwrap_or(&v);
            let sc = Scene::parse(s);
            if sc.w <= 0.0 || sc.h <= 0.0 {
                Err("empty scene".into())
            } else {
                Ok(sc)
            }
        }
        Err(e) => Err(e.text()),
    }
}

async fn prepare(report: &Value) -> Result<Rc<Doc>, String> {
    let body = api::s(report, "body");
    let parsed = call("md.parse", json!({"text": body, "lang_tokens": true})).await.map_err(|e| e.text())?;
    let blocks: Vec<Value> = parsed.get("blocks").and_then(Value::as_array).cloned().unwrap_or_default();
    let snapshot = report.get("snapshot").cloned().filter(|s| s.is_object()).unwrap_or_else(|| json!({}));
    let mut figures = HashMap::new();
    for (i, b) in blocks.iter().enumerate() {
        match api::s(b, "t") {
            "mermaid" => {
                figures.insert(i, render_scene(&json!({"kind": "mermaid", "code": api::s(b, "code")})).await);
            }
            "lemi" => {
                let kind = api::s(b, "kind");
                let key = match kind {
                    "chart" => "charts",
                    "diagram" => "diagrams",
                    _ => continue,
                };
                if let Some(c) = snapshot.get(key).and_then(|m| m.get(api::s(b, "id"))) {
                    figures.insert(i, render_scene(c).await);
                }
            }
            _ => {}
        }
    }
    let mut syntax = HashMap::new();
    if let Ok(p) = call("core.palette", json!({"theme": "light"})).await {
        let root = p.get("colors").unwrap_or(&p);
        if let Some(m) = root.as_object() {
            for (k, v) in m {
                if let (Some(kind), Some(c)) = (k.strip_prefix("syntax."), v.as_str().and_then(parse_color)) {
                    syntax.insert(kind.to_string(), c);
                }
            }
            if let Some(sy) = m.get("syntax").and_then(Value::as_object) {
                for (k, v) in sy {
                    if let Some(c) = v.as_str().and_then(parse_color) {
                        syntax.insert(k.clone(), c);
                    }
                }
            }
        }
    }
    let fonts = crate::core::metrics::fonts();
    Ok(Rc::new(Doc {
        title: api::s(report, "title").to_string(),
        meta: trf!("reports.updatedAt", t = crate::widgets::util::format_time(api::i(report, "updated_at"))),
        blocks,
        snapshot,
        figures,
        syntax,
        sans: fonts.family,
        mono: fonts.mono_family,
    }))
}

fn page_setup() -> gtk::PageSetup {
    let ps = gtk::PageSetup::new();
    if crate::core::strings::is_zh() {
        ps.set_paper_size(&gtk::PaperSize::new(Some(gtk::PAPER_NAME_A4.as_str())));
    }
    ps.set_top_margin(16.0, gtk::Unit::Mm);
    ps.set_bottom_margin(14.0, gtk::Unit::Mm);
    ps.set_left_margin(18.0, gtk::Unit::Mm);
    ps.set_right_margin(18.0, gtk::Unit::Mm);
    ps
}

fn operation(doc: Rc<Doc>) -> (gtk::PrintOperation, Rc<RefCell<usize>>) {
    let op = gtk::PrintOperation::new();
    op.set_unit(gtk::Unit::Points);
    op.set_job_name(&doc.title);
    op.set_default_page_setup(Some(&page_setup()));
    op.set_embed_page_setup(true);
    let pages: Rc<RefCell<Vec<Vec<Frag>>>> = Rc::new(RefCell::new(Vec::new()));
    let count = Rc::new(RefCell::new(0usize));
    {
        let pages = pages.clone();
        let count = count.clone();
        op.connect_begin_print(move |op, ctx| {
            let ps = layout(&doc, ctx);
            *count.borrow_mut() = ps.len();
            op.set_n_pages(ps.len().max(1) as i32);
            *pages.borrow_mut() = ps;
        });
    }
    {
        let pages = pages.clone();
        op.connect_draw_page(move |_, ctx, n| {
            let cr = ctx.cairo_context();
            let ps = pages.borrow();
            let Some(frags) = ps.get(n as usize) else { return };
            for f in frags {
                let _ = cr.save();
                f(&cr);
                let _ = cr.restore();
            }
            // 页码
            let total = ps.len();
            let l = ctx.create_pango_layout();
            l.set_font_description(Some(&font(&crate::core::metrics::fonts().family, 8.0, false)));
            l.set_text(&format!("{} / {}", n + 1, total));
            let (tw, _) = l.size();
            set_rgb(&cr, FAINT);
            cr.move_to((ctx.width() - tw as f64 / pango::SCALE as f64) / 2.0, ctx.height() - 10.0);
            pangocairo::functions::show_layout(&cr, &l);
        });
    }
    (op, count)
}

/// 异步运行打印操作（不嵌套主循环），等到 done。
async fn run_op(op: &gtk::PrintOperation, action: gtk::PrintOperationAction, parent: Option<&gtk::Window>) -> Result<gtk::PrintOperationResult, String> {
    op.set_allow_async(true);
    let (tx, rx) = async_channel::bounded::<gtk::PrintOperationResult>(1);
    op.connect_done(move |_, res| {
        let _ = tx.try_send(res);
    });
    let res = match op.run(action, parent) {
        Ok(gtk::PrintOperationResult::InProgress) => rx.recv().await.map_err(|e| e.to_string())?,
        Ok(r) => r,
        Err(e) => return Err(e.to_string()),
    };
    if res == gtk::PrintOperationResult::Error {
        return Err(op.error().map(|e| e.to_string()).unwrap_or_else(|| "print error".into()));
    }
    Ok(res)
}

/// 导出 PDF 到 `dest`（不显示对话框）。返回前文件已经写好。
pub async fn export_pdf(_server: &str, report: &Value, dest: &Path) -> Result<(), String> {
    let doc = prepare(report).await?;
    let (op, count) = operation(doc);
    op.set_export_filename(dest);
    let parent = crate::app::main_window();
    run_op(&op, gtk::PrintOperationAction::Export, parent.as_ref()).await?;
    if *count.borrow() == 0 {
        return Err("no pages".into());
    }
    Ok(())
}

/// 系统打印对话框（可以选打印机，也可以打印到文件）。
pub async fn print_dialog(parent: Option<&gtk::Window>, _server: &str, report: &Value) -> Result<(), String> {
    let doc = prepare(report).await?;
    let (op, _) = operation(doc);
    let parent = parent.cloned().or_else(crate::app::main_window);
    run_op(&op, gtk::PrintOperationAction::PrintDialog, parent.as_ref()).await.map(|_| ())
}

// ---------- 排版 ----------

fn font(family: &str, pt: f64, mono: bool) -> pango::FontDescription {
    let mut d = pango::FontDescription::new();
    d.set_family(if mono && family.is_empty() { "Monospace" } else { family });
    d.set_size((pt * pango::SCALE as f64) as i32);
    d
}

fn esc(s: &str) -> String {
    gtk::glib::markup_escape_text(s).to_string()
}

/// 行内元素 → Pango 标记（纸面配色；链接画成带下划线的蓝字）。
fn inline(inl: &[Value], mono: &str) -> String {
    let mut out = String::new();
    for i in inl {
        let s = api::s(i, "s");
        let kids = api::arr(i, "inl");
        match api::s(i, "t") {
            "text" => out.push_str(&esc(s)),
            "b" => out.push_str(&format!("<b>{}</b>", inline(kids, mono))),
            "i" => out.push_str(&format!("<i>{}</i>", inline(kids, mono))),
            "del" => out.push_str(&format!("<s>{}</s>", inline(kids, mono))),
            "code" => out.push_str(&format!("<span font_family=\"{}\" size=\"90%\" background=\"#ebeae6\" foreground=\"#c4554d\">{}</span>", esc(mono), esc(s))),
            "a" => {
                let href = api::s(i, "href");
                let inner = if kids.is_empty() { esc(href) } else { inline(kids, mono) };
                out.push_str(&format!("<span foreground=\"#2e6bd9\" underline=\"single\">{inner}</span>"));
            }
            "br" => out.push('\n'),
            _ => {
                if !s.is_empty() {
                    out.push_str(&esc(s));
                } else if !kids.is_empty() {
                    out.push_str(&inline(kids, mono));
                }
            }
        }
    }
    out
}

/// 结果表单元格的显示文字（服务端编码：数字字符串、null、$bin、$trunc、$json、$ext）。
fn cell_text(v: &Value) -> (String, bool) {
    match v {
        Value::Null => ("NULL".into(), true),
        Value::String(s) => (s.chars().take(300).collect(), false),
        Value::Object(m) => {
            if let Some(n) = m.get("$bin") {
                (format!("(binary {} B)", m.get("len").and_then(Value::as_i64).unwrap_or(n.as_str().map(|s| s.len() as i64 / 2).unwrap_or(0))), true)
            } else if let Some(t) = m.get("$trunc") {
                (format!("{}…", t.as_str().unwrap_or("")), false)
            } else if let Some(j) = m.get("$json") {
                (j.to_string().chars().take(300).collect(), false)
            } else if let Some(x) = m.get("v") {
                (x.as_str().map(String::from).unwrap_or_else(|| x.to_string()), false)
            } else {
                (v.to_string().chars().take(300).collect(), false)
            }
        }
        other => (other.to_string(), false),
    }
}

/// 一页内容区的流式排版。
struct Flow<'a> {
    doc: &'a Doc,
    pc: pango::Context,
    w: f64,
    h: f64,
    pages: Vec<Vec<Frag>>,
    y: f64,
    /// 下一个标题至少要和后面多高的内容放在同一页（图、表格不与标题分开）
    keep: f64,
}

#[derive(Clone, Copy, Default)]
struct BoxStyle {
    /// 上下左右内边距
    pad: f64,
    bg: Option<Rgb>,
    border: Option<Rgb>,
    /// 左侧竖条（引用）
    bar: Option<Rgb>,
}

impl<'a> Flow<'a> {
    fn new_page(&mut self) {
        self.pages.push(Vec::new());
        self.y = 0.0;
    }

    fn push(&mut self, f: Frag) {
        if self.pages.is_empty() {
            self.pages.push(Vec::new());
        }
        self.pages.last_mut().expect("page").push(f);
    }

    /// 段间距：页首不加。
    fn gap(&mut self, g: f64) {
        if self.y > 0.0 {
            self.y += g;
        }
    }

    /// 剩下的高度放不下 `h` 就换页。
    fn ensure(&mut self, h: f64) {
        if self.y > 0.0 && self.y + h > self.h {
            self.new_page();
        }
    }

    fn layout(&self, markup: &str, fd: &pango::FontDescription, width: f64) -> pango::Layout {
        let l = pango::Layout::new(&self.pc);
        l.set_font_description(Some(fd));
        l.set_width((width.max(10.0) * pango::SCALE as f64) as i32);
        l.set_wrap(pango::WrapMode::WordChar);
        l.set_spacing((fd.size() as f64 * 0.38) as i32);
        l.set_markup(markup);
        l
    }

    fn lines(l: &pango::Layout) -> Vec<(f64, f64)> {
        let mut out = Vec::new();
        let mut it = l.iter();
        loop {
            let (a, b) = it.line_yrange();
            out.push((a as f64 / pango::SCALE as f64, b as f64 / pango::SCALE as f64));
            if !it.next_line() {
                break;
            }
        }
        out
    }

    /// 一段文字（可跨页，按行断开）；`x` 为左缩进，`st` 为底色、边框、竖条。
    fn text(&mut self, l: pango::Layout, x: f64, color: Rgb, st: BoxStyle) {
        let lines = Self::lines(&l);
        if lines.is_empty() {
            return;
        }
        let pad = st.pad;
        let inner_x = x + pad + if st.bar.is_some() { 12.0 } else { 0.0 };
        let box_w = self.w - x;
        let mut i = 0;
        let mut first = true;
        while i < lines.len() {
            let top = lines[i].0;
            let pt = if first { pad } else { 0.0 };
            let avail = self.h - self.y - pt - pad;
            let mut j = i;
            while j < lines.len() && lines[j].1 - top <= avail + 0.01 {
                j += 1;
            }
            // 段首只放得下一行（孤行）或一行也放不下：整段挪到下一页
            if self.y > 0.0 && (j == i || (first && j == i + 1 && lines.len() > 1)) {
                self.new_page();
                continue;
            }
            if j == i {
                j = i + 1;
            }
            let last = j == lines.len();
            let pb = if last { pad } else { 0.0 };
            let bottom = lines[j - 1].1;
            let ch = bottom - top + pt + pb;
            let (l2, y) = (l.clone(), self.y);
            self.push(Box::new(move |cr| {
                if let Some(bg) = st.bg {
                    set_rgb(cr, bg);
                    crate::core::icons::rounded_rect(cr, x, y, box_w, ch, 3.0);
                    let _ = cr.fill();
                }
                if let Some(bd) = st.border {
                    set_rgb(cr, bd);
                    cr.set_line_width(0.6);
                    crate::core::icons::rounded_rect(cr, x + 0.3, y + 0.3, box_w - 0.6, ch - 0.6, 3.0);
                    let _ = cr.stroke();
                }
                if let Some(bar) = st.bar {
                    set_rgb(cr, bar);
                    cr.rectangle(x, y, 2.2, ch);
                    let _ = cr.fill();
                }
                cr.rectangle(x - 2.0, y + pt, box_w + 4.0, bottom - top);
                cr.clip();
                set_rgb(cr, color);
                cr.move_to(inner_x, y + pt - top);
                pangocairo::functions::show_layout(cr, &l2);
            }));
            self.y += ch;
            first = false;
            i = j;
            if !last {
                self.new_page();
            }
        }
    }

    fn para(&mut self, markup: &str, x: f64, pt: f64, color: Rgb) {
        let fd = font(&self.doc.sans, pt, false);
        let l = self.layout(markup, &fd, self.w - x);
        self.text(l, x, color, BoxStyle::default());
    }

    fn heading(&mut self, level: i64, markup: &str) {
        let pt = match level {
            1 => 17.0,
            2 => 14.5,
            3 => 12.5,
            _ => 11.0,
        };
        self.gap(if level <= 2 { 14.0 } else { 10.0 });
        let mut fd = font(&self.doc.sans, pt, false);
        fd.set_weight(pango::Weight::Bold);
        let l = self.layout(markup, &fd, self.w);
        let (_, h) = l.size();
        // 标题不单独留在页尾：连同后面至少两行一起放
        let need = h as f64 / pango::SCALE as f64 + self.keep.max(34.0);
        self.keep = 0.0;
        self.ensure(need.min(self.h));
        self.text(l, 0.0, TEXT, BoxStyle::default());
        self.y += 3.0;
    }

    fn code(&mut self, b: &Value, x: f64) {
        let text = api::s(b, "text").trim_end_matches('\n').to_string();
        let fd = font(&self.doc.mono, 8.6, true);
        let l = pango::Layout::new(&self.pc);
        l.set_font_description(Some(&fd));
        l.set_width(((self.w - x - 16.0).max(10.0) * pango::SCALE as f64) as i32);
        l.set_wrap(pango::WrapMode::Char);
        l.set_text(&text);
        // 词法着色（UTF-16 位置 → 字节位置）
        if let Some(tokens) = b.get("tokens").and_then(Value::as_array) {
            // map[UTF-16 位置] = 字节位置
            let mut map: Vec<usize> = Vec::with_capacity(text.len() + 1);
            for (bi, c) in text.char_indices() {
                for _ in 0..c.len_utf16() {
                    map.push(bi);
                }
            }
            map.push(text.len());
            let attrs = pango::AttrList::new();
            for tk in tokens {
                let Some(a) = tk.as_array() else { continue };
                let s = a.first().and_then(Value::as_u64).unwrap_or(0) as usize;
                let n = a.get(1).and_then(Value::as_u64).unwrap_or(0) as usize;
                let kind = a.get(2).and_then(Value::as_str).unwrap_or("");
                let Some(c) = self.doc.syntax.get(kind) else { continue };
                let last = map.len() - 1;
                let (bs, be) = (map[s.min(last)], map[(s + n).min(last)]);
                if bs >= be {
                    continue;
                }
                let mut attr: pango::Attribute = pango::AttrColor::new_foreground((c.0 * 65535.0) as u16, (c.1 * 65535.0) as u16, (c.2 * 65535.0) as u16).into();
                attr.set_start_index(bs as u32);
                attr.set_end_index(be as u32);
                attrs.insert(attr);
            }
            l.set_attributes(Some(&attrs));
        }
        self.gap(4.0);
        self.text(l, x, TEXT, BoxStyle { pad: 8.0, bg: Some(SOFT_BG), border: Some(BORDER), bar: None });
    }

    /// 表格：列宽按内容分配（放不下时按比例压缩并折行），按行分页，每页重复表头。
    fn table(&mut self, head: Vec<String>, rows: Vec<Vec<(String, bool)>>, right: Vec<bool>, x: f64, pt: f64) {
        let n = head.len().max(rows.iter().map(|r| r.len()).max().unwrap_or(0));
        if n == 0 {
            return;
        }
        let w = self.w - x;
        let padx = 4.5;
        let pady = 3.0;
        let pc = self.pc.clone();
        let fd = font(&self.doc.sans, pt, false);
        let mut fdb = fd.clone();
        fdb.set_weight(pango::Weight::Bold);
        // 自然宽度
        let natural = |markup: &str, f: &pango::FontDescription| -> f64 {
            let l = pango::Layout::new(&pc);
            l.set_font_description(Some(f));
            l.set_markup(markup);
            let (lw, _) = l.size();
            lw as f64 / pango::SCALE as f64 + 2.0 * padx
        };
        let mut nat = vec![24.0f64; n];
        for (c, h) in head.iter().enumerate() {
            nat[c] = nat[c].max(natural(h, &fdb));
        }
        for r in rows.iter().take(300) {
            for (c, (m, _)) in r.iter().enumerate().take(n) {
                nat[c] = nat[c].max(natural(m, &fd).min(w * 0.6));
            }
        }
        let total: f64 = nat.iter().sum();
        let widths: Vec<f64> = if total <= w {
            // 放得下：按比例撑满
            nat.iter().map(|v| v * w / total).collect()
        } else {
            let min = 30.0f64.min(w / n as f64);
            let mut ws: Vec<f64> = nat.iter().map(|v| (v * w / total).max(min)).collect();
            let s: f64 = ws.iter().sum();
            for v in ws.iter_mut() {
                *v *= w / s;
            }
            ws
        };
        let mut xs = vec![x];
        for cw in &widths {
            let last = *xs.last().expect("x");
            xs.push(last + cw);
        }
        // 一行的各个单元格：首行基线对齐（中文回退字体的上升高度与西文不同，不对齐会高低错开）
        let make_row = |cells: &Vec<(String, bool)>, bold: bool| -> (Vec<(pango::Layout, f64)>, f64) {
            let mut ls = Vec::new();
            for c in 0..n {
                let (m, faint) = cells.get(c).cloned().unwrap_or_default();
                let l = pango::Layout::new(&pc);
                l.set_font_description(Some(if bold { &fdb } else { &fd }));
                l.set_width((((widths[c] - 2.0 * padx).max(4.0)) * pango::SCALE as f64) as i32);
                l.set_wrap(pango::WrapMode::WordChar);
                if right.get(c).copied().unwrap_or(false) && !bold {
                    l.set_alignment(pango::Alignment::Right);
                }
                l.set_markup(&if faint { format!("<span foreground=\"#9a9994\"><i>{m}</i></span>") } else { m });
                ls.push(l);
            }
            let unit = pango::SCALE as f64;
            let base = ls.iter().map(|l| l.baseline() as f64 / unit).fold(0.0, f64::max);
            let mut h: f64 = 0.0;
            let out: Vec<(pango::Layout, f64)> = ls
                .into_iter()
                .map(|l| {
                    let off = base - l.baseline() as f64 / unit;
                    h = h.max(off + l.size().1 as f64 / unit);
                    (l, off)
                })
                .collect();
            (out, h + 2.0 * pady)
        };
        let head_cells: Vec<(String, bool)> = head.iter().map(|h| (h.clone(), false)).collect();
        let (hl, hh) = make_row(&head_cells, true);
        let hl = Rc::new(hl);
        let xs = Rc::new(xs);
        let draw_row = move |cr: &cairo::Context, ls: &[(pango::Layout, f64)], y: f64, h: f64, header: bool, xs: &[f64]| {
            let x0 = xs[0];
            let x1 = *xs.last().expect("x");
            if header {
                set_rgb(cr, SOFT_BG);
                cr.rectangle(x0, y, x1 - x0, h);
                let _ = cr.fill();
            }
            set_rgb(cr, BORDER);
            cr.set_line_width(0.6);
            cr.rectangle(x0, y, x1 - x0, h);
            let _ = cr.stroke();
            for xv in &xs[1..xs.len() - 1] {
                cr.move_to(*xv, y);
                cr.line_to(*xv, y + h);
            }
            let _ = cr.stroke();
            for (c, (l, off)) in ls.iter().enumerate() {
                let _ = cr.save();
                cr.rectangle(xs[c], y, xs[c + 1] - xs[c], h);
                cr.clip();
                set_rgb(cr, TEXT);
                cr.move_to(xs[c] + padx, y + pady + off);
                pangocairo::functions::show_layout(cr, l);
                let _ = cr.restore();
            }
        };
        let draw_row = Rc::new(draw_row);
        let put_header = |flow: &mut Flow| {
            let (hl, xs, dr, y) = (hl.clone(), xs.clone(), draw_row.clone(), flow.y);
            flow.push(Box::new(move |cr| dr(cr, &hl, y, hh, true, &xs)));
            flow.y += hh;
        };
        self.ensure(hh * 2.0);
        put_header(self);
        for r in &rows {
            let (ls, rh) = make_row(r, false);
            let rh = rh.min(self.h - hh);
            if self.y + rh > self.h {
                self.new_page();
                put_header(self);
            }
            let (xs, dr, y) = (xs.clone(), draw_row.clone(), self.y);
            self.push(Box::new(move |cr| dr(cr, &ls, y, rh, false, &xs)));
            self.y += rh;
        }
    }

    /// 图的缩放比例与占的高度（含说明）。
    fn figure_size(&self, sc: &Scene, has_caption: bool, max_scale: f64) -> (f64, f64) {
        let mut k = (self.w / sc.w).min(max_scale);
        let cap_h = if has_caption { 16.0 } else { 0.0 };
        let max_h = self.h - cap_h - 4.0;
        if sc.h * k > max_h {
            k = max_h / sc.h;
        }
        (k, sc.h * k + cap_h)
    }

    /// 顶层块不可拆开的开头有多高（标题与它放在同一页）。
    fn lead_height(&self, b: &Value, idx: usize) -> f64 {
        match api::s(b, "t") {
            "mermaid" | "lemi" if api::s(b, "kind") != "table" => match self.doc.figures.get(&idx) {
                Some(Ok(sc)) => {
                    let max_scale = if api::s(b, "kind") == "chart" { 1.0 } else { 0.8 };
                    self.figure_size(sc, true, max_scale).1 + 10.0
                }
                _ => 40.0,
            },
            "lemi" | "table" => 70.0,
            "code" => 50.0,
            _ => 34.0,
        }
    }

    /// 图表 / 图：整体放在一页里，按内容宽缩放（放不下时再缩小），居中，下方是说明。
    fn figure(&mut self, sc: &Scene, caption: &str, max_scale: f64) {
        let (k, _) = self.figure_size(sc, !caption.is_empty(), max_scale);
        let cap_h = if caption.is_empty() { 0.0 } else { 16.0 };
        let (fw, fh) = (sc.w * k, sc.h * k);
        self.gap(6.0);
        self.ensure(fh + cap_h);
        let x = (self.w - fw) / 2.0;
        let y = self.y;
        let sc = Rc::new(sc.clone());
        self.push(Box::new(move |cr| {
            cr.translate(x, y);
            cr.scale(k, k);
            cr.rectangle(0.0, 0.0, sc.w, sc.h);
            cr.clip();
            scene::render(cr, &sc, &HashMap::new(), &|_| false);
        }));
        self.y += fh;
        if !caption.is_empty() {
            let fd = font(&self.doc.sans, 8.8, false);
            let l = self.layout(&esc(caption), &fd, self.w);
            l.set_alignment(pango::Alignment::Center);
            self.y += 3.0;
            self.text(l, 0.0, MUTED, BoxStyle::default());
        }
        self.y += 4.0;
    }

    fn missing(&mut self, key: &str) {
        self.gap(4.0);
        let fd = font(&self.doc.sans, 9.5, false);
        let l = self.layout(&esc(&tr(key)), &fd, self.w - 20.0);
        self.text(l, 0.0, DANGER, BoxStyle { pad: 6.0, bg: None, border: Some(DANGER), bar: None });
    }

    fn lemi_table(&mut self, t: &Value, caption: &str) {
        let cols = api::arr(t, "columns");
        let head: Vec<String> = cols.iter().map(|c| esc(api::s(c, "name"))).collect();
        let right: Vec<bool> = cols.iter().map(|c| matches!(api::s(c, "kind"), "int" | "decimal" | "float" | "bit" | "year")).collect();
        let rows: Vec<Vec<(String, bool)>> = api::arr(t, "rows")
            .iter()
            .map(|r| r.as_array().map(|a| a.iter().map(|v| {
                let (s, faint) = cell_text(v);
                (esc(&s), faint)
            }).collect()).unwrap_or_default())
            .collect();
        let shown = rows.len();
        if !caption.is_empty() {
            self.gap(6.0);
            let fd = font(&self.doc.sans, 9.0, false);
            let l = self.layout(&esc(caption), &fd, self.w);
            self.ensure(40.0);
            self.text(l, 0.0, MUTED, BoxStyle::default());
            self.y += 2.0;
        } else {
            self.gap(6.0);
        }
        self.table(head, rows, right, 0.0, 8.0);
        if api::b(t, "truncated") {
            self.y += 2.0;
            self.para(&esc(&trf!("reports.firstRows", n = shown)), 0.0, 8.0, FAINT);
        }
    }

    fn block(&mut self, b: &Value, idx: Option<usize>, x: f64) {
        let inl = api::arr(b, "inl");
        let mono = self.doc.mono.clone();
        match api::s(b, "t") {
            "h" => self.heading(b.get("level").and_then(Value::as_i64).unwrap_or(1), &inline(inl, &mono)),
            "p" => {
                self.gap(7.0);
                self.para(&inline(inl, &mono), x, 10.5, TEXT);
            }
            "code" => self.code(b, x),
            "mermaid" | "lemi" => {
                let kind = if api::s(b, "t") == "mermaid" { "mermaid".to_string() } else { api::s(b, "kind").to_string() };
                let caption = api::s(b, "caption").to_string();
                let id = api::s(b, "id").to_string();
                if kind == "table" {
                    match self.doc.snapshot.get("tables").and_then(|m| m.get(&id)).cloned() {
                        Some(t) => self.lemi_table(&t, &caption),
                        None => self.missing("reports.missingTable"),
                    }
                    return;
                }
                let fig = idx.and_then(|i| self.doc.figures.get(&i));
                match fig {
                    Some(Ok(sc)) => {
                        let sc = sc.clone();
                        let title = if caption.is_empty() && kind != "mermaid" {
                            let key = if kind == "chart" { "charts" } else { "diagrams" };
                            self.doc.snapshot.get(key).and_then(|m| m.get(&id)).map(|c| api::s(c, "title").to_string()).unwrap_or_default()
                        } else {
                            caption
                        };
                        let max_scale = if kind == "chart" { 1.0 } else { 0.8 };
                        self.figure(&sc, &title, max_scale);
                    }
                    Some(Err(e)) => {
                        let e = e.clone();
                        self.gap(4.0);
                        self.para(&esc(&e), x, 9.0, DANGER);
                    }
                    None => self.missing(if kind == "chart" { "reports.missingChart" } else { "reports.missingDiagram" }),
                }
            }
            "ul" | "ol" => {
                let ordered = api::s(b, "t") == "ol";
                let start = b.get("start").and_then(Value::as_i64).unwrap_or(1);
                for (i, item) in api::arr(b, "items").iter().enumerate() {
                    let checked = item.get("checked").and_then(Value::as_bool);
                    let kids = api::arr(item, "blocks");
                    // 记号与第一行对齐：先确保至少两行放得下（段落不会因孤行规则挪走而与记号分开）
                    self.gap(3.0);
                    self.ensure(34.0);
                    let y = self.y;
                    let mark_x = x + 2.0;
                    let sans = self.doc.sans.clone();
                    let pc = self.pc.clone();
                    let mark = if ordered { format!("{}.", start + i as i64) } else { "•".to_string() };
                    match checked {
                        Some(c) => self.push(Box::new(move |cr| {
                            set_rgb(cr, MUTED);
                            cr.set_line_width(0.8);
                            cr.rectangle(mark_x, y + 3.5, 8.0, 8.0);
                            let _ = cr.stroke();
                            if c {
                                cr.move_to(mark_x + 1.6, y + 7.6);
                                cr.line_to(mark_x + 3.6, y + 9.8);
                                cr.line_to(mark_x + 6.8, y + 4.8);
                                let _ = cr.stroke();
                            }
                        })),
                        None => self.push(Box::new(move |cr| {
                            let l = pango::Layout::new(&pc);
                            l.set_font_description(Some(&font(&sans, 10.5, false)));
                            l.set_text(&mark);
                            set_rgb(cr, MUTED);
                            cr.move_to(mark_x, y);
                            pangocairo::functions::show_layout(cr, &l);
                        })),
                    }
                    let inner = x + if ordered { 20.0 } else { 16.0 };
                    let saved_y = self.y;
                    for (k, kid) in kids.iter().enumerate() {
                        if k == 0 && api::s(kid, "t") == "p" {
                            // 第一段紧跟记号，不加段间距
                            let m = inline(api::arr(kid, "inl"), &mono);
                            self.para(&m, inner, 10.5, TEXT);
                        } else {
                            self.block(kid, None, inner);
                        }
                    }
                    if self.y == saved_y {
                        self.y += 14.0;
                    }
                }
                self.y += 2.0;
            }
            "quote" => {
                self.gap(6.0);
                for (k, kid) in api::arr(b, "blocks").iter().enumerate() {
                    if api::s(kid, "t") == "p" {
                        if k > 0 {
                            self.y += 4.0;
                        }
                        let fd = font(&self.doc.sans, 10.2, false);
                        let l = self.layout(&inline(api::arr(kid, "inl"), &mono), &fd, self.w - x - 14.0);
                        self.text(l, x, MUTED, BoxStyle { pad: 2.0, bg: None, border: None, bar: Some(QUOTE_BAR) });
                    } else {
                        self.block(kid, None, x + 14.0);
                    }
                }
            }
            "table" => {
                let align: Vec<String> = api::arr(b, "align").iter().map(|a| a.as_str().unwrap_or("l").to_string()).collect();
                let head: Vec<String> = api::arr(b, "head").iter().map(|h| inline(h.as_array().map(|a| a.as_slice()).unwrap_or(&[]), &mono)).collect();
                let rows: Vec<Vec<(String, bool)>> = api::arr(b, "rows")
                    .iter()
                    .map(|r| r.as_array().map(|a| a.iter().map(|c| (inline(c.as_array().map(|x| x.as_slice()).unwrap_or(&[]), &mono), false)).collect()).unwrap_or_default())
                    .collect();
                let right: Vec<bool> = align.iter().map(|a| a == "r").collect();
                self.gap(8.0);
                self.table(head, rows, right, x, 9.0);
                self.y += 2.0;
            }
            "hr" => {
                self.gap(8.0);
                let (y, x0, x1) = (self.y, x, self.w);
                self.push(Box::new(move |cr| {
                    set_rgb(cr, BORDER);
                    cr.set_line_width(0.8);
                    cr.move_to(x0, y);
                    cr.line_to(x1, y);
                    let _ = cr.stroke();
                }));
                self.y += 8.0;
            }
            _ => {}
        }
    }
}

/// 按打印上下文排版：返回每页的绘制片段。
fn layout(doc: &Doc, ctx: &gtk::PrintContext) -> Vec<Vec<Frag>> {
    let mut f = Flow { doc, pc: ctx.create_pango_context(), w: ctx.width(), h: ctx.height() - 22.0, pages: vec![Vec::new()], y: 0.0, keep: 0.0 };
    // 标题与更新时间
    let mut tf = font(&doc.sans, 20.0, false);
    tf.set_weight(pango::Weight::Bold);
    let l = f.layout(&esc(&doc.title), &tf, f.w);
    f.text(l, 0.0, TEXT, BoxStyle::default());
    f.y += 4.0;
    f.para(&esc(&doc.meta), 0.0, 9.0, FAINT);
    f.y += 12.0;
    if doc.blocks.is_empty() {
        f.para(&esc(&tr("reports.emptyBody")), 0.0, 10.5, MUTED);
    }
    for (i, b) in doc.blocks.iter().enumerate() {
        if api::s(b, "t") == "h" {
            if let Some(next) = doc.blocks.get(i + 1) {
                f.keep = f.lead_height(next, i + 1);
            }
        }
        f.block(b, Some(i), 0.0);
    }
    if f.pages.last().map(|p| p.is_empty()).unwrap_or(false) && f.pages.len() > 1 {
        f.pages.pop();
    }
    f.pages
}
