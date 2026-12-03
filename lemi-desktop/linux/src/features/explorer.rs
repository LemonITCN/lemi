//! 对象树（§9.2）：服务器 → 工作空间 →（文件夹）→ 连接 → 通用对象树 `/nav`（docs/drivers.md §3）。
//! GtkListView + GtkTreeListModel，展开时才加载；右键菜单按 /nav 的 actions 词表；
//! 连接可拖到文件夹 / 工作空间改分组；连接显示健康状态点、环境标签、只读锁；生产连接左侧红线。
//! 远程服务器版本较旧、没有 /nav 时退回 /databases + /objects（与旧树一致）。
//! 名称过滤：关系库在本地过滤；非关系库的非根层把过滤框的内容（停顿 300 毫秒后）作为 filter 交给 /nav，按别的条件取的层
//! 自动重新取（展开着的立即取，收起的下次展开时取）；一层有 next_cursor 时末尾是「加载更多」（同键的文件夹合并对象数）。
//! 带下一层（children）的分组默认展开，用户收起过的记在客户端设置 `ui.linux_tree.collapsed`（重启后仍收起）。
//! 节点显示名按驱动登记的 label（Redis 的库 0 显示为 db0）→ 分组文案 → name。非关系库与 PostgreSQL 另有的节点按动作词表
//! 分组出菜单，驱动登记的菜单项插在危险操作之前，驱动可以接管动作；结构类动作打开结构标签，管理动作打开通用的 /actions 对话框。
//! 刷新一层时按节点键就地更新（展开着的子树不收起）。

use std::cell::{Cell, RefCell};
use std::collections::HashSet;
use std::rc::{Rc, Weak};

use gtk::prelude::*;
use gtk::subclass::prelude::*;
use gtk::{gdk, gio, glib};
use serde_json::{json, Value};

use crate::core::api;
use crate::core::ctx::{ctx, Topic};
use crate::core::model::{role_rank, Conn, Server};
use crate::core::{icons, tr};
use crate::features::drivers::hosts::{self, nav};
use crate::features::drivers::{self, NodeCtx};
use crate::trf;
use crate::widgets::{dialogs, util};

/// 收起过的默认展开分组最多记多少个。
const MAX_COLLAPSED: usize = 500;

#[derive(Clone, Debug)]
#[allow(clippy::large_enum_variant)]
pub enum Kind {
    Server { id: String },
    Workspace { server: String, ws: String, name: String, role: String },
    Folder { server: String, ws: String, name: String },
    Conn { server: String, ws: String, conn: Conn },
    Nav { server: String, ws: String, conn_id: String, node: Value },
    Status { text: String, error: bool, action: String },
    /// 「加载更多」：续取这一层（filter 是取这一层时交给服务端的过滤条件）
    More { server: String, ws: String, conn_id: String, path: Value, catalog: String, cursor: String, filter: String },
}

impl Default for Kind {
    fn default() -> Self {
        Kind::Status { text: String::new(), error: false, action: String::new() }
    }
}

// ---------- 节点 ----------

mod node_imp {
    use super::*;

    #[derive(Default)]
    pub struct TreeNode {
        pub kind: RefCell<Kind>,
        pub children: RefCell<Option<gio::ListStore>>,
        pub loaded: Cell<bool>,
        pub loading: Cell<bool>,
        /// 下一层是按哪个过滤条件取的（非关系库的非根层交给服务端过滤）
        pub level_filter: RefCell<String>,
        pub rev: Cell<u64>,
        pub parent: RefCell<glib::WeakRef<super::TreeNode>>,
    }

    #[glib::object_subclass]
    impl ObjectSubclass for TreeNode {
        const NAME: &'static str = "LemiTreeNode";
        type Type = super::TreeNode;
    }

    impl ObjectImpl for TreeNode {
        fn properties() -> &'static [glib::ParamSpec] {
            use std::sync::OnceLock;
            static P: OnceLock<Vec<glib::ParamSpec>> = OnceLock::new();
            P.get_or_init(|| vec![glib::ParamSpecUInt64::builder("rev").build()])
        }
        fn property(&self, _id: usize, _p: &glib::ParamSpec) -> glib::Value {
            self.rev.get().to_value()
        }
        fn set_property(&self, _id: usize, v: &glib::Value, _p: &glib::ParamSpec) {
            self.rev.set(v.get().unwrap_or(0));
        }
    }
}

glib::wrapper! {
    pub struct TreeNode(ObjectSubclass<node_imp::TreeNode>);
}

impl TreeNode {
    pub fn new(kind: Kind, parent: Option<&TreeNode>) -> Self {
        let n: Self = glib::Object::new();
        n.imp().kind.replace(kind);
        if let Some(p) = parent {
            n.imp().parent.replace(p.downgrade());
        }
        n
    }

    pub fn kind(&self) -> Kind {
        self.imp().kind.borrow().clone()
    }

    pub fn set_kind(&self, k: Kind) {
        self.imp().kind.replace(k);
        self.bump();
    }

    /// 通知已绑定的行刷新。
    pub fn bump(&self) {
        let r = self.imp().rev.get() + 1;
        self.set_property("rev", r);
    }

    pub fn parent(&self) -> Option<TreeNode> {
        self.imp().parent.borrow().upgrade()
    }

    pub fn expandable(&self) -> bool {
        match &*self.imp().kind.borrow() {
            Kind::Server { .. } | Kind::Workspace { .. } | Kind::Folder { .. } | Kind::Conn { .. } => true,
            Kind::Nav { node, .. } => node.get("expandable").and_then(Value::as_bool).unwrap_or(false),
            _ => false,
        }
    }

    pub fn store(&self) -> gio::ListStore {
        self.imp().children.borrow_mut().get_or_insert_with(gio::ListStore::new::<TreeNode>).clone()
    }

    pub fn server_id(&self) -> String {
        match &*self.imp().kind.borrow() {
            Kind::Server { id } => id.clone(),
            Kind::Workspace { server, .. } | Kind::Folder { server, .. } | Kind::Conn { server, .. } | Kind::Nav { server, .. } | Kind::More { server, .. } => server.clone(),
            Kind::Status { .. } => self.parent().map(|p| p.server_id()).unwrap_or_default(),
        }
    }

    pub fn ws_id(&self) -> String {
        match &*self.imp().kind.borrow() {
            Kind::Workspace { ws, .. } | Kind::Folder { ws, .. } | Kind::Conn { ws, .. } | Kind::Nav { ws, .. } | Kind::More { ws, .. } => ws.clone(),
            _ => self.parent().map(|p| p.ws_id()).unwrap_or_default(),
        }
    }

    /// 所在的连接节点。
    pub fn conn(&self) -> Option<Conn> {
        match &*self.imp().kind.borrow() {
            Kind::Conn { conn, .. } => Some(conn.clone()),
            Kind::Nav { server, conn_id, .. } => ctx().conn(server, conn_id),
            _ => None,
        }
    }

    /// 显示用的名称（搜索也按它）。
    pub fn name(&self) -> String {
        match &*self.imp().kind.borrow() {
            Kind::Server { id } => ctx().server(id).map(|s| s.display_name()).unwrap_or_default(),
            Kind::Workspace { name, .. } | Kind::Folder { name, .. } => name.clone(),
            Kind::Conn { conn, .. } => conn.name.clone(),
            Kind::Nav { server, conn_id, node, .. } => {
                let name = node.get("name").and_then(Value::as_str).unwrap_or("").to_string();
                // 驱动登记的显示名（Redis 的库 0 显示为 db0）→ 分组的本地化名称 → name
                if let Some(c) = ctx().conn(server, conn_id) {
                    let l = drivers::label_of(&c, node);
                    if !l.is_empty() && l != name {
                        return l;
                    }
                }
                let key = nav_group_key(node);
                if !key.is_empty() && crate::core::strings::has(&key) {
                    return tr(&key);
                }
                name
            }
            Kind::Status { text, .. } => text.clone(),
            Kind::More { .. } => tr("explorer.loadMore"),
        }
    }
}

// ---------- 行 ----------

struct Row {
    root: gtk::Box,
    expander: gtk::TreeExpander,
    colorbar: gtk::Box,
    icon: gtk::Image,
    label: gtk::Label,
    detail: gtk::Label,
    badge: gtk::Label,
    lock: gtk::Image,
    dot: gtk::Box,
    spinner: gtk::Spinner,
    bound: RefCell<Option<(TreeNode, glib::SignalHandlerId, Option<(gtk::TreeListRow, glib::SignalHandlerId)>)>>,
}

pub struct Explorer {
    pub root: gtk::Box,
    list: gtk::ListView,
    tree: gtk::TreeListModel,
    roots: gio::ListStore,
    filter: gtk::CustomFilter,
    selection: gtk::SingleSelection,
    search: gtk::SearchEntry,
    query: Rc<RefCell<String>>,
    matches: Rc<RefCell<HashSet<String>>>,
    rows: RefCell<Vec<Rc<Row>>>,
    me: RefCell<Weak<Explorer>>,
    menu_node: RefCell<Option<TreeNode>>,
    /// 交给服务端的名称过滤（过滤框停顿 300 毫秒后的内容）
    nav_filter: RefCell<String>,
    filter_timer: RefCell<Option<glib::SourceId>>,
    /// 用户收起过的默认展开分组（「服务器/连接/节点键」）
    collapsed: RefCell<HashSet<String>>,
}

/// 节点的稳定键（搜索命中集合用）。
fn node_key(n: &TreeNode) -> String {
    match n.kind() {
        Kind::Server { id } => format!("s:{id}"),
        Kind::Workspace { server, ws, .. } => format!("w:{server}:{ws}"),
        Kind::Folder { server, ws, name } => format!("f:{server}:{ws}:{name}"),
        Kind::Conn { server, conn, .. } => format!("c:{server}:{}", conn.id),
        Kind::Nav { server, conn_id, node, .. } => format!("n:{server}:{conn_id}:{}", api::s(&node, "key")),
        Kind::Status { text, .. } => format!("x:{text}"),
        Kind::More { conn_id, cursor, .. } => format!("m:{conn_id}:{cursor}"),
    }
}

/// 收起状态的键：服务器 / 连接 / 节点键。
fn collapse_key(n: &TreeNode) -> Option<String> {
    match n.kind() {
        Kind::Nav { server, conn_id, node, .. } => Some(format!("{server}/{conn_id}/{}", api::s(&node, "key"))),
        _ => None,
    }
}

/// 节点所在连接是否非关系库（名称过滤交给服务端、菜单按动作词表）。
fn non_relational(server: &str, conn_id: &str) -> bool {
    ctx().conn(server, conn_id).map(|c| !nav::is_relational(server, &c)).unwrap_or(false)
}

impl Explorer {
    pub fn new() -> Rc<Self> {
        let ex = Self::build();
        // 服务器清单变化：重建根；健康状态变化：刷新连接行
        {
            let w = Rc::downgrade(&ex);
            ctx().on(Topic::Servers, move || {
                if let Some(ex) = w.upgrade() {
                    ex.sync_servers();
                }
            });
            let w = Rc::downgrade(&ex);
            ctx().on(Topic::Health, move || {
                if let Some(ex) = w.upgrade() {
                    for r in ex.rows.borrow().iter() {
                        if let Some((n, _, _)) = r.bound.borrow().as_ref() {
                            if matches!(n.kind(), Kind::Conn { .. }) {
                                n.bump();
                            }
                        }
                    }
                }
            });
        }
        ex.sync_servers();
        ex
    }

