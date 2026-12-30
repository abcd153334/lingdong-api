import { fileURLToPath, URL } from "node:url";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";

import { defineConfig } from "vitest/config";

// dev 代理指向的后端。两种本地开发方式端口不同：
//   · `go run ./cmd/server`（原生）→ 8080
//   · `bash deploy/ld.sh up`（容器）→ 宿主 8088（APP_PORT）
// 想连容器里的后端就 `LD_DEV_API=http://127.0.0.1:8088 pnpm dev`。
// 不把默认值改成 8088：那会让「不启容器、直接跑后端」的日常开发全部 502。
const devApi = process.env.LD_DEV_API ?? "http://127.0.0.1:8080";

// 构建期版本号。镜像构建时由 Dockerfile 把 ARG VERSION 传成 LD_VERSION；
// 本地 `pnpm build/dev` 没有它，落回 "dev"（此时前端不做"版本不一致→自动刷新"，
// 因为本地后端和前端本来就不同步）。
const appVersion = process.env.LD_VERSION ?? "dev";

export default defineConfig({
  plugins: [react(), tailwindcss()],
  define: {
    __APP_VERSION__: JSON.stringify(appVersion),
  },
  resolve: {
    alias: {
      "@": fileURLToPath(new URL("./src", import.meta.url)),
    },
  },
  build: {
    rollupOptions: {
      output: {
        // 只拆稳定的大依赖：页面级 chunk 由路由懒加载负责。
        // qrcode 已在 PayQRCode 里动态 import，不再单独分块。
        manualChunks(id) {
          const p = id.replace(/\\/g, "/");
          if (/node_modules\/(react|react-dom|scheduler)\//.test(p)) return "react-vendor";
          if (p.includes("node_modules/@tanstack/")) return "tanstack";
          if (p.includes("node_modules/recharts/") || p.includes("node_modules/d3-")) return "charts";
          return undefined;
        },
      },
    },
  },
  test: {
    // vitest 只跑 src 下的单测；e2e/ 由 Playwright 负责。
    include: ["src/**/*.{test,spec}.{ts,tsx}"],
    environment: "jsdom",
    setupFiles: ["./src/test/setup.ts"],
    // 93 个 jsdom 文件并行时，懒加载路由偶发超过默认 1s 异步等待/5s 用例超时；
    // 限制 4 个 worker 并放宽单测超时，不改任何断言（重型路由页冷启动可接近 15s）。
    maxWorkers: 4,
    testTimeout: 30000,
  },
  server: {
    // 固定 127.0.0.1:5178：避开 ::1 上他项目 dev server 与 Docker 端口转发对 5173 的占用；
    // strictPort 保证端口被占时直接报错，不会静默换端口导致 e2e 命中错误服务。
    host: "127.0.0.1",
    port: 5178,
    strictPort: true,
    proxy: {
      "/api": {
        target: devApi,
        changeOrigin: true,
      },
      // /v1：API 文档页运行台（lib/apiDocs/client.ts 在 DEV 强制同源）直连后端网关
      "/v1": {
        target: devApi,
        changeOrigin: true,
      },
      // /f：上传文件的公网直链（`{api_base_url}/f/{id}/{name}`）。
      //
      // 必须转发到后端：图像编辑（/v1/images/edits）把 multipart 文件转成直链交给上游，
      // 上游会**从公网回取这个地址**。不转发时请求会落到前端拿到 index.html，
      // 上游解析失败只会回「任务失败（未返回原因）」——完全无法归因。
      // 用正则锚定 `/f/`，不能用前缀 "/f"：
      // 前缀匹配会把前端的 `/files` 页面也转给后端（实测整页返回 404 JSON），
      // 而这个"页面打不开"的表现完全不会指向代理配置。
      "^/f/": {
        target: devApi,
        changeOrigin: true,
      },
    },
  },
});
