//! 备份模块的自测（ONLY=backup）：经真接口建本地目录存储目标、为示例库建计划，走对象树「立即备份」的同一入口运行一次，
//! 校验、下载（大小与记录一致）、还原到一个新建的空 SQLite 文件并核对行数；逐页截图（概览、计划、计划编辑、运行记录、
//! 备份详情、还原向导、还原记录、存储目标、存储目标编辑、设置里的存储目标与 mysqldump 工具）。
//! 只用容器里的临时目录，不连外网；结束时删掉建的目录。

use std::time::{Duration, Instant};

use gtk::glib;
use gtk::prelude::*;
use serde_json::{json, Value};

use super::{page, plans, restore, runs, targets, tools, Scope};
use crate::app::selftest::{err_text, find_all, settle, wait_until, window_titled, Env, Report};
use crate::core::api;
use crate::core::ctx::ctx;
use crate::core::rpc::call;
use crate::core::tr;

/// 轮询某次运行直到结束（最多 `secs` 秒）。
async fn wait_run(scope: &Scope, id: &str, secs: u64, field: &str, running: &str) -> Value {
    let end = Instant::now() + Duration::from_secs(secs);
    let path = scope.path(&format!("/runs/{}", api::enc(id)));
    loop {
        if let Ok(v) = api::get(&scope.server, &path).await {
            if api::s(&v, field) != running || Instant::now() > end {
                return v;
            }
        } else if Instant::now() > end {
            return Value::Null;
        }
        glib::timeout_future(Duration::from_millis(300)).await;
    }
}

/// 测试用 SFTP 服务的地址（开发时在宿主机上起容器 lemi-gtk-sftp，端口映射到 22022；没有时跳过）。
const SFTP_HOST: &str = "host.docker.internal";
const SFTP_PORT: u16 = 22022;
const SFTP_USER: &str = "lemi";
const SFTP_PASS: &str = "lemi-sftp-selftest";

/// SFTP 目标：首次测试连接要求确认主机指纹（409 sftp_host_key_unknown），确认后测试通过，保存后指纹随配置保存。
async fn sftp_check(rep: &mut Report, scope: &Scope) {
    use std::net::ToSocketAddrs;
    let reachable = (SFTP_HOST, SFTP_PORT)
        .to_socket_addrs()
        .ok()
        .and_then(|mut a| a.next())
        .map(|a| std::net::TcpStream::connect_timeout(&a, Duration::from_millis(800)).is_ok())
        .unwrap_or(false);
    if !reachable {
        rep.skip("backup-sftp-hostkey", &format!("no test SFTP server at {SFTP_HOST}:{SFTP_PORT}"));
        return;
    }
    // 测试服务在宿主机上（内网地址）：临时允许访问内网，测完恢复
    let sys = api::get(&scope.server, "/admin/settings").await.unwrap_or(Value::Null);
    let allowed = api::b(&sys, "allow_private_egress");
    if !allowed && sys.is_object() {
        let mut s2 = sys.clone();
        s2["allow_private_egress"] = json!(true);
        if let Err(e) = api::put(&scope.server, "/admin/settings", s2).await {
            rep.check("backup.sftp_host_key", Err(format!("allow_private_egress: {}", err_text(e))));
            return;
        }
    }
    let body = json!({"name": "SFTP 测试", "kind": "sftp", "config": {"host": SFTP_HOST, "port": SFTP_PORT, "username": SFTP_USER, "password": SFTP_PASS, "path": "/srv"}});
    let t = match api::post(&scope.server, &scope.path("/targets"), body).await {
        Ok(v) => v,
        Err(e) => {
            rep.check("backup.sftp_host_key", Err(err_text(e)));
            return;
        }
    };
    let tid = api::s(&t, "id").to_string();
    let ed = targets::open_editor(scope, Some(t), Vec::new(), std::rc::Rc::new(|_| {}));
    let e2 = ed.clone();
    wait_until(10, move || e2.has_form()).await;
    let first = ed.run_test().await;
    let fp = ed.pending_host_key().unwrap_or_default();
    settle(ed.d.window.upcast_ref(), 600).await;
    // 指纹确认在表单下面：滚到底再截图
    let adj = ed.scroller.vadjustment();
    adj.set_value(adj.upper() - adj.page_size());
    settle(ed.d.window.upcast_ref(), 400).await;
    rep.shot("backup-sftp-hostkey", &ed.d.window, None).await;
    let res = match first {
        Err(e) if e.code == "sftp_host_key_unknown" && fp.starts_with("SHA256:") => {
            ed.take_host_key(&fp);
            match ed.run_test().await {
                Ok(ms) => {
                    ed.do_save().await;
                    let saved = api::post(&scope.server, &scope.path(&format!("/targets/{}/test", api::enc(&tid))), json!({})).await;
                    match saved {
                        Ok(_) => Ok(format!("{fp} · {ms} ms · saved")),
                        Err(e) => Err(format!("saved target test: {}", err_text(e))),
                    }
                }
                Err(e) => Err(format!("after accepting: {}", err_text(e))),
            }
        }
        Err(e) => Err(format!("expected sftp_host_key_unknown, got {}", err_text(e))),
        Ok(_) => Err("first test should ask to confirm the host key".into()),
    };
    rep.check("backup.sftp_host_key", res);
    if ed.d.window.is_visible() {
        ed.d.window.close();
    }
    let _ = api::del(&scope.server, &scope.path(&format!("/targets/{}", api::enc(&tid)))).await;
    if !allowed && sys.is_object() {
        let _ = api::put(&scope.server, "/admin/settings", sys).await;
    }
}

