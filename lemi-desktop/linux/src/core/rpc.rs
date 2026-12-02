//! 与公共核心的 NDJSON RPC（docs/desktop.md §4）。
//!
//! - 核心子进程：`lemi-core desktop --rpc stdio [--data 目录] [--lang 语言]`，标准输入输出只走协议，
//!   标准错误另起线程收集最近几十行（核心崩溃时给用户看）。
//! - 子进程设 `PR_SET_PDEATHSIG`：界面进程不管怎么退出，核心都跟着退出；核心读到标准输入 EOF 也会退出。
//! - 读线程按行解析 JSON，经 async-channel 交给 GTK 主循环派发；写线程从队列取消息写入标准输入，
//!   主线程永远不会因为管道满而卡住。
//! - 请求一律异步：回调或 `call_future`（配合 `glib::spawn_future_local`）。

use std::cell::{Cell, RefCell};
use std::collections::{HashMap, VecDeque};
use std::future::Future;
use std::io::{BufRead, BufReader, Read, Write};
use std::os::unix::process::CommandExt;
use std::path::PathBuf;
use std::process::{Child, Command, Stdio};
use std::rc::Rc;
use std::sync::{Arc, Mutex};

use gtk::glib;
use serde_json::{json, Value};

/// 核心返回的错误（`e` 字段），或界面自己生成的错误（核心不可用、已取消）。
#[derive(Clone, Debug, Default)]
pub struct RpcError {
    pub code: String,
    pub message: String,
    pub status: i64,
    pub extra: Value,
}

impl RpcError {
    pub fn new(code: &str, message: &str) -> Self {
        RpcError { code: code.into(), message: message.into(), status: 0, extra: Value::Null }
    }

    pub fn from_value(v: &Value) -> Self {
        RpcError {
            code: v.get("code").and_then(Value::as_str).unwrap_or("unknown").to_string(),
            message: v.get("message").and_then(Value::as_str).unwrap_or("").to_string(),
            status: v.get("status").and_then(Value::as_i64).unwrap_or(0),
            extra: v.get("extra").cloned().unwrap_or(Value::Null),
        }
    }

    pub fn canceled() -> Self {
        Self::new("canceled", "")
    }

    /// 给用户看的说明：英文界面优先用 `errors.<code>` 词条，其余用核心/服务端给的说明（与网页版 errorText 一致）。
    pub fn text(&self) -> String {
        let key = format!("errors.{}", self.code);
        if !crate::core::strings::is_zh() && crate::core::strings::has(&key) {
            return crate::core::strings::tr(&key);
        }
        if !self.message.is_empty() {
            return self.message.clone();
        }
        if crate::core::strings::has(&key) {
            return crate::core::strings::tr(&key);
        }
        self.code.clone()
    }
}

impl std::fmt::Display for RpcError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "{}", self.text())
    }
}

pub type RpcResult = Result<Value, RpcError>;
type Callback = Box<dyn FnOnce(RpcResult)>;
type Listener = Rc<dyn Fn(&Value)>;
type ExitHook = Rc<dyn Fn(Option<i32>, &str)>;

enum Incoming {
    Msg(u64, Value),
    Eof(u64),
}

/// 启动核心的参数。
#[derive(Clone, Debug, Default)]
pub struct StartOptions {
    pub data_dir: Option<PathBuf>,
    pub lang: String,
}

pub struct Rpc {
    next_id: Cell<u64>,
    pending: RefCell<HashMap<u64, (String, Callback)>>,
    listeners: RefCell<Vec<(u64, String, Listener)>>,
    next_sub: Cell<u64>,
    writer: RefCell<Option<std::sync::mpsc::Sender<String>>>,
    child: RefCell<Option<Child>>,
    alive: Cell<bool>,
    generation: Cell<u64>,
    exit_hooks: RefCell<Vec<ExitHook>>,
    stderr_tail: Arc<Mutex<VecDeque<String>>>,
    rx_task: RefCell<Option<glib::JoinHandle<()>>>,
    shutting_down: Cell<bool>,
}