    /// 自测：不接服务器清单，根是一个连接，下面是写死的 /nav 节点（不请求接口）。
    pub fn for_selftest(server: &str, ws: &str, conn: &Conn, nodes: &[Value], next_cursor: &str) -> Rc<Self> {
        let ex = Self::build();
        let c = TreeNode::new(Kind::Conn { server: server.to_string(), ws: ws.to_string(), conn: conn.clone() }, None);
        ex.roots.append(&c);
        let mut kids: Vec<TreeNode> = nodes.iter().map(|n| TreeNode::new(Kind::Nav { server: server.to_string(), ws: ws.to_string(), conn_id: conn.id.clone(), node: n.clone() }, Some(&c))).collect();
        if !next_cursor.is_empty() {
            kids.push(TreeNode::new(Kind::More { server: server.to_string(), ws: ws.to_string(), conn_id: conn.id.clone(), path: json!([]), catalog: String::new(), cursor: next_cursor.to_string(), filter: String::new() }, Some(&c)));
        }
        ex.set_children(&c, kids);
        if let Some(r) = ex.tree.row(0) {
            r.set_expanded(true);
        }
        ex
    }

    /// 自测：把某个分组标为用户收起过的（检查收起状态会记住）。
    pub fn mark_collapsed_for_selftest(&self, conn_id: &str, key: &str, server: &str) -> bool {
        let k = format!("{server}/{conn_id}/{key}");
        self.collapsed.borrow_mut().insert(k.clone());
        self.save_collapsed();
        self.collapsed.borrow().contains(&k)
    }

    /// 当前显示的行数（自测用）。
    pub fn visible_rows(&self) -> u32 {
        self.selection.n_items()
    }

    /// 自测：展开某几类节点（只展开带着下一层或已加载过的，不请求接口）。
    pub fn expand_kinds_for_selftest(&self, kinds: &[&str]) {
        let mut i = 0;
        while i < self.tree.n_items() {
            if let Some(row) = self.tree.row(i) {
                if let Some(n) = row.item().and_downcast::<TreeNode>() {
                    if let Kind::Nav { node, .. } = n.kind() {
                        let ready = n.imp().loaded.get() || node.get("children").map(Value::is_array).unwrap_or(false);
                        if kinds.contains(&api::s(&node, "kind")) && ready && !row.is_expanded() {
                            row.set_expanded(true);
                        }
                    }
                }
            }
            i += 1;
        }
    }

    /// 自测：在过滤框里输入（非关系库的层会按它重新取）。
    pub fn set_filter_for_selftest(&self, text: &str) {
        self.search.set_text(text);
    }

    /// 自测：节点（按 /nav 的键）所在的行是否展开；`set` 给定时先展开 / 收起它。
    pub fn row_expanded_for_selftest(&self, key: &str, set: Option<bool>) -> Option<bool> {
        for i in 0..self.tree.n_items() {
            let Some(row) = self.tree.row(i) else { continue };
            let Some(n) = row.item().and_downcast::<TreeNode>() else { continue };
            if let Kind::Nav { node, .. } = n.kind() {
                if api::s(&node, "key") == key {
                    if let Some(v) = set {
                        row.set_expanded(v);
                    }
                    return Some(row.is_expanded());
                }
            }
        }
        None
    }

    fn build() -> Rc<Self> {
        let roots = gio::ListStore::new::<TreeNode>();
        let tree = gtk::TreeListModel::new(roots.clone(), false, false, |item| {
            let n = item.downcast_ref::<TreeNode>()?;
            if n.expandable() {
                Some(n.store().upcast())
            } else {
                None
            }
        });
        let query: Rc<RefCell<String>> = Rc::new(RefCell::new(String::new()));
        let matches: Rc<RefCell<HashSet<String>>> = Rc::new(RefCell::new(HashSet::new()));
        let filter = {
            let q = query.clone();
            let m = matches.clone();
            gtk::CustomFilter::new(move |o| {
                if q.borrow().is_empty() {
                    return true;
                }
                let Some(row) = o.downcast_ref::<gtk::TreeListRow>() else { return true };
                let Some(n) = row.item().and_downcast::<TreeNode>() else { return true };
                m.borrow().contains(&node_key(&n))
            })
        };
        let filtered = gtk::FilterListModel::new(Some(tree.clone()), Some(filter.clone()));
        let selection = gtk::SingleSelection::new(Some(filtered));
        selection.set_autoselect(false);
        selection.set_can_unselect(true);
        let factory = gtk::SignalListItemFactory::new();
        let list = gtk::ListView::new(Some(selection.clone()), Some(factory.clone()));
        list.add_css_class("lemi-tree");
        list.add_css_class("navigation-sidebar");
        list.set_single_click_activate(false);

        let root = util::vbox(0);
        let head = util::hbox(4);
        head.set_margin_start(8);
        head.set_margin_end(4);
        head.set_margin_top(4);
        let title = util::label(&tr("explorer.title"));
        title.add_css_class("lemi-section-title");
        title.set_hexpand(true);
        head.append(&title);
        let add_conn = util::icon_button("plus", &tr("explorer.newConnection"));
        add_conn.set_action_name(Some("app.new-connection"));
        let add_srv = util::icon_button("server", &tr("server.add"));
        add_srv.set_action_name(Some("app.add-server"));
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        head.append(&add_srv);
        head.append(&add_conn);
        head.append(&refresh);
        root.append(&head);
        let search = gtk::SearchEntry::new();
        search.set_placeholder_text(Some(&tr("explorer.filter")));
        search.set_margin_start(8);
        search.set_margin_end(8);
        search.set_margin_top(4);
        search.set_margin_bottom(4);
        root.append(&search);
        let sw = gtk::ScrolledWindow::new();
        sw.set_child(Some(&list));
        sw.set_vexpand(true);
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        root.append(&sw);

        let ex = Rc::new(Explorer {
            root,
            list,
            tree,
            roots,
            filter,
            selection,
            search,
            query,
            matches,
            rows: RefCell::new(Vec::new()),
            me: RefCell::new(Weak::new()),
            menu_node: RefCell::new(None),
            nav_filter: RefCell::new(String::new()),
            filter_timer: RefCell::new(None),
            collapsed: RefCell::new(
                ctx().setting("ui.linux_tree.collapsed").as_array().map(|a| a.iter().filter_map(|x| x.as_str().map(String::from)).collect()).unwrap_or_default(),
            ),
        });
        ex.me.replace(Rc::downgrade(&ex));
        ex.setup_factory(&factory);
        ex.install_actions();
        {
            let w = Rc::downgrade(&ex);
            refresh.connect_clicked(move |_| {
                if let Some(ex) = w.upgrade() {
                    ex.reload();
                }
            });
            let w = Rc::downgrade(&ex);
            ex.search.connect_search_changed(move |e| {
                if let Some(ex) = w.upgrade() {
                    ex.apply_filter(&e.text());
                }
            });
            let w = Rc::downgrade(&ex);
            ex.list.connect_activate(move |_, pos| {
                if let Some(ex) = w.upgrade() {
                    ex.activate_pos(pos);
                }
            });
            let w = Rc::downgrade(&ex);
            ex.selection.connect_selected_notify(move |s| {
                let Some(ex) = w.upgrade() else { return };
                let _ = ex;
                if let Some(n) = s.selected_item().and_downcast::<gtk::TreeListRow>().and_then(|r| r.item()).and_downcast::<TreeNode>() {
                    let server = n.server_id();
                    let ws = n.ws_id();
                    if !server.is_empty() {
                        ctx().set_current(&server, &ws);
                    }
                }
            });
        }
        ex
    }

    // ---------- 根：服务器 ----------

    /// 服务器清单变化：增删服务器节点，已有的刷新状态（不收起展开的子树）。
    fn sync_servers(&self) {
        let servers = ctx().servers();
        let mut existing: Vec<TreeNode> = (0..self.roots.n_items()).filter_map(|i| self.roots.item(i).and_downcast::<TreeNode>()).collect();
        // 删掉不在了的
        for n in existing.clone() {
            if !servers.iter().any(|s| n.server_id() == s.id) {
                if let Some(i) = self.roots.find(&n) {
                    self.roots.remove(i);
                }
            }
        }
        existing.retain(|n| servers.iter().any(|s| n.server_id() == s.id));
        for (i, s) in servers.iter().enumerate() {
            match existing.iter().find(|n| n.server_id() == s.id) {
                Some(n) => {
                    n.bump();
                    if s.connected() {
                        // 连上了：已有工作空间就只同步变化，否则（之前显示的是状态行）换成工作空间
                        if n.imp().loaded.get() {
                            self.refresh_workspaces(n, s);
                        } else {
                            self.load_children(n);
                        }
                    } else {
                        // 没连上（需要登录、断线、出错）：子节点换成一行状态，带登录 / 重连 / 处理的动作
                        n.imp().loaded.set(false);
                        self.load_children(n);
                    }
                }
                None => {
                    let n = TreeNode::new(Kind::Server { id: s.id.clone() }, None);
                    self.roots.insert(i as u32, &n);
                }
            }
        }
        // 第一次：自动展开本机
        if let Some(first) = self.tree.row(0) {
            if !first.is_expanded() && servers.first().map(|s| s.is_local()).unwrap_or(false) {
                let first_node = first.item().and_downcast::<TreeNode>();
                if first_node.map(|n| !n.imp().loaded.get()).unwrap_or(false) {
                    first.set_expanded(true);
                }
            }
        }
    }

    /// 已展开的服务器：工作空间清单有变化时更新（不动已展开的空间）。
    fn refresh_workspaces(&self, n: &TreeNode, s: &Server) {
        if !n.imp().loaded.get() {
            return;
        }
        let store = n.store();
        let wss = s.workspaces();
        let cur: Vec<String> = (0..store.n_items()).filter_map(|i| store.item(i).and_downcast::<TreeNode>()).map(|x| x.ws_id()).collect();
        let want: Vec<String> = wss.iter().map(|w| w.id.clone()).collect();
        if cur != want {
            n.imp().loaded.set(false);
            self.load_children(n);
        }
    }

    pub fn reload(&self) {
        for s in ctx().servers() {
            ctx().invalidate_conns(&s.id);
        }
        for i in 0..self.roots.n_items() {
            if let Some(n) = self.roots.item(i).and_downcast::<TreeNode>() {
                self.reload_node(&n);
            }
        }
    }

    /// 重新加载某个节点的子节点（展开着就立即取）。/nav 的层按节点键就地更新，展开着的子树不收起。
    pub fn reload_node(&self, n: &TreeNode) {
        if n.imp().loaded.get() && !n.imp().loading.get() {
            match n.kind() {
                Kind::Conn { server, ws, conn } => {
                    self.load_nav_ex(n, &server, &ws, &conn.id, json!([]), "", "", "", true);
                    return;
                }
                Kind::Nav { server, ws, conn_id, node } if node.get("children").and_then(Value::as_array).is_none() => {
                    let path = node.get("path").cloned().unwrap_or(json!([]));
                    let catalog = nav::ref_of(&node, "catalog");
                    let filter = self.filter_for(n);
                    self.load_nav_ex(n, &server, &ws, &conn_id, path, &catalog, "", &filter, true);
                    return;
                }
                Kind::Nav { .. } => {
                    // 带着下一层的分组：重新取它所在的层
                    if let Some(p) = n.parent() {
                        self.reload_node(&p);
                    }
                    return;
                }
                _ => {}
            }
        }
        n.imp().loaded.set(false);
        n.bump();
        self.load_children(n);
    }

    /// 这个节点的下一层交给服务端的过滤条件：非关系库连接的非根层用当前的过滤条件，其余不带。
    fn filter_for(&self, n: &TreeNode) -> String {
        match n.kind() {
            Kind::Nav { server, conn_id, node, .. } => {
                let path_empty = node.get("path").and_then(Value::as_array).map(|a| a.is_empty()).unwrap_or(true);
                if !path_empty && non_relational(&server, &conn_id) {
                    self.nav_filter.borrow().clone()
                } else {
                    String::new()
                }
            }
            _ => String::new(),
        }
    }

    // ---------- 加载子节点 ----------

