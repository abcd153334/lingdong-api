#!/usr/bin/env bash
# 内置数据库口令对账：保证后端**实际使用的连接串**能登录到已存在的 pgdata 卷。
#
# 为什么必须有这一步：官方 postgres 镜像只在**空卷**上用 POSTGRES_PASSWORD 创建角色。
# 卷已存在时该变量被忽略，而 `pg_isready` 只证明"服务在监听"、不校验口令 —— 于是
# 「换目录重新解压 / 删过 .env 后重跑」会得到与卷不一致的口令，postgres 依然 healthy，
# 后端却以 SQLSTATE 28P01 无限重启，部署脚本只表现为卡在"探测地址"。
#
# 关键：对账口径必须与编排一致 —— 内置编排里显式 DATABASE_URL 会覆盖 POSTGRES_*。
# 只按 POSTGRES_* 修，可能修的是另一个用户/口令，后端仍然 28P01。
#
# 处置：先用 TCP 认证一次；不一致时借容器内本地 socket（initdb 默认 auth-local=trust）
# 把角色口令对齐到后端实际使用的值。数据不动，只改口令。
#
# 用法：bash deploy/scripts/ensure-db.sh（由 deploy/ld.sh up 在启动编排前调用）
set -euo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"
source "$(dirname "${BASH_SOURCE[0]}")/lib/compose.sh"

# 外部库不走这里：口令由使用者负责，preflight 已经做过连通性检查。
[ "$DEPENDENCY_MODE" = "builtin" ] || exit 0

# 与编排同口径解析"后端实际会用的凭据"：
#   1) deploy/.env 显式 DATABASE_URL 优先（compose 里是 ${DATABASE_URL:-...}）；
#   2) 否则按 POSTGRES_* 派生。
dsn="$(read_env DATABASE_URL '')"
from_dsn=0
if [ -n "$dsn" ]; then
  from_dsn=1
  case "$dsn" in
    postgres://*|postgresql://*) ;;
    *) die "deploy/.env 的 DATABASE_URL 必须以 postgres:// 或 postgresql:// 开头" ;;
  esac
  rest="${dsn#*://}"
  case "$rest" in
    *@*) ;;
    *) die "deploy/.env 的 DATABASE_URL 缺少 user:password@host 部分（当前：$(printf '%s' "$dsn" | sed -E 's#(://[^:]+:)[^@]+@#\1***@#')）" ;;
  esac
  userpass="${rest%%@*}"
  hostrest="${rest#*@}"
  user="${userpass%%:*}"
  pw_raw="${userpass#*:}"
  [ "$pw_raw" = "$userpass" ] && pw_raw=""
  hostport="${hostrest%%/*}"
  host="${hostport%%:*}"
  dbq="${hostrest#*/}"
  db="${dbq%%\?*}"
  case "$host" in
    postgres|127.0.0.1|localhost) ;;
    *)
      die "内置模式下 DATABASE_URL 指向 $host，但内置库只在 compose 的 postgres 服务里。
要连外部库请改 DEPENDENCY_MODE=external；否则注释掉 DATABASE_URL，让它按 POSTGRES_* 派生"
      ;;
  esac
  # 容器内回环访问自己（不改其余部分：口令编码、sslmode 等保持原样）
  local_dsn="$(printf '%s' "$dsn" | sed -E 's#@(postgres|localhost)([:/])#@127.0.0.1\2#')"
else
  user="$(read_env POSTGRES_USER 'lingdong')"
  db="$(read_env POSTGRES_DB 'lingdong')"
  pw_raw="$(read_env POSTGRES_PASSWORD '')"
  [ -n "$pw_raw" ] || die "POSTGRES_PASSWORD 为空 —— 先在 deploy/.env 配置内置库口令"
  local_dsn="postgres://${user}:${pw_raw}@127.0.0.1:5432/${db}?sslmode=disable"
fi
[ -n "$user" ] && [ -n "$db" ] || die "无法解析数据库用户/库名（当前 user=${user:-<空>} db=${db:-<空>}）"

# DSN 里的口令可能是百分号编码；ALTER ROLE 需要明文。POSTGRES_PASSWORD 是原样值，
# 不做解码（避免把合法的 % 误当转义）。
urldecode() {
  local s="${1//+/ }"
  printf '%b' "${s//%/\\x}"
}
if [ "$from_dsn" = "1" ]; then
  pw="$(urldecode "$pw_raw")"
else
  pw="$pw_raw"
fi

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

# 用 TCP 认证一次：与后端走同一条认证路径（host 连接 → scram-sha-256）。
verify() {
  compose exec -T postgres psql "$local_dsn" -tAc 'select 1' 2>&1 || true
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
  die "数据库口令与后端实际使用的连接串不一致（SQLSTATE 28P01），且无法用容器内本地连接自动修正。
数据仍然存在，**不要执行 down -v（会清空数据）**。二选一：
  1) 恢复原来那份 deploy/.env（口令与卷一致）；
  2) 确认要沿用当前配置，手工执行：
     docker exec -it lingdong-postgres psql -U \"$user\" -d \"$db\" -c \"ALTER ROLE \\\"$user\\\" WITH PASSWORD '<当前口令>'\""
fi

out="$(verify)"
if [ "$out" = "1" ]; then
  warn "数据库口令与后端连接串不一致，已自动对齐（数据未改动）。"
  if [ "$from_dsn" = "1" ] && [ -n "$(read_env POSTGRES_PASSWORD '')" ] \
     && [ "$(read_env POSTGRES_PASSWORD '')" != "$pw" ]; then
    warn "deploy/.env 同时有 DATABASE_URL 与 POSTGRES_PASSWORD，且口令不同；"
    warn "已按 DATABASE_URL（后端实际使用）对齐。建议内置模式删掉 DATABASE_URL，让口令只有一个来源。"
  fi
  warn "如有其它服务用旧口令连接这个库，请同步更新它们的连接串。"
else
  die "已执行口令修正，但仍无法认证：$(printf '%s' "$out" | tail -n1)"
fi
