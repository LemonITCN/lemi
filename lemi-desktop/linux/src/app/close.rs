//! 关闭窗口的行为（§9.5）：设置项 `close_action` = quit（退出 Lemi）或 tray（最小化到系统托盘）。
//! 没开对外服务时默认退出；开着对外服务且还没选过时，第一次关窗询问（可记住选择）。
//! 桌面不支持托盘（会话总线上没有 org.kde.StatusNotifierWatcher）时托盘选项不可选并说明原因。
//! 退出前若有未提交的表格改动、控制台未提交事务、正在运行的智能体等，先列出并确认。

use std::rc::Rc;

use gtk::glib;
use gtk::prelude::*;
use serde_json::json;

use super::{tray, uistate, MainWindow};
use crate::core::ctx::ctx;
use crate::core::tr;
use crate::trf;
use crate::widgets::dialogs::Dialog;
use crate::widgets::util;

pub fn on_close_request(m: &Rc<MainWindow>) -> glib::Propagation {
    let action = ctx().setting_str("close_action", "");
    let service_on = ctx().service_enabled();
    let tray_ok = tray::available();
    let asked = uistate::load().close_asked;
    if service_on && !asked {
        let m = m.clone();
        glib::spawn_future_local(async move { ask(&m, tray_ok).await });
        return glib::Propagation::Stop;
    }
    if action == "tray" && tray_ok {
        m.window.set_visible(false);
        tray::refresh();
        return glib::Propagation::Stop;
    }
    quit(m);
    glib::Propagation::Stop
}

/// 第一次在开着对外服务时关窗：询问退出还是留在托盘。
async fn ask(m: &Rc<MainWindow>, tray_ok: bool) {
    let d = Dialog::new(Some(m.window.upcast_ref()), &tr("settings.close.ask_title"), 440);
    let l = util::label(&tr("settings.close.ask_message"));
    l.set_wrap(true);
    d.content.append(&l);
    let quit_r = gtk::CheckButton::with_label(&tr("settings.close.quit"));
    let tray_r = gtk::CheckButton::with_label(&tr("settings.close.tray"));
    tray_r.set_group(Some(&quit_r));
    if tray_ok {
        tray_r.set_active(true);
    } else {
        quit_r.set_active(true);
        tray_r.set_sensitive(false);
    }
    d.content.append(&quit_r);
    if tray_ok {
        d.content.append(&tray_r);
    } else {
        // 托盘不可用：原因放进「i」
        let row = util::hbox(4);
        row.append(&tray_r);
        row.append(&util::info_tip(&tr("settings.close.tray_unsupported")));
        d.content.append(&row);
    }
    let remember = gtk::CheckButton::with_label(&tr("settings.close.remember"));
    remember.set_margin_top(6);
    d.content.append(&remember);
    d.add_button(&tr("common.cancel"), "cancel", "");
    let ok = d.add_button(&tr("common.ok"), "ok", "primary");
    d.set_default(&ok);
    let r = d.run().await;
    let to_tray = tray_r.is_active();
    let rem = remember.is_active();
    d.close();
    if r.as_deref() != Some("ok") {
        return;
    }
    if rem {
        let mut st = uistate::load();
        st.close_asked = true;
        uistate::save(&st);
        ctx().update_settings(json!({"close_action": if to_tray { "tray" } else { "quit" }}));
    }
    if to_tray {
        m.window.set_visible(false);
        tray::refresh();
    } else {
        quit(m);
    }
}

/// 退出：先确认未完成的工作（未提交的表格修改、控制台事务、运行中的任务、对外服务），然后正常关闭核心。
pub fn quit(m: &Rc<MainWindow>) {
    let m = m.clone();
    glib::spawn_future_local(async move {
        if confirm_quit(&m).await {
            quit_now(&m);
        }
    });
}

/// 退出前的确认（在线升级「安装并重启」之前也用它）：有未完成的工作或对外服务开着时询问，返回是否继续退出。
pub async fn confirm_quit(m: &Rc<MainWindow>) -> bool {
    let mut edits = 0;
    let mut tx = 0;
    let mut tasks = 0;
    let mut names: Vec<String> = Vec::new();
    for t in m.workbench.tabs() {
        let busy = t.page.busy_reason();
        if t.page.dirty() {
            edits += 1;
            names.push(t.page.title());
        } else if busy.is_some() {
            if t.page.kind() == "console" && busy.as_deref() == Some(tr("console.inTx").as_str()) {
                tx += 1;
            } else {
                tasks += 1;
            }
            names.push(t.page.title());
        }
    }
    if m.ai.is_running() {
        tasks += 1;
    }
    let mut items: Vec<String> = Vec::new();
    if edits > 0 {
        items.push(trf!("client.quit.pending_edits", n = edits));
    }
    if tx > 0 {
        items.push(trf!("client.quit.open_tx", n = tx));
    }
    if tasks > 0 {
        items.push(trf!("client.quit.running_tasks", n = tasks));
    }
    let service = ctx().service_enabled();
    let confirm = ctx().setting_bool("confirm_quit", true);
    if !items.is_empty() || (confirm && service) {
        let mut msg = items.iter().map(|i| format!("• {i}")).collect::<Vec<_>>().join("\n");
        if !names.is_empty() {
            msg.push_str(&format!("\n\n{}", names.join("、")));
        }
        if service {
            if !msg.is_empty() {
                msg.push_str("\n\n");
            }
            msg.push_str(&tr("client.quit.service_running"));
        }
        if !crate::widgets::dialogs::confirm(Some(m.window.upcast_ref()), &tr("client.quit.confirm_title"), &msg, &tr("client.quit.quit"), !items.is_empty()).await {
            return false;
        }
    }
    true
}

/// 不再询问，直接退出（确认已经做过，例如在线升级收到 action = quit）。
pub fn quit_now(m: &Rc<MainWindow>) {
    m.save_state();
    m.quitting.set(true);
    tray::shutdown();
    if let Some(app) = m.window.application() {
        app.quit();
    }
}
