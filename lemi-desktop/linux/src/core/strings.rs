//! 文案（docs/desktop.md §8.1）：全部来自核心的 `core.strings`，界面不写死中英文。
//!
//! - 键名与网页版 i18n 路径一致（`grid.copy`、`common.ok`），Linux 专用的放在
//!   `lemi-service/internal/desktop/strings/linux.*.json`，由核心按 ui=linux 合并。
//! - 查找顺序：`<键>.linux` → `<键>` → 内置兜底（只有核心起不来时要显示的几句）→ 键名本身。
//! - 占位符 `{name}` 由界面替换。缺失的键记下来，自测报告里列出。

use std::cell::RefCell;
use std::collections::{BTreeSet, HashMap};

use serde_json::Value;

thread_local! {
    static TABLE: RefCell<HashMap<String, String>> = RefCell::new(HashMap::new());
    static LANG: RefCell<String> = const { RefCell::new(String::new()) };
    static MISSING: RefCell<BTreeSet<String>> = const { RefCell::new(BTreeSet::new()) };
}

static LANG_OVERRIDE: std::sync::OnceLock<String> = std::sync::OnceLock::new();

/// 命令行 `--lang` 指定的界面语言（只影响这次启动）。
pub fn set_lang_override(lang: &str) {
    let l = if lang.to_ascii_lowercase().starts_with("zh") { "zh-CN" } else { "en" };
    let _ = LANG_OVERRIDE.set(l.to_string());
}

pub fn lang_override() -> Option<String> {
    LANG_OVERRIDE.get().cloned()
}

/// 系统语言：中文环境用 zh-CN，其余 en（§8.1）。命令行指定了 `--lang` 时以它为准。
pub fn system_lang() -> String {
    if let Some(l) = lang_override() {
        return l;
    }
    for var in ["LANGUAGE", "LC_ALL", "LC_MESSAGES", "LANG"] {
        if let Ok(v) = std::env::var(var) {
            let v = v.trim();
            if v.is_empty() || v == "C" || v == "POSIX" || v.starts_with("C.") {
                continue;
            }
            let first = v.split(':').next().unwrap_or("");
            return if first.to_ascii_lowercase().starts_with("zh") { "zh-CN".into() } else { "en".into() };
        }
    }
    "en".into()
}

pub fn is_zh() -> bool {
    LANG.with(|l| l.borrow().starts_with("zh"))
}

/// 装入 `core.strings` 的结果（`{lang, strings: {键: 文本}}`；也接受嵌套对象，按点号展平）。
pub fn load(resp: &Value) {
    let mut map = HashMap::new();
    if let Some(s) = resp.get("strings") {
        flatten("", s, &mut map);
    }
    let lang = resp.get("lang").and_then(Value::as_str).unwrap_or("zh-CN").to_string();
    overlay(&lang, &mut map);
    TABLE.with(|t| *t.borrow_mut() = map);
    LANG.with(|l| *l.borrow_mut() = lang);
    MISSING.with(|m| m.borrow_mut().clear());
}

/// 开发与翻译用：环境变量 `LEMI_STRINGS_OVERLAY` 指向一个目录时，把其中的 `linux.<lang>.json`
/// 叠加在核心下发的文案上（新加的键不用重编核心就能看到；英文缺的键退回中文文件）。正式使用不设置。
fn overlay(lang: &str, map: &mut HashMap<String, String>) {
    let Some(dir) = std::env::var_os("LEMI_STRINGS_OVERLAY").filter(|d| !d.is_empty()) else { return };
    let dir = std::path::PathBuf::from(dir);
    let read = |name: &str| -> HashMap<String, String> {
        let f = dir.join(name);
        let mut out = HashMap::new();
        if let Ok(text) = std::fs::read_to_string(&f) {
            match serde_json::from_str::<Value>(&text) {
                Ok(v) => flatten("", &v, &mut out),
                Err(e) => eprintln!("lemi: {}: {e}", f.display()),
            }
        }
        out
    };
    let zh = read("linux.zh-CN.json");
    if lang.starts_with("zh") {
        map.extend(zh);
        return;
    }
    map.extend(read(&format!("linux.{lang}.json")));
    for (k, v) in zh {
        map.entry(k).or_insert(v);
    }
}

