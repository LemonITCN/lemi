//! 需要保序的接口调用。
//!
//! 界面经核心的 `api` 方法收发 JSON，但界面这边的 serde_json 没开 preserve_order：解析响应时对象按键名排序，
//! 发送请求时也按键名排序写出。整篇文档（字段顺序就是文档的一部分，整篇比较的乐观并发要求回写的旧文档与库里一致）
//! 与索引键（复合索引的键顺序有意义）都不能这样处理：
//!   - 取：`file.api_to_file` 把响应体原样写到临时文件，再用保序的解析（ojson）读回；
//!   - 发：文档、集合选项一律作为 JSON 文本放在字符串字段里（服务端保序解析）；设计器的索引键只能是对象，
//!     发送前用 `order_survives` 检查经过 serde_json 后顺序还在不在，不在就不发（见 structure.rs）。

use std::cell::Cell;

use serde_json::{json, Value};

use super::ojson::{self, JNode};
use crate::core::api;
use crate::core::rpc::{call, RpcError};

thread_local! {
    static SEQ: Cell<u64> = const { Cell::new(0) };
}

/// 调一个接口并取回响应体原文（核心把响应写到临时文件，读回后删除）。HTTP ≥ 400 时与 `api` 一样以错误返回。
pub async fn fetch_raw(server: &str, method: &str, path: &str, body: Option<Value>) -> Result<String, RpcError> {
    let n = SEQ.with(|s| {
        s.set(s.get() + 1);
        s.get()
    });
    let dest = std::env::temp_dir().join(format!("lemi-mongo-{}-{n}.json", std::process::id()));
    let mut p = json!({"server": server, "method": method, "path": api::full_path(path), "dest": dest});
    if let Some(b) = body {
        p["body"] = b;
    }
    let r = call("file.api_to_file", p).await;
    let text = std::fs::read_to_string(&dest);
    let _ = std::fs::remove_file(&dest);
    r?;
    text.map_err(|e| RpcError::new("io_error", &e.to_string()))
}

/// 同 `fetch_raw`，再保序解析成语法树。
pub async fn fetch_tree(server: &str, method: &str, path: &str, body: Option<Value>) -> Result<JNode, RpcError> {
    let text = fetch_raw(server, method, path, body).await?;
    ojson::parse(&text).map_err(|e| RpcError::new("bad_response", &e.text()))
}

/// 对象的键序列（递归比较用）。
fn same_order(a: &JNode, b: &JNode) -> bool {
    match (a, b) {
        (JNode::Obj(x), JNode::Obj(y)) => x.len() == y.len() && x.iter().zip(y.iter()).all(|(p, q)| p.1 == q.1 && same_order(&p.2, &q.2)),
        (JNode::Arr(x), JNode::Arr(y)) => x.len() == y.len() && x.iter().zip(y.iter()).all(|(p, q)| same_order(p, q)),
        _ => true,
    }
}

/// 这个值经过 serde_json（`api::post` 发出去的写法）以后，对象字段的顺序还在不在。
/// serde_json 开了 preserve_order 时总是在；没开时只有每个对象的键本来就按名称排好序才在。
pub fn order_survives(v: &JNode) -> bool {
    same_order(v, &JNode::from_value(&v.to_value()))
}
