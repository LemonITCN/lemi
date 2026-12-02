#!/usr/bin/env bash
# 从 PostgreSQL 官方二进制包里只取 pg_dump、pg_restore、psql 及其依赖库，打成 Lemi 用的客户端工具包（docs/drivers/postgres.md §14）。
#
# 用法：
#   scripts/extract-postgres-tools.sh <官方包> <平台> <版本> <输出目录>
#     官方包：Linux 为放着 PGDG 的 postgresql-client-<主版本> 与 libpq5 两个 .deb 的目录（apt-get download 得到，
#             apt 已按 PGDG 仓库签名校验）；macOS / Windows 为 EDB 的 postgresql-<版本>-<n>-osx|windows-x64-binaries.zip
#     平台：linux-amd64 | linux-arm64 | darwin-arm64 | darwin-amd64 | windows-amd64
#     版本：如 17.6，必须与官方包一致（自检时核对 --version 输出）
#
# 产物（写到输出目录，自检通过后才写）：
#   postgres-client-<版本>-<平台>.tar.gz（Windows 为 .zip）
#   manifest-<版本>-<平台>.json   清单片段，工作流汇总进 lemi-service/internal/dumptools/manifest.json 的 families.postgres
#
# 包内布局（Go 端按此解压与查找，不能改）：没有顶层目录，
#   bin/pg_dump、bin/pg_restore、bin/psql   Windows 为 .exe，所需 DLL 也放 bin/
#   lib/<依赖库>                             仅 Linux、macOS
#   LICENSE                                 PostgreSQL License（取自官方包；Debian 包为 copyright 文件）
#   licenses/                               打包进来的其他库的许可证：Linux 为各依赖库所属软件包的 copyright 文件，
#                                           macOS / Windows 为官方包里能找到的第三方许可证文件
#   README-lemi.txt                         来源、许可证、对应源码地址、提取了哪些文件（Linux 含所属软件包与源码包）、做了哪些改动
#   包内没有符号链接。
#
# 依赖库收集规则（不手写库清单）：
#   Linux：  ldd 给出的传递依赖里，除 glibc 基础库（libc、libm、libpthread、libdl、librt、ld-linux 等）外全部打包：
#            libpq 取自 libpq5 的 .deb，其余（OpenSSL、Kerberos、LDAP、readline、zlib、zstd、lz4 …）取自提取所在的系统。
#            所以要在 PGDG 仍在更新的最老发行版里提取（工作流默认 Ubuntu 22.04），包只要求 glibc 不低于它
#            （README-lemi.txt 写明实际要求的最低 glibc，取自全部文件引用的 GLIBC_x.y 符号版本）。
#            程序 RUNPATH 改为 $ORIGIN/../lib，库改为 $ORIGIN。
#   macOS：  otool -L 递归解析 @rpath / @loader_path / @executable_path；/usr/lib 与 /System 下的系统库不打包；
#            EDB 的通用二进制（x86_64 + arm64）用 lipo 只留目标架构，官方包不含目标架构时以退出码 3 结束（工作流视为该平台缺失）；
#            程序依赖改为 @rpath/<库> 并只留 rpath @loader_path/../lib，库之间改为 @loader_path/<库>，改完重新 ad-hoc 签名。
#   Windows：读 PE 导入表（含延迟导入），在官方 bin/（其次 lib/）里找得到的 DLL 递归打包进 bin/，找不到的视为系统 DLL
#            （其中 VCRUNTIME*/MSVCP* 属于 Visual C++ 运行库，README 里写明需要系统已安装）。
#
# 退出码：0 成功；3 官方包里没有该平台（架构）的程序，不算失败；其他为失败。
#
# 可选环境变量：PG_SOURCE_URL（官方包下载地址，写进 README）、PG_VERIFY_METHOD（校验方式说明）、
#   PG_LICENSE_FILE（官方包里没有 PostgreSQL 许可证文件时用它，工作流取自对应版本源码的 COPYRIGHT）、KEEP_WORK=1（保留中间目录）。
# 所需工具：Linux（只能在 Debian / Ubuntu 上提取）：dpkg-deb、dpkg-query、ldd、patchelf、objdump；macOS：otool、install_name_tool、lipo、codesign；Windows（Git Bash）：python。
# 兼容 macOS 自带的 bash 3.2：不用关联数组、mapfile；变量后紧跟中文时一律写 ${VAR}。

set -euo pipefail

