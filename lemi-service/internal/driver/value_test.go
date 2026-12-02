package driver

import (
	"math"
	"strconv"
	"testing"
)

// 浮点按 JavaScript 的口径出文本：常见范围用普通小数，极大极小才用科学计数法，且都往返精确。
func TestFormatFloat(t *testing.T) {
	cases := map[float64]string{
		0:            "0",
		4234529.52:   "4234529.52",
		-1442829.56:  "-1442829.56",
		0.1:          "0.1",
		1e-7:         "0.0000001",
		1e20:         "100000000000000000000",
		1e21:         "1e+21",
		1.5e-8:       "1.5e-08",
		math.Inf(1):  "Infinity",
		math.Inf(-1): "-Infinity",
	}
	for f, want := range cases {
		if got := FormatFloat(f); got != want {
			t.Errorf("FormatFloat(%v) = %q，期望 %q", f, got, want)
		}
	}
	if FormatFloat(math.NaN()) != "NaN" {
		t.Error("NaN")
	}
	for _, f := range []float64{4234529.52, 1.0 / 3, 123456789.123456789, 9.999999999999999e20, 1.2345e-7} {
		back, err := strconv.ParseFloat(FormatFloat(f), 64)
		if err != nil || back != f {
			t.Errorf("%v 往返不一致：%q", f, FormatFloat(f))
		}
	}
	if got := EncodeCell(float32(1442829.5), "float", 0); got != "1442829.5" {
		t.Errorf("float32 编码 %v", got)
	}
}
