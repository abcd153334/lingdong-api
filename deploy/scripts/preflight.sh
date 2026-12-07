#!/usr/bin/env bash
# 部署前体检：只查「查出来能立刻改」的项。
#
# 设计原则：一条检查只回答一个可执行的问题，失败必须给出**怎么改**。
# 刻意不做的三类（以前做过，全是噪音）：
#   - 端口占用：`docker compose up` 会报 `address already in use`，信息一样清楚；
#   - 磁盘余量：只报 FAIL 不给动作，`df -h` 本来就在手边；
#   - 编排语法：`docker compose config -q` 一条命令的事，不需要包一层。
#
# 用法：bash deploy/scripts/preflight.sh
#       SKIP_DOCKER=1 时跳过编排校验（只改文档/脚本的机器用）。
#       SKIP_EXTERNAL_CHECK=1 时跳过外部库/Redis 的宿主连通性检查（数据库只允许容器网段访问时用）。

source "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"

FAILED=0
pass() { ok "$*"; }
fail() { printf '  \033[31mFAIL\033[0m %s\n' "$*"; FAILED=$((FAILED + 1)); }

mask_dsn() {
  printf '%s' "$1" | sed -E 's#(://[^:]+:)[^@]+@#\1***@#'
}

dsn_host() {
  printf '%s' "$1" | sed -E 's#^[a-z]+://([^@/]+@)?(\[[^]]+\]|[^:/?]+).*#\2#'
}

redis_host() {
  local addr="$1"
  case "$addr" in
    \[*\]:*) printf '%s' "${addr%:*}" ;;
    *:*)     printf '%s' "${addr%:*}" ;;
    *)       printf '%s' "$addr" ;;
  esac
}

redis_port() {
  local addr="$1"
  case "$addr" in
    \[*\]:*) printf '%s' "${addr##*:}" ;;
    *:*)     printf '%s' "${addr##*:}" ;;
    *)       printf '' ;;
  esac
}

run_limited() {
  if command -v timeout >/dev/null 2>&1; then
    timeout 5 "$@"
  else
    "$@"
  fi
}

[ -f "$ENV_FILE" ] || die "找不到 $ENV_FILE —— 先执行：bash deploy/ld.sh init"

# 兼容旧 .env：补全 LD_IMAGE 等缺失键；已有值不动。
if [ -f "$SCRIPT_DIR/init-env.sh" ]; then
  bash "$SCRIPT_DIR/init-env.sh" >/dev/null 2>&1 || warn "自动补齐 .env 缺失项失败；下面会指出具体缺哪项"
fi
# init 可能补写 DEPENDENCY_MODE：重新选择编排文件。
refresh_dependency_mode

log "部署前体检：$ENV_FILE（形态：$DEPENDENCY_MODE）"

# ---------- 1. 文件权限 ----------
# Windows（Git Bash / MSYS）不支持 POSIX 权限位：chmod 600 之后 stat 仍报 644。
# 在那种环境下这检查只会制造假红灯，因此只告警；Linux 生产机必须通过。
case "$(uname -s 2>/dev/null || echo unknown)" in
  MINGW*|MSYS*|CYGWIN*)
    warn "Windows 文件系统不支持 POSIX 权限位，跳过 .env 权限检查（Linux 生产机仍会强制）"
    ;;
  *)
    if stat -c '%a' "$ENV_FILE" >/dev/null 2>&1; then
      perm="$(stat -c '%a' "$ENV_FILE")"
      case "$perm" in
        600|400) pass ".env 权限 $perm" ;;
        *) fail ".env 权限是 $perm，应为 600（它含库内密文主密钥）：chmod 600 $ENV_FILE" ;;
      esac
    else
      warn "无法读取 .env 权限，跳过"
    fi
    ;;
esac

