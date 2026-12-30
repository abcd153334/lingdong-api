// packages/plugin-runner/src/worker.ts
import { parentPort } from "node:worker_threads";

// packages/plugin-runner/src/core.ts
import { pathToFileURL } from "node:url";
var NETWORK_DENIED_MESSAGE = "\u5DE5\u5177\u63D2\u4EF6\u7981\u6B62\u8054\u7F51\uFF1A\u5F53\u524D\u8FD0\u884C\u73AF\u5883\u672A\u5F00\u653E fetch";
function createGuardedFetch(allowNetwork) {
  if (allowNetwork) {
    return (input, init) => globalThis.fetch(input, init);
  }
  return () => Promise.reject(new Error(NETWORK_DENIED_MESSAGE));
}
async function loadTools(options) {
  const fileUrl = pathToFileURL(options.entryPath).href.replace(
    /(?:%[89A-Fa-f][0-9A-Fa-f])+/g,
    (seq) => decodeURIComponent(seq)
  );
  const url = `${fileUrl}?v=${Date.now()}`;
  const module = await import(url);
  const plugin = module.default ?? module;
  if (typeof plugin.createTools !== "function") throw new Error("\u5DE5\u5177\u63D2\u4EF6\u672A\u5BFC\u51FA createTools");
  const list = await plugin.createTools({
    config: options.config ?? {},
    cwd: options.cwd ?? "",
    log: options.log ?? ((...args) => console.log("[tool]", ...args)),
    fetch: createGuardedFetch(options.allowNetwork === true)
  });
  const tools = /* @__PURE__ */ new Map();
  for (const tool of Array.isArray(list) ? list : []) {
    if (!tool?.name || typeof tool.execute !== "function") continue;
    tools.set(tool.name, tool);
  }
  return {
    tools,
    list: [...tools.values()].map((tool) => ({
      name: tool.name,
      description: tool.description ?? "",
      parameters: tool.parameters ?? { type: "object", properties: {} }
    }))
  };
}
async function invokeTool(tool, id, args, signal) {
  if (typeof tool.execute !== "function") throw new Error(`\u5DE5\u5177\u4E0D\u53EF\u6267\u884C\uFF1A${tool.name}`);
  const result = await tool.execute(id, args, signal);
  return {
    content: result?.content ?? null,
    details: result?.details ?? null
  };
}
function errorMessage(error) {
  return error instanceof Error ? error.message : String(error);
}

// packages/plugin-runner/src/worker.ts
var loaded = null;
var controllers = /* @__PURE__ */ new Map();
function post(message) {
  parentPort?.postMessage(message);
}
parentPort?.on("message", (raw) => {
  const message = raw ?? {};
  const type = message.t;
  if (type === "load") {
    void loadTools({
      entryPath: String(message.entryPath ?? ""),
      cwd: String(message.cwd ?? ""),
      config: message.config ?? {},
      allowNetwork: message.allowNetwork === true
    }).then((result) => {
      loaded = result;
      post({ t: "ready", tools: result.list });
    }).catch((error) => post({ t: "error", id: "load", error: errorMessage(error) }));
    return;
  }
  if (type === "call") {
    const id = String(message.id ?? "");
    const tool = loaded?.tools.get(String(message.tool ?? ""));
    if (!tool) {
      post({ t: "error", id, error: `\u5DE5\u5177\u4E0D\u5B58\u5728\uFF1A${String(message.tool ?? "")}` });
      return;
    }
    const controller = new AbortController();
    controllers.set(id, controller);
    void invokeTool(tool, id, message.args, controller.signal).then((result) => post({ t: "result", id, content: result.content, details: result.details })).catch((error) => post({ t: "error", id, error: errorMessage(error) })).finally(() => controllers.delete(id));
    return;
  }
  if (type === "cancel") {
    controllers.get(String(message.id ?? ""))?.abort(new Error("\u5DE5\u5177\u8C03\u7528\u5DF2\u53D6\u6D88"));
  }
});
