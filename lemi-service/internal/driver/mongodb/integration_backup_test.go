package mongodb

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
	"github.com/LemonITCN/lemi/lemi-service/internal/conns"
	"github.com/LemonITCN/lemi/lemi-service/internal/crypt"
	mdump "github.com/LemonITCN/lemi/lemi-service/internal/datadump/mongodb"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/dumptools"
	"github.com/LemonITCN/lemi/lemi-service/internal/notify"
	"github.com/LemonITCN/lemi/lemi-service/internal/realtime"
	"github.com/LemonITCN/lemi/lemi-service/internal/sched"
	"github.com/LemonITCN/lemi/lemi-service/internal/settings"
	"github.com/LemonITCN/lemi/lemi-service/internal/sqldump"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
)

type nopNotify struct{}

func (nopNotify) Send(ctx context.Context, wsID string, channelIDs []string, ev notify.Event) {}
func (nopNotify) CheckChannels(ctx context.Context, wsID string, ids []string) error          { return nil }

type bkFixture struct {
	s     *backup.Service
	cs    *conns.Service
	owner *accounts.User
	ws    string
	dir   string
}

func setupBackup(t *testing.T) *bkFixture {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "lemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := crypt.New(bytes.Repeat([]byte{3}, 32))
	acc := accounts.New(st)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	au := audit.New(st, log)
	owner := &accounts.User{Username: "owner", PasswordHash: "x"}
	if err := acc.CreateUser(ctx, owner); err != nil {
		t.Fatal(err)
	}
	ws, err := acc.CreateWorkspace(ctx, "测试", "", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	set := settings.New(st)
	sys := set.System(ctx)
	sys.AllowPrivateEgress = true
	set.SetSystem(ctx, sys)
	cs := conns.New(st, acc, set, box, au, log, driver.SQLiteEnv{UploadDir: filepath.Join(dir, "sqlite")})
	t.Cleanup(func() { cs.Close() })
	tools := dumptools.NewManager(filepath.Join(dir, "tools"), "http://127.0.0.1:1")
	if src := os.Getenv("LEMI_TEST_MONGO_TOOLS"); src != "" {
		// 预装目录：<目录>/mongo-<版本>/<平台>/bin/…（指向测试环境里的官方工具）
		platform, _ := dumptools.Platform()
		v := tools.Manifest.VersionsOf("mongo")
		if len(v) > 0 {
			pre := filepath.Join(dir, "pre")
			bin := filepath.Join(pre, "mongo-"+v[len(v)-1].Version, platform, "bin")
			os.MkdirAll(bin, 0o700)
			for _, p := range []string{"mongodump", "mongorestore"} {
				name := p
				if strings.HasPrefix(platform, "windows") {
					name += ".exe"
				}
				if err := os.Symlink(filepath.Join(src, "bin", name), filepath.Join(bin, name)); err != nil {
					t.Fatal(err)
				}
			}
			tools.Preinstalled = pre
		}
	}
	s := backup.New(backup.Deps{Store: st, Conns: cs, Accounts: acc, Settings: set, Box: box, Audit: au, Hub: realtime.New(log), Log: log,
		Notify: nopNotify{}, Downloads: downloads.New(), DataDir: dir, Tools: tools})
	t.Cleanup(func() { s.Close() })
	return &bkFixture{s: s, cs: cs, owner: owner, ws: ws.ID, dir: dir}
}

func (f *bkFixture) wait(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		if f.s.Active() == 0 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("等待后台任务超时")
}

func TestIntegrationBackup(t *testing.T) {
	uri := testURI(t, false)
	direct := openConn(t, uri, nil)
	src := testDB(t, direct)
	fillSource(t, direct, src, 3000)
	f := setupBackup(t)
	ctx := context.Background()
	mk := func(name string) *conns.Connection {
		c, err := f.cs.Create(ctx, f.ws, f.owner.ID, &conns.Input{Name: name, Driver: "mongodb", Params: map[string]any{"mode": "uri", "uri": uri}})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	srcConn, verifyConn := mk("源"), mk("校验")
	if err := f.s.SetWSSettings(ctx, f.ws, backup.WSSettings{VerifyConnections: map[string]string{"mongodb": verifyConn.ID}}); err != nil {
		t.Fatal(err)
	}
	tdir := filepath.Join(f.dir, "nas")
	os.MkdirAll(tdir, 0o700)
	tg, err := f.s.CreateTarget(ctx, f.ws, f.owner.ID, &backup.TargetInput{Name: "nas", Kind: "local", Config: map[string]any{"path": tdir}})
	if err != nil {
		t.Fatal(err)
	}
	methods := []string{MethodLemi}
	if os.Getenv("LEMI_TEST_MONGO_TOOLS") != "" {
		methods = append(methods, MethodMongodump)
	}
	for _, m := range methods {
		t.Run(m, func(t *testing.T) {
			p, err := f.s.CreatePlan(ctx, f.ws, f.owner.ID, &backup.PlanInput{ConnectionID: srcConn.ID, Name: "计划-" + m, Method: m, Databases: []string{src},
				Encrypt: true, Passphrase: "一个足够长的备份密码-123", Targets: []string{tg.ID}, Schedule: sched.Spec{Kind: "manual"}})
			if err != nil {
				t.Fatal(err)
			}
			r, err := f.s.StartBackup(ctx, p, "manual", 0, f.owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.wait(t)
			if r, err = f.s.GetRun(ctx, r.ID); err != nil || r.Status != "success" {
				t.Fatalf("备份失败：%+v %v", r, err)
			}
			ext := ".lemimongo"
			if m == MethodMongodump {
				ext = ".archive"
			}
			if !strings.Contains(r.FileName, ext) {
				t.Fatalf("文件名不对：%s", r.FileName)
			}
			var man backup.BackupManifest
			json.Unmarshal([]byte(r.Manifest), &man)
			if man.HashAlgorithm != mdump.HashAlgorithm || len(man.Databases) != 1 || man.Databases[0].Views != 1 {
				t.Fatalf("清单不对：%+v", man)
			}
			tables := map[string]sqldump.TableManifest{}
			for _, tb := range man.Databases[0].Tables {
				tables[tb.Name] = tb
			}
			n, h, _ := mdump.Digest(ctx, direct.client.Database(src).Collection("rand"))
			if tables["rand"].Rows != n || tables["rand"].Hash != h || tables["big"].Rows != 3000 {
				t.Fatalf("清单里的文档数或哈希不对：%+v（源 %d %s）", tables, n, h)
			}
			// 还原校验：临时库比对后删除
			if _, err := f.s.StartVerify(ctx, r, f.owner.ID); err != nil {
				t.Fatal(err)
			}
			f.wait(t)
			r, _ = f.s.GetRun(ctx, r.ID)
			var vr backup.VerifyResult
			json.Unmarshal([]byte(r.VerifyDetail), &vr)
			if r.VerifyStatus != "ok" || !vr.HashChecked || !vr.TempDBDropped || vr.TablesChecked < 4 {
				t.Fatalf("校验不对：%s %s", r.VerifyStatus, r.VerifyDetail)
			}
			names, _ := direct.client.ListDatabaseNames(ctx, map[string]any{})
			for _, n := range names {
				if strings.HasPrefix(n, "lemi_verify_") {
					t.Fatalf("临时库没有删除：%s", n)
				}
			}
			// 还原到新库：预检（空库不用确认）→ 还原 → 内容一致
			dst := src + "_" + m[:4]
			t.Cleanup(func() { direct.client.Database(dst).Drop(context.Background()) })
			items, mp, err := f.s.Precheck(ctx, r, srcConn, map[string]string{src: dst})
			if err != nil || len(items) != 1 || items[0].NeedConfirm || mp[src] != dst {
				t.Fatalf("预检不对：%+v %v", items, err)
			}
			rec, err := f.s.StartRestore(ctx, r, srcConn, &backup.RestoreInput{ConnectionID: srcConn.ID, DatabaseMap: map[string]string{src: dst}}, f.owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.wait(t)
			if rec, _ = f.s.GetRestore(ctx, rec.ID); rec.Status != "success" {
				t.Fatalf("还原失败：%+v", rec)
			}
			sameDB(t, direct, src, dst, m == MethodLemi)
			// 再还原一次：目标非空，要确认
			items, _, _ = f.s.Precheck(ctx, r, srcConn, map[string]string{src: dst})
			if !items[0].NeedConfirm || items[0].ConfirmText != dst {
				t.Fatalf("非空目标应要求确认：%+v", items)
			}
			// mongodump 备份另用 Lemi 自己的归档还原
			if m == MethodMongodump {
				dst2 := src + "_arch"
				t.Cleanup(func() { direct.client.Database(dst2).Drop(context.Background()) })
				rec, err := f.s.StartRestore(ctx, r, srcConn, &backup.RestoreInput{ConnectionID: srcConn.ID, DatabaseMap: map[string]string{src: dst2}, Method: MethodLemi}, f.owner.ID)
				if err != nil {
					t.Fatal(err)
				}
				f.wait(t)
				if rec, _ = f.s.GetRestore(ctx, rec.ID); rec.Status != "success" || rec.Method != MethodLemi {
					t.Fatalf("Lemi 还原归档失败：%+v", rec)
				}
				sameDB(t, direct, src, dst2, true)
			}
		})
	}
}

// Info.Methods 与注册的 Kit 一致。
func TestKitMatchesInfo(t *testing.T) {
	k, ok := backup.KitFor("mongodb")
	if !ok {
		t.Fatal("没有注册 MongoDB 的备份")
	}
	if strings.Join(k.MethodIDs(), ",") != strings.Join(driver.Describe(&Driver{}).Methods, ",") || !k.VerifyConnection || !k.SelectDatabases {
		t.Fatalf("Kit 与驱动描述不一致：%v", k.MethodIDs())
	}
	if _, err := mapping([]string{"a", "b"}, map[string]string{"a": "x", "b": "x"}); err == nil {
		t.Fatal("两个库映射到同一个目标应报错")
	}
	if _, err := mapping([]string{"a"}, map[string]string{"a": "bad.name"}); err == nil {
		t.Fatal("不合法的库名应报错")
	}
	if _, err := mapping([]string{"a"}, map[string]string{"a": "admin"}); err == nil {
		t.Fatal("不能还原到系统库")
	}
}