thread_local! {
    static RPC: Rc<Rpc> = Rc::new(Rpc::new());
}

/// 全局 RPC 客户端（只在 GTK 主线程上用）。
pub fn rpc() -> Rc<Rpc> {
    RPC.with(|r| r.clone())
}

/// 核心可执行文件的位置：`LEMI_CORE` → 界面程序同目录的 `lemi-core` → PATH 里的 `lemi-core`。
pub fn core_path() -> Option<PathBuf> {
    if let Some(p) = std::env::var_os("LEMI_CORE") {
        let p = PathBuf::from(p);
        if p.is_file() {
            return Some(p);
        }
    }
    if let Ok(exe) = std::env::current_exe() {
        if let Some(dir) = exe.parent() {
            let p = dir.join("lemi-core");
            if p.is_file() {
                return Some(p);
            }
        }
    }
    if let Some(paths) = std::env::var_os("PATH") {
        for dir in std::env::split_paths(&paths) {
            let p = dir.join("lemi-core");
            if p.is_file() {
                return Some(p);
            }
        }
    }
    None
}

impl Rpc {
    fn new() -> Self {
        Rpc {
            next_id: Cell::new(0),
            pending: RefCell::new(HashMap::new()),
            listeners: RefCell::new(Vec::new()),
            next_sub: Cell::new(0),
            writer: RefCell::new(None),
            child: RefCell::new(None),
            alive: Cell::new(false),
            generation: Cell::new(0),
            exit_hooks: RefCell::new(Vec::new()),
            stderr_tail: Arc::new(Mutex::new(VecDeque::new())),
            rx_task: RefCell::new(None),
            shutting_down: Cell::new(false),
        }
    }