    /// 节点还挂在树上：从它一路往上，每一级都还在上级（或根）的列表里。
    fn is_attached(&self, n: &TreeNode) -> bool {
        let mut cur = n.clone();
        loop {
            match cur.parent() {
                Some(p) => {
                    let store = p.imp().children.borrow().clone();
                    match store {
                        Some(s) if s.find(&cur).is_some() => cur = p,
                        _ => return false,
                    }
                }
                None => return self.roots.find(&cur).is_some(),
            }
        }
    }

    /// 整体换掉一个节点的子节点（一次 splice，只发一次 items-changed）。
    /// 已经从树上摘下来的节点（例如异步加载回来时它的上级已经重建）不再改动。
    fn replace_children(&self, n: &TreeNode, kids: Vec<glib::Object>) {
        if !self.is_attached(n) {
            return;
        }
        let store = n.store();
        store.splice(0, store.n_items(), &kids);
    }

    fn set_children(&self, n: &TreeNode, kids: Vec<TreeNode>) {
        let objs: Vec<glib::Object> = kids.into_iter().map(|k| k.upcast()).collect();
        self.replace_children(n, objs);
        n.imp().loaded.set(true);
        n.imp().loading.set(false);
        n.bump();
        self.refresh_filter();
    }

    fn status(&self, n: &TreeNode, text: &str, error: bool, action: &str) -> TreeNode {
        TreeNode::new(Kind::Status { text: text.to_string(), error, action: action.to_string() }, Some(n))
    }

    fn load_children(&self, n: &TreeNode) {
        if n.imp().loaded.get() || n.imp().loading.get() {
            return;
        }
        match n.kind() {
            Kind::Server { id } => {
                let Some(s) = ctx().server(&id) else { return };
                if !s.connected() {
                    let (text, action) = match s.state.as_str() {
                        "auth_required" => (tr("server.state.auth_required"), "login"),
                        "offline" => (tr("server.state.offline"), "reconnect"),
                        "error" => (if s.error.is_empty() { tr("server.state.error") } else { s.error.clone() }, "fix"),
                        _ => (tr("server.state.connecting"), ""),
                    };
                    let kid = self.status(n, &text, s.state == "error", action);
                    self.set_children(n, vec![kid]);
                    n.imp().loaded.set(false);
                    return;
                }
                let old: Vec<TreeNode> = {
                    let store = n.store();
                    (0..store.n_items()).filter_map(|i| store.item(i).and_downcast::<TreeNode>()).collect()
                };
                let kids: Vec<TreeNode> = s
                    .workspaces()
                    .into_iter()
                    .map(|w| {
                        let kind = Kind::Workspace { server: id.clone(), ws: w.id.clone(), name: w.name.clone(), role: w.my_role.clone() };
                        match old.iter().find(|o| matches!(o.kind(), Kind::Workspace { ws, .. } if ws == w.id)) {
                            Some(o) => {
                                o.set_kind(kind);
                                o.clone()
                            }
                            None => TreeNode::new(kind, Some(n)),
                        }
                    })
                    .collect();
                if kids.is_empty() {
                    let kid = self.status(n, &tr("linux.tree.noWorkspace"), false, "");
                    self.set_children(n, vec![kid]);
                } else {
                    self.set_children(n, kids);
                }
            }
            Kind::Workspace { server, ws, .. } => {
                n.imp().loading.set(true);
                self.replace_children(n, vec![self.status(n, &tr("common.loading"), false, "").upcast()]);
                n.bump();
                let me = self.me.borrow().clone();
                let n = n.clone();
                glib::spawn_future_local(async move {
                    let r = ctx().load_conns(&server, &ws).await;
                    let Some(ex) = me.upgrade() else { return };
                    match r {
                        Ok(list) => {
                            let mut kids = Vec::new();
                            let mut folders: Vec<String> = list.conns.iter().map(|c| c.folder.clone()).filter(|f| !f.is_empty()).collect();
                            folders.extend(list.folders.iter().cloned());
                            folders.sort();
                            folders.dedup();
                            for f in folders {
                                kids.push(TreeNode::new(Kind::Folder { server: server.clone(), ws: ws.clone(), name: f }, Some(&n)));
                            }
                            for c in list.conns.iter().filter(|c| c.folder.is_empty()) {
                                kids.push(TreeNode::new(Kind::Conn { server: server.clone(), ws: ws.clone(), conn: c.clone() }, Some(&n)));
                            }
                            if kids.is_empty() {
                                kids.push(ex.status(&n, &tr("explorer.empty"), false, "new-connection"));
                            }
                            ex.set_children(&n, kids);
                        }
                        Err(e) => {
                            let kid = ex.status(&n, &e.text(), true, "");
                            ex.set_children(&n, vec![kid]);
                            n.imp().loaded.set(false);
                        }
                    }
                });
            }
            Kind::Folder { server, ws, name } => {
                let list = ctx().conns_cached(&server, &ws);
                let kids: Vec<TreeNode> = list
                    .map(|l| l.conns.iter().filter(|c| c.folder == name).map(|c| TreeNode::new(Kind::Conn { server: server.clone(), ws: ws.clone(), conn: c.clone() }, Some(n))).collect())
                    .unwrap_or_default();
                self.set_children(n, kids);
            }
            Kind::Conn { server, ws, conn } => self.load_nav(n, &server, &ws, &conn.id, json!([]), "", ""),
            Kind::Nav { server, ws, conn_id, node } => {
                if let Some(list) = node.get("children").and_then(Value::as_array) {
                    let mut kids: Vec<TreeNode> = list.iter().map(|c| TreeNode::new(Kind::Nav { server: server.clone(), ws: ws.clone(), conn_id: conn_id.clone(), node: c.clone() }, Some(n))).collect();
                    if kids.is_empty() {
                        kids.push(self.status(n, &tr("common.empty"), false, ""));
                    }
                    // 带着的下一层沿用所在层的过滤条件
                    let lf = n.parent().map(|p| p.imp().level_filter.borrow().clone()).unwrap_or_default();
                    n.imp().level_filter.replace(lf);
                    self.set_children(n, kids);
                    return;
                }
                let path = node.get("path").cloned().unwrap_or(json!([]));
                let catalog = node.get("ref").and_then(|r| r.get("catalog")).and_then(Value::as_str).unwrap_or("").to_string();
                let filter = self.filter_for(n);
                self.load_nav_ex(n, &server, &ws, &conn_id, path, &catalog, "", &filter, false);
            }
            _ => {}
        }
    }

    /// 取 /nav 的一层；`cursor` 非空时是「加载更多」。
    #[allow(clippy::too_many_arguments)]
    fn load_nav(&self, n: &TreeNode, server: &str, ws: &str, conn_id: &str, path: Value, catalog: &str, cursor: &str) {
        let filter = if cursor.is_empty() { String::new() } else { n.imp().level_filter.borrow().clone() };
        self.load_nav_ex(n, server, ws, conn_id, path, catalog, cursor, &filter, false);
    }

    /// 取 /nav 的一层。`filter` 交给服务端（非关系库的非根层）；`keep` 为刷新已加载的层（按节点键就地更新，展开着的子树不收起）。
    #[allow(clippy::too_many_arguments)]
    fn load_nav_ex(&self, n: &TreeNode, server: &str, ws: &str, conn_id: &str, path: Value, catalog: &str, cursor: &str, filter: &str, keep: bool) {
        n.imp().loading.set(true);
        if cursor.is_empty() && !keep {
            self.replace_children(n, vec![self.status(n, &tr("common.loading"), false, "").upcast()]);
        }
        n.bump();
        // 「加载更多」行转圈
        if !cursor.is_empty() {
            for k in Self::kids(n) {
                if matches!(k.kind(), Kind::More { .. }) {
                    k.imp().loading.set(true);
                    k.bump();
                }
            }
        }
        let me = self.me.borrow().clone();
        let n = n.clone();
        let (server, ws, conn_id, catalog, cursor, filter) = (server.to_string(), ws.to_string(), conn_id.to_string(), catalog.to_string(), cursor.to_string(), filter.to_string());
        glib::spawn_future_local(async move {
            let mut q = json!({"path": path.to_string(), "limit": "500"});
            if !catalog.is_empty() {
                q["catalog"] = json!(catalog);
            }
            if !cursor.is_empty() {
                q["cursor"] = json!(cursor);
            }
            if !filter.is_empty() {
                q["filter"] = json!(filter);
            }
            let r = api::get_q(&server, &format!("/connections/{}/nav", api::enc(&conn_id)), q).await;
            let r = match r {
                Err(e) if e.status == 404 || e.code == "not_found" && e.message.is_empty() => legacy_nav(&server, &conn_id, &path).await,
                other => other,
            };
            let Some(ex) = me.upgrade() else { return };
            // 期间这一层换了过滤条件（重新取过）：丢弃这一页
            if !cursor.is_empty() && *n.imp().level_filter.borrow() != filter {
                n.imp().loading.set(false);
                n.bump();
                return;
            }
            match r {
                Ok(v) => {
                    let next = api::s(&v, "next_cursor").to_string();
                    let nodes: Vec<Value> = api::arr(&v, "nodes").to_vec();
                    // 还有下一页时末尾是「加载更多」
                    let more = || -> Option<TreeNode> {
                        if next.is_empty() {
                            None
                        } else {
                            Some(TreeNode::new(Kind::More { server: server.clone(), ws: ws.clone(), conn_id: conn_id.clone(), path: path.clone(), catalog: catalog.clone(), cursor: next.clone(), filter: filter.clone() }, Some(&n)))
                        }
                    };
                    let mk = |node: &Value| TreeNode::new(Kind::Nav { server: server.clone(), ws: ws.clone(), conn_id: conn_id.clone(), node: node.clone() }, Some(&n));
                    if !cursor.is_empty() {
                        // 加载更多：同键的节点只留一个，分页扫描的文件夹按各页累加对象数
                        let old: Vec<TreeNode> = Self::kids(&n).into_iter().filter(|k| matches!(k.kind(), Kind::Nav { .. })).collect();
                        let old_json: Vec<Value> = old.iter().map(|k| if let Kind::Nav { node, .. } = k.kind() { node } else { Value::Null }).collect();
                        let (merged, added) = nav::merge_nodes(&old_json, &nodes, !next.is_empty());
                        let mut kids: Vec<TreeNode> = Vec::new();
                        for (k, j) in old.iter().zip(merged.iter()) {
                            if let Kind::Nav { server: s0, ws: w0, conn_id: c0, node } = k.kind() {
                                if node != *j {
                                    k.set_kind(Kind::Nav { server: s0, ws: w0, conn_id: c0, node: j.clone() });
                                }
                            }
                            kids.push(k.clone());
                        }
                        kids.extend(added.iter().map(mk));
                        if let Some(m) = more() {
                            kids.push(m);
                        }
                        ex.reconcile(&n, kids);
                    } else {
                        let mut kids: Vec<TreeNode> = Vec::new();
                        // 刷新：同键的节点沿用原来的对象（展开状态不丢）
                        let old: Vec<TreeNode> = if keep { Self::kids(&n) } else { Vec::new() };
                        for node in &nodes {
                            let key = api::s(node, "key");
                            let reuse = old.iter().find(|o| matches!(o.kind(), Kind::Nav { node: ref x, .. } if api::s(x, "key") == key)).cloned();
                            match reuse {
                                Some(o) => {
                                    ex.update_node(&o, node);
                                    kids.push(o);
                                }
                                None => kids.push(mk(node)),
                            }
                        }
                        if let Some(m) = more() {
                            kids.push(m);
                        }
                        if kids.is_empty() {
                            kids.push(ex.status(&n, &tr("common.empty"), false, ""));
                        }
                        n.imp().level_filter.replace(filter.clone());
                        if keep {
                            ex.reconcile(&n, kids);
                        } else {
                            ex.set_children(&n, kids);
                        }
                    }
                    n.imp().loaded.set(true);
                    n.imp().loading.set(false);
                    n.bump();
                    ex.refresh_filter();
                }
                Err(e) => {
                    if !cursor.is_empty() || keep {
                        // 续取或刷新失败：已有的节点不动
                        for k in Self::kids(&n) {
                            if k.imp().loading.get() {
                                k.imp().loading.set(false);
                                k.bump();
                            }
                        }
                        n.imp().loading.set(false);
                        n.bump();
                        util::toast_error(&e.text());
                        return;
                    }
                    let action = if api::is_host_key_error(&e) { "edit-conn" } else { "" };
                    let kid = ex.status(&n, &e.text(), true, action);
                    ex.set_children(&n, vec![kid]);
                    n.imp().loaded.set(false);
                    if api::is_host_key_error(&e) {
                        if let Some(c) = ctx().conn(&server, &conn_id) {
                            if c.can_manage() {
                                crate::features::connection::open_dialog(&server, &ws, Some(c), "");
                            }
                        }
                    }
                }
            }
        });
    }

