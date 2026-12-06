#!/usr/bin/env bash
# 发布排空：轮询深探的 inflight，归零才返回 0。
#
# 用法：bash deploy/scripts/drain.sh [--wait 60] [--base URL] [--allow-missing]
#
# 为什么用深探：inflight 只在 /api/health?deep=1 下发（浅探保持匿名最小字段）。
# 旧版本没有该字段：默认失败并提示人工确认；--allow-missing 仅用于首次上线兼容。
set -uo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"
source "$(dirname "${BASH_SOURCE[0]}")/lib/compose.sh"

BASE=""
WAIT=60
ALLOW_MISSING=0
while [ $# -gt 0 ]; do
  case "$1" in
    --wait) WAIT="${2-}"; shift 2 ;;
    --base) BASE="${2-}"; shift 2 ;;
    --allow-missing) ALLOW_MISSING=1; shift ;;
    -h|--help) sed -n '2,12p' "$0"; exit 0 ;;
    *) die "未知参数：$1" ;;
  esac
done
case "$WAIT" in ''|*[!0-9]*) die "--wait 必须是整数秒（收到：$WAIT）" ;; esac

if [ -z "$BASE" ]; then
  pub="$(compose port backend 8080 2>/dev/null | head -n1 | tr -d '\r' || true)"
  case "$pub" in
    0.0.0.0:*|:::*) pub="127.0.0.1:${pub##*:}" ;;
  esac
  if [ -n "$pub" ]; then BASE="http://$pub"; else BASE="http://127.0.0.1:$(resolve_app_port)"; fi
fi
require_cmd curl
log "排空探测：$BASE/api/health?deep=1（最多 ${WAIT}s）"

deadline=$(( $(date +%s) + WAIT ))
last=""
while :; do
  out="$(curl -sS --max-time 5 -w '\n%{http_code}' "$BASE/api/health?deep=1" 2>/dev/null || true)"
  code="${out##*$'\n'}"
  body="${out%$'\n'*}"
  inflight="$(printf '%s' "$body" | tr -d '\n' | sed -n 's/.*"inflight":\([0-9][0-9]*\).*/\1/p')"

  if [ -z "$inflight" ]; then
    if [ "$ALLOW_MISSING" = "1" ]; then
      warn "health 未返回 inflight（旧版本或端点异常，HTTP $code）：按 --allow-missing 放行"
      exit 0
    fi
    die "health 未返回 inflight（HTTP $code）：旧版本不支持排空。请人工确认无长请求后加 --allow-missing 重试"
  fi

  last="$inflight"
  if [ "$inflight" = "0" ]; then
    ok "在途请求已归零"
    exit 0
  fi
  if [ "$(date +%s)" -ge "$deadline" ]; then
    die "排空超时：最后 inflight=${last}（HTTP $code）。还有长请求在跑：可加大 --wait，或先摘流后手动确认"
  fi
  sleep 2
done
