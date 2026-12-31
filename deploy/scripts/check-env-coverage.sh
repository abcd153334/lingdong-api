#!/usr/bin/env bash
# G1：环境变量覆盖门禁。
#
# 查两件事：
#   1. 代码读取的变量，必须在 deploy/.env.example 登记 —— 否则"有这个开关"没人知道；
#   2. .env.example 里的变量，代码必须真的读 —— 否则是幽灵变量（写了不生效）。
#
# 扫描范围：识别 os.Getenv / os.LookupEnv / getenv* / envInt / envBool / pollEnv* / lookupEnv*
# 对字面量变量名的读取，且排除 _test.go。不这么做的话，任何字符串字面量都会被当变量。
#
# 用法：bash deploy/scripts/check-env-coverage.sh

set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/../.." && pwd)"
TPL="$ROOT_DIR/deploy/.env.example"

[ -f "$TPL" ] || { echo "FAIL 找不到 $TPL" >&2; exit 1; }

# 豁免：仅内部/开发/测试变量（改动这里必须写理由）
EXEMPT="
LD_CAPTCHA_TEST_CODE       测试验证码（非 dev/test 会被拒绝启动）
STORAGE_DIR                内部/本地开发存储目录（compose 固定 /app/data）
LD_CANVAS_LOCAL_MODELS_ROOT 内部模型权重根（compose 固定 /models）
LD_DB_MAX_OPEN             内部连接池参数（内置默认 100，外部 compose 固定 30）
LD_DB_MAX_IDLE             内部连接池参数（内置默认 20，外部 compose 固定 10）
LD_BACKEND_ADDR            父进程注入的实际监听地址（执行器健康检查用，不是部署配置）
LD_BACKEND_PID             父进程注入的后端进程号（执行器据此停旧进程，不是部署配置）
LD_BUILD_VERSION           进程启动时由 main.go 注入的构建号（执行器上报用，不是部署配置）
DOCKER_CONFIG              Docker 标准客户端配置目录（执行器读取 registry 凭据，不是本系统部署配置）
LD_DOCKER_SOCKET           仅测试：覆盖 Docker socket 路径（非部署配置）
LD_TOOLS                   本地工具链目录（scripts/dev.ps1 定义，执行器继承同一个值）
LD_UPDATER                 仅本地开发：auto（默认，后端自动拉起执行器）/ external（由外部进程管）
LD_TEST_DSN                集成测试库（不进部署模板）
LD_REQUIRE_TEST_DSN        门禁开关（缺 DSN 时必须变红）
"

code_vars="$(cd "$ROOT_DIR/backend" && grep -rhoE '(os\.Getenv|os\.LookupEnv|getenv[A-Za-z]*|envInt|envBool|pollEnv[A-Za-z]*|lookupEnv[A-Za-z]*)\("[A-Z0-9_]+"' \
  --include=*.go --exclude=*_test.go . | sed -E 's/.*\("//; s/"$//' | sort -u)"
tpl_vars="$(grep -oE '^#?[[:space:]]*[A-Z][A-Z0-9_]*=' "$TPL" | sed -E 's/^#?[[:space:]]*//; s/=$//' | sort -u)"

is_exempt() { printf '%s\n' "$EXEMPT" | awk '{print $1}' | grep -qx "$1"; }

fail=0

missing="$(comm -23 <(printf '%s\n' "$code_vars") <(printf '%s\n' "$tpl_vars") | while read -r v; do
  [ -n "$v" ] || continue
  is_exempt "$v" || echo "$v"
done)"

if [ -n "$missing" ]; then
  echo "FAIL 代码读取但模板未登记（要么加进 .env.example，要么进 EXEMPT 并写理由）："
  printf '%s\n' "$missing" | sed 's/^/  - /'
  fail=1
else
  echo "PASS 代码读取的变量已全部登记或豁免"
fi

ghost="$(comm -13 <(printf '%s\n' "$code_vars") <(printf '%s\n' "$tpl_vars") | while read -r v; do
  [ -n "$v" ] || continue
  # 编排/脚本层变量：compose 与部署脚本读取，Go 不读属正常
  # APK_MIRROR / DEBIAN_MIRROR / NPM_REGISTRY / GOPROXY 是构建期镜像源首选（compose build args）
  case "$v" in POSTGRES_PASSWORD|APP_PORT|LD_IMAGE|DEPENDENCY_MODE|APK_MIRROR|DEBIAN_MIRROR|NPM_REGISTRY|GOPROXY) continue ;; esac
  echo "$v"
done)"

if [ -n "$ghost" ]; then
  echo "FAIL 模板有但代码不读（幽灵变量：写了不生效）："
  printf '%s\n' "$ghost" | sed 's/^/  - /'
  fail=1
else
  echo "PASS 模板里没有幽灵变量"
fi

exit "$fail"
