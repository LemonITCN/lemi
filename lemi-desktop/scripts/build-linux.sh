#!/usr/bin/env bash
# Lemi Linux 客户端构建与打包（docs/desktop.md §11.3）。
#
# 编译核心 lemi-core（Go，复用 scripts/build.sh 交叉编译）与界面 Lemi（Rust + GTK 4，默认在构建容器里编），
# 组装 /opt/lemi 布局，打出 .tar.gz、.deb（dpkg-deb）与 .rpm（rpmbuild），可选在 Xvfb 里跑自测。
# 在 macOS 或任何装了 Docker 的机器上都能跑；在装好依赖的 Linux 上可以加 --no-docker 直接编。
#
# 用法：lemi-desktop/scripts/build-linux.sh [选项]
#   --arch x64|arm64|all   目标架构（默认与 Docker 引擎 / 本机相同；all 两个都出，另一个架构在容器里靠模拟，很慢）
#   --skip-console         不构建前端，核心里嵌 lemi-service/internal/web/dist 已有的产物（传给 scripts/build.sh）
#   --no-docker            不用容器：本机需要 Rust、pkg-config、libgtk-4-dev、libgtksourceview-5-dev、librsvg2-bin、dpkg-dev、rpm
#   --only tar|deb|rpm     只出某一种包（可重复；默认三种都出）
#   --selftest             打包后用组装好的程序跑 Lemi --selftest（Xvfb），截图与 report.json 放在 <输出目录>/selftest-<架构>/
#   --lang zh-CN|en        自测的界面语言（默认 zh-CN）
# 环境变量：
#   LEMI_VERSION   版本号（默认同 scripts/build.sh：HEAD 正好是 v* 标签时取标签，否则取 internal/version 里的值）
#   OUT            输出目录（默认 lemi-desktop/linux/dist，已在 .gitignore）
#   LEMI_GTK_IMAGE 构建镜像（默认 lemi-gtk-build:<架构>；不存在时用 lemi-desktop/linux/docker/build.Dockerfile 构建）
#   APT_MIRROR / RUSTUP_MIRROR / CARGO_REGISTRY  构建镜像用的软件源（见 Dockerfile；CARGO_REGISTRY 设为空用 crates.io）
#   CARGO_CONFIG   传给 cargo 的 --config（例如换一个 crates 源），可选
#   LEMI_GTK_REGISTRY_VOLUME / LEMI_GTK_TARGET_VOLUME  缓存用的 Docker 卷（默认 lemi-gtk-cargo-registry、lemi-gtk-target-<架构>）
#   GOPROXY / npm_config_registry  同 scripts/build.sh
#
# 产物（<输出目录>/）：
#   Lemi-<版本>-linux-<x64|arm64>-portable.tar.gz   解压即用：lemi/Lemi、lemi/lemi-core、LICENSE、share/（图标、.desktop、AppStream、
#                                          核心起不来时用的通用文案 lemi/strings/desktop.<lang>.json）；
#                                          文件名带 -portable，免得与服务器版的 lemi-<版本>-linux-arm64.tar.gz 只差大小写
#   lemi_<版本>_<amd64|arm64>.deb          装到 /opt/lemi，/usr/bin/lemi、菜单项、图标；依赖 libgtk-4-1 (>= 4.6)、libgtksourceview-5-0
#   lemi-<版本>.<x86_64|aarch64>.rpm       同上；依赖 gtk4 >= 4.6、gtksourceview5
#   SHA256SUMS-linux
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/../.." && pwd)"
LINUX="$ROOT/lemi-desktop/linux"
SERVICE="$ROOT/lemi-service"

ARCH=""
SKIP_CONSOLE=0
DOCKER=1
ONLY=()
SELFTEST=0
TEST_LANG=zh-CN
INSIDE=0
while [ $# -gt 0 ]; do
  case "$1" in
    --arch) ARCH="${2:-}"; shift ;;
    --skip-console) SKIP_CONSOLE=1 ;;
    --no-docker) DOCKER=0 ;;
    --only) ONLY+=("${2:-}"); shift ;;
    --selftest) SELFTEST=1 ;;
    --lang) TEST_LANG="${2:-zh-CN}"; shift ;;
    --inside) INSIDE=1 ;;   # 内部用：在构建容器里执行编译与打包
    -h|--help) sed -n '2,32p' "$0"; exit 0 ;;
    *) echo "未知参数：$1" >&2; exit 2 ;;
  esac
  shift
