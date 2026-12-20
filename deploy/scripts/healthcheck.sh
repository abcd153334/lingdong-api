#!/usr/bin/env bash
# 健康检查：浅探（进程活着）+ 深探（DB/Redis 真可用）。
#
# 为什么要分两层：容器 healthcheck 用深探（Redis 挂了要标 unhealthy 让人看见），
# 但"能不能对外接流量"是另一个问题——deep 失败时站点仍是可用的（门户静态 + API 503）。
# 本脚本把两者都打出来，避免值班把"unhealthy"直接读成"全站挂了"。
#
# 用法：bash deploy/scripts/healthcheck.sh [--wait 90] [--base URL]
#                                          [--expect-version vX.Y.Z] [--require-db]
#
# 升级校验必须同时给 --expect-version 与 --require-db：
#   - 只探 200 抓不到"容器没重建 / -ldflags 注入失效"（旧进程仍在服务，照样 200）；
#   - deep 在 Redis 挂时返回 503，但那时 DB 是好的。所以 --require-db **只看
#     data.deps.db 这个字段**，不把 HTTP 状态当判据 —— 否则 Redis 重启的 10 秒里
#     会把一个健康的新版本判成失败并触发回滚。

source "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"
source "$(dirname "${BASH_SOURCE[0]}")/lib/compose.sh"

BASE=""
WAIT=0
EXPECT=""
REQUIRE_DB=0
while [ $# -gt 0 ]; do
  case "$1" in
    --wait) WAIT="$2"; shift 2 ;;
    --base) BASE="$2"; shift 2 ;;
    --expect-version) EXPECT="$2"; shift 2 ;;
    --require-db) REQUIRE_DB=1; shift ;;
    -h|--help) sed -n '2,18p' "$0"; exit 0 ;;
    *) die "未知参数：$1" ;;
  esac
done

# 默认探测地址**从编排的端口映射解析**，不写死 127.0.0.1:8080。
#
# 写死的后果不是「探不到」，而是「探到别人、还判通过」：宿主机 8080 上完全可能跑着
# 不相干的服务（本机就有一条 frp 隧道通到另一套生产实例）。此时新容器正在崩溃重启，
# 健康检查照样 200，`upgrade` 于是报「已切到 vX」——把最该拦住的失败放行。
# 真机上就是这样：后端压根没起来，检查输出的却是另一套实例的 version/uptime。
#
# 探的是**对外端口**（默认 8088，`APP_PORT` 可改）而不是容器内的 8080：
#   用户走的就是这条链路（入口 → 应用的 8088），入口写错 / 容器没起 / 端口被占
#   这三种故障在这里都会体现；只探容器内会漏掉前两种。
# `compose port` 读的是**实际生效的编排**（含 APP_PORT 与任何 override），
# 所以换端口、加 override 都不需要改本脚本。
default_base() {
  local pub=""
  pub="$(compose port backend 8080 2>/dev/null | head -n1 | tr -d '\r')"
  case "$pub" in
    0.0.0.0:*|:::*) pub="127.0.0.1:${pub##*:}" ;;
  esac
  if [ -n "$pub" ]; then printf 'http://%s' "$pub"; return; fi
  printf 'http://127.0.0.1:%s' "$(resolve_app_port)"
}
if [ -z "$BASE" ]; then BASE="$(default_base)"; fi
log "探测地址：$BASE"

require_cmd curl

# 等待期用：读后端容器状态。区分「慢启动」与「启动失败」的唯一信号 ——
# 后者（如数据库口令错误 28P01）会让容器反复重启，HTTP 探测只能看到 000。
backend_state() {
  command -v docker >/dev/null 2>&1 || return 0
  local cid
  cid="$(compose ps -q backend 2>/dev/null | head -n1 | tr -d '\r')"
  [ -n "$cid" ] || return 0
  docker inspect -f '{{.State.Status}} {{.RestartCount}}' "$cid" 2>/dev/null | tr -d '\r' || true
}

# 失败时把后端状态与日志直接打出来：启动失败的原因在 fatal 那一行，
# 不该让部署者再自己猜"该看哪里"。
dump_backend_logs() {
  printf '\n---- backend 状态与最近日志（启动失败的真实原因）----\n' >&2
  compose ps backend >&2 2>/dev/null || true
  compose logs --tail=60 backend >&2 2>/dev/null || true
  printf -- '------------------------------------------------------\n' >&2
}

probe() {
  local url="$1" out code
  out="$(curl -sS --max-time 5 -w '\n%{http_code}' "$url" 2>/dev/null || true)"
  code="${out##*$'\n'}"
  printf '%s\n%s' "${out%$'\n'*}" "$code"
}

# 从 gin 的紧凑 JSON 里取一个字符串字段（响应是 {code,message,data:{...}} 三层，
# 但字段名在整个响应里唯一，按 `"key":"value"` 直接取即可，不引入 jq 依赖）。
json_str() {
  printf '%s' "$1" | tr -d '\n' | sed -n "s/.*\"$2\":\"\([^\"]*\)\".*/\1/p"
}

