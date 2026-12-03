//! SQLite 文件状态：文件大小、页数与页大小、空闲页（freelist，带占比条），以及日志模式等 PRAGMA。

use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{Map, Value};

use super::format::{self, num};
use super::mysql::{add_card, card_grid};
use super::panes::{body_margins, fetch, loading_state, pane_bar, watch_mapped, ErrorSlot, Pane, PaneCtx, Poll, Updated};
use super::table::draw_meter;
use crate::core::tr;
use crate::trf;
use crate::widgets::util;

pub struct SqliteStatusPane {
    root: gtk::Box,
    ctx: Rc<PaneCtx>,
    stack: gtk::Stack,
    err: ErrorSlot,
    updated: Updated,
    content: gtk::Box,
    file_size: gtk::Label,
    pages: gtk::Label,
    pages_sub: gtk::Label,
    free: gtk::Label,
    free_sub: gtk::Label,
    meter: gtk::DrawingArea,
    kv: gtk::Box,
    poll: Poll,
}

/// 一块数字卡片：标题（可带说明气泡）、大字、小字说明。
fn tile(title: &str, tip: &str) -> (gtk::Box, gtk::Label, gtk::Label) {
    let card = util::vbox(2);
    card.add_css_class("lemi-card");
    card.set_size_request(200, -1);
    let head = util::hbox(2);
    let t = util::label(title);
    t.add_css_class("lemi-muted");
    t.add_css_class("lemi-small");
    head.append(&t);
    if !tip.is_empty() {
        head.append(&util::info_tip(tip));
    }
    card.append(&head);
    let v = util::label("—");
    v.add_css_class("lemi-metric-big");
    v.add_css_class("numeric");
    card.append(&v);
    let sub = util::muted_line("");
    sub.add_css_class("lemi-small");
    sub.add_css_class("numeric");
    card.append(&sub);
    (card, v, sub)
}

