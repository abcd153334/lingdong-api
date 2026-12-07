#!/usr/bin/env bash
# 生成/补全 deploy/.env —— 让「一条命令部署」成立的那一步（v2.2.0）。
#
# 两种形态：
#   builtin （默认）：本机 PostgreSQL + Redis，自动生成 3 个随机密钥。
#   external        ：外部 PostgreSQL + Redis，只要求填写 3 个地址；用 --external 生成。
#
# 设计只有两条，都是踩过的：
#   1. **幂等，且绝不覆盖已有值**。覆盖 APP_ENCRYPTION_KEY 等于让库里的
#      渠道密钥、托管密钥、/v1/media 直链签名永久解不开 —— 数据还在，但都用不了。
#      所以这里只做「缺哪个补哪个」，已存在的键一个字节都不动。
#   2. **不打印任何密钥**。终端可能被录屏/贴进聊天，密钥只落 0600 的文件。
#
# 生成的口令只用 [0-9a-f]：POSTGRES_PASSWORD / REDIS_PASSWORD 会参与拼 DSN
# 与 redis-cli 参数，`@ : / ? #` 会把连接串拼坏（那是"体检绿灯、服务起不来"的经典成因）。
set -euo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/lib/common.sh"

ENV_FILE="${ENV_FILE:-$DEPLOY_DIR/.env}"

EXTERNAL=0
for arg in "$@"; do
  case "$arg" in
    --external) EXTERNAL=1 ;;
    -h|--help)
      echo "用法：bash deploy/scripts/init-env.sh [--external]"
      exit 0
      ;;
    *) die "未知参数：$arg" ;;
  esac
done

rand_hex() {
  # openssl 缺失时退到 /dev/urandom：只要 32 个十六进制字符，不值得为此装包。
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex "$1"
  else
    head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'
  fi
}

# 生产初始管理员口令：固定前缀保证同时含大写/小写/数字三类，
# 后面接 32 位随机十六进制；总长度 35，满足后端 ≥12 位 + ≥3 类字符。
rand_password() {
  printf 'Aa1%s' "$(rand_hex 16)"
}

has_key() { sed '1s/^\xEF\xBB\xBF//' "$ENV_FILE" 2>/dev/null | grep -qE "^[[:space:]]*$1="; }
value_of() { read_env "$1" ''; }

ensure_key() {
  local key="$1" value="$2"
  if has_key "$key"; then
    if [ -z "$(value_of "$key")" ]; then
      warn "$key 存在但为空 —— 保留原样（后端会明确拒绝启动并说明原因）"
    fi
    return 0
  fi
  printf '%s=%s\n' "$key" "$value" >> "$ENV_FILE"
  created="${created}${key} "
}

# ---------- 1. 决定形态 ----------
mode="$(value_of DEPENDENCY_MODE)"
builtin_evidence=0
if [ -n "$(value_of POSTGRES_PASSWORD)" ] || [ -n "$(value_of POSTGRES_USER)" ] || [ -n "$(value_of POSTGRES_DB)" ]; then
  builtin_evidence=1
fi

if [ "$EXTERNAL" = "1" ]; then
  if [ "$mode" = "builtin" ] || { [ -z "$mode" ] && [ "$builtin_evidence" = "1" ]; }; then
    die "当前 deploy/.env 已按内置数据库配置（存在 POSTGRES_*）；如需切换请先手工确认并修改 DEPENDENCY_MODE，不要直接覆盖"
  fi
  mode="external"
else
  case "$mode" in
    builtin|external) ;;
    "")
      if [ -n "$(value_of DATABASE_URL)" ] && [ "$builtin_evidence" = "0" ]; then
        mode="external"
        warn "未配置 DEPENDENCY_MODE，但检测到 DATABASE_URL 且没有 POSTGRES_*：按 external 处理（将补写 DEPENDENCY_MODE=external）"
      else
        mode="builtin"
      fi
      ;;
    *) die "DEPENDENCY_MODE 只能是 builtin 或 external（当前：$mode）" ;;
  esac
fi