    /// 拉起核心进程。已经在运行时先停掉旧的。
    pub fn start(self: &Rc<Self>, opts: &StartOptions) -> Result<(), String> {
        self.kill();
        let path = core_path().ok_or_else(|| "lemi-core".to_string())?;
        let mut cmd = Command::new(&path);
        cmd.arg("desktop").arg("--rpc").arg("stdio");
        if let Some(d) = &opts.data_dir {
            cmd.arg("--data").arg(d);
        }
        if !opts.lang.is_empty() {
            cmd.arg("--lang").arg(&opts.lang);
        }
        cmd.stdin(Stdio::piped()).stdout(Stdio::piped()).stderr(Stdio::piped());
        let parent = std::process::id() as libc::pid_t;
        // SAFETY：pre_exec 里只调用异步信号安全的系统调用。
        unsafe {
            cmd.pre_exec(move || {
                libc::prctl(libc::PR_SET_PDEATHSIG, libc::SIGTERM);
                // fork 与 prctl 之间父进程已经退出：别留孤儿
                if libc::getppid() != parent {
                    return Err(std::io::Error::from_raw_os_error(libc::ESRCH));
                }
                Ok(())
            });
        }
        let mut child = cmd.spawn().map_err(|e| format!("{}: {e}", path.display()))?;
        let stdin = child.stdin.take().ok_or("stdin")?;
        let stdout = child.stdout.take().ok_or("stdout")?;
        let stderr = child.stderr.take().ok_or("stderr")?;

        let gen = self.generation.get() + 1;
        self.generation.set(gen);
        self.shutting_down.set(false);

        // 写线程
        let (wtx, wrx) = std::sync::mpsc::channel::<String>();
        std::thread::Builder::new()
            .name("lemi-rpc-write".into())
            .spawn(move || {
                let mut w = std::io::BufWriter::new(stdin);
                while let Ok(line) = wrx.recv() {
                    if w.write_all(line.as_bytes()).is_err() || w.write_all(b"\n").is_err() {
                        break;
                    }
                    // 队列里还有就攒一批再刷
                    let mut ok = true;
                    while let Ok(more) = wrx.try_recv() {
                        if w.write_all(more.as_bytes()).is_err() || w.write_all(b"\n").is_err() {
                            ok = false;
                            break;
                        }
                    }
                    if !ok || w.flush().is_err() {
                        break;
                    }
                }
                // 发送端全部释放（界面要求退出）：关闭标准输入，核心读到 EOF 退出
            })
            .map_err(|e| e.to_string())?;
        *self.writer.borrow_mut() = Some(wtx);

        // 标准错误：保留最后 80 行；LEMI_DEBUG 时原样转到界面的标准错误
        let tail = self.stderr_tail.clone();
        tail.lock().map(|mut t| t.clear()).ok();
        let echo = std::env::var_os("LEMI_DEBUG").is_some();
        std::thread::Builder::new()
            .name("lemi-rpc-stderr".into())
            .spawn(move || {
                let mut r = BufReader::new(stderr);
                let mut buf = Vec::new();
                loop {
                    buf.clear();
                    match r.read_until(b'\n', &mut buf) {
                        Ok(0) | Err(_) => break,
                        Ok(_) => {
                            let s = String::from_utf8_lossy(&buf).trim_end().to_string();
                            if echo {
                                eprintln!("[lemi-core] {s}");
                            }
                            if let Ok(mut t) = tail.lock() {
                                if t.len() >= 80 {
                                    t.pop_front();
                                }
                                t.push_back(s);
                            }
                        }
                    }
                }
            })
            .map_err(|e| e.to_string())?;

        // 读线程 → 主循环
        let (tx, rx) = async_channel::unbounded::<Incoming>();
        std::thread::Builder::new()
            .name("lemi-rpc-read".into())
            .spawn(move || {
                let mut r = BufReader::with_capacity(1 << 16, stdout);
                let mut buf = Vec::with_capacity(1 << 16);
                loop {
                    buf.clear();
                    match read_line(&mut r, &mut buf) {
                        Ok(0) | Err(_) => break,
                        Ok(_) => {
                            let line = trim_ascii(&buf);
                            if line.is_empty() {
                                continue;
                            }
                            match serde_json::from_slice::<Value>(line) {
                                Ok(v) => {
                                    if tx.send_blocking(Incoming::Msg(gen, v)).is_err() {
                                        return;
                                    }
                                }
                                Err(e) => eprintln!("lemi: 核心输出了无法解析的一行（{e}）"),
                            }
                        }
                    }
                }
                let _ = tx.send_blocking(Incoming::Eof(gen));
            })
            .map_err(|e| e.to_string())?;

        let me = Rc::downgrade(self);
        let task = glib::spawn_future_local(async move {
            while let Ok(msg) = rx.recv().await {
                let Some(me) = me.upgrade() else { return };
                match msg {
                    Incoming::Msg(g, v) if g == me.generation.get() => me.dispatch(v),
                    Incoming::Eof(g) if g == me.generation.get() => {
                        me.on_eof();
                        return;
                    }
                    _ => {}
                }
            }
        });
        if let Some(old) = self.rx_task.borrow_mut().replace(task) {
            old.abort();
        }
        *self.child.borrow_mut() = Some(child);
        self.alive.set(true);
        Ok(())
    }

    /// 最近的核心标准错误输出（崩溃提示、诊断用）。
    /// 核心进程号（自测模拟崩溃用）。
    pub fn child_pid(&self) -> Option<u32> {
        self.child.borrow().as_ref().map(|c| c.id())
    }

    /// 核心进程不在了（崩溃后、重启前）。
    pub fn is_down(&self) -> bool {
        !self.alive.get()
    }

    pub fn stderr_tail(&self) -> String {
        self.stderr_tail.lock().map(|t| t.iter().cloned().collect::<Vec<_>>().join("\n")).unwrap_or_default()
    }

