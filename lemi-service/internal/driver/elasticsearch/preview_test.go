package elasticsearch

import (
	"net/http"
	"strings"
	"testing"
)

// 修改预览里乐观并发参数的占位要原样显示，不能被 URL 编码成 %3C…%3E（界面直接显示这段文字）。
func TestPreviewPlaceholderNotEscaped(t *testing.T) {
	k := docKey{index: "logs", id: "1"}
	q := k.query("if_seq_no", seqPlaceholder, "if_primary_term", seqPlaceholder, "refresh", "wait_for")
	got := previewText(stmtText(http.MethodPost, []string{k.index, "_update", k.id}, q, []byte(`{"doc":{"a":1}}`)))
	if !strings.Contains(got, "if_seq_no=<读取时>") || !strings.Contains(got, "if_primary_term=<读取时>") || strings.Contains(got, "%3C") {
		t.Fatalf("预览文本：%s", got)
	}
}
