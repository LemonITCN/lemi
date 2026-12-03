package elasticsearch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	esdump "github.com/LemonITCN/lemi/lemi-service/internal/datadump/elasticsearch"
	"github.com/LemonITCN/lemi/lemi-service/internal/downloads"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/elasticsearch/esapi"
	"github.com/LemonITCN/lemi/lemi-service/internal/notify"
	"github.com/LemonITCN/lemi/lemi-service/internal/realtime"
	"github.com/LemonITCN/lemi/lemi-service/internal/sched"
	"github.com/LemonITCN/lemi/lemi-service/internal/settings"
	"github.com/LemonITCN/lemi/lemi-service/internal/store"
)

// 备份引擎经注册表调用 ES 的备份方式：计划、执行（压缩加密）、清单、下载为原始格式、还原校验（校验连接上的临时索引，结束时删除）、
// 还原预检（目标非空要确认）与还原。

type nopNotify struct{}

func (nopNotify) Send(ctx context.Context, ws string, ids []string, ev notify.Event) {}
func (nopNotify) CheckChannels(ctx context.Context, ws string, ids []string) error   { return nil }

func TestBackupKit(t *testing.T) {
	tgs := targets(t)
	tg := tgs[0]
	dir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "lemi.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	box, _ := crypt.New(bytes.Repeat([]byte{7}, 32))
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
	_ = os.MkdirAll(filepath.Join(dir, "sqlite"), 0o700)
	cs := conns.New(st, acc, set, box, au, log, driver.SQLiteEnv{UploadDir: filepath.Join(dir, "sqlite")})
	t.Cleanup(func() { cs.Close() })
	s := backup.New(backup.Deps{Store: st, Conns: cs, Accounts: acc, Settings: set, Box: box, Audit: au, Hub: realtime.New(log), Log: log, Notify: nopNotify{},
		Downloads: downloads.New(), DataDir: dir})
	t.Cleanup(func() { s.Close() })
	wait := func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Minute)
		for time.Now().Before(deadline) {
			if s.Active() == 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatal("等待后台任务超时")
	}

	src, err := cs.Create(ctx, ws.ID, owner.ID, &conns.Input{Name: "源集群", Driver: "elasticsearch", Params: tg.params})
	if err != nil {
		t.Fatal(err)
	}
	vc, err := cs.Create(ctx, ws.ID, owner.ID, &conns.Input{Name: "校验集群", Driver: "elasticsearch", Params: tg.params})
	if err != nil {
		t.Fatal(err)
	}
	r := open(t, tg.params)
	p := rnd("lemi-kit")
	t.Cleanup(func() { dropAll(r, p) })
	idx := p + "-orders"
	call(t, r, "PUT", idx, map[string]any{"settings": map[string]any{"number_of_replicas": 0}, "aliases": map[string]any{p + "-all": map[string]any{}}})
	var b strings.Builder
	for i := 0; i < 2500; i++ {
		fmt.Fprintf(&b, "{\"index\":{\"_index\":%q,\"_id\":\"o%d\"}}\n{\"amount\":%d.5,\"status\":%q}\n", idx, i, i, []string{"paid", "refunded"}[i%2])
	}
	bulk(t, r, b.String())
	call(t, r, "POST", idx+"/_refresh", nil)

	// 校验连接只能设给需要校验连接的驱动；ES 需要
	if err := s.SetWSSettings(ctx, ws.ID, backup.WSSettings{VerifyConnections: map[string]string{"elasticsearch": vc.ID}}); err != nil {
		t.Fatal(err)
	}
	k, ok := backup.KitFor("elasticsearch")
	if !ok || strings.Join(k.MethodIDs(), ",") != "lemi" || !k.VerifyConnection {
		t.Fatalf("备份方式注册不对：%+v", k)
	}
	if d, _ := driver.Get("elasticsearch"); strings.Join(driver.Describe(d).Methods, ",") != "lemi" {
		t.Fatal("驱动描述里的备份方式应与注册表一致")
	}
	nas := filepath.Join(dir, "nas")
	_ = os.MkdirAll(nas, 0o700)
	tgt, err := s.CreateTarget(ctx, ws.ID, owner.ID, &backup.TargetInput{Name: "nas", Kind: "local", Config: map[string]any{"path": nas}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.CreatePlan(ctx, ws.ID, owner.ID, &backup.PlanInput{ConnectionID: src.ID, Name: "es", Method: "lemi", Encrypt: true,
		Passphrase: "一个足够长的备份密码-123", Targets: []string{tgt.ID}, Schedule: sched.Spec{Kind: "manual"}})
	if err != nil {
		t.Fatal(err)
	}
	run, err := s.StartBackup(ctx, plan, "manual", 0, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	wait()
	run, _ = s.GetRun(ctx, run.ID)
	if run.Status != backup.StatusSuccess {
		t.Fatalf("备份失败：%s", run.Error)
	}
	if !strings.Contains(run.FileName, ".lemies") || run.Tool != esdump.Tool || !strings.HasSuffix(run.FileName, ".lemienc") {
		t.Fatalf("运行记录不对：%s %s", run.FileName, run.Tool)
	}
	var man backup.BackupManifest
	_ = json.Unmarshal([]byte(run.Manifest), &man)
	found := false
	for _, d := range man.Databases {
		for _, tb := range d.Tables {
			if tb.Name == idx {
				found = tb.Rows == 2500 && tb.Hash != ""
			}
		}
	}
	if man.HashAlgorithm != esapi.HashAlgorithm || len(man.Databases) != 1 || man.Databases[0].Name != "_" || !found {
		t.Fatalf("清单不对：%+v", man)
	}
	// 下载为原始格式：解密解压后的 tar
	job, err := s.DownloadJob(ctx, run, owner.ID, "sql", "")
	if err != nil {
		t.Fatal(err)
	}
	var raw bytes.Buffer
	if err := job.Write(ctx, &raw); err != nil {
		t.Fatal(err)
	}
	if job.ContentType != "application/x-tar" || !strings.HasSuffix(job.Filename, ".lemies") || !bytes.Contains(raw.Bytes(), []byte("lemies.json")) {
		t.Fatalf("下载为原始格式不对：%s %s", job.ContentType, job.Filename)
	}

	// 还原校验：结束后临时索引删干净
	if _, err := s.StartVerify(ctx, run, owner.ID); err != nil {
		t.Fatal(err)
	}
	wait()
	run, _ = s.GetRun(ctx, run.ID)
	if run.VerifyStatus != "ok" {
		t.Fatalf("还原校验失败：%s", run.VerifyDetail)
	}
	var vr backup.VerifyResult
	_ = json.Unmarshal([]byte(run.VerifyDetail), &vr)
	if !vr.TempDBDropped || vr.TablesChecked == 0 || !vr.HashChecked || len(vr.TempDatabases) == 0 {
		t.Fatalf("校验结果不对：%+v", vr)
	}
	var left struct {
		Indices []json.RawMessage `json:"indices"`
	}
	_ = esapi.Call(ctx, r, "GET", []string{"_resolve", "index", "lemi_verify_*"}, esapi.Q("expand_wildcards", "all"), nil, &left)
	if len(left.Indices) != 0 {
		t.Fatalf("校验的临时索引应删干净：%d 个", len(left.Indices))
	}

	// 还原到源连接：已有同名对象 → 要确认（输入连接名）；确认后还原，内容与备份一致
	call(t, r, "POST", idx+"/_delete_by_query?refresh=true", map[string]any{"query": map[string]any{"term": map[string]any{"status": "paid"}}})
	items, _, err := s.Precheck(ctx, run, src, nil)
	if err != nil || len(items) != 1 || !items[0].NeedConfirm || items[0].ConfirmText != src.Name {
		t.Fatalf("预检应要求确认：%+v %v", items, err)
	}
	if _, err := s.StartRestore(ctx, run, src, &backup.RestoreInput{ConnectionID: src.ID}, owner.ID); err == nil {
		t.Fatal("没有确认不能还原")
	}
	rec, err := s.StartRestore(ctx, run, src, &backup.RestoreInput{ConnectionID: src.ID, Confirm: map[string]string{"_": src.Name}}, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	wait()
	rec, _ = s.GetRestore(ctx, rec.ID)
	if rec.Status != backup.StatusSuccess || rec.Method != "lemi" {
		t.Fatalf("还原失败：%s %s", rec.Status, rec.Error)
	}
	n, h, err := esdump.HashOf(ctx, r, idx)
	var want sqldumpTable
	for _, tb := range man.Databases[0].Tables {
		if tb.Name == idx {
			want = sqldumpTable{tb.Rows, tb.Hash}
		}
	}
	if err != nil || n != want.rows || h != want.hash {
		t.Fatalf("还原后内容与备份不一致：%d/%d %v", n, want.rows, err)
	}
	var al map[string]json.RawMessage
	_ = esapi.Call(ctx, r, "GET", []string{idx, "_alias"}, nil, nil, &al)
	if !strings.Contains(string(al[idx]), p+"-all") {
		t.Fatalf("别名应还原：%s", al[idx])
	}
}

type sqldumpTable struct {
	rows int64
	hash string
}
