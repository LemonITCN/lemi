package web

import (
	"encoding/csv"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/audit"
)

// 审计导出 CSV（spec §5.6）：
//
//	GET /api/v1/admin/audit/export.csv?<与 /admin/audit 相同的条件>            实例管理员，可带 workspace_id
//	GET /api/v1/workspaces/{ws}/audit/export.csv?<与 /workspaces/{ws}/audit 相同>  空间管理员
//
// 条件与检索相同（user_id、connection_id、source、action、q、since、until），按时间倒序，最多 10 万行。
// 网络会话与检索一样看不到涉及本机文件连接的记录（docs/desktop.md §5.3）。导出本身记审计 audit.export。

const auditExportMax = 100000

var auditCSVHeader = []string{"id", "time", "username", "user_id", "workspace_id", "connection_id", "source", "action", "target", "ok", "error", "ip", "duration_ms", "detail"}

// csvCell 防止表格软件把以 = + - @ 开头的单元格当公式执行。
func csvCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func (s *Server) handleAuditExport(w http.ResponseWriter, r *http.Request, workspaceID string) error {
	q := auditQuery(r)
	q.WorkspaceID = workspaceID
	name := "lemi-audit-" + time.Now().Format("20060102-150405") + ".csv"
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.WriteHeader(200)
	_, _ = w.Write([]byte("\xef\xbb\xbf")) // 让 Excel 按 UTF-8 打开
	cw := csv.NewWriter(w)
	_ = cw.Write(auditCSVHeader)
	rows := 0
	for rows < auditExportMax {
		q.Limit = min(500, auditExportMax-rows)
		list, err := s.Audit.List(r.Context(), q)
		if err != nil {
			s.Log.Error("导出审计日志失败", "err", err)
			panic(http.ErrAbortHandler) // 响应头已经发出：断开连接，浏览器显示下载失败而不是一个不完整的文件
		}
		for _, e := range list {
			_ = cw.Write([]string{strconv.FormatInt(e.ID, 10), time.UnixMilli(e.At).Format(time.RFC3339), csvCell(e.Username), e.UserID, e.WorkspaceID,
				e.ConnectionID, e.Source, e.Action, csvCell(e.Target), strconv.FormatBool(e.OK), csvCell(e.Error), e.IP,
				strconv.FormatInt(e.DurationMS, 10), csvCell(e.Detail)})
			rows++
		}
		if len(list) < q.Limit {
			break
		}
		q.Before = list[len(list)-1].ID
	}
	cw.Flush()
	s.AuditR(r, audit.Entry{Action: "audit.export", WorkspaceID: workspaceID, OK: cw.Error() == nil}, map[string]any{"rows": rows})
	return nil
}
