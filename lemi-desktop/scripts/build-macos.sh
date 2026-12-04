#!/usr/bin/env bash
# 构建 macOS 客户端：Lemi.app（arm64 + x86_64 通用二进制）与 DMG（docs/desktop.md §2.2、§11.3）。
#
# 用法：lemi-desktop/scripts/build-macos.sh [选项]
# 选项：
#   --core-dir <目录>  用已编好的核心：<目录>/darwin-arm64/lemi 与 <目录>/darwin-amd64/lemi（例如 CI 的 dist/bin，
#                      已内嵌网页版，对外服务用得上）；不给就调用 scripts/build.sh 编两个架构
#   --skip-console     自己编核心时不构建前端，直接用 lemi-service/internal/web/dist 已有的产物
#   --no-dmg           只出 Lemi.app，不做 DMG
#   --debug            界面用 debug 配置编（默认 release）
# 环境变量：
#   LEMI_VERSION         版本号（默认同 scripts/build.sh：HEAD 正好是 v* 标签时取标签，否则取 internal/version 里的值）
#   OUT                  输出目录（默认 <仓库>/dist，已在 .gitignore）
#   MACOS_SIGN_IDENTITY  签名身份（例如 "Lemi Code Signing"，同 .github/workflows/build.yml）；不设则临时签名（只适合本机开发）
#
# 产物：
#   <输出目录>/macos/Lemi.app
#     Contents/MacOS/Lemi               界面（Swift / AppKit）
#     Contents/Helpers/lemi-core        公共核心（Go，lipo 合并两个架构）
#     Contents/Resources/AppIcon.icns   图标（make-macos-icon.swift 现画）
#     Contents/Resources/strings/       兜底文案（核心起不来时界面用）
#   <输出目录>/Lemi-<版本>-macos-universal.dmg
#
# 只构建，不安装、不打开程序。验证：<输出目录>/macos/Lemi.app/Contents/MacOS/Lemi --selftest <目录>（离屏绘制，不显示窗口）。
# 注意：macOS 自带 bash 3.2 会把紧跟在 $变量 后面的中文字节当成变量名的一部分，变量后接中文一律写 ${V}。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
MACOS="$ROOT/lemi-desktop/macos"
SERVICE="$ROOT/lemi-service"
STRINGS="$SERVICE/internal/desktop/strings"

CORE_DIR=""
SKIP_CONSOLE=0
DMG=1
CONFIG=release
while [ $# -gt 0 ]; do
  case "$1" in
    --core-dir) CORE_DIR="${2:-}"; shift 2 ;;
    --skip-console) SKIP_CONSOLE=1; shift ;;
    --no-dmg) DMG=0; shift ;;
    --debug) CONFIG=debug; shift ;;
    -h|--help) sed -n '2,26p' "$0"; exit 0 ;;
    *) echo "未知参数：${1}" >&2; exit 2 ;;
  esac
done

[ "$(uname -s)" = Darwin ] || { echo "只能在 macOS 上构建" >&2; exit 1; }
for tool in swift lipo codesign plutil iconutil; do
  command -v "$tool" >/dev/null 2>&1 || { echo "缺少 ${tool}（装 Xcode 或 Command Line Tools）" >&2; exit 1; }
done

# ---------- 版本 ----------
V="${LEMI_VERSION:-}"
# 用现成核心打包时以核心自己的版本为准（main 上的提交同时打了 v* 标签时，标签版本与按开发版编的核心不一致）
if [ -z "$V" ] && [ -n "${CORE_DIR:-}" ]; then
  for a in arm64 amd64; do
    if [ -x "$CORE_DIR/darwin-$a/lemi" ] && cv="$("$CORE_DIR/darwin-$a/lemi" version 2>/dev/null)"; then
      V="$(printf '%s' "$cv" | awk 'NR==1 {print $2}')"
      [ -n "$V" ] && break
    fi
  done
fi
if [ -z "$V" ] && git -C "$ROOT" rev-parse --git-dir >/dev/null 2>&1; then
  TAG="$(git -C "$ROOT" describe --tags --exact-match --match 'v*' HEAD 2>/dev/null || true)"
  [ -n "$TAG" ] && V="${TAG#v}"
fi
if [ -z "$V" ]; then
  V="$(sed -n 's/^[[:space:]]*Version[[:space:]]*=[[:space:]]*"\(.*\)"/\1/p' "$SERVICE/internal/version/version.go" | head -1)"
fi
V="${V#v}"
[ -n "$V" ] || { echo "无法确定版本号" >&2; exit 1; }
# 系统只认数字的构建号：取提交数（单调递增），没有 git 时用 1
BUILD="$(git -C "$ROOT" rev-list --count HEAD 2>/dev/null || echo 1)"
# CFBundleShortVersionString 只能是数字与点：预发布后缀（-beta.1、-dev）只留在 DMG 文件名里
SHORT="$(printf '%s' "$V" | sed 's/[^0-9.].*$//')"
[ -n "$SHORT" ] || SHORT="0.0.0"

OUT="${OUT:-$ROOT/dist}"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"
ID="${MACOS_SIGN_IDENTITY:--}"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/lemi-macos.XXXXXX")"
trap 'rm -rf "$WORK"' EXIT
echo "Lemi ${V}（构建号 ${BUILD}），输出到 ${OUT}，签名身份：${ID}"

