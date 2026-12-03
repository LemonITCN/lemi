package app

import (
	"context"

	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/mongodb"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/mysql"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/postgres"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/redis"
	_ "github.com/LemonITCN/lemi/lemi-service/internal/driver/sqlite"
)

// Conns 连接服务。
func (a *App) Conns() *conns.Service { s, _ := a.Get("conns").(*conns.Service); return s }

// Downloads 一次性下载。
func (a *App) Downloads() *downloads.Store { s, _ := a.Get("downloads").(*downloads.Store); return s }

func init() {
	Register(Module{Name: "conns", Order: 100, Init: func(a *App) error {
		dl := downloads.New()
		a.Set("downloads", dl)
		a.Web.AddMount(dl.Routes)
		conns.Downloads = dl
		conns.TmpDir = a.Cfg.Path("tmp", "imports")
		// 原生客户端的本机内核允许本机文件连接（就地打开电脑上的 SQLite 文件，docs/desktop.md §5.3），但不能打开 Lemi 自己的数据目录；
		// 服务器版只能用白名单目录与上传的文件（spec §7.4）
		env := driver.SQLiteEnv{AllowedDirs: a.Cfg.SQLite.AllowedDirs, UploadDir: a.Cfg.Path("sqlite"), LocalPaths: a.desktop}
		if a.desktop {
			env.ProtectedDirs = append([]string{a.Cfg.DataDir}, a.protected...)
		}
		s := conns.New(a.Store, a.Accounts, a.Settings, a.Box, a.Audit, a.Log, env)
		a.Set("conns", s)
		a.Web.AddMount(s.Routes)
		a.Web.AddMount(s.DumpRoutes)
		conns.Hub = a.Hub
		return nil
	}, Start: func(ctx context.Context, a *App) { a.Conns().Run(ctx) }})
}
