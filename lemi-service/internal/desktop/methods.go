package desktop

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/version"
)

// renderMethods 由渲染引擎（internal/render）提供的方法名（docs/desktop.md §8）。没有接上时回 not_implemented，
// 方便三端在渲染引擎合并前就能联调其他部分。
var renderMethods = []string{
	"core.icons", "core.palette",
	"render.chart", "render.chart_svg", "render.mermaid", "render.erd", "render.erd_edges", "render.erd_svg", "render.scene_svg", "render.report_html",
	"md.parse",
	"lang.tokens", "lang.split", "lang.statement_at", "lang.format", "lang.signature",
	"grid.copy", "grid.parse_paste", "grid.cell_text", "grid.parse_value", "grid.changeset",
}

func (c *Core) registerMethods() {
	m := map[string]Handler{}
	for _, name := range renderMethods {
		name := name
		m[name] = func(ctx context.Context, p json.RawMessage) (any, error) {
			return nil, Errf(CodeNotImplemented, "这个构建没有接上渲染引擎（%s）", name)
		}
	}
	for name, h := range c.opts.Methods {
		if h != nil {
			m[name] = h
		}
	}
	builtin := map[string]Handler{
		"core.hello":        c.mHello,
		"core.strings":      c.mStrings,
		"core.settings.get": c.mSettingsGet,
		"core.settings.set": c.mSettingsSet,
		"core.set_theme":    c.mSetTheme,
		"core.logs":         c.mLogs,

		"servers.list": func(ctx context.Context, p json.RawMessage) (any, error) {
			return map[string]any{"servers": c.serverList(ctx)}, nil
		},
		"servers.add":             c.mServersAdd,
		"servers.trust":           c.mServersTrust,
		"servers.update":          c.mServersUpdate,
		"servers.remove":          c.mServersRemove,
		"servers.reorder":         c.mServersReorder,
		"servers.login":           c.mServersLogin,
		"servers.totp":            c.mServersTOTP,
		"servers.totp_setup":      c.mServersTOTPSetup,
		"servers.totp_confirm":    c.mServersTOTPConfirm,
		"servers.change_password": c.mServersChangePassword,
		"servers.logout":          c.mServersLogout,
		"servers.reconnect":       c.mServersReconnect,
		"servers.presence":        c.mServersPresence,

		"api":           c.mAPI,
		"client_result": c.mClientResult,
		"agent.watch":   c.mAgentWatch,
		"agent.unwatch": c.mAgentUnwatch,

		"service.get":          c.mServiceGet,
		"service.set":          c.mServiceSet,
		"service.create_admin": c.mServiceCreateAdmin,

		"file.download":    c.mFileDownload,
		"file.api_to_file": c.mFileAPIToFile,
		"file.upload":      c.mFileUpload,
		"file.read_text":   c.mFileReadText,
		"file.write_text":  c.mFileWriteText,

		"lang.complete":   c.mLangComplete,
		"lang.invalidate": c.mLangInvalidate,

		"selftest.seed": c.mSelftestSeed,

		"update.check":    c.mUpdateCheck,
		"update.download": c.mUpdateDownload,
		"update.apply":    c.mUpdateApply,

		"qr.encode": mQREncode,
	}
	for name, h := range builtin {
		if _, dup := c.opts.Methods[name]; dup {
			c.log.Warn("注入的方法与核心内置方法重名，以核心为准", "method", name)
		}
		m[name] = h
	}
	c.methods = m
}

