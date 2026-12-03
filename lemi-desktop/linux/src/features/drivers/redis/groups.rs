//! Stream 的消费组侧栏（同网页版 StreamGroups.vue）：每个组的待确认数、消费者数、积压、已读、最后投递的 ID，
//! 点开看消费者（key_info.extra.groups，docs/drivers/redis.md §8.1）。可写时可以新建与删除消费组（键视图里走 /data/apply）。

use std::cell::{Cell, RefCell};
use std::collections::HashSet;
use std::rc::{Rc, Weak};

use gtk::prelude::*;
use serde_json::Value;

use super::model;
use crate::core::api;
use crate::core::icons;
use crate::core::tr;
use crate::widgets::util;

pub struct GroupsPanel {
    pub root: gtk::Box,
    count: gtk::Label,
    add_btn: gtk::Button,
    list: gtk::Box,
    open: RefCell<HashSet<String>>,
    groups: RefCell<Vec<Value>>,
    editable: Cell<bool>,
    on_create: RefCell<Option<Rc<dyn Fn()>>>,
    on_destroy: RefCell<Option<Rc<dyn Fn(String)>>>,
    me: RefCell<Weak<GroupsPanel>>,
}

/// 数字（千分位；空为「—」）。
fn num(v: Option<&Value>) -> String {
    match v {
        None | Some(Value::Null) => "—".into(),
        Some(Value::String(s)) if s.is_empty() => "—".into(),
        Some(x) => match x.as_f64().or_else(|| x.as_str().and_then(|s| s.parse().ok())) {
            Some(f) => model::int(f as i64),
            None => crate::features::monitor::format::text(x),
        },
    }
}

/// 毫秒时长的短格式（同网页版 ms()）。
fn idle(v: Option<&Value>) -> String {
    match v.and_then(Value::as_f64) {
        Some(ms) if ms >= 0.0 => {
            let s = model::short_duration((ms / 1000.0).floor() as i64);
            if s.is_empty() {
                "0s".into()
            } else {
                s
            }
        }
        _ => "—".into(),
    }
}

