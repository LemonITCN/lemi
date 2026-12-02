// Package app 装配全部服务并管理生命周期。
//
// 业务模块在自己的文件（mod_<名称>.go）里用 Register 注册装配函数，按 Order 从小到大执行，
// 这样增加模块不需要改动本文件。模块之间通过 App.Set / App.Get 共享服务实例。
package app

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/auth"
	"github.com/LemonITCN/lemi/lemi-service/internal/config"
	"github.com/LemonITCN/lemi/lemi-service/internal/crypt"
	"github.com/LemonITCN/lemi/lemi-service/internal/ids"
	"github.com/LemonITCN/lemi/lemi-service/internal/logx"
	"github.com/LemonITCN/lemi/lemi-service/internal/netsafe"
	"github.com/LemonITCN/lemi/lemi-service/internal/realtime"
	"github.com/LemonITCN/lemi/lemi-service/internal/settings"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
	"github.com/LemonITCN/lemi/lemi-service/internal/version"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
	"github.com/gofrs/flock"
	"golang.org/x/crypto/acme/autocert"
)

// Module 是一个业务模块的装配函数。
type Module struct {
	Name  string
	Order int
	// Init 创建服务、注册路由（a.Web.AddMount）、放进 a.Set。
	Init func(a *App) error
	// Start 启动后台任务（可为空），ctx 结束时应退出。
	Start func(ctx context.Context, a *App)
}

var (
	modMu   sync.Mutex
	modules []Module
)

// Register 注册模块（在各 mod_*.go 的 init 里调用）。
func Register(m Module) {
	modMu.Lock()
	defer modMu.Unlock()
	modules = append(modules, m)
}

// Options 是装配选项（lemi serve 用零值）。
type Options struct {
	// Desktop 原生客户端的本机内核（docs/desktop.md §5）：不出初始化令牌，自动创建本机所有者与工作空间「本机」，
	// 不做在线升级（客户端自己升级），对外监听由客户端的「对外服务」开关控制。
	Desktop bool
	// Log 使用调用方的日志器（为空时按配置写数据目录 logs/ 与标准错误）
	Log *slog.Logger
	// LocalName 本机所有者的显示名与工作空间名（Desktop 时用；为空用「本机」）
	LocalName string
	// ProtectedDirs 本机文件连接（docs/desktop.md §5.3）不能打开的目录，例如客户端自己的数据目录；内核数据目录总在其中
	ProtectedDirs []string
}

// App 是整个服务。
type App struct {
	Cfg        *config.Config
	Log        *slog.Logger
	Store      *store.Store
	Box        *crypt.Box
	Settings   *settings.Service
	Accounts   *accounts.Service
	Auth       *auth.Service
	Audit      *audit.Log
	Hub        *realtime.Hub
	Web        *web.Server
	FirstStart bool // 本次启动时数据库里还没有任何用户

	lock       *flock.Flock
	logCloser  io.Closer
	setupToken string
	svcMu      sync.RWMutex
	services   map[string]any
	mods       []Module
	desktop    bool
	localOwner string   // 本机所有者的用户 ID（Desktop）
	protected  []string // 本机文件连接不能打开的目录（除内核数据目录外）
}

// Desktop 是否是原生客户端的本机内核。
func (a *App) Desktop() bool { return a.desktop }

// LocalOwnerID 本机所有者的用户 ID（不是原生客户端为空）。
func (a *App) LocalOwnerID() string { return a.localOwner }

// Set 登记一个服务实例。
func (a *App) Set(name string, v any) {
	a.svcMu.Lock()
	a.services[name] = v
	a.svcMu.Unlock()
}

// Get 取服务实例（不存在为 nil）。
func (a *App) Get(name string) any {
	a.svcMu.RLock()
	defer a.svcMu.RUnlock()
	return a.services[name]
}

// New 打开数据目录并装配全部服务（lemi serve）。
func New(ctx context.Context, cfg *config.Config) (*App, error) { return Open(ctx, cfg, Options{}) }

