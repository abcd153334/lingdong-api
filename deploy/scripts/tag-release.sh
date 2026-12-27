#!/usr/bin/env bash
# 发布：构建并记录一个可回滚的版本（version / commit / image_id / data_epoch / previous）。
#
# 为什么需要它：单机编排的镜像标签来自 TAG，而"打哪个 tag"不能靠人手敲 ——
# 手敲就会出现"三台机器三个 tag"、"回滚时不知道上一版是什么"。本脚本把三件事固定下来：
#   1) 版本号只能来自源码或显式参数，且拒绝 local/latest；
#   2) 记录镜像 ID（不是 tag：tag 可以被覆盖，ID 不会）；
#   3) 记录 data_epoch（data_migrations 的「条数/名称哈希」）——它决定"能不能只回滚镜像"。
#      只跟踪**数据迁移**，不跟踪 DDL：AutoMigrate 只增列/增表，旧代码能忽略；
#      而数据迁移会改写存量行，回退镜像看见的是"已被改过的数据"。
#
# 用法：bash deploy/scripts/tag-release.sh [TAG] [--pull]
#
#   --pull  优先拉 GHCR 上的发布镜像（几十秒），拉不到再本地构建（3–8 分钟）。
#           一键更新的 agent 走这条；手工发版建议不带（验的是这份源码能不能构建）。

source "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"
source "$(dirname "${BASH_SOURCE[0]}")/lib/compose.sh"
source "$(dirname "${BASH_SOURCE[0]}")/lib/version.sh"

# 兼容旧 .env：引入 LD_IMAGE 后，旧文件可能缺键；幂等补齐，不覆盖已有值。
if [ -f "$ENV_FILE" ]; then
  bash "$SCRIPT_DIR/init-env.sh" >/dev/null 2>&1 || true
  refresh_dependency_mode
fi

TAG_ARG=""
PULL=0
RECORD_ONLY=0
STAGE=0
PRINT_IMAGES=0
COMMIT_ARG=""
while [ $# -gt 0 ]; do
  case "$1" in
    # --pull：优先用发布镜像（几十秒），拉不到再本地构建（3–8 分钟）。
    # 一键更新的 agent 走这条路：宿主机不必有 Go/pnpm 依赖镜像可达的构建网络。
    --pull) PULL=1; shift ;;
    # --record-only：只写 .release（version/commit/image/data_epoch/previous），不构建不拉取。
    # `ld.sh up` 用它：那条路是"构建后直接起"，不走本脚本，于是 .release 缺失，
    # 而 agent 与 upgrade.sh 都靠它回答"上一版是谁"。
    --record-only) RECORD_ONLY=1; shift ;;
    # --stage：只准备、不记账。产物写 deploy/.release.staged，**不碰** .release。
    #
    # 为什么必须分开：.release 的语义是"这台机器现在跑的是哪一版"。下载阶段还没切换，
    # 提前写它会让回滚点、data_epoch 比较、界面版本全部提前跳到新版本 —— 那正是
    # 旧 agent 需要"备份 .release 再还原"的原因。两段式把这件事从根上去掉。
    --stage) STAGE=1; shift ;;
    # --print-images：只读输出本次需要准备的服务/镜像清单（供执行器预拉并展示真实进度）。
    --print-images) PRINT_IMAGES=1; shift ;;
    # --commit：发布包流程没有 .git，由执行器传入目标提交（避免 .release.commit 丢失）。
    --commit) COMMIT_ARG="${2-}"; shift 2 ;;
    -*) die "未知参数：$1" ;;
    *)
      [ -z "$TAG_ARG" ] || die "只能给一个 TAG（多余参数：$1）"
      TAG_ARG="$1"; shift ;;
  esac
done
if [ -z "$TAG_ARG" ]; then
  # 不再从 health.go 的 `var Version` 反解：它按约定恒为空串（版本由构建期 -X 注入），
  # 这条路径只会取到空值，然后在下一行报一个看不出原因的错误。
  die "必须显式给出版本号（例：bash deploy/scripts/tag-release.sh v2.8.0）"
fi
[ -n "$TAG_ARG" ] || die "无法确定版本号：请显式传 TAG（例：bash deploy/scripts/tag-release.sh v2.1.1）"

if ! is_release_tag "$TAG_ARG"; then
  die "发布版本必须是稳定版 vX.Y.Z（收到：$TAG_ARG）；local/latest/预发布都不允许"
