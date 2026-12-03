//! 驱动数据视图标签（网页版 table 标签里的 dataView，docs/drivers.md §5.1）：承载驱动登记的数据视图（例如 Redis 键视图：
//! table 为键名，db 为逻辑库号）。每个对象一个标签，重启后恢复（按表格标签恢复：table::open 发现驱动登记了数据视图时转到这里）；
//! 驱动视图改了没提交时标签显示改动圆点、关闭前确认；智能体读视图（workspace_read_view）时并进驱动登记的状态。

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};

use gtk::prelude::*;
use serde_json::{json, Value};

use super::nav;
use crate::app::workbench::TabPage;
use crate::core::model::Conn;
use crate::features::drivers::{self, DataViewCtx};

pub fn key_of(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str) -> String {
    format!("dataview:{server}:{}:{catalog}:{db}:{table}", conn.id)
}

/// 驱动登记了数据视图。
pub fn has_view(conn: &Conn) -> bool {
    drivers::get(&conn.driver).map(|d| d.data_view.is_some()).unwrap_or(false)
}

/// 打开（或激活）驱动的数据视图标签；驱动没有登记数据视图时返回 None。
pub fn open(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, from_ai: bool) -> Option<Rc<DataViewTab>> {
    let view = drivers::get(&conn.driver).and_then(|d| d.data_view.clone())?;
    let wb = crate::app::workbench()?;
    let key = key_of(server, conn, catalog, db, table);
    if let Some(ex) = wb.find_key(&key) {
        wb.open(&key, ex.page.clone(), from_ai, true);
        return ex.page.as_any().downcast_ref::<DataViewTab>().and_then(|p| p.me.borrow().upgrade());
    }
    let page = DataViewTab::new(server, conn, catalog, db, table, view);
    wb.open(&key, page.clone(), from_ai, true);
    Some(page)
}

/// 驱动数据视图标签。
pub struct DataViewTab {
    root: gtk::Box,
    server: String,
    conn: Conn,
    catalog: String,
    db: String,
    /// 视图里当前的对象名：驱动视图改名后（例如 Redis 键改名）经 set_title 写回，保存和读状态都以它为准
    table: RefCell<String>,
    ctx: Rc<DataViewCtx>,
    dirty: Cell<bool>,
    me: RefCell<Weak<DataViewTab>>,
}

impl DataViewTab {
    pub fn new(server: &str, conn: &Conn, catalog: &str, db: &str, table: &str, view: Rc<dyn Fn(Rc<DataViewCtx>) -> gtk::Widget>) -> Rc<Self> {
        let root = gtk::Box::new(gtk::Orientation::Vertical, 0);
        root.set_vexpand(true);
        // 上下文里的回调要找回标签：先建一个空的 Weak，标签建好后再填
        let slot: Rc<RefCell<Weak<DataViewTab>>> = Rc::new(RefCell::new(Weak::new()));
        let s1 = slot.clone();
        let set_dirty: Rc<dyn Fn(bool)> = Rc::new(move |d| {
            if let Some(t) = s1.borrow().upgrade() {
                if t.dirty.get() != d {
                    t.dirty.set(d);
                    crate::app::refresh_tabs();
                }
            }
        });
        let s2 = slot.clone();
        let set_title: Rc<dyn Fn(&str)> = Rc::new(move |name| {
            if let Some(t) = s2.borrow().upgrade() {
                t.table.replace(name.to_string());
                crate::app::refresh_tabs();
            }
        });
        let (srv, cid, cat, dbn) = (server.to_string(), conn.id.clone(), catalog.to_string(), db.to_string());
        let changed: Rc<dyn Fn(&str)> = Rc::new(move |old| {
            if let Some(m) = crate::app::main() {
                m.sidebar.explorer.reload_object(&srv, &cid, &cat, &dbn, old);
            }
        });
        let ctx = Rc::new(DataViewCtx {
            server: server.to_string(),
            conn: conn.clone(),
            catalog: catalog.to_string(),
            db: db.to_string(),
            table: table.to_string(),
            set_dirty,
            read_state: RefCell::new(None),
            set_title,
            changed,
        });
        let tab = Rc::new(DataViewTab {
            root: root.clone(),
            server: server.to_string(),
            conn: conn.clone(),
            catalog: catalog.to_string(),
            db: db.to_string(),
            table: RefCell::new(table.to_string()),
            ctx: ctx.clone(),
            dirty: Cell::new(false),
            me: RefCell::new(Weak::new()),
        });
        tab.me.replace(Rc::downgrade(&tab));
        slot.replace(Rc::downgrade(&tab));
        let w = view(ctx);
        w.set_vexpand(true);
        w.set_hexpand(true);
        root.append(&w);
        tab
    }

    #[allow(dead_code)] // 给驱动负责人的页面用
    pub fn context(&self) -> Rc<DataViewCtx> {
        self.ctx.clone()
    }
}

impl TabPage for DataViewTab {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        // 对智能体与表操作来说它就是这个对象的表格标签
        "table"
    }
    fn title(&self) -> String {
        self.table.borrow().clone()
    }
    fn icon(&self) -> &'static str {
        if nav::model_of(&self.server, &self.conn) == "keyvalue" {
            "key"
        } else {
            "table"
        }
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
        self.table.borrow().clone()
    }
    fn is_prod(&self) -> bool {
        self.conn.is_prod()
    }
    fn dirty(&self) -> bool {
        self.dirty.get()
    }
    fn persist(&self) -> Value {
        json!({"kind": "table", "server": self.server, "connection_id": self.conn.id, "catalog": self.catalog, "db": self.db, "table": *self.table.borrow()})
    }
    fn read_state(&self, max_rows: usize) -> Value {
        let mut st = json!({
            "kind": "table", "title": self.title(), "connection_id": self.conn.id, "db": self.db, "table": *self.table.borrow(),
            "model": nav::model_of(&self.server, &self.conn), "pending_changes": if self.dirty.get() { 1 } else { 0 },
        });
        if !self.catalog.is_empty() {
            st["catalog"] = json!(self.catalog);
        }
        // 驱动视图登记的状态（例如 Redis 键视图的键、类型、过滤、选中的字段 / 成员）并进来
        let read = self.ctx.read_state.borrow().clone();
        if let Some(f) = read {
            if let (Some(o), Value::Object(extra)) = (st.as_object_mut(), f(max_rows)) {
                for (k, v) in extra {
                    o.insert(k, v);
                }
            }
        }
        st
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}
