//! 客户端的全局状态：服务器清单、客户端设置、对外服务状态、各服务器的驱动与连接缓存、健康状态，
//! 以及「当前服务器 / 工作空间」。各界面按主题订阅变化。只在 GTK 主线程上用。

use std::cell::{Cell, RefCell};
use std::collections::HashMap;
use std::rc::Rc;

use serde_json::{json, Value};

use super::api;
use super::model::{Conn, DriverInfo, Server, Workspace};
use super::rpc::{call, RpcError};

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Topic {
    Servers,
    Conns,
    Settings,
    Service,
    Health,
    Current,
}

#[derive(Clone, Debug, Default)]
pub struct ConnList {
    pub conns: Vec<Conn>,
    pub folders: Vec<String>,
}

pub struct Ctx {
    pub hello: RefCell<Value>,
    servers: RefCell<Vec<Server>>,
    /// 每台服务器最近套用的状态序号
    seqs: RefCell<HashMap<String, i64>>,
    settings: RefCell<Value>,
    service: RefCell<Value>,
    drivers: RefCell<HashMap<String, Rc<Vec<DriverInfo>>>>,
    conns: RefCell<HashMap<(String, String), Rc<ConnList>>>,
    health: RefCell<HashMap<(String, String), Value>>,
    current: RefCell<(String, String)>,
    observers: RefCell<Vec<(u64, Topic, Rc<dyn Fn()>)>>,
    next: Cell<u64>,
}

thread_local! {
    static CTX: Rc<Ctx> = Rc::new(Ctx {
        hello: RefCell::new(Value::Null),
        servers: RefCell::new(Vec::new()),
        seqs: RefCell::new(HashMap::new()),
        settings: RefCell::new(json!({})),
        service: RefCell::new(json!({})),
        drivers: RefCell::new(HashMap::new()),
        conns: RefCell::new(HashMap::new()),
        health: RefCell::new(HashMap::new()),
        current: RefCell::new((String::from("local"), String::new())),
        observers: RefCell::new(Vec::new()),
        next: Cell::new(0),
    });
}

pub fn ctx() -> Rc<Ctx> {
    CTX.with(|c| c.clone())
}

impl Ctx {
    // ---------- 订阅 ----------
    pub fn on(&self, topic: Topic, f: impl Fn() + 'static) -> u64 {
        let id = self.next.get() + 1;
        self.next.set(id);
        self.observers.borrow_mut().push((id, topic, Rc::new(f)));
        id
    }

    /// 取消订阅（页面关闭时）。
    pub fn off(&self, id: u64) {
        self.observers.borrow_mut().retain(|(i, _, _)| *i != id);
    }

    pub fn notify(&self, topic: Topic) {
        let list: Vec<Rc<dyn Fn()>> = self.observers.borrow().iter().filter(|(_, t, _)| *t == topic).map(|(_, _, f)| f.clone()).collect();
        for f in list {
            f();
        }
    }

    // ---------- 服务器 ----------
    pub fn servers(&self) -> Vec<Server> {
        self.servers.borrow().clone()
    }

    pub fn server(&self, id: &str) -> Option<Server> {
        self.servers.borrow().iter().find(|s| s.id == id).cloned()
    }

    /// 套用服务器清单快照。快照的 seq 比已经套用的事件旧时，状态字段沿用现有的（其他字段照常更新）。
    pub fn set_servers(&self, v: &Value) {
        let mut list: Vec<Server> = serde_json::from_value(v.clone()).unwrap_or_default();
        {
            let old = self.servers.borrow();
            let mut seqs = self.seqs.borrow_mut();
            for s in list.iter_mut() {
                let known = seqs.get(&s.id).copied().unwrap_or(0);
                if s.seq > 0 && s.seq < known {
                    if let Some(o) = old.iter().find(|o| o.id == s.id) {
                        s.seq = o.seq;
                        s.state = o.state.clone();
                        s.stage = o.stage.clone();
                        s.error = o.error.clone();
                        s.error_code = o.error_code.clone();
                        s.error_extra = o.error_extra.clone();
                        s.user = o.user.clone();
                    }
                } else if s.seq > 0 {
                    seqs.insert(s.id.clone(), s.seq);
                }
            }
        }
        *self.servers.borrow_mut() = list;
        self.notify(Topic::Servers);
    }

    /// 核心重启（重新 core.hello）后 seq 从头开始：先清空记下的序号。
    pub fn reset_seqs(&self) {
        self.seqs.borrow_mut().clear();
    }

