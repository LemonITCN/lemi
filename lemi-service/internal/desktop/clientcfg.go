package desktop

import (
	"encoding/json"
	"errors"
	"math"
	"os"
	"strings"
	"sync"
)

// client.json（docs/desktop.md §9.6）：客户端设置与远程服务器清单，不含任何密钥（令牌与指纹在 secrets.db）。

// serverConfig 是一台远程服务器的配置。
type serverConfig struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Color    string `json:"color,omitempty"`
	Username string `json:"username,omitempty"` // 最近一次登录用的用户名（登录框预填）
	AddedAt  int64  `json:"added_at"`
}

type clientFile struct {
	Version  int            `json:"version"`
	Settings map[string]any `json:"settings"`
	Servers  []serverConfig `json:"servers"`
}

type clientConfig struct {
	path string
	mu   sync.Mutex
	f    clientFile
}

// 自由存放的设置键：界面自己的布局与标签（按服务器 + 工作空间、按服务器 + 连接 + 库），核心不解析内容，
// 合并时只合并第一层（值为 null 删除该键）。
var freeformSettings = map[string]bool{"tabs": true, "layouts": true, "ui": true}

// zoomLevels 与网页版一致（lemi-console/src/lib/zoom.ts）。
var zoomLevels = []float64{0.67, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2}

func defaultSettings() map[string]any {
	return map[string]any{
		"lang":  "",       // "" 跟随系统 | zh-CN | en
		"theme": "system", // system | light | dark
		"zoom":  1.0,
		"editor": map[string]any{
			"font": "", "font_size": 13.0, "tab_size": 2.0, "word_wrap": false, "line_numbers": true,
		},
		"grid": map[string]any{
			"font_size": 13.0, "row_height": 24.0, "page_size": 500.0, "null_text": "NULL", "date_format": "",
		},
		"close_action": "", // "" 按平台默认（开着对外服务时首次关窗询问）| quit | dock | menubar | tray
		"confirm_quit": true,
		"restore_tabs": true,
		"check_update": true,
		"last_server":  "local",
		"recent_files": []any{},
		"tabs":         map[string]any{},
		"layouts":      map[string]any{},
		"ui":           map[string]any{},
	}
}

const maxSettingsBytes = 4 << 20

func loadClientConfig(path string) (*clientConfig, error) {
	c := &clientConfig{path: path, f: clientFile{Version: 1, Settings: defaultSettings()}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	var f clientFile
	if err := json.Unmarshal(b, &f); err != nil {
		// 文件坏了：留一份备份，从默认值开始（不能因为设置文件坏了就打不开客户端）
		_ = os.Rename(path, path+".broken")
		return c, Tf("client.json 格式错误，已改名为 client.json.broken 并使用默认设置：%v", err)
	}
	merged := defaultSettings()
	mergeSettings(merged, f.Settings)
	if err := validateSettings(merged, ""); err != nil {
		merged = defaultSettings()
	}
	c.f.Settings = merged
	c.f.Servers = f.Servers
	return c, nil
}

func (c *clientConfig) saveLocked() error {
	b, err := json.MarshalIndent(c.f, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(c.path, b, 0o600)
}

// settingString 读一个顶层的字符串设置（不复制整份设置），不是字符串时为空。
func (c *clientConfig) settingString(key string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, _ := c.f.Settings[key].(string)
	return s
}

// settingBool 读一个顶层的布尔设置（不复制整份设置），不是布尔值时用 def。
func (c *clientConfig) settingBool(key string, def bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.f.Settings[key].(bool); ok {
		return v
	}
	return def
}

// settings 返回设置的副本。
func (c *clientConfig) settings() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	return deepCopy(c.f.Settings).(map[string]any)
}

// setSettings 部分更新：对象逐字段合并（tabs / layouts / ui 只合并第一层），数组整体替换，null 恢复默认。
func (c *clientConfig) setSettings(patch map[string]any, ui string) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	next := deepCopy(c.f.Settings).(map[string]any)
	mergeSettings(next, deepCopy(patch).(map[string]any))
	if err := validateSettings(next, ui); err != nil {
		return nil, err
	}
	if b, _ := json.Marshal(next); len(b) > maxSettingsBytes {
		return nil, badRequest("设置内容太大（超过 %d MB）", maxSettingsBytes>>20)
	}
	old := c.f.Settings
	c.f.Settings = next
	if err := c.saveLocked(); err != nil {
		c.f.Settings = old
		return nil, err
	}
	return deepCopy(next).(map[string]any), nil
}

func (c *clientConfig) servers() []serverConfig {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]serverConfig(nil), c.f.Servers...)
}

// updateServers 修改服务器清单并保存；fn 返回错误时不保存。
func (c *clientConfig) updateServers(fn func(list []serverConfig) ([]serverConfig, error)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	next, err := fn(append([]serverConfig(nil), c.f.Servers...))
	if err != nil {
		return err
	}
	old := c.f.Servers
	c.f.Servers = next
	if err := c.saveLocked(); err != nil {
		c.f.Servers = old
		return err
	}
	return nil
}

