#!/usr/bin/env bash
# G2：编排门禁。
#
# 正向：单机（3 个容器）与集群节点编排都能被 compose 解析。
# 负向：缺 TAG、缺 APP_ENCRYPTION_KEY、缺 POSTGRES_PASSWORD 必须**失败** ——
#       一个"少填也能起来"的模板，等于把密钥闸门交给运气。
#
# 没有 docker 时输出 SKIP 并以 0 退出，但**这不是通过**：
# 报告里必须把它列为"未验证"。静默变绿比不跑更危险。
#
# 用法：bash deploy/scripts/check-compose.sh

set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"
TMP_ENV="/tmp/ld-compose-check.env"
fail=0

if ! command -v docker >/dev/null 2>&1 || ! docker compose version >/dev/null 2>&1; then
  echo "SKIP 未安装 docker / compose v2：编排未验证（不得计为通过）"
  exit 0
fi

cd "$DEPLOY_DIR"

# 一份最小可解析的 env（只用于 config，不会真的启动）
cat > "$TMP_ENV" <<'EOF'
APP_ENV=prod
POSTGRES_PASSWORD=dummy_password_for_config
REDIS_PASSWORD=dummy_password_for_config
APP_ENCRYPTION_KEY=0123456789abcdef0123456789abcdef
LD_IMAGE=ghcr.io/abcd153334/lingdong-api
PLUGIN_RUNNER_TOKEN=dummy_runner_token_for_config
LD_CANVAS_WORKER_SECRET=dummy_worker_secret_for_config
# 集群编排要求的共享依赖与节点角色（仅用于 config 解析）。
DATABASE_URL=postgres://postgres:postgres@db:5432/ld?sslmode=disable
REDIS_ADDR=redis:6379
LD_NODE_MODE=api
DEPENDENCY_MODE=external
EOF

# compose 的 service 里有 `env_file: .env`；仓库已内置统一 deploy/.env。
# 若使用者删除了 .env，这里临时造一份再删，绝不覆盖已有的真实 .env。
CREATED_ENV=0
cleanup() {
  rm -f "$TMP_ENV" "$TMP_ENV.nodsn" "$TMP_ENV.noredis" "$TMP_ENV.nokey" "$TMP_ENV.nokey-ext" \
        "$TMP_ENV.norunner" "$TMP_ENV.noworker"
  if [ "$CREATED_ENV" = "1" ]; then rm -f .env; fi
}
trap cleanup EXIT
if [ ! -f .env ]; then
  cp "$TMP_ENV" .env
  CREATED_ENV=1
fi

echo "== 正向：单机"
if docker compose --env-file "$TMP_ENV" -f docker-compose.yml config -q 2>/tmp/ld-c1.err; then
  echo "PASS docker-compose.yml 可解析"
else
  echo "FAIL docker-compose.yml 无法解析：$(head -2 /tmp/ld-c1.err | tr '\n' ' ')"
  fail=1
fi

echo "== 正向：集群节点编排"
# 节点里没有 web/edge 容器（管理台/门户内嵌在应用里；Web 创作端独立静态部署），
# 「完整节点 / 纯 API」只由 LD_NODE_MODE 决定。
if TAG=v0.0.0 docker compose --env-file "$TMP_ENV" -f optional/cluster/docker-compose.node.yml \
     config -q 2>/tmp/ld-c2.err; then
  echo "PASS cluster 可解析"
else
  echo "FAIL cluster 无法解析：$(head -2 /tmp/ld-c2.err | tr '\n' ' ')"
  fail=1
fi

echo "== 正向：外部依赖编排"
if docker compose --env-file "$TMP_ENV" -f docker-compose.external.yml config -q 2>/tmp/ld-c-ext.err; then
  echo "PASS docker-compose.external.yml 可解析"
else
  echo "FAIL docker-compose.external.yml 无法解析：$(head -2 /tmp/ld-c-ext.err | tr '\n' ' ')"
  fail=1
fi

echo "== 正向：LD_IMAGE 仓库名 + TAG 拼出精确镜像（含派生辅助服务）"
imgs="$(LD_IMAGE=registry.example.com/you/lingdong-api TAG=v1.2.3 \
  docker compose --env-file "$TMP_ENV" -f docker-compose.yml config 2>/dev/null \
  | sed -n 's/^ *image: *//p' | sort -u)"
if printf '%s\n' "$imgs" | grep -qx 'registry.example.com/you/lingdong-api:v1.2.3' \
   && printf '%s\n' "$imgs" | grep -qx 'registry.example.com/you/lingdong-api-plugin-runner:v1.2.3' \
   && printf '%s\n' "$imgs" | grep -qx 'registry.example.com/you/lingdong-api-canvas-worker:v1.2.3'; then
  echo "PASS LD_IMAGE 与 TAG 拼接一致（backend + 派生 runner/worker）"
else
  echo "FAIL LD_IMAGE/TAG 拼接异常：$(printf '%s' "${imgs:-<空>}" | tr '\n' ' ')"
  fail=1
fi

echo "== 负向：缺 TAG 必须失败"
if TAG= docker compose --env-file "$TMP_ENV" -f optional/cluster/docker-compose.node.yml \
     config -q >/dev/null 2>&1; then
  echo "FAIL 集群编排缺 TAG 仍然解析成功：禁止 latest 的闸门失效"
  fail=1
else
  echo "PASS 缺 TAG 被拒绝"
fi

echo "== 负向：缺 APP_ENCRYPTION_KEY 必须失败"
sed '/^APP_ENCRYPTION_KEY=/d' "$TMP_ENV" > "$TMP_ENV.nokey"
if docker compose --env-file "$TMP_ENV.nokey" -f docker-compose.yml config -q >/dev/null 2>&1; then
  echo "FAIL 缺 APP_ENCRYPTION_KEY 仍然解析成功：密钥闸门失效"
  fail=1
