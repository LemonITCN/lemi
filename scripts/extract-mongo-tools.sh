#!/usr/bin/env bash
# 从 MongoDB Database Tools 官方归档里只取 mongodump、mongorestore，打成 Lemi 用的工具包（docs/drivers/mongodb.md §11.3）。
#
# 用法：
#   scripts/extract-mongo-tools.sh <官方归档文件> <平台> <版本> <输出目录>
#     平台：linux-amd64 | linux-arm64 | darwin-arm64 | darwin-amd64 | windows-amd64
#     版本：如 100.20.1，必须与官方归档一致
#   分两步（在没有 unzip 的环境里打包时用）：
#   scripts/extract-mongo-tools.sh --stage <官方归档文件> <平台> <版本> <暂存目录>   只解出文件并写说明
#   scripts/extract-mongo-tools.sh --pack <暂存目录> <平台> <版本> <输出目录>        只打包（需要 GNU tar）
#   官方归档必须事先按官方 SHA-256 校验过（CI 里由 .github/workflows/mongo-tools.yml 对照 release.json 校验）。
#
# 产物（写到输出目录）：
#   mongo-tools-<版本>-<平台>.tar.gz     所有平台都用 tar.gz（Lemi 自己解压，不需要 zip）
#   manifest-<版本>-<平台>.json          清单片段，CI 汇总成 lemi-service/internal/dumptools/manifest.json 的 families.mongo
#
# 包内布局（Go 端按此解压与查找，不能改）：没有顶层目录，
#   bin/mongodump、bin/mongorestore     Windows 为 .exe；官方程序原样，不改动、不重新签名
#   LICENSE.md、THIRD-PARTY-NOTICES     原样取自官方归档（Apache License 2.0）
#   README-lemi.txt                     来源、官方归档的 SHA-256、提取了哪些文件
#
# 可复现：文件按名称排序、时间戳固定为 2000-01-01、属主 0/0、权限规范化、gzip 不写文件名与时间（-n），
# 同样的官方归档在同样的环境（ubuntu-24.04 的 GNU tar 1.35 与 gzip 1.12）里总是得到同样的字节，
# 所以仓库里的清单可以预先算好，发布时工作流再核对一遍。打包只能在有 GNU tar 的 Linux 上做。
#
# 可选环境变量：
#   MONGO_ARCHIVE_URL     官方归档的下载地址，写进 README-lemi.txt
#   MONGO_ARCHIVE_SHA256  官方归档的 SHA-256（release.json 里的值），与实际不符时失败

set -euo pipefail

die() {
	if [ "${GITHUB_ACTIONS:-}" = "true" ]; then
		printf '::error::%s\n' "$*" >&2
	else
		printf '[提取] 错误：%s\n' "$*" >&2
	fi
	exit 1
}
log() { printf '[提取] %s\n' "$*" >&2; }

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{ print $1 }'
	else
		shasum -a 256 "$1" | awk '{ print $1 }'
	fi
}

check_platform() {
	case "$1" in
	linux-amd64 | linux-arm64 | darwin-arm64 | darwin-amd64) EXE="" ;;
	windows-amd64) EXE=".exe" ;;
	*) die "未知平台：$1" ;;
	esac
}

check_version() {
	printf '%s' "$1" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || die "版本号格式不对：$1"
}