    /// 处理 `server.state` 事件：更新状态、错误、用户。事件的 seq 比已经套用的旧时丢掉，返回 false。
    pub fn apply_server_state(&self, p: &Value) -> bool {
        let id = api::s(p, "server").to_string();
        let seq = p.get("seq").and_then(Value::as_i64).unwrap_or(0);
        if seq > 0 {
            let known = self.seqs.borrow().get(&id).copied().unwrap_or(0);
            if seq < known {
                return false;
            }
            self.seqs.borrow_mut().insert(id.clone(), seq);
        }
        {
            let mut list = self.servers.borrow_mut();
            if let Some(s) = list.iter_mut().find(|s| s.id == id) {
                if seq > 0 {
                    s.seq = seq;
                }
                s.state = api::s(p, "state").to_string();
                s.stage = api::s(p, "stage").to_string();
                s.error = api::s(p, "error").to_string();
                s.error_code = api::s(p, "error_code").to_string();
                s.error_extra = p.get("error_extra").cloned().unwrap_or(Value::Null);
                if let Some(u) = p.get("user") {
                    s.user = serde_json::from_value(u.clone()).ok();
                }
                if let Some(b) = p.get("bootstrap") {
                    s.bootstrap = b.clone();
                }
            }
        }
        self.notify(Topic::Servers);
        true
    }

    /// 重新拉一次服务器清单（登录、添加、改名之后）。
    pub async fn reload_servers(&self) -> Result<(), RpcError> {
        let r = call("servers.list", json!({})).await?;
        self.set_servers(r.get("servers").unwrap_or(&Value::Null));
        Ok(())
    }

    // ---------- 客户端设置（§9.6） ----------
    pub fn settings(&self) -> Value {
        self.settings.borrow().clone()
    }

    pub fn set_settings_local(&self, v: Value) {
        *self.settings.borrow_mut() = v;
        self.notify(Topic::Settings);
    }

    pub fn setting(&self, path: &str) -> Value {
        let s = self.settings.borrow();
        let mut cur: &Value = &s;
        for k in path.split('.') {
            match cur.get(k) {
                Some(x) => cur = x,
                None => return Value::Null,
            }
        }
        cur.clone()
    }

    pub fn setting_str(&self, path: &str, def: &str) -> String {
        match self.setting(path) {
            Value::String(s) if !s.is_empty() => s,
            _ => def.to_string(),
        }
    }

    pub fn setting_f64(&self, path: &str, def: f64) -> f64 {
        self.setting(path).as_f64().unwrap_or(def)
    }

    pub fn setting_bool(&self, path: &str, def: bool) -> bool {
        self.setting(path).as_bool().unwrap_or(def)
    }

    /// 改设置：先改本地副本（界面立即生效），再交给核心持久化。`patch` 是部分字段（嵌套对象整体替换其中给出的键）。
    pub fn update_settings(self: &Rc<Self>, patch: Value) {
        {
            let mut s = self.settings.borrow_mut();
            merge(&mut s, &patch);
        }
        self.notify(Topic::Settings);
        let me = self.clone();
        gtk::glib::spawn_future_local(async move {
            match call("core.settings.set", patch).await {
                Ok(v) if v.is_object() && !v.as_object().map(|o| o.is_empty()).unwrap_or(true) => {
                    *me.settings.borrow_mut() = v;
                }
                Ok(_) => {}
                Err(e) => eprintln!("lemi: 保存客户端设置失败：{}", e.text()),
            }
        });
    }

    // ---------- 对外服务（§5.2） ----------
    pub fn service(&self) -> Value {
        self.service.borrow().clone()
    }

    pub fn set_service(&self, v: Value) {
        *self.service.borrow_mut() = v;
        self.notify(Topic::Service);
    }

    pub fn service_enabled(&self) -> bool {
        self.service.borrow().get("enabled").and_then(Value::as_bool).unwrap_or(false)
    }

    // ---------- 当前服务器 / 工作空间 ----------
    pub fn current(&self) -> (String, String) {
        self.current.borrow().clone()
    }

    pub fn set_current(&self, server: &str, ws: &str) {
        let changed = {
            let mut c = self.current.borrow_mut();
            let changed = c.0 != server || c.1 != ws;
            *c = (server.to_string(), ws.to_string());
            changed
        };
        if changed {
            self.notify(Topic::Current);
        }
    }

    /// 当前工作空间（没有选过时取当前服务器的第一个）。
    pub fn current_workspace(&self) -> Option<(Server, Workspace)> {
        let (sid, wid) = self.current();
        let srv = self.server(&sid).or_else(|| self.server("local"))?;
        let list = srv.workspaces();
        let ws = list.iter().find(|w| w.id == wid).or_else(|| list.first())?.clone();
        Some((srv, ws))
    }

    // ---------- 驱动 ----------
    pub fn drivers_cached(&self, server: &str) -> Option<Rc<Vec<DriverInfo>>> {
        self.drivers.borrow().get(server).cloned()
    }

    pub async fn drivers(&self, server: &str) -> Result<Rc<Vec<DriverInfo>>, RpcError> {
        if let Some(d) = self.drivers_cached(server) {
            return Ok(d);
        }
        let r = api::get(server, "/drivers").await?;
        let list: Vec<DriverInfo> = serde_json::from_value(r.get("drivers").cloned().unwrap_or(Value::Null)).unwrap_or_default();
        let rc = Rc::new(list);
        self.drivers.borrow_mut().insert(server.to_string(), rc.clone());
        Ok(rc)
    }

