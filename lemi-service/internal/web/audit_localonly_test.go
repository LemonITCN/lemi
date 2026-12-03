package web_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
	"github.com/LemonITCN/lemi/lemi-service/internal/ids"
)

// TestAuditHidesLocalOnly 网络会话（包括实例管理员）的审计检索与导出看不到本机文件连接的记录（连接删了以后也一样）；
// 进程内的本机所有者能看全部（docs/desktop.md §5.3）。
func TestAuditHidesLocalOnly(t *testing.T) {
	e := newEnv(t)
	admin, _ := login(t, e)
	owner := localOwner(t, e, ownerPass())
	ctx := context.Background()
	wsList, _ := e.acc.MyWorkspaces(ctx, owner)
	var ws string
	for _, w := range wsList {
		if w.MyRole == accounts.WSOwner {
			ws = w.ID
		}
	}
	now := time.Now().UnixMilli()
	mk := func(name string, local bool) string {
		id := ids.New()
		if _, err := e.st.Exec(ctx, `INSERT INTO connections (id, workspace_id, name, driver, created_at, updated_at, local_only) VALUES (?,?,?,?,?,?,?)`,
			id, ws, name, "sqlite", now, now, local); err != nil {
			t.Fatal(err)
		}
		return id
	}
	normal, local, gone := mk("normal", false), mk("local", true), mk("gone", true)
	for id, target := range map[string]string{normal: "normal-sql", local: "local-sql", gone: "gone-sql"} {
		e.web.Audit.Record(audit.Entry{Action: "sql.execute", WorkspaceID: ws, ConnectionID: id, Target: target, OK: true, Source: audit.SrcUI}, nil)
	}
	// 记录之后连接马上被删：是否本机文件连接在记录的那一刻就定了
	if _, err := e.st.Exec(ctx, `DELETE FROM connections WHERE id = ?`, gone); err != nil {
		t.Fatal(err)
	}
	e.web.Audit.Flush()
	visible := func(body string) (bool, bool, bool) {
		return strings.Contains(body, "normal-sql"), strings.Contains(body, "local-sql"), strings.Contains(body, "gone-sql")
	}
	get := func(path string) string {
		req, _ := http.NewRequest("GET", e.srv.URL+path, nil)
		resp, err := admin.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			t.Fatalf("%s：%d %s", path, resp.StatusCode, b)
		}
		return string(b)
	}
	// 检索、空间检索、两种导出、按连接 ID 与按文字找：网络会话都看不到
	for _, p := range []string{"/api/v1/admin/audit?action=sql.", "/api/v1/workspaces/" + ws + "/audit?action=sql.", "/api/v1/admin/audit/export.csv?action=sql.",
		"/api/v1/workspaces/" + ws + "/audit/export.csv", "/api/v1/admin/audit?connection_id=" + local, "/api/v1/admin/audit?q=local-sql"} {
		body := get(p)
		n, l, g := visible(body)
		wantNormal := !strings.Contains(p, "connection_id=") && !strings.Contains(p, "q=")
		if l || g || (wantNormal && !n) {
			t.Fatalf("网络会话的审计不应有本机文件连接的记录：%s → %s", p, body)
		}
	}
	if csvBody := get("/api/v1/admin/audit/export.csv?action=sql."); !strings.HasPrefix(csvBody, "\xef\xbb\xbfid,time,") {
		t.Fatalf("CSV 格式：%.80q", csvBody)
	}
	// 进程内的本机所有者看全部
	h := e.web.LocalHandler(owner.ID)
	for _, p := range []string{"/api/v1/admin/audit?action=sql.", "/api/v1/admin/audit/export.csv?action=sql.", "/api/v1/workspaces/" + ws + "/audit?action=sql."} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "http://localhost"+p, nil))
		if n, l, g := visible(rec.Body.String()); rec.Code != 200 || !n || !l || !g {
			t.Fatalf("本机所有者应看到全部记录：%s %d %s", p, rec.Code, rec.Body.String())
		}
	}
	// 删除本机文件连接本身的记录（连接先删后记）：调用方直接标上 LocalOnly
	e.web.Audit.Record(audit.Entry{Action: "connection.delete", WorkspaceID: ws, ConnectionID: gone, Target: "gone-deleted", LocalOnly: true, Source: audit.SrcUI}, nil)
	e.web.Audit.Flush()
	if body := get("/api/v1/admin/audit?action=connection."); strings.Contains(body, "gone-deleted") {
		t.Fatalf("删除本机文件连接的记录也不应出现：%s", body)
	}
	// 表格软件的公式注入：以 = 开头的单元格前面加 '
	e.web.Audit.Record(audit.Entry{Action: "sql.execute", WorkspaceID: ws, ConnectionID: normal, Target: "=HYPERLINK(\"x\")", Source: audit.SrcUI}, nil)
	e.web.Audit.Flush()
	if body := get("/api/v1/admin/audit/export.csv?action=sql."); !strings.Contains(body, `'=HYPERLINK`) {
		t.Fatalf("CSV 应转义公式：%s", body)
	}
}
