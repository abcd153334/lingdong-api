#!/usr/bin/env bash
# upgrade.sh 的静态契约。
#
# 它是整条链路里**最容易被"整理一下"改坏**的文件：删掉一行 unset、少传一个
# --expect-version、把 Running 检查并进某个分支 —— 都能让一键更新静默失效，
# 而且要等到下一次真实发版才暴露。
#
# 第 1–10 项为静态断言；第 11 项用 mktemp 临时副本实测 init-env 密钥补全与幂等（绝不触碰真实 .env）。
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 2
F=deploy/scripts/upgrade.sh
fail=0
ok() { printf '  \033[32m✓\033[0m %s\n' "$1"; }
ng() { printf '  \033[31m✗\033[0m %s\n' "$1"; fail=1; }

if [ ! -f "$F" ]; then
  ng "找不到 $F"
  exit 1
fi

# 1) DATABASE_URL 必须在首次 compose 之前被清掉。
#    执行器是 systemd 服务，进程环境里带着它自己的 DSN（宿主回环 127.0.0.1:55432）；
#    不清掉就会被 docker compose 的 ${DATABASE_URL:-...} 捕获，容器里连自己 → 崩溃循环
#    （2026-12-02 生产事故）。顺序也重要：写在 compose 之后等于没写。
unset_line=$(grep -n '^unset .*DATABASE_URL' "$F" | head -1 | cut -d: -f1)
compose_line=$(grep -n 'compose_tag .* up -d' "$F" | head -1 | cut -d: -f1)
if [ -n "$unset_line" ] && [ -n "$compose_line" ] && [ "$unset_line" -lt "$compose_line" ]; then
  ok "unset DATABASE_URL 在首次 compose 之前（第 $unset_line 行 < 第 $compose_line 行）"
else
  ng "unset DATABASE_URL 缺失或晚于 compose（unset=$unset_line compose=$compose_line）"
fi

# 2) 健康检查必须同时带版本与 DB 判据。
#    不带 --expect-version 时，`up -d` 没真正换镜像（或被同名旧镜像顶替）旧进程照样 200。
if grep -q -- '--expect-version' "$F" && grep -q -- '--require-db' "$F"; then
  ok "healthcheck 调用带 --expect-version 与 --require-db"
else
  ng "healthcheck 调用缺 --expect-version 或 --require-db"
fi

# 3) compose up 之后必须立刻判容器是否真的在跑。
#    compose 对"建出来就崩"返回 0，不判就要白等 120s 健康检查，把回滚窗口挤没。
if grep -q 'State.Running' "$F"; then
  ok "compose 之后判容器运行态（State.Running）"
else
  ng "compose 之后没有判 State.Running：建出来就崩的容器会被当成启动成功"
fi

# 4) 备份必须在切换之前。
#    顺序反了就没有可回退的现场，而脚本不会报错。
backup_line=$(grep -n 'backup\.sh' "$F" | head -1 | cut -d: -f1)
if [ -n "$backup_line" ] && [ -n "$compose_line" ] && [ "$backup_line" -lt "$compose_line" ]; then
  ok "备份在切换之前（第 $backup_line 行 < 第 $compose_line 行）"
else
  ng "找不到备份，或备份晚于切换（backup=$backup_line compose=$compose_line）"
fi

# 5) 排空必须在备份之后、切换之前。
#    顺序反了：备份期间新请求继续进来，排空等于没做；排空放在切换后则没有意义。
drain_line=$(grep -n 'SCRIPT_DIR/drain\.sh' "$F" | head -1 | cut -d: -f1)
if [ -n "$drain_line" ] && [ -n "$backup_line" ] && [ -n "$compose_line" ] \
   && [ "$drain_line" -gt "$backup_line" ] && [ "$drain_line" -lt "$compose_line" ]; then
  ok "drain 在备份之后、切换之前（backup=$backup_line drain=$drain_line compose=$compose_line）"
else
  ng "drain 缺失或顺序错误（backup=$backup_line drain=$drain_line compose=$compose_line）"
fi

if [ "$fail" -eq 0 ]; then
  printf 'upgrade.sh 契约检查通过\n'
fi

# 6) drain.sh 必须兼容「上一版后端没有 inflight」。
#    升级时源码先 checkout 到目标版本、旧后端还在跑；缺这条兼容会让此类升级在排空处必然失败。
if grep -q '旧版本后端' deploy/scripts/drain.sh; then
  printf '  \033[32m✓\033[0m drain.sh 兼容没有 inflight 的旧后端（固定等待兜底）\n'
else
  printf '  \033[31m✗\033[0m drain.sh 缺少旧后端兼容：从没有 inflight 的版本升级会在排空处必然失败\n'
  fail=1
fi

# 7) drain.sh 默认必须是「有限宽限」：SSE/流式是常态，归零才放行会让每次有人挂流式
#    页面的升级都卡死在排空处。只有 --strict 才允许硬失败。
if grep -q '排空宽限到期' deploy/scripts/drain.sh && grep -q -- '--strict' deploy/scripts/drain.sh; then
  ok "drain.sh 默认有限宽限（--strict 才硬失败）"