done
[ ${#ONLY[@]} -gt 0 ] || ONLY=(tar deb rpm)
for o in "${ONLY[@]}"; do
  case "$o" in tar|deb|rpm) ;; *) echo "--only 只能是 tar、deb 或 rpm" >&2; exit 2 ;; esac
done
want() { local x; for x in "${ONLY[@]}"; do [ "$x" = "$1" ] && return 0; done; return 1; }

# 架构的三种写法：x64 / arm64（包名）、amd64 / arm64（Go 与 deb）、x86_64 / aarch64（rpm 与 uname）
goarch_of() { [ "$1" = x64 ] && echo amd64 || echo arm64; }
rpmarch_of() { [ "$1" = x64 ] && echo x86_64 || echo aarch64; }
native_arch() {
  local m
  if [ $DOCKER = 1 ] && [ $INSIDE = 0 ] && command -v docker >/dev/null 2>&1; then
    m="$(docker info --format '{{.Architecture}}' 2>/dev/null || true)"
  fi
  [ -n "${m:-}" ] || m="$(uname -m)"
  case "$m" in x86_64|amd64) echo x64 ;; aarch64|arm64) echo arm64 ;; *) echo "不支持的架构：$m" >&2; exit 1 ;; esac
}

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
case "$V" in [0-9]*) ;; *) echo "版本号要以数字开头：${V}" >&2; exit 1 ;; esac
# deb 与 rpm 的版本号：预发布后缀用 ~ 排在正式版之前（0.2.0-beta.1 → 0.2.0~beta.1）
TILDE="~"
PKGV="${V//-/$TILDE}"  # macOS 自带的 bash 3.2 会把 \~ 的反斜杠留下，借变量替换

