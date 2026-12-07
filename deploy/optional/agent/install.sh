#!/usr/bin/env bash
# 安装 / 升级宿主机更新执行器（`lingdong-api updater`）。**必须用 root 执行**。
#
# 为什么执行器住在 /opt/lingdong/updater 而不是仓库里：一次更新会 `git checkout`
# 整个工作区，运行中的程序不能依赖"自己的工作目录不会被改写"。运行副本必须在
# 仓库之外，仓库里的 deploy/optional/agent/ 只是发布源。
#
# 为什么要从镜像里抽二进制：执行器必须与后端**同源**。镜像里的 /app/server 就是
# "这次要跑的那一版"，抽出来即与容器同版本；另发一个独立安装包必然出现版本错配。
#
# 用法：
#   bash deploy/optional/agent/install.sh                      # 用当前 .release 的镜像
#   bash deploy/optional/agent/install.sh --image repo:tag     # 指定镜像
#   bash deploy/optional/agent/install.sh --uninstall

set -euo pipefail

APP_DIR="/opt/lingdong/updater"
BIN="$APP_DIR/lingdong-api"
CONF_DIR="/etc/lingdong"
CONF="$CONF_DIR/updater.conf"
UNIT="/etc/systemd/system/lingdong-updater.service"
LEGACY_UNIT="/etc/systemd/system/ld-updater.service"
REPO_PATH="/opt/lingdong/app"
IMAGE=""
UNINSTALL=0

while [ $# -gt 0 ]; do
  case "$1" in
    --repo) REPO_PATH="${2-}"; shift 2 ;;
    --image) IMAGE="${2-}"; shift 2 ;;
    --uninstall) UNINSTALL=1; shift ;;
    -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
    *) echo "未知参数：$1" >&2; exit 2 ;;
  esac
done

[ "$(id -u)" = "0" ] || { echo "必须用 root 执行（要写 /etc 与 /opt，并管理 systemd）" >&2; exit 1; }

if [ "$UNINSTALL" = "1" ]; then
  systemctl disable --now lingdong-updater 2>/dev/null || true
  # 旧服务名（shell 版执行器）一并清掉：两套执行器同时跑会各自领任务、并发切同一台机器。
  # 任务表的唯一索引只防"两条 active 并存"，防不住"两个执行者抢同一条"。
  systemctl disable --now ld-updater 2>/dev/null || true
  rm -f "$UNIT" "$LEGACY_UNIT" "$CONF"
  rm -rf "$APP_DIR"
  systemctl daemon-reload
  echo "已卸载更新执行器（任务表与备份不受影响）"
  exit 0
fi

command -v docker >/dev/null 2>&1 || { echo "缺少 docker：先按 https://docs.docker.com/engine/install/ 装好" >&2; exit 1; }
command -v git >/dev/null 2>&1 || { echo "缺少 git" >&2; exit 1; }
[ -d "$REPO_PATH/.git" ] || { echo "$REPO_PATH 不是 git 工作区：生产目录必须是独立 clone" >&2; exit 1; }

# shellcheck source=/dev/null
source "$REPO_PATH/deploy/scripts/lib/common.sh"
# shellcheck source=/dev/null
source "$REPO_PATH/deploy/scripts/lib/compose.sh"

[ -f "$ENV_FILE" ] || { echo "缺 $ENV_FILE：先执行 bash deploy/ld.sh init" >&2; exit 1; }


# 取当前发布镜像：显式 --image > deploy/.release 的 version > 直接 die。
# 不猜 "latest"：那会把执行器装成"某个不属于这台机器的版本"。
if [ -z "$IMAGE" ]; then
  cur="$(grep -E '^version=' "$REPO_PATH/deploy/.release" 2>/dev/null | cut -d= -f2- || true)"
  [ -n "$cur" ] || { echo "没有 deploy/.release，无法确定要装哪一版：用 --image 指定（先跑一次 ld.sh up/tag）" >&2; exit 1; }
  IMAGE="$(app_image "$cur")"
fi
docker image inspect "$IMAGE" >/dev/null 2>&1 || { echo "镜像 $IMAGE 不在本地（先 docker compose pull / tag-release.sh）" >&2; exit 1; }

# 架构必须与宿主一致：从 amd64 镜像抽出的二进制在 arm64 上 exec 会直接
# "Exec format error"，而 systemd 只会报 203/EXEC，看不出根因。
host_arch="$(uname -m)"
case "$host_arch" in
  x86_64|amd64) host_arch="amd64" ;;
  aarch64|arm64) host_arch="arm64" ;;
esac
img_arch="$(docker image inspect -f '{{.Architecture}}' "$IMAGE")"
[ "$img_arch" = "$host_arch" ] || {
  echo "镜像架构（$img_arch）与宿主（$host_arch）不一致，装了也跑不起来" >&2
  exit 1
}