    pub fn driver(&self, server: &str, id: &str) -> Option<DriverInfo> {
        self.drivers.borrow().get(server).and_then(|l| l.iter().find(|d| d.id == id).cloned())
    }

    // ---------- 连接 ----------
    pub fn conns_cached(&self, server: &str, ws: &str) -> Option<Rc<ConnList>> {
        self.conns.borrow().get(&(server.to_string(), ws.to_string())).cloned()
    }

    pub async fn load_conns(&self, server: &str, ws: &str) -> Result<Rc<ConnList>, RpcError> {
        let _ = self.drivers(server).await;
        let r = api::get(server, &format!("/workspaces/{}/connections", api::enc(ws))).await?;
        let conns: Vec<Conn> = serde_json::from_value(r.get("connections").cloned().unwrap_or(Value::Null)).unwrap_or_default();
        let folders: Vec<String> = serde_json::from_value(r.get("folders").cloned().unwrap_or(Value::Null)).unwrap_or_default();
        let rc = Rc::new(ConnList { conns, folders });
        self.conns.borrow_mut().insert((server.to_string(), ws.to_string()), rc.clone());
        self.notify(Topic::Conns);
        // 对象树的健康状态点：先读一次当前状态，之后靠实时 health 消息（同网页版 loadHealth；没有权限时不显示）
        if let Ok(h) = api::get(server, &format!("/workspaces/{}/health", api::enc(ws))).await {
            for it in api::arr(&h, "connections") {
                if api::b(it, "enabled") {
                    let cid = api::s(it, "connection_id").to_string();
                    let v = json!({"connection_id": cid, "status": api::s(it, "status"), "latency_ms": it.get("last_latency_ms").cloned().unwrap_or(Value::Null), "error": api::s(it, "last_error")});
                    self.health.borrow_mut().insert((server.to_string(), cid), v);
                }
            }
            self.notify(Topic::Health);
        }
        Ok(rc)
    }

    /// 在已缓存的各工作空间里找连接。
    pub fn conn(&self, server: &str, conn_id: &str) -> Option<Conn> {
        self.conns
            .borrow()
            .iter()
            .filter(|((s, _), _)| s == server)
            .find_map(|(_, l)| l.conns.iter().find(|c| c.id == conn_id).cloned())
    }

    /// 连接所在的工作空间。
    pub fn conn_workspace(&self, server: &str, conn_id: &str) -> Option<String> {
        self.conns
            .borrow()
            .iter()
            .filter(|((s, _), _)| s == server)
            .find(|(_, l)| l.conns.iter().any(|c| c.id == conn_id))
            .map(|((_, w), _)| w.clone())
    }

    /// 连接找不到时按 ID 直接取（标签恢复、智能体打开的连接）。
    pub async fn conn_fetch(&self, server: &str, conn_id: &str) -> Result<Conn, RpcError> {
        if let Some(c) = self.conn(server, conn_id) {
            return Ok(c);
        }
        let r = api::get(server, &format!("/connections/{}", api::enc(conn_id))).await?;
        let c: Conn = serde_json::from_value(r.get("connection").cloned().unwrap_or(r)).map_err(|e| RpcError::new("bad_request", &e.to_string()))?;
        Ok(c)
    }

    pub fn invalidate_conns(&self, server: &str) {
        self.conns.borrow_mut().retain(|(s, _), _| s != server);
        self.drivers.borrow_mut().remove(server);
    }

    // ---------- 健康状态（实时 `health` 消息） ----------
    pub fn health(&self, server: &str, conn: &str) -> Option<Value> {
        self.health.borrow().get(&(server.to_string(), conn.to_string())).cloned()
    }

    /// 连接关闭了健康检查：去掉它的状态（对象树不再显示状态点，同网页版）。
    pub fn remove_health(&self, server: &str, conn: &str) {
        self.health.borrow_mut().remove(&(server.to_string(), conn.to_string()));
        self.notify(Topic::Health);
    }

    pub fn set_health(&self, server: &str, conn: &str, v: Value) {
        self.health.borrow_mut().insert((server.to_string(), conn.to_string()), v);
        self.notify(Topic::Health);
    }
}

/// 把 patch 合并进 base：对象按键递归，其余整体替换。
pub fn merge(base: &mut Value, patch: &Value) {
    match (base, patch) {
        (Value::Object(b), Value::Object(p)) => {
            for (k, v) in p {
                match b.get_mut(k) {
                    Some(bv) if bv.is_object() && v.is_object() => merge(bv, v),
                    _ => {
                        b.insert(k.clone(), v.clone());
                    }
                }
            }
        }
        (b, p) => *b = p.clone(),
    }
}