pub async fn run(rep: &mut Report, env: &Env) {
    let scope = Scope::new(&env.server, &env.ws);
    let main: gtk::Widget = env.main.window.clone().upcast();
    let pid = std::process::id();
    let tmp = std::env::temp_dir();
    let bdir = tmp.join(format!("lemi-selftest-backups-{pid}"));
    let rdir = tmp.join(format!("lemi-selftest-restore-{pid}"));
    let ddir = tmp.join(format!("lemi-selftest-download-{pid}"));
    for d in [&bdir, &rdir, &ddir] {
        let _ = std::fs::create_dir_all(d);
    }

    // 百度网盘授权的二维码：核心 qr.encode 生成位图（边长 > 0，位图字节数 = ⌈边长² / 8⌉）
    {
        let r = call("qr.encode", json!({"text": "https://openapi.baidu.com/device"})).await;
        rep.check(
            "backup.qr",
            match r {
                Ok(q) => {
                    let size = api::i(&q, "size");
                    let bytes = glib::base64_decode(api::s(&q, "bits")).len() as i64;
                    if size > 0 && bytes == (size * size + 7) / 8 {
                        Ok(format!("{size}×{size}, {bytes} bytes"))
                    } else {
                        Err(format!("size {size}, bits {bytes} bytes"))
                    }
                }
                Err(e) => Err(err_text(e)),
            },
        );
    }

    // 存储目标：容器里的临时目录（本地目录类型要求绝对路径且目录已存在）
    let target = match api::post(&scope.server, &scope.path("/targets"), json!({"name": "本地备份目录", "kind": "local", "config": {"path": bdir}})).await {
        Ok(v) => {
            rep.check("backup.target_create", Ok(format!("{} {}", api::s(&v, "kind"), bdir.display())));
            v
        }
        Err(e) => {
            rep.check("backup.target_create", Err(err_text(e)));
            return;
        }
    };
    let tid = api::s(&target, "id").to_string();

    // 还原演练用的空 SQLite 文件连接（本机文件，§5.3），标成生产环境：还原到它要多输入一次连接名
    let rpath = rdir.join("restore-drill.sqlite");
    let _ = call("file.write_text", json!({"path": rpath, "text": ""})).await;
    let rconn = match api::post(&scope.server, &format!("/workspaces/{}/connections", api::enc(&scope.ws)), json!({"name": "还原演练库", "driver": "sqlite", "env": "prod", "params": {"file_mode": "local_path", "path": rpath}})).await {
        Ok(v) => v.get("connection").cloned().unwrap_or(v),
        Err(e) => {
            rep.check("backup.restore_conn", Err(err_text(e)));
            Value::Null
        }
    };
    let rconn_id = api::s(&rconn, "id").to_string();
    let _ = ctx().load_conns(&scope.server, &scope.ws).await;
    env.main.sidebar.explorer.reload_workspace(&scope.server, &scope.ws);

    // 计划：示例库每天文件快照；演练库每周加密的 SQL 导出（不运行，列表里展示不同的配置）
    let tz = super::schedule::default_timezone();
    let plan_body = json!({
        "connection_id": env.conn.id, "name": "示例库每日快照", "enabled": true, "method": "sqlite_file", "databases": [],
        "compression": "zstd", "compression_level": 5, "encrypt": false, "targets": [tid],
        "schedule": {"kind": "daily", "time": "03:00", "timezone": tz}, "retention": {"mode": "count", "count": 7},
        "verify": {"after_backup": false, "schedule": null}, "notify_success": [], "notify_failure": [],
    });
    let plan = match api::post(&scope.server, &scope.path("/plans"), plan_body).await {
        Ok(v) => {
            rep.check("backup.plan_create", Ok(format!("{} · {}", api::s(&v, "name"), api::s(&v, "schedule_text"))));
            v
        }
        Err(e) => {
            rep.check("backup.plan_create", Err(err_text(e)));
            return;
        }
    };
    let plan_id = api::s(&plan, "id").to_string();
    if !rconn_id.is_empty() {
        let body = json!({
            "connection_id": rconn_id, "name": "演练库每周 SQL 导出", "enabled": true, "method": "lemi", "databases": [],
            "compression": "gzip", "compression_level": 6, "encrypt": true, "passphrase": format!("selftest-pass-{pid}"), "targets": [tid],
            "schedule": {"kind": "weekly", "time": "02:30", "weekdays": [1, 4], "timezone": tz},
            "retention": {"mode": "gfs", "daily": 7, "weekly": 4, "monthly": 6}, "verify": {"after_backup": true, "schedule": null},
            "notify_success": [], "notify_failure": [],
        });
        if let Err(e) = api::post(&scope.server, &scope.path("/plans"), body).await {
            rep.check("backup.plan_create_encrypted", Err(err_text(e)));
        }
    }

    // 立即备份：对象树「立即备份」的入口（只有一个计划时直接运行并切到运行记录）
    super::run_now(&scope.server, &scope.ws, &env.conn);
    let mut run_id = String::new();
    let end = Instant::now() + Duration::from_secs(30);
    while Instant::now() < end {
        if let Ok(v) = api::get_q(&scope.server, &scope.path("/runs"), json!({"plan": plan_id, "limit": 5})).await {
            if let Some(r) = api::arr(&v, "runs").first() {
                run_id = api::s(r, "id").to_string();
                break;
            }
        }
        glib::timeout_future(Duration::from_millis(200)).await;
    }
    let run = if run_id.is_empty() { Value::Null } else { wait_run(&scope, &run_id, 90, "status", "running").await };
    let ok_run = api::s(&run, "status") == "success";
    rep.check(
        "backup.run",
        if ok_run {
            Ok(format!("{} · {} bytes · {}", api::s(&run, "file_name"), api::i(&run, "size"), api::s(&run, "tool")))
        } else {
            Err(format!("run {run_id}: {} {}", api::s(&run, "status"), api::s(&run, "error")))
        },
    );
    let opened_runs = page::find(&scope.server, &scope.ws).map(|p| p.section() == "runs").unwrap_or(false);
    rep.check("backup.run_now_opens_runs", if opened_runs { Ok("runs".into()) } else { Err("run_now did not open the runs section".into()) });

    // 备份方式的还原方式（/methods 的 restore_methods）：SQLite 文件快照只能替换文件
    {
        let r = api::get_q(&scope.server, &scope.path("/methods"), json!({"connection": env.conn.id})).await;
        rep.check(
            "backup.restore_methods",
            match r {
                Ok(v) => match api::arr(&v, "methods").iter().find(|m| api::s(m, "id") == "sqlite_file") {
                    Some(m) => {
                        let ids: Vec<String> = api::arr(m, "restore_methods").iter().map(|x| format!("{}{}", api::s(x, "id"), if api::b(x, "available") { "" } else { "(unavailable)" })).collect();
                        if api::s(m, "ext") == ".db" && ids.first().map(|x| x == "sqlite_file").unwrap_or(false) {
                            Ok(format!("sqlite_file ext {} → {}", api::s(m, "ext"), ids.join(", ")))
                        } else {
                            Err(format!("ext {} restore_methods {:?}", api::s(m, "ext"), ids))
                        }
                    }
                    None => Err(format!("no sqlite_file method: {v}")),
                },
                Err(e) => Err(err_text(e)),
            },
        );
    }

    // 还原校验：在备份详情里点「校验」（SQLite 在数据目录的临时文件里还原并比对），等实时进度报告结束后详情自动刷新
    if ok_run {
        let rd = runs::open_detail(&scope, &run_id, Vec::new(), None);
        let r2 = rd.clone();
        wait_until(10, move || r2.loaded.get()).await;
        let res = match rd.verify().await {
            Ok(_) => {
                let r3 = rd.clone();
                wait_until(90, move || matches!(api::s(&r3.run.borrow(), "verify_status"), "ok" | "failed")).await;
                let v = rd.run.borrow().clone();
                let vd = v.get("verify").cloned().unwrap_or(Value::Null);
                if api::s(&v, "verify_status") == "ok" && api::b(&vd, "ok") {
                    Ok(format!("{} tables, {} rows, integrity {}", api::i(&vd, "tables_checked"), api::i(&vd, "rows_checked"), api::s(&vd, "integrity")))
                } else {
                    Err(format!("verify_status={} {}", api::s(&v, "verify_status"), vd))
                }
            }
            Err(e) => Err(err_text(e)),
        };
        rep.check("backup.verify", res);
        rd.d.window.close();
        settle(&main, 300).await;
    }

    // 概览：计划分区、全部连接
    page::open(&scope.server, &scope.ws, "plans", None);
    let Some(pg) = page::find(&scope.server, &scope.ws) else {
        rep.check("backup.page", Err("page did not open".into()));
        return;
    };
    pg.reload().await;
    let p1 = pg.clone();
    wait_until(10, move || p1.loaded.get() && !p1.busy()).await;
    settle(&main, 800).await;
    rep.shot("backup-overview", &env.main.window, None).await;

    // 计划：对象树「备份计划」（只看示例库）
    super::open_view(&scope.server, &scope.ws, "plans", Some(&env.conn.id));
    settle(&main, 600).await;
    rep.shot("backup-plans", &env.main.window, None).await;

    // 编辑计划
    let plan_now = api::get(&scope.server, &scope.path(&format!("/plans/{}", api::enc(&plan_id)))).await.unwrap_or(plan.clone());
    plans::open_editor(&scope, Some(plan_now), None, None);
    let title = tr("backup.editPlan");
    let t2 = title.clone();
    wait_until(10, move || window_titled(&t2).is_some()).await;
    match window_titled(&title) {
        Some(w) => {
            settle(w.upcast_ref(), 1800).await;
            rep.shot("backup-plan-editor", &w, None).await;
            // 下半部分：执行时间、保留、还原校验、通知
            if let Some(sw) = find_all::<gtk::ScrolledWindow>(w.upcast_ref()).into_iter().next() {
                let adj = sw.vadjustment();
                adj.set_value(adj.upper() - adj.page_size());
                settle(w.upcast_ref(), 400).await;
                rep.shot("backup-plan-editor-lower", &w, None).await;
            }
            w.close();
        }
        None => rep.shot("backup-plan-editor", &env.main.window, Some("plan editor did not open".into())).await,
    }
    settle(&main, 300).await;

    // 运行记录（含刚完成的一条）
    pg.set_section("runs");
    let p2 = pg.clone();
    let rid = run_id.clone();
    wait_until(10, move || p2.runs.loaded.get() && p2.runs.runs().iter().any(|r| api::s(r, "id") == rid)).await;
    settle(&main, 600).await;
    rep.shot("backup-runs", &env.main.window, None).await;

    // 备份详情；经核心 file.download 下载原文件到临时目录，大小与记录一致
    if ok_run {
        let rd = runs::open_detail(&scope, &run_id, Vec::new(), None);
        let r2 = rd.clone();
        wait_until(10, move || r2.loaded.get()).await;
        settle(rd.d.window.upcast_ref(), 1200).await;
        rep.shot("backup-run-detail", &rd.d.window, None).await;
        // 默认文件名：原文件 = 名字 + 扩展名（/methods 的 ext）+ 压缩后缀；「下载为」= 名字 + 扩展名
        let (raw_name, plain_name) = rd.download_names();
        rep.check(
            "backup.download_names",
            if raw_name == api::s(&run, "file_name") && plain_name.ends_with(".db") && !plain_name.ends_with(".zst") {
                Ok(format!("{raw_name} / {plain_name}"))
            } else {
                Err(format!("raw {raw_name} (file {}), plain {plain_name}", api::s(&run, "file_name")))
            },
        );
        let dest = ddir.join("download.db.zst");
        let res = rd.download("raw", Some(dest.clone())).await;
        let disk = std::fs::metadata(&dest).map(|m| m.len() as i64).unwrap_or(-1);
        let want = api::i(&run, "size");
        rep.check(
            "backup.download",
            match res {
                Ok(v) if api::i(&v, "size") == want && disk == want => Ok(format!("{} bytes → {}", disk, dest.display())),
                Ok(v) => Err(format!("size mismatch: record {want}, file.download {}, on disk {disk}", api::i(&v, "size"))),
                Err(e) => Err(err_text(e)),
            },
        );
        rd.d.window.close();
        settle(&main, 300).await;

        // 还原向导：对示例库预检（非空，要输入连接名确认），截图停在执行前的确认步
        let tg = api::get(&scope.server, &scope.path("/targets")).await.map(|v| api::arr(&v, "targets").to_vec()).unwrap_or_default();
        let run_full = api::get(&scope.server, &scope.path(&format!("/runs/{}", api::enc(&run_id)))).await.unwrap_or(run.clone());
        let wz = restore::open_wizard(&scope, run_full.clone(), tg, None);
        let w2 = wz.clone();
        wait_until(10, move || !w2.conn.value().is_empty() && !w2.selected_method().is_empty()).await;
        wz.conn.set_value(&env.conn.id);
        // 第一步：目标连接、还原方式（/methods 的 restore_methods）
        settle(wz.d.window.upcast_ref(), 500).await;
        rep.shot("backup-restore-target", &wz.d.window, None).await;
        let checked = wz.precheck().await;
        settle(wz.d.window.upcast_ref(), 800).await;
        rep.shot("backup-restore-wizard", &wz.d.window, if checked { None } else { Some("precheck failed".into()) }).await;
        // 真的还原一次：还原到空的演练库（库是空的，但它是生产环境连接，要输入连接名确认），完成后核对 orders 的行数与清单一致
        if !rconn_id.is_empty() {
            wz.back_to_target();
            wz.conn.set_value(&rconn_id);
            let checked = wz.precheck().await;
            settle(wz.d.window.upcast_ref(), 600).await;
            rep.shot("backup-restore-prod", &wz.d.window, if checked { None } else { Some("precheck failed".into()) }).await;
            wz.fill_confirmations();
            let started = checked && wz.start().await;
            let w3 = wz.clone();
            let finished = started && wait_until(60, move || w3.is_finished()).await;
            settle(wz.d.window.upcast_ref(), 600).await;
            rep.shot("backup-restore-done", &wz.d.window, None).await;
            let want_rows = run_full
                .get("manifest")
                .map(|m| api::arr(m, "databases").iter().flat_map(|d| api::arr(d, "Tables").iter()).find(|t| api::s(t, "Name") == "orders").map(|t| api::i(t, "Rows")).unwrap_or(-1))
                .unwrap_or(-1);
            let rec = wz.rec.borrow().clone();
            let res = if !finished || api::s(&rec, "status") != "success" {
                Err(format!("restore {}: {}", api::s(&rec, "status"), api::s(&rec, "error")))
            } else {
                match api::post(&scope.server, &format!("/connections/{}/data/count", api::enc(&rconn_id)), json!({"db": "main", "table": "orders", "where": ""})).await {
                    Ok(v) if api::i(&v, "count") == want_rows && want_rows > 0 => Ok(format!("orders {} rows · {}", want_rows, api::s(rec.get("result").unwrap_or(&Value::Null), "previous_file"))),
                    Ok(v) => Err(format!("orders count {} != manifest {want_rows}", api::i(&v, "count"))),
                    Err(e) => Err(err_text(e)),
                }
            };
            rep.check("backup.restore", res);
        }
        wz.d.window.close();
        settle(&main, 300).await;

        // 还原记录
        pg.set_section("restores");
        let p3 = pg.clone();
        wait_until(10, move || p3.restores.loaded.get() && !p3.restores.records().is_empty()).await;
        settle(&main, 500).await;
        rep.shot("backup-restores", &env.main.window, None).await;
    }

    // 存储目标
    pg.set_section("targets");
    pg.reload().await;
    let p4 = pg.clone();
    wait_until(10, move || !p4.busy()).await;
    settle(&main, 500).await;
    rep.shot("backup-targets", &env.main.window, None).await;

    // 编辑存储目标（本地目录），测试连接
    let tnow = api::get(&scope.server, &scope.path(&format!("/targets/{}", api::enc(&tid)))).await.unwrap_or(target.clone());
    let ed = targets::open_editor(&scope, Some(tnow), Vec::new(), std::rc::Rc::new(|_| {}));
    let title = tr("backup.targets.edit");
    let t3 = title.clone();
    wait_until(10, move || window_titled(&t3).is_some()).await;
    let e2 = ed.clone();
    wait_until(10, move || e2.has_form()).await;
    let test = ed.run_test().await;
    rep.check("backup.target_test", test.map(|ms| format!("{ms} ms")).map_err(err_text));
    settle(ed.d.window.upcast_ref(), 800).await;
    rep.shot("backup-target-editor", &ed.d.window, None).await;
    ed.d.window.close();
    settle(&main, 300).await;

    // 设置窗口：当前空间 → 存储目标；实例管理 → mysqldump 工具
    if let Some((win, stack)) = crate::features::settings::window_for_selftest() {
        win.set_default_size(980, 700);
        stack.set_visible_child_name("backup-targets");
        settle(win.upcast_ref(), 1500).await;
        rep.shot("settings-backup-targets", &win, None).await;
        stack.set_visible_child_name("dumptools");
        wait_until(15, tools::loaded).await;
        settle(win.upcast_ref(), 800).await;
        rep.shot("settings-dumptools", &win, None).await;
        // 按工具族分区：PostgreSQL、MongoDB 各一张
        for fam in ["postgres", "mongo"] {
            if tools::select_family(fam) {
                settle(win.upcast_ref(), 600).await;
                rep.shot(&format!("settings-dumptools-{fam}"), &win, None).await;
            } else {
                rep.check(&format!("backup.tools.{fam}"), Err(format!("no tool family {fam} in /admin/dumptools")));
            }
        }
        win.close();
    }

    // SFTP 主机指纹确认（可选：只有测试用 SFTP 服务在时才测）
    sftp_check(rep, &scope).await;

    // 回到概览，留给后面的分区
    pg.set_section("plans");
    for d in [&bdir, &rdir, &ddir] {
        let _ = std::fs::remove_dir_all(d);
    }
}
