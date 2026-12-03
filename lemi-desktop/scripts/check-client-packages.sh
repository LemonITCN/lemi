#!/usr/bin/env bash
# 核对客户端安装包（docs/desktop.md §11.3、§11.4）：文件名齐全，布局满足客户端在线升级的要求。CI 的客户端任务与发布任务都用它。
#
# 用法：lemi-desktop/scripts/check-client-packages.sh [--only <平台>]… [--version <版本>] [--release] <目录>
#   --only      macos、windows-x64、windows-arm64、linux-x64、linux-arm64（可重复；默认全部）
#   --version   版本号（默认从目录里的安装包文件名推断）
#   --release   发布前的核对：deb / rpm 文件名里的预发布分隔必须已改成「.」（GitHub 会改写「~」），
#               每个安装包都必须列在 <目录>/SHA256SUMS 里且哈希一致
# 检查：
#   macOS    Lemi-<版本>-macos-universal.dmg：有 hdiutil 时挂载（-nobrowse，不出现在 Finder），Lemi.app 里有界面程序与核心、签名完整，
#            核心的 version 与版本号一致
#   Windows  Lemi-<版本>-windows-<架构>-setup.exe 与 -portable.zip：zip 里只有普通文件与目录，一层目录（或根上）有 Lemi.exe 与 lemi-core.exe
#   Linux    Lemi-<版本>-linux-<架构>-portable.tar.gz、lemi_<包版本>_<amd64|arm64>.deb、lemi-<包版本>.<x86_64|aarch64>.rpm：
#            tar.gz 里只有普通文件与目录，一层目录（或根上）有 Lemi 与 lemi-core；有 dpkg-deb / rpm 时核对包里的版本与架构；
#            本机就是 Linux 同一架构时运行包里核心的 version
# 目录里有 SHA256SUMS 时，列在里面的安装包都核对哈希。
set -euo pipefail

ONLY=()
V=""
RELEASE=0
DIR=""
while [ $# -gt 0 ]; do
  case "$1" in
    --only) ONLY+=("${2:-}"); shift ;;
    --version) V="${2:-}"; shift ;;
    --release) RELEASE=1 ;;
    -h|--help) sed -n '2,18p' "$0"; exit 0 ;;
    -*) echo "未知参数：$1" >&2; exit 2 ;;
    *) DIR="$1" ;;
  esac
  shift
done
if [ -z "$DIR" ] || [ ! -d "$DIR" ]; then
  echo "用法：check-client-packages.sh [--only <平台>]… [--version <版本>] [--release] <目录>" >&2
  exit 2
fi
DIR="$(cd "$DIR" && pwd)"
[ ${#ONLY[@]} -gt 0 ] || ONLY=(macos windows-x64 windows-arm64 linux-x64 linux-arm64)
for o in "${ONLY[@]}"; do
  case "$o" in macos|windows-x64|windows-arm64|linux-x64|linux-arm64) ;; *) echo "未知平台：${o}" >&2; exit 2 ;; esac
done

FAIL=0
err() { echo "::error::$*"; FAIL=1; }

# ---------- 版本号 ----------
if [ -z "$V" ]; then
  for f in "$DIR"/Lemi-*-macos-universal.dmg "$DIR"/Lemi-*-windows-*-portable.zip "$DIR"/Lemi-*-linux-*-portable.tar.gz; do
    [ -e "$f" ] || continue
    b="$(basename "$f")"
    b="${b#Lemi-}"
    case "$b" in
      *-macos-universal.dmg) V="${b%-macos-universal.dmg}" ;;
      *-windows-*) V="${b%-windows-*}" ;;
      *-linux-*) V="${b%-linux-*}" ;;
    esac
    [ -n "$V" ] && break
  done
  if [ -z "$V" ]; then
    echo "::error::${DIR} 里没有客户端安装包，推断不出版本号"
    exit 1
  fi
fi
V="${V#v}"
T="~"
PV_DOT="${V//-/.}"     # 发布出去的 deb / rpm 文件名
PV_TILDE="${V//-/$T}"  # 包里的版本（build-linux.sh 的文件名也用它）
echo "核对客户端安装包：版本 ${V}，目录 ${DIR}，平台 ${ONLY[*]}"

sha() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | cut -d' ' -f1
  else shasum -a 256 "$1" | cut -d' ' -f1
  fi
}