// core.hello {ui, ui_version, os_version, lang, theme, metrics, install_kind?} → {version, protocol, data_dir, servers, settings,
// strings_hash, lang, ui, min_server_version, install_kind, timezone, timezone_guessed, updated?, update_error?}
// 等本机内核启动完成才返回；内核启动失败时回 core_not_ready（message 是原因，界面可以调 core.logs 看详情）。
func (c *Core) mHello(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		UI          string          `json:"ui"`
		UIVersion   string          `json:"ui_version"`
		OSVersion   string          `json:"os_version"`
		Lang        string          `json:"lang"`
		Theme       string          `json:"theme"`
		Metrics     json.RawMessage `json:"metrics"`
		InstallKind string          `json:"install_kind"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	switch in.UI {
	case "macos", "windows", "linux", "":
	default:
		return nil, badRequest("ui 只能是 macos、windows、linux")
	}
	if in.InstallKind != "" && !installKinds[in.InstallKind] {
		return nil, badRequest("install_kind 只能是 app_bundle、installer、portable、deb、rpm、tarball（开发版不传）")
	}
	theme := in.Theme
	if theme != "dark" {
		theme = "light"
	}
	c.envMu.Lock()
	c.ui, c.uiVersion, c.osVersion = in.UI, strings.TrimSpace(in.UIVersion), cleanOS(in.OSVersion)
	c.installKindV = in.InstallKind
	if l := normalizeLang(in.Lang); l != "" {
		c.lang = l
	}
	c.theme = theme
	c.envMu.Unlock()
	if c.opts.SetEnv != nil {
		c.opts.SetEnv(theme, in.Metrics)
	}
	c.pushLang()
	if _, err := c.kernelReady(ctx, true); err != nil {
		return nil, err
	}
	lang := c.effectiveLang()
	ss, err := c.strs.get(lang, in.UI)
	if err != nil {
		return nil, err
	}
	c.log.Info("界面已连接", "ui", in.UI, "ui_version", in.UIVersion, "lang", lang, "install_kind", in.InstallKind)
	tz, guessed := localTimezone()
	out := map[string]any{"version": version.Version, "protocol": Protocol, "data_dir": c.dataDir, "servers": c.serverList(ctx),
		"settings": c.client.settings(), "strings_hash": ss.Hash, "lang": lang, "ui": in.UI, "min_server_version": MinServerVersion,
		"install_kind": in.InstallKind, "timezone": tz, "timezone_guessed": guessed}
	c.updater.helloFields(out, lang)
	return out, nil
}

// cleanOS 用在 User-Agent 里的系统版本：只留可见 ASCII，限制长度。
func cleanOS(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '(' || r == ')' {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// core.strings {lang} → {lang, strings, hash}
func (c *Core) mStrings(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Lang string `json:"lang"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	lang := normalizeLang(in.Lang)
	if lang == "" {
		lang = c.effectiveLang()
	}
	ss, err := c.strs.get(lang, c.uiName())
	if err != nil {
		return nil, err
	}
	return map[string]any{"lang": lang, "strings": ss.Strings, "hash": ss.Hash}, nil
}

// core.settings.get {} → 客户端设置
func (c *Core) mSettingsGet(ctx context.Context, p json.RawMessage) (any, error) {
	return c.client.settings(), nil
}

// core.settings.set {部分字段} → 合并后的完整设置
func (c *Core) mSettingsSet(ctx context.Context, p json.RawMessage) (any, error) {
	var patch map[string]any
	if err := bind(p, &patch); err != nil {
		return nil, err
	}
	out, err := c.client.setSettings(patch, c.uiName())
	if err == nil {
		c.pushLang() // 设置里可能改了界面语言
	}
	return out, err
}

// core.set_theme {theme, metrics?} → {}
func (c *Core) mSetTheme(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Theme   string          `json:"theme"`
		Metrics json.RawMessage `json:"metrics"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	theme := in.Theme
	if theme != "dark" {
		theme = "light"
	}
	c.envMu.Lock()
	c.theme = theme
	c.envMu.Unlock()
	if c.opts.SetEnv != nil {
		c.opts.SetEnv(theme, in.Metrics)
	}
	return map[string]any{}, nil
}

// core.logs {tail?, follow?} → {lines}：最近的核心日志；follow 为 true 时之后每行发 core.log 事件，false 停止。
func (c *Core) mLogs(ctx context.Context, p json.RawMessage) (any, error) {
	var in struct {
		Tail   int   `json:"tail"`
		Follow *bool `json:"follow"`
	}
	if err := bind(p, &in); err != nil {
		return nil, err
	}
	if in.Tail <= 0 || in.Tail > ringSize {
		in.Tail = 200
	}
	if in.Follow != nil {
		c.logRing.follow.Store(*in.Follow)
	}
	return map[string]any{"lines": c.logRing.tail(in.Tail), "data_dir": c.dataDir, "at": time.Now().UnixMilli()}, nil
}