// Open 按选项打开数据目录并装配全部服务。
func Open(ctx context.Context, cfg *config.Config, opts Options) (*App, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录失败：%w", err)
	}
	a := &App{Cfg: cfg, services: map[string]any{}, desktop: opts.Desktop, protected: opts.ProtectedDirs}
	if opts.Desktop {
		// 原生客户端由客户端自己检查与安装新版本（docs/desktop.md §11.3），内核不检查、不自升级
		off := false
		cfg.Update.Check = &off
	}
	if opts.Log != nil {
		a.Log, a.logCloser = opts.Log, io.NopCloser(nil)
	} else {
		a.Log, a.logCloser = logx.Setup(cfg.Log.Level, cfg.Path("logs"), true)
	}
	a.lock = flock.New(cfg.Path("lemi.lock"))
	ok, err := a.lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("锁定数据目录失败：%w", err)
	}
	if !ok {
		return nil, fmt.Errorf("数据目录 %s 正在被另一个 Lemi 进程使用", cfg.DataDir)
	}
	key, created, err := crypt.LoadOrCreateKey(cfg.MasterKey, cfg.Path("master.key"))
	if err != nil {
		a.Close()
		return nil, err
	}
	if created {
		a.Log.Info("已生成主密钥", "file", cfg.Path("master.key"))
	}
	if a.Box, err = crypt.New(key); err != nil {
		a.Close()
		return nil, err
	}
	if !created && cfg.MasterKey == "" {
		if fi, err := os.Stat(cfg.Path("master.key")); err == nil && fi.Mode().Perm()&0o077 != 0 {
			_ = os.Chmod(cfg.Path("master.key"), 0o600)
		}
	}
	dbPath := cfg.Path("lemi.db")
	a.Store, err = store.Open(ctx, dbPath)
	if err != nil {
		snap := store.LatestSnapshot(cfg.Path("snapshots"))
		a.Close()
		if snap != "" {
			return nil, fmt.Errorf("%w\n元数据库可能已损坏。可以停止服务后用最新快照恢复：把 %s 复制为 %s（并删除同目录的 lemi.db-wal、lemi.db-shm）", err, snap, dbPath)
		}
		return nil, err
	}
	a.Settings = settings.New(a.Store)
	a.Accounts = accounts.New(a.Store)
	a.Auth = auth.New(a.Store, a.Accounts, a.Settings, a.Box)
	a.Audit = audit.New(a.Store, a.Log)
	a.Hub = realtime.New(a.Log)
	netsafe.AllowPrivate = a.Settings.System(ctx).AllowPrivateEgress

	n, err := a.Accounts.CountUsers(ctx)
	if err != nil {
		a.Close()
		return nil, err
	}
	a.FirstStart = n == 0
	switch {
	case opts.Desktop:
		if err := a.ensureLocalOwner(ctx, opts.LocalName); err != nil {
			a.Close()
			return nil, err
		}
	case a.FirstStart:
		if err := a.firstStart(ctx); err != nil {
			a.Close()
			return nil, err
		}
	}
	a.Web = web.NewServer(web.Deps{Log: a.Log, Cfg: cfg, Store: a.Store, Auth: a.Auth, Accounts: a.Accounts, Settings: a.Settings,
		Audit: a.Audit, Hub: a.Hub, Box: a.Box, Started: time.Now(),
		SetupToken:  func() string { return a.setupToken },
		OnSetupDone: func() { a.setupToken = ""; _ = os.Remove(cfg.Path("setup-token")) }})

	modMu.Lock()
	a.mods = append([]Module(nil), modules...)
	modMu.Unlock()
	sort.SliceStable(a.mods, func(i, j int) bool { return a.mods[i].Order < a.mods[j].Order })
	for _, m := range a.mods {
		if m.Init == nil {
			continue
		}
		if err := m.Init(a); err != nil {
			a.Close()
			return nil, fmt.Errorf("初始化模块 %s 失败：%w", m.Name, err)
		}
	}
	return a, nil
}