fi
if [ -f "$ROOT_DIR/VERSION" ]; then
  pkg_version="$(tr -d '[:space:]' < "$ROOT_DIR/VERSION")"
  [ "$pkg_version" = "$TAG_ARG" ] || die "VERSION=$pkg_version 与发布 TAG=$TAG_ARG 不一致：先更新仓库根 VERSION 再打 tag"
fi

require_docker
require_cmd awk

IMG="$(app_image "$TAG_ARG")"
runner_repo="$(read_env LD_RUNNER_IMAGE '')"
[ -n "$runner_repo" ] || runner_repo="lingdong-plugin-runner"
worker_repo="$(read_env LD_CANVAS_WORKER_IMAGE '')"
[ -n "$worker_repo" ] || worker_repo="lingdong-canvas-worker"
if [ "$PRINT_IMAGES" = "1" ]; then
  # 镜像清单单一来源：执行器预拉时只认这里的输出，不复制仓库推导规则。
  printf 'backend|%s\n' "$IMG"
  printf 'plugin-runner|%s:%s\n' "$runner_repo" "$TAG_ARG"
  printf 'canvas-worker-agent|%s:%s\n' "$worker_repo" "$TAG_ARG"
  exit 0
fi
pulled=0
if [ "$RECORD_ONLY" = "1" ]; then
  # 只记账：镜像必须已经在（否则记下的 image_id 是空，回退点也就没了）
  docker image inspect "$IMG" >/dev/null 2>&1 \
    || die "--record-only 需要镜像已存在：$IMG（先 up / tag-release）"
  log "只记账：$IMG"
  pulled=1
elif [ "$PULL" = "1" ] && docker image inspect "$IMG" >/dev/null 2>&1; then
  # 本地已有同一 tag：直接复用。重复更新到同一版不该再花几分钟构建。
  log "本地已有 $IMG，跳过构建"
  pulled=1
elif [ "$PULL" = "1" ]; then
  log "拉取发布镜像 $IMG"
  if TAG="$TAG_ARG" compose pull backend; then
    pulled=1
  else
    warn "拉不到 $IMG（网络或仓库权限），改用本地构建"
  fi
fi
if [ "$pulled" = "0" ]; then
  log "构建镜像 tag=$TAG_ARG"
  TAG="$TAG_ARG" compose build
fi

# 辅助服务镜像（plugin-runner / canvas-worker）：新版编排新增，缺了它们
# `compose up` 会临时本地构建（慢、且真实部署目录可能没有完整源码）或直接失败。
# --pull 路径必须和 backend 一样优先拉发布镜像，拉不到再按服务本地构建。
ensure_service_image() {
  local svc="$1" img="$2"
  if docker image inspect "$img" >/dev/null 2>&1; then
    return 0
  fi
  if [ "$PULL" = "1" ]; then
    log "拉取发布镜像 $img（服务 $svc）"
    if TAG="$TAG_ARG" compose pull "$svc" >/dev/null 2>&1 && docker image inspect "$img" >/dev/null 2>&1; then
      return 0
    fi
    warn "拉不到 $img（网络或仓库权限），改用本地构建（服务 $svc）"
    TAG="$TAG_ARG" compose build "$svc" || die "构建服务 $svc 镜像失败（$img）"
  fi
  docker image inspect "$img" >/dev/null 2>&1 || die "构建后找不到镜像 $img（服务 $svc）"
}
ensure_service_image plugin-runner "$runner_repo:$TAG_ARG"
ensure_service_image canvas-worker-agent "$worker_repo:$TAG_ARG"

backend_id="$(docker image inspect -f '{{.Id}}' "$IMG" 2>/dev/null || true)"
[ -n "$backend_id" ] || die "构建/拉取后找不到镜像 $IMG"

