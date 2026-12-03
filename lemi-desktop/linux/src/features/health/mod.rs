//! 健康检查（docs/spec.md §14，参照网页版 modules/health）：工作空间的「健康检查」标签。
//! 左边是各连接的状态（在线 / 下线 / 未知 / 已关闭、延迟、上次检查），右边是所选连接的可用率与检查次数、
//! 原生绘制的色块时间线（今天按小时、7 天 / 30 天按天）、延迟曲线（平均与 P95）、最近的检查（可只看失败、分页）；
//! 检查设置（启用、间隔、超时、失败阈值、状态变化通知渠道）在对话框里改；「立即检查」；实时消息 health 即时更新。

pub mod kit;
mod timeline;

use std::any::Any;
use std::cell::{Cell, RefCell};
use std::rc::{Rc, Weak};
use std::time::Duration;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use crate::app::selftest::{self, Env, Report};
use crate::app::workbench::TabPage;
use crate::core::api;
use crate::core::ctx::{ctx, Topic};
use crate::core::model::role_rank;
use crate::core::rpc::{call, rpc};
use crate::core::{palette, tr};
use crate::trf;
use crate::widgets::channel_picker::ChannelPicker;
use crate::widgets::dialogs::Dialog;
use crate::widgets::lemi_block::ChartBox;
use crate::widgets::util;
use kit::Dot;
use timeline::Timeline;

/// 打开（或切到）某工作空间的「健康」标签；`conn` 为选中的连接。
pub fn open_view(server: &str, ws: &str, conn: Option<&str>) {
    let Some(wb) = crate::app::workbench() else { return };
    let key = format!("health:{server}:{ws}");
    if let Some(ex) = wb.find_key(&key) {
        wb.activate(&ex.id);
        if let Some(c) = conn.filter(|c| !c.is_empty()) {
            if let Some(p) = ex.page.as_any().downcast_ref::<HealthPage>().and_then(|p| p.me.borrow().upgrade()) {
                p.select(c);
            }
        }
        return;
    }
    let page = HealthPage::new(server, ws, conn.unwrap_or(""));
    wb.open(&key, page, false, true);
}

/// 恢复上次打开的标签（kind = "health"）。
pub fn open_persisted(t: &Value) {
    let server = {
        let s = api::s(t, "server");
        if s.is_empty() {
            "local"
        } else {
            s
        }
    };
    let ws = api::s(t, "ws");
    if ws.is_empty() {
        return;
    }
    let conn = api::s(t, "conn");
    open_view(server, ws, if conn.is_empty() { None } else { Some(conn) });
}

/// 某工作空间的健康标签（自测与其他模块用）。
fn find_page(server: &str, ws: &str) -> Option<Rc<HealthPage>> {
    let wb = crate::app::workbench()?;
    let ex = wb.find_key(&format!("health:{server}:{ws}"))?;
    let p = ex.page.as_any().downcast_ref::<HealthPage>()?.me.borrow().upgrade();
    p
}

thread_local! {
    /// 检查设置对话框开着（同时只开一个）。
    static SETTINGS_OPEN: Cell<bool> = const { Cell::new(false) };
}

/// 列表里的一个连接。
struct ConnRow {
    id: String,
    row: gtk::ListBoxRow,
    dot: Dot,
    name: gtk::Label,
    sub: gtk::Label,
}

pub struct HealthPage {
    root: gtk::Paned,
    server: String,
    ws: String,
    ws_name: String,
    rank: i32,
    me: RefCell<Weak<HealthPage>>,
    // 左边：连接列表
    list: gtk::ListBox,
    list_stack: gtk::Stack,
    items: RefCell<Vec<Value>>,
    rows: RefCell<Vec<ConnRow>>,
    selected: RefCell<String>,
    syncing: Cell<bool>,
    // 右边：所选连接
    detail: gtk::Stack,
    pick: gtk::Label,
    head_dot: Dot,
    head_name: gtk::Label,
    head_badge: gtk::Label,
    check_btn: gtk::Button,
    check_spin: gtk::Spinner,
    facts: gtk::Box,
    range: RefCell<String>,
    tiles: Vec<gtk::Label>,
    timeline: Rc<Timeline>,
    chart: Rc<ChartBox>,
    chart_stack: gtk::Stack,
    checks_list: gtk::ListBox,
    checks_stack: gtk::Stack,
    more_btn: gtk::Button,
    only_failed: gtk::Switch,
    checks: RefCell<Vec<Value>>,
    cursor: RefCell<String>,
    tl: RefCell<Value>,
    cfg: RefCell<Value>,
    cfg_custom: Cell<bool>,
    // 加载状态（切换连接时作废旧的返回）
    seq: Cell<u64>,
    list_loaded: Cell<bool>,
    tl_loaded: Cell<bool>,
    checks_loaded: Cell<bool>,
    cfg_loaded: Cell<bool>,
    events: Cell<u64>,
    // 订阅与定时器
    ev_sub: Cell<u64>,
    conns_sub: Cell<u64>,
    tl_timer: RefCell<Option<glib::SourceId>>,
    list_timer: RefCell<Option<glib::SourceId>>,
    tick: RefCell<Option<glib::SourceId>>,
}

fn status_of(it: &Value) -> String {
    if it.get("enabled").and_then(Value::as_bool).unwrap_or(true) {
        let s = api::s(it, "status");
        if s.is_empty() {
            "unknown".into()
        } else {
            s.to_string()
        }
    } else {
        "disabled".into()
    }
}

/// 列表里第二行的文字：状态 · 延迟 · 上次检查。
fn sub_text(it: &Value) -> String {
    let st = status_of(it);
    let mut s = tr(&format!("health.status.{st}"));
    let at = api::i(it, "last_check_at");
    if st != "disabled" && at > 0 {
        if st == "up" {
            s.push_str(&format!(" · {} ms", api::i(it, "last_latency_ms")));
        }
        s.push_str(&format!(" · {}", kit::relative(at)));
    }
    s
}

fn badge_kind(st: &str) -> &'static str {
    match st {
        "up" => "success",
        "down" => "danger",
        _ => "",
    }
}

/// 本机时区：`core.hello` 返回的 `timezone`（IANA 名称；取不到时核心给 "UTC"，`timezone_guessed` 为真）。
/// 健康检查时间线按它切分每天、每小时，定时任务新建时的默认时区也用它；旧核心没有这个字段时为空（服务器时区）。
pub fn local_tz() -> String {
    api::s(&ctx().hello.borrow(), "timezone").trim().to_string()
}

