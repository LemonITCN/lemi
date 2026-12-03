//! 我的账号 → MCP 与访问令牌（网页版 agent/settings/McpPage.vue 与 GrantLevels.vue，spec §17、§24.7）：
//! 接入外部智能体（端点地址与 Claude Code / Cursor / Codex / Claude Desktop 的配置片段，OAuth 或令牌两种写法，可复制）、
//! 个人访问令牌（新建时选空间与每个连接的档位，令牌只显示一次；吊销）、已授权的应用（吊销）。

use std::cell::RefCell;
use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Map, Value};

use super::common::{self, Table};
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::{icons, tr};
use crate::features::settings::{current, with_reauth};
use crate::trf;
use crate::widgets::dialogs::{self, Dialog};
use crate::widgets::util;

// ---------- 每个连接的档位（MCP 授权、访问令牌、定时任务共用） ----------

const ORDER: [&str; 4] = ["hidden", "read", "write_auto", "full"];

/// 授权里每个连接的档位选择：只能选不高于上限（`max_level`）的档位。
pub struct GrantLevels {
    pub root: gtk::Box,
    list: gtk::Box,
    rows: RefCell<Vec<(String, gtk::DropDown, Vec<(String, String)>)>>,
}

impl GrantLevels {
    pub fn new() -> Rc<Self> {
        let list = util::vbox(0);
        let sw = gtk::ScrolledWindow::new();
        sw.set_hscrollbar_policy(gtk::PolicyType::Never);
        sw.set_child(Some(&list));
        sw.set_max_content_height(240);
        sw.set_propagate_natural_height(true);
        let root = util::vbox(0);
        root.add_css_class("lemi-card");
        root.append(&sw);
        Rc::new(GrantLevels { root, list, rows: RefCell::new(Vec::new()) })
    }

    /// `choices` 为 `/me/mcp/choices` 的 connections；默认档位：上限是不可见的不可见，其余只读。
    pub fn set_choices(&self, choices: &[Value]) {
        util::clear_box(&self.list);
        let mut rows = Vec::new();
        for (i, c) in choices.iter().enumerate() {
            if i > 0 {
                self.list.append(&gtk::Separator::new(gtk::Orientation::Horizontal));
            }
            let row = util::hbox(8);
            row.set_margin_top(3);
            row.set_margin_bottom(3);
            let n = util::label(api::s(c, "name"));
            util::ellipsize(&n);
            row.append(&n);
            if api::s(c, "env") == "prod" {
                row.append(&util::badge(&tr("agent.prodTag"), "danger"));
            }
            row.append(&util::spacer());
            let max = api::s(c, "max_level");
            let top = ORDER.iter().position(|x| *x == max).unwrap_or(1);
            let opts: Vec<(String, String)> = ORDER[..=top].iter().map(|v| (v.to_string(), tr(&format!("agent.level.{v}")))).collect();
            let def = if max == "hidden" { "hidden" } else { "read" };
            let dd = util::dropdown(&opts, def);
            dd.set_size_request(170, -1);
            row.append(&dd);
            self.list.append(&row);
            rows.push((api::s(c, "id").to_string(), dd, opts));
        }
        if choices.is_empty() {
            let e = util::muted(&tr("agent.noVisibleConns"));
            e.set_margin_top(6);
            e.set_margin_bottom(6);
            self.list.append(&e);
        }
        self.rows.replace(rows);
    }

    /// `{连接 ID: 档位}`。
    pub fn levels(&self) -> Value {
        let mut m = Map::new();
        for (id, dd, opts) in self.rows.borrow().iter() {
            m.insert(id.clone(), json!(util::dropdown_value(dd, opts)));
        }
        Value::Object(m)
    }
}

// ---------- 页面 ----------

struct McpPage {
    server: String,
    cfg_box: gtk::Box,
    tokens_box: gtk::Box,
    grants_box: gtk::Box,
}

