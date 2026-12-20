# 画布执行节点（助手 / ffmpeg）
#
# 构建上下文是 `lingdong-api/`：产物由桌面仓库
# `node scripts/build-canvas-worker-service.mjs` 生成并提交到 deploy/canvas-worker。
#
# 隔离：非 root、无 DB/加密密钥、插件卷只读、网络只接 backend 与 runner。
FROM node:22-bookworm-slim

WORKDIR /app

# 系统 ffmpeg：ffmpeg 角色直接使用，避免容器内跑静态二进制。
# libgomp1：onnxruntime-node 的原生绑定需要 OpenMP 运行库（本地模型推理池用）。
RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg ca-certificates tzdata libgomp1 \
 && rm -rf /var/lib/apt/lists/*

COPY deploy/canvas-worker/package.json ./package.json
# pi SDK/pdfjs 有动态 require/资源路径，保持外置；其余已内联进 service.mjs。
RUN npm install --omit=dev --ignore-scripts --no-audit --no-fund \
 && npm cache clean --force

COPY deploy/canvas-worker/service.mjs ./service.mjs
# 本地模型推理子进程：主进程按同目录 fork，onnxruntime-node 保持外置（随 npm install 进镜像）。
COPY deploy/canvas-worker/onnxWorker.js ./onnxWorker.js
COPY deploy/canvas-worker/assets ./assets

# Kiln 运行时：独立目录，只在领 kiln 作业的实例里使用。
# 桥文件与 node_modules 由构建脚本从桌面资源同步过来，版本与哈希必须一致。
COPY deploy/canvas-worker/kiln/package.json ./kiln/package.json
COPY deploy/canvas-worker/kiln/package-lock.json ./kiln/package-lock.json
COPY deploy/canvas-worker/kiln/evaluatorBridge.mjs ./kiln/evaluatorBridge.mjs
RUN cd /app/kiln && npm ci --omit=dev --ignore-scripts --no-audit --no-fund \
 && npm cache clean --force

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

ENTRYPOINT ["node", "/app/service.mjs"]
