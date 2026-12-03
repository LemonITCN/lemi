package conns

import (
	"encoding/json"
	"strings"
	"testing"
)

// Change 的解码与 web.ReadJSON 相同（数字为 json.Number），另外留下原始 JSON 交给驱动保序解析（driver.DataChange.Raw）。
func TestChangeKeepsRaw(t *testing.T) {
	body := `{"db": "0", "table": "k", "changes": [{"op": "update", "set": {"json": {"$json": {"b": 1.50, "a": [2]}}}}, null]}`
	var req ApplyRequest
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&req); err != nil {
		t.Fatal(err)
	}
	if len(req.Changes) != 2 || req.Changes[0].Op != "update" {
		t.Fatalf("解码不对：%+v", req)
	}
	inner := req.Changes[0].Set["json"].(map[string]any)["$json"].(map[string]any)
	if n, ok := inner["b"].(json.Number); !ok || n.String() != "1.50" {
		t.Fatalf("数字应解成 json.Number：%T %v", inner["b"], inner["b"])
	}
	if raw := string(req.Changes[0].raw); raw != `{"op": "update", "set": {"json": {"$json": {"b": 1.50, "a": [2]}}}}` {
		t.Fatalf("原始 JSON 应原样保留：%s", raw)
	}
	if req.Changes[1].Op != "" || req.Changes[1].Set != nil {
		t.Fatalf("null 的修改应为空：%+v", req.Changes[1])
	}
}
