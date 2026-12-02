#!/usr/bin/env bash
# 从 MongoDB Database Tools 官方归档里只取 mongodump、mongorestore，打成 Lemi 用的工具包（docs/drivers/mongodb.md §11.3）。
#
# 用法：
#   scripts/extract-mongo-tools.sh <官方归档文件> <平台> <版本> <输出目录>
#     平台：linux-amd64 | linux-arm64 | darwin-arm64 | darwin-amd64 | windows-amd64
#     版本：如 100.20.1，必须与官方归档一致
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
# 同样的官方归档在同样的环境（ubuntu-24.04 的 GNU tar 与 gzip）里总是得到同样的字节，所以仓库里的清单可以预先算好，
# 发布时工作流再核对一遍。只能在有 GNU tar 的 Linux 上运行。
#
# 可选环境变量：
#   MONGO_ARCHIVE_URL     官方归档的下载地址，写进 README-lemi.txt
#   MONGO_ARCHIVE_SHA256  官方归档的 SHA-256（release.json 里的值），写进 README-lemi.txt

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

[ "$#" -eq 4 ] || {
	sed -n '2,8p' "$0" >&2
	exit 2
}

ARCHIVE=$1
PLATFORM=$2
VERSION=$3
OUT=$4

[ -f "${ARCHIVE}" ] || die "官方归档不存在：${ARCHIVE}"
printf '%s' "${VERSION}" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$' || die "版本号格式不对：${VERSION}"
case "${PLATFORM}" in
linux-amd64 | linux-arm64 | darwin-arm64 | darwin-amd64) EXE="" ;;
windows-amd64) EXE=".exe" ;;
*) die "未知平台：${PLATFORM}" ;;
esac
tar --version 2>/dev/null | grep -q 'GNU tar' || die "需要 GNU tar（请在 Linux 上运行）"
command -v unzip >/dev/null 2>&1 || die "需要 unzip"
command -v sha256sum >/dev/null 2>&1 || die "需要 sha256sum"

SERIES=$(printf '%s' "${VERSION}" | cut -d. -f1,2)
TAG="tools-mongo-${VERSION}"
NAME="mongo-tools-${VERSION}-${PLATFORM}.tar.gz"
mkdir -p "${OUT}"
OUT=$(cd "${OUT}" && pwd)
ARCHIVE=$(cd "$(dirname "${ARCHIVE}")" && pwd)/$(basename "${ARCHIVE}")

WORK=$(mktemp -d)
trap 'rm -rf "${WORK}"' EXIT
mkdir -p "${WORK}/x" "${WORK}/stage/bin"

# 官方归档：一个顶层目录 mongodb-database-tools-<平台>-<版本>/，里面 bin/ 与许可证文件
case "${ARCHIVE}" in
*.zip) unzip -q "${ARCHIVE}" -d "${WORK}/x" ;;
*.tgz | *.tar.gz) tar -xzf "${ARCHIVE}" -C "${WORK}/x" --no-same-owner ;;
*) die "不认识的归档格式：${ARCHIVE}" ;;
esac
# 不跟随、不接受链接：归档里的程序必须是普通文件
TOP=$(find "${WORK}/x" -mindepth 1 -maxdepth 1 -type d | head -n 1)
[ -n "${TOP}" ] || die "归档里没有顶层目录"
for p in mongodump mongorestore; do
	src="${TOP}/bin/${p}${EXE}"
	[ -f "${src}" ] && [ ! -L "${src}" ] || die "归档里缺少 bin/${p}${EXE}"
	cp "${src}" "${WORK}/stage/bin/${p}${EXE}"
done
for f in LICENSE.md THIRD-PARTY-NOTICES; do
	if [ -f "${TOP}/${f}" ] && [ ! -L "${TOP}/${f}" ]; then
		cp "${TOP}/${f}" "${WORK}/stage/${f}"
	else
		die "归档里缺少 ${f}"
	fi
done

ARCHIVE_SHA=$(sha256sum "${ARCHIVE}" | awk '{ print $1 }')
if [ -n "${MONGO_ARCHIVE_SHA256:-}" ] && [ "${MONGO_ARCHIVE_SHA256}" != "${ARCHIVE_SHA}" ]; then
	die "官方归档的 SHA-256 与 release.json 不符（应为 ${MONGO_ARCHIVE_SHA256}，实际 ${ARCHIVE_SHA}）"
fi
{
	printf 'MongoDB Database Tools %s（%s）\n\n' "${VERSION}" "${PLATFORM}"
	printf '这个包供 Lemi 下载使用（docs/drivers/mongodb.md §11.3），只含官方归档里的 mongodump、mongorestore 与许可证文件，程序未做任何改动。\n'
	printf 'This package is used by Lemi. It contains mongodump and mongorestore from the official MongoDB Database Tools archive, unmodified, with the license files.\n\n'
	printf '官方归档 / Official archive: %s\n' "$(basename "${ARCHIVE}")"
	printf '下载地址 / URL: %s\n' "${MONGO_ARCHIVE_URL:-https://fastdl.mongodb.org/tools/db/$(basename "${ARCHIVE}")}"
	printf 'SHA-256: %s\n\n' "${ARCHIVE_SHA}"
	printf '许可证 / License: Apache License 2.0（见 LICENSE.md 与 THIRD-PARTY-NOTICES）\n'
	printf '源代码 / Source: https://github.com/mongodb/mongo-tools/tree/%s\n' "${VERSION}"
} > "${WORK}/stage/README-lemi.txt"

chmod 0755 "${WORK}/stage/bin" "${WORK}/stage/bin/"*
chmod 0644 "${WORK}/stage/LICENSE.md" "${WORK}/stage/THIRD-PARTY-NOTICES" "${WORK}/stage/README-lemi.txt"

# 可复现的打包
(
	cd "${WORK}/stage"
	TZ=UTC LC_ALL=C tar --sort=name --format=gnu --mtime='2000-01-01 00:00:00' --owner=0 --group=0 --numeric-owner \
		-cf - bin LICENSE.md README-lemi.txt THIRD-PARTY-NOTICES
) | gzip -n -9 > "${OUT}/${NAME}"

SHA=$(sha256sum "${OUT}/${NAME}" | awk '{ print $1 }')
printf '{"version":"%s","series":"%s","tag":"%s","platform":"%s","name":"%s","sha256":"%s"}\n' \
	"${VERSION}" "${SERIES}" "${TAG}" "${PLATFORM}" "${NAME}" "${SHA}" > "${OUT}/manifest-${VERSION}-${PLATFORM}.json"
log "${NAME}  ${SHA}"
