#!/usr/bin/env bash
# 公共库：路径、日志、.env 读取、前置断言。所有部署脚本都 source 本文件。
#
# 为什么不用 `source .env`：口令里可能出现空格、引号、`$`、`#`。
# shell 会展开变量、截断注释，最终读到的是"另一个口令"，而报错信息完全看不出来。
# 这里逐行 `KEY=` 取值，只做去引号与去 CR，不解释任何元字符。

set -euo pipefail

# 三个路径必须都相对「本文件」推导 —— 本文件在 deploy/scripts/lib/ 下，
# 而各脚本按 SCRIPT_DIR=deploy/scripts、ROOT_DIR=仓库根 使用它们
# （见 scripts/check-version.sh 等独立脚本的同类推导）。
#
# 历史缺陷：这里曾直接用 BASH_SOURCE 的目录当 SCRIPT_DIR，于是
# SCRIPT_DIR=deploy/scripts/lib、DEPLOY_DIR=deploy/scripts、ROOT_DIR=deploy，
# 三者各浅一级 —— ENV_FILE/COMPOSE_FILE/.release/fingerprint.sql/preflight.sh
# 全部指向不存在的路径，`bash deploy/scripts/preflight.sh` 第一步就报
# 「找不到 deploy/scripts/.env」，所有 source 本文件的脚本都不可用。
LIB_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCRIPT_DIR="$(cd "$LIB_DIR/.." && pwd)"
DEPLOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
ROOT_DIR="$(cd "$DEPLOY_DIR/.." && pwd)"
ENV_FILE="${ENV_FILE:-$DEPLOY_DIR/.env}"

log()  { printf '[%s] %s\n' "$(date +%H:%M:%S)" "$*"; }
ok()   { printf '  \033[32mPASS\033[0m %s\n' "$*"; }
warn() { printf '  \033[33mWARN\033[0m %s\n' "$*" >&2; }
die()  { printf '  \033[31mFAIL\033[0m %s\n' "$*" >&2; exit 1; }

# read_env KEY [默认值]：读取 .env 中的值（不 source）
read_env() {
  local key="$1" default="${2-}" line
  [ -f "$ENV_FILE" ] || { printf '%s' "$default"; return 0; }
  line="$(sed '1s/^\xEF\xBB\xBF//' "$ENV_FILE" | grep -aE "^[[:space:]]*${key}=" | tail -n 1 || true)"
  [ -n "$line" ] || { printf '%s' "$default"; return 0; }
  line="${line#*=}"
  line="${line%$'\r'}"
  case "$line" in
    \"*\") line="${line#\"}"; line="${line%\"}" ;;
    \'*\') line="${line#\'}"; line="${line%\'}" ;;
  esac
  printf '%s' "$line"
}

# ---------- 依赖形态：builtin=本机 PG/Redis；external=外部 PG/Redis ----------
# 这里的值可能在本次命令执行中被 init-env.sh 补写，所以提供 refresh_dependency_mode()
# 供调用方在 init 之后重新选择编排文件。
DEPENDENCY_MODE_EXPLICIT="${DEPENDENCY_MODE:-}"
COMPOSE_FILE_EXPLICIT="${COMPOSE_FILE:-}"

resolve_dependency_mode() {
  if [ -n "$DEPENDENCY_MODE_EXPLICIT" ]; then
    DEPENDENCY_MODE="$DEPENDENCY_MODE_EXPLICIT"
    return 0
  fi
  DEPENDENCY_MODE="$(read_env DEPENDENCY_MODE '')"
  if [ -z "$DEPENDENCY_MODE" ]; then
    # 兼容旧配置：有 DATABASE_URL、没有本机库口令 → 按外部库处理。
    if [ -n "$(read_env DATABASE_URL '')" ] && [ -z "$(read_env POSTGRES_PASSWORD '')" ]; then
      DEPENDENCY_MODE="external"
      warn "未配置 DEPENDENCY_MODE，但检测到 DATABASE_URL 且没有 POSTGRES_PASSWORD：按 external 处理；建议在 deploy/.env 补上 DEPENDENCY_MODE=external"
    else
      DEPENDENCY_MODE="builtin"
    fi
  fi
  case "$DEPENDENCY_MODE" in
    builtin|external) ;;
    *) die "DEPENDENCY_MODE 只能是 builtin 或 external（当前：$DEPENDENCY_MODE）" ;;
  esac
}

