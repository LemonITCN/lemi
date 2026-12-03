//! 监控曲线卡片（MySQL 状态分区、通用指标分区共用）：标题（可带说明气泡）、单值大字或两条曲线的图例，
//! 曲线交给核心 `render.chart` 画（docs/desktop.md §8.4–§8.5：时间轴 + 值轴 `lemi_format`，按坐标轴提示，
//! 颜色取 `chart.monitor` 两色），三端画出来一样。大字、图例与取样节奏由各分区自己管。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::gdk;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::theme;
use crate::core::palette;
use crate::widgets::lemi_block::ChartBox;
use crate::widgets::util;

/// 曲线区高度（逻辑像素）。
const CHART_H: i32 = 128;

/// 一条曲线：名称、各点（毫秒时间戳, 值；空值让曲线断开）。第 1 条用 `chart.monitor` 的主色，第 2 条用次色。
#[derive(Clone, Debug, Default)]
pub struct Series {
    pub name: String,
    pub data: Vec<(i64, Option<f64>)>,
}

/// 值的格式（核心的 `lemi_format`，写法与网页版监控页一致）。
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Fmt {
    /// 千进位紧凑数（1.3K、4.2M）
    Compact,
    /// 整数计数（坐标轴按紧凑数，提示按千分位整数，刻度只取整数）
    Count,
    /// 百分数（值本身是百分数）
    Percent,
    Bytes,
    BytesRate,
    /// 每秒次数（紧凑数加 /s）
    Ops,
    DurationMs,
}

impl Fmt {
    /// 通用指标的单位（count、bytes、percent、ms、ops、bytes_rate）与是否为计数器速率 → 格式（同 format_metric）。
    pub fn from_unit(unit: &str, rate: bool) -> Fmt {
        match unit {
            "bytes" if rate => Fmt::BytesRate,
            "bytes" => Fmt::Bytes,
            "bytes_rate" => Fmt::BytesRate,
            "percent" => Fmt::Percent,
            "ms" => Fmt::DurationMs,
            "ops" => Fmt::Ops,
            "count" if !rate => Fmt::Count,
            _ if rate => Fmt::Ops,
            _ => Fmt::Compact,
        }
    }

    /// 值轴的格式。
    fn axis(self) -> Value {
        json!(match self {
            Fmt::Compact | Fmt::Count => "compact",
            Fmt::Percent => "percent",
            Fmt::Bytes => "bytes",
            Fmt::BytesRate => "bytes_rate",
            Fmt::Ops => "ops",
            Fmt::DurationMs => "duration_ms",
        })
    }

    /// 提示里的格式（计数按千分位整数，其余同值轴）。
    fn tip(self) -> Value {
        match self {
            Fmt::Count => json!({"type": "number", "decimals": 0}),
            other => other.axis(),
        }
    }

    /// 刻度只取整数（计数、字节）：全为 0 时也不出现 0.5 这类刻度。
    fn whole(self) -> bool {
        matches!(self, Fmt::Count | Fmt::Bytes | Fmt::BytesRate)
    }
}

/// 颜色槽对应的颜色（`chart.monitor`：1 主色、2 次色）。
pub fn slot_color(slot: u8) -> gdk::RGBA {
    let list = palette::list("chart.monitor");
    let i = if slot == 2 { 1 } else { 0 };
    list.get(i).and_then(|s| palette::parse(s)).unwrap_or_else(|| palette::color(if slot == 2 { "warning" } else { "info" }))
}

/// 毫秒时间戳 → 本地墙钟毫秒（时间戳加上该时刻的本地 UTC 偏移）：核心把时间值当 UTC 格式化，这样刻度与提示显示本地时间。
pub fn wall_ms(ms: i64) -> i64 {
    let off = gtk::glib::DateTime::from_unix_local(ms.div_euclid(1000)).map(|d| d.utc_offset().as_seconds() * 1000).unwrap_or(0);
    ms + off
}