log() { printf '[提取] %s\n' "$*" >&2; }
warn() {
	if [ "${GITHUB_ACTIONS:-}" = "true" ]; then
		printf '::warning::%s\n' "$*" >&2
	else
		printf '[提取] 警告：%s\n' "$*" >&2
	fi
}
# 官方包里没有目标平台的程序：不算失败，工作流据此把该平台记为缺失
skip() {
	printf '[提取] 跳过：%s\n' "$*" >&2
	exit 3
}
die() {
	if [ "${GITHUB_ACTIONS:-}" = "true" ]; then
		printf '::error::%s\n' "$*" >&2
	else
		printf '[提取] 错误：%s\n' "$*" >&2
	fi
	exit 1
}

[ "$#" -eq 4 ] || {
	sed -n '2,9p' "$0" >&2
	exit 2
}

SRC_IN=$1
PLATFORM=$2
VERSION=$3
OUT_IN=$4

printf '%s' "${VERSION}" | grep -Eq '^[0-9]+\.[0-9]+$' || die "版本号格式不对：${VERSION}（例如 17.6）"
MAJOR=${VERSION%%.*}
TAG="tools-postgres-${MAJOR}"

case "${PLATFORM}" in
linux-amd64 | linux-arm64) OS=linux EXE="" PKG_EXT=tar.gz ;;
darwin-arm64 | darwin-amd64) OS=darwin EXE="" PKG_EXT=tar.gz ;;
windows-amd64) OS=windows EXE=".exe" PKG_EXT=zip ;;
*) die "不支持的平台：${PLATFORM}" ;;
esac

case "$(uname -s)" in
Linux) HOST=linux ;;
Darwin) HOST=darwin ;;
MINGW* | MSYS* | CYGWIN*) HOST=windows ;;
*) HOST=unknown ;;
esac
[ "${HOST}" = "${OS}" ] || die "平台 ${PLATFORM} 必须在对应系统上提取（需要运行程序自检），当前系统：$(uname -s)"

[ -e "${SRC_IN}" ] || die "官方包不存在：${SRC_IN}"
mkdir -p "${OUT_IN}"
OUT=$(cd "${OUT_IN}" && pwd -P)
PKG_NAME="postgres-client-${VERSION}-${PLATFORM}.${PKG_EXT}"
MANIFEST_NAME="manifest-${VERSION}-${PLATFORM}.json"
SOURCE_URL="https://ftp.postgresql.org/pub/source/v${VERSION}/postgresql-${VERSION}.tar.bz2"

WORK=$(mktemp -d "${TMPDIR:-/tmp}/lemi-pg-tools.XXXXXX")
WORK=$(cd "${WORK}" && pwd -P)
cleanup() {
	rc=$?
	if [ "${KEEP_WORK:-0}" = "1" ]; then
		log "保留中间目录：${WORK}"
	elif [ -d "${WORK}" ]; then
		chmod -R u+w "${WORK}" 2>/dev/null || true
		rm -rf "${WORK}"
	fi
	exit "${rc}"
}
trap cleanup EXIT

SRC="${WORK}/src"
STAGE="${WORK}/stage"
mkdir -p "${SRC}" "${STAGE}/bin"
[ "${OS}" = "windows" ] || mkdir -p "${STAGE}/lib"
: >"${WORK}/syslibs.txt"
: >"${WORK}/bundled.txt"
: >"${WORK}/sources.txt"
: >"${WORK}/source-links.txt"
BINS="pg_dump pg_restore psql"

PY=""
for c in python3 python; do
	if command -v "${c}" >/dev/null 2>&1 && "${c}" -c 'import sys' >/dev/null 2>&1; then
		PY=$(command -v "${c}")
		break
	fi
done

sha256_of() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	else
		shasum -a 256 "$1" | awk '{print $1}'
	fi
}

has_line() { [ -f "$2" ] && grep -qxF -- "$1" "$2"; }

# ---------- 解开官方包 ----------

