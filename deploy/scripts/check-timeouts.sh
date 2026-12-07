#!/usr/bin/env bash
# 超时不等式门禁（不依赖 docker）：
#
#   stop_grace_period >= LD_HTTP_SHUTDOWN_SEC + LD_TASK_DRAIN + 5s
#
# 只改一层等于没改：HTTP 还在排空、compose 已经 SIGKILL，表现是"优雅关闭配置了但没用"。
# 用法：bash deploy/scripts/check-timeouts.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$SCRIPT_DIR/lib/common.sh"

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

shutdown="$(read_env LD_HTTP_SHUTDOWN_SEC 30)"
drain="$(read_env LD_TASK_DRAIN 30s)"
shutdown_sec="$(to_sec "$shutdown")"
drain_sec="$(to_sec "$drain")"

fail=0
ok() { printf '  \033[32m✓\033[0m %s\n' "$1"; }
ng() { printf '  \033[31m✗\033[0m %s\n' "$1"; fail=1; }

if [ "$shutdown_sec" -lt 1 ] || [ "$shutdown_sec" -gt 120 ]; then
  ng "LD_HTTP_SHUTDOWN_SEC=${shutdown} 非法（应为 1–120 的整数秒）"
  shutdown_sec=30
fi
if [ "$drain_sec" -lt 0 ]; then
  ng "LD_TASK_DRAIN=${drain} 非法（应为 30s / 1m 这类 duration）"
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
