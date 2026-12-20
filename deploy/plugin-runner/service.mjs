// packages/plugin-runner/src/http-server.ts
import { createServer } from "node:http";
import { dirname, isAbsolute, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { Worker } from "node:worker_threads";

// packages/plugin-runner/src/core.ts
function errorMessage(error) {
  return error instanceof Error ? error.message : String(error);
}

// packages/plugin-runner/src/http-server.ts
var MB = 1024 * 1024;
var WORKER_ENV_ALLOWLIST = ["PATH", "NODE_ENV", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR", "TEMP", "TMP"];
function workerEnv(env = process.env) {
  const out = {};
  for (const key of WORKER_ENV_ALLOWLIST) {
    const value = env[key];
    if (typeof value === "string" && value !== "") out[key] = value;
  }
  out.HOME = "/tmp";
  return out;
}
function loadRunnerConfig(env = process.env) {
  const here = dirname(fileURLToPath(import.meta.url));
  return {
    token: (env.PLUGIN_RUNNER_TOKEN ?? "").trim(),
    port: Number(env.PLUGIN_RUNNER_PORT ?? 8090),
    pluginsRoot: resolve(env.PLUGIN_RUNNER_PLUGINS_ROOT ?? "/plugins"),
    workerPath: env.PLUGIN_RUNNER_WORKER ?? join(here, "worker.mjs"),
    callTimeoutMs: Number(env.PLUGIN_RUNNER_TIMEOUT_MS ?? 12e4),
    loadTimeoutMs: Number(env.PLUGIN_RUNNER_LOAD_TIMEOUT_MS ?? 3e4),
    maxOutputBytes: Number(env.PLUGIN_RUNNER_MAX_OUTPUT_BYTES ?? MB),
    maxConcurrency: Math.max(1, Number(env.PLUGIN_RUNNER_MAX_CONCURRENCY ?? 8))
  };
}
var PluginRuntime = class {
  constructor(config, pluginId) {
    this.config = config;
    this.pluginId = pluginId;
  }
  worker = null;
  ready = null;
  pending = /* @__PURE__ */ new Map();
  seq = 0;
  start(entryPath) {
    if (this.ready) return this.ready;
    this.ready = new Promise((resolveReady, rejectReady) => {
      const worker = new Worker(this.config.workerPath, {
        env: workerEnv(),
        resourceLimits: {
          maxOldGenerationSizeMb: 256,
          maxYoungGenerationSizeMb: 64,
          stackSizeMb: 4
        }
      });
      this.worker = worker;
      const loadTimer = setTimeout(() => {
        void worker.terminate();
        rejectReady(new Error("\u5DE5\u5177\u63D2\u4EF6\u52A0\u8F7D\u8D85\u65F6"));
      }, this.config.loadTimeoutMs);
      const settleReady = (fn) => {
        clearTimeout(loadTimer);
        fn();
      };
      worker.on("message", (raw) => {
        const message = raw ?? {};
        if (message.t === "ready") {
          settleReady(
            () => resolveReady(Array.isArray(message.tools) ? message.tools : [])
          );
          return;
        }
        if (message.t === "error" && message.id === "load") {
          settleReady(() => rejectReady(new Error(String(message.error ?? "\u5DE5\u5177\u63D2\u4EF6\u52A0\u8F7D\u5931\u8D25"))));
          return;
        }
        const call = this.pending.get(String(message.id ?? ""));
        if (!call) return;
        this.pending.delete(String(message.id));
        clearTimeout(call.timer);
        if (message.t === "result") call.resolve({ content: message.content, details: message.details });
        else call.reject(new Error(String(message.error ?? "\u5DE5\u5177\u8C03\u7528\u5931\u8D25")));
      });
      const failAll = (error) => {
        if (this.worker !== worker) return;
        settleReady(() => rejectReady(error));
        for (const call of this.pending.values()) {
          clearTimeout(call.timer);
          call.reject(error);
        }
        this.pending.clear();
        this.worker = null;
        this.ready = null;
      };
      worker.on("error", (error) => failAll(new Error(`\u5DE5\u5177\u63D2\u4EF6\u8FDB\u7A0B\u5F02\u5E38\uFF1A${errorMessage(error)}`)));
      worker.on("exit", (code) => failAll(new Error(`\u5DE5\u5177\u63D2\u4EF6\u8FDB\u7A0B\u5DF2\u9000\u51FA\uFF08code=${code}\uFF09`)));
      worker.postMessage({ t: "load", entryPath, cwd: this.config.pluginsRoot, allowNetwork: false });
    });
    return this.ready;
  }
  async load(entryPath) {
    return this.start(entryPath);
  }
  async call(tool, args, timeoutMs) {
    const worker = this.worker;
    if (!worker) throw new Error("\u5DE5\u5177\u63D2\u4EF6\u5C1A\u672A\u52A0\u8F7D");
    const id = `${this.pluginId}:${++this.seq}`;
    const limit = timeoutMs && timeoutMs > 0 ? Math.min(timeoutMs, this.config.callTimeoutMs) : this.config.callTimeoutMs;
    return new Promise((resolveCall, rejectCall) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        void worker.terminate();
        this.worker = null;
        this.ready = null;
        rejectCall(new Error("\u5DE5\u5177\u8C03\u7528\u8D85\u65F6"));
      }, limit);
      this.pending.set(id, { resolve: resolveCall, reject: rejectCall, timer });
      worker.postMessage({ t: "call", id, tool, args });
    });
  }
  dispose() {
    for (const call of this.pending.values()) {
      clearTimeout(call.timer);
      call.reject(new Error("\u5DE5\u5177\u63D2\u4EF6\u5DF2\u5378\u8F7D"));
    }
    this.pending.clear();
    void this.worker?.terminate();
    this.worker = null;
    this.ready = null;
  }
};
var BODY_MAX_BYTES = 2 * MB;
function readJson(req) {
  return new Promise((resolveBody, rejectBody) => {
    let size = 0;
    const chunks = [];
    req.on("data", (chunk) => {
      size += chunk.length;
      if (size > BODY_MAX_BYTES) {
        rejectBody(new Error("\u8BF7\u6C42\u4F53\u8FC7\u5927"));
        req.destroy();
        return;
      }
      chunks.push(chunk);
    });
    req.on("end", () => {
      if (!chunks.length) {
        resolveBody({});
        return;
      }
      try {
        resolveBody(JSON.parse(Buffer.concat(chunks).toString("utf8")));
      } catch {
        rejectBody(new Error("\u8BF7\u6C42\u4F53\u4E0D\u662F\u5408\u6CD5 JSON"));
      }
    });
    req.on("error", rejectBody);
  });
}
function sendJson(res, status, body) {
  const text = JSON.stringify(body);
  res.writeHead(status, { "content-type": "application/json; charset=utf-8" });
  res.end(text);
}
function createRunnerServer(config) {
  const runtimes = /* @__PURE__ */ new Map();
  let active = 0;
  function entryOf(value) {
    const raw = String(value ?? "").trim();
    if (!raw) throw new Error("\u7F3A\u5C11\u5165\u53E3\u8DEF\u5F84");
    const full = resolve(raw);
    const rel = relative(config.pluginsRoot, full);
    if (!rel || rel.startsWith("..") || isAbsolute(rel)) throw new Error("\u5165\u53E3\u8DEF\u5F84\u4E0D\u5728\u63D2\u4EF6\u76EE\u5F55\u5185");
    return full;
  }
  function runtimeOf(pluginId) {
    const existing = runtimes.get(pluginId);
    if (existing) return existing;
    const created = new PluginRuntime(config, pluginId);
    runtimes.set(pluginId, created);
    return created;
  }
  async function handle(req, res) {
    const url = req.url ?? "/";
    if (req.method === "GET" && url === "/health") {
      sendJson(res, 200, { status: "ok" });
      return;
    }
    if (!config.token || req.headers["x-runner-token"] !== config.token) {
      sendJson(res, 401, { error: "\u9274\u6743\u5931\u8D25" });
      return;
    }
    if (req.method === "POST" && url === "/tools/load") {
      const body = await readJson(req);
      const pluginId = String(body.pluginId ?? "").trim();
      if (!pluginId) throw new Error("\u7F3A\u5C11 pluginId");
      const entryPath = entryOf(body.entryPath);
      const tools = await runtimeOf(pluginId).load(entryPath);
      sendJson(res, 200, { tools });
      return;
    }
    if (req.method === "POST" && url === "/tools/call") {
      const body = await readJson(req);
      const pluginId = String(body.pluginId ?? "").trim();
      if (!pluginId) throw new Error("\u7F3A\u5C11 pluginId");
      if (active >= config.maxConcurrency) {
        sendJson(res, 429, { error: "\u5DE5\u5177\u8C03\u7528\u5E76\u53D1\u8D85\u9650" });
        return;
      }
      const entryPath = entryOf(body.entryPath);
      const runtime = runtimeOf(pluginId);
      active += 1;
      try {
        await runtime.load(entryPath);
        const result = await runtime.call(
          String(body.tool ?? ""),
          body.args,
          typeof body.timeoutMs === "number" ? body.timeoutMs : void 0
        );
        if (Buffer.byteLength(JSON.stringify(result)) > config.maxOutputBytes) {
          throw new Error("\u5DE5\u5177\u8F93\u51FA\u8D85\u8FC7\u4E0A\u9650");
        }
        sendJson(res, 200, result);
      } finally {
        active -= 1;
      }
      return;
    }
    if (req.method === "POST" && url === "/tools/dispose") {
      const body = await readJson(req);
      const pluginId = String(body.pluginId ?? "").trim();
      const runtime = runtimes.get(pluginId);
      if (runtime) {
        runtime.dispose();
        runtimes.delete(pluginId);
      }
      sendJson(res, 200, { ok: true });
      return;
    }
    sendJson(res, 404, { error: "\u672A\u77E5\u7AEF\u70B9" });
  }
  const server = createServer((req, res) => {
    void handle(req, res).catch((error) => {
      sendJson(res, 400, { error: errorMessage(error) });
    });
  });
  return {
    server,
    listen(port = config.port) {
      return new Promise((resolveListen, rejectListen) => {
        server.once("error", rejectListen);
        server.listen(port, "0.0.0.0", () => {
          const address = server.address();
          resolveListen(typeof address === "object" && address ? address.port : port);
        });
      });
    },
    async close() {
      for (const runtime of runtimes.values()) runtime.dispose();
      runtimes.clear();
      await new Promise((resolveClose) => server.close(() => resolveClose()));
    }
  };
}
async function main() {
  const config = loadRunnerConfig();
  if (!config.token) {
    console.error("[plugin-runner] \u7F3A\u5C11 PLUGIN_RUNNER_TOKEN\uFF0C\u62D2\u7EDD\u542F\u52A8");
    process.exit(1);
  }
  const runner = createRunnerServer(config);
  const port = await runner.listen();
  console.log(`[plugin-runner] listening on :${port}\uFF08pluginsRoot=${config.pluginsRoot}\uFF09`);
  const stop = () => {
    void runner.close().finally(() => process.exit(0));
  };
  process.on("SIGTERM", stop);
  process.on("SIGINT", stop);
}
if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  void main();
}
export {
  createRunnerServer,
  loadRunnerConfig,
  workerEnv
};