# need <文件名>：存在且非空；在 SHA256SUMS 里（发布核对时必须在）且哈希一致
need() {
  local name="$1" want
  if [ ! -s "$DIR/$name" ]; then
    err "缺少 ${name}"
    return 1
  fi
  if [ -f "$DIR/SHA256SUMS" ]; then
    want="$(awk -v n="$name" '{ f = $2; sub(/^\*/, "", f); if (f == n) print $1 }' "$DIR/SHA256SUMS")"
    if [ -n "$want" ]; then
      [ "$want" = "$(sha "$DIR/$name")" ] || err "${name} 的 SHA-256 与 SHA256SUMS 不一致"
    elif [ $RELEASE = 1 ]; then
      err "${name} 不在 SHA256SUMS 里"
    fi
  elif [ $RELEASE = 1 ]; then
    err "缺少 SHA256SUMS"
  fi
  echo "  ${name}"
  return 0
}

# core_version <核心程序>：运行 version，第二个字段必须是版本号
core_version() {
  local out w1 w2 rest
  if ! out="$("$1" version 2>&1)"; then
    err "运行 $(basename "$1") version 失败：${out}"
    return 0
  fi
  read -r w1 w2 rest <<<"$out" || true
  if [ "${w1:-}" != lemi ] || [ "${w2:-}" != "$V" ]; then
    err "核心报告的版本是「${out}」，应为 ${V}"
  fi
}

# 归档里的路径前缀：只有一个顶层目录时是「目录/」，否则为空（与在线升级的 singleRoot 一致）
prefix_of() {
  local tops
  tops="$(sed -e 's#^\./##' -e 's#\\#/#g' | awk -F/ 'NF && $1 != "" { print $1 }' | sort -u)"
  if [ "$(printf '%s\n' "$tops" | grep -c .)" = 1 ]; then
    printf '%s/' "$tops"
  fi
}

check_tar() {
  local name="$1" ui="$2" core="$3" list names prefix
  if ! list="$(tar -tvzf "$DIR/$name")"; then
    err "${name} 不是有效的 tar.gz"
    return 0
  fi
  if printf '%s\n' "$list" | grep -qE '^[^-d]'; then
    err "${name} 里有普通文件与目录以外的东西（链接等），在线升级会拒绝"
  fi
  names="$(tar -tzf "$DIR/$name" | sed 's#^\./##')"
  prefix="$(printf '%s\n' "$names" | prefix_of)"
  # 只有一个顶层的东西且它不是目录时（例如只有一个文件）不算一层目录
  if [ -n "$prefix" ] && ! printf '%s\n' "$names" | awk -v p="$prefix" 'index($0, p) == 1 && length($0) > length(p) { f = 1 } END { exit !f }'; then
    prefix=""
  fi
  local x
  for x in "$ui" "$core"; do
    printf '%s\n' "$names" | grep -qxF "${prefix}${x}" || err "${name} 里没有 ${prefix}${x}"
  done
  if [ "$(uname -s)" = Linux ] && [ "$4" = "$(uname -m)" ]; then
    local tmp
    tmp="$(mktemp -d)"
    if tar -xzf "$DIR/$name" -C "$tmp" "${prefix}${core}"; then
      core_version "$tmp/${prefix}${core}"
    else
      err "从 ${name} 取出核心失败"
    fi
    rm -rf "$tmp"
  fi
}

pick_python() {
  # Windows 上的 python3 可能只是应用商店的占位程序：要真能运行才用
  local p
  for p in python3 python; do
    if command -v "$p" >/dev/null 2>&1 && "$p" -c 'import zipfile' >/dev/null 2>&1; then
      echo "$p"
      return 0
    fi
  done
  return 1
}

check_zip() {
  local name="$1" py
  if ! py="$(pick_python)"; then
    echo "  （没有可用的 Python，跳过 ${name} 的内容检查）"
    return 0
  fi
  local out
  if ! out="$("$py" - "$DIR/$name" "$2" "$3" <<'PY'
import stat, sys, zipfile
path, ui, core = sys.argv[1:4]
names, problems = [], []
try:
    z = zipfile.ZipFile(path)
except zipfile.BadZipFile as e:
    print("不是有效的 zip：%s" % e)
    sys.exit(1)
for info in z.infolist():
    n = info.filename.replace("\\", "/")
    while n.startswith("./"):
        n = n[2:]
    # 只有权限位、没有文件类型位的条目按普通文件算（与 Go 的 archive/zip 一致）
    kind = stat.S_IFMT(info.external_attr >> 16)
    if kind and kind not in (stat.S_IFREG, stat.S_IFDIR):
        problems.append("有普通文件与目录以外的东西（链接等）：" + n)
    if n.startswith("/") or ".." in n.split("/") or ":" in n:
        problems.append("不安全的路径：" + n)
    names.append(n.rstrip("/"))
tops = {n.split("/")[0] for n in names if n}
prefix = ""
if len(tops) == 1:
    t = next(iter(tops))
    if any(n.startswith(t + "/") for n in names):
        prefix = t + "/"
for x in (ui, core):
    if prefix + x not in names:
        problems.append("没有 " + prefix + x)
print("\n".join(problems))
sys.exit(1 if problems else 0)
PY
)"; then
    while IFS= read -r line; do [ -n "$line" ] && err "${name}：${line}"; done <<<"$out"
  fi
}