resolve_compose_file() {
  if [ -n "$COMPOSE_FILE_EXPLICIT" ]; then
    COMPOSE_FILE="$COMPOSE_FILE_EXPLICIT"
    return 0
  fi
  case "$DEPENDENCY_MODE" in
    external) COMPOSE_FILE="$DEPLOY_DIR/docker-compose.external.yml" ;;
    *)        COMPOSE_FILE="$DEPLOY_DIR/docker-compose.yml" ;;
  esac
}

# init-env.sh 可能补写 DEPENDENCY_MODE：调用方在 init 之后必须刷新一次。
refresh_dependency_mode() {
  resolve_dependency_mode
  resolve_compose_file
}

resolve_dependency_mode
resolve_compose_file

env_has() { sed '1s/^\xEF\xBB\xBF//' "$ENV_FILE" 2>/dev/null | grep -qE "^[[:space:]]*$1="; }

# current_checkout_version：当前源码/发布包 checkout 的版本身份（VERSION 优先，其次 git tag）。
# 在线更新会更新根 VERSION 但不改 git checkout，因此不能反过来让旧 git tag 覆盖 VERSION。
current_checkout_version() {
  local v=""
  if [ -f "$ROOT_DIR/VERSION" ]; then
    v="$(tr -d '[:space:]' < "$ROOT_DIR/VERSION" 2>/dev/null || true)"
  fi
  if [ -n "$v" ]; then
    printf '%s' "$v"
    return 0
  fi
  if [ -d "$ROOT_DIR/.git" ]; then
    git -C "$ROOT_DIR" describe --tags --exact-match 2>/dev/null || true
  fi
}

# resolve_deployed_version：统一版本解析（ld.sh/upgrade.sh 共用，避免多处判断漂移）。
# 优先级：显式 TAG > 根 VERSION > deploy/.release > git exact tag > 空。
# 结果写入 DEPLOYED_TAG / DEPLOYED_TAG_SOURCE。
resolve_deployed_version() {
  DEPLOYED_TAG=""
  DEPLOYED_TAG_SOURCE=""
  if [ -n "${TAG:-}" ]; then
    DEPLOYED_TAG="$TAG"; DEPLOYED_TAG_SOURCE="env"; return 0
  fi
  local v=""
  if [ -f "$ROOT_DIR/VERSION" ]; then
    v="$(tr -d '[:space:]' < "$ROOT_DIR/VERSION" 2>/dev/null || true)"
  fi
  if [ -n "$v" ]; then
    DEPLOYED_TAG="$v"; DEPLOYED_TAG_SOURCE="VERSION"
    if [ -d "$ROOT_DIR/.git" ]; then
      local gt
      gt="$(git -C "$ROOT_DIR" describe --tags --exact-match 2>/dev/null || true)"
      if [ -n "$gt" ] && [ "$gt" != "$v" ]; then
        warn "git checkout tag=$gt 与 VERSION=$v 不一致（在线更新后旧 checkout 属预期）；以 VERSION 为准"
      fi
    fi
    return 0
  fi
  if [ -f "$DEPLOY_DIR/.release" ]; then
    v="$(grep -E '^version=' "$DEPLOY_DIR/.release" 2>/dev/null | cut -d= -f2- || true)"
    if [ -n "$v" ]; then
      DEPLOYED_TAG="$v"; DEPLOYED_TAG_SOURCE="release"; return 0
    fi
  fi
  if [ -d "$ROOT_DIR/.git" ]; then
    v="$(git -C "$ROOT_DIR" describe --tags --exact-match 2>/dev/null || true)"
    if [ -n "$v" ]; then
      DEPLOYED_TAG="$v"; DEPLOYED_TAG_SOURCE="git"; return 0
    fi
  fi
  return 1
}

require_cmd() { command -v "$1" >/dev/null 2>&1 || die "缺少命令：$1（未安装或不在 PATH）"; }