# =====================================================================
# 第二段：在构建容器（或 --no-docker 的本机）里编译界面、组装、打包、自测
# =====================================================================
inside() {
  local arch="$1" out="$2" core="$3"
  local goarch rpmarch
  goarch="$(goarch_of "$arch")"
  rpmarch="$(rpmarch_of "$arch")"
  echo "编译界面（${arch}）…"
  local cargo_args=(build --release --locked)
  [ -n "${CARGO_CONFIG:-}" ] && cargo_args=(--config "$CARGO_CONFIG" "${cargo_args[@]}")
  (cd "$LINUX" && LEMI_VERSION="$V" cargo "${cargo_args[@]}")
  local bin="$LINUX/target/release/Lemi"
  [ -x "$bin" ] || { echo "没有编出 ${bin}" >&2; exit 1; }

  local work
  work="$(mktemp -d)"
  # 打包用的根目录：/opt/lemi 下是程序本体（tar.gz 解压出来也是这一份），其余是菜单项、图标与文档
  local root="$work/root" app="$work/root/opt/lemi"
  mkdir -p "$app/share/applications" "$app/share/metainfo" "$root/usr/bin" "$root/usr/share/applications" \
    "$root/usr/share/metainfo" "$root/usr/share/doc/lemi"
  install -m 0755 "$bin" "$app/Lemi"
  install -m 0755 "$core" "$app/lemi-core"
  install -m 0644 "$ROOT/LICENSE" "$app/LICENSE"
  install -m 0644 "$ROOT/LICENSE" "$root/usr/share/doc/lemi/copyright"
  # 核心起不来时界面自己要显示的通用文案（docs/desktop.md §8.1.1）：核心的 desktop.<lang>.json 随程序带一份
  mkdir -p "$app/share/lemi/strings"
  local lang
  for lang in zh-CN en; do
    install -m 0644 "$ROOT/lemi-service/internal/desktop/strings/desktop.$lang.json" "$app/share/lemi/strings/desktop.$lang.json"
  done
  # 图标：矢量一份，常用尺寸各一份位图
  local svg="$LINUX/packaging/cn.lemonit.Lemi.svg" size
  for size in 16 22 24 32 48 64 128 256 512; do
    mkdir -p "$app/share/icons/hicolor/${size}x${size}/apps"
    rsvg-convert -w "$size" -h "$size" -o "$app/share/icons/hicolor/${size}x${size}/apps/cn.lemonit.Lemi.png" "$svg"
  done
  mkdir -p "$app/share/icons/hicolor/scalable/apps"
  install -m 0644 "$svg" "$app/share/icons/hicolor/scalable/apps/cn.lemonit.Lemi.svg"
  mkdir -p "$root/usr/share/icons"
  cp -R "$app/share/icons/hicolor" "$root/usr/share/icons/"
  # 菜单项：系统安装版用 /usr/bin/lemi，解压版里放一份用程序绝对路径时再改的模板
  sed 's|@EXEC@|lemi|' "$LINUX/packaging/cn.lemonit.Lemi.desktop" > "$root/usr/share/applications/cn.lemonit.Lemi.desktop"
  sed 's|@EXEC@|/opt/lemi/Lemi|' "$LINUX/packaging/cn.lemonit.Lemi.desktop" > "$app/share/applications/cn.lemonit.Lemi.desktop"
  local today
  today="$(date -u +%Y-%m-%d)"
  sed -e "s|@VERSION@|$V|" -e "s|@DATE@|$today|" "$LINUX/packaging/cn.lemonit.Lemi.metainfo.xml" > "$root/usr/share/metainfo/cn.lemonit.Lemi.metainfo.xml"
  cp "$root/usr/share/metainfo/cn.lemonit.Lemi.metainfo.xml" "$app/share/metainfo/"
  ln -s ../../opt/lemi/Lemi "$root/usr/bin/lemi"
  chmod -R u+rwX,go+rX,go-w "$root"

  if want tar; then
    local name="Lemi-$V-linux-$arch-portable"
    echo "  ${name}.tar.gz"
    mkdir -p "$work/tar"
    cp -a "$app" "$work/tar/lemi"
    tar --owner=0 --group=0 --numeric-owner -C "$work/tar" -czf "$out/$name.tar.gz" lemi
  fi
  if want deb; then
    local deb="lemi_${PKGV}_${goarch}.deb"
    echo "  ${deb}"
    mkdir -p "$root/DEBIAN"
    local kb
    kb="$(du -sk --exclude=DEBIAN "$root" | cut -f1)"
    cat > "$root/DEBIAN/control" <<EOF
Package: lemi
Version: $PKGV
Section: database
Priority: optional
Architecture: $goarch
Installed-Size: $kb
Depends: libgtk-4-1 (>= 4.6), libgtksourceview-5-0 (>= 5.4)
Maintainer: LemonIT.CN <https://github.com/LemonITCN/lemi>
Homepage: https://github.com/LemonITCN/lemi
Description: Manage databases and backups, with an AI assistant
 Lemi is a database workbench with a native SQL console, spreadsheet-style
 data editing, a table designer, ER diagrams, import and export, scheduled
 backups and an AI assistant that works inside your workspace.
EOF
    dpkg-deb --root-owner-group -Zxz --build "$root" "$out/$deb" >/dev/null
    rm -rf "$root/DEBIAN"
  fi
  if want rpm; then
    local rpm="lemi-$PKGV.$rpmarch.rpm"
    echo "  ${rpm}"
    local top="$work/rpm"
    mkdir -p "$top/BUILD" "$top/RPMS" "$top/SOURCES" "$top/SPECS" "$top/SRPMS" "$top/BUILDROOT"
    sed "s|@VERSION@|$PKGV|" "$LINUX/packaging/lemi.spec" > "$top/SPECS/lemi.spec"
    rpmbuild -bb --quiet --target "$rpmarch" --define "_topdir $top" --define "lemi_root $root" "$top/SPECS/lemi.spec" >/dev/null
    find "$top/RPMS" -name '*.rpm' -exec cp {} "$out/$rpm" \;
    [ -f "$out/$rpm" ] || { echo "rpmbuild 没有产出 rpm" >&2; exit 1; }
  fi

  if [ $SELFTEST = 1 ]; then
    local dest="$out/selftest-$arch"
    rm -rf "$dest"
    echo "自测（${arch}，${TEST_LANG}）…"
    set +e
    timeout 900 xvfb-run -a -s "-screen 0 1600x1000x24" dbus-run-session -- \
      env GSK_RENDERER=cairo NO_AT_BRIDGE=1 GTK_A11Y=none "$app/Lemi" --selftest "$dest" --lang "$TEST_LANG" > "$work/selftest.log" 2>&1
    local code=$?
    set -e
    grep '^selftest:' "$work/selftest.log" | tail -n 3 || true
    cp "$work/selftest.log" "$dest/ui.log" 2>/dev/null || true
    if [ $code != 0 ]; then
      echo "自测没有全部通过（退出码 ${code}），截图与报告在 ${dest}（未接上的公共引擎方法也记为失败）" >&2
    else
      echo "自测通过，截图与报告在 ${dest}"
    fi
  fi
  rm -rf "$work"
}