    fn on_eof(&self) {
        self.alive.set(false);
        *self.writer.borrow_mut() = None;
        let mut code = None;
        if let Some(mut c) = self.child.borrow_mut().take() {
            // 读到 EOF 时进程一般已经退出；最多等 2 秒
            for _ in 0..40 {
                match c.try_wait() {
                    Ok(Some(st)) => {
                        code = st.code();
                        break;
                    }
                    Ok(None) => std::thread::sleep(std::time::Duration::from_millis(50)),
                    Err(_) => break,
                }
            }
            if code.is_none() {
                let _ = c.kill();
                let _ = c.wait();
            }
        }
        self.fail_all("core_not_ready");
        if self.shutting_down.get() {
            return;
        }
        let tail = self.stderr_tail();
        let hooks: Vec<ExitHook> = self.exit_hooks.borrow().clone();
        for h in hooks {
            h(code, &tail);
        }
    }

    fn fail_all(&self, code: &str) {
        let all: Vec<(u64, (String, Callback))> = self.pending.borrow_mut().drain().collect();
        for (_, (_, cb)) in all {
            cb(Err(RpcError::new(code, "")));
        }
    }

    /// 核心意外退出时调用（参数：退出码、最后的标准错误）。
    pub fn on_exit(&self, f: impl Fn(Option<i32>, &str) + 'static) {
        self.exit_hooks.borrow_mut().push(Rc::new(f));
    }

    fn dispatch(&self, v: Value) {
        if let Some(ev) = v.get("ev").and_then(Value::as_str) {
            let p = v.get("p").cloned().unwrap_or(Value::Null);
            let ls: Vec<Listener> = self
                .listeners
                .borrow()
                .iter()
                .filter(|(_, name, _)| name == ev || name == "*")
                .map(|(_, _, l)| l.clone())
                .collect();
            for l in ls {
                l(&p);
            }
            return;
        }
        let Some(id) = v.get("id").and_then(Value::as_u64) else { return };
        trace_done(id, v.get("e"));
        let entry = self.pending.borrow_mut().remove(&id);
        if let Some((_, cb)) = entry {
            if let Some(e) = v.get("e") {
                cb(Err(RpcError::from_value(e)));
            } else {
                cb(Ok(v.get("r").cloned().unwrap_or(Value::Null)));
            }
        }
    }

    /// 发请求；回调在主线程上调用。返回请求 id（用于取消）。
    pub fn call(&self, method: &str, params: Value, cb: impl FnOnce(RpcResult) + 'static) -> u64 {
        let id = self.next_id.get() + 1;
        self.next_id.set(id);
        if !self.alive.get() {
            // 不在当前调用栈里同步回调，避免调用方的借用冲突
            glib::idle_add_local_once(move || cb(Err(RpcError::new("core_not_ready", ""))));
            return id;
        }
        trace_start(id, method, &params);
        let line = json!({"id": id, "m": method, "p": params}).to_string();
        let sent = self.writer.borrow().as_ref().map(|w| w.send(line).is_ok()).unwrap_or(false);
        if !sent {
            glib::idle_add_local_once(move || cb(Err(RpcError::new("core_not_ready", ""))));
            return id;
        }
        self.pending.borrow_mut().insert(id, (method.to_string(), Box::new(cb)));
        id
    }

    /// 异步请求：返回请求 id 与等待结果的 future。
    pub fn call_with_id(&self, method: &str, params: Value) -> (u64, impl Future<Output = RpcResult>) {
        let (tx, rx) = async_channel::bounded::<RpcResult>(1);
        let id = self.call(method, params, move |r| {
            let _ = tx.try_send(r);
        });
        (id, async move { rx.recv().await.unwrap_or_else(|_| Err(RpcError::canceled())) })
    }

    /// 取消一个进行中的请求：核心回 `canceled`。
    pub fn cancel(&self, target: u64) {
        if !self.pending.borrow().contains_key(&target) {
            return;
        }
        let id = self.next_id.get() + 1;
        self.next_id.set(id);
        let line = json!({"id": id, "m": "cancel", "p": {"target": target}}).to_string();
        if let Some(w) = self.writer.borrow().as_ref() {
            let _ = w.send(line);
        }
    }