impl SqliteStatusPane {
    pub fn new(ctx: Rc<PaneCtx>) -> Rc<Self> {
        let root = util::vbox(0);
        let bar = pane_bar();
        bar.append(&util::spacer());
        let updated = Updated::new(&bar);
        root.append(&bar);
        let err = ErrorSlot::new();
        root.append(&err.root);
        let content = util::vbox(16);
        content.set_halign(gtk::Align::Start);
        content.set_size_request(760, -1);
        body_margins(&content);
        let grid = card_grid();
        grid.set_max_children_per_line(3);
        let (c1, file_size, _) = tile(&tr("monitor.fileSize"), "");
        let (c2, pages, pages_sub) = tile(&tr("monitor.pages"), "");
        let (c3, free, free_sub) = tile(&tr("monitor.freePages"), &tr("monitor.freelistTip"));
        let meter = gtk::DrawingArea::new();
        meter.set_content_height(6);
        meter.set_margin_top(6);
        meter.set_hexpand(true);
        meter.set_widget_name("0");
        meter.set_draw_func(|a, cr, w, h| draw_meter(a, cr, w, h));
        super::table::redraw_on_theme(&meter);
        c3.append(&meter);
        add_card(&grid, &c1);
        add_card(&grid, &c2);
        add_card(&grid, &c3);
        content.append(&grid);
        let kv = util::vbox(0);
        kv.add_css_class("lemi-card");
        content.append(&kv);
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&content));
        sw.set_vexpand(true);
        let stack = gtk::Stack::new();
        stack.add_named(&loading_state(), Some("loading"));
        stack.add_named(&sw, Some("data"));
        stack.add_named(&util::vbox(0), Some("none"));
        stack.set_vexpand(true);
        root.append(&stack);
        let p = Rc::new(SqliteStatusPane { root, ctx, stack, err, updated, content, file_size, pages, pages_sub, free, free_sub, meter, kv, poll: Poll::new(0) });
        let w = Rc::downgrade(&p);
        p.updated.button.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.load();
            }
        });
        watch_mapped(p.root.upcast_ref(), &p, |p| &p.poll, |p| p.load(), false);
        p
    }

    fn render(&self, s: &Map<String, Value>) {
        let g = |k: &str| s.get(k).map(num).unwrap_or(0.0);
        let page_size = g("page_size");
        let pages = g("page_count");
        let free = g("freelist_count");
        let pct = if pages > 0.0 { free / pages * 100.0 } else { 0.0 };
        self.file_size.set_text(&s.get("file_size").map(|v| format::format_bytes(num(v))).unwrap_or_else(|| "—".into()));
        self.pages.set_text(&format::group_int(pages));
        self.pages_sub.set_text(&trf!("monitor.pageSizeOf", size = format::format_bytes(page_size)));
        self.free.set_text(&format::group_int(free));
        self.free_sub.set_text(&format!("{} · {}%", format::format_bytes(free * page_size), format::fixed(pct, if pct < 10.0 { 1 } else { 0 })));
        self.meter.set_widget_name(&format!("{}", (pct / 100.0).clamp(0.0, 1.0)));
        self.meter.set_tooltip_text(Some(&format!("{pct:.1}%")));
        self.meter.queue_draw();
        let vacuum = |v: &str| match v {
            "0" => "NONE".to_string(),
            "1" => "FULL".to_string(),
            "2" => "INCREMENTAL".to_string(),
            other => other.to_string(),
        };
        let mut rows: Vec<(&str, String)> = Vec::new();
        let t = |k: &str| s.get(k).map(format::text);
        if let Some(v) = t("journal_mode") {
            rows.push(("journal_mode", v.to_uppercase()));
        }
        if let Some(v) = t("auto_vacuum") {
            rows.push(("auto_vacuum", vacuum(&v)));
        }
        if let Some(v) = t("encoding") {
            rows.push(("encoding", v));
        }
        for k in ["page_size", "page_count", "freelist_count"] {
            if let Some(v) = s.get(k) {
                rows.push((k, format::format_int(v)));
            }
        }
        for k in ["user_version", "schema_version"] {
            if let Some(v) = t(k) {
                rows.push((k, v));
            }
        }
        util::clear_box(&self.kv);
        let n = rows.len();
        for (i, (k, v)) in rows.into_iter().enumerate() {
            let row = util::hbox(12);
            row.add_css_class("lemi-kv-row");
            if i + 1 == n {
                row.add_css_class("last");
            }
            let kl = util::label(k);
            kl.add_css_class("lemi-mono");
            kl.add_css_class("lemi-muted");
            kl.set_hexpand(true);
            let vl = util::label(&v);
            vl.add_css_class("numeric");
            vl.set_selectable(true);
            row.append(&kl);
            row.append(&vl);
            self.kv.append(&row);
        }
        self.kv.set_visible(n > 0);
    }

    fn load(self: &Rc<Self>) {
        if self.poll.busy.get() {
            return;
        }
        self.poll.busy.set(true);
        self.updated.set_busy(true);
        self.content.set_opacity(0.55);
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = fetch(&me.ctx.server, &me.ctx.conn.id, "status", None).await;
            me.poll.busy.set(false);
            me.poll.loaded.set(true);
            me.updated.set_busy(false);
            me.content.set_opacity(1.0);
            match r {
                Ok((data, at)) => {
                    me.err.set(None, None);
                    me.render(data.as_object().unwrap_or(&Map::new()));
                    me.updated.set_at(at);
                    me.stack.set_visible_child_name("data");
                }
                Err(e) => {
                    let w = Rc::downgrade(&me);
                    me.err.set(Some(&e.text()), Some(Rc::new(move || {
                        if let Some(p) = w.upgrade() {
                            p.load();
                        }
                    })));
                    if me.stack.visible_child_name().as_deref() != Some("data") {
                        me.stack.set_visible_child_name("none");
                    }
                }
            }
        });
    }
}

impl Pane for SqliteStatusPane {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn refresh(self: Rc<Self>) {
        self.load();
    }
    fn stop(&self) {
        self.poll.stop();
    }
    fn loaded(&self) -> bool {
        self.poll.loaded.get()
    }
}