check_dmg() {
  local name="$1"
  if ! command -v hdiutil >/dev/null 2>&1; then
    echo "  （没有 hdiutil，跳过 ${name} 的内容检查）"
    return 0
  fi
  local mnt app
  mnt="$(mktemp -d)"
  if ! hdiutil attach -nobrowse -noautoopen -noverify -readonly -mountpoint "$mnt" -quiet "$DIR/$name"; then
    err "${name} 挂载失败"
    rmdir "$mnt" 2>/dev/null || true
    return 0
  fi
  app="$mnt/Lemi.app"
  if [ ! -d "$app" ]; then
    err "${name} 里没有 Lemi.app"
  else
    [ -x "$app/Contents/MacOS/Lemi" ] || err "${name} 的 Lemi.app 里没有界面程序 Contents/MacOS/Lemi"
    if [ -x "$app/Contents/Helpers/lemi-core" ]; then
      core_version "$app/Contents/Helpers/lemi-core"
    else
      err "${name} 的 Lemi.app 里没有核心 Contents/Helpers/lemi-core"
    fi
    codesign --verify --deep --strict "$app" >/dev/null 2>&1 || err "${name} 里 Lemi.app 的签名不完整"
    codesign -d --verbose=2 "$app" 2>&1 | grep -E '^(Identifier|Authority|Signature)=' | sed 's/^/    /' || true
  fi
  hdiutil detach "$mnt" -quiet || hdiutil detach "$mnt" -force -quiet || err "卸载 ${name} 失败"
  rmdir "$mnt" 2>/dev/null || true
}

# deb / rpm 的文件名：发布核对时必须是「.」的写法，否则两种都认
pkg_name() {
  local dot="$1" tilde="$2"
  if [ $RELEASE = 1 ] || [ -e "$DIR/$dot" ] || [ ! -e "$DIR/$tilde" ]; then echo "$dot"; else echo "$tilde"; fi
}

for o in "${ONLY[@]}"; do
  case "$o" in
    macos)
      need "Lemi-$V-macos-universal.dmg" && check_dmg "Lemi-$V-macos-universal.dmg"
      ;;
    windows-*)
      a="${o#windows-}"
      need "Lemi-$V-windows-$a-setup.exe" || true
      need "Lemi-$V-windows-$a-portable.zip" && check_zip "Lemi-$V-windows-$a-portable.zip" Lemi.exe lemi-core.exe
      ;;
    linux-*)
      a="${o#linux-}"
      if [ "$a" = x64 ]; then deb=amd64 rpm=x86_64 m=x86_64; else deb=arm64 rpm=aarch64 m=aarch64; fi
      need "Lemi-$V-linux-$a-portable.tar.gz" && check_tar "Lemi-$V-linux-$a-portable.tar.gz" Lemi lemi-core "$m"
      d="$(pkg_name "lemi_${PV_DOT}_${deb}.deb" "lemi_${PV_TILDE}_${deb}.deb")"
      if need "$d" && command -v dpkg-deb >/dev/null 2>&1; then
        [ "$(dpkg-deb -f "$DIR/$d" Version)" = "$PV_TILDE" ] || err "${d} 里的版本不是 ${PV_TILDE}"
        [ "$(dpkg-deb -f "$DIR/$d" Architecture)" = "$deb" ] || err "${d} 的架构不是 ${deb}"
      fi
      r="$(pkg_name "lemi-${PV_DOT}.${rpm}.rpm" "lemi-${PV_TILDE}.${rpm}.rpm")"
      if need "$r" && command -v rpm >/dev/null 2>&1; then
        [ "$(rpm -qp --qf '%{VERSION}' "$DIR/$r" 2>/dev/null)" = "$PV_TILDE" ] || err "${r} 里的版本不是 ${PV_TILDE}"
        [ "$(rpm -qp --qf '%{ARCH}' "$DIR/$r" 2>/dev/null)" = "$rpm" ] || err "${r} 的架构不是 ${rpm}"
      fi
      ;;
  esac
done

if [ $FAIL = 1 ]; then
  echo "::error::客户端安装包核对没有通过"
  exit 1
fi
echo "客户端安装包核对通过"
