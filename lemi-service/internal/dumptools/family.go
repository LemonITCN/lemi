package dumptools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// 工具族（docs/drivers.md §8）：官方客户端工具按「族」分发，每族一个 Release 标签前缀与清单分节。
//
//	mysql     tools-mysql-<版本>      bin/mysqldump、bin/mysql（已有，Manager 的 Install / Resolve 等方法就是这一族）
//	postgres  tools-postgres-<主版本>  bin/pg_dump、bin/pg_restore、bin/psql 与依赖库（PGDG deb / EDB 二进制包提取）
//	mongo     tools-mongo-<版本>      bin/mongodump、bin/mongorestore（官方 Database Tools，静态 Go 程序）
//
// 清单 manifest.json：顶层 versions 是 mysql 族（与 CI 工作流、Docker 预装脚本兼容，格式不变）；其他族放在
// families.<族>.versions 下，每项格式与 mysql 相同（version、series、tag、files{平台: {name, sha256}}）。
// 工具包布局相同：没有顶层目录，bin/ 下是程序（Windows 为 .exe），lib/ 是依赖库。安装到 <数据目录>/tools/<族>-<版本>/<平台>/，
// Docker 预装在 $LEMI_TOOLS_PREINSTALLED/<族>-<版本>/<平台>/（只读）。
// 各族的提取工作流、清单内容与版本选择细则由对应驱动的负责人补全；这里提供清单分节、查找、下载安装与选择的通用实现。
// 每族都可以改用管理员指定的服务器上已安装的程序（custom.go），指定了就优先用它。

// FamilyManifest 是清单里一族的版本列表。
type FamilyManifest struct {
	Versions []Version `json:"versions"`
}

// Family 描述一个工具族。
type Family struct {
	// ID 族名：mysql | postgres | mongo。
	ID string
	// Name 显示名（错误信息里用），例如 pg_dump。
	Name string
	// Programs bin/ 下必须有的程序（不含 .exe）。
	Programs []string
	// Pick 按服务器产品与版本从候选版本（已按版本号升序、都有本平台的包）里选一个；为 nil 时用最新的。
	Pick func(cands []*Version, product, serverVersion string) (*Version, []string, error)
	// Verify 可选：解压后、标记安装完成前在本机检查一次（例如运行 --version），出错时不算装好。dir 是解压目录。
	Verify func(ctx context.Context, dir string, v *Version, platform string) error
	// Detect 可选：读取管理员指定程序（program 是程序名，exe 是绝对路径）的版本，并确认是这一族的程序；
	// 为 nil 时运行 --version 取第一个版本号（custom.go）。
	Detect func(ctx context.Context, program, exe string) (string, error)
}

var (
	familiesMu sync.RWMutex
	families   = map[string]*Family{
		"mysql": {ID: "mysql", Name: "mysqldump", Programs: []string{"mysqldump", "mysql"}},
		"postgres": {ID: "postgres", Name: "pg_dump", Programs: []string{"pg_dump", "pg_restore", "psql"},
			Pick: PickMinAtLeastMajor, Detect: detectPG},
		"mongo": {ID: "mongo", Name: "MongoDB Database Tools", Programs: []string{"mongodump", "mongorestore"}, Detect: DetectMongoVersion},
	}
)

// RegisterFamily 注册或替换一个工具族（驱动负责人在 init 里调整程序清单与版本选择规则时用）。
func RegisterFamily(f *Family) {
	if f == nil || f.ID == "" || len(f.Programs) == 0 {
		panic("dumptools: 工具族需要 ID 与程序清单")
	}
	familiesMu.Lock()
	defer familiesMu.Unlock()
	families[f.ID] = f
}

// FamilyByID 取工具族。
func FamilyByID(id string) (*Family, bool) {
	familiesMu.RLock()
	defer familiesMu.RUnlock()
	f, ok := families[id]
	return f, ok
}

// VersionsOf 清单里一族的版本（mysql 为顶层 versions）。
func (m *Manifest) VersionsOf(family string) []Version {
	if family == "mysql" {
		return m.Versions
	}
	if m.Families == nil {
		return nil
	}
	return m.Families[family].Versions
}

// FindIn 按版本号找一族的清单项。
func (m *Manifest) FindIn(family, version string) *Version {
	list := m.VersionsOf(family)
	for i := range list {
		if list[i].Version == version {
			return &list[i]
		}
	}
	return nil
}

// candidates 一族里有本平台包的版本，按版本号升序。
func (m *Manifest) candidates(family, platform string) []*Version {
	list := m.VersionsOf(family)
	var out []*Version
	for i := range list {
		if _, ok := list[i].Files[platform]; ok {
			out = append(out, &list[i])
		}
	}
	sort.Slice(out, func(i, j int) bool { return CompareVersions(out[i].Version, out[j].Version) < 0 })
	return out
}

