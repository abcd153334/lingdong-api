#!/usr/bin/env bash
# 升级 / 回滚：把"某个已构建的版本"切上去，并等到它真的健康。
#
# 与 tag-release.sh 的分工：那边**构建并记账**，这边**只切版本**。
# 回滚时绝不能重新构建 —— 用当前源码重新构建一个旧 tag，会把"旧版本"变成"披着旧号的新代码"，
# 是最难发现的一类事故。
#
# 用法：bash deploy/scripts/upgrade.sh <TAG> [--no-backup] [--no-preflight] [--app-only]
#                                          [--drain-wait N] [--no-drain]
#                                          [--no-health] [--health-wait N]
#
# 默认会在备份之后、切换之前做一次短排空（60s）。图像密集型发布请先手动
# `bash deploy/scripts/drain.sh --wait 960`，再用 `--no-drain` 切换（避免击穿命令预算）。
#
# --no-health 只给自动更新执行器用：它随后由 Go 侧做唯一一次健康校验。

source "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"
source "$(dirname "${BASH_SOURCE[0]}")/lib/compose.sh"

# 兼容旧 .env：升级到引入 LD_IMAGE 的版本时，幂等补齐缺失键（不覆盖已有值）。
if [ -f "$ENV_FILE" ]; then
  bash "$SCRIPT_DIR/init-env.sh" >/dev/null 2>&1 || true
  refresh_dependency_mode
fi

# 清掉执行器带过来的数据库连接串。
#
# 一键更新的执行器是 systemd 服务，它的 EnvironmentFile（/etc/lingdong/updater.conf）
# 里有 `DATABASE_URL=...@127.0.0.1:55432/...`（宿主回环，给执行器自己连库用）。
# 而 docker compose 里后端的 DATABASE_URL 默认是 `...@postgres:5432/...`（容器内地址）。
# 两者同名不同义：环境变量会盖掉 compose 的默认值，于是容器拿到 127.0.0.1 ——
# 在容器里那是它自己，必然 connection refused，后端进崩溃循环。
#
# 生产事故复现：手工 SSH 跑本脚本一直正常（shell 里没这个变量），用户第一次点
# 一键更新就崩了。这一行是那条路径的唯一区别。
unset DATABASE_URL POSTGRES_PASSWORD

TAG_ARG="${1-}"
shift 2>/dev/null || true
DO_BACKUP=1
DO_PREFLIGHT=1
APP_ONLY=0
FROM_STAGED=0
DO_DRAIN=1
DRAIN_WAIT=60
# 脚本内健康等待。默认与 Go 侧 healthWait 同口径（300s）。
# --no-health 只允许自动更新执行器使用：它随后由 Go 做唯一一次校验，
# 两处都等会把超时翻倍，还会把"起来了但不健康"统一报成 switch_failed。
DO_HEALTH=1
HEALTH_WAIT=300
# 期望版本号默认等于 TAG。回滚时必须能分开：回退镜像的 tag 是 revert-<job>，
# 而它跑出来的 /api/health.version 是 PREV_TAG（v2.2.6）。以前两者绑死，
# 结果是"回滚切换成功、健康校验必失败"——回滚成了必然报错的一条路。
EXPECT_VER=""
while [ $# -gt 0 ]; do
  case "$1" in
    --no-backup) DO_BACKUP=0; shift ;;
    --no-preflight) DO_PREFLIGHT=0; shift ;;
    # --from-staged：应用 tag-release --stage 预先下载好的包。
    # 要求 .release.staged 的版本与 TAG 一致、镜像仍在本地；**不联网**、不重新构建。
    # 备份仍然照做（默认 DO_BACKUP=1）：回滚必须恢复到"刚刚"，不是几小时前的下载时刻。
    --from-staged) FROM_STAGED=1; shift ;;
    --expect-version) EXPECT_VER="${2-}"; shift 2 ;;
    # 默认 60s 短排空；超过 120s 会与命令预算冲突，长排空请手动执行 drain.sh。
    --drain-wait) DRAIN_WAIT="${2-}"; shift 2 ;;
    --no-drain) DO_DRAIN=0; shift ;;
    # 由调用方（自动更新执行器）负责健康校验。手工执行时不要用它：
    # 脚本会立刻返回成功，而容器可能刚建出来就崩。
    --no-health) DO_HEALTH=0; shift ;;
    --health-wait) HEALTH_WAIT="${2-}"; shift 2 ;;
    # 只切应用容器：`up -d` 不带服务名会重新评估 postgres/redis。
    # 新 tag 一旦改动了这两个服务的编排段落（加环境变量、换镜像），
    # docker 就会**重建数据库容器** —— 在有连接的情况下重建 PG 是纯风险，
    # 且停机时间远超"切换应用"的几十秒。一键更新走这个开关。
    --app-only) APP_ONLY=1; shift ;;
    *) die "未知参数：$1" ;;
  esac