    fn kids(n: &TreeNode) -> Vec<TreeNode> {
        let store = n.imp().children.borrow().clone();
        match store {
            Some(s) => (0..s.n_items()).filter_map(|i| s.item(i).and_downcast::<TreeNode>()).collect(),
            None => Vec::new(),
        }
    }

    /// 刷新时沿用的节点换成新数据；带着下一层的分组（已加载过）一并就地更新它的下一层。
    fn update_node(&self, o: &TreeNode, node: &Value) {
        let Kind::Nav { server, ws, conn_id, node: old } = o.kind() else { return };
        if old != *node {
            o.set_kind(Kind::Nav { server: server.clone(), ws: ws.clone(), conn_id: conn_id.clone(), node: node.clone() });
        }
        if !o.imp().loaded.get() {
            return;
        }
        if let Some(list) = node.get("children").and_then(Value::as_array) {
            let old_kids = Self::kids(o);
            let mut kids: Vec<TreeNode> = Vec::new();
            for c in list {
                let key = api::s(c, "key");
                match old_kids.iter().find(|k| matches!(k.kind(), Kind::Nav { node: ref x, .. } if api::s(x, "key") == key)).cloned() {
                    Some(k) => {
                        self.update_node(&k, c);
                        kids.push(k);
                    }
                    None => kids.push(TreeNode::new(Kind::Nav { server: server.clone(), ws: ws.clone(), conn_id: conn_id.clone(), node: c.clone() }, Some(o))),
                }
            }
            if kids.is_empty() {
                kids.push(self.status(o, &tr("common.empty"), false, ""));
            }
            self.reconcile(o, kids);
        }
    }

    /// 把一个节点的子节点换成 `want`，沿用的对象留在原处（只删掉没有了的、插入新出现的），展开状态不丢。
    fn reconcile(&self, n: &TreeNode, want: Vec<TreeNode>) {
        if !self.is_attached(n) {
            return;
        }
        let store = n.store();
        let mut i: u32 = 0;
        for w in &want {
            let cur = store.item(i).and_downcast::<TreeNode>();
            if cur.as_ref() == Some(w) {
                i += 1;
                continue;
            }
            // 在后面：中间的都不要了
            let mut found = None;
            for j in (i + 1)..store.n_items() {
                if store.item(j).and_downcast::<TreeNode>().as_ref() == Some(w) {
                    found = Some(j);
                    break;
                }
            }
            match found {
                Some(j) => store.splice(i, j - i, &[] as &[glib::Object]),
                None => store.insert(i, w),
            }
            i += 1;
        }
        let n_items = store.n_items();
        if n_items > i {
            store.splice(i, n_items - i, &[] as &[glib::Object]);
        }
        n.imp().loaded.set(true);
        n.imp().loading.set(false);
        n.bump();
        self.refresh_filter();
    }

    // ---------- 行 ----------

    fn setup_factory(self: &Rc<Self>, factory: &gtk::SignalListItemFactory) {
        let w = Rc::downgrade(self);
        factory.connect_setup(move |_, obj| {
            let Some(ex) = w.upgrade() else { return };
            let li = obj.downcast_ref::<gtk::ListItem>().expect("ListItem");
            let row = ex.make_row();
            li.set_child(Some(&row.expander));
            ex.rows.borrow_mut().push(row);
        });
        let w = Rc::downgrade(self);
        factory.connect_bind(move |_, obj| {
            let Some(ex) = w.upgrade() else { return };
            let li = obj.downcast_ref::<gtk::ListItem>().expect("ListItem");
            let Some(tlr) = li.item().and_downcast::<gtk::TreeListRow>() else { return };
            let Some(node) = tlr.item().and_downcast::<TreeNode>() else { return };
            let Some(child) = li.child() else { return };
            let row = ex.rows.borrow().iter().find(|r| r.expander.upcast_ref::<gtk::Widget>() == &child).cloned();
            if let Some(row) = row {
                ex.bind_row(&row, &tlr, &node);
            }
        });
        let w = Rc::downgrade(self);
        factory.connect_unbind(move |_, obj| {
            let Some(ex) = w.upgrade() else { return };
            let li = obj.downcast_ref::<gtk::ListItem>().expect("ListItem");
            let Some(child) = li.child() else { return };
            let row = ex.rows.borrow().iter().find(|r| r.expander.upcast_ref::<gtk::Widget>() == &child).cloned();
            if let Some(row) = row {
                if let Some((n, id, tl)) = row.bound.borrow_mut().take() {
                    n.disconnect(id);
                    if let Some((r, id2)) = tl {
                        r.disconnect(id2);
                    }
                }
            }
        });
        let w = Rc::downgrade(self);
        factory.connect_teardown(move |_, obj| {
            let Some(ex) = w.upgrade() else { return };
            let li = obj.downcast_ref::<gtk::ListItem>().expect("ListItem");
            if let Some(child) = li.child() {
                ex.rows.borrow_mut().retain(|r| r.expander.upcast_ref::<gtk::Widget>() != &child);
            }
        });
    }

    fn make_row(self: &Rc<Self>) -> Rc<Row> {
        let root = util::hbox(5);
        root.set_margin_top(1);
        root.set_margin_bottom(1);
        let colorbar = gtk::Box::new(gtk::Orientation::Horizontal, 0);
        colorbar.add_css_class("lemi-colorbar");
        colorbar.set_size_request(3, 14);
        colorbar.set_valign(gtk::Align::Center);
        let icon = icons::image("database", 15);
        let label = gtk::Label::new(None);
        label.set_xalign(0.0);
        util::ellipsize(&label);
        let detail = gtk::Label::new(None);
        detail.add_css_class("lemi-tree-detail");
        detail.set_xalign(1.0);
        detail.set_hexpand(true);
        util::ellipsize(&detail);
        let badge = util::badge("", "");
        let lock = icons::image("lock", 12);
        lock.add_css_class("lemi-muted");
        let dot = gtk::Box::new(gtk::Orientation::Horizontal, 0);
        dot.add_css_class("lemi-dot");
        dot.set_valign(gtk::Align::Center);
        let spinner = gtk::Spinner::new();
        root.append(&colorbar);
        root.append(&icon);
        root.append(&label);
        root.append(&detail);
        root.append(&badge);
        root.append(&lock);
        root.append(&dot);
        root.append(&spinner);
        let expander = gtk::TreeExpander::new();
        expander.set_child(Some(&root));
        let row = Rc::new(Row { root, expander, colorbar, icon, label, detail, badge, lock, dot, spinner, bound: RefCell::new(None) });
        // 右键菜单
        let click = gtk::GestureClick::new();
        click.set_button(gdk::BUTTON_SECONDARY);
        {
            let w = Rc::downgrade(self);
            let r = Rc::downgrade(&row);
            click.connect_pressed(move |_, _, x, y| {
                let (Some(ex), Some(row)) = (w.upgrade(), r.upgrade()) else { return };
                let node = row.bound.borrow().as_ref().map(|(n, _, _)| n.clone());
                if let Some(n) = node {
                    ex.popup_menu(&n, &row.root, x, y);
                }
            });
        }
        row.root.add_controller(click);
        // 单击「加载更多」就续取
        let more_click = gtk::GestureClick::new();
        more_click.set_button(gdk::BUTTON_PRIMARY);
        {
            let w = Rc::downgrade(self);
            let r = Rc::downgrade(&row);
            more_click.connect_released(move |_, _, _, _| {
                let (Some(ex), Some(row)) = (w.upgrade(), r.upgrade()) else { return };
                let node = row.bound.borrow().as_ref().map(|(n, _, _)| n.clone());
                if let Some(n) = node {
                    if matches!(n.kind(), Kind::More { .. }) {
                        glib::idle_add_local_once(move || ex.load_more(&n));
                    }
                }
            });
        }
        row.root.add_controller(more_click);
        // 拖动连接到文件夹 / 工作空间
        let drag = gtk::DragSource::new();
        drag.set_actions(gdk::DragAction::MOVE);
        {
            let r = Rc::downgrade(&row);
            drag.connect_prepare(move |_, _, _| {
                let row = r.upgrade()?;
                let n = row.bound.borrow().as_ref().map(|(n, _, _)| n.clone())?;
                if let Kind::Conn { server, ws, conn } = n.kind() {
                    if conn.can_manage() {
                        let s = format!("lemi-conn\n{server}\n{ws}\n{}", conn.id);
                        return Some(gdk::ContentProvider::for_value(&s.to_value()));
                    }
                }
                None
            });
        }
        row.root.add_controller(drag);
        let drop = gtk::DropTarget::new(glib::Type::STRING, gdk::DragAction::MOVE);
        {
            let w = Rc::downgrade(self);
            let r = Rc::downgrade(&row);
            drop.connect_drop(move |_, v, _, _| {
                let (Some(ex), Some(row)) = (w.upgrade(), r.upgrade()) else { return false };
                let Ok(s) = v.get::<String>() else { return false };
                let target = row.bound.borrow().as_ref().map(|(n, _, _)| n.clone());
                match target {
                    Some(t) => ex.drop_conn(&s, &t),
                    None => false,
                }
            });
            let r = Rc::downgrade(&row);
            drop.connect_enter(move |_, _, _| {
                if let Some(row) = r.upgrade() {
                    row.root.add_css_class("lemi-drop-target");
                }
                gdk::DragAction::MOVE
            });
            let r = Rc::downgrade(&row);
            drop.connect_leave(move |_| {
                if let Some(row) = r.upgrade() {
                    row.root.remove_css_class("lemi-drop-target");
                }
            });
        }
        row.root.add_controller(drop);
        row
    }