LICENSE_SRC=""
case "${OS}" in
linux)
	debs=$(find "${SRC_IN}" -maxdepth 1 -type f -name '*.deb' | sort)
	[ -n "${debs}" ] || die "${SRC_IN} 里没有 .deb"
	client_deb=$(printf '%s\n' "${debs}" | grep "/postgresql-client-${MAJOR}_" | head -n 1 || true)
	libpq_deb=$(printf '%s\n' "${debs}" | grep '/libpq5_' | head -n 1 || true)
	[ -n "${client_deb}" ] || die "缺少 postgresql-client-${MAJOR} 的 .deb"
	[ -n "${libpq_deb}" ] || die "缺少 libpq5 的 .deb"
	command -v dpkg-deb >/dev/null 2>&1 && command -v dpkg-query >/dev/null 2>&1 || die "Linux 包只能在 Debian / Ubuntu 上提取（需要 dpkg-deb、dpkg-query）"
	for d in "${client_deb}" "${libpq_deb}"; do
		log "解开 $(basename "${d}")"
		dpkg-deb -x "${d}" "${SRC}"
	done
	LIBPQ_PKG_DESC="libpq5 $(dpkg-deb -f "${libpq_deb}" Version)（PGDG，源码包 $(dpkg-deb -f "${libpq_deb}" Source | awk '{print $1}')）"
	SRCBIN="${SRC}/usr/lib/postgresql/${MAJOR}/bin"
	LIBPQ_DIR=$(dirname "$(find "${SRC}/usr/lib" -name 'libpq.so.5*' -type f | head -n 1)")
	[ -d "${LIBPQ_DIR}" ] || die "libpq5 的 .deb 里没有 libpq.so.5"
	LICENSE_SRC="${SRC}/usr/share/doc/postgresql-client-${MAJOR}/copyright"
	;;
darwin | windows)
	case "${SRC_IN}" in
	*.zip) ;;
	*) die "macOS / Windows 需要 EDB 的 binaries.zip" ;;
	esac
	if command -v unzip >/dev/null 2>&1; then
		unzip -q "${SRC_IN}" -d "${SRC}"
	else
		[ -n "${PY}" ] || die "解压 zip 需要 unzip 或 python"
		"${PY}" -I -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extractall(sys.argv[2])' "${SRC_IN}" "${SRC}"
	fi
	found=$(find "${SRC}" -type f -path "*/bin/pg_dump${EXE}" | head -n 1)
	[ -n "${found}" ] || die "官方包里没有 bin/pg_dump${EXE}"
	SRCBIN=$(cd "$(dirname "${found}")" && pwd -P)
	# PostgreSQL 自己的许可证文件叫 COPYRIGHT；找不到时用工作流从对应版本源码取来的那份
	LICENSE_SRC=$(find "${SRC}" -maxdepth 4 -type f -name 'COPYRIGHT' | head -n 1 || true)
	if [ -z "${LICENSE_SRC}" ] && [ -n "${PG_LICENSE_FILE:-}" ]; then
		LICENSE_SRC=${PG_LICENSE_FILE}
	fi
	;;
esac
for b in ${BINS}; do
	[ -f "${SRCBIN}/${b}${EXE}" ] || die "官方包里没有 bin/${b}${EXE}"
done
[ -n "${LICENSE_SRC}" ] && [ -f "${LICENSE_SRC}" ] || die "官方包里没有 PostgreSQL 许可证文件（可用 PG_LICENSE_FILE 指定源码里的 COPYRIGHT）"
grep -q 'PostgreSQL' "${LICENSE_SRC}" || die "许可证文件 ${LICENSE_SRC} 不是 PostgreSQL License"
mkdir -p "${STAGE}/licenses"

# ---------- Linux：ldd 收集 + patchelf ----------

is_glibc_core() {
	case "$1" in
	linux-vdso.so* | linux-gate.so* | ld-linux*.so* | ld64.so* | libc.so.* | libm.so.* | libmvec.so.* | libpthread.so.* | libdl.so.* | \
		librt.so.* | libresolv.so.* | libutil.so.* | libanl.so.* | libnsl.so.* | libnss_*.so.* | libthread_db.so.*)
		return 0
		;;
	esac
	return 1
}

# 依赖库文件属于哪个软件包（ldd 给的 /lib/… 在 usrmerge 后登记为 /usr/lib/…，也可能是符号链接）
owner_pkg() {
	local p=$1 real c out
	real=$(readlink -f "${p}")
	for c in "${p}" "/usr${p}" "${real}" "/usr${real}"; do
		out=$(dpkg-query -S "${c}" 2>/dev/null | grep -v '^diversion' | head -n 1 || true)
		if [ -n "${out}" ]; then
			# 「libssl3t64:arm64: /usr/lib/…」或「pkg1, pkg2: /usr/…」→ 第一个包名，去掉 :架构（包名会用作文件名，Lemi 解压时拒绝带冒号的路径）
			out=${out%%: *}
			out=${out%%,*}
			printf '%s\n' "${out%%:*}"
			return 0
		fi
	done
	return 1
}

