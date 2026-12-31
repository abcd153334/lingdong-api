# 画布执行节点（助手 / ffmpeg）
#
# 构建上下文是 `lingdong-api/`：产物由桌面仓库
# `node scripts/build-canvas-worker-service.mjs` 生成并提交到 deploy/canvas-worker。
#
# 隔离：非 root、无 DB/加密密钥、插件卷只读、网络只接 backend 与 runner。
FROM node:22-bookworm-slim

WORKDIR /app

# 构建期镜像源：默认留空 = 自动探测（官方 + 国内候选）；显式值仅作为首选，失败仍回退。
# 探测在构建容器内执行（宿主机可达 ≠ 构建容器可达），脚本只用 node 内置能力。
ARG DEBIAN_MIRROR=
ARG NPM_REGISTRY=
COPY deploy/scripts/mirror-probe.mjs /tmp/mirror-probe.mjs

# 系统 ffmpeg：ffmpeg 角色直接使用，避免容器内跑静态二进制。
# libgomp1：onnxruntime-node 的原生绑定需要 OpenMP 运行库（本地模型推理池用）。
# 1) 此时镜像内还没有 ca-certificates，所有 Debian 源固定 http（探测脚本内置 http 候选）；
# 2) apt-get update 部分索引失败仍可能返回 0，因此 update+install 作为同一事务判定；
# 3) 换源前清空 lists，避免残留索引干扰；已下载的 .deb 保留在 apt 缓存中可跨源复用。
# bookworm 用 deb822 格式，统一替换 sources 里所有 URI 的主机名。
RUN set -e; \
    mirrors="$(node /tmp/mirror-probe.mjs apt "$DEBIAN_MIRROR" || true)"; \
    [ -n "$mirrors" ] || { echo "所有 Debian 镜像均不可达，可用 --build-arg DEBIAN_MIRROR=<http://镜像根> 指定" >&2; exit 1; }; \
    ok=0; \
    for m in $mirrors; do \
      echo "[mirror] apt: 尝试 $m" >&2; \
      sed -i -E "s|https?://[^/]+|$m|g" /etc/apt/sources.list.d/debian.sources; \
      rm -rf /var/lib/apt/lists/*; \
      if timeout 60 apt-get -o Acquire::http::Timeout=15 -o Acquire::https::Timeout=15 -o Acquire::Retries=1 -o Acquire::ForceIPv4=true update \
         && timeout 300 apt-get install -y --no-install-recommends ffmpeg ca-certificates tzdata libgomp1; then \
        ok=1; break; \
      fi; \
      echo "[mirror] apt: $m 失败，换下一个" >&2; \
    done; \
    [ "$ok" = "1" ] || { echo "所有 Debian 镜像均安装失败（已尝试：$(echo $mirrors)）" >&2; exit 1; }; \
    rm -rf /var/lib/apt/lists/*

# npm 镜像探测放在 apt 之后：此时 ca-certificates 已安装，https 源才能正常校验证书。
RUN set -e; \
    node /tmp/mirror-probe.mjs npm "$NPM_REGISTRY" > /tmp/npm-mirrors; \
    [ -s /tmp/npm-mirrors ] || { echo "所有 npm 镜像均不可达，可用 --build-arg NPM_REGISTRY=<url> 指定" >&2; exit 1; }

COPY deploy/canvas-worker/package.json ./package.json
# pi SDK/pdfjs 有动态 require/资源路径，保持外置；其余已内联进 service.mjs。
# 按探测顺序换源；失败重试前清理半成品 node_modules（该目录无 package-lock）。
RUN set -e; \
    for m in $(cat /tmp/npm-mirrors); do \
      echo "[mirror] npm: canvas-worker npm install 使用 $m"; \
      rm -rf node_modules; \
      if npm_config_registry="$m" npm_config_fetch_retries=2 npm_config_fetch_timeout=60000 npm_config_fetch_retry_maxtimeout=30000 \
         timeout 300 npm install --omit=dev --ignore-scripts --no-audit --no-fund; then \
        npm cache clean --force; exit 0; \
      fi; \
      echo "[mirror] npm: $m 安装失败，换下一个" >&2; \
    done; \
    echo "所有 npm 镜像 canvas-worker 依赖安装失败" >&2; exit 1

COPY deploy/canvas-worker/service.mjs ./service.mjs
# 本地模型推理子进程：主进程按同目录 fork，onnxruntime-node 保持外置（随 npm install 进镜像）。
COPY deploy/canvas-worker/onnxWorker.js ./onnxWorker.js
COPY deploy/canvas-worker/assets ./assets

# Kiln 运行时：独立目录，只在领 kiln 作业的实例里使用。
# 仓库只提交 package.json/package-lock.json/evaluatorBridge.mjs；镜像构建按 lock 安装完整依赖，
# 并在镜像内做版本/桥哈希/模块导入冒烟，缺失或版本不符直接让镜像构建失败。
COPY deploy/canvas-worker/kiln/package.json ./kiln/package.json
COPY deploy/canvas-worker/kiln/package-lock.json ./kiln/package-lock.json
COPY deploy/canvas-worker/kiln/evaluatorBridge.mjs ./kiln/evaluatorBridge.mjs
RUN set -e; \
    cd /app/kiln; \
    ok=0; \
    for m in $(cat /tmp/npm-mirrors); do \
      echo "[mirror] npm: kiln npm ci 使用 $m"; \
      if npm_config_registry="$m" npm_config_fetch_retries=2 npm_config_fetch_timeout=60000 npm_config_fetch_retry_maxtimeout=30000 \
         timeout 300 npm ci --omit=dev --ignore-scripts --no-audit --no-fund; then \
        ok=1; break; \
      fi; \
      echo "[mirror] npm: $m 安装 kiln 依赖失败，换下一个" >&2; \
    done; \
    [ "$ok" = "1" ] || { echo "所有 npm 镜像安装 kiln 依赖失败" >&2; exit 1; }; \
    node --input-type=module -e "import {readFileSync} from 'node:fs'; import {createHash} from 'node:crypto'; const v=JSON.parse(readFileSync('node_modules/@instruktlabs/kiln/package.json','utf8')).version; if(v!=='1.6.0') throw new Error('kiln version '+v); const h=createHash('sha256').update(readFileSync('evaluatorBridge.mjs')).digest('hex'); if(h!=='7692ea55bcc31092ede8a21da9ee29c319e554008db4da54d31136ba685e5574') throw new Error('kiln bridge hash '+h); const prim=await import('@instruktlabs/kiln/primitives'); if(typeof prim.buildSandboxGlobals!=='function') throw new Error('kiln primitives'); await import('@instruktlabs/kiln/evaluator'); await import('@instruktlabs/kiln/mcp'); console.log('kiln runtime ok');" \
 && npm cache clean --force \
 && rm -f /tmp/mirror-probe.mjs /tmp/npm-mirrors

ENV NODE_ENV=production \
    LD_CANVAS_WORKER_SKILLS_ROOT=/app/assets/skills \
    LD_CANVAS_WORKER_PLUGINS_ROOT=/plugins \
    LD_CANVAS_WORKER_WORKSPACE=/work \
    LD_CANVAS_WORKER_KILN_ROOT=/app/kiln \
    FFMPEG_PATH=/usr/bin/ffmpeg \
    FFPROBE_PATH=/usr/bin/ffprobe

# /models 是权重卷的挂载点：属主必须是 backend 的 uid 10001（写方），本镜像只读挂载。
# 在镜像里就声明属主，是为了让「卷由哪个容器先挂载」不影响它的初始权限。
RUN useradd -r -u 10002 -m worker \
 && mkdir -p /work /tmp /models \
 && chown -R worker /work \
 && chown 10001:10001 /models

USER worker

HEALTHCHECK --interval=15s --timeout=5s --retries=3 --start-period=20s \
  CMD node -e "const fs=require('fs');const s=fs.statSync('/tmp/canvas-worker.heartbeat');process.exit(Date.now()-s.mtimeMs<60000?0:1)"

LABEL com.lingdong.project="lingdong-api" com.lingdong.service="canvas-worker"

ENTRYPOINT ["node", "/app/service.mjs"]