    fn bind_row(self: &Rc<Self>, row: &Rc<Row>, tlr: &gtk::TreeListRow, node: &TreeNode) {
        if let Some((n, id, tl)) = row.bound.borrow_mut().take() {
            n.disconnect(id);
            if let Some((r, id2)) = tl {
                r.disconnect(id2);
            }
        }
        row.expander.set_list_row(Some(tlr));
        let r = Rc::downgrade(row);
        let id = node.connect_notify_local(Some("rev"), move |n, _| {
            if let Some(row) = r.upgrade() {
                fill_row(&row, n);
            }
        });
        // 展开时才加载子节点。绑定回调与展开通知里不能同步改模型（列表正在排布行，GTK 4.6 会因此崩溃），放到空闲时做
        let w = Rc::downgrade(self);
        let n2 = node.clone();
        let eid = tlr.connect_expanded_notify(move |r| {
            // 行被销毁（上级收起、这一层重新取）时也会通知，那时 item 已经是空的：不算用户收起
            if r.item().is_none() {
                return;
            }
            let expanded = r.is_expanded();
            if let Some(ex) = w.upgrade() {
                ex.note_expanded(&n2, expanded);
            }
            if expanded {
                let w = w.clone();
                let n2 = n2.clone();
                glib::idle_add_local_once(move || {
                    if let Some(ex) = w.upgrade() {
                        ex.load_children(&n2);
                    }
                });
            }
        });
        if tlr.is_expanded() {
            let w = Rc::downgrade(self);
            let n2 = node.clone();
            glib::idle_add_local_once(move || {
                if let Some(ex) = w.upgrade() {
                    ex.load_children(&n2);
                }
            });
        } else if nav_default_expanded(node) && !collapse_key(node).map(|k| self.collapsed.borrow().contains(&k)).unwrap_or(false) {
            // 带着下一层的分组默认展开（用户收起过的除外）。绑定回调里不能改模型（列表正在排布行）：放到空闲时再展开
            let t = tlr.clone();
            glib::idle_add_local_once(move || {
                if t.item().is_some() && !t.is_expanded() {
                    t.set_expanded(true);
                }
            });
        }
        row.bound.replace(Some((node.clone(), id, Some((tlr.clone(), eid)))));
        fill_row(row, node);
    }

    fn activate_pos(self: &Rc<Self>, pos: u32) {
        let Some(tlr) = self.selection.item(pos).and_downcast::<gtk::TreeListRow>() else { return };
        let Some(n) = tlr.item().and_downcast::<TreeNode>() else { return };
        match n.kind() {
            Kind::Nav { node, .. } => {
                let open = api::s(&node, "open").to_string();
                if !open.is_empty() {
                    self.run_action(&n, &open);
                } else if n.expandable() {
                    tlr.set_expanded(!tlr.is_expanded());
                }
            }
            Kind::Status { action, .. } if !action.is_empty() => self.run_action(&n, &action),
            Kind::More { .. } => self.load_more(&n),
            _ => {
                if n.expandable() {
                    tlr.set_expanded(!tlr.is_expanded());
                }
            }
        }
    }

    // ---------- 展开状态 ----------

    /// 用户展开 / 收起了一个节点：默认展开的分组被收起时记住（重启后仍收起），再展开时忘掉。
    fn note_expanded(&self, n: &TreeNode, expanded: bool) {
        if !nav_default_expanded(n) {
            return;
        }
        let Some(k) = collapse_key(n) else { return };
        let changed = {
            let mut set = self.collapsed.borrow_mut();
            if expanded {
                set.remove(&k)
            } else {
                set.insert(k)
            }
        };
        if changed {
            self.save_collapsed();
        }
    }

    fn save_collapsed(&self) {
        let mut list: Vec<String> = self.collapsed.borrow().iter().cloned().collect();
        list.sort();
        list.truncate(MAX_COLLAPSED);
        ctx().update_settings(json!({"ui": {"linux_tree": {"collapsed": list}}}));
    }

    // ---------- 加载更多 ----------

    /// 续取「加载更多」所在的一层。
    fn load_more(self: &Rc<Self>, more: &TreeNode) {
        let Kind::More { server, ws, conn_id, path, catalog, cursor, .. } = more.kind() else { return };
        if more.imp().loading.get() {
            return;
        }
        if let Some(p) = more.parent() {
            self.load_nav(&p, &server, &ws, &conn_id, path, &catalog, &cursor);
        }
    }

    // ---------- 搜索 ----------

    fn apply_filter(&self, q: &str) {
        self.query.replace(q.trim().to_lowercase());
        self.refresh_filter();
        // 停顿 300 毫秒后把过滤条件交给服务端（非关系库的非根层）
        if let Some(id) = self.filter_timer.borrow_mut().take() {
            id.remove();
        }
        let w = self.me.borrow().clone();
        let id = glib::timeout_add_local_once(std::time::Duration::from_millis(300), move || {
            if let Some(ex) = w.upgrade() {
                ex.filter_timer.borrow_mut().take();
                ex.apply_nav_filter();
            }
        });
        self.filter_timer.replace(Some(id));
    }

    /// 过滤条件变了：按别的条件取的层重新取（展开着的立即取，收起的清掉、下次展开时再取）。
    fn apply_nav_filter(&self) {
        let f = self.search.text().trim().to_string();
        if *self.nav_filter.borrow() == f {
            return;
        }
        self.nav_filter.replace(f.clone());
        // 展开着的节点
        let mut expanded: Vec<TreeNode> = Vec::new();
        for i in 0..self.tree.n_items() {
            if let Some(row) = self.tree.row(i) {
                if row.is_expanded() {
                    if let Some(n) = row.item().and_downcast::<TreeNode>() {
                        expanded.push(n);
                    }
                }
            }
        }
        let mut stale: Vec<(TreeNode, bool)> = Vec::new();
        fn walk(n: &TreeNode, ex: &Explorer, _f: &str, expanded: &[TreeNode], out: &mut Vec<(TreeNode, bool)>) {
            for k in Explorer::kids(n) {
                if let Kind::Nav { node, .. } = k.kind() {
                    if k.imp().loaded.get() && node.get("children").and_then(Value::as_array).is_none() {
                        let want = ex.filter_for(&k);
                        if *k.imp().level_filter.borrow() != want {
                            out.push((k.clone(), expanded.contains(&k)));
                            continue;
                        }
                    }
                }
                walk(&k, ex, _f, expanded, out);
            }
        }
        for i in 0..self.roots.n_items() {
            if let Some(r) = self.roots.item(i).and_downcast::<TreeNode>() {
                walk(&r, self, &f, &expanded, &mut stale);
            }
        }
        for (n, open) in stale {
            if open {
                n.imp().loaded.set(false);
                self.load_children(&n);
            } else {
                n.imp().loaded.set(false);
                n.imp().level_filter.replace(String::new());
                self.replace_children(&n, Vec::new());
                n.bump();
            }
        }
    }

    /// 计算命中集合。关系库：自己或任何已加载的子孙名称匹配就保留；非关系库：库与分组（容器）不按名称过滤、上级显示时跟着显示，
    /// 服务端已经按当前条件过滤过的层整层算匹配。命中的祖先自动展开。
    fn refresh_filter(&self) {
        let q = self.query.borrow().clone();
        let raw = self.search.text().trim().to_string();
        let mut set = HashSet::new();
        if !q.is_empty() {
            let mut nonrel: std::collections::HashMap<String, bool> = std::collections::HashMap::new();
            // 第一遍（自下而上）：强匹配 = 自己匹配或有子孙匹配
            fn strong(n: &TreeNode, q: &str, raw: &str, nonrel: &mut std::collections::HashMap<String, bool>, out: &mut std::collections::HashMap<String, bool>) -> bool {
                let mut hit = match n.kind() {
                    Kind::Nav { server, conn_id, node, .. } => {
                        let nr = *nonrel.entry(format!("{server}/{conn_id}")).or_insert_with(|| non_relational(&server, &conn_id));
                        if nr {
                            let server_matched = n.parent().map(|p| !raw.is_empty() && *p.imp().level_filter.borrow() == raw).unwrap_or(false);
                            server_matched || (!nav::is_container(&node) && n.name().to_lowercase().contains(q))
                        } else {
                            n.name().to_lowercase().contains(q)
                        }
                    }
                    _ => n.name().to_lowercase().contains(q),
                };
                if let Some(store) = n.imp().children.borrow().as_ref() {
                    for i in 0..store.n_items() {
                        if let Some(k) = store.item(i).and_downcast::<TreeNode>() {
                            if strong(&k, q, raw, nonrel, out) {
                                hit = true;
                            }
                        }
                    }
                }
                out.insert(node_key(n), hit);
                hit
            }
            let mut strong_map = std::collections::HashMap::new();
            for i in 0..self.roots.n_items() {
                if let Some(n) = self.roots.item(i).and_downcast::<TreeNode>() {
                    strong(&n, &q, &raw, &mut nonrel, &mut strong_map);
                }
            }
            // 第二遍（自上而下）：显示 = 强匹配，或非关系库的容器且上级显示
            fn shown(n: &TreeNode, parent_shown: bool, strong_map: &std::collections::HashMap<String, bool>, nonrel: &std::collections::HashMap<String, bool>, set: &mut HashSet<String>) {
                let key = node_key(n);
                let mut show = strong_map.get(&key).copied().unwrap_or(false);
                if !show && parent_shown {
                    if let Kind::Nav { server, conn_id, node, .. } = n.kind() {
                        if nonrel.get(&format!("{server}/{conn_id}")).copied().unwrap_or(false) && nav::is_container(&node) {
                            show = true;
                        }
                    }
                }
                if show {
                    set.insert(key);
                }
                if let Some(store) = n.imp().children.borrow().as_ref() {
                    for i in 0..store.n_items() {
                        if let Some(k) = store.item(i).and_downcast::<TreeNode>() {
                            shown(&k, show, strong_map, nonrel, set);
                        }
                    }
                }
            }
            for i in 0..self.roots.n_items() {
                if let Some(n) = self.roots.item(i).and_downcast::<TreeNode>() {
                    shown(&n, false, &strong_map, &nonrel, &mut set);
                }
            }
        }
        self.matches.replace(set);
        self.filter.changed(gtk::FilterChange::Different);
        if !q.is_empty() {
            // 展开命中的祖先（只展开已经加载过的）
            let mut i = 0;
            while i < self.tree.n_items() {
                if let Some(row) = self.tree.row(i) {
                    if let Some(n) = row.item().and_downcast::<TreeNode>() {
                        if self.matches.borrow().contains(&node_key(&n)) && n.imp().loaded.get() && !row.is_expanded() && n.store().n_items() > 0 {
                            let any_child_hit = (0..n.store().n_items()).filter_map(|j| n.store().item(j).and_downcast::<TreeNode>()).any(|k| self.matches.borrow().contains(&node_key(&k)));
                            if any_child_hit {
                                row.set_expanded(true);
                            }
                        }
                    }
                }
                i += 1;
            }
        }
    }

    // ---------- 拖动 ----------

