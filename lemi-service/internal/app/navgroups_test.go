package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/driver"
)

// legacyNavGroups 关系库旧对象树就有的分组：文案在 explorer.<分组>，其余分组在 explorer.group.<分组>
// （与网页版 lemi-console/src/lib/nav.ts 的 groupKey、客户端的 NavRules / TreeNodes 一致）。
var legacyNavGroups = map[string]bool{"tables": true, "views": true, "procedures": true, "functions": true, "triggers": true, "events": true}

// 所有驱动的对象树可能返回的分组（Info.NavGroups）在网页版与客户端的文案里都有中英文名称。
// 文案取 internal/desktop/strings/web.<语言>.json：由 lemi-console/src/i18n 生成（gen 的测试保证是最新的），网页版与三端客户端用的是同一份。
func TestNavGroupStrings(t *testing.T) {
	strs := map[string]map[string]string{}
	for _, lang := range []string{"zh-CN", "en"} {
		b, err := os.ReadFile(filepath.Join("..", "desktop", "strings", "web."+lang+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]string
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		strs[lang] = m
	}
	declared := map[string]int{}
	for _, d := range driver.All() {
		info := driver.Describe(d)
		declared[info.ID] = len(info.NavGroups)
		seen := map[string]bool{}
		for _, g := range info.NavGroups {
			if g == "" || seen[g] {
				t.Errorf("%s 的 NavGroups 有空项或重复：%v", info.ID, info.NavGroups)
			}
			seen[g] = true
			key := "explorer.group." + g
			if legacyNavGroups[g] {
				key = "explorer." + g
			}
			for _, lang := range []string{"zh-CN", "en"} {
				if strs[lang][key] == "" {
					t.Errorf("%s 的对象树分组 %s 缺少%s文案 %s（加到 lemi-console/src/i18n/%s/explorer.ts，再运行 go run ./internal/desktop/strings/gen）",
						info.ID, g, lang, key, lang)
				}
			}
		}
	}
	// 有分组文件夹的驱动都要声明（防止注册表或声明为空时测试空转）
	for _, id := range []string{"mysql", "sqlite", "postgres", "mongodb", "elasticsearch"} {
		if declared[id] == 0 {
			t.Errorf("驱动 %s 没有声明 NavGroups", id)
		}
	}
}