if [ $INSIDE = 1 ]; then
  inside "$ARCH" "/out" "/out/.build/$ARCH/lemi-core"
  exit 0
fi

# =====================================================================
# 第一段：宿主机上编核心、准备构建镜像、调用第二段
# =====================================================================
case "$ARCH" in
  "") ARCHES=("$(native_arch)") ;;
  all) ARCHES=(x64 arm64) ;;
  x64|arm64) ARCHES=("$ARCH") ;;
  *) echo "--arch 只能是 x64、arm64 或 all" >&2; exit 2 ;;
esac

OUT="${OUT:-$LINUX/dist}"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"
echo "Lemi Linux 客户端 ${V}（${ARCHES[*]}），输出到 ${OUT}"

# ---------- 1. 核心 lemi-core（同一份 lemi 可执行文件，复用服务器版的构建脚本） ----------
GO_TARGETS=()
for a in "${ARCHES[@]}"; do GO_TARGETS+=("linux/$(goarch_of "$a")"); done
CORE_ARGS=(--no-package)
[ $SKIP_CONSOLE = 1 ] && CORE_ARGS+=(--skip-console)
echo "编译核心 …"
OUT="$OUT/.build/core" LEMI_VERSION="$V" bash "$ROOT/scripts/build.sh" "${CORE_ARGS[@]}" "${GO_TARGETS[@]}"
for a in "${ARCHES[@]}"; do
  mkdir -p "$OUT/.build/$a"
  cp "$OUT/.build/core/bin/linux-$(goarch_of "$a")/lemi" "$OUT/.build/$a/lemi-core"
done

# ---------- 2. 界面与打包 ----------
for a in "${ARCHES[@]}"; do
  if [ $DOCKER = 0 ]; then
    inside "$a" "$OUT" "$OUT/.build/$a/lemi-core"
    continue
  fi
  goarch="$(goarch_of "$a")"
  image="${LEMI_GTK_IMAGE:-lemi-gtk-build:$a}"
  if ! docker image inspect "$image" >/dev/null 2>&1; then
    echo "构建镜像 ${image} …"
    build_args=()
    [ -n "${APT_MIRROR:-}" ] && build_args+=(--build-arg "APT_MIRROR=$APT_MIRROR")
    [ -n "${RUSTUP_MIRROR:-}" ] && build_args+=(--build-arg "RUSTUP_MIRROR=$RUSTUP_MIRROR")
    [ -n "${CARGO_REGISTRY+x}" ] && build_args+=(--build-arg "CARGO_REGISTRY=$CARGO_REGISTRY")
    docker build --platform "linux/$goarch" ${build_args[@]+"${build_args[@]}"} -t "$image" \
      -f "$LINUX/docker/build.Dockerfile" "$LINUX/docker"
  fi
  inner=(--arch "$a" --lang "$TEST_LANG")
  for o in "${ONLY[@]}"; do inner+=(--only "$o"); done
  [ $SELFTEST = 1 ] && inner+=(--selftest)
  docker run --rm --platform "linux/$goarch" --name "lemi-gtk-pkg-$a-$$" \
    -e LEMI_VERSION="$V" -e CARGO_CONFIG="${CARGO_CONFIG:-}" -e CARGO_TERM_COLOR=never \
    -v "$ROOT":/work \
    -v "${LEMI_GTK_REGISTRY_VOLUME:-lemi-gtk-cargo-registry}":/usr/local/cargo/registry \
    -v "${LEMI_GTK_TARGET_VOLUME:-lemi-gtk-target-$a}":/work/lemi-desktop/linux/target \
    -v "$OUT":/out \
    "$image" bash /work/lemi-desktop/scripts/build-linux.sh --inside "${inner[@]}"
done

# ---------- 校验和 ----------
(
  cd "$OUT"
  shopt -s nullglob
  files=(Lemi-"$V"-linux-*.tar.gz lemi_"$PKGV"_*.deb lemi-"$PKGV".*.rpm)
  [ ${#files[@]} -gt 0 ] || exit 0
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "${files[@]}" > SHA256SUMS-linux
  else shasum -a 256 "${files[@]}" > SHA256SUMS-linux
  fi
)
echo "完成："
ls -l "$OUT"
