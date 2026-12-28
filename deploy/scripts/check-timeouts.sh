#!/usr/bin/env bash
# 超时不等式门禁（不依赖 docker）：
#
#   stop_grace_period >= HTTP 优雅关闭常量 + Worker drain 常量 + 5s
#
# HTTP 关闭与 Worker drain 已固定为 Go 常量（不再支持环境变量覆盖），
# 这里直接从源码提取常量再与 compose 的 stop_grace_period 比对。
# 用法：bash deploy/scripts/check-timeouts.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/../.." && pwd)"

to_sec() {
  local v="$1"
  case "$v" in
    "") echo 0 ;;
    *h) echo $(( ${v%h} * 3600 )) ;;
    *m) echo $(( ${v%m} * 60 )) ;;
    *s) echo "${v%s}" ;;
    *[!0-9]*) echo -1 ;;
    *) echo "$v" ;;
  esac
}

# 从 Go 源码提取 `<name> = <N> * time.Second` 的秒数（找不到输出空）。
go_const_seconds() {
  local file="$1" name="$2"
  [ -f "$file" ] || return 0
  grep -E "^[[:space:]]*(const[[:space:]]+)?${name}[[:space:]]*=" "$file" \
    | head -n1 \
    | grep -oE '[0-9]+[[:space:]]*\*[[:space:]]*time\.Second' \
    | grep -oE '[0-9]+' \
    | head -n1 || true
}

shutdown_sec="$(go_const_seconds "$ROOT_DIR/backend/main.go" httpShutdownDefault)"
drain_sec="$(go_const_seconds "$ROOT_DIR/backend/internal/worker/manager.go" drainDefault)"

fail=0
ok() { printf '  \033[32m✓\033[0m %s\n' "$1"; }
ng() { printf '  \033[31m✗\033[0m %s\n' "$1"; fail=1; }

if ! printf '%s' "$shutdown_sec" | grep -qE '^[0-9]+$'; then
  ng "无法从 backend/main.go 解析 httpShutdownDefault 常量"
  shutdown_sec=30
fi
if ! printf '%s' "$drain_sec" | grep -qE '^[0-9]+$'; then
  ng "无法从 backend/internal/worker/manager.go 解析 drainDefault 常量"
  drain_sec=30
fi
need=$(( shutdown_sec + drain_sec + 5 ))
ok "应用侧：HTTP=${shutdown_sec}s + Worker=${drain_sec}s + 5s = ${need}s"

check_stop() {
  local file="$1" label="$2"
  local raw
  # 只看 backend 服务的 stop_grace_period：文件里 pg/redis 各有自己的值，
  # 取第一个会把 60s（postgres）误当成后端预算。
  raw="$(awk '/^[[:space:]]*backend:/{f=1} f && /stop_grace_period:/{print $2; exit}' "$file" || true)"
  local sec
  sec="$(to_sec "$raw")"
  if [ "$sec" -lt 0 ]; then
    ng "$label stop_grace_period=${raw:-缺失} 无法解析"
    return
  fi
  if [ "$sec" -lt "$need" ]; then
    ng "$label stop_grace_period=${raw} < ${need}s（会把还在排空的进程 SIGKILL）"
  else
    ok "$label stop_grace_period=${raw} ≥ ${need}s"
  fi
}

check_stop "$ROOT_DIR/deploy/docker-compose.yml" "单机"
check_stop "$ROOT_DIR/deploy/docker-compose.external.yml" "外部库"
check_stop "$ROOT_DIR/deploy/optional/cluster/docker-compose.node.yml" "集群"

exit "$fail"
