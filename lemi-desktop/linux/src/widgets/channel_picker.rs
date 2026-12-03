//! 选择通知渠道（多选）：备份计划的成功 / 失败通知、健康检查的状态变化通知共用（同网页版 ChannelPicker）。
//! 渠道清单与渠道类型按（服务器, 工作空间）缓存；通知渠道页改动后调用 `invalidate` 让下次重新读取。

use std::cell::RefCell;
use std::collections::HashMap;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::Value;

use crate::core::api;
use crate::core::model::role_rank;
use crate::core::{icons, strings, tr};
use crate::widgets::util;

#[derive(Clone, Default)]
struct Channels {
    list: Vec<Value>,
    kinds: Vec<Value>,
}

thread_local! {
    static CACHE: RefCell<HashMap<(String, String), Channels>> = RefCell::new(HashMap::new());
}

/// 通知渠道改了（新建、改名、删除、停用）：清掉这个空间的缓存。
pub fn invalidate(server: &str, ws: &str) {
    CACHE.with(|c| c.borrow_mut().remove(&(server.to_string(), ws.to_string())));
}

async fn load(server: &str, ws: &str) -> Result<Channels, String> {
    let key = (server.to_string(), ws.to_string());
    if let Some(c) = CACHE.with(|c| c.borrow().get(&key).cloned()) {
        return Ok(c);
    }
    let base = format!("/workspaces/{}/notify", api::enc(ws));
    let k = api::get(server, &format!("{base}/kinds")).await.map_err(|e| e.text())?;
    let l = api::get(server, &format!("{base}/channels")).await.map_err(|e| e.text())?;
    let c = Channels { list: api::arr(&l, "channels").to_vec(), kinds: api::arr(&k, "kinds").to_vec() };
    CACHE.with(|m| m.borrow_mut().insert(key, c.clone()));
    Ok(c)
}

/// 渠道类型的显示名（中文界面用 name，否则 name_en）。
pub fn kind_name(kinds: &[Value], id: &str) -> String {
    let Some(k) = kinds.iter().find(|k| api::s(k, "id") == id) else { return id.to_string() };
    let en = api::s(k, "name_en");
    if !strings::is_zh() && !en.is_empty() {
        en.to_string()
    } else {
        api::s(k, "name").to_string()
    }
}

pub struct ChannelPicker {
    pub root: gtk::MenuButton,
    server: String,
    ws: String,
    selected: RefCell<Vec<String>>,
    data: RefCell<Channels>,
    chips: gtk::Box,
    list: gtk::Box,
    changed: RefCell<Vec<Rc<dyn Fn()>>>,
}

impl ChannelPicker {
    /// `selected`：已选的渠道 ID；`disabled`：只读（没有权限改）。
    pub fn new(server: &str, ws: &str, selected: &[String], disabled: bool) -> Rc<Self> {
        let root = gtk::MenuButton::new();
        root.set_hexpand(true);
        let inner = util::hbox(6);
        let chips = util::hbox(4);
        chips.set_hexpand(true);
        inner.append(&chips);
        inner.append(&icons::image("chevron-down", 14));
        root.set_child(Some(&inner));
        root.set_sensitive(!disabled);
        let pop = gtk::Popover::new();
        pop.set_has_arrow(false);
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_propagate_natural_height(true);
        sw.set_max_content_height(300);
        sw.set_min_content_width(260);
        let list = util::vbox(2);
        util::margin(&list, 4);
        sw.set_child(Some(&list));
        pop.set_child(Some(&sw));
        root.set_popover(Some(&pop));
        let me = Rc::new(ChannelPicker {
            root,
            server: server.to_string(),
            ws: ws.to_string(),
            selected: RefCell::new(selected.to_vec()),
            data: RefCell::new(Channels::default()),
            chips,
            list,
            changed: RefCell::new(Vec::new()),
        });
        me.render_chips();
        let w = Rc::downgrade(&me);
        glib::spawn_future_local(async move {
            let Some(me) = w.upgrade() else { return };
            match load(&me.server, &me.ws).await {
                Ok(c) => {
                    *me.data.borrow_mut() = c;
                    me.render_chips();
                    me.render_list();
                }
                Err(e) => {
                    util::clear_box(&me.list);
                    me.list.append(&util::message_box("error", &e));
                }
            }
        });
        me
    }

    pub fn selected(&self) -> Vec<String> {
        self.selected.borrow().clone()
    }

    pub fn connect_changed(&self, f: impl Fn() + 'static) {
        self.changed.borrow_mut().push(Rc::new(f));
    }

    fn render_chips(&self) {
        util::clear_box(&self.chips);
        let data = self.data.borrow();
        let names: Vec<String> = self
            .selected
            .borrow()
            .iter()
            .map(|id| data.list.iter().find(|c| api::s(c, "id") == id).map(|c| api::s(c, "name").to_string()).unwrap_or_else(|| id.clone()))
            .collect();
        if names.is_empty() {
            let l = util::muted(&tr("notify.none"));
            self.chips.append(&l);
            return;
        }
        for n in names {
            let chip = util::hbox(4);
            chip.add_css_class("lemi-chip");
            chip.append(&icons::image("bell", 12));
            let l = util::label(&n);
            util::ellipsize(&l);
            chip.append(&l);
            self.chips.append(&chip);
        }
    }

    fn render_list(self: &Rc<Self>) {
        util::clear_box(&self.list);
        let data = self.data.borrow().clone();
        if data.list.is_empty() {
            let bx = util::vbox(6);
            util::margin(&bx, 6);
            bx.append(&util::muted_line(&tr("notify.noChannels")));
            let admin = crate::core::ctx::ctx()
                .server(&self.server)
                .and_then(|s| s.workspaces().into_iter().find(|w| w.id == self.ws))
                .map(|w| w.rank() >= role_rank("admin"))
                .unwrap_or(false);
            if admin {
                let b = gtk::Button::with_label(&tr("notify.manageChannels"));
                b.add_css_class("flat");
                b.set_halign(gtk::Align::Start);
                let pop = self.root.popover();
                b.connect_clicked(move |_| {
                    if let Some(p) = &pop {
                        p.popdown();
                    }
                    crate::features::settings::open(Some("notify-channels"));
                });
                bx.append(&b);
            }
            self.list.append(&bx);
            return;
        }
        for c in &data.list {
            let id = api::s(c, "id").to_string();
            let row = util::hbox(8);
            let cb = gtk::CheckButton::with_label(api::s(c, "name"));
            cb.set_active(self.selected.borrow().contains(&id));
            cb.set_hexpand(true);
            if c.get("enabled").and_then(Value::as_bool) == Some(false) {
                cb.add_css_class("lemi-muted");
            }
            let kind = util::muted(&kind_name(&data.kinds, api::s(c, "kind")));
            kind.add_css_class("lemi-small");
            row.append(&cb);
            row.append(&kind);
            let w = Rc::downgrade(self);
            cb.connect_toggled(move |cb| {
                let Some(me) = w.upgrade() else { return };
                {
                    let mut s = me.selected.borrow_mut();
                    s.retain(|x| x != &id);
                    if cb.is_active() {
                        s.push(id.clone());
                    }
                }
                me.render_chips();
                let fs: Vec<Rc<dyn Fn()>> = me.changed.borrow().clone();
                for f in fs {
                    f();
                }
            });
            self.list.append(&row);
        }
    }
}