collect_linux() {
	command -v ldd >/dev/null 2>&1 || die "缺少 ldd"
	command -v patchelf >/dev/null 2>&1 || die "缺少 patchelf"
	local libs="${WORK}/libs.tsv" b out line name path
	: >"${libs}"
	for b in ${BINS}; do
		# libpq 用 .deb 里的那一份（系统上可能没装或版本不同）
		out=$(env -u LD_PRELOAD LD_LIBRARY_PATH="${LIBPQ_DIR}" ldd "${SRCBIN}/${b}" 2>&1) || die "ldd bin/${b} 失败：${out}"
		if printf '%s\n' "${out}" | grep -q 'not found'; then
			die "bin/${b} 有找不到的依赖（先在提取环境里 apt-get install postgresql-client-${MAJOR}）：$(printf '%s\n' "${out}" | grep 'not found' | tr '\n' ' ')"
		fi
		while IFS= read -r line; do
			case "${line}" in *'=>'*) ;; *) continue ;; esac
			name=$(printf '%s\n' "${line}" | awk '{print $1}')
			path=$(printf '%s\n' "${line}" | awk '{print $3}')
			case "${path}" in /*) ;; *) continue ;; esac
			is_glibc_core "${name}" && continue
			has_line "${name}	${path}" "${libs}" || printf '%s\t%s\n' "${name}" "${path}" >>"${libs}"
		done <<EOF
${out}
EOF
		cp "${SRCBIN}/${b}" "${STAGE}/bin/${b}"
	done
	local dup
	dup=$(cut -f1 "${libs}" | sort | uniq -d)
	[ -z "${dup}" ] || die "同名依赖库指向不同文件：${dup}"
	local pkg src srcver ver doc distro c
	distro=$(. /etc/os-release && echo "${ID:-}")
	while IFS='	' read -r name path; do
		[ -n "${name}" ] || continue
		cp -L "${path}" "${STAGE}/lib/${name}"
		chmod 644 "${STAGE}/lib/${name}"
		case "${path}" in
		"${SRC}"/*)
			printf '%s  %s\n' "${name}" "${LIBPQ_PKG_DESC}" >>"${WORK}/bundled.txt"
			if [ -f "${SRC}/usr/share/doc/libpq5/copyright" ]; then
				cp "${SRC}/usr/share/doc/libpq5/copyright" "${STAGE}/licenses/libpq5.copyright"
				chmod 644 "${STAGE}/licenses/libpq5.copyright"
			fi
			log "收集依赖库 lib/${name}（libpq5 的 .deb）"
			continue
			;;
		esac
		pkg=$(owner_pkg "${path}") || die "找不到 ${path} 属于哪个软件包"
		ver=$(dpkg-query -W -f '${Version}' "${pkg}")
		src=$(dpkg-query -W -f '${source:Package}' "${pkg}")
		srcver=$(dpkg-query -W -f '${source:Version}' "${pkg}")
		printf '%s  %s %s（源码包 %s %s）\n' "${name}" "${pkg}" "${ver}" "${src}" "${srcver}" >>"${WORK}/bundled.txt"
		if ! has_line "${src} ${srcver}" "${WORK}/sources.txt"; then
			printf '%s %s\n' "${src}" "${srcver}" >>"${WORK}/sources.txt"
			case "${distro}" in
			ubuntu) printf '  %s %s: https://launchpad.net/ubuntu/+source/%s/%s\n' "${src}" "${srcver}" "${src}" "${srcver}" >>"${WORK}/source-links.txt" ;;
			*) printf '  %s %s: https://snapshot.debian.org/package/%s/%s/\n' "${src}" "${srcver}" "${src}" "${srcver}" >>"${WORK}/source-links.txt" ;;
			esac
		fi
		if [ ! -f "${STAGE}/licenses/${pkg}.copyright" ]; then
			doc=""
			for c in "/usr/share/doc/${pkg}/copyright" "/usr/share/doc/${src}/copyright"; do
				if [ -f "${c}" ]; then
					doc=${c}
					break
				fi
			done
			if [ -n "${doc}" ]; then
				cp -L "${doc}" "${STAGE}/licenses/${pkg}.copyright"
				chmod 644 "${STAGE}/licenses/${pkg}.copyright"
			else
				warn "${pkg} 没有 copyright 文件，README 里只列源码包地址"
			fi
		fi
		log "收集依赖库 lib/${name}（${pkg} ${ver}）"
	done <"${libs}"
	for b in ${BINS}; do
		patchelf --set-rpath '$ORIGIN/../lib' --force-rpath "${STAGE}/bin/${b}"
		strip --strip-unneeded "${STAGE}/bin/${b}" 2>/dev/null || true
	done
	for f in "${STAGE}"/lib/*; do
		[ -f "${f}" ] || continue
		patchelf --set-rpath '$ORIGIN' --force-rpath "${f}"
	done
}

# ---------- macOS：otool 收集 + install_name_tool ----------

# 通用二进制只留目标架构（就地修改 STAGE 里的副本）
thin_darwin() {
	local f=$1 archs
	archs=$(lipo -archs "${f}" 2>/dev/null || true)
	case " ${archs} " in
	*" ${DARWIN_ARCH} "*) ;;
	*) die "${f} 不含 ${DARWIN_ARCH} 架构（${archs}）" ;;
	esac
	if [ "${archs}" != "${DARWIN_ARCH}" ]; then
		lipo -thin "${DARWIN_ARCH}" "${f}" -output "${f}.thin"
		mv -f "${f}.thin" "${f}"
	fi
}

collect_darwin() {
	command -v otool >/dev/null 2>&1 || die "缺少 otool"
	command -v lipo >/dev/null 2>&1 || die "缺少 lipo"
	case "${PLATFORM}" in
	darwin-arm64) DARWIN_ARCH=arm64 ;;
	*) DARWIN_ARCH=x86_64 ;;
	esac
	local archs
	archs=$(lipo -archs "${SRCBIN}/pg_dump" 2>/dev/null || true)
	case " ${archs} " in
	*" ${DARWIN_ARCH} "*) ;;
	*) skip "官方包的程序不含 ${DARWIN_ARCH} 架构（只有 ${archs:-未知}）" ;;
	esac
	local queue="${WORK}/queue.txt" seen="${WORK}/seen.txt" f dep base resolved
	: >"${queue}"
	: >"${seen}"
	for b in ${BINS}; do
		cp "${SRCBIN}/${b}" "${STAGE}/bin/${b}"
		chmod u+w "${STAGE}/bin/${b}"
		thin_darwin "${STAGE}/bin/${b}"
		printf '%s\n' "${SRCBIN}/${b}" >>"${queue}"
	done
	local libdir
	libdir=$(cd "${SRCBIN}/../lib" 2>/dev/null && pwd -P || true)
	while [ -s "${queue}" ]; do
		f=$(head -n 1 "${queue}")
		sed -i '' '1d' "${queue}"
		has_line "${f}" "${seen}" && continue
		printf '%s\n' "${f}" >>"${seen}"
		otool -arch "${DARWIN_ARCH}" -L "${f}" | tail -n +2 | awk '{print $1}' | while IFS= read -r dep; do
			case "${dep}" in
			/usr/lib/* | /System/*)
				has_line "${dep}" "${WORK}/syslibs.txt" || printf '%s\n' "${dep}" >>"${WORK}/syslibs.txt"
				continue
				;;
			esac
			base=$(basename "${dep}")
			resolved=""
			for cand in "${libdir}/${base}" "$(dirname "${f}")/${base}"; do
				if [ -f "${cand}" ]; then
					resolved=${cand}
					break
				fi
			done
			[ -n "${resolved}" ] || die "找不到依赖 ${dep}（${f}）"
			if [ ! -f "${STAGE}/lib/${base}" ]; then
				cp -L "${resolved}" "${STAGE}/lib/${base}"
				chmod 644 "${STAGE}/lib/${base}"
				thin_darwin "${STAGE}/lib/${base}"
				printf '%s\n' "${base}" >>"${WORK}/bundled.txt"
				log "收集依赖库 lib/${base}"
				printf '%s\n' "${resolved}" >>"${queue}"
			fi
		done
	done
	fix() {
		local file=$1 rel=$2 d
		otool -arch "${DARWIN_ARCH}" -L "${file}" | tail -n +2 | awk '{print $1}' | while IFS= read -r d; do
			case "${d}" in /usr/lib/* | /System/*) continue ;; esac
			install_name_tool -change "${d}" "${rel}/$(basename "${d}")" "${file}" 2>/dev/null || true
		done
	}
	for b in ${BINS}; do
		fix "${STAGE}/bin/${b}" "@rpath"
		for rp in $(otool -l "${STAGE}/bin/${b}" | awk '/LC_RPATH/{getline; getline; print $2}'); do
			install_name_tool -delete_rpath "${rp}" "${STAGE}/bin/${b}" 2>/dev/null || true
		done
		install_name_tool -add_rpath "@loader_path/../lib" "${STAGE}/bin/${b}"
	done
	for f in "${STAGE}"/lib/*; do
		[ -f "${f}" ] || continue
		chmod u+w "${f}"
		install_name_tool -id "@rpath/$(basename "${f}")" "${f}" 2>/dev/null || true
		fix "${f}" "@loader_path"
	done
	for f in "${STAGE}"/bin/* "${STAGE}"/lib/*; do
		[ -f "${f}" ] && codesign -f -s - "${f}" >/dev/null 2>&1 || true
	done
}

# ---------- Windows：PE 导入表收集 ----------

pe_imports() {
	"${PY}" -I - "$1" <<'PY'
import struct, sys
d = open(sys.argv[1], "rb").read()
u16 = lambda o: struct.unpack_from("<H", d, o)[0]
u32 = lambda o: struct.unpack_from("<I", d, o)[0]
pe = u32(0x3C)
coff = pe + 4
nsec, optsz = u16(coff + 2), u16(coff + 16)
opt = coff + 20
magic = u16(opt)
dd, base = (opt + 112, struct.unpack_from("<Q", d, opt + 24)[0]) if magic == 0x20B else (opt + 96, u32(opt + 28))
ndd = u32(dd - 4)
secs = []
for i in range(nsec):
    o = opt + optsz + 40 * i
    vsize, va, rawsize, rawptr = struct.unpack_from("<IIII", d, o + 8)
    secs.append((va, max(vsize, rawsize), rawptr))
def off(rva):
    for va, size, raw in secs:
        if va <= rva < va + size:
            return rva - va + raw
    raise ValueError(rva)
def cstr(rva):
    o = off(rva)
    return d[o:d.index(b"\0", o)].decode("ascii")
names = []
if ndd > 1 and u32(dd + 8):
    o = off(u32(dd + 8))
    while True:
        desc = struct.unpack_from("<5I", d, o)
        if not any(desc):
            break
        names.append(cstr(desc[3]))
        o += 20
if ndd > 13 and u32(dd + 104):
    o = off(u32(dd + 104))
    while True:
        desc = struct.unpack_from("<8I", d, o)
        if not any(desc):
            break
        names.append(cstr(desc[1] if desc[0] & 1 else desc[1] - base))
        o += 32
for n in dict.fromkeys(names):
    print(n)
PY
}

collect_windows() {
	[ -n "${PY}" ] || die "Windows 上需要 python 读取 PE 导入表"
	local queue="${WORK}/queue.txt" f dll lower_dll cand
	: >"${queue}"
	for b in ${BINS}; do
		cp "${SRCBIN}/${b}.exe" "${STAGE}/bin/${b}.exe"
		printf '%s\n' "${SRCBIN}/${b}.exe" >>"${queue}"
	done
	while [ -s "${queue}" ]; do
		f=$(head -n 1 "${queue}")
		sed -i '1d' "${queue}"
		for dll in $(pe_imports "${f}" | tr -d '\r'); do
			lower_dll=$(printf '%s' "${dll}" | tr '[:upper:]' '[:lower:]')
			has_line "${lower_dll}" "${WORK}/bundled.txt" && continue
			cand=""
			for dir in "${SRCBIN}" "${SRCBIN}/../lib"; do
				hit=$(find "${dir}" -maxdepth 1 -type f -iname "${dll}" 2>/dev/null | head -n 1 || true)
				if [ -n "${hit}" ]; then
					cand=${hit}
					break
				fi
			done
			if [ -z "${cand}" ]; then
				has_line "${dll}" "${WORK}/syslibs.txt" || printf '%s\n' "${dll}" >>"${WORK}/syslibs.txt"
				continue
			fi
			cp "${cand}" "${STAGE}/bin/$(basename "${cand}")"
			printf '%s\n' "${lower_dll}" >>"${WORK}/bundled.txt"
			printf '%s\n' "${cand}" >>"${queue}"
			log "收集 DLL bin/$(basename "${cand}")"
		done
	done
	if grep -iqE '^(vcruntime|msvcp)[0-9]' "${WORK}/syslibs.txt"; then
		warn "程序依赖 Microsoft Visual C++ 运行库（$(grep -iE '^(vcruntime|msvcp)[0-9]' "${WORK}/syslibs.txt" | tr '\n' ' ')），官方包里没有，需要系统已安装"
	fi
}

case "${OS}" in
linux) collect_linux ;;
darwin) collect_darwin ;;
windows) collect_windows ;;
esac

# macOS / Windows：官方包里的第三方许可证文件（尽量收集；文档、头文件目录不算）
if [ "${OS}" != "linux" ]; then
	find "${SRC}" -maxdepth 5 -type f \( -iname '*licen[cs]e*' -o -iname 'copying*' -o -iname 'copyright*' -o -iname 'notice*' \) \
		! -path '*/doc/*' ! -path '*/html/*' ! -path '*/include/*' | LC_ALL=C sort | head -n 100 | while IFS= read -r f; do
		rel=${f#"${SRC}"/}
		# 路径分隔符、空格、冒号、反斜杠都换成 _（Lemi 解压时拒绝带冒号或反斜杠的路径）
		dst=$(printf '%s' "${rel}" | tr '/ :\\' '____')
		cp "${f}" "${STAGE}/licenses/${dst}"
		chmod 644 "${STAGE}/licenses/${dst}"
	done
fi
rmdir "${STAGE}/licenses" 2>/dev/null || true

# ---------- 许可证与说明 ----------

SYS_NOTE=""
case "${OS}" in
linux)
	command -v objdump >/dev/null 2>&1 || die "缺少 objdump（binutils）"
	GLIBC_MIN=$(for f in "${STAGE}"/bin/* "${STAGE}"/lib/*; do [ -f "${f}" ] && objdump -T "${f}" 2>/dev/null; done |
		grep -o 'GLIBC_[0-9][0-9.]*' | sed 's/GLIBC_//' | sort -t. -k1,1n -k2,2n -k3,3n | tail -n 1)
	[ -n "${GLIBC_MIN}" ] || die "读不出程序要求的 glibc 版本"
	log "要求 glibc ${GLIBC_MIN} 及以上"
	SYS_NOTE="需要 glibc ${GLIBC_MIN} 及以上；除 glibc 基础库外的依赖库都在 lib/。Requires glibc ${GLIBC_MIN} or newer; all libraries other than the glibc core are in lib/."
	;;
darwin)
	SYS_NOTE="只依赖 /usr/lib 与 /System 下的 macOS 系统库。Only macOS system libraries under /usr/lib and /System are used."
	;;
windows)
	SYS_NOTE="以下 DLL 由 Windows 提供；其中 VCRUNTIME*/MSVCP* 属于 Microsoft Visual C++ 2015-2022 运行库（x64），Windows 默认不带，需要另行安装。The DLLs below come from Windows; VCRUNTIME*/MSVCP* belong to the Microsoft Visual C++ 2015-2022 Redistributable (x64), which must be installed separately."
	;;
