//! 监控页的数值格式化与通用监控的纯函数（与网页版 monitor/format.ts、generic.ts 一致）：
//! 千分位整数、紧凑数值、速率、耗时、运行时长、时钟、按单位格式化指标、按列 kind 格式化单元格、
//! 指标取样（计数器换算成每秒速率）与按图分组。账号页（accounts）也用这里的单元格格式。

use serde_json::Value;

use crate::core::strings::is_zh;
use crate::trf;
use crate::widgets::util;

/// 任意 JSON 值 → 数（字符串按数解析）；不是数时为 0（同网页版 num）。
pub fn num(v: &Value) -> f64 {
    opt_num(v).unwrap_or(0.0)
}

/// 任意 JSON 值 → 数；空、null、不是数时为 None。
pub fn opt_num(v: &Value) -> Option<f64> {
    let n = match v {
        Value::Number(n) => n.as_f64(),
        Value::String(s) if !s.trim().is_empty() => s.trim().parse::<f64>().ok(),
        Value::Bool(b) => Some(if *b { 1.0 } else { 0.0 }),
        _ => None,
    }?;
    n.is_finite().then_some(n)
}

/// 取对象里某个键的数（缺省 0）。
pub fn field(row: &Value, key: &str) -> f64 {
    row.get(key).map(num).unwrap_or(0.0)
}

/// 值的显示文本（同 JS 的 String(v)：字符串原样，数按最短表示，null 为空）。
pub fn text(v: &Value) -> String {
    match v {
        Value::Null => String::new(),
        Value::String(s) => s.clone(),
        Value::Number(n) => match n.as_f64() {
            Some(f) if n.is_f64() => js(f),
            _ => n.to_string(),
        },
        Value::Bool(b) => b.to_string(),
        other => other.to_string(),
    }
}

/// 数的最短表示（同 JS 的 String(n)：整数不带小数点）。
pub fn js(f: f64) -> String {
    if !f.is_finite() {
        return String::new();
    }
    if f == f.trunc() && f.abs() < 1e15 {
        return format!("{}", f as i64);
    }
    format!("{f}")
}

/// 保留 d 位小数（同 JS 的 toFixed）。
pub fn fixed(f: f64, d: usize) -> String {
    format!("{f:.d$}")
}

/// 整数加千分位（1,234,567）。
pub fn group_int(n: f64) -> String {
    let r = n.round();
    let neg = r < 0.0;
    let digits = format!("{}", r.abs() as u64);
    let mut out = String::with_capacity(digits.len() + digits.len() / 3 + 1);
    for (i, c) in digits.chars().enumerate() {
        if i > 0 && (digits.len() - i) % 3 == 0 {
            out.push(',');
        }
        out.push(c);
    }
    if neg {
        format!("-{out}")
    } else {
        out
    }
}

/// 千分位整数（表格列用）；空值为「—」。
pub fn format_int(v: &Value) -> String {
    match v {
        Value::Null => "—".into(),
        Value::String(s) if s.is_empty() => "—".into(),
        _ => match opt_num(v) {
            Some(n) => group_int(n),
            None => text(v),
        },
    }
}

/// 紧凑数值：1,284 → 1.3K、4.2M（坐标轴与卡片用）。
pub fn format_compact(v: f64, digits: usize) -> String {
    let a = v.abs();
    if a < 1000.0 {
        return if a < 10.0 && a.fract() != 0.0 { fixed(v, digits) } else { js((v * 10.0).round() / 10.0) };
    }
    let units = ["K", "M", "B", "T"];
    let mut x = v;
    let mut i = 0usize;
    while x.abs() >= 1000.0 && i < units.len() {
        x /= 1000.0;
        i += 1;
    }
    let body = if x.abs() < 10.0 { fixed(x, digits) } else { format!("{}", x.round() as i64) };
    format!("{body}{}", units[i - 1])
}

