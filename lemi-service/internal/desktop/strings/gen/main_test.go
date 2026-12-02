package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestParseModule(t *testing.T) {
	src := `// 注释
export default {
  ok: '确定', 'quoted-key': "双引号 \"x\"",
  /* 块注释 */ esc: 'Lemi\'s 中\x41 \u{1F600} tab\tend',
  nested: { a: 'x', deep: { b: 'y', }, },
  n: 3, flag: true,
}
`
	obj, err := ParseModule(src)
	if err != nil {
		t.Fatal(err)
	}
	flat := map[string]string{}
	flatten("m", obj, flat)
	want := map[string]string{
		"m.ok": "确定", "m.quoted-key": `双引号 "x"`, "m.esc": "Lemi's 中A 😀 tab\tend",
		"m.nested.a": "x", "m.nested.deep.b": "y", "m.n": "3", "m.flag": "true",
	}
	if len(flat) != len(want) {
		t.Fatalf("键数不对：%v", flat)
	}
	for k, v := range want {
		if flat[k] != v {
			t.Errorf("%s = %q，应为 %q", k, flat[k], v)
		}
	}
	for _, bad := range []string{
		"export default { a: `模板` }",
		"export default { ...x }",
		"export default { a: foo() }",
		"export default { a: ['x'] }",
		"export default { a: 'x', a: 'y' }",
		"const x = 1\nexport default {}",
		"export default { a: 'unterminated }",
	} {
		if _, err := ParseModule(bad); err == nil {
			t.Errorf("应报错：%s", bad)
		}
	}
}

// TestGeneratedUpToDate 已提交的 web.<lang>.json 必须与网页版词条一致（改了 lemi-console 的词条要重新生成）。
func TestGeneratedUpToDate(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Skip("找不到 lemi-console（只拷了服务端目录时跳过）")
	}
	for _, lang := range Langs {
		flat, err := Build(filepath.Join(root, "lemi-console", "src", "i18n", lang))
		if err != nil {
			t.Fatal(err)
		}
		got := Render(flat)
		old, err := os.ReadFile(filepath.Join(root, "lemi-service", "internal", "desktop", "strings", "web."+lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		// Windows 上检出时可能把换行转成了 CRLF，比较内容时不计较行尾
		if !bytes.Equal(got, bytes.ReplaceAll(old, []byte("\r\n"), []byte("\n"))) {
			t.Errorf("web.%s.json 不是最新的：在 lemi-service 目录运行 go run ./internal/desktop/strings/gen", lang)
		}
	}
}
