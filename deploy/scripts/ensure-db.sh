#!/usr/bin/env bash
# 内置数据库口令对账：保证 deploy/.env 里的口令真的能登录到**已存在**的 pgdata 卷。
#
# 为什么必须有这一步：官方 postgres 镜像只在**空卷**上用 POSTGRES_PASSWORD 创建角色。
# 卷已存在时该变量被忽略，而 `pg_isready` 只证明"服务在监听"、不校验口令 —— 于是
# 「换目录重新解压 / 删过 .env 后重跑」会生成新随机口令，postgres 依然 healthy，
# 后端却以 SQLSTATE 28P01 无限重启，部署脚本只表现为卡在"探测地址"。
#
# 处置：先用 TCP + 真实口令认证一次；不一致时借容器内本地 socket（initdb 默认
# auth-local=trust）把角色口令对齐到 .env。数据不动，只改口令。
# 本地 socket 也不可用时**不猜**：直接给出人工处置命令并退出。
#
# 用法：bash deploy/scripts/ensure-db.sh（由 deploy/ld.sh up 在启动编排前调用）
set -euo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"
source "$(dirname "${BASH_SOURCE[0]}")/lib/compose.sh"

# 外部库不走这里：口令由使用者负责，preflight 已经做过连通性检查。
[ "$DEPENDENCY_MODE" = "builtin" ] || exit 0

user="$(read_env POSTGRES_USER 'lingdong')"
db="$(read_env POSTGRES_DB 'lingdong')"
pw="$(read_env POSTGRES_PASSWORD '')"
[ -n "$pw" ] || die "POSTGRES_PASSWORD 为空 —— 先在 deploy/.env 配置内置库口令"

# 只启动数据库（不碰后端）：后续 compose up 会复用这个容器。
compose up -d postgres

# 等 initdb / 恢复完成（卷首次初始化时会短暂重启一次临时实例）。
deadline=$(( $(date +%s) + 120 ))
while :; do
  if compose exec -T postgres pg_isready -U "$user" -d "$db" >/dev/null 2>&1; then
    break
  fi
  if [ "$(date +%s)" -ge "$deadline" ]; then
    die "内置 PostgreSQL 在 120 秒内没有就绪 —— 先看：docker compose logs --tail=80 postgres"
  fi
  sleep 2
done

# 用 TCP 认证一次：这条命令与后端走同一条认证路径（host 连接 → scram-sha-256）。
verify() {
  compose exec -T postgres env PGPASSWORD="$pw" \
    psql -h 127.0.0.1 -U "$user" -d "$db" -tAc 'select 1' 2>&1 || true
}

out="$(verify)"
if [ "$out" = "1" ]; then exit 0; fi
case "$out" in
  *"password authentication failed"*|*28P01*) ;;
  *)
    # 不是口令问题（容器还在重启、网络未就绪等）：最多再等 30 秒，仍失败则报原文。
    retry_deadline=$(( $(date +%s) + 30 ))
    while [ "$(date +%s)" -lt "$retry_deadline" ]; do
      sleep 2
      out="$(verify)"
      if [ "$out" = "1" ]; then exit 0; fi
      case "$out" in
        *"password authentication failed"*|*28P01*) break ;;
      esac
    done
    case "$out" in
      *"password authentication failed"*|*28P01*) ;;
      *) die "内置数据库认证未通过：$(printf '%s' "$out" | tail -n1)" ;;
    esac
    ;;
esac

# 走到这里 = 口令不一致。本地 socket（trust）修正角色口令，保留全部数据。
esc_pw="$(printf '%s' "$pw" | sed "s/'/''/g")"
if ! compose exec -T postgres psql -U "$user" -d "$db" -v ON_ERROR_STOP=1 \
      -c "ALTER ROLE \"$user\" WITH PASSWORD '$esc_pw'" >/dev/null 2>&1; then
  die "deploy/.env 的 POSTGRES_PASSWORD 与已有 pgdata 卷不一致（SQLSTATE 28P01），且无法用容器内本地连接自动修正。
数据仍然存在，**不要执行 down -v（会清空数据）**。二选一：
  1) 恢复原来那份 deploy/.env（口令与卷一致）；
  2) 确认要沿用当前 .env 口令，手工执行：
     docker compose exec postgres psql -U <原用户名> -d <库名> -c \"ALTER ROLE <原用户名> WITH PASSWORD '<新口令>'\""
fi

out="$(verify)"
if [ "$out" = "1" ]; then
  warn "内置数据库口令与 deploy/.env 不一致，已自动对齐（数据未改动）。"
  warn "如有其它服务用旧口令连接这个库，请同步更新它们的连接串。"
else
  die "已执行口令修正，但仍无法认证：$(printf '%s' "$out" | tail -n1)"
fi