// firstStart 首次启动：按环境变量直接建管理员，否则生成一次性初始化令牌。
func (a *App) firstStart(ctx context.Context) error {
	if a.Cfg.AdminUsername != "" && a.Cfg.AdminPassword != "" {
		if err := auth.CheckPasswordPolicy(a.Cfg.AdminPassword, a.Cfg.AdminUsername); err != nil {
			return fmt.Errorf("LEMI_ADMIN_PASSWORD 不符合口令要求：%w", err)
		}
		hash, err := auth.HashPassword(a.Cfg.AdminPassword)
		if err != nil {
			return err
		}
		u := &accounts.User{Username: a.Cfg.AdminUsername, Email: a.Cfg.AdminEmail, Role: accounts.RoleAdmin, PasswordHash: hash}
		if err := a.Accounts.CreateUser(ctx, u); err != nil {
			return fmt.Errorf("创建初始管理员失败：%w", err)
		}
		name := a.Cfg.WorkspaceName
		if name == "" {
			name = "默认空间"
		}
		if _, err := a.Accounts.CreateWorkspace(ctx, name, "", u.ID); err != nil {
			return err
		}
		a.Audit.Record(audit.Entry{UserID: u.ID, Username: u.Username, Action: "setup.admin_created", Source: audit.SrcSystem}, map[string]any{"from": "env"})
		a.Log.Info("已按环境变量创建初始管理员（首次登录需绑定两步验证）", "username", u.Username)
		return nil
	}
	tokPath := a.Cfg.Path("setup-token")
	if b, err := os.ReadFile(tokPath); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		a.setupToken = strings.TrimSpace(string(b))
	} else {
		a.setupToken = ids.RandomToken(40)
		if err := os.WriteFile(tokPath, []byte(a.setupToken+"\n"), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// ensureLocalOwner 原生客户端的本机内核：确保有本机所有者（docs/desktop.md §5.1）。
// 第一次创建时同时建工作空间（默认名「本机」），所有者为它。口令是随机的、不保存在任何地方，登录接口对它一律失败。
func (a *App) ensureLocalOwner(ctx context.Context, name string) error {
	if u, err := a.Accounts.LocalOwner(ctx); err == nil {
		a.localOwner = u.ID
		return nil
	}
	if name == "" {
		name = "本机"
	}
	hash, err := auth.HashPassword(ids.RandomToken(48))
	if err != nil {
		return err
	}
	username := "local"
	for i := 2; i < 100; i++ {
		if _, err := a.Accounts.UserByName(ctx, username); err != nil {
			break
		}
		username = fmt.Sprintf("local-%d", i) // 数据目录里已有同名的普通账号（例如从服务器版拷来的目录）
	}
	u := &accounts.User{Username: username, DisplayName: name, Role: accounts.RoleAdmin, PasswordHash: hash, LocalOwner: true}
	if err := a.Accounts.CreateUser(ctx, u); err != nil {
		return fmt.Errorf("创建本机所有者失败：%w", err)
	}
	if _, err := a.Accounts.CreateWorkspace(ctx, name, "", u.ID); err != nil {
		return err
	}
	a.localOwner = u.ID
	a.Audit.Record(audit.Entry{UserID: u.ID, Username: u.Username, Action: "setup.local_owner_created", Source: audit.SrcSystem, IP: web.LocalIP}, nil)
	a.Log.Info("已创建本机所有者与工作空间", "username", u.Username, "workspace", name)
	return nil
}

// SetupToken 返回初始化令牌（已初始化时为空）。
func (a *App) SetupToken() string { return a.setupToken }

// Start 启动后台任务（快照、清理、各模块的计划任务），直到 ctx 结束；返回的函数等待它们全部退出。
func (a *App) Start(ctx context.Context) (wait func()) {
	var wg sync.WaitGroup
	bg := func(fn func(ctx context.Context)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(ctx)
		}()
	}
	bg(func(ctx context.Context) { a.Store.RunSnapshots(ctx, a.Cfg.Path("snapshots"), a.Log) })
	bg(a.housekeeping)
	for _, m := range a.mods {
		if m.Start != nil {
			m := m
			bg(func(ctx context.Context) { m.Start(ctx, a) })
		}
	}
	return wg.Wait
}

// ListenConfig 是一个对外监听的配置：lemi serve 取自启动配置，原生客户端的对外服务取自客户端自己的设置。
type ListenConfig struct {
	Listen string
	TLS    config.TLS
}

// Listener 是运行中的 HTTP(S) 监听。
type Listener struct {
	Scheme string   // http | https
	Addr   net.Addr // 实际监听地址（端口写 0 时是系统分配的端口）
	// RedirectErr ACME 模式下 HTTP 跳转与证书验证端口启动失败时可读到原因（不影响主监听）
	RedirectErr chan error
	srv         *http.Server
	redirect    *http.Server
	errCh       chan error
}

// Err 监听结束时可读到原因（正常停止为 nil）。
func (l *Listener) Err() <-chan error { return l.errCh }

// Stop 停止监听：不再接受新连接，等进行中的请求在 ctx 内完成。
func (l *Listener) Stop(ctx context.Context) {
	_ = l.srv.Shutdown(ctx)
	if l.redirect != nil {
		_ = l.redirect.Shutdown(ctx)
	}
}

// StartListener 按配置开始监听，提供完整的 Web 服务（网页版界面 + API + MCP）。TLS 三种模式与 lemi serve 完全相同。
func (a *App) StartListener(lc ListenConfig) (*Listener, error) {
	srv := &http.Server{
		Handler:           a.Web.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(a.Log.Handler(), slog.LevelWarn),
	}
	var tlsCfg *tls.Config
	var acme *autocert.Manager
	switch lc.TLS.Mode {
	case "", "off":
	case "manual":
		cert, err := tls.LoadX509KeyPair(lc.TLS.Cert, lc.TLS.Key)
		if err != nil {
			return nil, fmt.Errorf("加载 TLS 证书失败：%w", err)
		}
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
	case "acme":
		if len(lc.TLS.ACMEDomains) == 0 {
			return nil, errors.New("自动证书模式需要指定域名")
		}
		acme = &autocert.Manager{Prompt: autocert.AcceptTOS, Cache: autocert.DirCache(a.Cfg.Path("acme")),
			HostPolicy: autocert.HostWhitelist(lc.TLS.ACMEDomains...), Email: lc.TLS.ACMEEmail}
		tlsCfg = acme.TLSConfig()
		tlsCfg.MinVersion = tls.VersionTLS12
	default:
		return nil, errors.New("tls.mode 只能是 off、manual、acme")
	}
	ln, err := net.Listen("tcp", lc.Listen)
	if err != nil {
		return nil, fmt.Errorf("监听 %s 失败：%w", lc.Listen, err)
	}
	l := &Listener{Scheme: "http", Addr: ln.Addr(), srv: srv, errCh: make(chan error, 1), RedirectErr: make(chan error, 1)}
	if tlsCfg != nil {
		srv.TLSConfig = tlsCfg
		ln = tls.NewListener(ln, tlsCfg)
		l.Scheme = "https"
	}
	if acme != nil {
		addr := lc.TLS.HTTPRedirect
		if addr == "" {
			addr = ":80"
		}
		l.redirect = &http.Server{Addr: addr, Handler: acme.HTTPHandler(nil), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := l.redirect.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				a.Log.Warn("HTTP 跳转与证书验证端口启动失败（自动证书需要 80 端口可达）", "addr", addr, "err", err)
				l.RedirectErr <- err
			}
		}()
	}
	go func() {
		err := srv.Serve(ln)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		l.errCh <- err
	}()
	return l, nil
}

