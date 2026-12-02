package mermaid

import "embed"

// 自测样例直接用金样测试的输入（testdata/*.mmd），一份数据两处用。
//
//go:embed testdata/flowchart-subgraph.mmd testdata/flowchart-shapes.mmd testdata/sequence-blocks.mmd testdata/er-attrs.mmd
//go:embed testdata/class-relations.mmd testdata/state-composite.mmd testdata/pie-showdata.mmd testdata/gantt-full.mmd
var sampleFS embed.FS

// Sample 是一个自测样例。
type Sample struct {
	Title string `json:"title"`
	Code  string `json:"code"`
}

var sampleList = []struct{ file, title string }{
	{"flowchart-subgraph", "流程图（子图）"},
	{"flowchart-shapes", "流程图（节点形状）"},
	{"sequence-blocks", "时序图"},
	{"er-attrs", "ER 图"},
	{"class-relations", "类图"},
	{"state-composite", "状态图"},
	{"pie-showdata", "饼图"},
	{"gantt-full", "甘特图"},
}

// Samples 返回自测样例：七种图各至少一个（selftest.samples）。
func Samples() []Sample {
	out := make([]Sample, 0, len(sampleList))
	for _, s := range sampleList {
		b, err := sampleFS.ReadFile("testdata/" + s.file + ".mmd")
		if err != nil {
			continue
		}
		out = append(out, Sample{Title: s.title, Code: string(b)})
	}
	return out
}
