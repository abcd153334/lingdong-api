#!/usr/bin/env bash
# compose 封装：统一从 deploy/ 目录执行，保证 .env 被自动读取（compose 以 -f 所在目录为项目目录）。
# 只做转发，不掺业务逻辑 —— 所有判断留在具体脚本里，排障时不必猜"包装层做了什么"。

compose() {
  ( cd "$DEPLOY_DIR" && if [ -f "$ENV_FILE" ]; then
      docker compose --env-file "$ENV_FILE" -f "$(basename "$COMPOSE_FILE")" "$@"
    else
      docker compose -f "$(basename "$COMPOSE_FILE")" "$@"
    fi )
}

# compose_tag TAG ARGS...：带镜像标签执行（升级/回滚用）
compose_tag() {
  local tag="$1"; shift
  ( cd "$DEPLOY_DIR" && if [ -f "$ENV_FILE" ]; then
      TAG="$tag" docker compose --env-file "$ENV_FILE" -f "$(basename "$COMPOSE_FILE")" "$@"
    else
      TAG="$tag" docker compose -f "$(basename "$COMPOSE_FILE")" "$@"
    fi )
}

compose_ps_running() {
  compose ps --status running --services 2>/dev/null | sort
}

# app_services：编排里的全部应用服务（排除 postgres / redis），换行分隔。
# 升级/重启/拉取必须覆盖新增的 plugin-runner 与 canvas-worker-*，
# 只写死 backend 会让这些能力在升级后静默缺席。解析失败时退回 backend。
app_services() {
  local list
  list="$(compose config --services 2>/dev/null | grep -vxE 'postgres|redis' || true)"
  if [ -n "$list" ]; then
    printf '%s\n' "$list"
  else
    printf 'backend\n'
  fi
}

# pg_exec：统一的 PostgreSQL 客户端执行入口。
#   builtin  → 走本地 postgres 容器
#   external → 走宿主机 psql/pg_dump/pg_restore
pg_exec() {
  if [ "${DEPENDENCY_MODE:-builtin}" = "external" ]; then
    local cmd="$1"
    command -v "$cmd" >/dev/null 2>&1 || die "外部数据库模式需要宿主机安装 $cmd（例：apt install postgresql-client-16 / yum install postgresql16）；请安装后重试，或手工执行对应的 PostgreSQL 命令"
    "$@"
  else
    compose exec -T postgres "$@"
  fi
}

# pg_exec_optional：外部客户端/本地容器不存在时返回非零，由调用方决定告警还是中止。
pg_exec_optional() {
  if [ "${DEPENDENCY_MODE:-builtin}" = "external" ]; then
    command -v "$1" >/dev/null 2>&1 || return 1
    "$@"
  else
    local cid
    cid="$(compose ps -q postgres 2>/dev/null | head -n1 | tr -d '\r' || true)"
    [ -n "$cid" ] || return 1
    compose exec -T postgres "$@"
  fi
}
