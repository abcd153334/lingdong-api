#!/usr/bin/env bash
# 宿主机 Docker 镜像拉取源探测（只提示，不改 /etc/docker/daemon.json）。
#
# 用法: bash deploy/scripts/docker-mirror-probe.sh
#   SKIP_MIRROR_CHECK=1 跳过；DOCKER_MIRROR_CANDIDATES 覆盖候选加速地址（空格分隔）。
# 总耗时上限约 3s（所有请求并发，单请求 max-time 3）。
set -u

[ "${SKIP_MIRROR_CHECK:-0}" = "1" ] && exit 0
if ! command -v curl >/dev/null 2>&1; then
  echo "  WARN 未安装 curl：跳过 Docker 镜像源探测"
  exit 0
fi

direct="https://registry-1.docker.io"
default_mirrors="https://docker.m.daocloud.io https://docker.1panel.live https://docker.1ms.run https://hub.rat.dev"
candidates="${DOCKER_MIRROR_CANDIDATES:-$default_mirrors}"

tmp="$(mktemp -d 2>/dev/null || echo "/tmp/ld-docker-mirror.$$")"
mkdir -p "$tmp" || exit 0
trap 'rm -rf "$tmp"' EXIT

probe() {
  local url="$1" out="$2" res
  res="$(curl -sS -o /dev/null -w '%{http_code} %{time_total}' --connect-timeout 2 --max-time 3 "$url" 2>/dev/null || true)"
  [ -n "$res" ] || res="000 0"
  printf '%s\n' "$res" > "$out"
}

# /v2/ 正常响应是 401（要求鉴权）或 200；其他状态/000 视为不可用。
valid_code() {
  case "${1:-}" in 200|401) return 0 ;; *) return 1 ;; esac
}

probe "$direct/v2/" "$tmp/direct" &
probe "https://ghcr.io/v2/" "$tmp/ghcr" &
i=0
for m in $candidates; do
  i=$((i + 1))
  printf '%s\n' "$m" > "$tmp/url.$i"
  probe "$m/v2/" "$tmp/m.$i" &
done
wait

read -r d_code d_time < "$tmp/direct" || true
if valid_code "${d_code:-000}"; then
  echo "  PASS Docker Hub 直连可达（${d_time}s）；无需镜像加速"
else
  : > "$tmp/valid"
  i=0
  for m in $candidates; do
    i=$((i + 1))
    read -r code t < "$tmp/m.$i" || true
    if valid_code "${code:-000}"; then
      printf '%s %s %s\n' "$t" "$i" "$m" >> "$tmp/valid"
    fi
  done
  if [ -s "$tmp/valid" ]; then
    echo "  WARN Docker Hub 直连不可达；可用加速源（按耗时）："
    sort -n -k1,1 "$tmp/valid" | while read -r t _ m; do
      echo "         $m（${t}s）"
    done
    first="$(sort -n -k1,1 "$tmp/valid" | awk 'NR==1 {print $3}')"
    echo "         建议写入 /etc/docker/daemon.json 的 registry-mirrors 后执行 sudo systemctl restart docker"
    echo "         示例：{\"registry-mirrors\": [\"${first}\"]}"
  else
    echo "  WARN Docker Hub 直连与候选加速源均不可达：拉取基础镜像会失败；请检查出网 DNS/代理，或配置自建镜像仓库"
  fi
fi

read -r g_code g_time < "$tmp/ghcr" || true
if valid_code "${g_code:-000}"; then
  echo "  PASS ghcr.io 可达（${g_time}s）"
else
  echo "  WARN ghcr.io 不可达：ld.sh up --pull 拉发布镜像会失败，将回退本地构建（需能拉基础镜像）"
fi
exit 0
