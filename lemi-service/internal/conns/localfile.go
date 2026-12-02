package conns

import (
	"context"
	"encoding/json"
	"errors"
	"os"

	"github.com/LemonITCN/lemi/lemi-service/internal/accounts"
	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
	"github.com/LemonITCN/lemi/lemi-service/internal/driver/sqlite"
	"github.com/LemonITCN/lemi/lemi-service/internal/web"
)

// 本机文件连接（docs/desktop.md §5.3）：原生客户端的本机内核里，SQLite 连接可以用参数
// {file_mode: "local_path", path: <绝对路径>, readonly?} 就地打开电脑上任意位置的文件。
//
//   - 只能由本机所有者经进程内通道创建或修改（请求 context 来自 web.LocalHandler）；网络请求（包括对外服务里的实例管理员）
//     提交这种参数一律 403 local_only_forbidden。
//   - 连接标记 local_only：只有本机所有者看得见（Access 对其他任何人返回 none，按 ID 访问与不存在一样 404）；
//     MCP、定时智能体任务即使以本机所有者身份也看不见（tools、oauth、tasks 里另外过滤）；健康检查与备份由内核照常执行。
//   - 同一个空间里同一个文件（真实路径相同或是同一个文件）只建一个连接，再次创建返回已有的（视图带 reused: true）。

// isLocalPathInput 这次提交的是不是本机文件连接。
func isLocalPathInput(in *Input) bool { return in.Driver == "sqlite" && sqlite.IsLocalPath(in.Params) }

// localPathParams 校验本机文件连接的参数并返回要保存的参数 JSON（path 存解析符号链接后的真实路径）。
func (s *Service) localPathParams(ctx context.Context, in *Input) (string, error) {
	if !web.IsLocalContext(ctx) {
		return "", apperr.New(403, sqlite.CodeLocalOnlyForbidden, "只有这台电脑上的 Lemi 才能创建或修改本机文件连接")
	}
	path, _ := in.Params["path"].(string)
	real, err := sqlite.ResolveLocalPath(s.sqlite, path)
	if err != nil {
		if le, ok := localFileError(err); ok {
			return "", le
		}
		return "", err
	}
	p := map[string]any{"file_mode": sqlite.FileModeLocalPath, "path": real}
	if ro, _ := in.Params["readonly"].(bool); ro {
		p["readonly"] = true
	}
	b, _ := json.Marshal(p)
	return string(b), nil
}

// localFileError 把驱动的本机文件错误转成带错误码的用户错误；不是这类错误时 ok 为 false。
func localFileError(err error) (*apperr.Error, bool) {
	var le *sqlite.LocalPathError
	if !errors.As(err, &le) {
		return nil, false
	}
	status := 400
	if le.Code == sqlite.CodeLocalOnlyForbidden {
		status = 403
	}
	return &apperr.Error{Status: status, Code: le.Code, Message: le.Message}, true
}

// findLocalConn 空间里已经打开同一个本机文件的连接（没有返回 nil）。
func (s *Service) findLocalConn(ctx context.Context, wsID, realPath string) *Connection {
	var list []Connection
	if err := s.st.Select(ctx, &list, `SELECT * FROM connections WHERE workspace_id = ? AND local_only = 1 ORDER BY created_at`, wsID); err != nil {
		return nil
	}
	fi, _ := os.Stat(realPath)
	for i := range list {
		p, _ := rawParams(&list[i])["path"].(string)
		if p == realPath {
			return &list[i]
		}
		if fi != nil {
			if ofi, err := os.Stat(p); err == nil && os.SameFile(fi, ofi) {
				return &list[i]
			}
		}
	}
	return nil
}

// isLocalOwner 用户是不是本机所有者（只带 ID 的用户对象也查得出来，例如按用户推送健康状态时）。
func (s *Service) isLocalOwner(ctx context.Context, u *accounts.User) bool {
	if u == nil {
		return false
	}
	if u.LocalOwner {
		return true
	}
	if u.ID == "" {
		return false
	}
	full, err := s.acc.UserByID(ctx, u.ID)
	return err == nil && full.LocalOwner
}
