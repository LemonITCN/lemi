//! 状态栏（§9.2）：服务器状态、对外服务状态、正在运行的任务、核心版本。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::prelude::*;
use serde_json::Value;

use crate::core::ctx::ctx;
use crate::core::tr;
use crate::trf;
use crate::widgets::util;

pub struct StatusBar {
    pub root: gtk::Box,
    servers: gtk::Box,
    service: gtk::Label,
    tasks: gtk::Label,
    version: gtk::Label,
    /// 有新版本时的入口（点了打开设置 → 关于）
    update: gtk::Button,
    running: RefCell<Value>,
}

impl StatusBar {
    pub fn new() -> Rc<Self> {
        let root = util::hbox(14);
        root.add_css_class("lemi-statusbar");
        let servers = util::hbox(10);
        let service = gtk::Label::new(None);
        let tasks = gtk::Label::new(None);
        let version = gtk::Label::new(None);
        let update = gtk::Button::new();
        update.add_css_class("flat");
        update.add_css_class("lemi-accent");
        update.add_css_class("lemi-statusbar-link");
        update.set_visible(false);
        update.connect_clicked(|_| crate::features::settings::open(Some("about")));
        root.append(&servers);
        root.append(&util::spacer());
        root.append(&tasks);
        root.append(&service);
        root.append(&update);
        root.append(&version);
        let sb = Rc::new(StatusBar { root, servers, service, tasks, version, update, running: RefCell::new(Value::Null) });
        sb.refresh();
        sb
    }

    pub fn refresh(&self) {
        util::clear_box(&self.servers);
        for s in ctx().servers() {
            let bx = util::hbox(5);
            let dot = gtk::Box::new(gtk::Orientation::Horizontal, 0);
            dot.add_css_class("lemi-dot");
            dot.add_css_class(&s.state);
            dot.set_valign(gtk::Align::Center);
            bx.append(&dot);
            let state = tr(&format!("server.state.{}", if s.state.is_empty() { "connecting" } else { &s.state }));
            let l = gtk::Label::new(Some(&s.display_name()));
            bx.append(&l);
            bx.set_tooltip_text(Some(&if s.error.is_empty() { state } else { format!("{state}：{}", s.error) }));
            self.servers.append(&bx);
        }
        let svc = ctx().service();
        let enabled = svc.get("enabled").and_then(Value::as_bool).unwrap_or(false);
        if enabled {
            let url = svc.get("urls").and_then(Value::as_array).and_then(|a| a.first()).and_then(Value::as_str).unwrap_or("").to_string();
            self.service.set_text(&if url.is_empty() { tr("service.enabled") } else { format!("{} · {url}", tr("service.enabled")) });
            self.service.set_visible(true);
        } else if let Some(e) = svc.get("error").and_then(Value::as_str).filter(|e| !e.is_empty()) {
            self.service.set_text(&trf!("service.error", error = e));
            self.service.set_visible(true);
        } else {
            self.service.set_visible(false);
        }
        let hello = ctx().hello.borrow().clone();
        let v = hello.get("version").and_then(Value::as_str).unwrap_or("");
        self.version.set_text(&format!("Lemi {}{}", crate::app::VERSION, if v.is_empty() { String::new() } else { format!(" · core {v}") }));
        self.render_tasks();
    }

    /// 有新版本（update.check 的 latest）时显示入口，没有时隐藏。
    pub fn set_update(&self, latest: Option<String>) {
        match latest.filter(|v| !v.is_empty()) {
            Some(v) => {
                self.update.set_label(&trf!("client.update.available", version = v));
                self.update.set_visible(true);
            }
            None => self.update.set_visible(false),
        }
    }

    /// 正在运行的任务（智能体回合、导入、运行 SQL 文件……）：`{label: 数量}`。
    pub fn set_tasks(&self, v: Value) {
        self.running.replace(v);
        self.render_tasks();
    }

    fn render_tasks(&self) {
        let n: i64 = self.running.borrow().as_object().map(|o| o.values().filter_map(Value::as_i64).sum()).unwrap_or(0);
        if n > 0 {
            self.tasks.set_text(&trf!("client.tray.tasks", n = n));
            self.tasks.set_visible(true);
        } else {
            self.tasks.set_visible(false);
        }
    }
}
