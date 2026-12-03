// Package desktop 是原生客户端的公共核心（docs/desktop.md）：`lemi desktop --rpc stdio` 在标准输入输出上跑 NDJSON RPC，
// 三端原生界面（macOS / Windows / Linux）只通过它工作。核心同时是：
//
//   - 本机内核：同一进程里的完整 lemi 服务，以「本机所有者」身份进程内调用，免登录；
//   - 远程 Lemi 服务器的代理：模拟浏览器登录（Cookie、CSRF、Origin），HTTPS + WebSocket，证书首次使用信任；
//   - 可选的对外服务：在本机内核上打开监听，等同 lemi serve。
//
// 公共引擎（排版、解析、语言服务等，internal/render）经 Options.Methods 接进来。
package desktop

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/config"
	"github.com/gofrs/flock"
)

// Protocol 是 RPC 协议版本（core.hello 返回）。
const Protocol = 1

// MinServerVersion 能对接的最低远程服务器版本（docs/desktop.md §3）。
const MinServerVersion = "0.1.0"

// Handler 处理一个 RPC 方法：params 是请求的 p（没有时为 {}），返回值 JSON 化后作为 r。
// 返回 *Error 或 *apperr.Error 时按其 code / message 回给界面，其他错误按 internal 处理。
type Handler = func(ctx context.Context, params json.RawMessage) (any, error)

// Options 是核心的启动选项。
type Options struct {
	DataDir string    // 客户端数据目录（空用平台默认，见 DefaultDataDir）
	Lang    string    // 启动参数 --lang（zh-CN | en），用于本机所有者与工作空间的初始名称、hello 之前的默认语言
	In      io.Reader // 协议输入（标准输入）
	Out     io.Writer // 协议输出（标准输出），只写协议消息
	Stderr  io.Writer // 日志的另一份输出（nil 时只写日志文件）

	// Methods 渲染引擎（internal/render）提供的方法：core.icons、core.palette、render.*、md.*、
	// lang.*（complete / invalidate 除外，由核心实现）、grid.*。与核心内置方法重名时以核心为准。
	Methods map[string]Handler
	// Complete 补全：lang.complete 拿到（并缓存）结构快照后调用。为空时 lang.complete 回 not_implemented。
	Complete func(language, text string, pos int, schema map[string]any) (any, error)
	// SetEnv 主题与界面字体度量：core.hello、core.set_theme 时调用（metrics 可能为空，表示不变）。
	SetEnv func(theme string, metrics json.RawMessage)
	// SetLang 界面语言（zh-CN | en）：启动、core.hello、改设置后调用，渲染引擎按它给出 lang.classify 等的说明文字。
	SetLang func(lang string)

	// Update 客户端在线升级（docs/desktop.md §11.4）；零值即正式配置（GitHub、内置公钥、本机平台）
	Update UpdateOptions

	// Hostname 登录远程服务器时报给服务端的客户端名称（空用系统主机名）
	Hostname string
	// KernelConfig 测试用：调整本机内核的配置（例如 SQLite 白名单目录）
	KernelConfig func(cfg *config.Config)
}

// Core 是一个运行中的核心。
type Core struct {
	opts      Options
	dataDir   string
	log       *slog.Logger
	logRing   *logRing
	logCloser io.Closer
	out       *writer
	lock      *flock.Flock
	client    *clientConfig
	strs      *stringTable
	methods   map[string]Handler

	reqCtx    context.Context
	reqCancel context.CancelFunc
	callsMu   sync.Mutex
	calls     map[int64]*call
	inflight  sync.WaitGroup
	closing   atomic.Bool

	shutdownCh   chan struct{}
	shutdownOnce sync.Once

	envMu     sync.Mutex
	ui        string
	uiVersion string
	osVersion string
	lang      string // hello 里界面报的系统语言（已规范化）
	theme     string
	// installKindV hello 里界面报的安装方式（app_bundle | installer | portable | deb | rpm | tarball，空为开发版）
	installKindV string

	updater *updater

	ready    chan struct{} // 本机内核启动结束（成功或失败）后关闭
	readyErr error
	kernel   *localKernel
	secrets  *secretStore

	srvMu    sync.Mutex
	remotes  map[string]*remote
	stateSeq atomic.Int64 // 远程服务器状态序号（Server.seq）的计数器，见 nextStateSeq

	watchMu sync.Mutex
	watches map[string]*runWatch

	compMu sync.Mutex
	comp   map[string]*compEntry
}

