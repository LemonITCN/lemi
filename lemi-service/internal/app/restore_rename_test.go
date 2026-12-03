package app

import (
	"fmt"
	"testing"

	"github.com/LemonITCN/lemi/lemi-service/internal/backup"
)

// 各驱动的还原方式能否改名（GET /backups/methods 的 restore_methods[].rename，docs/spec.md §23.1）与契约一致：
// 由各 Kit 的还原方式声明（RestorerRenamer），Kit 没有 Mapping 的一律不能。
func TestRestoreRenameDeclarations(t *testing.T) {
	want := map[string]map[string]map[string]bool{ // 驱动 → 备份方式 → 还原方式 → 能否改名
		"mysql":         {"mysqldump": {"mysql": true, "lemi": true}, "lemi": {"lemi": true}},
		"sqlite":        {"sqlite_file": {"sqlite_file": false}, "lemi": {"lemi": false}},
		"postgres":      {"pg_dump": {"psql": false, "lemi": true}, "lemi": {"lemi": true}},
		"mongodb":       {"mongodump": {"mongorestore": true, "lemi": true}, "lemi": {"lemi": true}},
		"redis":         {"lemi": {"lemi": true}, "commands": {"commands": true}},
		"elasticsearch": {"lemi": {"lemi": false}},
	}
	for drv, methods := range want {
		k, ok := backup.KitFor(drv)
		if !ok {
			t.Errorf("%s 没有注册备份方式", drv)
			continue
		}
		if len(k.Methods) != len(methods) {
			t.Errorf("%s 的备份方式：%v", drv, k.MethodIDs())
		}
		for mid, rs := range methods {
			m, ok := k.Method(mid)
			if !ok {
				t.Errorf("%s 没有备份方式 %s", drv, mid)
				continue
			}
			got := map[string]bool{}
			for _, r := range m.Restorers() {
				got[r.ID()] = backup.CanRename(k, r)
			}
			if fmt.Sprint(got) != fmt.Sprint(rs) {
				t.Errorf("%s 的 %s 备份：还原方式能否改名应为 %v，实际 %v", drv, mid, rs, got)
			}
		}
	}
}
