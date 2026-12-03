//! 执行时间（同网页版 ScheduleFields.vue 与 agent-tasks/schedule.ts）：每天 / 每周 / 每月 / 每小时 / cron / 仅手动 + 时区，
//! 与服务端 sched.Spec 同构（`{kind, minute, time, weekdays, day, cron, timezone}`）。备份计划的执行时间与定时校验共用。

use std::cell::{Cell, RefCell};
use std::rc::Rc;

use gtk::prelude::*;
use serde_json::{json, Value};

use super::tz;
use crate::core::{api, strings, tr};
use crate::trf;
use crate::widgets::util;

/// 全部类型（界面上的顺序）。
pub const KINDS: &[&str] = &["daily", "weekly", "monthly", "hourly", "cron", "manual"];

/// 只留当前类型需要的字段，免得服务端校验到无关字段（同网页版 cleanSpec）。
pub fn clean(s: &Value) -> Value {
    let kind = api::s(s, "kind");
    let kind = if kind.is_empty() { "manual" } else { kind };
    let mut out = json!({"kind": kind});
    let tz = api::s(s, "timezone");
    if kind != "manual" && !tz.is_empty() {
        out["timezone"] = json!(tz);
    }
    match kind {
        "hourly" => out["minute"] = json!(api::i(s, "minute")),
        "daily" | "weekly" | "monthly" => {
            let t = api::s(s, "time");
            out["time"] = json!(if t.is_empty() { "09:00" } else { t });
        }
        "cron" => out["cron"] = json!(api::s(s, "cron").trim()),
        _ => {}
    }
    if kind == "weekly" {
        let mut days: Vec<i64> = api::arr(s, "weekdays").iter().filter_map(Value::as_i64).collect();
        days.sort();
        days.dedup();
        out["weekdays"] = json!(days);
    }
    if kind == "monthly" {
        let d = api::i(s, "day");
        out["day"] = json!(if d <= 0 { 1 } else { d });
    }
    out
}

/// 按界面语言描述一个计划（同网页版 describe）。
pub fn describe(s: &Value) -> String {
    let wd = |n: i64| tr(&format!("tasks.wd.{n}"));
    match api::s(s, "kind") {
        "manual" | "" => tr("tasks.desc.manual"),
        "hourly" => trf!("tasks.desc.hourly", m = format!("{:02}", api::i(s, "minute"))),
        "daily" => trf!("tasks.desc.daily", t = api::s(s, "time")),
        "weekly" => {
            let mut days: Vec<i64> = api::arr(s, "weekdays").iter().filter_map(Value::as_i64).collect();
            days.sort();
            let sep = if strings::is_zh() { "、" } else { ", " };
            let d = days.into_iter().map(wd).collect::<Vec<_>>().join(sep);
            trf!("tasks.desc.weekly", d = d, t = api::s(s, "time"))
        }
        "monthly" => trf!("tasks.desc.monthly", d = api::i(s, "day"), t = api::s(s, "time")),
        "cron" => trf!("tasks.desc.cron", c = api::s(s, "cron")),
        _ => String::new(),
    }
}

/// 本机时区的 IANA 名称（新建计划的默认时区，同网页版取浏览器时区）；取不到时为空（= 服务器时区）。
pub fn local_timezone() -> String {
    let valid = |z: &str| -> Option<String> {
        let z = z.trim().trim_start_matches(':');
        if z == "UTC" || tz::ZONES.contains(&z) {
            Some(z.to_string())
        } else if z == "Etc/UTC" || z == "Etc/UCT" || z == "UCT" || z == "Zulu" || z == "Etc/Zulu" {
            Some("UTC".to_string())
        } else {
            None
        }
    };
    if let Ok(t) = std::env::var("TZ") {
        if let Some(z) = valid(&t) {
            return z;
        }
    }
    if let Ok(t) = std::fs::read_to_string("/etc/timezone") {
        if let Some(z) = valid(&t) {
            return z;
        }
    }
    if let Ok(p) = std::fs::read_link("/etc/localtime") {
        let p = p.to_string_lossy().to_string();
        if let Some(i) = p.find("zoneinfo/") {
            if let Some(z) = valid(&p[i + "zoneinfo/".len()..]) {
                return z;
            }
        }
    }
    String::new()
}

