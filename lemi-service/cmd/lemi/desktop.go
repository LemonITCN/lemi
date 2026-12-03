package main

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/signal"
	"syscall"

	"github.com/LemonITCN/lemi/lemi-service/internal/desktop"
	"github.com/LemonITCN/lemi/lemi-service/internal/render"
)

func init() {
	commands["desktop"] = command{Usage: "desktop --rpc stdio [--data 目录] [--lang zh-CN|en]   原生客户端的公共核心（由界面拉起，经标准输入输出通信，见 docs/desktop.md）", Run: runDesktop}
	commands["desktop-update"] = command{Usage: "desktop-update …                        客户端在线升级的替换程序（只由客户端的 update.apply 启动，见 docs/desktop.md §11.4）", Run: desktop.RunUpdateHelper}
}

func runDesktop(args []string) error {
	fs := flag.NewFlagSet("desktop", flag.ContinueOnError)
	rpc := fs.String("rpc", "", "通信方式，目前只有 stdio")
	data := fs.String("data", "", "客户端数据目录（默认 macOS ~/Library/Application Support/LemiDesktop，Windows %LOCALAPPDATA%\\LemiDesktop，Linux ~/.local/share/lemi-desktop）")
	lang := fs.String("lang", "", "界面语言 zh-CN | en")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *rpc != "stdio" {
		return errors.New("用法：lemi desktop --rpc stdio [--data 目录] [--lang zh-CN|en]")
	}
	// 标准输出只走协议：协议用原来的标准输出，之后任何代码误写标准输出的内容都改去标准错误
	proto := os.Stdout
	os.Stdout = os.Stderr
	ignoreSIGPIPE()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	opts := desktop.Options{DataDir: *data, Lang: *lang, In: os.Stdin, Out: proto, Stderr: os.Stderr}
	// 公共引擎（docs/desktop.md §8）：排版、解析、语言服务、表格工具、图标与颜色表
	opts.Methods = map[string]desktop.Handler{}
	for name, m := range render.Methods() {
		opts.Methods[name] = m
	}
	opts.Complete = render.Complete
	opts.SetEnv = render.SetEnv
	opts.SetLang = render.SetLang
	return desktop.Run(ctx, opts)
}
