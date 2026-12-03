//! 实例管理 → 系统设置（网页版 AdminSystemPage.vue + 管理员「关于」页的服务器信息）：
//! 服务器信息；安全策略（开关与会话、审计保留）；连接目标网络策略（允许 / 拒绝的网段）；查询与 AI 限制。
//! 保存需要二次验证；保存后重新取 bootstrap（报告公开链接等开关立即生效）。

use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::common::{self, Group};
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::tr;
use crate::features::settings::{current, with_reauth};
use crate::widgets::util;

const TOGGLES: [&str; 5] = ["require_member_totp", "users_can_create_workspace", "allow_public_share", "allow_ai_full_access", "allow_private_egress"];
const SECURITY_NUMS: [&str; 3] = ["session_idle_hours", "session_max_days", "audit_retention_days"];
const LIMIT_NUMS: [&str; 5] = ["query_timeout_sec", "max_result_rows", "agent_timeout_sec", "agent_max_steps", "agent_preview_rows"];

pub fn page() -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, _, _)) = current() else { return root.upcast() };
    root.append(&common::header(&tr("settings.system"), "", &[]));
    let info = util::vbox(0);
    root.append(&info);
    let body = util::vbox(0);
    body.append(&util::spinner());
    root.append(&body);
    {
        let (server, info) = (server.clone(), info.clone());
        glib::spawn_future_local(async move {
            if let Ok(v) = api::get(&server, "/admin/system").await {
                server_info(&info, &v);
            }
        });
    }
    glib::spawn_future_local(async move {
        let r = api::get(&server, "/admin/settings").await;
        util::clear_box(&body);
        match r {
            Ok(v) => form(&body, &server, v),
            Err(e) => body.append(&util::message_box("error", &e.text())),
        }
    });
    root.upcast()
}

fn server_info(bx: &gtk::Box, v: &Value) {
    let g = Group::new();
    let mono = |s: String| {
        let l = util::label(&s);
        l.add_css_class("lemi-mono");
        l.set_selectable(true);
        util::ellipsize(&l);
        l.set_max_width_chars(48);
        l
    };
    g.row(&tr("settings.version"), "", &mono(format!("{} {}", api::s(v, "version"), api::s(v, "commit")).trim().to_string()));
    let mut plat = format!("{}/{} · {}", api::s(v, "os"), api::s(v, "arch"), api::s(v, "go"));
    if api::b(v, "in_docker") {
        plat.push_str(" · Docker");
    }
    g.row(&tr("settings.platform"), "", &mono(plat));
    g.row(&tr("settings.started"), "", &util::label(&util::format_time(api::i(v, "started_at"))));
    g.row(&tr("settings.dataDir"), "", &mono(api::s(v, "data_dir").to_string()));
    let listen = format!("{}{}", api::s(v, "listen"), if api::s(v, "tls").is_empty() { String::new() } else { format!(" · TLS {}", api::s(v, "tls")) });
    g.row(&tr("settings.listen"), "", &mono(listen));
    g.row(&tr("settings.memory"), "", &util::label(&format!("{} MB · {} goroutines", api::i(v, "heap_mb"), api::i(v, "goroutines"))));
    bx.append(&util::heading(&tr("linux.admin.serverInfo")));
    g.root.set_margin_top(6);
    bx.append(&g.root);
}

/// 网段列表（每行一个 CIDR），空时显示示例。
fn cidr_area(list: &Value, example: &str) -> (gtk::Overlay, gtk::TextView) {
    let text = list.as_array().map(|a| a.iter().filter_map(Value::as_str).collect::<Vec<_>>().join("\n")).unwrap_or_default();
    let (sw, tv) = util::text_area(&text, true, 4);
    sw.set_min_content_height(96);
    sw.set_hexpand(true);
    (common::with_placeholder(&sw, &tv, example, true), tv)
}

fn form(body: &gtk::Box, server: &str, s: Value) {
    let state = Rc::new(std::cell::RefCell::new(s.clone()));
    // 安全策略
    body.append(&util::heading(&tr("settings.securityPolicy")));
    let sec = Group::new();
    sec.root.set_margin_top(6);
    let mut switches = Vec::new();
    for k in TOGGLES {
        let sw = gtk::Switch::new();
        sw.set_active(api::b(&s, k));
        sec.row(&tr(&format!("settings.sys.{k}")), &tr(&format!("settings.sysHelp.{k}")), &sw);
        switches.push((k, sw));
    }
    let mut spins = Vec::new();
    for k in SECURITY_NUMS {
        let sp = common::spin(api::i(&s, k) as f64, 0.0, 100_000.0);
        sec.row(&tr(&format!("settings.sys.{k}")), "", &sp);
        spins.push((k, sp));
    }
    body.append(&sec.root);

    // 网络策略
    let nh = util::hbox(4);
    nh.append(&util::heading(&tr("settings.networkPolicy")));
    nh.append(&util::info_tip(&tr("settings.networkPolicyHint")));
    body.append(&nh);
    let net = gtk::Grid::new();
    net.set_column_spacing(12);
    net.set_row_spacing(4);
    net.set_column_homogeneous(true);
    net.set_margin_top(6);
    net.set_margin_bottom(18);
    let (allow_sw, allow) = cidr_area(s.get("conn_allow").unwrap_or(&Value::Null), "10.0.0.0/8\n192.168.0.0/16");
    let (deny_sw, deny) = cidr_area(s.get("conn_deny").unwrap_or(&Value::Null), "127.0.0.0/8");
    let al = util::label_with_tip(&tr("settings.connAllow"), "");
    let dl = util::label_with_tip(&tr("settings.connDeny"), "");
    net.attach(&al, 0, 0, 1, 1);
    net.attach(&dl, 1, 0, 1, 1);
    net.attach(&allow_sw, 0, 1, 1, 1);
    net.attach(&deny_sw, 1, 1, 1, 1);
    body.append(&net);

    // 查询与 AI 限制
    body.append(&util::heading(&tr("settings.queryLimits")));
    let lim = Group::new();
    lim.root.set_margin_top(6);
    for k in LIMIT_NUMS {
        let sp = common::spin(api::i(&s, k) as f64, 0.0, 100_000_000.0);
        lim.row(&tr(&format!("settings.sys.{k}")), "", &sp);
        spins.push((k, sp));
    }
    body.append(&lim.root);

    let save = util::primary(&tr("common.save"));
    save.set_halign(gtk::Align::Start);
    body.append(&save);
    let server = server.to_string();
    save.connect_clicked(move |b| {
        let mut v = state.borrow().clone();
        for (k, sw) in &switches {
            v[*k] = json!(sw.is_active());
        }
        for (k, sp) in &spins {
            v[*k] = json!(sp.value() as i64);
        }
        let split = |tv: &gtk::TextView| -> Vec<String> { util::text_of(tv).split_whitespace().map(String::from).collect() };
        v["conn_allow"] = json!(split(&allow));
        v["conn_deny"] = json!(split(&deny));
        let (server, state, b) = (server.clone(), state.clone(), b.clone());
        glib::spawn_future_local(async move {
            b.set_sensitive(false);
            let s2 = server.clone();
            let r = with_reauth(&server, || {
                let (s, body) = (s2.clone(), v.clone());
                async move { api::put(&s, "/admin/settings", body).await }
            })
            .await;
            b.set_sensitive(true);
            match r {
                Ok(nv) => {
                    state.replace(nv);
                    let _ = ctx().reload_servers().await;
                    util::toast_ok(&tr("common.saved"));
                }
                Err(e) => util::toast_error(&e.text()),
            }
        });
    });
}
