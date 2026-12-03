package lang

import (
	"strings"
	"testing"
	"time"
)

// 病态输入不能出现平方以上的耗时（模糊测试曾发现 PG 运算符连写 3000 个 + 要 2.5 秒）。
func TestPathologicalInputsFast(t *testing.T) {
	inputs := []string{
		"\x00\x17\xcf" + strings.Repeat("+", 5000) + "\xaf",
		"SELECT " + strings.Repeat("(", 3000) + "1" + strings.Repeat(")", 3000),
		"SELECT " + strings.Repeat("CASE WHEN a THEN ", 500) + "1" + strings.Repeat(" END", 500),
		strings.Repeat("db.c.find().sort({a: 1})", 300),
		strings.Repeat("# c\nGET a\n", 3000),
		strings.Repeat("// c\nGET a\n{\"a\": [1, {\"b\": 2}]}\n", 2000),
		strings.Repeat("'", 5001),
	}
	// 单独跑全部用例不到 1 秒；全量测试时几十个包并行抢 CPU，单个用例会慢到 2 秒左右。
	// 平方级的退化在这些长度上是 7 秒以上（3000 个 + 曾要 2.5 秒，这里是 5000 个），3 秒的上限既不误报也能抓到。
	limit := 3 * time.Second
	if raceEnabled {
		limit *= 20
	}
	for i, in := range inputs {
		for _, l := range Languages() {
			start := time.Now()
			Tokens(l, in, -1, -1)
			Format(l, in, FormatOptions{})
			Complete(l, in, len(in)/2, nil, true)
			SignatureAt(l, in, len(in)/2)
			if el := time.Since(start); el > limit {
				t.Errorf("用例 %d（%s）用了 %v", i, l, el)
			}
		}
	}
}