# ---------- 2. 必填项 ----------
app_env="$(read_env APP_ENV '')"
case "$app_env" in
  prod) pass "APP_ENV=prod" ;;
  dev|test) warn "APP_ENV=$app_env：弱密钥只告警不拒绝，且会打印路由表。生产必须是 prod" ;;
  "") fail "APP_ENV 为空 —— 必须显式声明 prod/dev/test（缺省不再视为 dev）" ;;
  *) fail "APP_ENV=$app_env 非法（只接受 prod/dev/test）" ;;
esac

if [ "$DEPENDENCY_MODE" = "external" ]; then
  required="APP_ENV DATABASE_URL REDIS_ADDR APP_ENCRYPTION_KEY"
else
  required="APP_ENV POSTGRES_PASSWORD REDIS_PASSWORD APP_ENCRYPTION_KEY"
fi
for k in $required; do
  v="$(read_env "$k" '')"
  if [ -z "$v" ]; then
    fail "必填项 $k 为空 —— 缺它 compose 会直接拒绝启动（重跑 bash deploy/ld.sh init 可补齐）"
  else
    pass "$k 已配置"
  fi
done

# ---------- 3. 密钥 ----------
key="$(read_env APP_ENCRYPTION_KEY '')"
if [ -n "$key" ]; then
  # 公开示例值必须与 backend/internal/conf/secrets.go 的 publicSecretValues 同步。
  if [ "$key" = "0123456789abcdef0123456789abcdef" ]; then
    fail "APP_ENCRYPTION_KEY 是公开示例值 —— 等于把库内密文交给任何读过源码的人"
  elif [ "${#key}" -lt 16 ]; then
    fail "APP_ENCRYPTION_KEY 只有 ${#key} 位，至少 16 位（bash deploy/ld.sh init 会生成 64 位）"
  elif [ "${#key}" -lt 32 ]; then
    warn "APP_ENCRYPTION_KEY 为 ${#key} 位：能正常派生，但建议至少 32 位"
  else
    pass "APP_ENCRYPTION_KEY 长度 ${#key}"
  fi
fi

ld_image="$(read_env LD_IMAGE '')"
if [ -z "$ld_image" ]; then
  fail "LD_IMAGE 为空 —— 必须填镜像仓库名（不含 tag）；重跑 bash deploy/ld.sh init 可补齐"
else
  case "${ld_image##*/}" in
    *:*) fail "LD_IMAGE 不能包含 tag：$ld_image（只写仓库名，版本由 TAG 决定）" ;;
    *) pass "LD_IMAGE 仓库名合法：$ld_image" ;;
  esac
fi