fn flatten(prefix: &str, v: &Value, out: &mut HashMap<String, String>) {
    match v {
        Value::Object(m) => {
            for (k, x) in m {
                let key = if prefix.is_empty() { k.clone() } else { format!("{prefix}.{k}") };
                flatten(&key, x, out);
            }
        }
        Value::String(s) => {
            out.insert(prefix.to_string(), s.clone());
        }
        Value::Number(n) => {
            out.insert(prefix.to_string(), n.to_string());
        }
        _ => {}
    }
}

pub fn has(key: &str) -> bool {
    TABLE.with(|t| {
        let t = t.borrow();
        t.contains_key(&format!("{key}.linux")) || t.contains_key(key)
    })
}

fn lookup(key: &str) -> Option<String> {
    TABLE.with(|t| {
        let t = t.borrow();
        t.get(&format!("{key}.linux")).or_else(|| t.get(key)).cloned()
    })
}

/// 取文案。
pub fn tr(key: &str) -> String {
    if let Some(s) = lookup(key) {
        return s;
    }
    // 核心还没下发文案（起不来、还在启动）：先查程序自带的 desktop.<lang>.json，再用内置的几句
    if TABLE.with(|t| t.borrow().is_empty()) {
        if let Some(s) = bundled(key) {
            return s;
        }
    }
    if let Some(s) = builtin(key) {
        return s.to_string();
    }
    MISSING.with(|m| {
        m.borrow_mut().insert(key.to_string());
    });
    key.to_string()
}

/// `trf!("grid.copied", n = rows.len())`：取文案并替换占位符。
#[macro_export]
macro_rules! trf {
    ($key:expr $(, $k:ident = $v:expr)* $(,)?) => {{
        #[allow(unused_mut)]
        let mut s = $crate::core::strings::tr($key);
        $( s = s.replace(concat!("{", stringify!($k), "}"), &($v).to_string()); )*
        s
    }};
}

/// 自测报告：用到了但核心没下发的键。
pub fn missing() -> Vec<String> {
    MISSING.with(|m| m.borrow().iter().cloned().collect())
}

thread_local! {
    static BUNDLED: RefCell<Option<HashMap<String, String>>> = const { RefCell::new(None) };
}

/// 程序自带的通用文案（docs/desktop.md §8.1.1）：安装包把核心的 `desktop.<lang>.json` 放在
/// `<程序目录>/share/lemi/strings/`，核心起不来时（找不到 lemi-core、启动失败）界面从这里取 `client.core.*` 等文案。
fn bundled(key: &str) -> Option<String> {
    BUNDLED.with(|b| {
        let mut b = b.borrow_mut();
        if b.is_none() {
            let mut map = HashMap::new();
            let lang = if system_lang().starts_with("zh") { "zh-CN" } else { "en" };
            if let Some(dir) = std::env::current_exe().ok().and_then(|p| p.parent().map(|d| d.join("share/lemi/strings"))) {
                if let Ok(text) = std::fs::read_to_string(dir.join(format!("desktop.{lang}.json"))) {
                    if let Ok(v) = serde_json::from_str::<Value>(&text) {
                        flatten("", &v, &mut map);
                    }
                }
            }
            *b = Some(map);
        }
        let m = b.as_ref()?;
        m.get(&format!("{key}.linux")).or_else(|| m.get(key)).cloned()
    })
}

/// 核心起不来、程序目录里也没有自带文案（开发运行）时由界面自己显示的几句话。
fn builtin(key: &str) -> Option<&'static str> {
    let zh = is_zh_env();
    Some(match key {
        "client.core.exited" => {
            if zh {
                "Lemi 核心已退出"
            } else {
                "The Lemi core has exited"
            }
        }
        "client.core.start_failed" => {
            if zh {
                "本机内核启动失败"
            } else {
                "The local kernel failed to start"
            }
        }
        "client.core.restart" => {
            if zh {
                "重新启动"
            } else {
                "Restart"
            }
        }
        "menu.quit" => {
            if zh {
                "退出 Lemi"
            } else {
                "Quit Lemi"
            }
        }
        "linux.core.details" => {
            if zh {
                "详细信息"
            } else {
                "Details"
            }
        }
        "client.core.not_found" => {
            if zh {
                "找不到 lemi-core。它应与 Lemi 在同一目录，开发时可用环境变量 LEMI_CORE 指定。"
            } else {
                "lemi-core was not found. It should be next to Lemi; during development set LEMI_CORE."
            }
        }
        _ => return None,
    })
}

fn is_zh_env() -> bool {
    let has_table = TABLE.with(|t| !t.borrow().is_empty());
    if has_table {
        is_zh()
    } else {
        system_lang().starts_with("zh")
    }
}