// Run 启动 HTTP 服务与后台任务，直到 ctx 结束（lemi serve）。
func (a *App) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	wait := a.Start(ctx)
	l, err := a.StartListener(ListenConfig{Listen: a.Cfg.Listen, TLS: a.Cfg.TLS})
	if err != nil {
		cancel()
		wait()
		return err
	}
	a.printBanner(l.Scheme)
	select {
	case <-ctx.Done():
	case err := <-l.Err():
		if err != nil {
			cancel()
			wait()
			return err
		}
	}
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	l.Stop(sctx)
	cancel()
	wait()
	return nil
}

func (a *App) printBanner(scheme string) {
	host := a.Cfg.Listen
	if h, p, err := net.SplitHostPort(host); err == nil && (h == "" || h == "0.0.0.0" || h == "::") {
		host = "localhost:" + p
	}
	url := scheme + "://" + host
	if a.Cfg.PublicURL != "" {
		url = a.Cfg.PublicURL
	}
	a.Log.Info("Lemi 已启动", "version", version.Version, "url", url, "data", a.Cfg.DataDir)
	if a.setupToken != "" {
		fmt.Fprintf(os.Stderr, "\n================ Lemi 首次启动 ================\n打开 %s 完成初始化，初始化令牌：\n\n    %s\n\n（令牌同时保存在 %s，初始化完成后自动删除）\n==============================================\n\n",
			url, a.setupToken, filepath.Join(a.Cfg.DataDir, "setup-token"))
	}
	if scheme == "http" {
		if h, _, err := net.SplitHostPort(a.Cfg.Listen); err == nil && h != "127.0.0.1" && h != "localhost" && h != "::1" && !a.Cfg.InDocker && len(a.Cfg.TrustedProxies) == 0 {
			a.Log.Warn("当前以 HTTP 监听非本机地址：若直接暴露在公网，登录口令与数据库内容会明文传输。请启用 TLS（LEMI_TLS_MODE=acme 或 manual）或放在 HTTPS 反向代理之后")
		}
	}
}

// housekeeping 定期清理：过期会话、审计保留期。
func (a *App) housekeeping(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		a.Auth.CleanupExpired(ctx)
		a.Audit.Prune(ctx, a.Settings.System(ctx).AuditRetentionDays)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Close 释放资源。
func (a *App) Close() {
	if a.Audit != nil {
		a.Audit.Flush()
	}
	for i := len(a.mods) - 1; i >= 0; i-- {
		if c, ok := a.Get(a.mods[i].Name).(io.Closer); ok {
			_ = c.Close()
		}
	}
	if a.Store != nil {
		_ = a.Store.Close()
	}
	if a.lock != nil {
		_ = a.lock.Unlock()
	}
	if a.logCloser != nil {
		_ = a.logCloser.Close()
	}
}
