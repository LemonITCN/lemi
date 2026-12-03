package erd

import (
	_ "embed"
	"encoding/json"
)

//go:embed testdata/auto.json
var sampleAuto []byte

// Sample 是自测样例：render.erd 的请求（selftest.samples；同时是金样测试 testdata/auto.json 的输入）。
type Sample struct {
	Title   string          `json:"title"`
	Request json.RawMessage `json:"request"`
}

// Samples 返回 ER 图自测样例。
func Samples() []Sample {
	return []Sample{{Title: "ER 图（自动布局）", Request: json.RawMessage(sampleAuto)}}
}
