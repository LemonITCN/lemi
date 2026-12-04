package selfupdate

// 官网发布镜像：product.lemonit.cn 的启动器每 10 分钟从 GitHub 同步 Release，最新版本的文件全部到齐后写 current.json：
//
//	{"version": "0.2.0", "tag": "v0.2.0", "dir": "0.2.0/", "notes": "…", "publishedAt": "…",
//	 "files": [{"name": "SHA256SUMS", "size": 1638}, {"name": "Lemi-0.2.0-macos-universal.dmg", "size": …}, …]}
//
// 文件在 <镜像地址><dir><name>。同时查官网与 GitHub，取版本号大的；一样新时用官网（国内访问快），
// 官网的文件下载失败时改用 GitHub 上同一个文件（Asset.Fallback）。两边都经同一把 Ed25519 公钥验签，镜像只是搬运。
// 环境变量 LEMI_UPDATE_PORTAL=off 关闭官网、=<地址> 换镜像（测试用）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/LemonITCN/lemi/lemi-service/internal/version"
)

// DefaultPortalBase 是官网的发布镜像地址。
const DefaultPortalBase = "https://product.lemonit.cn/lemi/releases/"

// GitHubDownloadBase 是 GitHub Release 文件的下载地址前缀（后接 <标签>/<文件名>）。
const GitHubDownloadBase = "https://github.com/LemonITCN/lemi/releases/download/"

// PortalBase 正式构建用的官网镜像地址：默认 DefaultPortalBase，环境变量 LEMI_UPDATE_PORTAL 可关掉（off）或换掉。
func PortalBase() string {
	v := strings.TrimSpace(os.Getenv("LEMI_UPDATE_PORTAL"))
	switch {
	case v == "":
		return DefaultPortalBase
	case strings.EqualFold(v, "off") || v == "0":
		return ""
	case !strings.HasSuffix(v, "/"):
		return v + "/"
	}
	return v
}

// fetchLatest 查询最新正式版：同时查官网镜像（设置了 PortalBase 时）与 GitHub，取版本号大的；
// 一样新时用官网的，并给每个文件填上 GitHub 的备用地址。只有一边查到时用那一边；两边都失败才报错（报 GitHub 的错）。
func (u *Updater) fetchLatest(ctx context.Context) (*Release, error) {
	if u.PortalBase == "" {
		return u.fetchGitHub(ctx)
	}
	type result struct {
		rel *Release
		err error
	}
	pc := make(chan result, 1)
	go func() {
		r, err := u.fetchPortal(ctx)
		pc <- result{r, err}
	}()
	gh, gerr := u.fetchGitHub(ctx)
	p := <-pc
	if p.err != nil && gerr != nil {
		return nil, gerr
	}
	portal := p.rel
	if p.err != nil {
		portal = nil
	}
	if gerr != nil {
		gh = nil
	}
	switch {
	case portal == nil:
		return gh, nil
	case gh == nil:
		return portal, nil
	case Compare(gh.Version, portal.Version) > 0:
		return gh, nil
	}
	if Compare(gh.Version, portal.Version) == 0 {
		for i := range portal.Assets {
			if a := gh.asset(portal.Assets[i].Name); a != nil {
				portal.Assets[i].Fallback = a.URL
				if portal.Assets[i].Size <= 0 {
					portal.Assets[i].Size = a.Size
				}
			}
		}
		for _, a := range gh.Assets { // 官网没镜像的文件用 GitHub 的
			if portal.asset(a.Name) == nil {
				portal.Assets = append(portal.Assets, a)
			}
		}
		if gh.URL != "" {
			portal.URL = gh.URL
		}
		if gh.Name != "" {
			portal.Name = gh.Name
		}
	}
	return portal, nil
}

// fetchPortal 读官网镜像的 current.json。镜像上还没有这个产品（404）时返回 (nil, nil)。
func (u *Updater) fetchPortal(ctx context.Context) (*Release, error) {
	base := u.PortalBase
	if !strings.HasPrefix(base, "https://") {
		return nil, errors.New("官网镜像地址不是 HTTPS")
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, base+"current.json", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", version.UserAgent())
	req.Header.Set("Cache-Control", "no-cache")
	resp, err := u.Client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, fmt.Errorf("检查新版本失败（官网）：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("检查新版本失败（官网）：HTTP %d", resp.StatusCode)
	}
	return parsePortal(io.LimitReader(resp.Body, 1<<20), base)
}

// parsePortal 解析 current.json，文件地址拼成 <base><dir><name>，备用地址是 GitHub 上同一个文件。
// 预发布版（版本号带 -）不算正式版，返回 (nil, nil)。
func parsePortal(r io.Reader, base string) (*Release, error) {
	var cur struct {
		Version     string    `json:"version"`
		Tag         string    `json:"tag"`
		Dir         string    `json:"dir"`
		Notes       string    `json:"notes"`
		PublishedAt time.Time `json:"publishedAt"`
		Files       []struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		} `json:"files"`
	}
	if err := json.NewDecoder(r).Decode(&cur); err != nil {
		return nil, fmt.Errorf("检查新版本失败（官网）：返回内容无法解析：%w", err)
	}
	v := strings.TrimPrefix(cur.Version, "v")
	if !ValidVersion(v) || cur.Dir != v+"/" {
		return nil, errors.New("检查新版本失败（官网）：版本信息不正确")
	}
	if strings.ContainsRune(strings.SplitN(v, "+", 2)[0], '-') {
		return nil, nil
	}
	tag := cur.Tag
	if tag == "" {
		tag = "v" + v
	}
	rel := &Release{Version: v, Tag: tag, Name: "Lemi " + v, Notes: cur.Notes, PublishedAt: cur.PublishedAt,
		URL: "https://github.com/LemonITCN/lemi/releases/tag/" + url.PathEscape(tag)}
	for _, f := range cur.Files {
		if f.Name == "" || strings.ContainsAny(f.Name, "/\\") || strings.HasPrefix(f.Name, ".") {
			continue
		}
		rel.Assets = append(rel.Assets, Asset{Name: f.Name, Size: f.Size, URL: base + cur.Dir + url.PathEscape(f.Name),
			Fallback: GitHubDownloadBase + url.PathEscape(tag) + "/" + url.PathEscape(f.Name)})
	}
	return rel, nil
}