require_docker() {
  require_cmd docker
  docker compose version >/dev/null 2>&1 || die "docker compose v2 不可用（需要 Docker Engine ≥24）"
  [ -f "$COMPOSE_FILE" ] || die "找不到编排文件：$COMPOSE_FILE"
  [ -f "$ENV_FILE" ] || die "找不到 $ENV_FILE（先执行 bash deploy/ld.sh init）"
}

# 解析出后端实际使用的 DSN：显式 DATABASE_URL 优先，否则按 POSTGRES_PASSWORD 派生。
resolve_dsn() {
  local explicit; explicit="$(read_env DATABASE_URL '')"
  if [ "$DEPENDENCY_MODE" = "external" ]; then
    [ -n "$explicit" ] || die "external 模式必须配置 DATABASE_URL（deploy/.env）"
    printf '%s' "$explicit"; return 0
  fi
  if [ -n "$explicit" ]; then printf '%s' "$explicit"; return 0; fi
  local pw
  pw="$(read_env POSTGRES_PASSWORD '')"
  [ -n "$pw" ] || die "POSTGRES_PASSWORD 为空：无法派生 DATABASE_URL"
  printf 'postgres://lingdong:%s@postgres:5432/lingdong?sslmode=disable' "$pw"
}

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  else
    shasum -a 256 "$1" | awk '{print $1}'
  fi
}

# 整套系统对外的宿主端口：.env 的 APP_PORT 优先（兼容旧键 WEB_PORT），否则 8088。
# 只给「启动前」的检查用（此时容器还不存在，问不到 compose port）。
resolve_app_port() {
  local p; p="$(read_env APP_PORT '')"
  [ -n "$p" ] || p="$(read_env WEB_PORT '')"
  printf '%s' "${p:-8088}"
}

# 应用镜像引用：LD_IMAGE 只允许写仓库名（不含 tag），版本一律由 TAG 拼上。
# 与 docker-compose.yml / cluster 编排保持同一语义，避免「安装的是 A、启动的是 B」。
app_image() {
  local tag="${1:-latest}" repo
  repo="$(read_env LD_IMAGE '')"
  [ -n "$repo" ] || die "LD_IMAGE 未配置（deploy/.env 中填镜像仓库名，不含 tag；bash deploy/ld.sh init 可生成）"
  case "${repo##*/}" in
    *:*) die "LD_IMAGE 不能包含 tag：$repo（只写仓库名，版本由 TAG 决定）" ;;
  esac
  printf '%s:%s' "$repo" "$tag"
}

# 辅助服务镜像仓库名：只由 LD_IMAGE 派生（与 compose 的 ${LD_IMAGE}-plugin-runner / -canvas-worker 一致）。
_derived_image_repo() {
  local suffix="$1" repo
  repo="$(read_env LD_IMAGE '')"
  [ -n "$repo" ] || die "LD_IMAGE 未配置（deploy/.env 中填镜像仓库名，不含 tag；bash deploy/ld.sh init 可生成）"
  case "${repo##*/}" in
    *:*) die "LD_IMAGE 不能包含 tag：$repo（只写仓库名，版本由 TAG 决定）" ;;
  esac
  printf '%s-%s' "$repo" "$suffix"
}
runner_image_repo() { _derived_image_repo plugin-runner; }
canvas_worker_image_repo() { _derived_image_repo canvas-worker; }

# 端口是否已被监听。三种探测手段按可用性降级：
#   ss（Linux 默认有）→ lsof → /dev/tcp（bash 内建，最慢但一定能跑）。
# 注意不要在 `set -e` 下直接用 /dev/tcp 的失败返回值，会整脚本退出。
port_listening() {
  local p="$1"
  if command -v ss >/dev/null 2>&1; then
    ss -lntH 2>/dev/null | awk '{print $4}' | grep -qE "[:.]${p}$"
    return $?
  fi
  if command -v lsof >/dev/null 2>&1; then
    lsof -nP -iTCP:"$p" -sTCP:LISTEN >/dev/null 2>&1
    return $?
  fi
  if (exec 3<>"/dev/tcp/127.0.0.1/$p") >/dev/null 2>&1; then
    return 0
  fi
  return 1
}