# ---------- 4. 数据库 / Redis ----------
if [ "$DEPENDENCY_MODE" = "external" ]; then
  dsn="$(read_env DATABASE_URL '')"
  redis_addr="$(read_env REDIS_ADDR '')"
  redis_pw="$(read_env REDIS_PASSWORD '')"

  # 4.1 格式与占位
  case "$dsn" in
    postgres://*|postgresql://*) pass "DATABASE_URL 协议合法" ;;
    *) fail "DATABASE_URL 必须以 postgres:// 或 postgresql:// 开头（当前：$(mask_dsn "$dsn")）" ;;
  esac
  case "$dsn" in
    *USER:PASSWORD*|*DB_HOST*|*CHANGE_ME*)
      fail "DATABASE_URL 仍是占位值 —— 请填真实地址：$(mask_dsn "$dsn")" ;;
  esac
  case "$redis_addr" in
    *REDIS_HOST*|*CHANGE_ME*)
      fail "REDIS_ADDR 仍是占位值 —— 请填真实地址：$redis_addr" ;;
    *:*) : ;;
    *) fail "REDIS_ADDR 必须是 host:port（当前：$redis_addr）" ;;
  esac

  # 4.2 容器内地址不能是回环/内置服务名
  db_host="$(dsn_host "$dsn")"
  rd_host="$(redis_host "$redis_addr")"
  addr_bad=0
  for h in "$db_host" "$rd_host"; do
    case "$h" in
      127.0.0.1|localhost|::1|\[::1\]|0.0.0.0|postgres|redis)
        fail "外部地址不能写 $h —— 后端在容器里，回环是容器自己、postgres/redis 是内置服务名；请用数据库服务器的内网 IP/域名"; addr_bad=1 ;;
    esac
  done
  if [ "$addr_bad" -eq 0 ]; then
    pass "外部地址主机检查：db=${db_host:-<空>} redis=${rd_host:-<空>}"
  fi

  # 4.3 Redis 口令
  if [ -z "$redis_pw" ]; then
    warn "REDIS_PASSWORD 为空：外部 Redis 若开了认证会连不上；建议设置"
  elif [ "${#redis_pw}" -lt 12 ]; then
    fail "REDIS_PASSWORD 只有 ${#redis_pw} 位，建议 ≥12（它保护限流键与 leader 锁）"
  else
    pass "REDIS_PASSWORD 已设置（长度 ${#redis_pw}）"
  fi

  # 4.4 单机外部库不要误开多机语义
  if [ "$(read_env LD_CLUSTER_MODE '0')" = "1" ]; then
    warn "LD_CLUSTER_MODE=1 是多机语义（要求云存储）；单机外部库请保持 0"
  fi

  # 4.5 宿主连通性与权限（数据库只允许容器网段访问时可用 SKIP_EXTERNAL_CHECK=1）
  if [ "${SKIP_EXTERNAL_CHECK:-0}" = "1" ]; then
    warn "SKIP_EXTERNAL_CHECK=1：跳过宿主 psql/redis-cli 连通性检查；启动后必须用 /api/health?deep=1 验证"
  else
    if command -v psql >/dev/null 2>&1; then
      if PGCONNECT_TIMEOUT=5 psql "$dsn" -w -c 'select 1' >/dev/null 2>&1; then
        pass "psql 可以连上外部数据库"
        priv="$(PGCONNECT_TIMEOUT=5 psql "$dsn" -w -Atc "select has_database_privilege(current_database(),'CREATE') and has_schema_privilege('public','CREATE')" 2>/dev/null | tr -d '\r' | head -n1 || true)"
        if [ "$priv" = "t" ]; then
          pass "数据库用户具备建表/建索引权限"
        else
          fail "数据库用户缺少建表/建索引权限（通常是库 owner）—— 迁移会失败"
        fi
        srv_ver="$(PGCONNECT_TIMEOUT=5 psql "$dsn" -w -Atc 'show server_version' 2>/dev/null | tr -d '\r' | head -n1 || true)"
        max_conn="$(PGCONNECT_TIMEOUT=5 psql "$dsn" -w -Atc 'show max_connections' 2>/dev/null | tr -d '\r' | head -n1 || true)"
        open="$(read_env LD_DB_MAX_OPEN '30')"
        [ -n "$srv_ver" ] && log "数据库版本：$srv_ver（客户端：$(psql --version 2>/dev/null | head -n1)）"
        case "$max_conn" in
          ''|*[!0-9]*) warn "无法读取 max_connections，跳过连接数预算检查" ;;
          *)
            if [ -n "$open" ] && [ "$open" -ge 0 ] 2>/dev/null; then
              if [ $((open + 10)) -ge "$max_conn" ]; then
                fail "LD_DB_MAX_OPEN=$open 对 max_connections=$max_conn 过大（需 open+10 < max），建议改成 20~30"
              else
                pass "连接数预算：$open + 10 < $max_conn"
              fi
            else
              warn "LD_DB_MAX_OPEN=$open 不是整数，跳过连接数预算检查"
            fi
            ;;
        esac
      else
        fail "psql 连不上外部数据库：检查地址/端口/安全组/pg_hba/SSL/口令 URL 编码（$(mask_dsn "$dsn")）"
      fi
    else
      warn "宿主机未安装 psql：跳过外部数据库连通性检查；自动备份/升级前备份需要它（安装 postgresql-client）"
    fi

    if command -v redis-cli >/dev/null 2>&1; then
      rport="$(redis_port "$redis_addr")"
      if [ -n "$redis_pw" ]; then
        if REDISCLI_AUTH="$redis_pw" run_limited redis-cli -h "$rd_host" -p "$rport" --no-auth-warning ping 2>/dev/null | grep -q PONG; then
          pass "redis-cli 可以连上外部 Redis"
          pol="$(REDISCLI_AUTH="$redis_pw" run_limited redis-cli -h "$rd_host" -p "$rport" --no-auth-warning CONFIG GET maxmemory-policy 2>/dev/null | sed -n '2p' | tr -d '\r' || true)"
          case "$pol" in
            allkeys-*|volatile-*) warn "Redis maxmemory-policy=$pol：可能淘汰 leader 锁/限流键，建议 noeviction" ;;
            "") : ;;
            *) pass "Redis maxmemory-policy=$pol" ;;
          esac
        else
          fail "redis-cli 连不上外部 Redis：检查地址/端口/口令/安全组"
        fi
      else
        if run_limited redis-cli -h "$rd_host" -p "$rport" --no-auth-warning ping 2>/dev/null | grep -q PONG; then
          pass "redis-cli 可以连上外部 Redis（无口令）"
        else
          fail "redis-cli 连不上外部 Redis：检查地址/端口/安全组（若 Redis 有口令请填 REDIS_PASSWORD）"
        fi
      fi
    else
      warn "宿主机未安装 redis-cli：跳过 Redis 连通性检查；启动后看 /api/health?deep=1"
    fi
  fi