esac

cp "${LICENSE_SRC}" "${STAGE}/LICENSE"
{
	echo "Lemi PostgreSQL 客户端工具包 / Lemi PostgreSQL client tools"
	echo
	echo "版本 Version: PostgreSQL ${VERSION}（${PLATFORM}）"
	echo "来源 Source: ${PG_SOURCE_URL:-$(basename "${SRC_IN}")}"
	echo "校验 Verification: ${PG_VERIFY_METHOD:-（未提供 / not provided）}"
	echo "许可证 License: PostgreSQL License（见 LICENSE / see LICENSE）"
	echo "对应源码 Corresponding source: ${SOURCE_URL}"
	echo
	echo "提取的文件 Extracted files: bin/pg_dump${EXE} bin/pg_restore${EXE} bin/psql${EXE} 及其依赖库 and their libraries:"
	sed 's/^/  /' "${WORK}/bundled.txt"
	if [ -s "${WORK}/source-links.txt" ]; then
		echo
		echo "依赖库的许可证见 licenses/<软件包>.copyright；对应源码（发行版源码包）："
		echo "Library licenses are in licenses/<package>.copyright; corresponding source packages:"
		cat "${WORK}/source-links.txt"
	elif [ -d "${STAGE}/licenses" ]; then
		echo
		echo "官方包附带的第三方许可证见 licenses/。Third-party license files shipped in the official package are in licenses/."
	fi
	echo
	echo "未打包、需要系统提供的库 System libraries not bundled:"
	echo "  ${SYS_NOTE}"
	sed 's/^/  /' "${WORK}/syslibs.txt"
	echo
	case "${OS}" in
	linux)
		echo "改动 Changes: 程序与库的 RUNPATH 改为 \$ORIGIN/../lib、\$ORIGIN（patchelf），程序去掉调试符号；其余原样复制。"
		echo "RUNPATH of the programs and libraries rewritten to \$ORIGIN/../lib and \$ORIGIN (patchelf) and debug symbols stripped from the programs; everything else is copied unchanged."
		;;
	darwin)
		echo "改动 Changes: 只留 ${DARWIN_ARCH} 架构（lipo），库的引用路径与 rpath 改为 @rpath / @loader_path（install_name_tool），重新 ad-hoc 签名；其余原样复制。"
		echo "Thinned to ${DARWIN_ARCH} (lipo), install names and rpath rewritten to @rpath / @loader_path (install_name_tool) and re-signed ad hoc; everything else is copied unchanged."
		;;
	windows)
		echo "改动 Changes: 没有改动任何文件；程序需要的 DLL 与程序一起放在 bin/。"
		echo "No file was modified; the DLLs the programs need are placed next to them in bin/."
		;;
	esac
} >"${STAGE}/README-lemi.txt"

