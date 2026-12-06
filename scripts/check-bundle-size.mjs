// 前端主入口体积门禁（full 模式在 pnpm build 之后执行）。
//
// 读 web/dist/index.html 的 <script src>，不写死 hash；主入口超过 600 KB（minified）
// 直接失败，防止路由懒加载/拆包被后续改动抵消。目标值 500 KB 仅用于报告提示。
import fs from "node:fs";
import path from "node:path";
import zlib from "node:zlib";
import { fileURLToPath } from "node:url";

// 相对脚本自身定位仓库根：从 web/ 或仓库根调用都能找到同一份 dist。
const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const dist = path.join(root, "web/dist");
const htmlPath = path.join(dist, "index.html");
const limit = 600 * 1024;
const target = 500 * 1024;

if (!fs.existsSync(htmlPath)) {
  console.error(`FAIL 找不到 ${htmlPath}（先执行 pnpm build）`);
  process.exit(1);
}
const html = fs.readFileSync(htmlPath, "utf8");
const m = html.match(/<script[^>]*\bsrc="([^"]+\.js)"[^>]*>/i);
if (!m) {
  console.error("FAIL dist/index.html 里找不到主入口 <script src>");
  process.exit(1);
}
const rel = m[1].replace(/^\//, "");
const file = path.join(dist, rel);
if (!fs.existsSync(file)) {
  console.error(`FAIL 主入口文件不存在：${file}`);
  process.exit(1);
}
const bytes = fs.statSync(file).size;
const gzip = zlib.gzipSync(fs.readFileSync(file)).length;
const kb = (n) => `${(n / 1024).toFixed(2)} KB`;

console.log(`主入口：${rel}`);
console.log(`  minified=${kb(bytes)}  gzip=${kb(gzip)}`);
if (bytes > limit) {
  console.error(`FAIL 主入口超过硬上限 ${kb(limit)}（目标 ${kb(target)}）`);
  process.exit(1);
}
if (bytes > target) {
  console.log(`WARN 主入口超过目标 ${kb(target)}，但仍低于硬上限 ${kb(limit)}`);
}
console.log(`PASS 主入口体积在门禁内（硬上限 ${kb(limit)}，目标 ${kb(target)}）`);