/// 组装一张监控曲线图（ECharts option，核心 render.chart 画）。`max` 为值轴上限（百分比给 100）。
pub fn chart_json(series: &[Series], fmt: Fmt, max: Option<f64>) -> Value {
    let single = series.len() == 1;
    let ser: Vec<Value> = series
        .iter()
        .map(|s| {
            let data: Vec<Value> = s.data.iter().map(|(t, v)| json!([wall_ms(*t), v])).collect();
            let mut o = json!({
                "name": s.name,
                "type": "line",
                "data": data,
                "showSymbol": false,
                "connectNulls": false,
                "lineStyle": {"width": 2},
            });
            // 单条曲线加 10% 的面积底色，多条只画线
            if single {
                o["areaStyle"] = json!({"opacity": 0.1});
            }
            o
        })
        .collect();
    // 值轴分两段（0 / 一半 / 顶）：卡片里的曲线区只有一百多像素高，三段以上刻度会挤在一起
    // （百分比 0% / 50% / 100%，全为 0 的速率 0 / 0.5 / 1）
    let mut y = json!({
        "type": "value",
        "min": 0,
        "splitNumber": 2,
        "lemi_format": fmt.axis(),
        "axisLabel": {"fontSize": 10.5},
    });
    if let Some(m) = max {
        y["max"] = json!(m);
    }
    if fmt.whole() {
        y["minInterval"] = json!(1);
    }
    let mut x = json!({
        "type": "time",
        "splitNumber": 3,
        "axisTick": {"show": false},
        "splitLine": {"show": false},
        "axisLabel": {"fontSize": 10.5, "hideOverlap": true},
    });
    // 只有一个取样时给时间轴 5 秒的宽度（否则核心按缺省把一个点摊成一整天）
    let times: Vec<i64> = series.iter().flat_map(|s| s.data.iter().map(|(t, _)| *t)).collect();
    if let (Some(lo), Some(hi)) = (times.iter().min(), times.iter().max()) {
        if hi == lo {
            x["min"] = json!(wall_ms(*lo) - 5000);
            x["max"] = json!(wall_ms(*hi));
        }
    }
    json!({
        "kind": "echarts",
        "option": {
            "animation": false,
            "color": palette::list("chart.monitor"),
            "tooltip": {"trigger": "axis", "lemi_format": fmt.tip()},
            "grid": {"left": 2, "right": 10, "top": 10, "bottom": 2, "containLabel": true},
            "xAxis": x,
            "yAxis": y,
            "series": ser,
        }
    })
}

/// 最近一次画的曲线（主题变化时按新颜色重新组装）。
struct Last {
    series: Vec<Series>,
    fmt: Fmt,
    max: Option<f64>,
}

/// 一张曲线卡片：标题（可带说明气泡）、单值大字或两条曲线的图例、曲线。
pub struct MetricCard {
    pub root: gtk::Box,
    big: gtk::Label,
    legend_values: Vec<gtk::Label>,
    pub chart: Rc<ChartBox>,
    last: RefCell<Option<Last>>,
}

impl MetricCard {
    pub fn new(title: &str, tip: &str, names: &[String]) -> Rc<Self> {
        let root = util::vbox(2);
        root.add_css_class("lemi-card");
        root.set_size_request(280, -1);
        let head = util::hbox(2);
        let t = util::label(title);
        t.add_css_class("lemi-muted");
        t.add_css_class("lemi-small");
        util::ellipsize(&t);
        head.append(&t);
        if !tip.is_empty() {
            head.append(&util::info_tip(tip));
        }
        root.append(&head);
        let big = util::label("—");
        big.add_css_class("lemi-metric-big");
        big.add_css_class("numeric");
        let mut legend_values = Vec::new();
        if names.len() > 1 {
            let legend = util::hbox(16);
            for (i, n) in names.iter().enumerate() {
                let item = util::hbox(6);
                let key = gtk::DrawingArea::new();
                key.set_content_width(12);
                key.set_content_height(2);
                key.set_valign(gtk::Align::Center);
                let slot = if i == 0 { 1 } else { 2 };
                key.set_draw_func(move |_, cr, w, h| {
                    let c = slot_color(slot);
                    cr.set_source_rgba(c.red() as f64, c.green() as f64, c.blue() as f64, c.alpha() as f64);
                    cr.rectangle(0.0, 0.0, w as f64, h as f64);
                    let _ = cr.fill();
                });
                super::table::redraw_on_theme(&key);
                item.append(&key);
                let v = util::label("—");
                v.add_css_class("lemi-metric-mid");
                v.add_css_class("numeric");
                item.append(&v);
                let nl = util::label(n);
                nl.add_css_class("lemi-muted");
                nl.add_css_class("lemi-small");
                item.append(&nl);
                legend.append(&item);
                legend_values.push(v);
            }
            root.append(&legend);
        } else {
            root.append(&big);
        }
        let chart = ChartBox::new(chart_json(&[], Fmt::Compact, None), CHART_H);
        chart.root.set_margin_top(6);
        root.append(&chart.root);
        let card = Rc::new(MetricCard { root, big, legend_values, chart, last: RefCell::new(None) });
        // 主题变化：颜色表换了，按新的 chart.monitor 重新组装（ChartBox 自己也会重画，后到的这次为准）
        let w = Rc::downgrade(&card);
        theme::on_change(move || {
            let Some(c) = w.upgrade() else { return false };
            c.redraw();
            true
        });
        card
    }

