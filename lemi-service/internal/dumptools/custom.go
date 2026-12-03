package dumptools

// 管理员指定的客户端（docs/spec.md §23.2）：每个工具族都可以改用服务器上已安装的程序，路径按族保存在系统设置里。
// mysql 族沿用 Custom 与 Manager.Custom（旧设置键与字段 mysqldump_path / mysql_path）；其他族是「程序名 → 绝对路径」，
// 由 Manager.FamilyCustom 提供，ResolveFamily / AvailableFamily 优先使用。程序会被执行，设置接口只限实例管理员并要求二次验证。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Families 全部工具族：mysql、postgres、mongo 在前，其余按 ID 排序。
func Families() []*Family {
	familiesMu.RLock()
	out := make([]*Family, 0, len(families))
	for _, f := range families {
		out = append(out, f)
	}
	familiesMu.RUnlock()
	rank := func(id string) int {
		switch id {
		case "mysql":
			return 0
		case "postgres":
			return 1
		case "mongo":
			return 2
		}
		return 3
	}
	sort.Slice(out, func(i, j int) bool {
		if ri, rj := rank(out[i].ID), rank(out[j].ID); ri != rj {
			return ri < rj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// customPrograms 管理员为一族（mysql 以外）指定的程序路径；没有指定返回 nil。
func (m *Manager) customPrograms(family string) map[string]string {
	if m.FamilyCustom == nil || family == "mysql" {
		return nil
	}
	out := map[string]string{}
	for k, v := range m.FamilyCustom(family) {
		if v = strings.TrimSpace(v); v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// HasCustom 这一族是否由管理员指定了服务器上已安装的程序（指定了就不按清单选版本、不下载）。
func (m *Manager) HasCustom(family string) bool {
	if family == "mysql" {
		return m.Custom != nil && (m.Custom().Mysqldump != "" || m.Custom().Mysql != "")
	}
	return m.customPrograms(family) != nil
}

// CustomFamilyTool 校验并返回管理员为一族指定的程序（programs：程序名 → 绝对路径，全部为空返回 nil）。
// 这一族的程序必须全部指定；逐个运行 --version 确认是这一族的程序，版本取第一个程序的。mysql 族请用 CustomTool。
func CustomFamilyTool(ctx context.Context, family string, programs map[string]string) (*FamilyTool, error) {
	f, ok := FamilyByID(family)
	if !ok {
		return nil, fmt.Errorf("未知的工具族 %q", family)
	}
	if family == "mysql" {
		return nil, errors.New("mysql 族请用 CustomTool")
	}
	known := map[string]bool{}
	for _, name := range f.Programs {
		known[name] = true
	}
	clean := map[string]string{}
	for name, p := range programs {
		if !known[name] {
			return nil, fmt.Errorf("%s 不是 %s 里的程序（应为 %s）", name, f.Name, strings.Join(f.Programs, "、"))
		}
		if p = strings.TrimSpace(p); p != "" {
			clean[name] = p
		}
	}
	if len(clean) == 0 {
		return nil, nil
	}
	if len(clean) != len(f.Programs) {
		return nil, fmt.Errorf("请同时指定 %s 的路径", strings.Join(f.Programs, "、"))
	}
	t := &FamilyTool{Family: f.ID, Programs: clean, Source: "custom", Dir: filepath.Dir(clean[f.Programs[0]])}
	for i, name := range f.Programs {
		v, err := f.detect(ctx, name, clean[name])
		if err != nil {
			return nil, fmt.Errorf("%s：%w", name, err)
		}
		if i == 0 {
			t.Version, t.Series = v, seriesOf(v)
		}
	}
	return t, nil
}

// detect 读取管理员指定程序的版本：族有 Detect 时用它，否则运行 --version 取第一个版本号。
func (f *Family) detect(ctx context.Context, program, exe string) (string, error) {
	if f.Detect != nil {
		return f.Detect(ctx, program, exe)
	}
	out, err := runVersion(ctx, exe, nil)
	if err != nil {
		return "", err
	}
	m := reAnyVersion.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("不是可用的 %s 程序", program)
	}
	return m[1], nil
}

var reAnyVersion = regexp.MustCompile(`(\d+\.\d+(?:\.\d+){0,2})`)

// runVersion 检查路径并运行 `<程序> --version`（15 秒超时），返回输出。env 为 nil 时继承本进程的环境。
func runVersion(ctx context.Context, exe string, env []string) (string, error) {
	if !filepath.IsAbs(exe) {
		return "", errors.New("请填写程序的绝对路径")
	}
	fi, err := os.Stat(exe)
	if err != nil {
		return "", fmt.Errorf("程序不存在：%w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("不是普通文件")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	if env != nil {
		cmd.Env = env
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("运行 %s --version 失败：%v", filepath.Base(exe), err)
	}
	return string(out), nil
}

// detectPG 是 postgres 族的 Detect：输出里要有 (PostgreSQL) 与版本号（pg_dump / pg_restore / psql 都是这个格式）。
func detectPG(ctx context.Context, program, exe string) (string, error) {
	v, _, err := DetectPGVersion(ctx, exe)
	return v, err
}

var reMongoToolVer = regexp.MustCompile(`(?m)^\s*(mongo[a-z]+) version:\s*r?(\d+\.\d+(?:\.\d+)?)`)

// DetectMongoVersion 是 mongo 族的 Detect：运行 `<程序> --version`，输出第一行应为「mongodump version: 100.x.y」
// （mongorestore 同理），程序名要与 program 一致。
func DetectMongoVersion(ctx context.Context, program, exe string) (string, error) {
	out, err := runVersion(ctx, exe, nil)
	if err != nil {
		return "", err
	}
	m := reMongoToolVer.FindStringSubmatch(out)
	if m == nil {
		return "", errors.New("不是可用的 MongoDB Database Tools 程序")
	}
	if program != "" && m[1] != program {
		return "", fmt.Errorf("这是 %s，不是 %s", m[1], program)
	}
	return m[2], nil
}