/// 延迟曲线（ECharts 式的折线图，交给核心的 render.chart 排版，§8.5）：平均与 P95，只统计成功的检查。
/// 横轴用类目轴，标签是本机时区的「时:00」（今天）或「月-日」（7 / 30 天）；值轴与提示按毫秒格式化（lemi_format = duration_ms），
/// 按坐标轴提示（核心输出 axis_tips，外壳画指示线）；两条线的颜色取颜色表的 chart.monitor。
fn latency_chart(tl: &Value) -> (Value, bool) {
    let hourly = api::s(tl, "step") != "day";
    let buckets = api::arr(tl, "buckets");
    let mut cats = Vec::new();
    let mut avg = Vec::new();
    let mut p95 = Vec::new();
    let mut any = false;
    for b in buckets {
        let start = api::i(b, "start");
        cats.push(json!(if hourly { kit::local_fmt(start, "%H:00") } else { kit::local_fmt(start, "%m-%d") }));
        let a = b.get("avg_latency_ms").cloned().unwrap_or(Value::Null);
        if !a.is_null() {
            any = true;
        }
        avg.push(a);
        p95.push(b.get("p95_latency_ms").cloned().unwrap_or(Value::Null));
    }
    let mut colors: Vec<Value> = palette::list("chart.monitor").into_iter().map(Value::from).collect();
    if colors.len() < 2 {
        colors = vec![json!(palette::hex("info")), json!(palette::hex("warning"))];
    }
    let chart = json!({
        "kind": "echarts",
        "option": {
            "color": colors,
            "grid": {"left": 4, "right": 12, "top": 28, "bottom": 4, "containLabel": true},
            "legend": {"top": 0, "right": 0, "itemWidth": 12, "itemHeight": 2, "icon": "rect", "textStyle": {"fontSize": 11.5}},
            "tooltip": {"trigger": "axis", "lemi_format": "duration_ms", "axisPointer": {"type": "line", "lineStyle": {"width": 1}}},
            "xAxis": {"type": "category", "boundaryGap": false, "data": cats, "axisTick": {"show": false}, "axisLabel": {"fontSize": 11}},
            "yAxis": {"type": "value", "min": 0, "splitNumber": 3, "lemi_format": "duration_ms", "axisLabel": {"fontSize": 11}},
            "series": [
                {"name": tr("health.avgLatency"), "type": "line", "showSymbol": true, "symbol": "circle", "symbolSize": 4, "connectNulls": false,
                    "lineStyle": {"width": 2}, "data": avg},
                {"name": tr("health.p95"), "type": "line", "showSymbol": true, "symbol": "circle", "symbolSize": 3, "connectNulls": false,
                    "lineStyle": {"width": 1.5, "type": "dashed"}, "data": p95}
            ]
        }
    });
    (chart, any)
}