// PickFamily 按族的规则为服务器选客户端版本。mysql 族沿用 Manifest.Pick。
func (m *Manifest) PickFamily(family, product, serverVersion, platform string) (*Version, []string, error) {
	if family == "mysql" {
		return m.Pick(product, serverVersion, platform)
	}
	f, ok := FamilyByID(family)
	if !ok {
		return nil, nil, fmt.Errorf("未知的工具族 %q", family)
	}
	cands := m.candidates(family, platform)
	if len(cands) == 0 {
		return nil, nil, fmt.Errorf("工具清单里没有适用于本平台（%s）的 %s", platform, f.Name)
	}
	if f.Pick == nil {
		return cands[len(cands)-1], nil, nil
	}
	return f.Pick(cands, product, serverVersion)
}

// PickMinAtLeastMajor 选主版本不低于服务器主版本的最老客户端（pg_dump 不能导出比自己新的服务器；旧服务器用最老的可用版本）。
func PickMinAtLeastMajor(cands []*Version, product, serverVersion string) (*Version, []string, error) {
	major, _ := parseServerVersion(serverVersion)
	if major == 0 {
		return nil, nil, fmt.Errorf("无法识别服务器版本 %q", serverVersion)
	}
	for _, v := range cands {
		if vm, _ := parseServerVersion(v.Version); vm >= major {
			var warns []string
			if vm > major {
				warns = append(warns, fmt.Sprintf("工具清单里没有 %d 版的客户端，改用 %s", major, v.Version))
			}
			return v, warns, nil
		}
	}
	return nil, nil, fmt.Errorf("工具清单里没有不低于服务器主版本 %d 的客户端（最新的是 %s）", major, cands[len(cands)-1].Version)
}

// FamilyTool 是一族里一套可用的客户端。
type FamilyTool struct {
	Family  string `json:"family"`
	Version string `json:"version"`
	Series  string `json:"series"`
	// Dir 安装目录（<族>-<版本>/<平台>）。
	Dir string `json:"dir"`
	// Programs 程序名 → 可执行文件路径。
	Programs map[string]string `json:"programs"`
	Source   string            `json:"source"` // bundled | preinstalled
}

// Program 取某个程序的路径（没有返回空）。
func (t *FamilyTool) Program(name string) string { return t.Programs[name] }

// FamilyDir 一族某版本某平台的安装目录。
func (m *Manager) FamilyDir(family, version, platform string) string {
	return filepath.Join(m.Dir, family+"-"+version, platform)
}

func familyToolAt(f *Family, dir string, v *Version, platform string, needMarker bool) *FamilyTool {
	t := &FamilyTool{Family: f.ID, Version: v.Version, Series: v.Series, Dir: dir, Programs: map[string]string{}, Source: "bundled"}
	for _, name := range f.Programs {
		p := filepath.Join(dir, "bin", exeName(name, platform))
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
			return nil
		}
		t.Programs[name] = p
	}
	if needMarker {
		if _, err := os.Stat(filepath.Join(dir, ".lemi-ok")); err != nil {
			return nil
		}
	}
	return t
}

// InstalledFamily 已安装的一套客户端（数据目录里下载的优先，再看预装目录）；没有返回 nil。
func (m *Manager) InstalledFamily(family string, v *Version, platform string) *FamilyTool {
	f, ok := FamilyByID(family)
	if !ok {
		return nil
	}
	if t := familyToolAt(f, m.FamilyDir(family, v.Version, platform), v, platform, true); t != nil {
		return t
	}
	if m.Preinstalled != "" {
		if t := familyToolAt(f, filepath.Join(m.Preinstalled, family+"-"+v.Version, platform), v, platform, false); t != nil {
			t.Source = "preinstalled"
			return t
		}
	}
	return nil
}