/// 每秒字节数（B/s、KB/s……）。
pub fn format_rate(bps: f64) -> String {
    let u = ["B/s", "KB/s", "MB/s", "GB/s"];
    let mut v = bps;
    let mut i = 0;
    while v.abs() >= 1024.0 && i < u.len() - 1 {
        v /= 1024.0;
        i += 1;
    }
    if i == 0 {
        format!("{} {}", v.round() as i64, u[i])
    } else {
        format!("{} {}", fixed(v, if v < 10.0 { 1 } else { 0 }), u[i])
    }
}

/// 字节数（同网页版 formatBytes）。
pub fn format_bytes(n: f64) -> String {
    if n < 0.0 {
        return format!("-{}", util::format_bytes(-n));
    }
    util::format_bytes(n)
}

/// 毫秒耗时：850 ms / 1.2 s / 3.5 min / 2.1 h。
pub fn format_ms(ms: f64) -> String {
    if ms < 1.0 {
        return if ms != 0.0 { format!("{} ms", fixed(ms, 2)) } else { "0 ms".into() };
    }
    if ms < 1000.0 {
        return if ms < 10.0 { format!("{} ms", fixed(ms, 1)) } else { format!("{} ms", ms.round() as i64) };
    }
    let s = ms / 1000.0;
    if s < 60.0 {
        return format!("{} s", fixed(s, if s < 10.0 { 2 } else { 1 }));
    }
    if s < 3600.0 {
        return format!("{} min", fixed(s / 60.0, 1));
    }
    format!("{} h", fixed(s / 3600.0, 1))
}

/// 秒数 → 运行时长（3 天 4 小时 / 2 小时 5 分）。
pub fn format_uptime(sec: f64) -> String {
    let s = sec.max(0.0).floor() as i64;
    let (d, h, m) = (s / 86400, (s % 86400) / 3600, (s % 3600) / 60);
    if d > 0 {
        return trf!("monitor.uptimeDH", d = d, h = h);
    }
    if h > 0 {
        return trf!("monitor.uptimeHM", h = h, m = m);
    }
    trf!("monitor.uptimeMS", m = m, s = s % 60)
}

/// 毫秒时间戳 → 本地时钟（HH:MM:SS 或 HH:MM）。
pub fn format_clock(ms: i64, seconds: bool) -> String {
    let Ok(dt) = gtk::glib::DateTime::from_unix_local(ms.div_euclid(1000)) else { return String::new() };
    dt.format(if seconds { "%H:%M:%S" } else { "%H:%M" }).map(|s| s.to_string()).unwrap_or_default()
}

/// 毫秒时间戳 → 本地日期时间（年-月-日 时:分:秒）。
pub fn format_datetime(ms: i64) -> String {
    let Ok(dt) = gtk::glib::DateTime::from_unix_local(ms.div_euclid(1000)) else { return String::new() };
    dt.format("%Y-%m-%d %H:%M:%S").map(|s| s.to_string()).unwrap_or_default()
}

/// 百分比（卡片与提示用）。
pub fn format_pct(v: f64) -> String {
    let p = if (99.95..).contains(&v) || v < 10.0 { 1 } else { 2 };
    format!("{}%", fixed(v, p))
}

/// 按界面语言取名称（英文缺省时用中文）。
pub fn loc(label: &str, label_en: &str) -> String {
    if !is_zh() && !label_en.is_empty() {
        label_en.to_string()
    } else {
        label.to_string()
    }
}

/// 对象里的 label / label_en。
pub fn loc_of(v: &Value) -> String {
    loc(v.get("label").and_then(Value::as_str).unwrap_or(""), v.get("label_en").and_then(Value::as_str).unwrap_or(""))
}

/// 按单位格式化指标值（count、bytes、percent、ms、ops、bytes_rate）；rate 的计数器按每秒显示。
pub fn format_metric(unit: &str, rate: bool, v: Option<f64>) -> String {
    let Some(v) = v.filter(|x| x.is_finite()) else { return "—".into() };
    match unit {
        "bytes" => {
            if rate {
                format_rate(v)
            } else {
                format_bytes(v)
            }
        }
        "bytes_rate" => format_rate(v),
        "percent" => {
            let body = if v.abs() < 10.0 && v.fract() != 0.0 { fixed(v, 1) } else { js((v * 10.0).round() / 10.0) };
            format!("{body}%")
        }
        "ms" => format_ms(v),
        "ops" => format!("{}/s", format_compact(v, 1)),
        _ => {
            if rate {
                format!("{}/s", format_compact(v, 1))
            } else {
                format_compact(v, 1)
            }
        }
    }
}