else
  # 内置库：保持原有检查
  pgpw="$(read_env POSTGRES_PASSWORD '')"
  if [ -n "$pgpw" ]; then
    case "$pgpw" in
      *[!A-Za-z0-9_-]*) fail "POSTGRES_PASSWORD 含 URL 保留字符（只允许 A-Za-z0-9_-）：@ : / ? # 会把 DATABASE_URL 拼坏" ;;
      *) pass "POSTGRES_PASSWORD 字符集合法" ;;
    esac
    [ "${#pgpw}" -ge 16 ] || fail "POSTGRES_PASSWORD 只有 ${#pgpw} 位，建议 ≥16"
  fi

  redispw="$(read_env REDIS_PASSWORD '')"
  if [ -n "$redispw" ] && [ "${#redispw}" -lt 12 ]; then
    fail "REDIS_PASSWORD 只有 ${#redispw} 位，建议 ≥12（它保护限流键与 leader 锁）"
  fi

  # 口令单一真相源
  dsn_explicit="$(read_env DATABASE_URL '')"
  if [ -n "$dsn_explicit" ] && [ -n "$pgpw" ]; then
    case "$dsn_explicit" in
      *"@postgres:5432"*)
        case "$dsn_explicit" in
          *":${pgpw}@"*) pass "DATABASE_URL 与本机 POSTGRES_PASSWORD 一致" ;;
          *) fail "DATABASE_URL 里的口令与 POSTGRES_PASSWORD 不一致 —— 两个真相源，后端会连库失败。注释掉 DATABASE_URL 让它自动派生" ;;
        esac
        ;;
      *) pass "DATABASE_URL 指向外部库（跳过一致性检查）" ;;
    esac
  fi
fi

# ---------- 5. 反代与入口 ----------
tp="$(read_env LD_TRUSTED_PROXIES '')"
tp_src=".env"
if [ -z "$tp" ] && command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
  tp="$( ( cd "$DEPLOY_DIR" && docker compose --env-file "$ENV_FILE" -f "$(basename "$COMPOSE_FILE")" config ) 2>/dev/null \
        | sed -n 's/^ *LD_TRUSTED_PROXIES: *//p' | head -n1 | tr -d "\"'" | tr -d '\r')"
  tp_src="编排默认值"