pub fn page() -> gtk::Widget {
    let root = util::vbox(8);
    let Some((server, _, _)) = current() else { return root.upcast() };
    root.append(&common::header(&tr("agent.settings.mcp"), "", &[]));
    let ch = util::hbox(4);
    ch.append(&util::heading(&tr("agent.mcp.connect")));
    ch.append(&util::info_tip(&format!("{}\n\n{}", tr("agent.mcp.connectDesc"), tr("agent.mcp.connectHint"))));
    ch.set_margin_bottom(6);
    root.append(&ch);
    let cfg_box = util::vbox(0);
    cfg_box.append(&util::spinner());
    cfg_box.set_margin_bottom(22);
    root.append(&cfg_box);
    let new_token = util::button(Some("plus"), &tr("agent.mcp.newToken"));
    let th = util::hbox(4);
    th.append(&util::heading(&tr("agent.mcp.tokens")));
    th.append(&util::info_tip(&tr("agent.mcp.tokensDesc")));
    th.append(&util::spacer());
    th.append(&new_token);
    root.append(&th);
    let tokens_box = util::vbox(0);
    tokens_box.set_margin_top(6);
    tokens_box.set_margin_bottom(22);
    root.append(&tokens_box);
    root.append(&util::heading(&tr("agent.mcp.grants")));
    let grants_box = util::vbox(0);
    grants_box.set_margin_top(6);
    root.append(&grants_box);
    let p = Rc::new(McpPage { server, cfg_box, tokens_box, grants_box });
    p.load();
    {
        let p = p.clone();
        new_token.connect_clicked(move |b| {
            let parent = util::root_window(b);
            let p = p.clone();
            glib::spawn_future_local(async move {
                if create_token(parent.as_ref(), &p.server).await {
                    p.load_lists();
                }
            });
        });
    }
    root.upcast()
}

impl McpPage {
    fn load(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let r = api::get(&me.server, "/me/mcp/config").await;
            util::clear_box(&me.cfg_box);
            match r {
                Ok(v) => me.cfg_box.append(&config_card(&v)),
                Err(e) => me.cfg_box.append(&util::message_box("error", &e.text())),
            }
        });
        self.load_lists();
    }

    fn load_lists(self: &Rc<Self>) {
        let me = self.clone();
        glib::spawn_future_local(async move {
            let tokens = api::get(&me.server, "/me/mcp/tokens").await;
            let grants = api::get(&me.server, "/me/mcp/grants").await;
            util::clear_box(&me.tokens_box);
            util::clear_box(&me.grants_box);
            match tokens {
                Ok(v) => me.tokens_box.append(&me.table("tokens", api::arr(&v, "tokens"))),
                Err(e) => me.tokens_box.append(&util::message_box("error", &e.text())),
            }
            match grants {
                Ok(v) => me.grants_box.append(&me.table("grants", api::arr(&v, "grants"))),
                Err(e) => me.grants_box.append(&util::message_box("error", &e.text())),
            }
        });
    }

    fn table(self: &Rc<Self>, kind: &str, items: &[Value]) -> gtk::Widget {
        let tokens = kind == "tokens";
        if items.is_empty() {
            let c = util::vbox(0);
            c.add_css_class("lemi-card");
            let e = util::muted(&tr(if tokens { "agent.mcp.noTokens" } else { "agent.mcp.noGrants" }));
            e.set_margin_top(8);
            e.set_margin_bottom(8);
            c.append(&e);
            return c.upcast();
        }
        let heads: Vec<String> = if tokens {
            vec![tr("common.name"), tr("agent.mcp.workspace"), tr("agent.mcp.scope"), tr("agent.mcp.expires"), tr("agent.mcp.lastUsed"), String::new()]
        } else {
            vec![tr("agent.mcp.app"), tr("agent.mcp.workspace"), tr("agent.mcp.scope"), tr("agent.mcp.authorizedAt"), tr("agent.mcp.lastUsed"), String::new()]
        };
        let refs: Vec<&str> = heads.iter().map(String::as_str).collect();
        let t = Table::new(&refs);
        for g in items {
            let name = if tokens { common::two_lines(api::s(g, "name"), api::s(g, "token_hint"), true) } else { common::two_lines(api::s(g, "name"), "", false) };
            let n = g.get("levels").and_then(Value::as_object).map(|m| m.values().filter(|l| l.as_str() != Some("hidden")).count()).unwrap_or(0);
            let scope = common::muted_cell(&trf!("agent.mcp.connsN", n = n));
            let ws = common::muted_cell(api::s(g, "workspace_name"));
            let third = if tokens {
                let exp = api::i(g, "expires_at");
                let l = util::label(&if exp > 0 { crate::features::reports::format_date(exp) } else { tr("agent.mcp.never") });
                if api::b(g, "expired") {
                    l.add_css_class("lemi-danger");
                } else {
                    l.add_css_class("lemi-muted");
                }
                l.upcast()
            } else {
                common::muted_cell(&crate::features::reports::format_date(api::i(g, "created_at")))
            };
            let last = api::i(g, "last_used_at");
            let used = common::muted_cell(&if last > 0 { crate::features::reports::format_relative(last) } else { "—".into() });
            let revoke = gtk::Button::with_label(&tr("agent.mcp.revoke"));
            revoke.add_css_class("flat");
            {
                let (me, g, kind) = (self.clone(), g.clone(), kind.to_string());
                revoke.connect_clicked(move |b| {
                    let parent = util::root_window(b);
                    let (me, g, kind) = (me.clone(), g.clone(), kind.clone());
                    glib::spawn_future_local(async move {
                        let title = if kind == "tokens" { tr("agent.mcp.revokeToken") } else { tr("agent.mcp.revokeGrant") };
                        if !dialogs::confirm(parent.as_ref(), &title, &trf!("agent.mcp.revokeConfirm", name = api::s(&g, "name")), &tr("agent.mcp.revoke"), true).await {
                            return;
                        }
                        match api::del(&me.server, &format!("/me/mcp/{kind}/{}", api::enc(api::s(&g, "id")))).await {
                            Ok(_) => me.load_lists(),
                            Err(e) => util::toast_error(&e.text()),
                        }
                    });
                });
            }
            t.add(&[name, ws, scope, third, used, revoke.upcast()]);
        }
        t.root.upcast()
    }
}

