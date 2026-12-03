//! 计划（与服务端 sched.Spec 同构：hourly / daily / weekly / monthly / cron / manual）与界面文字。
//! 服务端也给一份中文描述（schedule_text），这里按界面语言重新生成（同网页版 schedule.ts）。

use serde_json::{json, Value};

use crate::core::{api, strings, tr};
use crate::trf;

/// 计划类型（编辑器里的顺序）。
pub const KINDS: [&str; 6] = ["daily", "weekly", "monthly", "hourly", "cron", "manual"];

/// 新任务的默认计划：每天 9:00，本机时区。
pub fn default_spec() -> Value {
    json!({"kind": "daily", "time": "09:00", "minute": 0, "weekdays": [1], "day": 1, "cron": "0 9 * * 1-5", "timezone": crate::features::health::local_tz()})
}

/// 编辑器的初始值：任务已有的计划叠在默认值上（时区沿用任务自己的，空 = 服务器时区）。
pub fn from_task(s: &Value) -> Value {
    let mut out = default_spec();
    if let (Some(o), Some(src)) = (out.as_object_mut(), s.as_object()) {
        for (k, v) in src {
            if !v.is_null() {
                o.insert(k.clone(), v.clone());
            }
        }
        o.insert("timezone".into(), json!(api::s(s, "timezone")));
    }
    out
}

/// 只留当前类型需要的字段，免得服务端校验到无关字段。
pub fn clean(s: &Value) -> Value {
    let kind = {
        let k = api::s(s, "kind");
        if k.is_empty() {
            "daily"
        } else {
            k
        }
    };
    let mut out = json!({"kind": kind});
    let tz = api::s(s, "timezone");
    if kind != "manual" && !tz.is_empty() {
        out["timezone"] = json!(tz);
    }
    match kind {
        "hourly" => out["minute"] = json!(api::i(s, "minute").clamp(0, 59)),
        "daily" | "weekly" | "monthly" => {
            let t = api::s(s, "time");
            out["time"] = json!(if t.is_empty() { "09:00" } else { t });
        }
        _ => {}
    }
    if kind == "weekly" {
        let mut days: Vec<i64> = api::arr(s, "weekdays").iter().filter_map(Value::as_i64).collect();
        days.sort_unstable();
        days.dedup();
        out["weekdays"] = json!(days);
    }
    if kind == "monthly" {
        let d = api::i(s, "day");
        out["day"] = json!(if (1..=31).contains(&d) { d } else { 1 });
    }
    if kind == "cron" {
        out["cron"] = json!(api::s(s, "cron").trim());
    }
    out
}

/// 星期几的短名（0 = 周日）。
pub fn weekday(n: i64) -> String {
    tr(&format!("tasks.wd.{n}"))
}

/// 计划的文字描述（每天 09:00、每周一、周三 09:00、仅手动运行……）。
pub fn describe(s: &Value) -> String {
    match api::s(s, "kind") {
        "manual" => tr("tasks.desc.manual"),
        "hourly" => trf!("tasks.desc.hourly", m = format!("{:02}", api::i(s, "minute"))),
        "daily" => trf!("tasks.desc.daily", t = api::s(s, "time")),
        "weekly" => {
            let mut days: Vec<i64> = api::arr(s, "weekdays").iter().filter_map(Value::as_i64).collect();
            days.sort_unstable();
            let sep = if strings::is_zh() { "、" } else { ", " };
            trf!("tasks.desc.weekly", d = days.iter().map(|d| weekday(*d)).collect::<Vec<_>>().join(sep), t = api::s(s, "time"))
        }
        "monthly" => trf!("tasks.desc.monthly", d = api::i(s, "day"), t = api::s(s, "time")),
        "cron" => trf!("tasks.desc.cron", c = api::s(s, "cron")),
        _ => String::new(),
    }
}

/// 可选的时区：系统时区库里的规范名称（zone1970.tab / zone.tab）；读不到时用一份常用列表。
pub fn timezones() -> Vec<String> {
    let mut out: Vec<String> = Vec::new();
    for f in ["/usr/share/zoneinfo/zone1970.tab", "/usr/share/zoneinfo/zone.tab"] {
        if let Ok(text) = std::fs::read_to_string(f) {
            for line in text.lines() {
                if line.starts_with('#') {
                    continue;
                }
                if let Some(tz) = line.split('\t').nth(2) {
                    let tz = tz.trim();
                    if !tz.is_empty() {
                        out.push(tz.to_string());
                    }
                }
            }
            if !out.is_empty() {
                break;
            }
        }
    }
    if out.is_empty() {
        out = ["Asia/Shanghai", "Asia/Tokyo", "Asia/Singapore", "Europe/London", "Europe/Berlin", "America/New_York", "America/Los_Angeles"].iter().map(|s| s.to_string()).collect();
    }
    out.push("UTC".into());
    out.sort();
    out.dedup();
    out
}