done
EXPECT_VER="${EXPECT_VER:-$TAG_ARG}"

[ -n "$TAG_ARG" ] || die "用法：bash deploy/scripts/upgrade.sh <TAG>（TAG 由 tag-release.sh 产出）"
case "$TAG_ARG" in
  local|latest) die "拒绝 $TAG_ARG：发布与回滚必须用明确版本号" ;;
esac

require_docker

# 镜像与源码/编排是两套东西：upgrade 只切**镜像**，而 compose、.env.example 随 tag 变。
# 只切镜像的结果是"跑着 v2.3.1、编排还是 v2.2.14"——新版本新增的环境变量不会传进容器
# （2026-11-28 从 v2.2.14 引导升到 v2.3.1 实测踩到：LD_BUILTIN_PRESETS 没生效，
#  必须手工 checkout 才补上）。
#
# 这里**不自动 checkout**：本脚本就在这个工作区里，执行中改写自己会让 bash 读到半截语句
# （同一原因让执行器副本住在 /opt/lingdong/updater）。只把偏差说清楚，由人做那一步。
if [ -d "$DEPLOY_DIR/../.git" ]; then
  cur_tag="$(git -C "$DEPLOY_DIR/.." describe --tags --exact-match 2>/dev/null || true)"
  # 不在 tag 上（默认分支 main 的常态）时用仓库根 VERSION：与 ld.sh 同一口径，
  # 否则 main 克隆每次升级都会误报"源码/编排未对齐"。
  if [ -z "$cur_tag" ] && [ -f "$ROOT_DIR/VERSION" ]; then
    cur_tag="$(tr -d '[:space:]' < "$ROOT_DIR/VERSION")"
  fi
  if [ "$cur_tag" != "$TAG_ARG" ]; then
    warn "源码/编排未对齐：当前 checkout=${cur_tag:-无 tag}，目标=$TAG_ARG"
    cat <<EOF
  镜像会切到 $TAG_ARG，但 deploy/ 下的编排与脚本仍是当前 checkout 的版本。
  若要新编排生效（新增的环境变量、端口、依赖都在这层），先在 $(cd "$DEPLOY_DIR/.." && pwd) 执行：
    git fetch --tags --force && git checkout $TAG_ARG
  然后再执行一次本命令（幂等，会再备份一次）。

EOF
  fi
fi