/// 端点地址 + 客户端配置片段（客户端 × OAuth / 访问令牌）。
fn config_card(cfg: &Value) -> gtk::Widget {
    let card = util::vbox(10);
    card.add_css_class("lemi-card");
    let url_row = util::hbox(6);
    url_row.append(&icons::image("plug", 16));
    let url = util::label(api::s(cfg, "url"));
    url.add_css_class("lemi-mono");
    url.set_selectable(true);
    url.set_hexpand(true);
    util::ellipsize(&url);
    url_row.append(&url);
    let cu = util::icon_button("copy", &tr("common.copy"));
    let u = api::s(cfg, "url").to_string();
    cu.connect_clicked(move |_| {
        util::copy_text(&u);
        util::toast_info(&tr("common.copied"));
    });
    url_row.append(&cu);
    card.append(&url_row);
    let clients: Vec<Value> = api::arr(cfg, "clients").to_vec();
    if clients.is_empty() {
        return card.upcast();
    }
    let copts: Vec<(String, String)> = clients.iter().map(|c| (api::s(c, "id").to_string(), api::s(c, "name").to_string())).collect();
    let crefs: Vec<(&str, &str)> = copts.iter().map(|(a, b)| (a.as_str(), b.as_str())).collect();
    let client_seg = util::Segmented::new(&crefs, &copts[0].0);
    let by_oauth = tr("agent.mcp.byOAuth");
    let by_token = tr("agent.mcp.byToken");
    let auth_seg = util::Segmented::new(&[("oauth", by_oauth.as_str()), ("token", by_token.as_str())], "oauth");
    let tabs = util::hbox(8);
    tabs.append(&client_seg.widget);
    tabs.append(&util::spacer());
    tabs.append(&auth_seg.widget);
    card.append(&tabs);
    // 片段：左边是配置文件位置（有的话）与内容，右上角复制
    let snip = util::hbox(6);
    snip.add_css_class("lemi-hintbox");
    let col = util::vbox(4);
    col.set_hexpand(true);
    let file = util::label("");
    file.add_css_class("lemi-muted");
    file.add_css_class("lemi-small");
    file.add_css_class("lemi-mono");
    util::ellipsize(&file);
    col.append(&file);
    let code = util::label("");
    code.add_css_class("lemi-mono");
    code.add_css_class("lemi-small");
    code.set_selectable(true);
    code.set_wrap(true);
    code.set_wrap_mode(gtk::pango::WrapMode::Char);
    code.set_max_width_chars(70);
    col.append(&code);
    snip.append(&col);
    let copy = util::icon_button("copy", &tr("common.copy"));
    copy.set_valign(gtk::Align::Start);
    snip.append(&copy);
    card.append(&snip);
    let current_text: Rc<RefCell<String>> = Rc::new(RefCell::new(String::new()));
    let update: Rc<dyn Fn()> = {
        let (clients, client_seg, auth_seg, file, code, current_text) = (clients.clone(), client_seg.clone(), auth_seg.clone(), file.clone(), code.clone(), current_text.clone());
        Rc::new(move || {
            let id = client_seg.value();
            let Some(c) = clients.iter().find(|c| api::s(c, "id") == id) else { return };
            let text = api::s(c, &auth_seg.value()).to_string();
            file.set_text(api::s(c, "file"));
            file.set_visible(!api::s(c, "file").is_empty());
            code.set_text(&text);
            current_text.replace(text);
        })
    };
    update();
    {
        let u = update.clone();
        client_seg.connect_changed(move |_| u());
        let u = update.clone();
        auth_seg.connect_changed(move |_| u());
    }
    copy.connect_clicked(move |_| {
        util::copy_text(&current_text.borrow());
        util::toast_info(&tr("common.copied"));
    });
    // 分段按钮要活得和页面一样久
    unsafe {
        card.set_data("lemi-mcp-segs", (client_seg, auth_seg));
    }
    card.upcast()
}