    /// 大字（单条曲线）或图例里的值。
    pub fn set_values(&self, values: &[String]) {
        if self.legend_values.is_empty() {
            self.big.set_text(values.first().map(String::as_str).unwrap_or("—"));
        } else {
            for (l, v) in self.legend_values.iter().zip(values) {
                l.set_text(v);
            }
        }
    }

    /// 换曲线数据（每次取样后调用）。
    pub fn set_series(&self, series: Vec<Series>, fmt: Fmt, max: Option<f64>) {
        self.last.replace(Some(Last { series, fmt, max }));
        self.redraw();
    }

    /// 自测用：把鼠标停在曲线靠右的一个取样上（显示指示线与提示）。
    pub fn hover_recent(&self) -> bool {
        let n = self.chart.view.scene().map(|s| s.axis_tips.len()).unwrap_or(0);
        n > 0 && self.chart.view.hover_axis_segment(n.saturating_sub(2))
    }

    fn redraw(&self) {
        let chart = match self.last.borrow().as_ref() {
            Some(l) => chart_json(&l.series, l.fmt, l.max),
            None => return,
        };
        self.chart.set_chart(chart);
    }
}

/// 卡片网格（自动换行，每张至少 280 宽）。
pub fn card_grid() -> gtk::FlowBox {
    let fb = gtk::FlowBox::new();
    fb.set_selection_mode(gtk::SelectionMode::None);
    fb.set_homogeneous(true);
    fb.set_min_children_per_line(1);
    fb.set_max_children_per_line(4);
    fb.set_column_spacing(12);
    fb.set_row_spacing(12);
    fb.set_valign(gtk::Align::Start);
    fb.add_css_class("lemi-card-grid");
    fb
}

pub fn add_card(fb: &gtk::FlowBox, w: &impl IsA<gtk::Widget>) {
    let child = gtk::FlowBoxChild::new();
    child.set_child(Some(w));
    child.set_focusable(false);
    fb.insert(&child, -1);
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn formats() {
        assert_eq!(Fmt::from_unit("bytes", true), Fmt::BytesRate);
        assert_eq!(Fmt::from_unit("bytes", false), Fmt::Bytes);
        assert_eq!(Fmt::from_unit("count", false), Fmt::Count);
        assert_eq!(Fmt::from_unit("count", true), Fmt::Ops);
        assert_eq!(Fmt::from_unit("percent", false), Fmt::Percent);
        assert_eq!(Fmt::from_unit("ms", false), Fmt::DurationMs);
        assert_eq!(Fmt::Count.tip(), json!({"type": "number", "decimals": 0}));
        assert_eq!(Fmt::BytesRate.axis(), json!("bytes_rate"));
    }

    #[test]
    fn option_shape() {
        let s = vec![
            Series { name: "a".into(), data: vec![(1000, Some(1.0)), (6000, None), (11000, Some(3.0))] },
            Series { name: "b".into(), data: vec![(1000, Some(2.0)), (6000, None), (11000, Some(4.0))] },
        ];
        let c = chart_json(&s, Fmt::Count, None);
        let o = &c["option"];
        assert_eq!(c["kind"], "echarts");
        assert_eq!(o["tooltip"]["trigger"], "axis");
        assert_eq!(o["yAxis"]["lemi_format"], "compact");
        assert_eq!(o["yAxis"]["minInterval"], 1);
        assert_eq!(o["series"].as_array().map(|a| a.len()), Some(2));
        // 两条曲线不加面积底色；空值原样保留（曲线断开）
        assert!(o["series"][0].get("areaStyle").is_none());
        assert!(o["series"][0]["data"][1][1].is_null());
        // 时间按本地墙钟：与时间戳相差的正好是本地 UTC 偏移
        let t = o["series"][0]["data"][0][0].as_i64().unwrap_or(0);
        assert_eq!(t - 1000, wall_ms(1000) - 1000);
        // 单条曲线：面积底色；只有一个取样时时间轴给 5 秒
        let one = chart_json(&[Series { name: "x".into(), data: vec![(50_000, Some(1.0))] }], Fmt::Percent, Some(100.0));
        assert!(one["option"]["series"][0].get("areaStyle").is_some());
        assert_eq!(one["option"]["yAxis"]["max"], 100.0);
        assert_eq!(one["option"]["xAxis"]["max"].as_i64().unwrap_or(0) - one["option"]["xAxis"]["min"].as_i64().unwrap_or(0), 5000);
    }
}