/// 表格分区单元格的显示文本（按列的 kind：int、bytes、ms、datetime、bool、text、string）。
pub fn format_cell(kind: &str, v: &Value) -> String {
    match v {
        Value::Null => return "—".into(),
        Value::String(s) if s.is_empty() => return "—".into(),
        _ => {}
    }
    match kind {
        "int" => format_int(v),
        "bytes" => match opt_num(v) {
            Some(n) => format_bytes(n),
            None => text(v),
        },
        "ms" => format_ms(num(v)),
        "datetime" => match v {
            Value::Number(_) => {
                let n = num(v);
                format_datetime(if n > 1e12 { n as i64 } else { (n * 1000.0) as i64 })
            }
            _ => trim_fraction(&text(v)),
        },
        _ => match v {
            Value::Object(_) | Value::Array(_) => v.to_string(),
            _ => text(v),
        },
    }
}

/// 时间文字只保留到秒：「2026-12-03T01:11:20.123456+08」→「2026-12-03 01:11:20+08」。
pub fn trim_fraction(s: &str) -> String {
    let s = s.replacen('T', " ", 1);
    let Some(dot) = s.find('.') else { return s };
    let rest = &s[dot + 1..];
    let digits = rest.chars().take_while(|c| c.is_ascii_digit()).count();
    if digits == 0 || !s[..dot].ends_with(|c: char| c.is_ascii_digit()) || !s[..dot].contains(':') {
        return s;
    }
    format!("{}{}", &s[..dot], &rest[digits..])
}

/// 数值列（右对齐、等宽数字）。
pub fn numeric_kind(kind: &str) -> bool {
    matches!(kind, "int" | "bytes" | "ms")
}

// ---------- 通用监控的指标 ----------

/// 一条指标曲线的定义（MonitorSection.metrics 的一项）。
#[derive(Clone, Debug)]
pub struct MetricDef {
    pub key: String,
    pub label: String,
    pub unit: String,
    pub rate: bool,
    pub chart: String,
}

impl MetricDef {
    pub fn parse(v: &Value) -> Self {
        MetricDef {
            key: v.get("key").and_then(Value::as_str).unwrap_or("").to_string(),
            label: loc_of(v),
            unit: v.get("unit").and_then(Value::as_str).unwrap_or("").to_string(),
            rate: v.get("rate").and_then(Value::as_bool).unwrap_or(false),
            chart: v.get("chart").and_then(Value::as_str).unwrap_or("").to_string(),
        }
    }

    pub fn format(&self, v: Option<f64>) -> String {
        format_metric(&self.unit, self.rate, v)
    }
}

/// 一次取样的原始值。
#[derive(Clone, Debug, Default)]
pub struct RawSample {
    pub at: i64,
    pub values: serde_json::Map<String, Value>,
}

/// 曲线上的一个点（各指标的值，计数器已换算成每秒速率）。
#[derive(Clone, Debug, Default)]
pub struct Point {
    pub at: i64,
    pub values: Vec<Option<f64>>,
}

/// 由相邻两次取样算一个点：普通指标取当前值；rate 指标按差值 ÷ 间隔（秒）得到每秒速率，
/// 没有上一次、间隔不为正或计数器变小（服务器重启）时为空。
pub fn metric_point(prev: Option<&RawSample>, cur: &RawSample, defs: &[MetricDef]) -> Point {
    let get = |s: &RawSample, k: &str| s.values.get(k).and_then(opt_num);
    let values = defs
        .iter()
        .map(|d| {
            let v = get(cur, &d.key);
            if !d.rate {
                return v;
            }
            let p = prev.and_then(|p| get(p, &d.key));
            let dt = prev.map(|p| (cur.at - p.at) as f64 / 1000.0).unwrap_or(0.0);
            match (v, p) {
                (Some(v), Some(p)) if dt > 0.0 && v >= p => Some((v - p) / dt),
                _ => None,
            }
        })
        .collect();
    Point { at: cur.at, values }
}