# 镜像必须存在，否则 `up -d` 会拿旧的同名镜像或直接失败。
# 本地没有就先试着拉发布镜像：升级/回滚的常规姿势本来就是"拉一个已发布的版本"，
# 以前这里直接 die，用户得先手动 `TAG=… docker compose pull` 才能升级 —— README
# 里也只能写成两步。拉不到（离线 / 私有仓库 / 该 tag 从未发布）再报错并给本地构建的出路。
IMG="$(app_image "$TAG_ARG")"
if [ "$FROM_STAGED" = "1" ]; then
  # 暂存应用：只认本机已有的镜像。任何"再去拉一次"的兜底都会让"下载已完成"
  # 这个承诺失效（断网时变成下载失败），也会把 apply 拖成分钟级。
  STAGED_FILE="$DEPLOY_DIR/.release.staged"
  [ -f "$STAGED_FILE" ] || die "没有 $STAGED_FILE：请先在管理台下载更新（或 tag-release --stage $TAG_ARG）"
  staged_ver="$(grep -E '^version=' "$STAGED_FILE" | cut -d= -f2- || true)"
  [ "$staged_ver" = "$TAG_ARG" ] || die "暂存版本（${staged_ver:-空}）与目标 $TAG_ARG 不一致：请重新下载"
  docker image inspect "$IMG" >/dev/null 2>&1 \
    || die "暂存镜像 $IMG 已不在本地（被清理或磁盘重置）：请重新下载后再试"
  log "应用暂存：$IMG"
elif ! docker image inspect "$IMG" >/dev/null 2>&1; then
  log "本地没有 $IMG，尝试从镜像仓库拉取"
  if TAG="$TAG_ARG" compose pull backend; then
    docker image inspect "$IMG" >/dev/null 2>&1 \
      || die "已执行 pull，但镜像 $IMG 仍不存在（检查编排里的 LD_IMAGE 与 TAG 是否与本次一致）"
  else
    die "拉不到镜像 $IMG —— 离线环境请先执行 tag-release.sh $TAG_ARG 构建同一份源码；本次未做任何变更"
  fi
fi

APP_SERVICES="$(app_services)"
[ -n "$APP_SERVICES" ] || APP_SERVICES="backend"

# 辅助服务镜像（plugin-runner / canvas-worker）必须与 backend 同 tag 就绪：
#   - 暂存应用（--from-staged）只认本地已有镜像，缺了直接报错（不联网）；
#   - 手工升级/回滚：缺 tag 时按期望版本（--expect-version）回退本地 tag 或拉取，
#     覆盖「回滚兜底 tag 为 revert-<id>、但辅助镜像仍按上一版 tag 存在」的场景。
ensure_aux_image() {
  local svc="$1" repo="$2" tag="$3" expect="$4"
  if docker image inspect "$repo:$tag" >/dev/null 2>&1; then
    return 0
  fi
  if [ "$FROM_STAGED" = "1" ]; then
    return 1
  fi
  if [ -n "$expect" ] && [ "$expect" != "$tag" ]; then
    if ! docker image inspect "$repo:$expect" >/dev/null 2>&1; then
      docker pull "$repo:$expect" >/dev/null 2>&1 || true
    fi
    if docker image inspect "$repo:$expect" >/dev/null 2>&1; then
      docker tag "$repo:$expect" "$repo:$tag" && return 0
    fi
  fi
  if TAG="$tag" compose pull "$svc" >/dev/null 2>&1 && docker image inspect "$repo:$tag" >/dev/null 2>&1; then
    return 0
  fi
  return 1
}
if printf '%s\n' "$APP_SERVICES" | grep -qx 'plugin-runner'; then
  runner_repo="$(read_env LD_RUNNER_IMAGE '')"
  [ -n "$runner_repo" ] || runner_repo="lingdong-plugin-runner"
  worker_repo="$(read_env LD_CANVAS_WORKER_IMAGE '')"
  [ -n "$worker_repo" ] || worker_repo="lingdong-canvas-worker"
  ensure_aux_image plugin-runner "$runner_repo" "$TAG_ARG" "$EXPECT_VER" \
    || die "缺少辅助服务镜像 $runner_repo:$TAG_ARG —— 暂存包不完整请重新下载；手工升级请先 tag-release.sh $TAG_ARG --pull"
  ensure_aux_image canvas-worker-agent "$worker_repo" "$TAG_ARG" "$EXPECT_VER" \
    || die "缺少辅助服务镜像 $worker_repo:$TAG_ARG —— 暂存包不完整请重新下载；手工升级请先 tag-release.sh $TAG_ARG --pull"
