#!/usr/bin/env node
/**
 * 画布内置技能资产一致性门禁。
 *
 * backend/internal/canvasbuiltin/assets/skills 由 go:embed 打包进后端；
 * deploy/canvas-worker/assets/skills 由 worker 镜像 COPY 进执行节点。
 * 两份必须保持内容一致（只比较 skills/ 子树，不比较后端独有的清单 JSON）。
 */
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, relative, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const ROOT = resolve(here, "..");
const BACKEND = join(ROOT, "backend", "internal", "canvasbuiltin", "assets", "skills");
const WORKER = join(ROOT, "deploy", "canvas-worker", "assets", "skills");

// .gitattributes 规定 *.md 为 LF，但工作树可能存在 CRLF；按语义内容比较，避免行尾误报。
function normalize(text) {
  return text.replace(/\r\n/g, "\n");
}

function listFiles(root) {
  const out = new Map();
  const walk = (dir) => {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const full = join(dir, entry.name);
      if (entry.isDirectory()) {
        walk(full);
        continue;
      }
      if (!entry.isFile()) continue;
      const rel = relative(root, full).split(sep).join("/");
      out.set(rel, normalize(readFileSync(full, "utf8")));
    }
  };
  walk(root);
  return out;
}

const backend = listFiles(BACKEND);
const worker = listFiles(WORKER);
const missing = [];
const extra = [];
const changed = [];

for (const [rel, content] of backend) {
  if (!worker.has(rel)) missing.push(rel);
  else if (worker.get(rel) !== content) changed.push(rel);
}
for (const rel of worker.keys()) {
  if (!backend.has(rel)) extra.push(rel);
}

if (missing.length || extra.length || changed.length) {
  console.error("画布内置技能资产不一致：");
  if (missing.length) console.error("  worker 缺少:\n" + missing.map((f) => "    " + f).join("\n"));
  if (extra.length) console.error("  worker 多出:\n" + extra.map((f) => "    " + f).join("\n"));
  if (changed.length) console.error("  内容不同:\n" + changed.map((f) => "    " + f).join("\n"));
  process.exit(1);
}
console.log(`画布内置技能资产一致（${backend.size} 个文件）`);
