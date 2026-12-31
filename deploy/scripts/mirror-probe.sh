#!/bin/sh
# 构建期镜像源探测（alpine apk / Go proxy）：仅用 busybox 自带工具。
#
# 用法: sh mirror-probe.sh <apk|go> [override]
#   override 非空时追加为首选，其余候选始终保留兜底。
# stdout: 每行一个可用源（首行最优）；stderr: 诊断；无可用源退出码 1。
set -u

kind="${1:-}"
override="${2:-}"
case "$override" in
  */) override="${override%/}" ;;
esac

case "$kind" in
  apk)
    # 默认列表同时包含海外官方与国内源；实际由探测决定顺序。
    candidates="https://dl-cdn.alpinelinux.org https://mirrors.tuna.tsinghua.edu.cn https://mirrors.ustc.edu.cn https://mirrors.aliyun.com https://mirrors.huaweicloud.com https://mirrors.cloud.tencent.com"
    arch="$(apk --print-arch 2>/dev/null || echo x86_64)"
    ;;
  go)
    candidates="https://proxy.golang.org https://goproxy.cn https://goproxy.io"
    ;;
  *)
    echo "[mirror] 用法: $0 <apk|go> [override]" >&2
    exit 2
    ;;
esac

# override 置首并去重
all=""
[ -n "$override" ] && all="$override"
for m in $candidates; do
  case " ${all} " in
    *" ${m} "*) ;;
    *) all="${all:+$all }$m" ;;
  esac
done

tmp="${TMPDIR:-/tmp}/ld-mirror-probe.$$"
mkdir -p "$tmp" || exit 1
trap 'rm -rf "$tmp"' EXIT

if [ "$kind" = "go" ]; then
  # Go：可达性过滤，保留候选优先级（Go 自身按 | 回退）。探测模块列表，避免根页误判。
  i=0
  for m in $all; do
    (
      url="$m/github.com/google/uuid/@v/list"
      if timeout 2 wget -q -U 'Go-http-client/1.1' -T 2 -O /dev/null "$url" 2>/dev/null; then
        echo "$i $m" > "$tmp/ok.$i"
        echo "[mirror] go: $m 可用" >&2
      else
        echo "[mirror] go: $m 不可达" >&2
      fi
    ) &
    i=$((i + 1))
  done
  wait
  : > "$tmp/ordered"
  for f in "$tmp"/ok.*; do
    [ -f "$f" ] && cat "$f" >> "$tmp/ordered"
  done
  sort -n -k1,1 "$tmp/ordered" | awk '{print $2}'
else
  # Alpine：2 秒窗口内下载越多越快；0 字节视为不可用。
  i=0
  for m in $all; do
    (
      url="$m/alpine/v3.21/main/$arch/APKINDEX.tar.gz"
      # 使用 apk 的 UA：部分镜像会拒绝 busybox wget 默认 UA（403）
      bytes="$( (timeout 2 wget -q -U 'apk-tools/2.14' -T 2 -O - "$url" 2>/dev/null || true) | wc -c | tr -d ' ')"
      [ -n "$bytes" ] || bytes=0
      pri=1
      [ "$m" = "$override" ] && pri=0
      echo "$pri $bytes $i $m" > "$tmp/r.$i"
      echo "[mirror] apk: $m 2s 探测=${bytes}B" >&2
    ) &
    i=$((i + 1))
  done
  wait
  cat "$tmp"/r.* 2>/dev/null | awk '$2 > 0 {print $1, $2, $3, $4}' | sort -k1,1n -k2,2nr -k3,3n | awk '{print $4}'
fi | {
  any=0
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    any=1
    printf '%s\n' "$line"
  done
  [ "$any" = "1" ] || { echo "[mirror] $kind: 所有候选源均不可用" >&2; exit 1; }
}
