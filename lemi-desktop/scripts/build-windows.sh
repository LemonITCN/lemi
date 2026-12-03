#!/usr/bin/env bash
# Git for Windows 默认按 CRLF 检出：下一行让 bash 忽略行尾的 \r（行尾的 # 不能删；其他系统上这行什么也不做）
(set -o igncr) 2>/dev/null && set -o igncr; #
# Lemi Windows 客户端构建（docs/desktop.md §11.3）。在 Windows 上用 Git Bash 运行：bash lemi-desktop/scripts/build-windows.sh（CI 的 windows 运行器同样）；
# macOS / Linux 上装了 .NET SDK 也能跑前三步（检查编译与组装），安装包与自测只能在 Windows 上做。
#
# 用法：lemi-desktop/scripts/build-windows.sh [选项]
#   --arch x64|arm64|all   只出某个架构（默认 all）
#   --skip-console         不构建前端，核心里嵌 lemi-service/internal/web/dist 已有的产物（传给 scripts/build.sh）
#   --installer            用 Inno Setup 6.3+（ISCC.exe）出安装包 Lemi-<版本>-windows-<架构>-setup.exe
#   --selftest             用本机架构那一份跑 Lemi.exe --selftest，截图与 report.json 放在 <输出目录>/selftest-<架构>/
#   --lang zh-CN|en        自测的界面语言（默认 zh-CN）
# 环境变量：
#   LEMI_VERSION   版本号（默认同 scripts/build.sh：HEAD 正好是 v* 标签时取标签，否则取 internal/version 里的值）
#   OUT            输出目录（默认 lemi-desktop/windows/dist，已在 .gitignore）
#   DOTNET         dotnet 命令（默认 PATH 里的 dotnet，没有时用 ~/.dotnet/dotnet）
#   ISCC           Inno Setup 编译器路径（默认在 PATH 与 Program Files 里找）
#   GOPROXY / npm_config_registry  同 scripts/build.sh
#
# 前置安装（CI 的 windows-2025 运行器上都有，或由工作流装好）：
#   Git for Windows（Git Bash，自带 cygpath；打 zip 用 Windows 自带的 tar.exe）
#   Go（版本见 lemi-service/go.mod；交叉编译 x64 / arm64 两份核心）
#   Node.js 与 npm（只在不带 --skip-console 时构建前端；CI 用 console 任务的产物并带 --skip-console）
#   .NET SDK 8 或更新（编译 .NET Framework 4.8 程序靠 NuGet 上的引用程序集，不需要另装 4.8 开发包；首次编译要能访问 nuget.org）
#   Inno Setup 6.3 或更新（--installer；装了中文语言文件时安装界面有中文）
# 自测（--selftest）不显示任何窗口、不截屏：输出目录固定为 <OUT>/selftest-<本机架构>（PNG、report.json、ui.log、core.log），
# 退出码非 0 表示有失败页；CI 再用 lemi-desktop/scripts/check-selftest.sh 检查 report.json。
#
# 产物（<输出目录>/）：
#   Lemi-<版本>-windows-<架构>/          组装好的程序目录：Lemi.exe、Lemi.exe.config、ICSharpCode.AvalonEdit.dll、lemi-core.exe、LICENSE、
#                                       Resources\strings\desktop.<语言>.json（核心起不来时界面自己读的提示文案，desktop.md §8.1.1）
#   Lemi-<版本>-windows-<架构>-portable.zip  免安装版（解压即用，数据目录同安装版：%LOCALAPPDATA%\LemiDesktop；
#                                       文件名带 -portable，免得与服务器版的 lemi-<版本>-windows-arm64.zip 只差大小写）
#   Lemi-<版本>-windows-<架构>-setup.exe 安装包（--installer；按用户安装，不需要管理员）
#   SHA256SUMS-windows
# 界面是 AnyCPU 的 .NET Framework 4.8 程序，同一个 Lemi.exe 在 x64 与 ARM64 上都原生运行；两个包只是核心 lemi-core.exe 的架构不同。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
WIN="$ROOT/lemi-desktop/windows"
SERVICE="$ROOT/lemi-service"

ARCH=all
SKIP_CONSOLE=0
INSTALLER=0
SELFTEST=0
TEST_LANG=zh-CN
while [ $# -gt 0 ]; do
  case "$1" in
    --arch) ARCH="${2:-}"; shift ;;
    --skip-console) SKIP_CONSOLE=1 ;;
    --installer) INSTALLER=1 ;;
    --selftest) SELFTEST=1 ;;
    --lang) TEST_LANG="${2:-zh-CN}"; shift ;;
    -h|--help) sed -n '4,/^set -euo pipefail/p' "$0" | sed '$d'; exit 0 ;;
    *) echo "未知参数：$1" >&2; exit 2 ;;
  esac
  shift