/// 新建访问令牌：名称、有效期、工作空间、每个连接的档位；创建要二次验证，令牌只显示一次。
async fn create_token(parent: Option<&gtk::Window>, server: &str) -> bool {
    let d = Dialog::new(parent, &tr("agent.mcp.newToken"), 540);
    let g = util::FormGrid::new();
    let name = util::entry("", &tr("agent.mcp.namePh"));
    g.add(&tr("common.name"), "", &name);
    let days: Vec<(String, String)> = [7, 30, 90, 365].iter().map(|n| (n.to_string(), trf!("agent.mcp.days", n = n))).chain(std::iter::once(("0".to_string(), tr("agent.mcp.never")))).collect();
    let exp = util::dropdown(&days, "90");
    exp.set_halign(gtk::Align::Start);
    g.add(&tr("agent.mcp.expires"), "", &exp);
    let wss: Vec<(String, String)> = ctx().server(server).map(|s| s.workspaces().into_iter().map(|w| (w.id, w.name)).collect()).unwrap_or_default();
    let cur_ws = current().map(|(_, w, _)| w).unwrap_or_default();
    let ws = util::dropdown(&wss, &cur_ws);
    g.add(&tr("agent.mcp.workspace"), "", &ws);
    d.content.append(&g.grid);
    let lh = util::hbox(4);
    lh.append(&util::label(&tr("agent.mcp.levels")));
    lh.append(&util::info_tip(&tr("agent.mcp.levelsHint")));
    lh.set_margin_top(4);
    d.content.append(&lh);
    let levels = GrantLevels::new();
    d.content.append(&levels.root);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok = d.add_button(&tr("common.create"), "ok", "primary");
    d.set_default(&ok);
    let load_choices = {
        let (levels, server, ws, wss) = (levels.clone(), server.to_string(), ws.clone(), wss.clone());
        move || {
            let id = util::dropdown_value(&ws, &wss);
            let (levels, server) = (levels.clone(), server.clone());
            glib::spawn_future_local(async move {
                match api::get_q(&server, "/me/mcp/choices", json!({"workspace": id})).await {
                    Ok(v) => levels.set_choices(api::arr(&v, "connections")),
                    Err(e) => util::toast_error(&e.text()),
                }
            });
        }
    };
    load_choices();
    ws.connect_selected_notify(move |_| load_choices());
    let update_ok = {
        let (ok, name) = (ok.clone(), name.clone());
        move || ok.set_sensitive(!name.text().trim().is_empty())
    };
    update_ok();
    name.connect_changed(move |_| update_ok());
    loop {
        if d.run().await.as_deref() != Some("ok") {
            d.close();
            return false;
        }
        let body = json!({"name": name.text().trim(), "workspace_id": util::dropdown_value(&ws, &wss), "levels": levels.levels(),
            "expires_days": util::dropdown_value(&exp, &days).parse::<i64>().unwrap_or(90)});
        ok.set_sensitive(false);
        let s2 = server.to_string();
        let r = with_reauth(server, || {
            let (s, b) = (s2.clone(), body.clone());
            async move { api::post(&s, "/me/mcp/tokens", b).await }
        })
        .await;
        ok.set_sensitive(true);
        match r {
            Ok(v) => {
                d.close();
                common::show_secret(parent, &tr("agent.mcp.tokenCreated"), &tr("agent.mcp.tokenOnce"), api::s(&v, "token"), false).await;
                return true;
            }
            Err(e) => util::toast_error(&e.text()),
        }
    }
}
