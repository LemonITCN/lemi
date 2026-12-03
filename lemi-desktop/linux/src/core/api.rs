//! 调用服务端接口（docs/desktop.md §4.5）：所有 REST 调用都写成「对某台服务器发请求」，本机与远程在界面代码里没有区别。
//! 用法与网页版 lemi-console 的 `api.get/post/...` 一一对应。

use serde_json::{json, Map, Value};

use super::rpc::{call, rpc, RpcError, RpcResult};

/// 补全成 `/api/v1/...` 的完整路径（与网页版 request 一致：已经以 /api/ 或 /oauth 开头的原样）。
pub fn full_path(path: &str) -> String {
    if path.starts_with("/api/") || path.starts_with("/oauth") {
        path.to_string()
    } else {
        format!("/api/v1{path}")
    }
}

/// 发请求并返回响应体（HTTP ≥ 400 时以错误返回，code/message/status/extra 取服务端错误体）。
pub async fn api(server: &str, method: &str, path: &str, query: Option<Value>, body: Option<Value>) -> RpcResult {
    let mut p = Map::new();
    p.insert("server".into(), json!(server));
    p.insert("method".into(), json!(method));
    p.insert("path".into(), json!(full_path(path)));
    if let Some(q) = query {
        p.insert("query".into(), q);
    }
    if let Some(b) = body {
        p.insert("body".into(), b);
    }
    let r = call("api", Value::Object(p)).await?;
    Ok(r.get("body").cloned().unwrap_or(Value::Null))
}

/// 同 `api`，同时返回请求 id（用于取消，例如执行 SQL）。
pub fn api_cancellable(server: &str, method: &str, path: &str, body: Option<Value>) -> (u64, impl std::future::Future<Output = RpcResult>) {
    let mut p = Map::new();
    p.insert("server".into(), json!(server));
    p.insert("method".into(), json!(method));
    p.insert("path".into(), json!(full_path(path)));
    if let Some(b) = body {
        p.insert("body".into(), b);
    }
    let (id, f) = rpc().call_with_id("api", Value::Object(p));
    (id, async move { f.await.map(|r| r.get("body").cloned().unwrap_or(Value::Null)) })
}

pub async fn get(server: &str, path: &str) -> RpcResult {
    api(server, "GET", path, None, None).await
}

pub async fn get_q(server: &str, path: &str, query: Value) -> RpcResult {
    api(server, "GET", path, Some(query), None).await
}

pub async fn post(server: &str, path: &str, body: Value) -> RpcResult {
    api(server, "POST", path, None, Some(body)).await
}

/// POST，带超时（核心到时回 `timeout`）。
pub async fn post_timeout(server: &str, path: &str, body: Value, timeout_ms: u64) -> RpcResult {
    let p = json!({"server": server, "method": "POST", "path": full_path(path), "body": body, "timeout_ms": timeout_ms});
    let r = call("api", p).await?;
    Ok(r.get("body").cloned().unwrap_or(Value::Null))
}

pub async fn put(server: &str, path: &str, body: Value) -> RpcResult {
    api(server, "PUT", path, None, Some(body)).await
}

pub async fn patch(server: &str, path: &str, body: Value) -> RpcResult {
    api(server, "PATCH", path, None, Some(body)).await
}

pub async fn del(server: &str, path: &str) -> RpcResult {
    api(server, "DELETE", path, None, None).await
}

/// URL 路径片段转义（库名、表名里可能有任意字符）。
pub fn enc(s: &str) -> String {
    let mut out = String::with_capacity(s.len());
    for b in s.bytes() {
        match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'_' | b'.' | b'~' => out.push(b as char),
            _ => out.push_str(&format!("%{b:02X}")),
        }
    }
    out
}

/// 便捷：取字符串字段。
pub fn s<'a>(v: &'a Value, key: &str) -> &'a str {
    v.get(key).and_then(Value::as_str).unwrap_or("")
}

pub fn b(v: &Value, key: &str) -> bool {
    v.get(key).and_then(Value::as_bool).unwrap_or(false)
}

pub fn i(v: &Value, key: &str) -> i64 {
    v.get(key).and_then(|x| x.as_i64().or_else(|| x.as_f64().map(|f| f as i64)).or_else(|| x.as_str().and_then(|s| s.parse().ok()))).unwrap_or(0)
}

pub fn arr<'a>(v: &'a Value, key: &str) -> &'a [Value] {
    v.get(key).and_then(Value::as_array).map(|a| a.as_slice()).unwrap_or(&[])
}

/// 错误码是否是 SSH 主机指纹需要确认。
pub fn is_host_key_error(e: &RpcError) -> bool {
    e.code == "ssh_host_key_unknown" || e.code == "ssh_host_key_mismatch"
}