fi

if [ "$DO_PREFLIGHT" = "1" ]; then
  bash "$SCRIPT_DIR/preflight.sh" || die "preflight 未通过，已中止升级"
fi

if [ "$DO_BACKUP" = "1" ]; then
  log "升级前备份（失败即中止）"
  bash "$SCRIPT_DIR/backup.sh" || die "备份失败，已中止升级（无备份不升级）"
fi

case "$DRAIN_WAIT" in
  ''|*[!0-9]*) die "--drain-wait 必须是整数秒（收到：$DRAIN_WAIT）" ;;
esac
if [ "$DRAIN_WAIT" -gt 120 ]; then
  die "--drain-wait 上限 120s（避免击穿命令预算）；长排空请先手动执行：bash deploy/scripts/drain.sh --wait $DRAIN_WAIT"
fi
if [ "$DO_DRAIN" = "1" ]; then
  log "排空在途请求（最多 ${DRAIN_WAIT}s）"
  if ! bash "$SCRIPT_DIR/drain.sh" --wait "$DRAIN_WAIT"; then
    die "排空未通过（后端不可达，或 --strict 严格模式超时），已中止升级"
  fi
fi

prev=""
if [ -f "$DEPLOY_DIR/.release" ]; then
  prev="$(grep -E '^previous=' "$DEPLOY_DIR/.release" | cut -d= -f2- || true)"
fi
epoch_now="$(grep -E '^data_epoch=' "$DEPLOY_DIR/.release" 2>/dev/null | cut -d= -f2- || true)"

if [ "$APP_ONLY" = "1" ]; then scope="仅应用容器"; else scope="全量"; fi
log "切换镜像 → TAG=$TAG_ARG（$scope）"
if [ "$APP_ONLY" = "1" ]; then
  # 仅应用容器：排除 postgres/redis，但必须覆盖全部应用服务（backend + runner + worker），
  # 只起 backend 会让新版本新增能力在升级后静默缺席。
  compose_tag "$TAG_ARG" up -d --no-deps $APP_SERVICES
else
  compose_tag "$TAG_ARG" up -d
fi

# compose up 对"容器建出来就崩"仍然返回 0。不在这里判一下，就要白等 120s
# 健康检查才发现 —— 而那时外层命令预算已经烧掉一半，回滚窗口被挤压。
sleep 2
# 两种模式都要判：全量 `up -d` 同样可能"建出来就崩"，只是它还多带了 pg/redis。
# 用 compose 服务名取容器 ID，单机（container_name）与 cluster（无 container_name）都适用。
backend_cid="$(compose ps -q backend 2>/dev/null | head -n1 | tr -d '\r' || true)"
[ -n "$backend_cid" ] || die "找不到 backend 容器（compose ps -q backend 为空）—— 先看 docker compose logs backend"
if [ "$(docker inspect -f '{{.State.Running}}' "$backend_cid" 2>/dev/null)" != "true" ]; then
  die "后端容器未处于运行态（建出来即退出）—— 先看 docker compose logs backend"
fi
for svc in $APP_SERVICES; do
  [ "$svc" = "backend" ] && continue
  svc_cid="$(compose ps -q "$svc" 2>/dev/null | head -n1 | tr -d '\r' || true)"
  if [ -n "$svc_cid" ] && [ "$(docker inspect -f '{{.State.Running}}' "$svc_cid" 2>/dev/null)" != "true" ]; then
    warn "服务 $svc 未处于运行态（不影响核心接口，但相关能力会降级）—— 看 docker compose logs $svc"
  fi
done

case "$HEALTH_WAIT" in
  ''|*[!0-9]*) die "--health-wait 必须是整数秒（收到：$HEALTH_WAIT）" ;;