impl HealthPage {
    fn new(server: &str, ws: &str, conn: &str) -> Rc<Self> {
        let rank = kit::ws_rank(server, ws);
        // ---------- 左边：连接列表 ----------
        let side = util::vbox(0);
        side.add_css_class("lemi-sidebar");
        side.set_size_request(250, -1);
        let head = util::hbox(4);
        head.add_css_class("lemi-toolbar");
        let title = util::heading(&tr("health.title"));
        title.set_margin_start(6);
        util::ellipsize(&title);
        head.append(&title);
        head.append(&util::info_tip(&tr("health.intro")));
        head.append(&util::spacer());
        let refresh = util::icon_button("refresh", &tr("common.refresh"));
        head.append(&refresh);
        side.append(&head);
        let list = gtk::ListBox::new();
        list.add_css_class("navigation-sidebar");
        list.set_selection_mode(gtk::SelectionMode::Single);
        let lsw = gtk::ScrolledWindow::new();
        lsw.set_hscrollbar_policy(gtk::PolicyType::Never);
        lsw.set_child(Some(&list));
        lsw.set_vexpand(true);
        let list_stack = gtk::Stack::new();
        list_stack.set_vexpand(true);
        list_stack.add_named(&lsw, Some("list"));
        let lempty = util::muted(&tr("health.empty"));
        lempty.set_justify(gtk::Justification::Center);
        lempty.set_xalign(0.5);
        lempty.set_valign(gtk::Align::Start);
        lempty.set_margin_top(24);
        lempty.set_max_width_chars(24);
        list_stack.add_named(&lempty, Some("empty"));
        let lloading = util::spinner();
        lloading.set_valign(gtk::Align::Start);
        lloading.set_margin_top(24);
        list_stack.add_named(&lloading, Some("loading"));
        list_stack.set_visible_child_name("loading");
        side.append(&list_stack);

        // ---------- 右边：所选连接 ----------
        let body = util::vbox(18);
        body.set_margin_top(18);
        body.set_margin_bottom(28);
        body.set_margin_start(24);
        body.set_margin_end(24);
        // 标题行
        let hrow = util::hbox(8);
        let head_dot = Dot::new("unknown", 10);
        hrow.append(&head_dot.area);
        let head_name = util::label("");
        head_name.add_css_class("lemi-title");
        util::ellipsize(&head_name);
        hrow.append(&head_name);
        let head_badge = util::badge("", "");
        hrow.append(&head_badge);
        hrow.append(&util::spacer());
        let check_spin = gtk::Spinner::new();
        check_spin.set_visible(false);
        hrow.append(&check_spin);
        let settings_btn = util::button(Some("settings"), &tr("health.config"));
        hrow.append(&settings_btn);
        let check_btn = util::button(Some("pulse"), &tr("health.checkNow"));
        check_btn.set_visible(rank >= role_rank("member"));
        hrow.append(&check_btn);
        let top = util::vbox(6);
        top.append(&hrow);
        let facts = util::hbox(16);
        top.append(&facts);
        body.append(&top);

        // 时间线：指标、色块、图例
        let tsec = util::vbox(10);
        let thead = kit::card_head(&tr("health.timeline"), "");
        let range = util::Segmented::new(&[("day", &tr("health.range.day")), ("7d", &tr("health.range.7d")), ("30d", &tr("health.range.30d"))], "day");
        thead.append(&range.widget);
        tsec.append(&thead);
        let tiles_row = gtk::Box::new(gtk::Orientation::Horizontal, 8);
        tiles_row.set_homogeneous(true);
        let mut tiles = Vec::new();
        for k in ["health.uptime", "health.checks", "health.failures", "health.avgLatency", "health.p95"] {
            let (b, v) = kit::stat_tile(&tr(k));
            tiles_row.append(&b);
            tiles.push(v);
        }
        tsec.append(&tiles_row);
        let timeline = Timeline::new();
        tsec.append(&timeline.root);
        body.append(&tsec);

        // 延迟曲线
        let lsec = util::vbox(8);
        lsec.append(&kit::card_head(&tr("health.latencyChart"), ""));
        let chart = ChartBox::new(json!({"kind": "echarts", "option": {}}), 200);
        let chart_card = kit::card(0);
        chart_card.append(&chart.root);
        let chart_stack = gtk::Stack::new();
        chart_stack.set_vhomogeneous(false);
        chart_stack.add_named(&chart_card, Some("chart"));
        chart_stack.add_named(&kit::empty_card(&tr("health.noData")), Some("empty"));
        chart_stack.set_visible_child_name("empty");
        lsec.append(&chart_stack);
        body.append(&lsec);

        // 最近的检查
        let csec = util::vbox(8);
        let chead = kit::card_head(&tr("health.recent"), "");
        let only_failed = gtk::Switch::new();
        only_failed.set_valign(gtk::Align::Center);
        chead.append(&only_failed);
        chead.append(&util::label(&tr("health.onlyFailed")));
        csec.append(&chead);
        let (cframe, checks_list) = kit::framed_list(false);
        let checks_stack = gtk::Stack::new();
        checks_stack.set_vhomogeneous(false);
        checks_stack.add_named(&cframe, Some("list"));
        checks_stack.add_named(&kit::empty_card(&tr("health.noData")), Some("empty"));
        checks_stack.set_visible_child_name("empty");
        csec.append(&checks_stack);
        let more_btn = gtk::Button::with_label(&tr("health.loadMore"));
        more_btn.add_css_class("flat");
        more_btn.set_halign(gtk::Align::Center);
        more_btn.set_visible(false);
        csec.append(&more_btn);
        body.append(&csec);

        let dsw = gtk::ScrolledWindow::new();
        dsw.set_hscrollbar_policy(gtk::PolicyType::Never);
        dsw.set_child(Some(&body));
        dsw.set_vexpand(true);
        dsw.set_hexpand(true);
        let detail = gtk::Stack::new();
        detail.set_hexpand(true);
        let pick_box = util::vbox(10);
        pick_box.set_valign(gtk::Align::Center);
        pick_box.set_halign(gtk::Align::Center);
        let pick_icon = crate::core::icons::image("pulse", 28);
        pick_icon.add_css_class("lemi-muted");
        pick_box.append(&pick_icon);
        let pick = util::muted(&tr("health.pick"));
        pick.set_xalign(0.5);
        pick_box.append(&pick);
        detail.add_named(&pick_box, Some("pick"));
        detail.add_named(&dsw, Some("detail"));
        detail.set_visible_child_name("pick");

        let root = gtk::Paned::new(gtk::Orientation::Horizontal);
        root.set_start_child(Some(&side));
        root.set_end_child(Some(&detail));
        root.set_position(260);
        root.set_resize_start_child(false);
        root.set_shrink_start_child(false);
        root.set_shrink_end_child(true);
        root.set_vexpand(true);

        let page = Rc::new(HealthPage {
            root,
            server: server.to_string(),
            ws: ws.to_string(),
            ws_name: kit::ws_name(server, ws),
            rank,
            me: RefCell::new(Weak::new()),
            list: list.clone(),
            list_stack,
            items: RefCell::new(Vec::new()),
            rows: RefCell::new(Vec::new()),
            selected: RefCell::new(conn.to_string()),
            syncing: Cell::new(false),
            detail,
            pick,
            head_dot,
            head_name,
            head_badge,
            check_btn: check_btn.clone(),
            check_spin,
            facts,
            range: RefCell::new("day".into()),
            tiles,
            timeline,
            chart,
            chart_stack,
            checks_list,
            checks_stack,
            more_btn: more_btn.clone(),
            only_failed: only_failed.clone(),
            checks: RefCell::new(Vec::new()),
            cursor: RefCell::new(String::new()),
            tl: RefCell::new(Value::Null),
            cfg: RefCell::new(Value::Null),
            cfg_custom: Cell::new(false),
            seq: Cell::new(0),
            list_loaded: Cell::new(false),
            tl_loaded: Cell::new(false),
            checks_loaded: Cell::new(false),
            cfg_loaded: Cell::new(false),
            events: Cell::new(0),
            ev_sub: Cell::new(0),
            conns_sub: Cell::new(0),
            tl_timer: RefCell::new(None),
            list_timer: RefCell::new(None),
            tick: RefCell::new(None),
        });
        page.me.replace(Rc::downgrade(&page));

        // ---------- 交互 ----------
        {
            let w = Rc::downgrade(&page);
            list.connect_row_selected(move |_, row| {
                let (Some(me), Some(row)) = (w.upgrade(), row) else { return };
                if me.syncing.get() {
                    return;
                }
                let id = me.rows.borrow().iter().find(|r| r.row == *row).map(|r| r.id.clone());
                if let Some(id) = id {
                    if *me.selected.borrow() != id {
                        me.select(&id);
                    }
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            refresh.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    me.reload_all();
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            range.connect_changed(move |v| {
                if let Some(me) = w.upgrade() {
                    *me.range.borrow_mut() = v.to_string();
                    me.load_timeline();
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            only_failed.connect_active_notify(move |_| {
                if let Some(me) = w.upgrade() {
                    me.load_checks(true);
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            more_btn.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    me.load_checks(false);
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            check_btn.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    me.check_now();
                }
            });
        }
        {
            let w = Rc::downgrade(&page);
            settings_btn.connect_clicked(move |_| {
                if let Some(me) = w.upgrade() {
                    me.open_settings();
                }
            });
        }
        // 实时消息：每次检查的结果
        {
            let w = Rc::downgrade(&page);
            let server = server.to_string();
            let id = rpc().on("server.event", move |e| {
                if api::s(e, "server") != server || api::s(e, "t") != "health" {
                    return;
                }
                let Some(me) = w.upgrade() else { return };
                if let Some(d) = e.get("d") {
                    me.on_event(d);
                }
            });
            page.ev_sub.set(id);
        }
        // 连接增删改：重新读列表
        {
            let w = Rc::downgrade(&page);
            let id = ctx().on(Topic::Conns, move || {
                if let Some(me) = w.upgrade() {
                    me.schedule_list_reload();
                }
            });
            page.conns_sub.set(id);
        }
        // 深浅色变化：曲线按新颜色重画
        {
            let w = Rc::downgrade(&page);
            crate::app::theme::on_change(move || {
                let Some(me) = w.upgrade() else { return false };
                let tl = me.tl.borrow().clone();
                if !tl.is_null() {
                    me.chart.set_chart(latency_chart(&tl).0);
                }
                true
            });
        }
        // 相对时间每 30 秒刷新一次
        {
            let w = Rc::downgrade(&page);
            let id = glib::timeout_add_local(Duration::from_secs(30), move || match w.upgrade() {
                Some(me) => {
                    me.refresh_times();
                    glib::ControlFlow::Continue
                }
                None => glib::ControlFlow::Break,
            });
            page.tick.replace(Some(id));
        }
        page.load_list();
        page
    }

    fn item(&self, id: &str) -> Option<Value> {
        self.items.borrow().iter().find(|x| api::s(x, "connection_id") == id).cloned()
    }

    fn base(&self) -> String {
        format!("/workspaces/{}/health", api::enc(&self.ws))
    }

    fn conn_path(&self, id: &str, tail: &str) -> String {
        format!("{}/{}/{tail}", self.base(), api::enc(id))
    }

    /// 选中一个连接并加载它的详情。
    pub fn select(self: &Rc<Self>, id: &str) {
        *self.selected.borrow_mut() = id.to_string();
        self.sync_selection();
        self.load_detail();
        crate::app::refresh_tabs();
    }

    fn sync_selection(&self) {
        let sel = self.selected.borrow().clone();
        self.syncing.set(true);
        match self.rows.borrow().iter().find(|r| r.id == sel) {
            Some(r) => self.list.select_row(Some(&r.row)),
            None => self.list.unselect_all(),
        }
        self.syncing.set(false);
    }

    fn reload_all(self: &Rc<Self>) {
        self.load_list();
        if !self.selected.borrow().is_empty() {
            self.load_detail();
        }
    }

    fn schedule_list_reload(self: &Rc<Self>) {
        if let Some(id) = self.list_timer.borrow_mut().take() {
            id.remove();
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local_once(Duration::from_millis(400), move || {
            if let Some(me) = w.upgrade() {
                me.list_timer.borrow_mut().take();
                me.load_list();
            }
        });
        self.list_timer.replace(Some(id));
    }

    // ---------- 连接列表 ----------

    fn load_list(self: &Rc<Self>) {
        let w = Rc::downgrade(self);
        let (server, path) = (self.server.clone(), self.base());
        glib::spawn_future_local(async move {
            let r = api::get(&server, &path).await;
            let Some(me) = w.upgrade() else { return };
            match r {
                Ok(v) => {
                    *me.items.borrow_mut() = api::arr(&v, "connections").to_vec();
                    me.render_list();
                }
                Err(e) => {
                    if !me.list_loaded.get() {
                        me.list_stack.set_visible_child_name("empty");
                    }
                    util::toast_error(&e.text());
                }
            }
            me.list_loaded.set(true);
        });
    }

    fn render_list(self: &Rc<Self>) {
        // 连接没有增减时就地更新各行（不重建，滚动位置与选中不动）
        let same = {
            let rows = self.rows.borrow();
            let items = self.items.borrow();
            !rows.is_empty() && rows.len() == items.len() && rows.iter().zip(items.iter()).all(|(r, it)| r.id == api::s(it, "connection_id"))
        };
        if same {
            for it in self.items.borrow().iter() {
                if let Some(r) = self.rows.borrow().iter().find(|r| r.id == api::s(it, "connection_id")) {
                    r.dot.set(&status_of(it));
                    r.name.set_text(api::s(it, "name"));
                    r.sub.set_text(&sub_text(it));
                }
            }
            if self.seq.get() == 0 || self.detail.visible_child_name().as_deref() != Some("detail") {
                self.load_detail();
            } else {
                self.update_header();
            }
            return;
        }
        util::clear_box_list(&self.list);
        let mut rows = Vec::new();
        for it in self.items.borrow().iter() {
            let id = api::s(it, "connection_id").to_string();
            let bx = util::hbox(10);
            let dot = Dot::new(&status_of(it), 8);
            bx.append(&dot.area);
            let texts = util::vbox(1);
            texts.set_hexpand(true);
            let name = util::label(api::s(it, "name"));
            util::ellipsize(&name);
            texts.append(&name);
            let sub = util::muted_line(&sub_text(it));
            sub.add_css_class("lemi-small");
            texts.append(&sub);
            bx.append(&texts);
            if api::s(it, "env") == "prod" {
                bx.append(&util::badge(&tr("agent.prodTag"), "danger"));
            }
            let row = gtk::ListBoxRow::new();
            bx.set_margin_top(4);
            bx.set_margin_bottom(4);
            bx.set_margin_start(4);
            bx.set_margin_end(4);
            row.set_child(Some(&bx));
            row.set_tooltip_text(Some(api::s(it, "name")));
            self.list.append(&row);
            rows.push(ConnRow { id, row, dot, name, sub });
        }
        let empty = rows.is_empty();
        *self.rows.borrow_mut() = rows;
        self.list_stack.set_visible_child_name(if empty { "empty" } else { "list" });
        // 选中项：没有选过或已经不在列表里时选第一个
        let sel = self.selected.borrow().clone();
        let exists = self.items.borrow().iter().any(|x| api::s(x, "connection_id") == sel);
        if empty {
            self.pick.set_text(&tr("health.empty"));
            self.detail.set_visible_child_name("pick");
            self.selected.borrow_mut().clear();
            return;
        }
        if !exists {
            let first = api::s(&self.items.borrow()[0], "connection_id").to_string();
            self.select(&first);
            return;
        }
        self.sync_selection();
        // 第一次加载（或从空列表恢复）时加载详情
        if self.seq.get() == 0 || self.detail.visible_child_name().as_deref() != Some("detail") {
            self.load_detail();
        } else {
            self.update_header();
        }
    }

    fn update_row(&self, id: &str) {
        let Some(it) = self.item(id) else { return };
        if let Some(r) = self.rows.borrow().iter().find(|r| r.id == id) {
            r.dot.set(&status_of(&it));
            r.sub.set_text(&sub_text(&it));
        }
    }

    fn refresh_times(&self) {
        let ids: Vec<String> = self.rows.borrow().iter().map(|r| r.id.clone()).collect();
        for id in ids {
            self.update_row(&id);
        }
        self.update_header();
    }

    // ---------- 详情 ----------

    fn load_detail(self: &Rc<Self>) {
        let id = self.selected.borrow().clone();
        if id.is_empty() {
            self.detail.set_visible_child_name("pick");
            return;
        }
        self.seq.set(self.seq.get() + 1);
        self.tl_loaded.set(false);
        self.checks_loaded.set(false);
        self.cfg_loaded.set(false);
        self.tl.replace(Value::Null);
        self.cfg.replace(Value::Null);
        self.checks.borrow_mut().clear();
        self.cursor.borrow_mut().clear();
        self.timeline.clear();
        for t in &self.tiles {
            t.set_text("—");
        }
        self.render_checks();
        self.detail.set_visible_child_name("detail");
        self.update_header();
        self.load_timeline();
        self.load_checks(true);
        self.load_config();
    }

    fn update_header(&self) {
        let id = self.selected.borrow().clone();
        let Some(it) = self.item(&id) else { return };
        let st = status_of(&it);
        self.head_dot.set(&st);
        self.head_name.set_text(api::s(&it, "name"));
        self.head_name.set_tooltip_text(Some(api::s(&it, "name")));
        self.head_badge.set_text(&tr(&format!("health.status.{st}")));
        for k in ["success", "danger"] {
            self.head_badge.remove_css_class(k);
        }
        let bk = badge_kind(&st);
        if !bk.is_empty() {
            self.head_badge.add_css_class(bk);
        }
        util::clear_box(&self.facts);
        let at = api::i(&it, "last_check_at");
        let first = if at > 0 { trf!("health.lastCheck", t = kit::relative(at)) } else { tr("health.never") };
        let l = util::muted_line(&first);
        if at > 0 {
            l.set_tooltip_text(Some(&kit::datetime(at, true)));
        }
        self.facts.append(&l);
        if at > 0 && api::s(&it, "status") == "up" && st != "disabled" {
            self.facts.append(&util::muted_line(&format!("{} {} ms", tr("health.latency"), api::i(&it, "last_latency_ms"))));
        }
        if st != "disabled" {
            let iv = api::i(&it, "interval_sec");
            if iv > 0 {
                self.facts.append(&util::muted_line(&trf!("linux.health.every", n = iv)));
            }
        }
        let err = api::s(&it, "last_error");
        if !err.is_empty() {
            let e = util::label(err);
            util::ellipsize(&e);
            e.add_css_class("lemi-danger");
            e.set_hexpand(true);
            e.set_tooltip_text(Some(err));
            self.facts.append(&e);
        }
    }

    fn load_timeline(self: &Rc<Self>) {
        let id = self.selected.borrow().clone();
        if id.is_empty() {
            return;
        }
        let seq = self.seq.get();
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.conn_path(&id, "timeline");
        let range = self.range.borrow().clone();
        glib::spawn_future_local(async move {
            let tz = local_tz();
            let mut r = if tz.is_empty() { api::get_q(&server, &path, json!({"range": range})).await } else { api::get_q(&server, &path, json!({"range": range, "tz": tz})).await };
            // 服务器不认识本机的时区名时按服务器时区
            if !tz.is_empty() && matches!(&r, Err(e) if e.status == 400 || e.code == "bad_request") {
                r = api::get_q(&server, &path, json!({"range": range})).await;
            }
            let Some(me) = w.upgrade() else { return };
            if me.seq.get() != seq || *me.selected.borrow() != id || *me.range.borrow() != range {
                return;
            }
            match r {
                Ok(v) => me.apply_timeline(v),
                Err(e) => {
                    me.timeline.clear();
                    util::toast_error(&e.text());
                }
            }
            me.tl_loaded.set(true);
        });
    }

    fn apply_timeline(&self, v: Value) {
        let sum = v.get("summary").cloned().unwrap_or(Value::Null);
        let opt_i = |k: &str| sum.get(k).and_then(|x| x.as_i64().or_else(|| x.as_f64().map(|f| f as i64)));
        let vals = [
            kit::pct(sum.get("uptime").and_then(Value::as_f64)),
            api::i(&sum, "checks").to_string(),
            api::i(&sum, "failures").to_string(),
            kit::ms_text(opt_i("avg_latency_ms")),
            kit::ms_text(opt_i("p95_latency_ms")),
        ];
        for (t, s) in self.tiles.iter().zip(vals.iter()) {
            t.set_text(s);
        }
        if api::i(&sum, "failures") > 0 {
            self.tiles[2].add_css_class("lemi-danger");
        } else {
            self.tiles[2].remove_css_class("lemi-danger");
        }
        self.timeline.set(&v);
        let (chart, any) = latency_chart(&v);
        if any {
            self.chart.set_chart(chart);
            self.chart_stack.set_visible_child_name("chart");
        } else {
            self.chart_stack.set_visible_child_name("empty");
        }
        self.tl.replace(v);
    }

    fn schedule_timeline(self: &Rc<Self>) {
        if let Some(id) = self.tl_timer.borrow_mut().take() {
            id.remove();
        }
        let w = Rc::downgrade(self);
        let id = glib::timeout_add_local_once(Duration::from_millis(1500), move || {
            if let Some(me) = w.upgrade() {
                me.tl_timer.borrow_mut().take();
                me.load_timeline();
            }
        });
        self.tl_timer.replace(Some(id));
    }

    fn load_checks(self: &Rc<Self>, reset: bool) {
        let id = self.selected.borrow().clone();
        if id.is_empty() {
            return;
        }
        let seq = self.seq.get();
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.conn_path(&id, "checks");
        let mut q = json!({"limit": "30"});
        let failed = self.only_failed.is_active();
        if failed {
            q["failed"] = json!("1");
        }
        if !reset {
            let c = self.cursor.borrow().clone();
            if c.is_empty() {
                return;
            }
            q["cursor"] = json!(c);
        }
        self.more_btn.set_sensitive(false);
        glib::spawn_future_local(async move {
            let r = api::get_q(&server, &path, q).await;
            let Some(me) = w.upgrade() else { return };
            me.more_btn.set_sensitive(true);
            if me.seq.get() != seq || *me.selected.borrow() != id || me.only_failed.is_active() != failed {
                return;
            }
            match r {
                Ok(v) => {
                    let list = api::arr(&v, "checks").to_vec();
                    {
                        let mut cur = me.checks.borrow_mut();
                        if reset {
                            *cur = list;
                        } else {
                            cur.extend(list);
                        }
                    }
                    *me.cursor.borrow_mut() = crate::core::model::value_text(v.get("next_cursor").unwrap_or(&Value::Null));
                    me.render_checks();
                }
                Err(e) => util::toast_error(&e.text()),
            }
            me.checks_loaded.set(true);
        });
    }

    fn render_checks(&self) {
        util::clear_box_list(&self.checks_list);
        let list = self.checks.borrow();
        for c in list.iter() {
            let ok = api::b(c, "ok");
            let bx = util::hbox(10);
            let dot = Dot::new(if ok { "up" } else { "down" }, 8);
            bx.append(&dot.area);
            let when = util::label(&kit::datetime(api::i(c, "at"), true));
            when.add_css_class("lemi-muted");
            bx.append(&when);
            let lat = util::label(&if ok { format!("{} ms", api::i(c, "latency_ms")) } else { tr("health.fail") });
            lat.set_width_chars(8);
            if !ok {
                lat.add_css_class("lemi-danger");
            }
            bx.append(&lat);
            if api::b(c, "manual") {
                bx.append(&util::badge(&tr("health.manual"), ""));
            }
            let err = api::s(c, "error");
            if !err.is_empty() {
                let e = util::label(err);
                util::ellipsize(&e);
                e.add_css_class("lemi-danger");
                e.add_css_class("lemi-small");
                e.set_hexpand(true);
                e.set_tooltip_text(Some(err));
                bx.append(&e);
            }
            self.checks_list.append(&kit::list_row(&bx));
        }
        self.checks_stack.set_visible_child_name(if list.is_empty() { "empty" } else { "list" });
        self.more_btn.set_visible(!self.cursor.borrow().is_empty() && !list.is_empty());
    }

    fn load_config(self: &Rc<Self>) {
        let id = self.selected.borrow().clone();
        if id.is_empty() {
            return;
        }
        let seq = self.seq.get();
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.conn_path(&id, "config");
        glib::spawn_future_local(async move {
            let r = api::get(&server, &path).await;
            let Some(me) = w.upgrade() else { return };
            if me.seq.get() != seq || *me.selected.borrow() != id {
                return;
            }
            if let Ok(v) = r {
                me.cfg_custom.set(api::b(&v, "custom"));
                me.cfg.replace(v.get("config").cloned().unwrap_or(Value::Null));
            }
            me.cfg_loaded.set(true);
        });
    }

    /// 实时消息 health：更新列表与标题；是当前连接时把这次检查加到最近的检查里，稍后重读时间线。
    fn on_event(self: &Rc<Self>, d: &Value) {
        if api::s(d, "workspace_id") != self.ws {
            return;
        }
        let cid = api::s(d, "connection_id").to_string();
        let ok = api::b(d, "ok");
        let found = {
            let mut items = self.items.borrow_mut();
            match items.iter_mut().find(|x| api::s(x, "connection_id") == cid) {
                Some(it) => {
                    it["status"] = d.get("status").cloned().unwrap_or(Value::Null);
                    it["fails"] = d.get("fails").cloned().unwrap_or(json!(0));
                    it["last_check_at"] = d.get("at").cloned().unwrap_or(json!(0));
                    if ok {
                        it["last_latency_ms"] = d.get("latency_ms").cloned().unwrap_or(json!(0));
                        it["last_error"] = json!("");
                    } else {
                        it["last_error"] = d.get("error").cloned().unwrap_or(json!(""));
                    }
                    true
                }
                None => false,
            }
        };
        if !found {
            // 新连接：重读列表
            self.schedule_list_reload();
            return;
        }
        self.events.set(self.events.get() + 1);
        self.update_row(&cid);
        if *self.selected.borrow() != cid {
            return;
        }
        self.update_header();
        let at = api::i(d, "at");
        let dup = self.checks.borrow().iter().any(|c| api::i(c, "at") == at && api::b(c, "ok") == ok);
        if !dup && (!self.only_failed.is_active() || !ok) {
            let rec = json!({"id": at, "at": at, "ok": ok, "latency_ms": d.get("latency_ms").cloned().unwrap_or(json!(0)),
                "error": d.get("error").cloned().unwrap_or(json!("")), "status": d.get("status").cloned().unwrap_or(Value::Null),
                "manual": d.get("manual").cloned().unwrap_or(json!(false))});
            {
                let mut list = self.checks.borrow_mut();
                list.insert(0, rec);
                list.truncate(200);
            }
            self.render_checks();
        }
        self.schedule_timeline();
    }

    fn check_now(self: &Rc<Self>) {
        let id = self.selected.borrow().clone();
        if id.is_empty() {
            return;
        }
        self.check_btn.set_sensitive(false);
        self.check_spin.set_visible(true);
        self.check_spin.start();
        let w = Rc::downgrade(self);
        let server = self.server.clone();
        let path = self.conn_path(&id, "check");
        glib::spawn_future_local(async move {
            let r = api::post(&server, &path, json!({})).await;
            let Some(me) = w.upgrade() else { return };
            me.check_btn.set_sensitive(true);
            me.check_spin.stop();
            me.check_spin.set_visible(false);
            match r {
                Ok(_) => {
                    me.load_list();
                    me.load_checks(true);
                    me.load_timeline();
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    }

    /// 检查设置对话框：启用、间隔、超时、失败阈值、状态变化时通知的渠道。修改要空间管理员，其他人只读。
    pub fn open_settings(self: &Rc<Self>) {
        let id = self.selected.borrow().clone();
        let Some(it) = self.item(&id) else { return };
        let me = self.clone();
        glib::spawn_future_local(async move {
            let Some(_open) = kit::open_once(&SETTINGS_OPEN) else { return };
            // 配置还没读到时先读
            if me.cfg.borrow().is_null() {
                match api::get(&me.server, &me.conn_path(&id, "config")).await {
                    Ok(v) => {
                        me.cfg_custom.set(api::b(&v, "custom"));
                        me.cfg.replace(v.get("config").cloned().unwrap_or(Value::Null));
                    }
                    Err(e) => {
                        util::toast_error(&e.text());
                        return;
                    }
                }
            }
            me.settings_dialog(&id, api::s(&it, "name")).await;
        });
    }

    async fn settings_dialog(self: &Rc<Self>, id: &str, name: &str) {
        let admin = self.rank >= role_rank("admin");
        let cfg = self.cfg.borrow().clone();
        let parent = util::root_window(&self.root);
        let d = Dialog::new(parent.as_ref(), &format!("{} · {name}", tr("health.config")), 480);
        let en_row = util::hbox(10);
        let enabled = gtk::Switch::new();
        enabled.set_active(cfg.get("enabled").and_then(Value::as_bool).unwrap_or(true));
        enabled.set_valign(gtk::Align::Center);
        enabled.set_sensitive(admin);
        en_row.append(&enabled);
        en_row.append(&util::label(&tr("health.enabled")));
        en_row.append(&util::spacer());
        if !self.cfg_custom.get() {
            en_row.append(&util::badge(&tr("linux.health.defaults"), ""));
            en_row.append(&util::info_tip(&tr("health.defaultHint")));
        }
        d.content.append(&en_row);
        let g = util::FormGrid::new();
        let interval = gtk::SpinButton::with_range(10.0, 86400.0, 10.0);
        interval.set_value(api::i(&cfg, "interval_sec").max(10) as f64);
        let timeout = gtk::SpinButton::with_range(1.0, 120.0, 1.0);
        timeout.set_value(api::i(&cfg, "timeout_sec").clamp(1, 120) as f64);
        let threshold = gtk::SpinButton::with_range(1.0, 100.0, 1.0);
        threshold.set_value(api::i(&cfg, "fail_threshold").clamp(1, 100) as f64);
        for s in [&interval, &timeout, &threshold] {
            s.set_numeric(true);
            s.set_sensitive(admin);
            s.set_halign(gtk::Align::Start);
            s.set_width_chars(8);
        }
        let channels: Vec<String> = api::arr(&cfg, "channels").iter().filter_map(|v| v.as_str().map(String::from)).collect();
        let picker = ChannelPicker::new(&self.server, &self.ws, &channels, !admin);
        g.add(&tr("health.interval"), &tr("health.intervalHelp"), &interval);
        g.add(&tr("health.timeout"), &tr("health.timeoutHelp"), &timeout);
        g.add(&tr("health.threshold"), "", &threshold);
        g.add(&tr("health.channels"), "", &picker.root);
        // FormGrid 让控件横向撑满：数字框保持紧凑
        for s in [&interval, &timeout, &threshold] {
            s.set_hexpand(false);
        }
        d.content.append(&g.grid);
        let (rb, ric, rl) = kit::result_line();
        d.content.append(&rb);
        if admin {
            d.add_button(&tr("common.cancel"), "cancel", "");
            let save = d.add_button(&tr("common.save"), "save", "primary");
            d.set_default(&save);
        } else {
            let close = d.add_button(&tr("common.close"), "cancel", "");
            d.set_default(&close);
        }
        loop {
            match d.run().await.as_deref() {
                Some("save") => {
                    let body = json!({
                        "enabled": enabled.is_active(),
                        "interval_sec": interval.value_as_int(),
                        "timeout_sec": timeout.value_as_int(),
                        "fail_threshold": threshold.value_as_int(),
                        "channels": picker.selected(),
                    });
                    match api::put(&self.server, &self.conn_path(id, "config"), body).await {
                        Ok(v) => {
                            self.cfg_custom.set(true);
                            self.cfg.replace(v.get("config").cloned().unwrap_or(Value::Null));
                            util::toast_ok(&tr("common.saved"));
                            // 关闭检查后对象树不再显示状态点（同网页版）；打开后等下一次检查的结果
                            if !enabled.is_active() {
                                ctx().remove_health(&self.server, id);
                            }
                            self.load_list();
                            break;
                        }
                        Err(e) => kit::show_result(&rb, &ric, &rl, false, &e.text()),
                    }
                }
                _ => break,
            }
        }
        d.close();
    }

    /// 自测：列表、时间线、检查记录、配置都读到了。
    pub fn is_ready(&self) -> bool {
        self.list_loaded.get() && (self.selected.borrow().is_empty() || (self.tl_loaded.get() && self.checks_loaded.get() && self.cfg_loaded.get()))
    }
}

impl TabPage for HealthPage {
    fn widget(&self) -> gtk::Widget {
        self.root.clone().upcast()
    }
    fn kind(&self) -> &'static str {
        "health"
    }
    fn title(&self) -> String {
        if self.ws_name.is_empty() {
            tr("health.title")
        } else {
            format!("{} · {}", tr("health.title"), self.ws_name)
        }
    }
    fn icon(&self) -> &'static str {
        "pulse"
    }
    fn server(&self) -> String {
        self.server.clone()
    }
    fn on_activate(&self) {
        if let Some(me) = self.me.borrow().upgrade() {
            if me.list_loaded.get() {
                me.refresh_times();
            }
        }
    }
    fn on_close(&self) {
        rpc().off(self.ev_sub.get());
        ctx().off(self.conns_sub.get());
        for t in [&self.tl_timer, &self.list_timer, &self.tick] {
            if let Some(id) = t.borrow_mut().take() {
                id.remove();
            }
        }
    }
    fn shortcut(&self, name: &str) -> bool {
        if name == "refresh" {
            if let Some(me) = self.me.borrow().upgrade() {
                me.reload_all();
            }
            return true;
        }
        false
    }
    fn persist(&self) -> Value {
        json!({"kind": "health", "server": self.server, "ws": self.ws, "conn": *self.selected.borrow()})
    }
    fn read_state(&self, _max_rows: usize) -> Value {
        let sel = self.selected.borrow().clone();
        let items: Vec<Value> = self
            .items
            .borrow()
            .iter()
            .map(|it| json!({"connection_id": api::s(it, "connection_id"), "name": api::s(it, "name"), "status": status_of(it), "last_latency_ms": api::i(it, "last_latency_ms"), "last_error": api::s(it, "last_error")}))
            .collect();
        json!({"kind": "health", "title": self.title(), "workspace_id": self.ws, "selected": sel, "connections": items, "timeline": self.tl.borrow().get("summary").cloned().unwrap_or(Value::Null)})
    }
    fn as_any(&self) -> &dyn Any {
        self
    }
}

// ---------- 自测 ----------

fn err_text(e: crate::core::rpc::RpcError) -> String {
    selftest::err_text(e)
}

/// 造一个会失败的连接：本机 SQLite 文件，先检查两次（成功），再删掉文件检查三次（失败，判定下线）。
async fn offline_conn(rep: &mut Report, server: &str, ws: &str) -> Option<String> {
    let dir = std::env::temp_dir().join(format!("lemi-selftest-health-{}", std::process::id()));
    let _ = std::fs::create_dir_all(&dir);
    let path = dir.join("archive.sqlite");
    let _ = call("file.write_text", json!({"path": path, "text": ""})).await;
    let r = api::post(server, &format!("/workspaces/{}/connections", api::enc(ws)), json!({"name": "archive.sqlite", "driver": "sqlite", "params": {"file_mode": "local_path", "path": path}})).await;
    let id = match r {
        Ok(v) => api::s(v.get("connection").unwrap_or(&v), "id").to_string(),
        Err(e) => {
            rep.check("health.offline_conn", Err(err_text(e)));
            let _ = std::fs::remove_dir_all(&dir);
            return None;
        }
    };
    let base = format!("/workspaces/{}/health/{}", api::enc(ws), api::enc(&id));
    let _ = api::put(server, &format!("{base}/config"), json!({"enabled": true, "interval_sec": 600, "timeout_sec": 5, "fail_threshold": 2, "channels": []})).await;
    let mut seq = Vec::new();
    for _ in 0..2 {
        if let Ok(v) = api::post(server, &format!("{base}/check"), json!({})).await {
            seq.push(api::b(&v, "ok"));
        }
    }
    let _ = std::fs::remove_dir_all(&dir);
    let mut last = Value::Null;
    for _ in 0..3 {
        if let Ok(v) = api::post(server, &format!("{base}/check"), json!({})).await {
            seq.push(api::b(&v, "ok"));
            last = v;
        }
    }
    let want = [true, true, false, false, false];
    rep.check(
        "health.offline_conn",
        if seq == want && api::s(&last, "status") == "down" { Ok(format!("checks {seq:?}, status down: {}", api::s(&last, "error"))) } else { Err(format!("checks {seq:?}, last {last}")) },
    );
    Some(id)
}

pub async fn selftest(rep: &mut Report, env: &Env) {
    let server = env.server.clone();
    let ws = env.ws.clone();
    let cid = env.conn.id.clone();
    let base = format!("/workspaces/{}/health/{}", api::enc(&ws), api::enc(&cid));
    let win: gtk::Widget = env.main.window.clone().upcast();

    // 为示例库开启检查（间隔 30 秒、超时 5 秒、连续 3 次失败判定下线），再立即检查几次
    let r = api::put(&server, &format!("{base}/config"), json!({"enabled": true, "interval_sec": 30, "timeout_sec": 5, "fail_threshold": 3, "channels": []})).await;
    rep.check(
        "health.config",
        r.map_err(err_text).and_then(|v| {
            if api::b(&v, "custom") && api::i(v.get("config").unwrap_or(&Value::Null), "interval_sec") == 30 {
                Ok("interval 30s, custom".into())
            } else {
                Err(v.to_string())
            }
        }),
    );
    let mut oks = 0;
    let mut lat = Vec::new();
    let mut errs = Vec::new();
    for _ in 0..6 {
        match api::post(&server, &format!("{base}/check"), json!({})).await {
            Ok(v) => {
                if api::b(&v, "ok") {
                    oks += 1;
                }
                lat.push(api::i(&v, "latency_ms"));
            }
            Err(e) => errs.push(err_text(e)),
        }
        glib::timeout_future(Duration::from_millis(120)).await;
    }
    rep.check("health.check", if oks == 6 { Ok(format!("6 checks ok, latency {lat:?} ms")) } else { Err(format!("{oks}/6 ok {errs:?}")) });

    let offline = offline_conn(rep, &server, &ws).await;

    // 标签：选中示例库
    open_view(&server, &ws, Some(&cid));
    let Some(page) = find_page(&server, &ws) else {
        rep.shot("health-view", &env.main.window, Some("health tab did not open".into())).await;
        return;
    };
    let p2 = page.clone();
    let ready = selftest::wait_until(15, move || p2.is_ready()).await;
    selftest::settle(&win, 1800).await;
    let tl_n = page.timeline.len();
    let err = if !ready {
        Some("health view did not finish loading".to_string())
    } else if tl_n != 24 {
        Some(format!("timeline has {tl_n} buckets, expected 24"))
    } else if page.checks.borrow().len() < 6 {
        Some(format!("only {} checks listed", page.checks.borrow().len()))
    } else {
        None
    };
    rep.shot("health-view", &env.main.window, err).await;
    // 色块的悬停提示：时段、可用率、检查与失败次数、延迟
    let tip = page.timeline.first_tip().unwrap_or_default();
    rep.check("health.timeline_tip", if tip.contains("100.00%") && tip.contains(&tr("health.avgLatency")) { Ok(tip.replace('\n', " / ")) } else { Err(format!("unexpected tooltip: {tip:?}")) });

    // 时间线按本机时区（core.hello 的 timezone）切分：服务端回显的 tz 应与它相同
    let hello_tz = local_tz();
    let tl_tz = api::s(&page.tl.borrow(), "tz").to_string();
    rep.check("health.timezone", if !hello_tz.is_empty() && tl_tz == hello_tz { Ok(tl_tz.clone()) } else { Err(format!("hello {hello_tz:?}, timeline {tl_tz:?}")) });

    // 实时消息：再检查一次，页面应收到 health 消息并更新
    let before = page.events.get();
    let _ = api::post(&server, &format!("{base}/check"), json!({})).await;
    let p2 = page.clone();
    let got = selftest::wait_until(8, move || p2.events.get() > before).await;
    rep.check("health.realtime", if got { Ok(format!("{} events", page.events.get() - before)) } else { Err("no health event reached the page".into()) });

    // 会失败的连接：下线、部分失败的色块与最近的错误
    if let Some(oid) = &offline {
        page.load_list();
        let p2 = page.clone();
        let o2 = oid.clone();
        selftest::wait_until(8, move || p2.item(&o2).is_some()).await;
        page.select(oid);
        let p2 = page.clone();
        selftest::wait_until(10, move || p2.is_ready()).await;
        selftest::settle(&win, 1500).await;
        let st = page.item(oid).map(|it| status_of(&it)).unwrap_or_default();
        rep.shot("health-view-down", &env.main.window, if st == "down" { None } else { Some(format!("status {st}, expected down")) }).await;
    }

    // 检查设置对话框
    page.select(&cid);
    let p2 = page.clone();
    selftest::wait_until(10, move || p2.is_ready()).await;
    page.open_settings();
    let title = format!("{} · {}", tr("health.config"), env.conn.name);
    let t2 = title.clone();
    if selftest::wait_until(8, move || selftest::window_titled(&t2).is_some()).await {
        if let Some(d) = selftest::window_titled(&title) {
            selftest::settle(d.upcast_ref(), 900).await;
            rep.shot("health-settings", &d, None).await;
            d.close();
        }
    } else {
        rep.shot("health-settings", &env.main.window, Some("settings dialog did not open".into())).await;
    }
    selftest::settle(&win, 300).await;

    // 延迟曲线的悬停：停在有数据的时段（核心按坐标轴给提示分段 axis_tips，外壳画指示线与提示），值按毫秒格式化
    let p2 = page.clone();
    selftest::wait_until(5, move || p2.chart.view.scene().map(|s| !s.axis_tips.is_empty()).unwrap_or(false)).await;
    let idx = page.tl.borrow().get("buckets").and_then(Value::as_array).and_then(|b| b.iter().position(|x| x.get("avg_latency_ms").map(|v| !v.is_null()).unwrap_or(false)));
    let hover = match (idx, page.chart.view.scene()) {
        (Some(i), Some(sc)) if i < sc.axis_tips.len() => {
            page.chart.view.hover_axis_segment(i);
            let tip = sc.tips.get(sc.axis_tips[i].tip).cloned().unwrap_or(Value::Null);
            let rows: Vec<String> = api::arr(&tip, "rows").iter().map(|r| format!("{} {}", api::s(r, "label"), api::s(r, "value"))).collect();
            if rows.len() == 2 && rows.iter().all(|r| r.ends_with(" ms") || r.ends_with(" s")) {
                Ok(format!("{} · {}", api::s(&tip, "title"), rows.join(" · ")))
            } else {
                Err(format!("unexpected tooltip: {tip}"))
            }
        }
        (i, sc) => Err(format!("no axis tips (bucket {i:?}, segments {})", sc.map(|s| s.axis_tips.len()).unwrap_or(0))),
    };
    let hover_ok = hover.is_ok();
    rep.check("health.latency_tip", hover);
    selftest::settle(&win, 500).await;
    rep.shot("health-latency-hover", &env.main.window, if hover_ok { None } else { Some("latency chart has no axis tooltip".into()) }).await;

    // 清理：删掉会失败的连接（不影响后面各模块的截图）
    if let Some(oid) = offline {
        let r = api::del(&server, &format!("/connections/{}", api::enc(&oid))).await;
        rep.check("health.cleanup", r.map(|_| "offline connection removed".to_string()).map_err(err_text));
        page.load_list();
        selftest::settle(&win, 600).await;
    }
}