/// 可选的时区：UTC 在最前，其余同网页版。
pub fn timezones() -> Vec<String> {
    let mut out = vec!["UTC".to_string()];
    out.extend(tz::ZONES.iter().map(|z| z.to_string()));
    out
}

/// 计划编辑控件。
pub struct ScheduleFields {
    pub root: gtk::Box,
    spec: RefCell<Value>,
    kind_seg: Rc<util::Segmented>,
    rows: Vec<(String, Vec<gtk::Widget>)>,
    grid: gtk::Grid,
    preview: gtk::Label,
    show_manual_preview: bool,
    changed: RefCell<Vec<Rc<dyn Fn()>>>,
    building: Cell<bool>,
}

impl ScheduleFields {
    /// `kinds`：可选的类型（空为全部）；`manual_label`：「仅手动」改叫别的（定时校验里是「不定时校验」，这时不显示预览）。
    pub fn new(spec: &Value, kinds: &[&str], manual_label: Option<&str>) -> Rc<Self> {
        let kinds: Vec<&str> = if kinds.is_empty() { KINDS.to_vec() } else { kinds.to_vec() };
        let mut s = json!({"kind": "daily", "time": "03:00", "minute": 0, "weekdays": [1], "day": 1, "cron": "0 3 * * *", "timezone": ""});
        if let Some(o) = spec.as_object() {
            for (k, v) in o {
                if !v.is_null() {
                    s[k] = v.clone();
                }
            }
        }
        let kind_now = api::s(&s, "kind").to_string();
        let labels: Vec<(String, String)> = kinds
            .iter()
            .map(|k| {
                let l = match (*k, manual_label) {
                    ("manual", Some(m)) => m.to_string(),
                    _ => tr(&format!("tasks.kind.{k}")),
                };
                (k.to_string(), l)
            })
            .collect();
        let pairs: Vec<(&str, &str)> = labels.iter().map(|(a, b)| (a.as_str(), b.as_str())).collect();
        let kind_seg = util::Segmented::new(&pairs, &kind_now);
        let root = util::vbox(10);
        root.append(&kind_seg.widget);

        let grid = gtk::Grid::new();
        grid.set_row_spacing(8);
        grid.set_column_spacing(12);
        let mut rows: Vec<(String, Vec<gtk::Widget>)> = Vec::new();
        let mut r = 0;
        let add_row = |grid: &gtk::Grid, rows: &mut Vec<(String, Vec<gtk::Widget>)>, r: &mut i32, id: &str, label: gtk::Box, w: gtk::Widget| {
            label.set_halign(gtk::Align::End);
            label.set_valign(gtk::Align::Center);
            w.set_halign(gtk::Align::Start);
            grid.attach(&label, 0, *r, 1, 1);
            grid.attach(&w, 1, *r, 1, 1);
            rows.push((id.to_string(), vec![label.upcast(), w]));
            *r += 1;
        };

        // 每小时：第几分钟
        let minute = gtk::SpinButton::with_range(0.0, 59.0, 1.0);
        minute.set_value(api::i(&s, "minute") as f64);
        pad2(&minute);
        add_row(&grid, &mut rows, &mut r, "minute", util::label_with_tip(&tr("tasks.minute"), ""), minute.clone().upcast());

        // 每月：几号
        let day_opts: Vec<(String, String)> = (1..=31).map(|d| (d.to_string(), trf!("tasks.dayN", n = d))).collect();
        let day_dd = util::dropdown(&day_opts, &api::i(&s, "day").max(1).to_string());
        add_row(&grid, &mut rows, &mut r, "day", util::label_with_tip(&tr("tasks.day"), &tr("tasks.dayHint")), day_dd.clone().upcast());

        // 每周：星期（周一在前）
        let days_box = util::hbox(0);
        days_box.add_css_class("linked");
        let picked: Vec<i64> = api::arr(&s, "weekdays").iter().filter_map(Value::as_i64).collect();
        let mut day_buttons: Vec<(i64, gtk::ToggleButton)> = Vec::new();
        for d in [1i64, 2, 3, 4, 5, 6, 0] {
            let b = gtk::ToggleButton::with_label(&tr(&format!("tasks.wd.{d}")));
            b.set_active(picked.contains(&d));
            days_box.append(&b);
            day_buttons.push((d, b));
        }
        add_row(&grid, &mut rows, &mut r, "weekdays", util::label_with_tip(&tr("tasks.weekdays"), ""), days_box.clone().upcast());

        // 时间：时 : 分
        let (h0, m0) = parse_hm(api::s(&s, "time"));
        let hour = gtk::SpinButton::with_range(0.0, 23.0, 1.0);
        hour.set_value(h0 as f64);
        pad2(&hour);
        let min = gtk::SpinButton::with_range(0.0, 59.0, 1.0);
        min.set_value(m0 as f64);
        pad2(&min);
        let time_box = util::hbox(4);
        time_box.append(&hour);
        time_box.append(&util::label(":"));
        time_box.append(&min);
        add_row(&grid, &mut rows, &mut r, "time", util::label_with_tip(&tr("tasks.time"), ""), time_box.clone().upcast());

        // cron
        let cron = util::entry(api::s(&s, "cron"), "0 3 * * *");
        cron.add_css_class("lemi-mono");
        cron.set_width_chars(22);
        add_row(&grid, &mut rows, &mut r, "cron", util::label_with_tip(&tr("tasks.cron"), &tr("tasks.cronHint")), cron.clone().upcast());

        // 时区（可搜索）
        let mut tz_opts: Vec<(String, String)> = vec![(String::new(), tr("tasks.serverTz"))];
        let cur_tz = api::s(&s, "timezone").to_string();
        let mut zones = timezones();
        if !cur_tz.is_empty() && !zones.contains(&cur_tz) {
            zones.insert(0, cur_tz.clone());
        }
        tz_opts.extend(zones.into_iter().map(|z| (z.clone(), z)));
        let tz_dd = util::dropdown(&tz_opts, &cur_tz);
        tz_dd.set_enable_search(true);
        tz_dd.set_expression(Some(gtk::PropertyExpression::new(gtk::StringObject::static_type(), None::<&gtk::Expression>, "string")));
        add_row(&grid, &mut rows, &mut r, "timezone", util::label_with_tip(&tr("tasks.timezone"), ""), tz_dd.clone().upcast());
        root.append(&grid);

        let preview = util::label("");
        preview.add_css_class("lemi-hintbox");
        preview.add_css_class("lemi-small");
        preview.set_halign(gtk::Align::Start);
        root.append(&preview);

        let me = Rc::new(ScheduleFields {
            root,
            spec: RefCell::new(s),
            kind_seg,
            rows,
            grid,
            preview,
            show_manual_preview: manual_label.is_none(),
            changed: RefCell::new(Vec::new()),
            building: Cell::new(true),
        });
        // 各控件改动写回 spec
        {
            let w = Rc::downgrade(&me);
            me.kind_seg.connect_changed(move |k| {
                if let Some(me) = w.upgrade() {
                    me.patch("kind", json!(k));
                }
            });
        }
        {
            let w = Rc::downgrade(&me);
            minute.connect_value_changed(move |sb| {
                if let Some(me) = w.upgrade() {
                    me.patch("minute", json!(sb.value_as_int()));
                }
            });
        }
        {
            let w = Rc::downgrade(&me);
            let opts = day_opts.clone();
            day_dd.connect_selected_notify(move |dd| {
                if let Some(me) = w.upgrade() {
                    let d: i64 = util::dropdown_value(dd, &opts).parse().unwrap_or(1);
                    me.patch("day", json!(d));
                }
            });
        }
        {
            let buttons: Rc<Vec<(i64, gtk::ToggleButton)>> = Rc::new(day_buttons);
            for (_, b) in buttons.iter() {
                let w = Rc::downgrade(&me);
                let all = buttons.clone();
                b.connect_toggled(move |_| {
                    if let Some(me) = w.upgrade() {
                        let mut days: Vec<i64> = all.iter().filter(|(_, b)| b.is_active()).map(|(d, _)| *d).collect();
                        days.sort();
                        me.patch("weekdays", json!(days));
                    }
                });
            }
        }
        {
            let set_time = {
                let w = Rc::downgrade(&me);
                let (hour, min) = (hour.clone(), min.clone());
                move || {
                    if let Some(me) = w.upgrade() {
                        me.patch("time", json!(format!("{:02}:{:02}", hour.value_as_int(), min.value_as_int())));
                    }
                }
            };
            let f = Rc::new(set_time);
            let f2 = f.clone();
            hour.connect_value_changed(move |_| f());
            min.connect_value_changed(move |_| f2());
        }
        {
            let w = Rc::downgrade(&me);
            cron.connect_changed(move |e| {
                if let Some(me) = w.upgrade() {
                    me.patch("cron", json!(e.text().to_string()));
                }
            });
        }
        {
            let w = Rc::downgrade(&me);
            let opts = tz_opts.clone();
            tz_dd.connect_selected_notify(move |dd| {
                if let Some(me) = w.upgrade() {
                    me.patch("timezone", json!(util::dropdown_value(dd, &opts)));
                }
            });
        }
        me.building.set(false);
        me.sync();
        me
    }

