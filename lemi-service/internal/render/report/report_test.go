package report

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/render/golden"
	"github.com/LemonITCN/lemi/lemi-service/internal/render/theme"
)

func sampleReport(t *testing.T) json.RawMessage {
	t.Helper()
	chartRaw, err := os.ReadFile("../chart/testdata/bar-basic.json")
	if err != nil {
		t.Fatal(err)
	}
	body := "## 概览\n\n本月订单 **1,204** 单，见下图。<script>alert(1)</script>\n\n" +
		"```lemi-chart 01aaaaaaaaaaaaaaaaaaaaaaaa```\n\n" +
		"```lemi-table 01bbbbbbbbbbbbbbbbbbbbbbbb\n各城市订单数\n```\n\n" +
		"```lemi-diagram 01cccccccccccccccccccccccc```\n\n" +
		"```mermaid\nflowchart LR\n  A[下单] --> B[支付]\n```\n\n" +
		"- [x] 已核对\n- 普通项\n\n| a | b |\n| :-: | -: |\n| 1 | 2 |\n\n" +
		"```lemi-chart 01dddddddddddddddddddddddd```\n"
	rep := map[string]any{"report": map[string]any{
		"id": "01r", "title": "月度报告 <A&B>", "body": body, "updated_at": int64(1764662400000),
		"snapshot": map[string]any{
			"charts": map[string]any{"01aaaaaaaaaaaaaaaaaaaaaaaa": json.RawMessage(chartRaw)},
			"tables": map[string]any{"01bbbbbbbbbbbbbbbbbbbbbbbb": map[string]any{"title": "城市", "columns": []any{map[string]any{"name": "city"}, map[string]any{"name": "n"}},
				"rows":  []any{[]any{"上海", "1204"}, []any{nil, map[string]any{"$bin": "AQID", "len": 3}}, []any{map[string]any{"$trunc": "长文", "len": 99}, map[string]any{"$ext": "ObjectId", "v": "65f0c0ffee0000000000abcd"}}},
				"total": 10, "truncated": true}},
			"diagrams": map[string]any{"01cccccccccccccccccccccccc": map[string]any{"title": "流程", "code": "sequenceDiagram\n  A->>B: 你好"}},
		},
	}}
	b, _ := json.Marshal(rep)
	return b
}

func TestReportHTML(t *testing.T) {
	r, err := Decode(sampleReport(t))
	if err != nil {
		t.Fatal(err)
	}
	h := HTML(r, theme.Get("light", nil), "zh-CN", time.UTC)
	golden.Assert(t, "testdata/report.html", []byte(h))
	for _, want := range []string{
		`<title>月度报告 &lt;A&amp;B&gt;</title>`, `<div class="meta">2025-12-02 08:00:00</div>`, `<h2>概览</h2>`,
		`&lt;script&gt;alert(1)&lt;/script&gt;`, `<div class="fig"><svg`,
		`<p class="cap">各城市订单数</p><div class="tbl"><table><thead><tr><th>city</th><th>n</th></tr></thead>`,
		`<td>NULL</td><td>0x(3 B)</td>`, `<td>长文…</td>`, `ObjectId(`, `<p class="note">只列出前 3 行</p>`,
		`<div class="cap">流程</div>`, `<li><span class="task">☑</span>已核对</li>`, `<th style="text-align:center">a</th>`,
		`<p class="missing">图表缺失</p>`,
	} {
		if !strings.Contains(h, want) {
			t.Errorf("缺少 %s", want)
		}
	}
	if strings.Contains(h, "<script") {
		t.Fatal("导出的 HTML 不能带脚本")
	}
	if strings.Count(h, "<svg") != 3 {
		t.Fatalf("应有 3 张内嵌 SVG（图表、图、mermaid），实际 %d", strings.Count(h, "<svg"))
	}
	// 多张 SVG 的 id 不能重复（同一页里）
	if strings.Count(h, `id="f1_`) > 0 && strings.Count(h, `id="f2_`) > 0 {
		for _, p := range []string{`id="f1_g1"`, `id="f2_g1"`} {
			if strings.Count(h, p) > 1 {
				t.Fatalf("%s 重复", p)
			}
		}
	}
	en := HTML(r, theme.Get("dark", nil), "en", time.UTC)
	if !strings.Contains(en, `<html lang="en">`) || !strings.Contains(en, "Chart missing") || !strings.Contains(en, "Showing the first 3 rows") || !strings.Contains(en, "background:#191919") {
		t.Fatal("英文与深色主题")
	}
}

func TestDecodeBare(t *testing.T) {
	r, err := Decode(json.RawMessage(`{"title":"x","body":"hi","snapshot":{}}`))
	if err != nil || r.Title != "x" {
		t.Fatalf("不带外层也能解析：%+v %v", r, err)
	}
	if _, err := Decode(json.RawMessage(`[`)); err == nil {
		t.Fatal("坏 JSON 应报错")
	}
}
