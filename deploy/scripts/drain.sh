#!/usr/bin/env bash
# 发布排空：轮询深探的 inflight，尽量等到在途请求归零。
#
# 用法：bash deploy/scripts/drain.sh [--wait 60] [--base URL] [--allow-missing] [--strict]
#
# 语义是**有限宽限**，不是无限等待：
#   - 在 WAIT 秒内归零 → 正常放行；
#   - 到期仍有在途（SSE/流式/大文件下载是长连接，可能永远不归零）→ 告警后继续切换，
#     这些连接会在容器重建时断开并由客户端重连；
#   - `--strict` 才恢复旧行为（到期仍有在途就失败），留给明确要求零在途的人工场景。
#
# 为什么必须改成宽限：长连接（SSE/流式）是常态，而"归零才放行"会让每一次
# 有人挂着流式页面的升级都卡死在排空处，最终只能靠 --no-drain 绕过 ——
# 对不懂命令的管理员等于更新不可用。
#
# 为什么用深探：inflight 只在 /api/health?deep=1 下发（浅探保持匿名最小字段）。
#
# 旧版本没有该字段：默认按「上一版后端」处理 —— 固定等待 WAIT 秒后放行并告警。
# 为什么不能直接失败：updater 会先把源码 checkout 到**目标版本**再切换，于是新的
# drain.sh 面对的仍然是**上一版后端**（它没有 inflight）。硬失败会让「从没有 inflight
# 的版本升级」必然失败（2026-12-07 v2.9.0→v2.9.3 事故）。切到新版本后自动恢复精确排空。
#
# 只有连不上后端（HTTP 000）才判失败：那说明容器没起来，继续切换只会更糟。
# --allow-missing 保留给「明确知道自己在做什么」的人工路径（不等兜底时间）。
set -uo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"
source "$(dirname "${BASH_SOURCE[0]}")/lib/compose.sh"

BASE=""
WAIT=60
ALLOW_MISSING=0
STRICT=0
while [ $# -gt 0 ]; do
  case "$1" in
    --wait) WAIT="${2-}"; shift 2 ;;
    --base) BASE="${2-}"; shift 2 ;;
    --allow-missing) ALLOW_MISSING=1; shift ;;
    --strict) STRICT=1; shift ;;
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
    if [ "$code" = "000" ] || [ -z "$code" ]; then
      die "排空探测连不上后端（HTTP ${code:-000}）：容器可能未启动。先看 docker compose logs backend"
    fi
    # 旧版本后端：无法精确排空，固定等待兜底。切到新版本后下次升级自动恢复精确排空。
    warn "health 未返回 inflight（HTTP $code）：当前是旧版本后端，无法精确排空；固定等待 ${WAIT}s 兜底后继续"
    sleep "$WAIT"
    ok "旧版本兼容排空完成（固定等待 ${WAIT}s）"
    exit 0
  fi

  last="$inflight"
  if [ "$inflight" = "0" ]; then
    ok "在途请求已归零"
    exit 0
  fi
  if [ "$(date +%s)" -ge "$deadline" ]; then
    if [ "$STRICT" = "1" ]; then
      die "排空超时：最后 inflight=${last}（HTTP $code）。还有长请求在跑（--strict 已中止升级）"
    fi
    warn "排空宽限到期：最后 inflight=${last}（HTTP $code）。按有限宽限继续切换；长连接会在切换时断开并重连"
    exit 0
  fi
  sleep 2
done