// InstallFamily 下载、校验 SHA-256 并安全解压一族的一个版本（已安装则直接返回）。下载地址 <BaseURL>/<tag>/<文件名>。
func (m *Manager) InstallFamily(ctx context.Context, family string, v *Version, platform string, progress func(done, total int64)) (*FamilyTool, error) {
	f, ok := FamilyByID(family)
	if !ok {
		return nil, fmt.Errorf("未知的工具族 %q", family)
	}
	file, ok := v.Files[platform]
	if !ok {
		return nil, fmt.Errorf("%s %s 没有本平台（%s）的工具包", f.Name, v.Version, platform)
	}
	l := m.lock(family + "/" + v.Version + "/" + platform)
	l.Lock()
	defer l.Unlock()
	if t := m.InstalledFamily(family, v, platform); t != nil {
		return t, nil
	}
	if err := os.MkdirAll(m.Dir, 0o700); err != nil {
		return nil, err
	}
	tmpDir, err := os.MkdirTemp(m.Dir, ".download-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)
	archive := filepath.Join(tmpDir, "pkg")
	if err := m.download(ctx, v.Tag, file, archive, progress); err != nil {
		return nil, err
	}
	stage := filepath.Join(tmpDir, "stage")
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return nil, err
	}
	if strings.HasSuffix(file.Name, ".zip") {
		err = extractZip(archive, stage)
	} else {
		err = extractTarGz(archive, stage)
	}
	if err != nil {
		return nil, fmt.Errorf("解压 %s 工具包失败：%w", f.Name, err)
	}
	for _, name := range f.Programs {
		p := filepath.Join(stage, "bin", exeName(name, platform))
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%s 工具包里缺少 bin/%s", f.Name, exeName(name, platform))
		}
		_ = os.Chmod(p, 0o755)
	}
	if f.Verify != nil {
		if err := f.Verify(ctx, stage, v, platform); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(stage, ".lemi-ok"), []byte(file.SHA256+"\n"), 0o600); err != nil {
		return nil, err
	}
	final := m.FamilyDir(family, v.Version, platform)
	_ = os.RemoveAll(final)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return nil, err
	}
	if err := os.Rename(stage, final); err != nil {
		return nil, err
	}
	t := m.InstalledFamily(family, v, platform)
	if t == nil {
		return nil, fmt.Errorf("安装 %s 后找不到程序", f.Name)
	}
	return t, nil
}

// ResolveFamily 为服务器选一族里的一套客户端：管理员指定了程序就用它（Source 为 custom）；否则按族的规则选版本，
// 没装且 autoInstall 时下载安装。mysql 族请用 Resolve。
func (m *Manager) ResolveFamily(ctx context.Context, family, product, serverVersion string, autoInstall bool, progress func(done, total int64)) (*FamilyTool, []string, error) {
	if family == "mysql" {
		return nil, nil, errors.New("mysql 族请用 Resolve")
	}
	if progs := m.customPrograms(family); progs != nil {
		t, err := CustomFamilyTool(ctx, family, progs)
		if err != nil {
			return nil, nil, fmt.Errorf("系统设置里指定的客户端不可用：%w", err)
		}
		if t != nil {
			return t, nil, nil
		}
	}
	platform, err := Platform()
	if err != nil {
		return nil, nil, err
	}
	v, warns, err := m.Manifest.PickFamily(family, product, serverVersion, platform)
	if err != nil {
		return nil, warns, err
	}
	if t := m.InstalledFamily(family, v, platform); t != nil {
		return t, warns, nil
	}
	if !autoInstall {
		return nil, warns, fmt.Errorf("%s %s 尚未下载", family, v.Version)
	}
	t, err := m.InstallFamily(ctx, family, v, platform, progress)
	return t, warns, err
}

// AvailableFamily 当前平台是否可能用这一族（管理员指定了程序，或清单里有本平台的包）。
func (m *Manager) AvailableFamily(family string) (bool, string) {
	if family == "mysql" {
		return m.Available()
	}
	f, ok := FamilyByID(family)
	if !ok {
		return false, fmt.Sprintf("未知的工具族 %q", family)
	}
	if m.customPrograms(family) != nil {
		return true, ""
	}
	platform, err := Platform()
	if err != nil {
		return false, err.Error()
	}
	if len(m.Manifest.candidates(family, platform)) > 0 {
		return true, ""
	}
	return false, fmt.Sprintf("工具清单里还没有本平台（%s）的 %s，请改用 Lemi 自研导出器，或由实例管理员指定服务器上已安装的 %s", platform, f.Name, f.Name)
}

// RemoveFamily 删除一族某版本的安装（所有平台）。
func (m *Manager) RemoveFamily(family, version string) error {
	if _, ok := FamilyByID(family); !ok || !validVersion(version) {
		return errors.New("工具族或版本号不正确")
	}
	return os.RemoveAll(filepath.Join(m.Dir, family+"-"+version))
}

// StatusFamily 列出一族清单里的全部版本与安装情况（mysql 族用 Status）。
func (m *Manager) StatusFamily(family string) (platform string, platformErr error, list []VersionStatus) {
	platform, platformErr = Platform()
	vs := m.Manifest.VersionsOf(family)
	for i := range vs {
		v := &vs[i]
		st := VersionStatus{Version: v.Version, Series: v.Series}
		if f, ok := v.Files[platform]; ok && platformErr == nil {
			st.Available, st.File = true, f.Name
			if t := m.InstalledFamily(family, v, platform); t != nil {
				st.Installed, st.Source = true, t.Source
				st.SizeBytes = dirSize(t.Dir)
			}
		}
		list = append(list, st)
	}
	return
}
