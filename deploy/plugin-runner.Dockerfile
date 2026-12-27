# 工具插件 runner（独立容器）
#
# 为什么单独一个镜像：backend 最终镜像是 Alpine + Go 单二进制（没有 Node），
# 而工具插件是 JS 代码；把 Node 塞进 backend 镜像等于让每个 API 请求的进程
# 也持有执行插件代码的能力。
#
# 构建上下文是 `lingdong-api/`（compose 里 context: ..），看不到桌面仓库的
# `packages/`；产物由 `node scripts/build-plugin-runner-service.mjs` 生成并提交到
# `deploy/plugin-runner/{service.mjs,worker.mjs}`，这里只做 COPY。
#
# 隔离：只读根文件系统、只读插件卷、tmpfs /tmp、非 root、无 DB/密钥环境变量、
# 网络只接 runner-net（internal: true，出不了公网）。
FROM node:22-alpine

WORKDIR /app

# 构建上下文是 `lingdong-api/`（compose 里 context: ..），COPY 路径相对上下文根，
# 因此写 `deploy/plugin-runner/...`。
COPY deploy/plugin-runner/service.mjs /app/service.mjs
COPY deploy/plugin-runner/worker.mjs /app/worker.mjs

RUN addgroup -g 10002 -S runner && adduser -u 10002 -S runner -G runner \
 && chown -R 10002:10002 /app
USER 10002:10002

ENV PLUGIN_RUNNER_PORT=8090 \
    PLUGIN_RUNNER_PLUGINS_ROOT=/plugins/canvas-plugins

EXPOSE 8090

HEALTHCHECK --interval=15s --timeout=3s --retries=3 --start-period=5s \
  CMD node -e "fetch('http://127.0.0.1:8090/health').then(r=>{if(!r.ok)process.exit(1)}).catch(()=>process.exit(1))"

LABEL com.lingdong.project="lingdong-api" com.lingdong.service="plugin-runner"

ENTRYPOINT ["node", "/app/service.mjs"]
