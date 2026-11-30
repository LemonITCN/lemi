//go:build linux

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"github.com/LemonITCN/lemi/lemi-service/internal/config"
)

// dropRootInDocker 容器里以 root 启动时：先把数据目录交给运行账号，再永久降为该账号。
//
// docker-compose.yml 默认把宿主机的 ./data 挂到 /data；目录不存在时由 Docker 以 root 身份新建，
// 运行账号（uid 10001）写不进去。所以容器以 root 启动（只保留 CHOWN、SETUID、SETGID 三项能力），
// 这里改好属主后立即降权：降权后进程没有任何能力，也回不到 root。做法与 PostgreSQL 官方镜像相同。
// 所有子命令都先经过这里（包括 docker compose exec 执行的 lemi admin …、健康检查），
// 不会在数据目录里留下 root 的文件。
//
// 不在容器里、或者本来就不是 root 时什么都不做。
func dropRootInDocker() error {
	if os.Geteuid() != 0 || !config.InDocker() {
		return nil
	}
	uid, err := envID("LEMI_UID", 10001)
	if err != nil {
		return err
	}
	gid, err := envID("LEMI_GID", 10001)
	if err != nil {
		return err
	}
	dir := os.Getenv("LEMI_DATA_DIR")
	if dir == "" {
		dir = "/data"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("创建数据目录 %s 失败：%w", dir, err)
	}
	chownErr := fixOwner(dir, uid, gid)

	if err := syscall.Setgroups([]int{}); err != nil {
		return dropErr(err)
	}
	if err := syscall.Setgid(gid); err != nil {
		return dropErr(err)
	}
	if err := syscall.Setuid(uid); err != nil {
		return dropErr(err)
	}
	if os.Geteuid() == 0 || os.Getegid() == 0 || syscall.Setuid(0) == nil {
		return errors.New("降权失败：进程仍能回到 root，拒绝启动")
	}

	// 降权后确认数据目录可写；收紧目录权限（只有运行账号能进）
	_ = os.Chmod(dir, 0o700)
	f, err := os.CreateTemp(dir, ".lemi-write-test-*")
	if err != nil {
		msg := fmt.Sprintf("数据目录 %s 对运行账号 %d:%d 不可写：%v。在宿主机上把挂载的目录交给这个账号，例如 sudo chown -R %d:%d ./data", dir, uid, gid, err, uid, gid)
		if chownErr != nil {
			msg += "（自动修改属主时出错：" + chownErr.Error() + "）"
		}
		return errors.New(msg)
	}
	name := f.Name()
	f.Close()
	os.Remove(name)
	if chownErr != nil {
		fmt.Fprintf(os.Stderr, "提示：数据目录里有些文件的属主没能改成 %d:%d（%v），目录可写，继续启动\n", uid, gid, chownErr)
	}
	return nil
}

func dropErr(err error) error {
	return fmt.Errorf("容器以 root 启动但无法降为运行账号（%v）：docker-compose.yml 的 cap_add 里要保留 CHOWN、SETUID、SETGID", err)
}

// envID 读取 LEMI_UID / LEMI_GID（不能是 0）。
func envID(name string, def int) (int, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 || n > 1<<31-2 {
		return 0, fmt.Errorf("%s=%q 不正确：要填大于 0 的数字（不能用 root）", name, v)
	}
	return n, nil
}

// fixOwner 数据目录的属主不对时（新建的空目录、从别处拷来的备份）把整个目录交给运行账号；属主已经对了就不动，
// 正常启动不用遍历。符号链接只改链接本身，不跟随。
func fixOwner(dir string, uid, gid int) error {
	st, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if s, ok := st.Sys().(*syscall.Stat_t); ok && int(s.Uid) == uid && int(s.Gid) == gid {
		return nil
	}
	var first error
	failed := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if first == nil {
				first = err
			}
			failed++
			return nil
		}
		if err := os.Lchown(p, uid, gid); err != nil {
			if first == nil {
				first = err
			}
			failed++
		}
		return nil
	})
	if failed > 0 {
		return fmt.Errorf("%d 处出错，第一处：%w", failed, first)
	}
	return nil
}