esac
if [ "$DO_HEALTH" = "1" ]; then
  log "等待健康（最多 ${HEALTH_WAIT}s）"
  # 必须带 --expect-version 与 --require-db —— 这是 healthcheck.sh 头部写明的约定，
  # 而调用点此前一直没传，等于把门禁做成了摆设：
  #   - 不带 --expect-version：`up -d` 没真正换掉镜像（或被同名旧镜像顶替）时旧进程照样 200，
  #     于是「已切到 vX」是个谎；真机上 v2.1.2 后端一直在崩溃重启，检查却报 PASS；
  #   - 不带 --require-db：把「能返回 200」当成「DB 真能用」。
  if bash "$SCRIPT_DIR/healthcheck.sh" --wait "$HEALTH_WAIT" --expect-version "$EXPECT_VER" --require-db; then
    ok "已切到 $TAG_ARG"
  else
    warn "新版本未通过健康检查"
    cat <<EOF

立即回滚（二选一）：
  A. data_epoch 未变（本次只改了代码）：
     TAG=${prev:-<上一版>} bash deploy/scripts/upgrade.sh ${prev:-<上一版>} --no-backup --no-drain
  B. data_epoch 已变（跑过数据迁移）：
     仅回退镜像不够，必须连带恢复升级前的备份（restore.sh 走 upgrade 前的快照）
当前记录：data_epoch=${epoch_now:-unknown}
EOF
    exit 1
  fi
else
  warn "--no-health：跳过脚本内健康校验（调用方必须自行校验版本与数据库）"
fi

# 自动更新路径（--no-health）由调用方做唯一健康判定，但记账前必须尽量等后端完成
# 启动迁移：否则 tag-release --record-only 读到的 data_migrations 还是迁移前的旧集合，
# .release 的 data_epoch 会长期停在旧值（与库内指纹漂移）。这里只做有界等待，
# 超时不阻断，健康判定仍由调用方负责。
if [ "$DO_HEALTH" = "0" ]; then
  log "记账前等待后端就绪（最多 60s，超时不阻断）"
  if ! bash "$SCRIPT_DIR/healthcheck.sh" --wait 60 --expect-version "$TAG_ARG" --require-db >/dev/null 2>&1; then
    warn "后端在 60s 内尚未就绪：data_epoch 可能记录为迁移前值（由调用方健康校验兜底）"
  fi
fi

# 记账：upgrade 以前只切镜像、不写 .release，于是**窗口期最长的两条路**（手工升级与
# 一键更新）走完之后，.release 仍停在上一版：agent 记的"回退点"指向更早的版本，
# 界面上的版本信息是错的，data_epoch 保护也对着一份过期基准在比。
# 复用 tag-release.sh 的写法，不在这里重算一遍（data_epoch 的算法只该有一处）。
recorded="$(grep -E '^version=' "$DEPLOY_DIR/.release" 2>/dev/null | cut -d= -f2- || true)"
if [ "$recorded" != "$TAG_ARG" ]; then
  if bash "$SCRIPT_DIR/tag-release.sh" "$TAG_ARG" --record-only >/dev/null 2>&1; then
    ok "已记账 deploy/.release（${recorded:-空} → $TAG_ARG）"
  else
    warn "写 deploy/.release 失败（不影响运行，但回退点会不准）；可手动补：bash deploy/scripts/tag-release.sh $TAG_ARG --record-only"
  fi
fi

# 暂存标记只在"切成功"之后删：失败时保留它，管理员可以原地点重试。
if [ "$FROM_STAGED" = "1" ]; then
  rm -f "$DEPLOY_DIR/.release.staged"
  ok "已清理暂存标记（.release.staged）"
fi

echo
log "版本信息"
cat "$DEPLOY_DIR/.release" 2>/dev/null || warn "没有 .release（这次不是通过 tag-release 发布的？）"
