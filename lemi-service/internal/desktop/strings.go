package desktop

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"sort"
	"strings"
	"sync"
)

// 文案（docs/desktop.md §8.1）。internal/desktop/strings/ 下按文件合并：
//
//	web.<lang>.json       网页版词条（go run ./internal/desktop/strings/gen 从 lemi-console/src/i18n 生成，不要手改）
//	desktop.<lang>.json   客户端通用文案（服务器管理、登录、对外服务、关闭窗口行为等）
//	<ui>.<lang>.json      三端界面各自的文案（macos / windows / linux，由各端维护；存在才合并）
//
// 合并顺序：web → desktop → <ui>，后面的覆盖前面的；英文缺的键退回中文。
// 带平台后缀的键（例如 settings.close.tray.windows）在合并时同时写到不带后缀的键上（只取 hello 里 ui 对应的平台），
// 界面直接取不带后缀的键即可；带后缀的原键也保留。

//go:generate go run ./strings/gen

//go:embed strings/*.json
var stringsFS embed.FS

// Langs 支持的界面语言。
var Langs = []string{"zh-CN", "en"}

// UIs 三端界面。
var UIs = []string{"macos", "windows", "linux"}

type stringSet struct {
	Strings map[string]string
	Hash    string
}

type stringTable struct {
	fsys  fs.FS
	mu    sync.Mutex
	cache map[string]*stringSet
}

func newStringTable(fsys fs.FS) *stringTable {
	if fsys == nil {
		sub, _ := fs.Sub(stringsFS, "strings")
		fsys = sub
	}
	return &stringTable{fsys: fsys, cache: map[string]*stringSet{}}
}

// get 返回合并后的文案（lang 只能是 zh-CN / en；ui 为空时不合并平台文件、不处理平台后缀）。
func (t *stringTable) get(lang, ui string) (*stringSet, error) {
	if lang != "en" {
		lang = "zh-CN"
	}
	switch ui {
	case "macos", "windows", "linux":
	default:
		ui = ""
	}
	key := lang + "|" + ui
	t.mu.Lock()
	defer t.mu.Unlock()
	if s, ok := t.cache[key]; ok {
		return s, nil
	}
	m, err := t.layer("zh-CN", ui)
	if err != nil {
		return nil, err
	}
	if lang == "en" {
		en, err := t.layer("en", ui)
		if err != nil {
			return nil, err
		}
		for k, v := range en {
			m[k] = v
		}
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
		h.Write([]byte(m[k]))
		h.Write([]byte{0})
	}
	s := &stringSet{Strings: m, Hash: hex.EncodeToString(h.Sum(nil))[:16]}
	t.cache[key] = s
	return s, nil
}

// layer 一种语言的 web → desktop → <ui> 合并结果，平台后缀在这一层内解析（不跨语言，避免中英混用）。
func (t *stringTable) layer(lang, ui string) (map[string]string, error) {
	m := map[string]string{}
	files := []string{"web." + lang + ".json", "desktop." + lang + ".json"}
	if ui != "" {
		files = append(files, ui+"."+lang+".json")
	}
	for _, name := range files {
		b, err := fs.ReadFile(t.fsys, name)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue // 平台文件可以没有
			}
			return nil, err
		}
		var kv map[string]string
		if err := json.Unmarshal(b, &kv); err != nil {
			return nil, Errf(CodeInternal, "文案文件 %s 格式错误：%v", path.Join("strings", name), err)
		}
		for k, v := range kv {
			m[k] = v
		}
	}
	if ui != "" {
		suffix := "." + ui
		over := map[string]string{}
		for k, v := range m {
			if base, ok := strings.CutSuffix(k, suffix); ok && base != "" {
				over[base] = v
			}
		}
		for k, v := range over {
			m[k] = v
		}
	}
	return m, nil
}