# data_epoch：DataMigration 集合的指纹（条数 + 名称哈希），拿不到就写 unknown，绝不编一个数字。
#
# 为什么不是 max(id)：data_migrations 的主键是 `name`（model/data_migration.go:14），
# **没有 id 列**。旧写法 `coalesce(max(id),0)` 必然报 42703，而错误被 2>/dev/null 吞掉 ——
# 于是 .release 里的 data_epoch 从上线起永远是 unknown，"数据迁移变了必须连带恢复数据"
# 这条保护也就从未生效。改成「条数/名称哈希」：它同时能发现"多了一条"和"换了一条"。
epoch="unknown"
query_epoch="select count(*) || '/' || md5(coalesce(string_agg(name, ',' order by name), '')) from data_migrations"
if [ "$DEPENDENCY_MODE" = "external" ]; then
  # 外部库：只有宿主有 psql 才读得到；读不到不能中止发布，但要明确告警。
  dsn="$(read_env DATABASE_URL '')"
  if [ -z "$dsn" ]; then
    warn "external 模式缺 DATABASE_URL：data_epoch 记为 unknown；升级/回滚请手工核对数据迁移"
  elif ! command -v psql >/dev/null 2>&1; then
    warn "external 模式但宿主机没有 psql：data_epoch 记为 unknown；升级/回滚请手工核对数据迁移（安装 postgresql-client 可自动记录）"
  else
    epoch_err="$(mktemp)"
    row="$(PGCONNECT_TIMEOUT=5 psql "$dsn" --no-psqlrc --tuples-only --no-align \
      -c "$query_epoch" 2>"$epoch_err" | tr -d '\r' || true)"
    if [ -n "$row" ]; then
      epoch="$row"
    else
      warn "无法读取 data_epoch（将写 unknown）：$(tr -d '\r' < "$epoch_err" | head -3 | tr '\n' ' ')"
    fi
    rm -f "$epoch_err"
  fi
else
  # 内置库：用 compose 服务名判断本地 PG，不写死容器名。
  pg_cid="$(compose ps -q postgres 2>/dev/null | head -n1 | tr -d '\r' || true)"
  if [ -n "$pg_cid" ] && [ "$(docker inspect -f '{{.State.Running}}' "$pg_cid" 2>/dev/null)" = "true" ]; then
    dsn="$(resolve_dsn)"
    epoch_err="$(mktemp)"
    row="$(compose exec -T postgres psql "$dsn" --no-psqlrc --tuples-only --no-align \
      -c "$query_epoch" 2>"$epoch_err" | tr -d '\r' || true)"
    if [ -n "$row" ]; then
      epoch="$row"
    else
      warn "无法读取 data_epoch（将写 unknown）：$(tr -d '\r' < "$epoch_err" | head -3 | tr '\n' ' ')"
    fi
    rm -f "$epoch_err"
  else
    warn "当前编排没有本地 postgres 服务（cluster/外部库）：data_epoch 记为 unknown；升级/回滚请手工核对数据迁移"
  fi
fi

previous=""
if [ -f "$DEPLOY_DIR/.release" ]; then
  previous="$(grep -E '^version=' "$DEPLOY_DIR/.release" | cut -d= -f2- || true)"
fi

# 构建对应的提交：回答"这一版到底是哪份代码"。镜像 ID 只说"同一个镜像"，不说"哪个提交"。
# 没有 .git（离线包解压的目录）时留空，不阻断发布。
if [ -n "$COMMIT_ARG" ]; then
  commit="$COMMIT_ARG"
else
  commit="$(git -C "$ROOT_DIR" rev-parse HEAD 2>/dev/null || true)"
fi

if [ "$STAGE" = "1" ]; then
  # 暂存：只写 .release.staged。.release 与 .release.history 一动不动 ——
  # 它们描述的是"现在跑的是哪一版"，而此刻还没有切换。
  {
    echo "version=$TAG_ARG"
    echo "commit=$commit"
    echo "built_at=$(date '+%Y-%m-%d %H:%M:%S %z')"
    echo "image=$IMG"
    echo "image_id=$backend_id"
    echo "data_epoch=$epoch"
    echo "previous=$previous"
    echo "staged_at=$(date '+%Y-%m-%d %H:%M:%S %z')"
  } > "$DEPLOY_DIR/.release.staged"
  ok "已暂存 deploy/.release.staged（未切换，.release 未改动）"
  cat "$DEPLOY_DIR/.release.staged"
  exit 0
fi

{
  echo "version=$TAG_ARG"
  echo "commit=$commit"
  echo "built_at=$(date '+%Y-%m-%d %H:%M:%S %z')"
  echo "image=$IMG"
  echo "image_id=$backend_id"
  echo "data_epoch=$epoch"
  echo "previous=$previous"
} > "$DEPLOY_DIR/.release"

{
  echo "---"
  echo "version=$TAG_ARG"
  echo "commit=$commit"
  echo "built_at=$(date '+%Y-%m-%d %H:%M:%S %z')"
  echo "data_epoch=$epoch"
  echo "previous=$previous"
} >> "$DEPLOY_DIR/.release.history"

ok "已写入 deploy/.release"
cat "$DEPLOY_DIR/.release"
echo
log "发布：TAG=$TAG_ARG bash deploy/scripts/upgrade.sh $TAG_ARG"
if [ -n "$previous" ]; then
  log "回滚：TAG=$previous bash deploy/scripts/upgrade.sh $previous   （data_epoch 变了则必须连带恢复数据）"
fi
