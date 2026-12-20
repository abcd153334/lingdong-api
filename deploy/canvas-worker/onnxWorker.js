import { createRequire as __cr } from 'node:module'; const require = __cr(import.meta.url);

// apps/canvas-worker/src/jobs/localModel/onnxWorker.ts
import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
import { InferenceSession, Tensor } from "onnxruntime-node";

// packages/shared/dist/canvas/local-models/tensor.js
var localModelTensorBytes = 64 * 1024 * 1024;

// apps/canvas-worker/src/jobs/localModel/onnxWorker.ts
var supportedTypes = /* @__PURE__ */ new Set(["float32", "int32", "int64", "uint8"]);
var loaded;
async function openSession(input) {
  if (input.request.device === "gpu") throw new Error("\u6267\u884C\u8282\u70B9\u53EA\u63D0\u4F9B CPU \u63A8\u7406");
  const key = `${input.modelPath}/${input.sha256}`;
  if (loaded?.key === key) return loaded.value;
  const value = (async () => {
    const model = await readFile(input.modelPath);
    if (createHash("sha256").update(model).digest("hex") !== input.sha256) {
      throw new Error("\u6A21\u578B\u6587\u4EF6\u5DF2\u53D8\u66F4\uFF0C\u8BF7\u91CD\u65B0\u5B89\u88C5\u6B64\u6A21\u578B");
    }
    const session = await InferenceSession.create(model, {
      executionProviders: ["cpu"],
      intraOpNumThreads: 2,
      interOpNumThreads: 1,
      graphOptimizationLevel: "all"
    });
    return { session, provider: "CPU" };
  })();
  loaded = { key, value };
  try {
    return await value;
  } catch (error) {
    if (loaded?.value === value) loaded = void 0;
    throw error;
  }
}
function typedArray(tensor) {
  const bytes = Buffer.from(tensor.data, "base64");
  if (tensor.type === "float32") {
    return new Tensor("float32", new Float32Array(bytes.buffer, bytes.byteOffset, bytes.byteLength / 4), tensor.dims);
  }
  if (tensor.type === "int32") {
    return new Tensor("int32", new Int32Array(bytes.buffer, bytes.byteOffset, bytes.byteLength / 4), tensor.dims);
  }
  if (tensor.type === "int16") {
    return new Tensor("int16", new Int16Array(bytes.buffer, bytes.byteOffset, bytes.byteLength / 2), tensor.dims);
  }
  if (tensor.type === "int64") {
    return new Tensor("int64", new BigInt64Array(bytes.buffer, bytes.byteOffset, bytes.byteLength / 8), tensor.dims);
  }
  return new Tensor("uint8", new Uint8Array(bytes.buffer, bytes.byteOffset, bytes.byteLength), tensor.dims);
}
async function run(input) {
  const { session, provider } = await openSession(input);
  const feeds = {};
  for (const [name, tensor] of Object.entries(input.request.inputs)) feeds[name] = typedArray(tensor);
  const results = await session.run(feeds);
  const selected = input.request.outputs;
  const entries = Object.entries(results).filter(([name]) => !selected?.length || selected.includes(name));
  if (selected?.length && entries.length !== selected.length) throw new Error("\u6A21\u578B\u672A\u8FD4\u56DE\u6240\u9700\u8F93\u51FA");
  const outputs = {};
  let totalBytes = 0;
  for (const [name, tensor] of entries) {
    if (!supportedTypes.has(tensor.type)) throw new Error(`\u6A21\u578B\u8F93\u51FA ${name} \u7684\u5143\u7D20\u7C7B\u578B\u6682\u4E0D\u652F\u6301`);
    const view = tensor.data;
    const bytes = Buffer.from(view.buffer, view.byteOffset, view.byteLength);
    totalBytes += bytes.byteLength;
    if (totalBytes > localModelTensorBytes) throw new Error("\u8F93\u51FA\u5F20\u91CF\u603B\u5927\u5C0F\u8D85\u8FC7 64 MiB");
    outputs[name] = {
      type: tensor.type,
      dims: [...tensor.dims],
      data: bytes.toString("base64")
    };
  }
  return { provider, outputs };
}
function reply(message) {
  process.send?.(message);
}
process.on("message", (input) => {
  void run(input).then(
    (result) => reply({ result }),
    (error) => reply({ error: { message: error instanceof Error ? error.message : String(error) } })
  );
});
process.on("disconnect", () => process.exit(0));