// Run 运行核心，直到界面关闭标准输入（EOF）、调用 core.shutdown 或 ctx 结束。正常退出返回 nil。
func Run(ctx context.Context, opts Options) error {
	if opts.In == nil || opts.Out == nil {
		return Tf("desktop：缺少输入或输出")
	}
	dir := opts.DataDir
	if dir == "" {
		dir = DefaultDataDir()
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Tf("创建数据目录失败：%v", err)
	}
	c := &Core{opts: opts, dataDir: dir, calls: map[int64]*call{}, shutdownCh: make(chan struct{}), ready: make(chan struct{}),
		remotes: map[string]*remote{}, watches: map[string]*runWatch{}, comp: map[string]*compEntry{}, lang: normalizeLang(opts.Lang)}
	c.log, c.logRing, c.logCloser = setupLog(filepath.Join(dir, logsDirName), os.Getenv("LEMI_LOG_LEVEL"), opts.Stderr)
	defer c.logCloser.Close()
	c.out = newWriter(opts.Out, func(err error) {
		c.log.Warn("写标准输出失败，界面可能已经退出", "err", err)
		c.requestShutdown()
	})

	// 单实例：同一个数据目录只允许一个核心
	c.lock = flock.New(filepath.Join(dir, lockName))
	ok, err := c.lock.TryLock()
	if err != nil || !ok {
		msg := Tf("数据目录 %s 正在被另一个 Lemi 客户端使用", dir)
		if err != nil {
			msg = Tf("锁定数据目录失败：%v", err)
		}
		c.log.Error(msg.In(langZH))
		// 这时还没有握手：按启动参数 --lang 的语言
		c.emit("core.fatal", map[string]any{"code": "locked", "message": c.tr(msg)})
		return msg
	}
	defer func() { _ = c.lock.Unlock() }()

	if c.client, err = loadClientConfig(filepath.Join(dir, clientFileName)); err != nil {
		c.log.Warn("读取客户端设置失败", "err", err)
		if c.client == nil {
			c.client = &clientConfig{path: filepath.Join(dir, clientFileName), f: clientFile{Version: 1, Settings: defaultSettings()}}
		}
	}
	// 在线升级：读走替换程序上次的结果，清理用过的替换程序与旧安装包（已拿到数据目录锁）
	c.updater = newUpdater(c)
	c.updater.startup()
	c.strs = newStringTable(nil)
	c.registerMethods()
	c.pushLang()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c.reqCtx, c.reqCancel = context.WithCancel(context.Background())
	defer c.reqCancel()

	go c.startKernel()
	go c.followLogs(ctx)

	readDone := make(chan error, 1)
	go func() { readDone <- c.readLoop(ctx, opts.In) }()
	select {
	case <-ctx.Done():
		c.log.Info("收到退出信号")
	case err := <-readDone:
		if err != nil {
			c.log.Warn("读取标准输入失败", "err", err)
		} else {
			c.log.Info("界面关闭了管道，核心退出")
		}
	case <-c.shutdownCh:
		c.log.Info("界面要求退出")
	}
	c.shutdown()
	return nil
}

// requestShutdown 让 Run 进入退出流程（可重复调用）。
func (c *Core) requestShutdown() {
	c.shutdownOnce.Do(func() { close(c.shutdownCh) })
}

// shutdown 正常关闭：取消进行中的请求，断开远程服务器，停止对外服务，关闭本机内核（回滚未提交事务、关闭连接池、写快照）。
func (c *Core) shutdown() {
	c.closing.Store(true)
	c.reqCancel()
	if !waitTimeout(&c.inflight, 5*time.Second) {
		c.log.Warn("还有请求没有结束，继续退出")
	}
	c.srvMu.Lock()
	list := make([]*remote, 0, len(c.remotes))
	for _, r := range c.remotes {
		list = append(list, r)
	}
	c.srvMu.Unlock()
	for _, r := range list {
		r.stop()
	}
	c.watchMu.Lock()
	for _, w := range c.watches {
		if w.cancel != nil {
			w.cancel()
		}
	}
	c.watchMu.Unlock()
	select {
	case <-c.ready:
	case <-time.After(60 * time.Second):
		c.log.Error("本机内核启动超时，直接退出")
		return
	}
	if c.kernel != nil {
		c.kernel.close()
	}
	c.log.Info("核心已退出")
}

func waitTimeout(wg *sync.WaitGroup, d time.Duration) bool {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// followLogs 诊断面板打开时把新日志行发成 core.log 事件。
func (c *Core) followLogs(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ln := <-c.logRing.ch:
			if c.logRing.follow.Load() {
				c.emit("core.log", ln)
			}
		}
	}
}

// startKernel 在后台启动本机内核，结束（成功或失败）后关闭 c.ready。
func (c *Core) startKernel() {
	defer close(c.ready)
	k, err := openKernel(c)
	if err != nil {
		c.readyErr = err
		c.log.Error("本机内核启动失败", "err", err)
		return
	}
	c.kernel = k
	c.log.Info("本机内核已启动", "data", filepath.Join(c.dataDir, kernelDirName))
	// 远程服务器的连接循环随即开始（会话令牌在 secrets.db 里，主密钥由内核提供）；事件可能早于 core.hello 的响应到达
	c.startRemotes()
}

// kernelReady 等本机内核启动（最多到 ctx 结束）；失败返回 core_not_ready。
func (c *Core) kernelReady(ctx context.Context, wait bool) (*localKernel, error) {
	if wait {
		select {
		case <-c.ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	} else {
		select {
		case <-c.ready:
		default:
			return nil, Errf(CodeCoreNotReady, "本机内核正在启动，请稍候")
		}
	}
	if c.readyErr != nil {
		return nil, Errf(CodeCoreNotReady, "本机内核启动失败：%v", c.readyErr)
	}
	return c.kernel, nil
}

// effectiveLang 当前界面语言：设置里指定的 > hello 报的系统语言 > 启动参数 > zh-CN。
// pushLang 把当前生效的界面语言交给渲染引擎。
func (c *Core) pushLang() {
	if c.opts.SetLang != nil {
		c.opts.SetLang(c.effectiveLang())
	}
}

func (c *Core) effectiveLang() string {
	if c.client != nil {
		if l := c.client.settingString("lang"); l == "zh-CN" || l == "en" {
			return l
		}
	}
	c.envMu.Lock()
	defer c.envMu.Unlock()
	if c.lang != "" {
		return c.lang
	}
	return "zh-CN"
}

func (c *Core) uiName() string {
	c.envMu.Lock()
	defer c.envMu.Unlock()
	return c.ui
}

// handler 取方法的处理函数。
func (c *Core) handler(m string) Handler { return c.methods[m] }

// local 文案的简单取值（核心自己产生的少量文字，例如「本机」）。
func (c *Core) text(key, fallback string) string {
	s, err := c.strs.get(c.effectiveLang(), c.uiName())
	if err == nil {
		if v, ok := s.Strings[key]; ok && v != "" {
			return v
		}
	}
	return fallback
}