# ---------- 自检 ----------

for b in ${BINS}; do
	out=$(cd "${STAGE}/bin" && env -u LD_LIBRARY_PATH -u DYLD_LIBRARY_PATH "./${b}${EXE}" --version 2>&1) || die "自检失败：bin/${b} --version：${out}"
	printf '%s' "${out}" | grep -q "(PostgreSQL) ${VERSION}" || die "自检失败：bin/${b} 自报的版本与 ${VERSION} 不符：${out}"
	log "自检通过：${out}"
done
if [ "${OS}" = "linux" ]; then
	# 打包后的程序只能从 lib/ 找到非 glibc 的库
	for b in ${BINS}; do
		if env -u LD_LIBRARY_PATH ldd "${STAGE}/bin/${b}" | grep -v "${STAGE}/lib/" | awk '{print $1}' | while IFS= read -r n; do is_glibc_core "${n}" || echo "${n}"; done | grep -q .; then
			die "bin/${b} 仍引用 lib/ 以外的非 glibc 库：$(env -u LD_LIBRARY_PATH ldd "${STAGE}/bin/${b}" | tr '\n' ' ')"
		fi
	done
fi
if find "${STAGE}" -type l | grep -q .; then
	die "包里不能有符号链接"
fi

# ---------- 打包 ----------

