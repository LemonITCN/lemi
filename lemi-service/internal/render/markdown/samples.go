package markdown

import _ "embed"

//go:embed testdata/sample.md
var sample string

// Sample 返回覆盖全部块与行内元素的示例 Markdown（selftest.samples 用；同时是金样测试 testdata/sample.md 的输入）。
func Sample() string { return sample }