done
case "$ARCH" in
  all) ARCHES=(x64 arm64) ;;
  x64|arm64) ARCHES=("$ARCH") ;;
  *) echo "--arch 只能是 x64、arm64 或 all" >&2; exit 2 ;;
esac

IS_WINDOWS=0
case "$(uname -s)" in MINGW*|MSYS*|CYGWIN*) IS_WINDOWS=1 ;; esac
winpath() { if [ $IS_WINDOWS = 1 ]; then cygpath -w "$1"; else printf '%s' "$1"; fi; }

# ---------- 版本 ----------
V="${LEMI_VERSION:-}"
if [ -z "$V" ] && git -C "$ROOT" rev-parse --git-dir >/dev/null 2>&1; then
  TAG="$(git -C "$ROOT" describe --tags --exact-match --match 'v*' HEAD 2>/dev/null || true)"
  [ -n "$TAG" ] && V="${TAG#v}"
fi
if [ -z "$V" ]; then
  V="$(sed -n 's/^[[:space:]]*Version[[:space:]]*=[[:space:]]*"\(.*\)"/\1/p' "$SERVICE/internal/version/version.go" | head -1)"
fi
V="${V#v}"
[ -n "$V" ] || { echo "无法确定版本号" >&2; exit 1; }
# 程序集版本只能是数字：去掉预发布与构建后缀（0.3.0-beta.2 → 0.3.0）
VNUM="${V%%[-+]*}"
case "$VNUM" in *[!0-9.]*|'') echo "版本号格式不对：${V}" >&2; exit 1 ;; esac

OUT="${OUT:-$WIN/dist}"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
echo "Lemi Windows 客户端 ${V}（${ARCHES[*]}），输出到 ${OUT}"

# ---------- 1. 核心 lemi-core.exe（复用服务器版的构建脚本，同一份 lemi 可执行文件） ----------
GO_TARGETS=()
for a in "${ARCHES[@]}"; do
  [ "$a" = x64 ] && GO_TARGETS+=(windows/amd64) || GO_TARGETS+=(windows/arm64)
done
CORE_ARGS=(--no-package)
[ $SKIP_CONSOLE = 1 ] && CORE_ARGS+=(--skip-console)
echo "编译核心 …"
# CRLF 检出时让 Git Bash 读 scripts/build.sh 也忽略 \r
IGNCR=()
if [ $IS_WINDOWS = 1 ] && (set -o igncr) 2>/dev/null; then IGNCR=(-o igncr); fi
OUT="$WORK/core" LEMI_VERSION="$V" bash ${IGNCR[@]+"${IGNCR[@]}"} "$ROOT/scripts/build.sh" "${CORE_ARGS[@]}" "${GO_TARGETS[@]}"

# ---------- 2. 界面 Lemi.exe ----------
DOTNET="${DOTNET:-}"
if [ -z "$DOTNET" ]; then
  if command -v dotnet >/dev/null 2>&1; then DOTNET=dotnet
  elif [ -x "$HOME/.dotnet/dotnet" ]; then DOTNET="$HOME/.dotnet/dotnet"
  else echo "没有找到 dotnet（装 .NET SDK 8 或更新，或用 DOTNET 指定）" >&2; exit 1
  fi
fi
echo "编译界面 …"
"$DOTNET" build "$(winpath "$WIN/Lemi/Lemi.csproj")" -c Release -nologo -v minimal \
  -p:Version="$VNUM" -p:InformationalVersion="$V" \
  -o "$(winpath "$WORK/ui")"

# ---------- 3. 组装与 zip ----------
# make_zip <目录名> <zip 文件名>（都在 $OUT 下，zip 里带一层与目录同名的目录）。
# zip 文件名带 -portable：同一个 Release 里服务器版的 lemi-<版本>-windows-arm64.zip 只差大小写，不区分大小写的文件系统上会互相覆盖
# 依次用：zip 命令；Windows 自带的 bsdtar（C:\Windows\System32\tar.exe，-a 按扩展名写 zip）。
# 不用 Compress-Archive：Windows PowerShell 5.1 自带的版本把路径分隔符写成反斜杠，在线升级的解压与别的解压工具都可能不认。
WIN_TAR=/c/Windows/System32/tar.exe
make_zip() {
  rm -f "$OUT/$2"
  if command -v zip >/dev/null 2>&1; then
    (cd "$OUT" && zip -q -r -X "$2" "$1")
  elif [ -x "$WIN_TAR" ]; then
    (cd "$OUT" && "$WIN_TAR" -a -c -f "$2" "$1")
  else
    echo "没有 zip 也没有 Windows 的 tar.exe（Windows 10 1803 起自带），无法打包 $2" >&2; exit 1
  fi
}