/// 同一 chart 名的曲线画在一张图里（每张最多两条，多出的另起一张）；没有 chart 名的各自一张。返回下标分组。
pub fn group_charts(defs: &[MetricDef]) -> Vec<Vec<usize>> {
    let mut out: Vec<Vec<usize>> = Vec::new();
    let mut last_of: std::collections::HashMap<String, usize> = std::collections::HashMap::new();
    for (i, d) in defs.iter().enumerate() {
        if d.chart.is_empty() {
            out.push(vec![i]);
            continue;
        }
        match last_of.get(&d.chart) {
            Some(&g) if out[g].len() < 2 => out[g].push(i),
            _ => {
                out.push(vec![i]);
                last_of.insert(d.chart.clone(), out.len() - 1);
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn compact() {
        assert_eq!(format_compact(0.0, 1), "0");
        assert_eq!(format_compact(3.26, 1), "3.3");
        assert_eq!(format_compact(12.34, 1), "12.3");
        assert_eq!(format_compact(1284.0, 1), "1.3K");
        assert_eq!(format_compact(12900.0, 1), "13K");
        assert_eq!(format_compact(4_200_000.0, 1), "4.2M");
    }

    #[test]
    fn ints_and_rates() {
        assert_eq!(group_int(1234567.0), "1,234,567");
        assert_eq!(group_int(-1000.0), "-1,000");
        assert_eq!(format_int(&json!("12")), "12");
        assert_eq!(format_int(&Value::Null), "—");
        assert_eq!(format_rate(500.0), "500 B/s");
        assert_eq!(format_rate(2048.0), "2.0 KB/s");
        assert_eq!(format_ms(850.0), "850 ms");
        assert_eq!(format_ms(1200.0), "1.20 s");
        assert_eq!(format_ms(0.0), "0 ms");
        assert_eq!(format_metric("percent", false, Some(99.5)), "99.5%");
        assert_eq!(format_metric("ops", true, Some(12.0)), "12/s");
        assert_eq!(format_metric("count", false, None), "—");
        assert_eq!(trim_fraction("2026-12-03 01:11:20.123456+00"), "2026-12-03 01:11:20+00");
        assert_eq!(trim_fraction("2026-12-03T01:11:20.5"), "2026-12-03 01:11:20");
        assert_eq!(trim_fraction("1.5"), "1.5");
    }

    #[test]
    fn points_and_groups() {
        let defs = vec![
            MetricDef { key: "a".into(), label: "A".into(), unit: "ops".into(), rate: true, chart: "x".into() },
            MetricDef { key: "b".into(), label: "B".into(), unit: "ops".into(), rate: true, chart: "x".into() },
            MetricDef { key: "c".into(), label: "C".into(), unit: "count".into(), rate: false, chart: String::new() },
            MetricDef { key: "d".into(), label: "D".into(), unit: "ops".into(), rate: true, chart: "x".into() },
        ];
        assert_eq!(group_charts(&defs), vec![vec![0, 1], vec![2], vec![3]]);
        let mk = |at: i64, a: &str| RawSample { at, values: json!({"a": a, "b": "5", "c": "7"}).as_object().unwrap().clone() };
        let p0 = metric_point(None, &mk(1000, "10"), &defs);
        assert_eq!(p0.values[0], None);
        assert_eq!(p0.values[2], Some(7.0));
        let p1 = metric_point(Some(&mk(1000, "10")), &mk(3000, "30"), &defs);
        assert_eq!(p1.values[0], Some(10.0));
        // 计数器变小（重启）时为空
        let p2 = metric_point(Some(&mk(1000, "30")), &mk(3000, "10"), &defs);
        assert_eq!(p2.values[0], None);
    }
}