mkdir -p "$APP_DIR" "$CONF_DIR"

# 抽二进制：docker create 只为拿到文件系统，不启动容器。
cid="$(docker create "$IMAGE")"
trap 'docker rm -f "$cid" >/dev/null 2>&1 || true' EXIT
tmp="$BIN.new"
docker cp "$cid:/app/server" "$tmp" >/dev/null
# install 而不是 cp：原子 + 带权限。执行器会把自己换成新版本，
# 半截文件会让下一次重启直接失败（而且没人会想到是安装脚本的问题）。
install -m 0755 "$tmp" "$BIN"
rm -f "$tmp"
"$BIN" --version >/dev/null 2>&1 || { echo "抽出的二进制无法执行：$BIN" >&2; exit 1; }

# 执行器直连数据库：内置模式走宿主回环 55432，外部模式直接用 DATABASE_URL。
# 走 `docker compose exec psql` 也能做，但 docker 出问题时连"把失败原因写回去"都做不到。
if [ "$DEPENDENCY_MODE" = "external" ]; then
  dsn="$(read_env DATABASE_URL '')"
  [ -n "$dsn" ] || { echo "外部库模式缺 DATABASE_URL：先执行 bash deploy/ld.sh init --external 并填写" >&2; exit 1; }
else
  compose_ps_running | grep -qx postgres || {
    echo "当前编排没有本地 postgres 容器：内置模式请先 bash deploy/ld.sh up；外部模式请设 DEPENDENCY_MODE=external" >&2
    exit 1
  }
  pg_user="$(read_env POSTGRES_USER lingdong)"
  pg_pass="$(read_env POSTGRES_PASSWORD '')"
  pg_db="$(read_env POSTGRES_DB lingdong)"
  pg_port="$(read_env PG_HOST_PORT 55432)"
  [ -n "$pg_pass" ] || { echo "deploy/.env 缺 POSTGRES_PASSWORD" >&2; exit 1; }
  dsn="postgres://$pg_user:$pg_pass@127.0.0.1:$pg_port/$pg_db?sslmode=disable"
fi

# 健康检查端口是**宿主发布端口**（compose 的 127.0.0.1:${APP_PORT:-8088}），
# 不是容器内的 8080 —— 写错会让每次更新都在 120s 后自我回滚，症状是"更新永远失败"。
#
# 必须在 heredoc **之前**取值：写进 heredoc 的赋值语句只会变成配置文件里的一行文本，
# 而 `$app_port` 在展开时仍未定义 —— `set -u` 会让整个安装在那一行直接退出。
app_port="$(read_env APP_PORT 8088)"
app_env="$(read_env APP_ENV prod)"

cat > "$CONF" <<EOF
# 更新执行器配置（由 install.sh 生成；改完 systemctl restart lingdong-updater）
# 含数据库口令 → 权限 600，只给 root 读。
APP_ENV=$app_env
LOG_LEVEL=info
DATABASE_URL=$dsn
LD_BACKEND_ADDR=127.0.0.1:$app_port
EOF
chmod 600 "$CONF"

cat > "$UNIT" <<EOF
[Unit]
Description=lingdong updater (one-click release executor)
Documentation=file:$CONF
After=docker.service network-online.target
Requires=docker.service

[Service]
Type=simple
ExecStart=$BIN updater
EnvironmentFile=$CONF
# 工作目录必须是仓库根：git 与 deploy 脚本都按相对路径找东西。
WorkingDirectory=$REPO_PATH
# 进程意外退出 = 上一次更新状态未知：重启后继续领取新任务，
# 被中断的那一笔由后端按心跳判死（不会有两个进程抢同一次切换）。
Restart=always
RestartSec=5
# 它要调 docker，必须能拿到 /var/run/docker.sock；也要能替换自己的二进制。
User=root
StandardOutput=journal
StandardError=journal

[Install]
WantedBy=multi-user.target
EOF

systemctl daemon-reload
systemctl enable lingdong-updater
# 必须 restart 而不是 `enable --now`：服务已在跑时 `start` 是 no-op，文件换了、
# 进程还是旧代码 —— 症状是"重装了、修复没生效"，且看不出任何异常。
systemctl restart lingdong-updater
sleep 3
systemctl --no-pager --lines=8 status lingdong-updater || true

cat <<EOF

安装完成：
  运行副本  $BIN   （从镜像 $IMAGE 抽取，与后端同源）
  配置      $CONF
  日志      journalctl -u lingdong-updater -f
  状态      bash deploy/ld.sh updater status

装完请确认日志里没有"连接数据库失败"，然后在管理台点一次更新：
进度应逐段推进（下载 → 备份 → 切换 → 校验）。
EOF
