package desktop

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/LemonITCN/lemi/lemi-service/internal/apperr"
)

// 核心自己的错误码（docs/desktop.md §4.1）；服务端接口的错误码原样透传（spec §18）。
const (
	CodeCoreNotReady       = "core_not_ready"      // 本机内核还没启动好（或启动失败，message 是原因）
	CodeServerUnknown      = "server_unknown"      // 没有这台服务器
	CodeServerOffline      = "server_offline"      // 连不上服务器（网络错误、实时通道断开）
	CodeAuthRequired       = "auth_required"       // 需要登录或会话已失效
	CodeTLSUntrusted       = "tls_untrusted"       // 证书不受信或与固定的指纹不同
	CodeVersionUnsupported = "version_unsupported" // 服务器版本低于 MinServerVersion
	CodeBadRequest         = "bad_request"         // 参数不正确、未知方法
	CodeCanceled           = "canceled"            // 被 cancel 取消
	CodeIOError            = "io_error"            // 本机文件读写失败
	CodeTimeout            = "timeout"             // 超过 timeout_ms
	CodeNotImplemented     = "not_implemented"     // 方法存在但这个构建里没有实现（例如渲染引擎没接上）
	CodeInternal           = "internal"            // 核心内部错误

	// 客户端在线升级（§11.4）
	CodeUpdateFailed       = "update_failed"        // 查询或下载失败（网络、GitHub 限流等，message 是原因）
	CodeUpdateUnavailable  = "update_unavailable"   // 没有可装的新版本：已是最新、不接受降级、没有本平台的包、这种安装方式不能在线升级
	CodeUpdateBadSignature = "update_bad_signature" // 发布签名无效、清单里没有这个包、SHA-256 不一致（文件已删除）
)

// Error 是 RPC 错误：{"code","message","status","extra"}。
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Status  int    `json:"status,omitempty"`
	Extra   any    `json:"extra,omitempty"`
	// msg 核心自己的说明：发给界面时按界面语言渲染（i18n.go）；服务端转来的错误没有，Message 原样转发
	msg *T
}

func (e *Error) Error() string { return e.Message }

// Errf 创建 RPC 错误。format 是中文格式串，英文在 enMessages 里（i18n.go）。
func Errf(code, format string, a ...any) *Error {
	t := Tf(format, a...)
	return &Error{Code: code, Message: t.In(langZH), msg: &t}
}

// errT 用一条可本地化的文字创建 RPC 错误。
func errT(code string, t T) *Error { return &Error{Code: code, Message: t.In(langZH), msg: &t} }

func badRequest(format string, a ...any) *Error { return Errf(CodeBadRequest, format, a...) }

// toRPCError 把任意错误转成 RPC 错误。渲染引擎等注入的方法可以返回 *Error 或 *apperr.Error（apperr.Bad 等）。
func toRPCError(err error) *Error {
	if err == nil {
		return nil
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	if ae, ok := apperr.As(err); ok {
		return &Error{Code: ae.Code, Message: ae.Message, Status: ae.Status, Extra: ae.Extra}
	}
	var tu *TLSUntrustedError
	if errors.As(err, &tu) {
		return tu.rpcError()
	}
	switch {
	case errors.Is(err, context.Canceled):
		return Errf(CodeCanceled, "已取消")
	case errors.Is(err, context.DeadlineExceeded):
		return Errf(CodeTimeout, "超时")
	}
	var pe *fs.PathError
	if errors.As(err, &pe) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) {
		return Errf(CodeIOError, "%v", err)
	}
	// 核心自己的说明（T）按界面语言渲染，其他错误的文字原样
	return Errf(CodeInternal, "%v", err)
}
