#!/usr/bin/env node
// 构建期镜像源探测（apt / npm）：并发探测候选源，校验内容特征后按耗时排序输出。
//
// 用法: node mirror-probe.mjs <apt|npm> [override]
//   override 非空时追加为首选（仍会探测，不可用自动忽略），其余候选始终保留兜底。
// stdout: 每行一个可用源（首行最优）；stderr: 诊断日志；无可用源时退出码 1。
const TIMEOUT_MS = 4000;

const DEFAULTS = {
  apt: [
    'http://deb.debian.org',
    'http://mirrors.tuna.tsinghua.edu.cn',
    'http://mirrors.ustc.edu.cn',
    'http://mirrors.huaweicloud.com',
    'http://mirrors.aliyun.com',
  ],
  npm: [
    'https://registry.npmjs.org',
    'https://registry.npmmirror.com',
    'https://mirrors.cloud.tencent.com/npm',
    'https://mirrors.huaweicloud.com/repository/npm',
  ],
};

const normalize = (s) => String(s || '').trim().replace(/\/+$/, '');

async function probe(kind, base) {
  const url = kind === 'apt' ? `${base}/debian/dists/bookworm/InRelease` : `${base}/-/ping`;
  const headers = { 'user-agent': kind === 'apt' ? 'Debian APT-HTTP/1.3' : 'npm' };
  const started = Date.now();
  const res = await fetch(url, { signal: AbortSignal.timeout(TIMEOUT_MS), headers, redirect: 'follow' });
  const body = await res.text();
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  if (kind === 'apt') {
    if (!body.startsWith('-----BEGIN PGP SIGNED MESSAGE-----')) throw new Error('InRelease 内容不符');
  } else {
    JSON.parse(body); // 只接受合法 JSON（/-/ping 返回 {}）
  }
  return Date.now() - started;
}

const kind = process.argv[2];
const override = normalize(process.argv[3]);
const defaults = DEFAULTS[kind];
if (!defaults) {
  console.error(`[mirror] 用法: node mirror-probe.mjs <apt|npm> [override]（未知类型: ${kind || '<空>'}）`);
  process.exit(2);
}

const candidates = [...new Set([...(override ? [override] : []), ...defaults.map(normalize)])];
const results = await Promise.all(
  candidates.map(async (url, idx) => {
    try {
      const ms = await probe(kind, url);
      console.error(`[mirror] ${kind}: ${url} 可用 ${ms}ms`);
      return { url, ms, ok: true, idx };
    } catch (err) {
      const reason = err && err.name === 'TimeoutError' ? '超时' : (err && err.message) || String(err);
      console.error(`[mirror] ${kind}: ${url} 失败（${reason}）`);
      return { url, ms: Infinity, ok: false, idx };
    }
  })
);

const valid = results
  .filter((r) => r.ok)
  .sort((a, b) => {
    // 显式覆盖值只要可用就保持首选；其余按探测耗时排序。
    const pa = override && a.url === override ? 0 : 1;
    const pb = override && b.url === override ? 0 : 1;
    return pa - pb || a.ms - b.ms || a.idx - b.idx;
  });

if (valid.length === 0) {
  console.error(`[mirror] ${kind}: 所有候选源均不可用（尝试 ${candidates.length} 个）`);
  process.exit(1);
}
process.stdout.write(valid.map((v) => v.url).join('\n') + '\n');