for a in "${ARCHES[@]}"; do
  goarch=amd64
  [ "$a" = arm64 ] && goarch=arm64
  name="Lemi-$V-windows-$a"
  stage="$OUT/$name"
  rm -rf "$stage"
  mkdir -p "$stage"
  for f in Lemi.exe Lemi.exe.config ICSharpCode.AvalonEdit.dll; do
    [ -f "$WORK/ui/$f" ] || { echo "界面编译产物里缺少 ${f}" >&2; exit 1; }
    cp "$WORK/ui/$f" "$stage/"
  done
  # 核心起不来时界面从 Resources\strings\desktop.<语言>.json 读提示文案（desktop.md §8.1.1），缺了就只能显示键名
  for f in desktop.zh-CN.json desktop.en.json; do
    [ -f "$WORK/ui/Resources/strings/$f" ] || { echo "界面编译产物里缺少 Resources/strings/${f}" >&2; exit 1; }
  done
  cp -R "$WORK/ui/Resources" "$stage/"
  cp "$WORK/core/bin/windows-$goarch/lemi.exe" "$stage/lemi-core.exe"
  cp "$ROOT/LICENSE" "$stage/LICENSE"
  make_zip "$name" "$name-portable.zip"
  echo "  组装 ${name}（${name}-portable.zip 已生成）"
done

# ---------- 4. 安装包（Inno Setup） ----------
if [ $INSTALLER = 1 ]; then
  [ $IS_WINDOWS = 1 ] || { echo "安装包只能在 Windows 上生成" >&2; exit 1; }
  ISCC="${ISCC:-}"
  if [ -z "$ISCC" ]; then
    for c in iscc ISCC.exe "/c/Program Files (x86)/Inno Setup 6/ISCC.exe" "/c/Program Files/Inno Setup 6/ISCC.exe"; do
      if command -v "$c" >/dev/null 2>&1; then ISCC="$(command -v "$c")"; break; fi
      if [ -x "$c" ]; then ISCC="$c"; break; fi
    done
  fi
  [ -n "$ISCC" ] || { echo "没有找到 Inno Setup 6（ISCC.exe）；装好后再试，或用 ISCC 指定路径" >&2; exit 1; }
  for a in "${ARCHES[@]}"; do
    name="Lemi-$V-windows-$a"
    echo "  安装包 ${name}-setup.exe"
    # /D 开头的参数不能让 Git Bash 当成路径改写
    MSYS2_ARG_CONV_EXCL='*' "$ISCC" /Q \
      "/DAppVersion=$V" "/DAppVersionNum=$VNUM" "/DArch=$a" \
      "/DSourceDir=$(winpath "$OUT/$name")" "/DOutputDir=$(winpath "$OUT")" \
      "$(winpath "$WIN/installer/Lemi.iss")"
  done
fi

# ---------- 校验和 ----------
(
  cd "$OUT"
  shopt -s nullglob
  files=(Lemi-"$V"-windows-*.zip Lemi-"$V"-windows-*-setup.exe)
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "${files[@]}" > SHA256SUMS-windows
  else shasum -a 256 "${files[@]}" > SHA256SUMS-windows
  fi
)

# ---------- 5. 自测 ----------
if [ $SELFTEST = 1 ]; then
  [ $IS_WINDOWS = 1 ] || { echo "自测只能在 Windows 上跑" >&2; exit 1; }
  native=x64
  case "${PROCESSOR_ARCHITEW6432:-${PROCESSOR_ARCHITECTURE:-}}" in *ARM64*|*arm64*) native=arm64 ;; esac
  name="Lemi-$V-windows-$native"
  [ -d "$OUT/$name" ] || { echo "本机是 ${native}，但这次没有出 ${native} 的包（--arch）" >&2; exit 1; }
  dest="$OUT/selftest-$native"
  rm -rf "$dest"
  echo "自测（${native}，${TEST_LANG}）…"
  # Lemi.exe 是窗口程序：Git Bash 会等它退出并拿到退出码；自测不显示任何窗口
  set +e
  "$OUT/$name/Lemi.exe" --selftest "$(winpath "$dest")" --lang "$TEST_LANG"
  code=$?
  set -e
  if [ -f "$dest/report.json" ]; then
    sed -n '1,14p' "$dest/report.json"
  else
    echo "没有生成 report.json（界面日志：${dest}/ui.log）" >&2
  fi
  [ $code = 0 ] || { echo "自测没有通过（退出码 ${code}），截图与报告在 ${dest}" >&2; exit $code; }
  echo "自测通过，截图与报告在 ${dest}"
fi

echo "完成："
ls -l "$OUT"