fi
if [ -n "$tp" ]; then
  bad=0
  IFS=',' read -ra parts <<< "$tp"
  for p in "${parts[@]}"; do
    p="$(echo "$p" | tr -d ' ')"
    case "$p" in
      0.0.0.0/0|::/0) fail "LD_TRUSTED_PROXIES 含 $p：等于信任任何来源，任何人都能伪造 IP"; bad=1 ;;
      */*)
        ones="${p#*/}"
        case "$p" in
          *:*) [ "$ones" -ge 48 ] || { fail "LD_TRUSTED_PROXIES 网段过宽：$p（v6 需 ≥ /48）"; bad=1; } ;;
          *)   [ "$ones" -ge 16 ] || { fail "LD_TRUSTED_PROXIES 网段过宽：$p（v4 需 ≥ /16）"; bad=1; } ;;
        esac
        ;;
    esac
  done
  case ",$tp," in
    *,127.0.0.1/32,*|*,127.0.0.1,*) : ;;
    *) warn "LD_TRUSTED_PROXIES 未含 127.0.0.1/32：同机入口部署下，所有用户会塌成同一个 IP" ;;
  esac
  if [ "$bad" -eq 0 ]; then pass "LD_TRUSTED_PROXIES 合法（$tp_src）：$tp"; fi
else
  warn "LD_TRUSTED_PROXIES 为空：只适用于「直连」部署；经反代时所有用户会塌进同一个限流桶"
fi

cookie_mode="$(read_env LD_COOKIE_SECURE 'auto')"
case "$cookie_mode" in
  auto) pass "LD_COOKIE_SECURE=auto（https 自动加 Secure，明文入口不加）" ;;
  true) [ "$(port_listening 443 >/dev/null 2>&1 && echo 1 || echo 0)" = "1" ] \
          && pass "LD_COOKIE_SECURE=true 且 443 有监听" \
          || warn "LD_COOKIE_SECURE=true 但 443 没有监听：浏览器不会在 http:// 上回传会话 Cookie，登录会「成功但立刻掉线」" ;;
  false) warn "LD_COOKIE_SECURE=false：会话 Cookie 不带 Secure，仅用于临时验证，生产不要这么配" ;;
  *) fail "LD_COOKIE_SECURE=$cookie_mode 非法（auto|true|false）" ;;
esac

mode_node="$(read_env LD_NODE_MODE 'full')"
case "$mode_node" in full|api) pass "LD_NODE_MODE=$mode_node" ;; *) fail "LD_NODE_MODE=$mode_node 非法（full|api）" ;; esac

if [ "$app_env" = "prod" ] && [ -z "$(read_env LD_BOOTSTRAP_ADMIN_PASSWORD '')" ]; then
  warn "APP_ENV=prod 且 LD_BOOTSTRAP_ADMIN_PASSWORD 为空：若库还没有管理员，首次启动会拒绝建号"
fi

# ---------- 6. 编排可解析 ----------
if [ "${SKIP_DOCKER:-0}" = "1" ]; then
  warn "SKIP_DOCKER=1：跳过 docker/compose 校验"
elif ! command -v docker >/dev/null 2>&1; then
  fail "找不到 docker —— 只改文档/脚本的机器用 SKIP_DOCKER=1；目标机必须装 Docker ≥24"
elif docker compose version >/dev/null 2>&1; then
  pass "docker compose v2 可用"
  if ( cd "$DEPLOY_DIR" && docker compose --env-file "$ENV_FILE" -f "$(basename "$COMPOSE_FILE")" config -q ) 2>/tmp/ld-compose.err; then
    pass "编排文件可解析（$COMPOSE_FILE）"
  else
    fail "编排文件无法解析：$(head -3 /tmp/ld-compose.err | tr '\n' ' ')"
  fi
else
  fail "docker compose v2 不可用"
fi

echo
if [ "$FAILED" -eq 0 ]; then
  log "体检通过（0 项失败）"
else
  die "体检未通过：$FAILED 项失败，按上面提示逐条修正后再启动"
fi