func mergeSettings(dst, patch map[string]any) {
	defs := defaultSettings()
	for k, v := range patch {
		if v == nil {
			if d, ok := defs[k]; ok {
				dst[k] = d
			} else {
				delete(dst, k)
			}
			continue
		}
		pm, isObj := v.(map[string]any)
		cur, curObj := dst[k].(map[string]any)
		switch {
		case isObj && curObj && freeformSettings[k]:
			for kk, vv := range pm {
				if vv == nil {
					delete(cur, kk)
				} else {
					cur[kk] = vv
				}
			}
		case isObj && curObj:
			mergeSettings(cur, pm)
		default:
			dst[k] = v
		}
	}
}

// validateSettings 校验已知字段（未知的顶层键原样保存，方便各端存自己的东西）。
func validateSettings(s map[string]any, ui string) error {
	str := func(k string, allowed ...string) error {
		v, ok := s[k].(string)
		if !ok {
			return badRequest("设置项 %s 应为字符串", k)
		}
		for _, a := range allowed {
			if v == a {
				return nil
			}
		}
		return badRequest("设置项 %s 的值不正确：%s", k, v)
	}
	if err := str("lang", "", "zh-CN", "en"); err != nil {
		return err
	}
	if err := str("theme", "system", "light", "dark"); err != nil {
		return err
	}
	closeOK := []string{"", "quit", "dock", "menubar", "tray"}
	switch ui {
	case "macos":
		closeOK = []string{"", "quit", "dock", "menubar"}
	case "windows", "linux":
		closeOK = []string{"", "quit", "tray"}
	}
	if err := str("close_action", closeOK...); err != nil {
		return err
	}
	z, ok := toFloat(s["zoom"])
	if !ok {
		return badRequest("设置项 zoom 应为数字")
	}
	s["zoom"] = nearestZoom(z)
	for _, k := range []string{"confirm_quit", "restore_tabs", "check_update"} {
		if _, ok := s[k].(bool); !ok {
			return badRequest("设置项 %s 应为 true 或 false", k)
		}
	}
	if _, ok := s["last_server"].(string); !ok {
		return badRequest("设置项 last_server 应为字符串")
	}
	if rf, ok := s["recent_files"].([]any); !ok {
		return badRequest("设置项 recent_files 应为数组")
	} else if len(rf) > 50 {
		s["recent_files"] = rf[:50]
	}
	for _, k := range []string{"editor", "grid", "tabs", "layouts", "ui"} {
		if _, ok := s[k].(map[string]any); !ok {
			return badRequest("设置项 %s 应为对象", k)
		}
	}
	num := func(obj, k string, min, max float64) error {
		m := s[obj].(map[string]any)
		v, ok := toFloat(m[k])
		if !ok || v < min || v > max {
			return badRequest("设置项 %s.%s 应为 %g–%g 的数字", obj, k, min, max)
		}
		m[k] = v
		return nil
	}
	for _, x := range []struct {
		obj, k   string
		min, max float64
	}{{"editor", "font_size", 6, 72}, {"editor", "tab_size", 1, 16}, {"grid", "font_size", 6, 72}, {"grid", "row_height", 12, 80}, {"grid", "page_size", 1, 100000}} {
		if err := num(x.obj, x.k, x.min, x.max); err != nil {
			return err
		}
	}
	for obj, keys := range map[string][]string{"editor": {"font"}, "grid": {"null_text", "date_format"}} {
		for _, k := range keys {
			if _, ok := s[obj].(map[string]any)[k].(string); !ok {
				return badRequest("设置项 %s.%s 应为字符串", obj, k)
			}
		}
	}
	for obj, keys := range map[string][]string{"editor": {"word_wrap", "line_numbers"}} {
		for _, k := range keys {
			if _, ok := s[obj].(map[string]any)[k].(bool); !ok {
				return badRequest("设置项 %s.%s 应为 true 或 false", obj, k)
			}
		}
	}
	return nil
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int:
		return float64(x), true
	}
	return 0, false
}

func nearestZoom(z float64) float64 {
	best := 1.0
	for _, l := range zoomLevels {
		if math.Abs(l-z) < math.Abs(best-z) {
			best = l
		}
	}
	return best
}

// deepCopy 复制 JSON 形式的值（map / 切片 / 标量）。
func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, vv := range x {
			m[k] = deepCopy(vv)
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, vv := range x {
			out[i] = deepCopy(vv)
		}
		return out
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	}
	return v
}

// normalizeLang 界面语言只有 zh-CN 与 en：中文（zh、zh-Hans、zh_CN …）用 zh-CN，其余用 en。
func normalizeLang(s string) string {
	l := strings.ToLower(strings.TrimSpace(s))
	switch {
	case l == "":
		return ""
	case strings.HasPrefix(l, "zh"):
		return "zh-CN"
	}
	return "en"
}