    /// 订阅事件（`server.state`、`server.event`、`file.progress`、`service.state`、`core.log`；`*` 为全部）。
    pub fn on(&self, event: &str, f: impl Fn(&Value) + 'static) -> u64 {
        let id = self.next_sub.get() + 1;
        self.next_sub.set(id);
        self.listeners.borrow_mut().push((id, event.to_string(), Rc::new(f)));
        id
    }

    pub fn off(&self, sub: u64) {
        self.listeners.borrow_mut().retain(|(id, _, _)| *id != sub);
    }

    /// 正常退出：`core.shutdown`，最多等 3 秒，然后关闭管道；还没退就强制结束。
    pub fn shutdown_blocking(&self) {
        if !self.alive.get() {
            return;
        }
        self.shutting_down.set(true);
        let id = self.next_id.get() + 1;
        self.next_id.set(id);
        if let Some(w) = self.writer.borrow().as_ref() {
            let _ = w.send(json!({"id": id, "m": "core.shutdown", "p": {}}).to_string());
        }
        // 释放写端：写线程退出时关闭标准输入（EOF 兜底）
        *self.writer.borrow_mut() = None;
        if let Some(mut c) = self.child.borrow_mut().take() {
            let end = std::time::Instant::now() + std::time::Duration::from_secs(3);
            loop {
                match c.try_wait() {
                    Ok(Some(_)) | Err(_) => break,
                    Ok(None) if std::time::Instant::now() > end => {
                        let _ = c.kill();
                        let _ = c.wait();
                        break;
                    }
                    Ok(None) => std::thread::sleep(std::time::Duration::from_millis(30)),
                }
            }
        }
        self.alive.set(false);
    }

    /// 停掉当前进程（重启前）。
    fn kill(&self) {
        *self.writer.borrow_mut() = None;
        if let Some(mut c) = self.child.borrow_mut().take() {
            let _ = c.kill();
            let _ = c.wait();
        }
        if let Some(t) = self.rx_task.borrow_mut().take() {
            t.abort();
        }
        self.alive.set(false);
        self.fail_all("core_not_ready");
    }
}

/// 读一行（以 \n 结尾，不限长度）。
fn read_line<R: Read>(r: &mut BufReader<R>, buf: &mut Vec<u8>) -> std::io::Result<usize> {
    r.read_until(b'\n', buf)
}

fn trim_ascii(b: &[u8]) -> &[u8] {
    let mut s = 0;
    let mut e = b.len();
    while s < e && b[s].is_ascii_whitespace() {
        s += 1;
    }
    while e > s && b[e - 1].is_ascii_whitespace() {
        e -= 1;
    }
    &b[s..e]
}

/// 便捷：异步调用。
pub async fn call(method: &str, params: Value) -> RpcResult {
    let (_, f) = rpc().call_with_id(method, params);
    f.await
}

// ---------- 诊断：LEMI_TRACE_RPC=1 时把每个请求的方法、耗时与结果打到标准错误 ----------

thread_local! {
    static TRACE: RefCell<Option<HashMap<u64, (String, std::time::Instant)>>> = RefCell::new(std::env::var_os("LEMI_TRACE_RPC").map(|_| HashMap::new()));
}

fn trace_start(id: u64, method: &str, params: &Value) {
    TRACE.with(|t| {
        if let Some(map) = t.borrow_mut().as_mut() {
            let what = if method == "api" {
                format!("api {} {}", params.get("method").and_then(Value::as_str).unwrap_or("GET"), params.get("path").and_then(Value::as_str).unwrap_or(""))
            } else {
                method.to_string()
            };
            eprintln!("[rpc] -> {id} {what}");
            map.insert(id, (what, std::time::Instant::now()));
        }
    });
}

fn trace_done(id: u64, err: Option<&Value>) {
    TRACE.with(|t| {
        if let Some(map) = t.borrow_mut().as_mut() {
            if let Some((what, at)) = map.remove(&id) {
                let res = err.and_then(|e| e.get("code")).and_then(Value::as_str).unwrap_or("ok");
                eprintln!("[rpc] <- {id} {what} {res} {} ms", at.elapsed().as_millis());
            }
        }
    });
}
