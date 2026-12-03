package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/app"
	"github.com/LemonITCN/lemi/lemi-service/internal/config"
	"github.com/LemonITCN/lemi/lemi-service/internal/crypt"
	"github.com/LemonITCN/lemi/lemi-service/internal/realtime"
	"github.com/LemonITCN/lemi/lemi-service/internal/version"
)

// LocalID 是本机服务器的 ID。
const LocalID = "local"

// localKernel 是同一进程里的本机内核（docs/desktop.md §5.1）：完整的 lemi 服务，以本机所有者身份进程内调用。
type localKernel struct {
	c       *Core
	app     *app.App
	cancel  context.CancelFunc
	wait    func()
	handler http.Handler
	client  *http.Client
	svc     *serviceManager
	closed  atomic.Bool

	vmu   sync.Mutex
	vconn *realtime.Conn
}

// openKernel 启动本机内核：主密钥 → secrets.db → 对外服务设置 → 装配全部服务 → 后台任务 → 进程内实时连接 → 按设置打开对外服务。
func openKernel(c *Core) (*localKernel, error) {
	kdir := filepath.Join(c.dataDir, kernelDirName)
	cfg, err := config.Load(kdir, "")
	if err != nil {
		return nil, err
	}
	if c.opts.KernelConfig != nil {
		c.opts.KernelConfig(cfg)
	}
	key, _, err := crypt.LoadOrCreateKey(cfg.MasterKey, cfg.Path("master.key"))
	if err != nil {
		return nil, err
	}
	sec, err := openSecrets(filepath.Join(c.dataDir, secretsName), key)
	if err != nil {
		if !errors.Is(err, errSecretsCorrupt) {
			return nil, err
		}
		c.log.Warn(err.Error())
	}
	c.secrets = sec
	svc, err := readServiceSettings(cfg)
	if err != nil {
		c.log.Warn("读取对外服务设置失败，按默认关闭处理", "err", err)
	}
	// 对外地址要在装配前定下来（OAuth 元数据、通知与分享链接在装配时取用），修改后下次启动核心生效
	cfg.PublicURL = svc.PublicURL
	// 本机所有者与默认工作空间的名字按启动参数 --lang（写进数据库，之后不随界面语言变）
	lang := normalizeLang(c.opts.Lang)
	if lang == "" {
		lang = langZH
	}
	name := Tf("本机").In(lang)
	a, err := app.Open(context.Background(), cfg, app.Options{Desktop: true, Log: c.log, LocalName: name, ProtectedDirs: []string{c.dataDir}})
	if err != nil {
		return nil, err
	}
	bg, cancel := context.WithCancel(context.Background())
	k := &localKernel{c: c, app: a, cancel: cancel}
	k.wait = a.Start(bg)
	k.svc = newServiceManager(k, svc)
	k.handler = a.Web.LocalHandler(a.LocalOwnerID())
	k.client = &http.Client{Transport: &inprocTransport{handler: k.handler, host: k.svc.localHost},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	k.attach()
	k.svc.autoStart()
	return k, nil
}

// attach 登记进程内的虚拟浏览器连接：服务端推给本机所有者的消息（健康、备份进度、智能体事件、client_call …）
// 经 server.event 转给界面；连接意外关闭（转发队列溢出）时自动重新登记。
func (k *localKernel) attach() {
	conn := k.app.Hub.Attach(k.app.LocalOwnerID(), func(msg []byte) {
		var m struct {
			T string          `json:"t"`
			D json.RawMessage `json:"d"`
		}
		if json.Unmarshal(msg, &m) != nil {
			return
		}
		switch m.T {
		case "hello", "pong":
			return
		}
		k.c.forwardEvent(LocalID, m.T, m.D)
	})
	k.vmu.Lock()
	k.vconn = conn
	k.vmu.Unlock()
	go func() {
		<-conn.Done()
		if k.closed.Load() {
			return
		}
		k.c.log.Warn("本机实时连接被关闭（界面处理事件太慢），重新登记")
		time.Sleep(100 * time.Millisecond)
		if !k.closed.Load() {
			k.attach()
		}
	}()
}

func (k *localKernel) conn() *realtime.Conn {
	k.vmu.Lock()
	defer k.vmu.Unlock()
	return k.vconn
}

// endpoint 本机的 HTTP 入口（进程内）。
func (k *localKernel) endpoint() *endpoint {
	return &endpoint{id: LocalID, base: "http://localhost", client: k.client, decorate: func(r *http.Request) {
		r.Header.Set("User-Agent", "Lemi-Desktop/"+version.Version)
		r.Header.Set("X-Requested-With", "lemi")
		if c := k.conn(); c != nil {
			r.Header.Set("X-Lemi-Conn", c.ID)
		}
	}}
}

// close 停止对外服务、断开进程内连接、停止后台任务、写元数据库快照、关闭全部服务（回滚未提交事务、关闭连接池）。
func (k *localKernel) close() {
	k.closed.Store(true)
	k.svc.shutdown()
	if c := k.conn(); c != nil {
		c.Close()
	}
	k.cancel()
	k.wait()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := k.app.Store.Snapshot(ctx, k.app.Cfg.Path("snapshots"), 3); err != nil {
		k.c.log.Warn("退出时写元数据库快照失败", "err", err)
	}
	k.app.Close()
}
