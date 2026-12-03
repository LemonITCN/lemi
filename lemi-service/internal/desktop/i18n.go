package desktop

import (
	"errors"
	"fmt"
	"strings"
)

// 核心自己产生的面向用户的文字（错误说明、原因、提示）按界面语言给出中文或英文（docs/desktop.md §8.1）。
// 代码里照常写中文格式串（Tf、Errf、badRequest），英文写在 enMessages 里、以中文格式串为键（键不给界面）；
// 发给界面时按生效的界面语言选格式串再填参数，参数里的 T 与 *Error 按同一种语言渲染。
// 服务端（本机内核、远程 Lemi）返回的错误原样转发，不翻译。测试检查每个中文格式串都有英文、英文里没有中文。

const langZH = "zh-CN"

// T 是一条可本地化的文字：中文格式串 + 参数。它也是 error（Error() 是中文），可以当错误层层传递。
type T struct {
	format string
	args   []any
}

// Tf 一条可本地化的文字。格式串里用 %v / %s / %d 等（不用 %w）。
func Tf(format string, a ...any) T { return T{format: format, args: a} }

// Error 中文（写日志用）。
func (t T) Error() string { return t.In(langZH) }

func (t T) String() string { return t.In(langZH) }

// Unwrap 参数里的错误（errors.Is / errors.As 能穿过 T）。
func (t T) Unwrap() []error {
	var out []error
	for _, a := range t.args {
		if e, ok := a.(error); ok {
			out = append(out, e)
		}
	}
	return out
}

// In 按语言渲染：英文取 enMessages 里的格式串（没有时用中文）。没有格式动词的格式串不填参数（英文可以省掉细节）。
func (t T) In(lang string) string {
	f := t.format
	if lang == "en" {
		if e, ok := enMessages[f]; ok {
			f = e
		}
	}
	if !strings.Contains(f, "%") {
		return f
	}
	args := make([]any, len(t.args))
	for i, a := range t.args {
		args[i] = localizeArg(a, lang)
	}
	return fmt.Sprintf(f, args...)
}

// text 把任意错误按语言变成文字：T 与 *Error（核心自己的）按语言渲染。被别的错误包着时，中文照原样（包含外层的文字），
// 英文取里面能翻译的那一层（外层多是 Go 标准库的英文说明，例如请求地址）。
func text(err error, lang string) string {
	switch v := err.(type) {
	case nil:
		return ""
	case T:
		return v.In(lang)
	case *Error:
		return v.text(lang)
	}
	if lang == "en" {
		var e *Error
		if errors.As(err, &e) {
			return e.text(lang)
		}
		var t T
		if errors.As(err, &t) {
			return t.In(lang)
		}
	}
	return err.Error()
}

func localizeArg(a any, lang string) any {
	switch v := a.(type) {
	case T:
		return v.In(lang)
	case *T:
		if v != nil {
			return v.In(lang)
		}
	case *Error:
		if v != nil {
			return v.text(lang)
		}
	case error:
		return text(v, lang)
	}
	return a
}

// hasT 结构里有没有 T。
func hasT(v any) bool {
	switch x := v.(type) {
	case T:
		return true
	case *T:
		return x != nil
	case map[string]any:
		for _, val := range x {
			if hasT(val) {
				return true
			}
		}
	}
	return false
}

// localizeValue 把结构里的 T 换成文字（错误的 extra、事件与快照里的说明），其他原样；有 T 时返回副本，不改原来的值。
func localizeValue(v any, lang string) any {
	if !hasT(v) {
		return v
	}
	switch x := v.(type) {
	case T:
		return x.In(lang)
	case *T:
		return x.In(lang)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = localizeValue(val, lang)
		}
		return out
	}
	return v
}

// localized 发给界面前按语言渲染说明与 extra（不改原来的值）；服务端的错误原样。
func (e *Error) localized(lang string) *Error {
	if e == nil || (e.msg == nil && e.Extra == nil) {
		return e
	}
	c := *e
	c.Message = e.text(lang)
	c.Extra = localizeValue(e.Extra, lang)
	return &c
}

// text 按语言给出说明。
func (e *Error) text(lang string) string {
	if e.msg != nil {
		return e.msg.In(lang)
	}
	return e.Message
}

// tr 按当前界面语言渲染。
func (c *Core) tr(t T) string { return t.In(c.effectiveLang()) }

// asT 把错误变成可本地化的文字：核心自己的说明保留中英两套；服务端的错误与其他错误的文字原样。
func asT(err error) T {
	switch v := err.(type) {
	case nil:
		return T{}
	case T:
		return v
	case *Error:
		if v.msg != nil {
			return *v.msg
		}
		return Tf("%s", v.Message)
	}
	return Tf("%v", err)
}

// plainT 原样的文字（服务端给的说明等，不翻译）。
func plainT(s string) T {
	if s == "" {
		return T{}
	}
	return Tf("%s", s)
}

// sameT 两条文字是否相同（按中文比较）。
func sameT(a, b T) bool { return a.In(langZH) == b.In(langZH) }