    fn drop_conn(&self, payload: &str, target: &TreeNode) -> bool {
        let parts: Vec<&str> = payload.split('\n').collect();
        if parts.len() != 4 || parts[0] != "lemi-conn" {
            return false;
        }
        let (server, ws, id) = (parts[1].to_string(), parts[2].to_string(), parts[3].to_string());
        let folder = match target.kind() {
            Kind::Folder { server: s, ws: w, name } if s == server && w == ws => name,
            Kind::Workspace { server: s, ws: w, .. } if s == server && w == ws => String::new(),
            Kind::Conn { server: s, ws: w, conn } if s == server && w == ws => conn.folder,
            _ => return false,
        };
        let Some(c) = ctx().conn(&server, &id) else { return false };
        if c.folder == folder {
            return false;
        }
        let me = self.me.borrow().clone();
        glib::spawn_future_local(async move {
            let body = json!({
                "name": c.name, "driver": c.driver, "params": c.params, "network": c.network, "color": c.color, "folder": folder,
                "env": c.env, "read_only": c.read_only, "ai_level": c.ai_level, "ai_allow": c.ai_allow, "notes": c.notes,
            });
            match api::put(&server, &format!("/connections/{}", api::enc(&id)), body).await {
                Ok(_) => {
                    if let Some(ex) = me.upgrade() {
                        ex.reload_workspace(&server, &ws);
                    }
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
        true
    }

    /// 在对象树里展开到某个连接并选中它（打开本机 SQLite 文件之后，§5.3）。
    pub fn reveal_connection(&self, server: &str, ws: &str, conn_id: &str) {
        let me = self.me.borrow().clone();
        let (server, ws, conn_id) = (server.to_string(), ws.to_string(), conn_id.to_string());
        let folder = ctx().conn(&server, &conn_id).map(|c| c.folder).unwrap_or_default();
        glib::spawn_future_local(async move {
            for _ in 0..40 {
                let Some(ex) = me.upgrade() else { return };
                let mut done = false;
                for i in 0..ex.selection.n_items() {
                    let Some(row) = ex.selection.item(i).and_downcast::<gtk::TreeListRow>() else { continue };
                    let Some(n) = row.item().and_downcast::<TreeNode>() else { continue };
                    let open = match n.kind() {
                        Kind::Server { id } => id == server,
                        Kind::Workspace { server: s, ws: w, .. } => s == server && w == ws,
                        Kind::Folder { server: s, ws: w, name } => s == server && w == ws && name == folder,
                        Kind::Conn { server: s, conn, .. } if s == server && conn.id == conn_id => {
                            row.set_expanded(true);
                            ex.selection.set_selected(i);
                            let _ = ex.list.activate_action("list.scroll-to-item", Some(&i.to_variant()));
                            done = true;
                            false
                        }
                        _ => false,
                    };
                    if open && !row.is_expanded() {
                        row.set_expanded(true);
                    }
                    if done {
                        break;
                    }
                }
                if done {
                    return;
                }
                glib::timeout_future(std::time::Duration::from_millis(150)).await;
            }
        });
    }

    /// 重新加载某个工作空间（连接增删改之后）。
    pub fn reload_workspace(&self, server: &str, ws: &str) {
        for i in 0..self.roots.n_items() {
            let Some(s) = self.roots.item(i).and_downcast::<TreeNode>() else { continue };
            if s.server_id() != server {
                continue;
            }
            let store = s.store();
            for j in 0..store.n_items() {
                if let Some(w) = store.item(j).and_downcast::<TreeNode>() {
                    if w.ws_id() == ws && matches!(w.kind(), Kind::Workspace { .. }) {
                        self.reload_node(&w);
                    }
                }
            }
        }
    }

    /// 某个对象的结构改了（驱动结构页 changed、管理动作完成）：重新取对象所在的层；没找到对象时重新取它所在的库。
    pub fn reload_object(&self, server: &str, conn_id: &str, catalog: &str, db: &str, table: &str) {
        let mut parents: Vec<TreeNode> = Vec::new();
        let mut dbs: Vec<TreeNode> = Vec::new();
        fn walk(n: &TreeNode, server: &str, conn_id: &str, catalog: &str, db: &str, table: &str, parents: &mut Vec<TreeNode>, dbs: &mut Vec<TreeNode>) {
            for k in Explorer::kids(n) {
                if let Kind::Nav { server: s0, conn_id: c0, node, .. } = k.kind() {
                    if s0 == server && c0 == conn_id && nav::ref_of(&node, "catalog") == catalog && nav::ref_of(&node, "db") == db {
                        if !table.is_empty() && nav::ref_of(&node, "table") == table {
                            if let Some(p) = k.parent() {
                                if !parents.contains(&p) {
                                    parents.push(p);
                                }
                            }
                        } else if api::s(&node, "kind") == "database" && k.imp().loaded.get() {
                            dbs.push(k.clone());
                        }
                    }
                }
                walk(&k, server, conn_id, catalog, db, table, parents, dbs);
            }
        }
        for i in 0..self.roots.n_items() {
            if let Some(r) = self.roots.item(i).and_downcast::<TreeNode>() {
                walk(&r, server, conn_id, catalog, db, table, &mut parents, &mut dbs);
            }
        }
        let list = if parents.is_empty() { dbs } else { parents };
        for p in list {
            if p.imp().loaded.get() {
                self.reload_node(&p);
            }
        }
    }

    /// 驱动界面扩展用的节点上下文；refresh 重新取节点所在的层与节点自己的下一层。
    fn node_ctx(self: &Rc<Self>, n: &TreeNode, conn: &Conn, node: &Value) -> NodeCtx {
        let me = Rc::downgrade(self);
        let nn = n.clone();
        NodeCtx {
            server: n.server_id(),
            conn: conn.clone(),
            node: node.clone(),
            can_write: conn.can_write(),
            can_manage: conn.can_manage(),
            refresh: Rc::new(move || {
                let Some(ex) = me.upgrade() else { return };
                // 节点自己的下一层（加载过的）
                if nn.expandable() && nn.imp().loaded.get() && ex.is_attached(&nn) {
                    ex.reload_node(&nn);
                }
                // 节点所在的层（改名、删除后节点本身变了）
                if let Some(p) = nn.parent() {
                    if ex.is_attached(&p) && p.imp().loaded.get() {
                        ex.reload_node(&p);
                    }
                }
            }),
        }
    }

    fn selected_node(&self) -> Option<TreeNode> {
        self.selection.selected_item().and_downcast::<gtk::TreeListRow>().and_then(|r| r.item()).and_downcast::<TreeNode>()
    }

    /// 新建控制台：选中的连接 / 库；没有选中时打开当前工作空间的第一个连接。
    pub fn new_console_for_selection(&self) {
        if let Some(n) = self.selected_node() {
            if let Some(c) = n.conn() {
                let (catalog, db) = match n.kind() {
                    Kind::Nav { node, .. } => (nav::ref_of(&node, "catalog"), nav::ref_of(&node, "db")),
                    _ => (String::new(), String::new()),
                };
                crate::features::console::open_cat(&n.server_id(), &c, &catalog, &db, "", false);
                return;
            }
        }
        if let Some(t) = crate::app::workbench().and_then(|w| w.active()) {
            if let Some(c) = ctx().conn(&t.page.server(), &t.page.conn_id()) {
                crate::features::console::open(&t.page.server(), &c, &t.page.db(), "", false);
                return;
            }
        }
        util::toast_info(&tr("linux.tree.pickConnection"));
    }

    pub fn new_connection_for_selection(&self) {
        let (server, ws) = match self.selected_node() {
            Some(n) if !n.ws_id().is_empty() => (n.server_id(), n.ws_id()),
            _ => match ctx().current_workspace() {
                Some((s, w)) => (s.id, w.id),
                None => return,
            },
        };
        let folder = match self.selected_node().map(|n| n.kind()) {
            Some(Kind::Folder { name, .. }) => name,
            _ => String::new(),
        };
        crate::features::connection::open_dialog(&server, &ws, None, &folder);
    }

    // ---------- 右键菜单 ----------

    fn install_actions(self: &Rc<Self>) {
        let group = gio::SimpleActionGroup::new();
        let a = gio::SimpleAction::new("run", Some(glib::VariantTy::STRING));
        let w = Rc::downgrade(self);
        a.connect_activate(move |_, p| {
            let Some(ex) = w.upgrade() else { return };
            let Some(verb) = p.and_then(|v| v.get::<String>()) else { return };
            let n = ex.menu_node.borrow().clone();
            if let Some(n) = n {
                ex.run_action(&n, &verb);
            }
        });
        group.add_action(&a);
        self.list.insert_action_group("tree", Some(&group));
    }

    fn popup_menu(self: &Rc<Self>, n: &TreeNode, anchor: &gtk::Box, x: f64, y: f64) {
        self.menu_node.replace(Some(n.clone()));
        let menu = gio::Menu::new();
        let mut sec = gio::Menu::new();
        let add = |m: &gio::Menu, label: &str, verb: &str| {
            let it = gio::MenuItem::new(Some(label), None);
            it.set_action_and_target_value(Some("tree.run"), Some(&verb.to_variant()));
            m.append_item(&it);
        };
        match n.kind() {
            Kind::Server { id } => {
                let s = ctx().server(&id).unwrap_or_default();
                if s.is_local() {
                    add(&sec, &tr("service.title"), "service");
                } else {
                    if s.connected() {
                        add(&sec, &tr("auth.logout"), "logout");
                    } else {
                        add(&sec, &tr("auth.login"), "login");
                    }
                    add(&sec, &tr("server.reconnect"), "reconnect");
                    menu.append_section(None, &sec);
                    sec = gio::Menu::new();
                    add(&sec, &tr("common.edit"), "edit-server");
                    add(&sec, &tr("common.remove"), "remove-server");
                }
                menu.append_section(None, &sec);
                let s2 = gio::Menu::new();
                add(&s2, &tr("common.refresh"), "refresh");
                menu.append_section(None, &s2);
            }
            Kind::Workspace { .. } | Kind::Folder { .. } => {
                add(&sec, &tr("explorer.newConnection"), "new-connection");
                add(&sec, &tr("common.refresh"), "refresh");
                if matches!(n.kind(), Kind::Workspace { .. }) {
                    add(&sec, &tr("shell.workspaceSettings"), "ws-settings");
                }
                menu.append_section(None, &sec);
            }
            Kind::Conn { conn, .. } => {
                add(&sec, &tr("explorer.newConsole"), "console");
                add(&sec, &tr("common.refresh"), "refresh");
                add(&sec, &tr("explorer.test"), "test");
                menu.append_section(None, &sec);
                // 各功能模块的连接动作（同网页版 registerTreeAction 的顺序：监控、账号、备份、健康）
                let server = n.server_id();
                let caps = ctx().driver(&server, &conn.driver).map(|d| d.capabilities).unwrap_or_default();
                let has = |c: &str| caps.iter().any(|x| x == c);
                let role = ctx().server(&server).and_then(|s| s.workspaces().into_iter().find(|w| w.id == conn.workspace_id)).map(|w| w.rank()).unwrap_or(0);
                let mut extra: Vec<Vec<(String, &str)>> = Vec::new();
                if has("monitor") {
                    extra.push(vec![(tr(if conn.driver == "sqlite" { "monitor.titleSqlite" } else { "monitor.title" }), "monitor")]);
                }
                if has("users") && conn.can_manage() {
                    extra.push(vec![(tr("dbusers.title"), "accounts")]);
                }
                if conn.driver == "mysql" || conn.driver == "sqlite" {
                    let mut items = vec![(tr("backup.tree.plans"), "backup-plans")];
                    if role >= role_rank("member") && (conn.access == "write" || conn.access == "manage") && !conn.read_only {
                        items.push((tr("backup.tree.runNow"), "backup-now"));
                    }
                    extra.push(items);
                }
                extra.push(vec![(tr("health.tree"), "health")]);
                for items in extra {
                    let s2 = gio::Menu::new();
                    for (label, verb) in items {
                        add(&s2, &label, verb);
                    }
                    menu.append_section(None, &s2);
                }
                if conn.can_manage() {
                    let s2 = gio::Menu::new();
                    add(&s2, &tr("common.edit"), "edit-conn");
                    add(&s2, &tr("common.delete"), "delete-conn");
                    menu.append_section(None, &s2);
                }
            }
            Kind::Nav { node, server, conn_id, .. } if !ctx().conn(&server, &conn_id).map(|c| nav::legacy(&server, &c, &node)).unwrap_or(true) => {
                // 非关系库与 PostgreSQL 另有的节点：按动作词表分组，驱动追加的菜单项插在危险操作之前
                let Some(conn) = ctx().conn(&server, &conn_id) else { return };
                let mut groups: Vec<Vec<String>> = nav::menu_groups(&node, conn.can_write(), conn.can_manage()).into_iter().map(|g| g.into_iter().map(String::from).collect()).collect();
                let extra = drivers::get(&conn.driver).and_then(|d| d.menu.clone()).map(|f| f(&self.node_ctx(n, &conn, &node))).unwrap_or_default();
                let danger_last = groups.last().map(|g| g.iter().all(|a| nav::is_danger(a))).unwrap_or(false);
                let extra_at = if danger_last { groups.len() - 1 } else { groups.len() };
                let xg = gio::SimpleActionGroup::new();
                let mut inserted = extra.is_empty();
                for (gi, g) in groups.drain(..).enumerate() {
                    if gi == extra_at && !inserted {
                        menu.append_section(None, &extra_section(&extra, &xg));
                        inserted = true;
                    }
                    let s = gio::Menu::new();
                    for a in &g {
                        add(&s, &nav::action_label(a), a);
                    }
                    menu.append_section(None, &s);
                }
                if !inserted {
                    menu.append_section(None, &extra_section(&extra, &xg));
                }
                self.list.insert_action_group("treex", Some(&xg));
            }
            Kind::Nav { node, server, conn_id, .. } => {
                let can_write = ctx().conn(&server, &conn_id).map(|c| c.can_write()).unwrap_or(false);
                let actions: Vec<String> = api::arr(&node, "actions").iter().filter_map(|v| v.as_str().map(String::from)).collect();
                let groups: [&[&str]; 5] = [
                    &["data", "console", "design", "new_table", "ddl", "erd"],
                    &["export", "dump", "import", "run_sql_file"],
                    &["copy_name", "copy_select", "copy_insert", "refresh"],
                    &["rename"],
                    &["truncate", "drop"],
                ];
                for g in groups {
                    let s = gio::Menu::new();
                    for verb in g.iter() {
                        let has = actions.iter().any(|a| a == verb) || (matches!(*verb, "copy_select" | "copy_insert") && actions.iter().any(|a| a == "data"));
                        if !has {
                            continue;
                        }
                        if matches!(*verb, "import" | "run_sql_file" | "truncate" | "drop" | "rename" | "new_table") && !can_write {
                            continue;
                        }
                        if *verb == "rename" {
                            continue;
                        }
                        add(&s, &verb_label(verb), verb);
                    }
                    if s.n_items() > 0 {
                        menu.append_section(None, &s);
                    }
                }
            }
            Kind::Status { action, .. } if !action.is_empty() => {
                add(&sec, &verb_label(&action), &action);
                menu.append_section(None, &sec);
            }
            _ => return,
        }
        if menu.n_items() == 0 {
            return;
        }
        let pop = gtk::PopoverMenu::from_model(Some(&menu));
        pop.set_parent(anchor);
        pop.set_has_arrow(false);
        pop.set_halign(gtk::Align::Start);
        pop.set_pointing_to(Some(&gdk::Rectangle::new(x as i32, y as i32, 1, 1)));
        pop.connect_closed(|p| {
            let p = p.clone();
            glib::idle_add_local_once(move || p.unparent());
        });
        pop.popup();
    }

    /// 执行一个动作（右键菜单与双击共用）。
    fn run_action(self: &Rc<Self>, n: &TreeNode, verb: &str) {
        let server = n.server_id();
        let ws = n.ws_id();
        let parent = util::root_window(&self.root);
        // /nav 节点上驱动接管了的动作（DriverUi.actions，任何动作都可以接管）交给驱动
        if let Kind::Nav { node, .. } = n.kind() {
            if let Some(c) = n.conn() {
                if let Some(f) = Self::driver_action(&c, verb) {
                    f(&self.node_ctx(n, &c, &node));
                    return;
                }
            }
        }
        match verb {
            "refresh" => {
                // 对象节点刷新它所在的层
                if n.expandable() {
                    self.reload_node(n);
                } else if let Some(p) = n.parent() {
                    self.reload_node(&p);
                }
            }
            "login" => crate::features::servers::prompt_login(&server),
            "logout" => crate::features::servers::logout(&server),
            "reconnect" => crate::features::servers::reconnect(&server),
            "fix" => crate::features::servers::fix_error(&server),
            "edit-server" => crate::features::servers::edit_server_dialog(&server),
            "remove-server" => crate::features::servers::remove_server(&server),
            "service" => crate::features::settings::open(Some("service")),
            "ws-settings" => {
                ctx().set_current(&server, &ws);
                crate::features::settings::open(Some("workspace"));
            }
            "new-connection" => {
                let folder = match n.kind() {
                    Kind::Folder { name, .. } => name,
                    _ => String::new(),
                };
                crate::features::connection::open_dialog(&server, &ws, None, &folder);
            }
            "edit" | "edit-conn" => {
                if let Some(c) = n.conn().or_else(|| n.parent().and_then(|p| p.conn())) {
                    crate::features::connection::open_dialog(&server, &ws, Some(c), "");
                } else if verb == "edit" {
                    crate::features::servers::edit_server_dialog(&server);
                }
            }
            "delete-conn" => {
                let Some(c) = n.conn() else { return };
                let me = self.me.borrow().clone();
                glib::spawn_future_local(async move {
                    if !dialogs::confirm(parent.as_ref(), &trf!("explorer.deleteTitle", name = c.name), &tr("explorer.deleteHint"), &tr("common.delete"), true).await {
                        return;
                    }
                    match api::del(&server, &format!("/connections/{}", api::enc(&c.id))).await {
                        Ok(_) => {
                            if let Some(wb) = crate::app::workbench() {
                                wb.close_for_connection(&server, &c.id);
                            }
                            if let Some(ex) = me.upgrade() {
                                ex.reload_workspace(&server, &ws);
                            }
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            }
            "test" => {
                let Some(c) = n.conn() else { return };
                glib::spawn_future_local(async move {
                    match api::post(&server, &format!("/connections/{}/test", api::enc(&c.id)), json!({})).await {
                        Ok(r) => {
                            let sv = r.get("server").cloned().unwrap_or(Value::Null);
                            util::toast_ok(&trf!("explorer.testOk", product = api::s(&sv, "product"), version = api::s(&sv, "version"), ms = api::i(&r, "latency_ms")));
                        }
                        Err(e) => util::toast_error(&e.text()),
                    }
                });
            }
            "console" => {
                let Some(c) = n.conn() else { return };
                crate::features::console::open_cat(&server, &c, &nav_ref(n, "catalog"), &nav_ref(n, "db"), "", false);
            }
            "monitor" | "accounts" | "backup-plans" | "backup-now" | "health" if matches!(n.kind(), Kind::Conn { .. }) => {
                let Some(c) = n.conn() else { return };
                match verb {
                    "monitor" => crate::features::monitor::open(&server, &c, ""),
                    "accounts" => crate::features::accounts::open(&server, &c),
                    "backup-plans" => crate::features::backup::open_view(&server, &c.workspace_id, "plans", Some(&c.id)),
                    "backup-now" => crate::features::backup::run_now(&server, &c.workspace_id, &c),
                    _ => crate::features::health::open_view(&server, &c.workspace_id, Some(&c.id)),
                }
            }
            _ => {
                let Some(c) = n.conn() else { return };
                let Kind::Nav { node, .. } = n.kind() else { return };
                let legacy = nav::legacy(&server, &c, &node);
                let catalog = nav::ref_of(&node, "catalog");
                let db = nav::ref_of(&node, "db");
                let object = nav::object_of(&node);
                match verb {
                    "data" => hosts::open_data(&server, &c, &catalog, &db, &object, &Value::Null),
                    "export" if !legacy || !catalog.is_empty() => {
                        let table = if nav::ref_of(&node, "table").is_empty() { None } else { Some(object) };
                        crate::features::dataio::export_dialog_ex(&server, &c, crate::features::dataio::ExportOpts { catalog, db, table, ..Default::default() });
                    }
                    "copy_name" if !legacy => {
                        util::copy_text(&nav::copy_name_of(&node));
                        util::toast_info(&tr("common.copied"));
                    }
                    v if !legacy && nav::structure_section(v).is_some() => {
                        hosts::open_structure(&server, &c, &catalog, &db, &object, nav::structure_section(v).unwrap_or("fields"));
                    }
                    v if !legacy && nav::is_admin(v) => {
                        let ctx = self.node_ctx(n, &c, &node);
                        hosts::run_action(&ctx, v, parent.as_ref());
                    }
                    // 关系库的表操作带上 catalog（PostgreSQL 的数据库；空 = 连接设置的默认数据库）
                    "import" if legacy => crate::features::dataio::import_dialog_cat(&server, &c, &catalog, &db, &object),
                    "dump" if legacy => {
                        let typ = { let t = nav::ref_of(&node, "type"); if t.is_empty() { api::s(&node, "kind").to_string() } else { t } };
                        let tables = if matches!(typ.as_str(), "table" | "view") { vec![object] } else { Vec::new() };
                        crate::features::dataio::dump_dialog_cat(&server, &c, &catalog, &db, tables);
                    }
                    "run_sql_file" if legacy => crate::features::dataio::run_sql_file_dialog_cat(&server, &c, &catalog, &db),
                    "truncate" | "drop" if legacy => crate::features::dataio::danger_table_op_cat(&server, &c, &catalog, &db, &object, verb),
                    "copy_select" | "copy_insert" => crate::features::dataio::copy_template_cat(&server, &c, &catalog, &db, &object, verb == "copy_insert"),
                    _ => crate::features::nav_action(&server, &c, &node, verb, parent.as_ref()),
                }
            }
        }
    }

    /// 驱动登记接管的动作（DriverUi.actions）。
    fn driver_action(c: &Conn, verb: &str) -> Option<Rc<dyn Fn(&NodeCtx)>> {
        drivers::get(&c.driver).and_then(|d| d.actions.get(verb).cloned())
    }

    /// 自测：展开到第一张表。
    pub async fn expand_for_selftest(&self) {
        for _ in 0..6 {
            let mut i = 0;
            let mut changed = false;
            while i < self.tree.n_items() {
                if let Some(row) = self.tree.row(i) {
                    if let Some(n) = row.item().and_downcast::<TreeNode>() {
                        let kind_ok = match n.kind() {
                            Kind::Nav { node, .. } => !matches!(api::s(&node, "kind"), "table" | "view" | "procedure" | "function" | "trigger" | "event" | "column"),
                            Kind::Status { .. } | Kind::More { .. } => false,
                            _ => true,
                        };
                        if kind_ok && n.expandable() && !row.is_expanded() && i < 40 {
                            row.set_expanded(true);
                            changed = true;
                        }
                    }
                }
                i += 1;
            }
            glib::timeout_future(std::time::Duration::from_millis(700)).await;
            if !changed {
                break;
            }
        }
    }
}

/// 分组文件夹名称的文案键（关系库旧对象树的分组在 explorer.<分组>，其余在 explorer.group.<分组>）。
fn nav_group_key(node: &Value) -> String {
    let group = api::s(node, "group");
    if api::s(node, "kind") != "folder" || group.is_empty() {
        return String::new();
    }
    if matches!(group, "tables" | "views" | "procedures" | "functions" | "triggers" | "events") {
        format!("explorer.{group}")
    } else {
        format!("explorer.group.{group}")
    }
}

/// 默认展开：带着下一层的分组文件夹（与网页版一致）。
fn nav_default_expanded(n: &TreeNode) -> bool {
    match n.kind() {
        Kind::Nav { node, .. } => api::s(&node, "kind") == "folder" && node.get("children").map(Value::is_array).unwrap_or(false),
        _ => false,
    }
}

/// 节点图标：服务端给的图标名在图标集里就用它，否则按节点类型取。
fn nav_icon(node: &Value) -> String {
    let icon = api::s(node, "icon");
    if !icon.is_empty() && icons::has(icon) {
        return icon.to_string();
    }
    match api::s(node, "kind") {
        "catalog" => "catalog",
        "database" => "database",
        "folder" => "folder",
        "table" => "table",
        "view" => "view",
        "matview" => "matview",
        "partition" => "partition",
        "procedure" => "procedure",
        "function" => "function",
        "trigger" => "trigger",
        "event" => "event",
        "sequence" => "sequence",
        "type" => "datatype",
        "extension" => "extension",
        "collection" => "collection",
        "gridfs" => "gridfs",
        "index" => "index",
        "datastream" => "datastream",
        "alias" => "link",
        "template" => "template",
        "key" => "key",
        "column" => "column",
        "user" => "user",
        "role" => "shield",
        _ if !icon.is_empty() => icon,
        _ => "page-empty",
    }
    .to_string()
}

fn nav_ref(n: &TreeNode, key: &str) -> String {
    match n.kind() {
        Kind::Nav { node, .. } => node.get("ref").and_then(|r| r.get(key)).and_then(Value::as_str).unwrap_or("").to_string(),
        _ => String::new(),
    }
}

fn verb_label(verb: &str) -> String {
    let key = match verb {
        "data" => "explorer.openData",
        "console" => "explorer.newConsole",
        "design" => "designer.design",
        "new_table" => "designer.newTable",
        "ddl" => "ddl.view",
        "erd" => "erd.open",
        "export" => "dataio.exportData",
        "dump" => "dataio.exportSqlFile",
        "import" => "dataio.importData",
        "run_sql_file" => "dataio.runSqlFile",
        "copy_name" => "explorer.copyName",
        "copy_select" => "dataio.copySelect",
        "copy_insert" => "dataio.copyInsert",
        "refresh" => "common.refresh",
        "truncate" => "dataio.truncate",
        "drop" => "dataio.drop",
        "login" => "auth.login",
        "reconnect" => "server.reconnect",
        "fix" => "linux.server.fix",
        "edit" | "edit-conn" => "common.edit",
        "new-connection" => "explorer.newConnection",
        other => return tr(&format!("linux.nav.{other}")),
    };
    tr(key)
}

/// 行内容随节点变化。
fn fill_row(row: &Row, n: &TreeNode) {
    row.colorbar.set_visible(false);
    row.detail.set_visible(false);
    row.detail.set_tooltip_text(None);
    row.badge.set_visible(false);
    row.lock.set_visible(false);
    row.dot.set_visible(false);
    row.spinner.set_visible(n.imp().loading.get());
    if n.imp().loading.get() {
        row.spinner.start();
    } else {
        row.spinner.stop();
    }
    row.root.remove_css_class("lemi-prod-left");
    row.label.remove_css_class("lemi-tree-error");
    row.label.remove_css_class("lemi-muted");
    row.label.set_text(&n.name());
    row.root.set_tooltip_text(None);
    for c in ["connected", "connecting", "offline", "error", "auth_required", "up", "down", "partial", "none"] {
        row.dot.remove_css_class(c);
    }
    match n.kind() {
        Kind::Server { id } => {
            let s = ctx().server(&id).unwrap_or_default();
            icons::set_image(&row.icon, if s.is_local() { "monitor" } else { "server" });
            row.dot.set_visible(true);
            row.dot.add_css_class(if s.state.is_empty() { "connecting" } else { &s.state });
            if !s.error.is_empty() {
                row.root.set_tooltip_text(Some(&s.error));
            }
            if s.is_local() && ctx().service_enabled() {
                row.badge.set_text(&tr("linux.service.badge"));
                row.badge.set_css_classes(&["lemi-badge", "accent"]);
                row.badge.set_visible(true);
            }
            if !s.color.is_empty() {
                if let Some(c) = crate::core::palette::parse(&s.color) {
                    set_bar_color(&row.colorbar, &c);
                    row.colorbar.set_visible(true);
                }
            }
        }
        Kind::Workspace { role, .. } => {
            icons::set_image(&row.icon, "folder");
            if !role.is_empty() {
                row.detail.set_text(&tr(&format!("settings.roles.{role}")));
                row.detail.set_visible(true);
            }
        }
        Kind::Folder { .. } => icons::set_image(&row.icon, "folder"),
        Kind::Conn { server, conn, .. } => {
            let file = ctx().driver(&server, &conn.driver).map(|d| d.file_based).unwrap_or(conn.driver == "sqlite");
            let icon = if icons::has(&conn.driver) { conn.driver.as_str() } else if file { "file" } else { "server" };
            icons::set_image(&row.icon, icon);
            if !conn.color.is_empty() {
                if let Some(c) = crate::core::palette::parse(&conn.color) {
                    set_bar_color(&row.colorbar, &c);
                    row.colorbar.set_visible(true);
                }
            }
            if !conn.env.is_empty() {
                row.badge.set_text(&tr(&format!("explorer.env.{}", conn.env)));
                let kind = match conn.env.as_str() {
                    "prod" => "danger",
                    "test" => "warning",
                    _ => "success",
                };
                row.badge.set_css_classes(&["lemi-badge", kind]);
                row.badge.set_visible(true);
            }
            if conn.is_prod() {
                row.root.add_css_class("lemi-prod-left");
            }
            row.lock.set_visible(conn.read_only || conn.access == "read");
            if conn.local_only {
                row.detail.set_text(&tr("conn.local_only"));
                row.detail.set_visible(true);
                row.detail.set_tooltip_text(Some(&tr("conn.local_only_help")));
            }
            if let Some(h) = ctx().health(&server, &conn.id) {
                let st = h.get("status").and_then(Value::as_str).unwrap_or("none");
                row.dot.add_css_class(st);
                row.dot.set_visible(true);
                let err = h.get("error").and_then(Value::as_str).unwrap_or("");
                row.root.set_tooltip_text(Some(&format!("{}{}", tr(&format!("health.status.{st}")), if err.is_empty() { String::new() } else { format!("：{err}") })));
            }
        }
        Kind::Nav { node, server, conn_id, .. } => {
            icons::set_image(&row.icon, &nav_icon(&node));
            let kind = api::s(&node, "kind");
            let detail = api::s(&node, "detail");
            let comment = api::s(&node, "comment");
            // 驱动登记的显示名已经带了细节（Redis 的库节点「db0 · 1,204 键」）时，右边不再重复显示
            let labeled = ctx()
                .conn(&server, &conn_id)
                .and_then(|c| drivers::get(&c.driver).and_then(|d| d.label.as_ref().and_then(|f| f(&node))))
                .map(|l| !l.is_empty() && l != api::s(&node, "name"))
                .unwrap_or(false);
            let d = match kind {
                _ if labeled => String::new(),
                "folder" => node.get("count").and_then(Value::as_i64).map(|c| c.to_string()).unwrap_or_else(|| detail.to_string()),
                "database" | "catalog" => node.get("size_bytes").and_then(Value::as_f64).filter(|b| *b > 0.0).map(util::format_bytes).unwrap_or_else(|| detail.to_string()),
                _ => if !detail.is_empty() { detail.to_string() } else { comment.to_string() },
            };
            if !d.is_empty() {
                row.detail.set_text(&d);
                row.detail.set_visible(true);
            }
            if api::b(&node, "system") {
                row.label.add_css_class("lemi-muted");
            }
            let badge = api::s(&node, "badge");
            if !badge.is_empty() {
                row.badge.set_text(badge);
                row.badge.set_css_classes(&["lemi-badge"]);
                row.badge.set_visible(true);
            }
            if !comment.is_empty() {
                row.root.set_tooltip_text(Some(comment));
            }
        }
        Kind::Status { error, action, .. } => {
            icons::set_image(&row.icon, if error { "error" } else if action.is_empty() { "dot" } else { "info" });
            if error {
                row.label.add_css_class("lemi-tree-error");
            } else {
                row.label.add_css_class("lemi-muted");
            }
            row.root.set_tooltip_text(Some(&n.name()));
        }
        Kind::More { .. } => {
            icons::set_image(&row.icon, "more");
            row.label.add_css_class("lemi-muted");
            row.root.set_tooltip_text(Some(&tr("explorer.loadMore")));
        }
    }
}

/// 驱动追加的菜单项：每项一个动作（按 sensitive 置灰）。
fn extra_section(items: &[drivers::MenuItem], group: &gio::SimpleActionGroup) -> gio::Menu {
    let sec = gio::Menu::new();
    for (i, it) in items.iter().enumerate() {
        let name = format!("x{i}");
        let a = gio::SimpleAction::new(&name, None);
        a.set_enabled(it.sensitive);
        let run = it.run.clone();
        a.connect_activate(move |_, _| run());
        group.add_action(&a);
        sec.append(Some(&it.label), Some(&format!("treex.{name}")));
    }
    sec
}

fn set_bar_color(bar: &gtk::Box, c: &gdk::RGBA) {
    // 颜色条：每种颜色一个 CSS 类太多，这里直接用内联样式提供者
    let p = gtk::CssProvider::new();
    p.load_from_data(&format!("box {{ background: {}; }}", crate::core::palette::to_css(c)));
    #[allow(deprecated)]
    bar.style_context().add_provider(&p, gtk::STYLE_PROVIDER_PRIORITY_APPLICATION);
}

/// 旧版服务器没有 /nav：用 /databases 与 /objects 拼出同样结构的节点（与旧树一致）。
async fn legacy_nav(server: &str, conn_id: &str, path: &Value) -> Result<Value, crate::core::rpc::RpcError> {
    let p: Vec<String> = path.as_array().map(|a| a.iter().filter_map(|x| x.as_str().map(String::from)).collect()).unwrap_or_default();
    let base = format!("/connections/{}", api::enc(conn_id));
    let node = |path: Vec<String>, kind: &str, name: &str, icon: &str, expandable: bool, open: &str, actions: &[&str], refv: Value, detail: String| {
        json!({"key": path.join("/"), "path": path, "kind": kind, "name": name, "icon": icon, "expandable": expandable, "detail": detail, "open": open, "actions": actions, "ref": refv})
    };
    match p.len() {
        0 => {
            let r = api::get(server, &format!("{base}/databases")).await?;
            let nodes: Vec<Value> = api::arr(&r, "databases")
                .iter()
                .map(|d| {
                    let name = api::s(d, "name");
                    let size = d.get("size_bytes").and_then(Value::as_f64).map(util::format_bytes).unwrap_or_default();
                    node(vec![name.to_string()], "database", name, "database", true, "", &["console", "new_table", "erd", "dump", "run_sql_file", "refresh"], json!({"db": name}), size)
                })
                .collect();
            Ok(json!({"nodes": nodes}))
        }
        1 => {
            let db = &p[0];
            let r = api::get(server, &format!("{base}/databases/{}/objects", api::enc(db))).await?;
            let groups = [("tables", "explorer.tables", "table"), ("views", "explorer.views", "view"), ("procedures", "explorer.procedures", "procedure"), ("functions", "explorer.functions", "function"), ("triggers", "explorer.triggers", "trigger"), ("events", "explorer.events", "event")];
            let mut nodes = Vec::new();
            for (k, label, _) in groups {
                let n = api::arr(&r, k).len();
                if n > 0 {
                    nodes.push(node(vec![db.clone(), k.to_string()], "folder", &tr(label), "folder", true, "", &["refresh"], json!({"db": db}), n.to_string()));
                }
            }
            Ok(json!({"nodes": nodes}))
        }
        _ => {
            let db = &p[0];
            let group = &p[1];
            let r = api::get(server, &format!("{base}/databases/{}/objects", api::enc(db))).await?;
            let (kind, icon) = match group.as_str() {
                "tables" => ("table", "table"),
                "views" => ("view", "view"),
                "procedures" => ("procedure", "procedure"),
                "functions" => ("function", "function"),
                "triggers" => ("trigger", "trigger"),
                _ => ("event", "event"),
            };
            let nodes: Vec<Value> = api::arr(&r, group)
                .iter()
                .map(|o| {
                    let name = api::s(o, "name");
                    let (open, actions): (&str, &[&str]) = match kind {
                        "table" => ("data", &["data", "console", "design", "ddl", "export", "import", "dump", "truncate", "drop", "copy_name"]),
                        "view" => ("data", &["data", "console", "ddl", "export", "copy_name"]),
                        _ => ("ddl", &["ddl", "copy_name"]),
                    };
                    let mut n = node(vec![db.clone(), group.clone(), name.to_string()], kind, name, icon, false, open, actions, json!({"db": db, "table": name, "type": kind}), String::new());
                    n["comment"] = json!(api::s(o, "comment"));
                    n
                })
                .collect();
            Ok(json!({"nodes": nodes}))
        }
    }
}