cd "${STAGE}"
find . -type f | sed 's|^\./||' | LC_ALL=C sort >"${WORK}/files.txt"
case "${PKG_EXT}" in
tar.gz)
	if tar --version 2>/dev/null | grep -q 'GNU tar'; then
		tar --owner=0 --group=0 --numeric-owner --mtime='2020-01-01 00:00:00' -czf "${WORK}/${PKG_NAME}" -T "${WORK}/files.txt"
	else
		COPYFILE_DISABLE=1 tar -czf "${WORK}/${PKG_NAME}" -T "${WORK}/files.txt"
	fi
	;;
zip)
	[ -n "${PY}" ] || die "打 zip 需要 python"
	"${PY}" -I - "${WORK}/${PKG_NAME}" "${WORK}/files.txt" <<'PY'
import os, sys, zipfile
out, lst = sys.argv[1], sys.argv[2]
names = [l.rstrip("\r\n") for l in open(lst, encoding="utf-8") if l.strip()]
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED) as z:
    for n in names:
        zi = zipfile.ZipInfo(n, date_time=(2020, 1, 1, 0, 0, 0))
        zi.create_system = 3
        zi.external_attr = (0o100755 if n.startswith("bin/") else 0o100644) << 16
        zi.compress_type = zipfile.ZIP_DEFLATED
        with open(n, "rb") as f:
            z.writestr(zi, f.read(), compresslevel=9)
PY
	;;
esac
cp "${WORK}/${PKG_NAME}" "${OUT}/${PKG_NAME}"
SHA=$(sha256_of "${OUT}/${PKG_NAME}")
printf '{"version":"%s","series":"%s","tag":"%s","platform":"%s","name":"%s","sha256":"%s"}\n' \
	"${VERSION}" "${MAJOR}" "${TAG}" "${PLATFORM}" "${PKG_NAME}" "${SHA}" >"${OUT}/${MANIFEST_NAME}"
log "完成：${OUT}/${PKG_NAME}（SHA-256 ${SHA}）"