    fn patch(&self, k: &str, v: Value) {
        if self.building.get() {
            return;
        }
        self.spec.borrow_mut()[k] = v;
        self.sync();
        let list: Vec<Rc<dyn Fn()>> = self.changed.borrow().clone();
        for f in list {
            f();
        }
    }

    /// 按类型显示对应的行，刷新预览。
    fn sync(&self) {
        let s = self.spec.borrow().clone();
        let kind = api::s(&s, "kind").to_string();
        let shown: &[&str] = match kind.as_str() {
            "hourly" => &["minute", "timezone"],
            "daily" => &["time", "timezone"],
            "weekly" => &["weekdays", "time", "timezone"],
            "monthly" => &["day", "time", "timezone"],
            "cron" => &["cron", "timezone"],
            _ => &[],
        };
        for (id, ws) in &self.rows {
            let v = shown.contains(&id.as_str());
            for w in ws {
                w.set_visible(v);
            }
        }
        self.grid.set_visible(kind != "manual");
        self.preview.set_text(&describe(&clean(&s)));
        self.preview.set_visible(kind != "manual" || self.show_manual_preview);
    }

    /// 当前的计划（已清理成服务端要的字段）。
    pub fn value(&self) -> Value {
        clean(&self.spec.borrow())
    }

    pub fn kind(&self) -> String {
        api::s(&self.spec.borrow(), "kind").to_string()
    }

    /// 能否保存（每周至少选一天、cron 不为空）。
    pub fn valid(&self) -> bool {
        let s = self.value();
        match api::s(&s, "kind") {
            "weekly" => !api::arr(&s, "weekdays").is_empty(),
            "cron" => !api::s(&s, "cron").is_empty(),
            _ => true,
        }
    }

    pub fn connect_changed(&self, f: impl Fn() + 'static) {
        self.changed.borrow_mut().push(Rc::new(f));
    }
}

/// 数字框显示成两位（时、分）。
fn pad2(sb: &gtk::SpinButton) {
    sb.set_numeric(true);
    sb.set_width_chars(2);
    sb.connect_output(|sb| {
        sb.set_text(&format!("{:02}", sb.value_as_int()));
        gtk::glib::Propagation::Stop
    });
}

fn parse_hm(t: &str) -> (i64, i64) {
    let (h, m) = t.split_once(':').unwrap_or(("3", "0"));
    (h.trim().parse::<i64>().unwrap_or(3).clamp(0, 23), m.trim().parse::<i64>().unwrap_or(0).clamp(0, 59))
}