else
  ng "drain.sh 缺少有限宽限：长连接会让升级卡在排空处"
fi

# 8) 升级必须覆盖全部应用服务（backend + plugin-runner + canvas-worker-*），
#    只起 backend 会让新增能力在升级后静默缺席。
if grep -q 'app_services' deploy/scripts/upgrade.sh deploy/scripts/lib/compose.sh \
   && grep -Eq 'up -d --no-deps .*\$APP_SERVICES' deploy/scripts/upgrade.sh; then
  ok "upgrade --app-only 启动全部应用服务（app_services）"
else
  ng "upgrade --app-only 仍只启动 backend：新服务不会随升级拉起"
fi

# 9) 暂存升级必须把暂存 .env 新增键回写真实 deploy/.env：
#    promoteDeploy 有意跳过 .env，而新 compose 对新增密钥使用 :? 强校验。
if grep -q 'sync_staged_env_to_real' deploy/scripts/init-env.sh; then
  ok "init-env 在暂存路径回写真实 deploy/.env 缺失键"
else
  ng "init-env 缺少暂存 .env 缺失键回写：升级后真实 .env 缺新键会让 compose 直接失败"
fi

# 10) tag-release --pull 必须同时准备辅助服务镜像（runner / canvas-worker）。
if grep -q 'ensure_service_image' deploy/scripts/tag-release.sh; then
  ok "tag-release 准备辅助服务镜像（runner / canvas-worker）"
else
  ng "tag-release 缺少辅助服务镜像准备：--pull 升级后新服务无镜像"
fi

# 11) 入库 deploy/.env 模板不得内置固定密钥（公开仓库会导致新装实例共用公开加密/签名密钥）；
#     空密钥必须能被 init-env.sh 首次自动生成且幂等（二次运行与管理员自定义非空值均不被覆盖）。
if [ -f deploy/.env ]; then
  leak=0
  for sk in APP_ENCRYPTION_KEY POSTGRES_PASSWORD REDIS_PASSWORD PLUGIN_RUNNER_TOKEN LD_CANVAS_WORKER_SECRET; do
    if grep -qE "^${sk}=.+" deploy/.env; then leak=1; fi
  done
  if [ "$leak" -eq 0 ]; then
    ok "入库 deploy/.env 未内置固定密钥值"
  else
    ng "入库 deploy/.env 含非空密钥值：公开固定密钥会被所有新装实例共用"
  fi
fi

INIT_TMP="$(mktemp -d 2>/dev/null || true)"
if [ -n "$INIT_TMP" ]; then
  cp deploy/.env "$INIT_TMP/.env"
  if ENV_FILE="$INIT_TMP/.env" bash deploy/scripts/init-env.sh >/dev/null 2>&1; then
    s1="$(grep -E '^APP_ENCRYPTION_KEY=' "$INIT_TMP/.env" | tail -n 1 | cut -d= -f2)"
    dup=0
    for sk in APP_ENCRYPTION_KEY POSTGRES_PASSWORD REDIS_PASSWORD PLUGIN_RUNNER_TOKEN LD_CANVAS_WORKER_SECRET; do
      cnt="$(grep -cE "^${sk}=" "$INIT_TMP/.env" || true)"
      val="$(grep -E "^${sk}=" "$INIT_TMP/.env" | tail -n 1 | cut -d= -f2)"
      if [ "$cnt" -ne 1 ] || [ -z "$val" ]; then dup=1; fi
    done
    if [ "$dup" -eq 0 ] && [ "${#s1}" -eq 64 ]; then
      ok "init-env 从空值模板首次生成全部 5 个独立密钥且无重复键"
    else
      ng "init-env 未正确填充空值密钥或产生重复键"
    fi
    sed -i 's/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=custom-pw-123/' "$INIT_TMP/.env"
    if ENV_FILE="$INIT_TMP/.env" bash deploy/scripts/init-env.sh >/dev/null 2>&1; then
      s2="$(grep -E '^APP_ENCRYPTION_KEY=' "$INIT_TMP/.env" | tail -n 1 | cut -d= -f2)"
      pw2="$(grep -E '^POSTGRES_PASSWORD=' "$INIT_TMP/.env" | tail -n 1 | cut -d= -f2)"
      if [ "$s1" = "$s2" ] && [ "$pw2" = "custom-pw-123" ]; then
        ok "init-env 二次运行不覆盖已生成密钥与管理员自定义值"
      else
        ng "init-env 二次运行改写了已有非空密钥（会导致库内密文/口令失效）"
      fi
    else
      ng "init-env 二次运行失败"
    fi
  else
    ng "init-env 在入库 .env 模板副本上执行失败"
  fi
  rm -rf "$INIT_TMP"
else
  ng "无法创建临时目录测试 init-env"
fi

exit "$fail"