# stage <官方归档> <平台> <版本> <暂存目录>：解出 bin/mongodump、bin/mongorestore、许可证，写 README-lemi.txt，规范权限。
stage() {
	local archive=$1 platform=$2 version=$3 dir=$4
	[ -f "${archive}" ] || die "官方归档不存在：${archive}"
	check_platform "${platform}"
	check_version "${version}"
	archive=$(cd "$(dirname "${archive}")" && pwd)/$(basename "${archive}")
	local work
	work=$(mktemp -d)
	mkdir -p "${work}/x" "${dir}/bin"
	case "${archive}" in
	*.zip)
		command -v unzip >/dev/null 2>&1 || die "需要 unzip"
		unzip -q "${archive}" -d "${work}/x"
		;;
	*.tgz | *.tar.gz) tar -xzf "${archive}" -C "${work}/x" ;;
	*) die "不认识的归档格式：${archive}" ;;
	esac
	# 官方归档：一个顶层目录 mongodb-database-tools-<平台>-<版本>/，里面 bin/ 与许可证文件
	local top
	top=$(find "${work}/x" -mindepth 1 -maxdepth 1 -type d | head -n 1)
	[ -n "${top}" ] || die "归档里没有顶层目录"
	local p f
	for p in mongodump mongorestore; do
		f="${top}/bin/${p}${EXE}"
		# 不跟随、不接受链接：归档里的程序必须是普通文件
		[ -f "${f}" ] && [ ! -L "${f}" ] || die "归档里缺少 bin/${p}${EXE}"
		cp "${f}" "${dir}/bin/${p}${EXE}"
	done
	for f in LICENSE.md THIRD-PARTY-NOTICES; do
		[ -f "${top}/${f}" ] && [ ! -L "${top}/${f}" ] || die "归档里缺少 ${f}"
		cp "${top}/${f}" "${dir}/${f}"
	done
	rm -rf "${work}"
	local sha
	sha=$(sha256 "${archive}")
	if [ -n "${MONGO_ARCHIVE_SHA256:-}" ] && [ "${MONGO_ARCHIVE_SHA256}" != "${sha}" ]; then
		die "官方归档的 SHA-256 与 release.json 不符（应为 ${MONGO_ARCHIVE_SHA256}，实际 ${sha}）"
	fi
	{
		printf 'MongoDB Database Tools %s（%s）\n\n' "${version}" "${platform}"
		printf '这个包供 Lemi 下载使用（docs/drivers/mongodb.md §11.3），只含官方归档里的 mongodump、mongorestore 与许可证文件，程序未做任何改动。\n'
		printf 'This package is used by Lemi. It contains mongodump and mongorestore from the official MongoDB Database Tools archive, unmodified, with the license files.\n\n'
		printf '官方归档 / Official archive: %s\n' "$(basename "${archive}")"
		printf '下载地址 / URL: %s\n' "${MONGO_ARCHIVE_URL:-https://fastdl.mongodb.org/tools/db/$(basename "${archive}")}"
		printf 'SHA-256: %s\n\n' "${sha}"
		printf '许可证 / License: Apache License 2.0（见 LICENSE.md 与 THIRD-PARTY-NOTICES）\n'
		printf '源代码 / Source: https://github.com/mongodb/mongo-tools/tree/%s\n' "${version}"
	} > "${dir}/README-lemi.txt"
	chmod 0755 "${dir}/bin" "${dir}/bin/"*
	chmod 0644 "${dir}/LICENSE.md" "${dir}/THIRD-PARTY-NOTICES" "${dir}/README-lemi.txt"
}

# pack <暂存目录> <平台> <版本> <输出目录>：可复现地打包，写清单片段。
pack() {
	local dir=$1 platform=$2 version=$3 out=$4
	check_platform "${platform}"
	check_version "${version}"
	tar --version 2>/dev/null | grep -q 'GNU tar' || die "打包需要 GNU tar（请在 Linux 上运行）"
	[ -f "${dir}/bin/mongodump${EXE}" ] && [ -f "${dir}/bin/mongorestore${EXE}" ] || die "暂存目录不完整：${dir}"
	mkdir -p "${out}"
	out=$(cd "${out}" && pwd)
	local name="mongo-tools-${version}-${platform}.tar.gz"
	(
		cd "${dir}"
		TZ=UTC LC_ALL=C tar --sort=name --format=gnu --mtime='2000-01-01 00:00:00' --owner=0 --group=0 --numeric-owner \
			--mode='u+rwX,go+rX,go-w' -cf - bin LICENSE.md README-lemi.txt THIRD-PARTY-NOTICES
	) | gzip -n -9 > "${out}/${name}"
	local sha series
	sha=$(sha256 "${out}/${name}")
	series=$(printf '%s' "${version}" | cut -d. -f1,2)
	printf '{"version":"%s","series":"%s","tag":"%s","platform":"%s","name":"%s","sha256":"%s"}\n' \
		"${version}" "${series}" "tools-mongo-${version}" "${platform}" "${name}" "${sha}" > "${out}/manifest-${version}-${platform}.json"
	log "${name}  ${sha}"
}

case "${1:-}" in
--stage)
	[ "$#" -eq 5 ] || die "用法：--stage <官方归档> <平台> <版本> <暂存目录>"
	stage "$2" "$3" "$4" "$5"
	;;
--pack)
	[ "$#" -eq 5 ] || die "用法：--pack <暂存目录> <平台> <版本> <输出目录>"
	pack "$2" "$3" "$4" "$5"
	;;
*)
	[ "$#" -eq 4 ] || {
		sed -n '2,12p' "$0" >&2
		exit 2
	}
	STAGE=$(mktemp -d)
	trap 'rm -rf "${STAGE}"' EXIT
	stage "$1" "$2" "$3" "${STAGE}"
	pack "${STAGE}" "$2" "$3" "$4"
	;;
esac