# ---------- 2. 首次生成文件头 ----------
created=""
fresh=0
if [ ! -s "$ENV_FILE" ]; then
  fresh=1
  umask 077
  if [ "$mode" = "external" ]; then
    cat > "$ENV_FILE" <<'EOF'
# 由 `bash deploy/ld.sh init --external` 生成。
# 只需填写 DATABASE_URL / REDIS_ADDR / REDIS_PASSWORD 三个值；其余保持默认。
# 外部数据库必须使用数据库服务器的内网 IP/域名，不能写 127.0.0.1（容器里的回环是它自己）。
APP_ENV=prod
DEPENDENCY_MODE=external
DATABASE_URL=postgres://USER:PASSWORD@DB_HOST:5432/lingdong?sslmode=disable
REDIS_ADDR=REDIS_HOST:6379
REDIS_PASSWORD=
LD_DB_MAX_OPEN=30
LD_DB_MAX_IDLE=10
EOF
  else
    cat > "$ENV_FILE" <<'EOF'
# 由 `bash deploy/ld.sh init` 生成（v2.2.0）。
# 最小键集：前四个值缺一不可，且不要手改；改了口令要重建库，改了加密密钥解不开库内密文。
# 更多可选项（时区、跨域、指标、留痕）见 deploy/.env.example，按需追加即可。
APP_ENV=prod
EOF
  fi
fi

# ---------- 3. 两种形态都需要的键 ----------
ensure_key APP_ENV            "prod"
ensure_key APP_ENCRYPTION_KEY "$(rand_hex 32)"
# 镜像仓库名（不含 tag）：compose 与 upgrade/tag-release 共用，版本由 TAG 决定。
ensure_key LD_IMAGE           "ghcr.io/abcd153334/lingdong-api"
# auto：按请求实际协议决定 Cookie 的 Secure（https 才加）。
ensure_key LD_COOKIE_SECURE   "auto"
# 唯一公网入口端口。改这里即可，脚本与文档都读同一个键。
ensure_key APP_PORT           "8088"

# ---------- 4. 形态专属键 ----------
if [ "$mode" = "external" ]; then
  ensure_key DEPENDENCY_MODE "external"
  ensure_key DATABASE_URL    "postgres://USER:PASSWORD@DB_HOST:5432/lingdong?sslmode=disable"
  ensure_key REDIS_ADDR      "REDIS_HOST:6379"
  # 外部 Redis 允许无口令，空值是合法配置，不按“缺失键”告警。
  if ! has_key REDIS_PASSWORD; then
    printf 'REDIS_PASSWORD=\n' >> "$ENV_FILE"
    created="${created}REDIS_PASSWORD "
  fi
  # 很多外部/托管库 max_connections 只有 100；默认 100 会直接占满。
  ensure_key LD_DB_MAX_OPEN  "30"
  ensure_key LD_DB_MAX_IDLE  "10"
else
  ensure_key POSTGRES_PASSWORD "$(rand_hex 16)"
  ensure_key REDIS_PASSWORD    "$(rand_hex 16)"
fi

# 生产首次建号不能再用公开的 admin123：没有显式口令时生成强随机值。
# dev/test 保留 admin123（并由后端强制首登改密），方便本地/CI。
if [ "$(value_of APP_ENV)" = "prod" ] && ! has_key LD_BOOTSTRAP_ADMIN_PASSWORD; then
  ensure_key LD_BOOTSTRAP_ADMIN_PASSWORD "$(rand_password)"
fi

chmod 600 "$ENV_FILE"

if [ "$fresh" = "1" ]; then
  if [ "$mode" = "external" ]; then
    ok "已生成 $ENV_FILE（外部库模式；请填写 DATABASE_URL / REDIS_ADDR / REDIS_PASSWORD）"
  else
    ok "已生成 $ENV_FILE（权限 600，含 3 个随机密钥与生产初始管理员口令）"
  fi
elif [ -n "$created" ]; then
  ok "已补全 $ENV_FILE 的缺失键：$created（已有值未改动）"
else
  log "$ENV_FILE 已就绪（未改动）"
fi
