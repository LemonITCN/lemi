// Package golden 是公共引擎金样测试的工具：testdata 里放期望输出（SVG、JSON、格式化结果），
// `go test ./internal/render/... -update` 重新生成。render 下所有带测试的包都要引用本包（-update 参数在这里注册）。
//
// 比较时数值允许 ±0.02 的误差：不同 CPU（例如 arm64 的乘加融合）上浮点舍入到两位小数可能差 0.01。
package golden

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

var update = flag.Bool("update", false, "重新生成 testdata 里的金样文件")

// Updating 是否在重新生成金样。
func Updating() bool { return *update }

// Assert 比较 got 与金样文件 path；-update 时写入 path。
func Assert(t testing.TB, path string, got []byte) {
	t.Helper()
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读不到金样 %s（用 go test -update 生成）：%v", path, err)
	}
	if !Equal(want, got) {
		at := firstDiff(want, got)
		t.Errorf("与金样 %s 不一致（第 %d 字节附近）：\n期望 …%s…\n实际 …%s…\n确认改动正确后用 go test -update 重新生成", path, at, around(want, at), around(got, at))
	}
}

func around(b []byte, at int) string {
	lo := max(0, at-60)
	hi := min(len(b), at+60)
	return string(b[lo:hi])
}

func firstDiff(a, b []byte) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}

// Equal 比较两段文本：数值之外逐字节相同，数值差不超过 0.02；CRLF 与 LF 视为相同（Windows 检出的金样）。
func Equal(a, b []byte) bool {
	if bytes.Equal(a, b) {
		return true
	}
	a = bytes.ReplaceAll(a, []byte("\r\n"), []byte("\n"))
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	if bytes.Equal(a, b) {
		return true
	}
	ta, tb := tokens(a), tokens(b)
	if len(ta) != len(tb) {
		return false
	}
	for i := range ta {
		x, y := ta[i], tb[i]
		if x.num != y.num {
			return false
		}
		if !x.num {
			if x.s != y.s {
				return false
			}
			continue
		}
		fx, e1 := strconv.ParseFloat(x.s, 64)
		fy, e2 := strconv.ParseFloat(y.s, 64)
		if e1 != nil || e2 != nil {
			if x.s != y.s {
				return false
			}
			continue
		}
		d := fx - fy
		if d < 0 {
			d = -d
		}
		if d > 0.0201 {
			return false
		}
	}
	return true
}

type tok struct {
	s   string
	num bool
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '#' || isDigit(c)
}

func tokens(b []byte) []tok {
	var out []tok
	i := 0
	start := 0
	for i < len(b) {
		c := b[i]
		// 字母、下划线、# 开头的一串（标识符、id、十六进制颜色）整体当文本
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '#' {
			for i < len(b) && isWord(b[i]) {
				i++
			}
			continue
		}
		// 数字：可带负号与小数点
		if isDigit(c) || ((c == '-' || c == '.') && i+1 < len(b) && (isDigit(b[i+1]) || b[i+1] == '.')) {
			if start < i {
				out = append(out, tok{s: string(b[start:i])})
			}
			j := i + 1
			for j < len(b) && (isDigit(b[j]) || b[j] == '.') {
				j++
			}
			out = append(out, tok{s: string(b[i:j]), num: true})
			i = j
			start = j
			continue
		}
		i++
	}
	if start < len(b) {
		out = append(out, tok{s: string(b[start:])})
	}
	return out
}