else
  echo "PASS 缺 APP_ENCRYPTION_KEY 被拒绝"
fi

echo "== 负向：外部编排缺 DATABASE_URL 必须失败"
sed '/^DATABASE_URL=/d' "$TMP_ENV" > "$TMP_ENV.nodsn"
if docker compose --env-file "$TMP_ENV.nodsn" -f docker-compose.external.yml config -q >/dev/null 2>&1; then
  echo "FAIL 外部编排缺 DATABASE_URL 仍然解析成功"
  fail=1
else
  echo "PASS 外部编排缺 DATABASE_URL 被拒绝"
fi

echo "== 负向：外部编排缺 REDIS_ADDR 必须失败"
sed '/^REDIS_ADDR=/d' "$TMP_ENV" > "$TMP_ENV.noredis"
if docker compose --env-file "$TMP_ENV.noredis" -f docker-compose.external.yml config -q >/dev/null 2>&1; then
  echo "FAIL 外部编排缺 REDIS_ADDR 仍然解析成功"
  fail=1
else
  echo "PASS 外部编排缺 REDIS_ADDR 被拒绝"
fi

echo "== 负向：外部编排缺 APP_ENCRYPTION_KEY 必须失败"
cp "$TMP_ENV.nokey" "$TMP_ENV.nokey-ext"
if docker compose --env-file "$TMP_ENV.nokey-ext" -f docker-compose.external.yml config -q >/dev/null 2>&1; then
  echo "FAIL 外部编排缺 APP_ENCRYPTION_KEY 仍然解析成功"
  fail=1
else
  echo "PASS 外部编排缺 APP_ENCRYPTION_KEY 被拒绝"
fi

echo "== 负向：缺 PLUGIN_RUNNER_TOKEN 必须失败"
sed '/^PLUGIN_RUNNER_TOKEN=/d' "$TMP_ENV" > "$TMP_ENV.norunner"
if docker compose --env-file "$TMP_ENV.norunner" -f docker-compose.yml config -q >/dev/null 2>&1; then
  echo "FAIL 缺 PLUGIN_RUNNER_TOKEN 仍然解析成功：runner 鉴权闸门失效"
  fail=1
else
  echo "PASS 缺 PLUGIN_RUNNER_TOKEN 被拒绝"
fi

echo "== 负向：缺 LD_CANVAS_WORKER_SECRET 必须失败"
sed '/^LD_CANVAS_WORKER_SECRET=/d' "$TMP_ENV" > "$TMP_ENV.noworker"
if docker compose --env-file "$TMP_ENV.noworker" -f docker-compose.yml config -q >/dev/null 2>&1; then
  echo "FAIL 缺 LD_CANVAS_WORKER_SECRET 仍然解析成功：执行面密钥闸门失效"
  fail=1
else
  echo "PASS 缺 LD_CANVAS_WORKER_SECRET 被拒绝"
fi

echo "== 一致性：内置/外部 backend 公共字段"
py=""
if python3 -c 'import sys' >/dev/null 2>&1; then py="python3"
elif python -c 'import sys' >/dev/null 2>&1; then py="python"
fi
if [ -z "$py" ]; then
  echo "WARN 未安装 python3/python：backend 段一致性未验证（不得计为通过）"
elif ! docker compose --env-file "$TMP_ENV" -f docker-compose.yml config --format json > /tmp/ld-c-base.json 2>/tmp/ld-c-base.err; then
  echo "WARN 当前 Compose 不支持 config --format json：backend 段一致性未验证（不得计为通过）"
elif ! docker compose --env-file "$TMP_ENV" -f docker-compose.external.yml config --format json > /tmp/ld-c-ext.json 2>/tmp/ld-c-ext2.err; then
  echo "FAIL 外部编排 JSON 导出失败：$(head -2 /tmp/ld-c-ext2.err | tr '\n' ' ')"
  fail=1
elif "$py" - /tmp/ld-c-base.json /tmp/ld-c-ext.json <<'PY'
import json, sys
base = json.load(open(sys.argv[1], encoding="utf-8"))["services"]["backend"]
ext = json.load(open(sys.argv[2], encoding="utf-8"))["services"]["backend"]
paths = [
    ["image"], ["container_name"], ["ports"], ["volumes"],
    ["healthcheck"], ["stop_grace_period"], ["restart"], ["logging"],
    ["build", "context"], ["build", "dockerfile"],
]
def pick(d, path):
    cur = d
    for k in path:
        if not isinstance(cur, dict) or k not in cur:
            return object()
        cur = cur[k]
    return cur
diffs = []
for path in paths:
    if pick(base, path) != pick(ext, path):
        diffs.append(".".join(path))
# environment 只比公共键；DATABASE_URL/REDIS_* 与连接池默认值允许不同。
ea = base.get("environment") or {}
eb = ext.get("environment") or {}
if isinstance(ea, dict) and isinstance(eb, dict):
    for k in sorted(set(ea) & set(eb)):
        # 内置/外部编排的连接池默认值本就不同（100/20 vs 30/10），
        # 且入库 deploy/.env 会显式写内置默认值，不参与一致性比较。
        if k in ("LD_DB_MAX_OPEN", "LD_DB_MAX_IDLE"):
            continue
        if ea[k] != eb[k]:
            diffs.append("environment." + k)
if diffs:
    print("FAIL backend 段不一致：" + ", ".join(diffs))
    sys.exit(1)
print("PASS backend 公共字段一致")
PY
then
  :
else
  fail=1
fi

exit "$fail"