# ---------- 核心 ----------
if [ -z "$CORE_DIR" ]; then
  echo "编核心（scripts/build.sh darwin）…"
  args=(--no-package)
  [ $SKIP_CONSOLE = 1 ] && args+=(--skip-console)
  OUT="$WORK/core" LEMI_VERSION="$V" MACOS_SIGN_IDENTITY="$ID" "$ROOT/scripts/build.sh" "${args[@]}" darwin
  CORE_DIR="$WORK/core/bin"
fi
for a in arm64 amd64; do
  [ -x "$CORE_DIR/darwin-$a/lemi" ] || { echo "找不到核心：${CORE_DIR}/darwin-${a}/lemi" >&2; exit 1; }
done

# ---------- 界面 ----------
echo "编界面（swift build -c ${CONFIG}，arm64 与 x86_64）…"
UI_BINS=()
for triple in arm64-apple-macosx12.0 x86_64-apple-macosx12.0; do
  # 每个架构单独的构建目录：新版 SwiftPM 不论目标架构都输出到同一个 Products 目录，共用会互相覆盖
  scratch="$MACOS/.build/${triple%%-*}"
  extra=()
  log="$(mktemp)"
  if ! (cd "$MACOS" && swift build -c "$CONFIG" --triple "$triple" --scratch-path "$scratch" --product Lemi) 2>&1 | tee "$log"; then
    # 有的 Xcode 版本（例如 Xcode 26.6 / Swift 6.3.3）在 -O 优化时编译器自己崩溃（signal 11，EarlyPerfInliner）：
    # 只在这种情况下关掉这一个优化步骤重编一次，其他编译错误照常失败
    if grep -q "signal 11" "$log"; then
      echo "编译器在优化阶段崩溃，关掉 EarlyPerfInliner 重编（${triple}）…"
      extra=(-Xswiftc -Xllvm -Xswiftc -sil-disable-pass=early-inline)
      (cd "$MACOS" && swift build -c "$CONFIG" --triple "$triple" --scratch-path "$scratch" --product Lemi ${extra[@]+"${extra[@]}"})
    else
      rm -f "$log"
      exit 1
    fi
  fi
  rm -f "$log"
  bin="$(cd "$MACOS" && swift build -c "$CONFIG" --triple "$triple" --scratch-path "$scratch" --show-bin-path ${extra[@]+"${extra[@]}"})/Lemi"
  [ -x "$bin" ] || { echo "界面编译产物不存在：${bin}" >&2; exit 1; }
  UI_BINS+=("$bin")
done

# ---------- 组装 Lemi.app ----------
APP="$OUT/macos/Lemi.app"
rm -rf "$APP"
mkdir -p "$APP/Contents/MacOS" "$APP/Contents/Helpers" "$APP/Contents/Resources/strings"
lipo -create -output "$APP/Contents/MacOS/Lemi" "${UI_BINS[@]}"
lipo -create -output "$APP/Contents/Helpers/lemi-core" "$CORE_DIR/darwin-arm64/lemi" "$CORE_DIR/darwin-amd64/lemi"
chmod 755 "$APP/Contents/MacOS/Lemi" "$APP/Contents/Helpers/lemi-core"
sed -e "s/__VERSION__/${SHORT}/" -e "s/__BUILD__/${BUILD}/" "$MACOS/Packaging/Info.plist" > "$APP/Contents/Info.plist"
plutil -lint "$APP/Contents/Info.plist" >/dev/null
printf 'APPL????' > "$APP/Contents/PkgInfo"
cp -R "$MACOS/Packaging/en.lproj" "$MACOS/Packaging/zh-Hans.lproj" "$APP/Contents/Resources/"
swift "$HERE/make-macos-icon.swift" "$APP/Contents/Resources/AppIcon.icns"
for lang in zh-CN en; do
  for f in web desktop macos; do
    src="$STRINGS/$f.$lang.json"
    [ -f "$src" ] && cp "$src" "$APP/Contents/Resources/strings/"
  done
done
lipo -info "$APP/Contents/MacOS/Lemi" "$APP/Contents/Helpers/lemi-core"

# ---------- 签名：先里后外，不用 --deep ----------
# 核心用固定标识符，系统防火墙等授权在升级后保留（同服务器版的做法）
codesign --force --options runtime --timestamp=none --identifier cn.lemonit.lemi.core --sign "$ID" "$APP/Contents/Helpers/lemi-core"
codesign --force --options runtime --timestamp=none --sign "$ID" "$APP"
codesign --verify --strict --verbose=2 "$APP"
codesign -d --verbose=2 "$APP" 2>&1 | grep -E '^(Identifier|Authority|Signature|Format)' || true
"$APP/Contents/Helpers/lemi-core" version

# ---------- DMG ----------
if [ $DMG = 1 ]; then
  command -v hdiutil >/dev/null 2>&1 || { echo "缺少 hdiutil" >&2; exit 1; }
  STAGE="$WORK/dmg"
  mkdir -p "$STAGE"
  cp -R "$APP" "$STAGE/"
  # 拖到「应用程序」安装的快捷方式（只是 DMG 里的一个链接）
  ln -s /Applications "$STAGE/Applications"
  DMG_PATH="$OUT/Lemi-${V}-macos-universal.dmg"
  rm -f "$DMG_PATH"
  hdiutil create -volname "Lemi" -srcfolder "$STAGE" -fs HFS+ -format UDZO -imagekey zlib-level=9 -ov -quiet "$DMG_PATH"
  [ "$ID" = "-" ] || codesign --force --timestamp=none --sign "$ID" "$DMG_PATH"
  hdiutil verify -quiet "$DMG_PATH"
  echo "DMG：${DMG_PATH}（$(du -h "$DMG_PATH" | cut -f1)）"
fi
echo "完成：${APP}"
