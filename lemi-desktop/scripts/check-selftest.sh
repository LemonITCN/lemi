#!/usr/bin/env bash
# 检查客户端自测报告（docs/desktop.md §10）：report.json 的 ok 为 true 才算通过，不通过时列出失败的页面与原因并以非零状态退出。
# 三端报告的字段不完全一样（macOS / Linux：pages[].ok、Linux 另有 failed；Windows：pages[].status、problems），这里都认。
# CI 的三个客户端任务都用它（.github/workflows/build.yml）。
#
# 用法：lemi-desktop/scripts/check-selftest.sh <自测输出目录或 report.json>
set -euo pipefail

p="${1:-}"
[ -n "$p" ] || { echo "用法：check-selftest.sh <自测输出目录或 report.json>" >&2; exit 2; }
[ -d "$p" ] && p="$p/report.json"
if [ ! -f "$p" ]; then
  echo "::error::没有自测报告：${p}"
  exit 1
fi
command -v jq >/dev/null 2>&1 || { echo "需要 jq" >&2; exit 2; }

jq -r '"自测报告：ok=\(.ok)，共 \((.pages // []) | length) 项"' "$p"
jq -r '
  [ (.error // empty | tostring | select(. != "") | "启动失败：" + .),
    ((.pages // [])[] | select((.ok == false and ((.skipped // false) | not)) or .status == "failed")
      | "\(.name)：\(.error // .detail // "")"),
    ((.problems // [])[] | tostring) ]
  | unique | .[] | "  " + .' "$p"
if [ "$(jq -r '.ok == true' "$p")" != true ]; then
  echo "::error::自测没有全部通过（${p}）"
  exit 1
fi
echo "自测全部通过"
