//! DDL 标签：取对象的创建语句，只读高亮显示；可以复制、在控制台打开。

use std::any::Any;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::model::Conn;
use crate::core::tr;
use crate::widgets::sql_editor::SqlEditor;
use crate::widgets::util;

pub struct DdlPage {
    root: gtk::Box,
    server: String,
    conn: Conn,
    /// PostgreSQL 的数据库（空 = 连接设置的默认数据库）
    catalog: String,
    db: String,
    kind: String,
    name: String,
    editor: Rc<SqlEditor>,
}

pub fn open(server: &str, conn: &Conn, db: &str, kind: &str, name: &str) {
    open_cat(server, conn, "", db, kind, name);
}

/// 带 catalog 打开（PostgreSQL 非默认数据库里的对象）。
pub fn open_cat(server: &str, conn: &Conn, catalog: &str, db: &str, kind: &str, name: &str) {
    let Some(wb) = crate::app::workbench() else { return };
    let kind = if kind.is_empty() { "table" } else { kind };
    let key = format!("ddl:{server}:{}:{catalog}:{db}:{kind}:{name}", conn.id);
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        return;
    }
    let page = DdlPage::new(server, conn, catalog, db, kind, name);
    wb.open(&key, page, false, true);
}

impl DdlPage {
    fn new(server: &str, conn: &Conn, catalog: &str, db: &str, kind: &str, name: &str) -> Rc<Self> {
        let language = ctx().driver(server, &conn.driver).map(|d| d.language()).unwrap_or_else(|| format!("sql:{}", conn.driver));
        let editor = SqlEditor::new(&language, false);
        let root = util::vbox(0);
        let bar = util::hbox(2);
        bar.add_css_class("lemi-toolbar");
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        let copy = util::icon_button("copy", &tr("common.copy"));
        let console = util::button(Some("terminal"), &tr("ddl.openInConsole"));
        console.add_css_class("flat");
        bar.append(&refresh);
        bar.append(&copy);
        bar.append(&util::spacer());
        let kind_l = util::muted_line(&tr(&format!("ddl.kinds.{kind}")));
        bar.append(&kind_l);
        bar.append(&console);
        root.append(&bar);
        root.append(&editor.root);
        let page = Rc::new(DdlPage { root, server: server.into(), conn: conn.clone(), catalog: catalog.into(), db: db.into(), kind: kind.into(), name: name.into(), editor });
        let w = Rc::downgrade(&page);
        refresh.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                p.load();
            }
        });
        let w = Rc::downgrade(&page);
        copy.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                util::copy_text(&p.editor.text());
                util::toast_info(&tr("common.copied"));
            }
        });
        let w = Rc::downgrade(&page);
        console.connect_clicked(move |_| {
            if let Some(p) = w.upgrade() {
                crate::features::console::open(&p.server, &p.conn, &p.db, &p.editor.text(), false);
            }
        });
        page.load();
        page
    }

    fn load(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let mut q = json!({"db": me.db, "kind": me.kind, "name": me.name});
            if !me.catalog.is_empty() {
                q["catalog"] = json!(me.catalog);
            }
            match api::get_q(&me.server, &format!("/connections/{}/ddl", api::enc(&me.conn.id)), q).await {
                Ok(v) => {
                    let ddl = v.get("ddl").and_then(Value::as_str).unwrap_or("").to_string();
                    me.editor.set_text(if ddl.is_empty() { "" } else { &ddl });
                    if ddl.is_empty() {
                        util::toast_info(&tr("ddl.empty"));
                    }
                }
                Err(e) => me.editor.set_text(&format!("-- {}", e.text())),
            }
        });
    }
}

impl TabPage for DdlPage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "ddl"
    }
    fn title(&self) -> String {
        format!("{} · DDL", self.name)
    }
    fn icon(&self) -> &'static str {
        "code"
    }
    fn server(&self) -> String {
        self.server.clone()
    }
    fn conn_id(&self) -> String {
        self.conn.id.clone()
    }
    fn db(&self) -> String {
        self.db.clone()
    }
    fn table(&self) -> String {
        self.name.clone()
    }
    fn is_prod(&self) -> bool {
        self.conn.is_prod()
    }
    fn persist(&self) -> Value {
        json!({"kind": "ddl", "server": self.server, "connection_id": self.conn.id, "catalog": self.catalog, "db": self.db, "object_kind": self.kind, "name": self.name})
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}