deadline=$(( $(date +%s) + WAIT ))
start_ts="$(date +%s)"
attempt=0
seen_version=""
# 只看**本次等待期间**的重启增量：容器可能是上一次失败后留下的，
# 绝对计数会把"已经修好、只是启动稍慢"误判成仍在崩溃循环。
base_state="$(backend_state)"
base_rc="${base_state##* }"
if [ "$base_state" = "$base_rc" ]; then base_rc=0; fi
while :; do
  attempt=$((attempt + 1))
  shallow="$(probe "$BASE/api/health")"
  code="${shallow##*$'\n'}"
  body="${shallow%$'\n'*}"
  if [ "$code" = "200" ]; then
    if [ -z "$EXPECT" ]; then break; fi
    seen_version="$(json_str "$body" version)"
    # 与 Go 侧 health.go 同口径：**前缀匹配**。"v2.8.1-dirty" 也算 v2.8.1。
    # 严格相等会把带后缀的合法版本判成失败，触发一次不必要的回滚。
    case "$seen_version" in "$EXPECT"*) break ;; esac
  fi
  if [ "$(date +%s)" -ge "$deadline" ]; then
    dump_backend_logs
    if [ "$code" = "200" ] && [ -n "$EXPECT" ]; then
      die "版本核对失败：期望 $EXPECT，实际 ${seen_version:-<空>}（$BASE/api/health）—— 镜像可能没重建，或 -ldflags 注入失效"
    fi
    die "浅探失败：HTTP $code（$BASE/api/health）—— 上面是后端最近日志"
  fi
  # 每 ~10 秒看一次容器：重启循环说明是**启动失败**，不是"首次迁移慢"。
  # 继续等到 900 秒只会把真正的错误（例如数据库口令 28P01）藏起来。
  if [ $((attempt % 5)) -eq 0 ]; then
    state="$(backend_state)"
    if [ -n "$state" ]; then
      st="${state%% *}"
      rc="${state##* }"
      case "$st" in
        restarting|exited|dead)
          dump_backend_logs
          die "后端容器状态 $st（不是慢启动）：修好上面的错误后重跑 bash deploy/ld.sh up"
          ;;
      esac
      if [ "$st" != "$rc" ] && [ "$rc" -ge 0 ] 2>/dev/null; then
        delta=$((rc - base_rc))
        # 重启重置为 0 时 delta 为负：说明容器被重建过，不是崩溃循环。
        if [ "$delta" -ge 2 ]; then
          dump_backend_logs
          die "后端在等待期内重启了 $delta 次（启动失败循环）：修好上面的错误后重跑 bash deploy/ld.sh up"
        fi
      fi
    fi
    log "等待后端就绪：HTTP ${code:-000}（已等 $(( $(date +%s) - start_ts ))s）"
  fi
  sleep 2
done

log "浅探（进程存活）"
printf '%s\n' "$body" | tr ',' '\n' | sed -n 's/.*"\(status\|version\|mode\|uptime\|node\)":\("[^"]*"\|[0-9]*\).*/  \1 = \2/p'
if [ -n "$EXPECT" ]; then ok "版本核对通过：$EXPECT"; fi

deep="$(probe "$BASE/api/health?deep=1")"
dcode="${deep##*$'\n'}"
dbody="${deep%$'\n'*}"
log "深探（DB / Redis）"
printf '%s\n' "$dbody" | tr ',' '\n' | sed -n 's/.*"\(db\|redis\|status\)":\("[^"]*"\).*/  \1 = \2/p'

if [ "$REQUIRE_DB" = "1" ]; then
  # 只看 deps.db：HTTP 可能因 Redis 不可用而是 503，但 DB 好就说明新版本能正常服务。
  db_state="$(json_str "$dbody" db)"
  while [ "$db_state" != "ok" ] && [ "$(date +%s)" -lt "$deadline" ]; do
    sleep 2
    deep="$(probe "$BASE/api/health?deep=1")"
    dbody="${deep%$'\n'*}"
    db_state="$(json_str "$dbody" db)"
  done
  if [ "$db_state" != "ok" ]; then
    die "深探未通过：deps.db=${db_state:-<缺失>}（HTTP ${dcode}）—— 数据库不可用，本次切换不算成功"
  fi
  ok "深探通过：db=ok（HTTP $dcode）"
  exit 0
fi

echo
if [ "$dcode" = "200" ]; then
  ok "深探通过（$dcode）"
else
  warn "深探未通过（HTTP $dcode）：依赖有异常。门户仍可访问，API 会返回 503/降级；按上面的 db/redis 字段定位"
fi

# 画布执行面（助手 / 导出）只做**提示**，不参与升级判定：
# 助手未上线时媒体生成（Go 内执行）与画布编辑仍可用，判失败会误导回滚。
# 能力位的权威口径是 `GET /api/canvas/host-capabilities`（需登录），这里只看容器是否在跑。
echo
log "画布执行面（助手 / 导出）"
if command -v docker >/dev/null 2>&1; then
  for svc in canvas-worker-agent canvas-worker-ffmpeg; do
    cid="$(compose ps -q "$svc" 2>/dev/null | head -n1 | tr -d '\r')"
    if [ -n "$cid" ]; then
      ok "$svc 运行中（${cid:0:12}）"
    else
      warn "$svc 未运行：画布助手/导出会返回 503（媒体生成与画布编辑不受影响）"
    fi
  done
else
  warn "未检测到 docker：跳过执行面容器检查"
fi