impl GroupsPanel {
    pub fn new() -> Rc<Self> {
        let root = util::vbox(0);
        root.add_css_class("lemi-rd-groups");
        root.set_size_request(260, -1);
        root.set_hexpand(false);
        let head = util::hbox(6);
        head.add_css_class("lemi-rd-groups-head");
        let title = util::label(&tr("redis.groups.title"));
        title.add_css_class("lemi-heading");
        head.append(&title);
        let count = util::muted_line("");
        count.add_css_class("lemi-small");
        head.append(&count);
        head.append(&util::spacer());
        let add_btn = util::icon_button("plus", &tr("redis.groups.create"));
        head.append(&add_btn);
        root.append(&head);
        let list = util::vbox(0);
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&list));
        sw.set_vexpand(true);
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        root.append(&sw);
        let p = Rc::new(GroupsPanel {
            root,
            count,
            add_btn: add_btn.clone(),
            list,
            open: RefCell::new(HashSet::new()),
            groups: RefCell::new(Vec::new()),
            editable: Cell::new(false),
            on_create: RefCell::new(None),
            on_destroy: RefCell::new(None),
            me: RefCell::new(Weak::new()),
        });
        p.me.replace(Rc::downgrade(&p));
        let w = Rc::downgrade(&p);
        add_btn.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                let f = p.on_create.borrow().clone();
                if let Some(f) = f {
                    f();
                }
            }
        });
        p
    }

    pub fn connect_create(&self, f: impl Fn() + 'static) {
        self.on_create.replace(Some(Rc::new(f)));
    }

    pub fn connect_destroy(&self, f: impl Fn(String) + 'static) {
        self.on_destroy.replace(Some(Rc::new(f)));
    }

    pub fn set_groups(&self, groups: Vec<Value>, editable: bool) {
        self.groups.replace(groups);
        self.editable.set(editable);
        self.render();
    }

    /// 自测：展开某个组的消费者。
    pub fn expand(&self, name: &str) {
        self.open.borrow_mut().insert(name.to_string());
        self.render();
    }

    fn render(&self) {
        let Some(me) = self.me.borrow().upgrade() else { return };
        util::clear_box(&self.list);
        let groups = self.groups.borrow().clone();
        let editable = self.editable.get();
        self.count.set_text(&groups.len().to_string());
        self.add_btn.set_visible(editable);
        if groups.is_empty() {
            let l = util::muted_line(&tr("redis.groups.empty"));
            l.set_margin_top(14);
            l.set_margin_start(12);
            self.list.append(&l);
            return;
        }
        for g in &groups {
            let name = api::s(g, "name").to_string();
            let open = self.open.borrow().contains(&name);
            let card = util::vbox(4);
            card.add_css_class("lemi-rd-group");
            // 组名行：点开 / 收起消费者
            let head = util::hbox(4);
            let tw = icons::image(if open { "chevron-down" } else { "chevron-right" }, 12);
            tw.add_css_class("lemi-muted");
            head.append(&tw);
            let nl = util::label(&name);
            nl.add_css_class("lemi-rd-group-name");
            nl.set_tooltip_text(Some(&name));
            util::ellipsize(&nl);
            nl.set_hexpand(true);
            head.append(&nl);
            if editable {
                let del = util::icon_button("trash", &tr("redis.groups.destroy"));
                let w = Rc::downgrade(&me);
                let n2 = name.clone();
                del.connect_clicked(move |_| {
                    if let Some(p) = w.upgrade() {
                        let f = p.on_destroy.borrow().clone();
                        if let Some(f) = f {
                            f(n2.clone());
                        }
                    }
                });
                head.append(&del);
            }
            let click = gtk::GestureClick::new();
            {
                let w = Rc::downgrade(&me);
                let n2 = name.clone();
                click.connect_released(move |_, _, _, _| {
                    let Some(p) = w.upgrade() else { return };
                    let n2 = n2.clone();
                    gtk::glib::idle_add_local_once(move || {
                        {
                            let mut o = p.open.borrow_mut();
                            if !o.remove(&n2) {
                                o.insert(n2);
                            }
                        }
                        p.render();
                    });
                });
            }
            nl.add_controller(click);
            nl.set_cursor_from_name(Some("pointer"));
            card.append(&head);
            // 指标
            let grid = gtk::Grid::new();
            grid.set_column_spacing(12);
            grid.set_row_spacing(4);
            grid.set_margin_start(16);
            grid.set_column_homogeneous(true);
            let cell = |k: &str, v: String, mono: bool| {
                let bx = util::vbox(0);
                let kl = util::label(&tr(k));
                kl.add_css_class("lemi-rd-group-k");
                let vl = util::label(&v);
                vl.add_css_class("lemi-rd-group-v");
                vl.add_css_class("numeric");
                if mono {
                    vl.add_css_class("lemi-mono");
                }
                vl.set_selectable(true);
                util::ellipsize(&vl);
                bx.append(&kl);
                bx.append(&vl);
                bx
            };
            grid.attach(&cell("redis.groups.pending", num(g.get("pending")), false), 0, 0, 1, 1);
            grid.attach(&cell("redis.groups.consumers", num(g.get("consumers")), false), 1, 0, 1, 1);
            grid.attach(&cell("redis.groups.lag", num(g.get("lag")), false), 0, 1, 1, 1);
            grid.attach(&cell("redis.groups.entriesRead", num(g.get("entries_read")), false), 1, 1, 1, 1);
            let last = api::s(g, "last_delivered_id");
            grid.attach(&cell("redis.groups.lastId", if last.is_empty() { "—".into() } else { last.to_string() }, true), 0, 2, 2, 1);
            card.append(&grid);
            if open {
                let cons = util::vbox(4);
                cons.set_margin_start(16);
                cons.set_margin_top(4);
                let list = api::arr(g, "consumer_list");
                if list.is_empty() {
                    let l = util::muted_line(&tr("redis.groups.noConsumers"));
                    l.add_css_class("lemi-small");
                    cons.append(&l);
                }
                for c in list {
                    let row = util::hbox(8);
                    row.add_css_class("lemi-rd-consumer");
                    let cn = util::label(api::s(c, "name"));
                    cn.add_css_class("lemi-mono");
                    util::ellipsize(&cn);
                    cn.set_hexpand(true);
                    row.append(&cn);
                    let pl = util::muted_line(&format!("{} {}", tr("redis.groups.pending"), num(c.get("pending"))));
                    row.append(&pl);
                    let il = util::muted_line(&format!("{} {}", tr("redis.groups.idle"), idle(c.get("idle_ms"))));
                    row.append(&il);
                    cons.append(&row);
                }
                card.append(&cons);
            }
            self.list.append(&card);
        }
    }
}
