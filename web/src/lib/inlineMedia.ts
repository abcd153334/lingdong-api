import { mimeOfDataUrl } from "@/lib/mediaKind";

/** 从原始响应中识别出的内联媒体。 */
export interface InlineMedia {
  /** 可直接放进 <img>/<audio>/<video>/下载链接的 data URL */
  dataUrl: string;
  mime: string;
  /** 解码后的近似字节数 */
  bytes: number;
}

const MAX_ITEMS = 20;
const MAX_DEPTH = 8;
const MEDIA_KEYS = ["url", "image_url", "video_url", "audio_url", "file_url"] as const;
const ROOT_KEYS = ["data", "output", "images", "videos", "artifacts"] as const;

function isMediaMime(mime: string): boolean {
  const m = mime.toLowerCase();
  return m.startsWith("image/") || m.startsWith("audio/") || m.startsWith("video/");
}

function dataUrlOf(v: string, mimeHint?: string): InlineMedia | null {
  if (!/^data:/i.test(v)) return null;
  const mime = mimeOfDataUrl(v) || mimeHint || "";
  if (!isMediaMime(mime)) return null;
  const comma = v.indexOf(",");
  const payload = comma >= 0 ? v.slice(comma + 1) : "";
  const base64 = /;base64,/i.test(v.slice(0, comma + 1)) ? payload.replace(/\s+/g, "") : "";
  return {
    dataUrl: v,
    mime,
    bytes: base64 ? Math.floor((base64.length * 3) / 4) : payload.length,
  };
}

function fromB64(b64: string, mimeHint?: string): InlineMedia | null {
  const clean = b64.replace(/\s+/g, "");
  if (!clean) return null;
  const mime = mimeHint && isMediaMime(mimeHint) ? mimeHint : "image/png";
  return {
    dataUrl: `data:${mime};base64,${clean}`,
    mime,
    bytes: Math.floor((clean.length * 3) / 4),
  };
}

function walkElement(el: unknown, out: InlineMedia[], depth: number): void {
  if (out.length >= MAX_ITEMS || depth > MAX_DEPTH) return;
  if (typeof el === "string") {
    const item = dataUrlOf(el);
    if (item) out.push(item);
    return;
  }
  if (Array.isArray(el)) {
    for (const child of el) walkElement(child, out, depth + 1);
    return;
  }
  if (!el || typeof el !== "object") return;
  const obj = el as Record<string, unknown>;
  const mimeHint = typeof obj.mime_type === "string" ? obj.mime_type : undefined;
  if (typeof obj.b64_json === "string" && obj.b64_json) {
    const item = fromB64(obj.b64_json, mimeHint);
    if (item) out.push(item);
    return;
  }
  for (const key of MEDIA_KEYS) {
    const v = obj[key];
    if (typeof v === "string") {
      const item = dataUrlOf(v, mimeHint);
      if (item) out.push(item);
    } else if (v && typeof v === "object") {
      // OpenAI 的 image_url 可能是 {url: "data:..."}
      walkElement(v, out, depth + 1);
    }
    if (out.length >= MAX_ITEMS) return;
  }
}

/**
 * 从原始响应里提取内联媒体（data:/b64_json）。
 *
 * 只解析已知结果路径，不递归整棵 JSON：提示词、工具参数里也可能出现 data:，
 * 全量扫描会把它们误判成生成结果。解析失败（截断/非 JSON）返回空，
 * 由调用方显示「响应已截断，无法还原内联媒体」而不是猜。
 */
export function extractInlineMedia(raw?: string): InlineMedia[] {
  const text = (raw ?? "").trim();
  if (!text.startsWith("{") && !text.startsWith("[")) return [];
  let root: unknown;
  try {
    root = JSON.parse(text);
  } catch {
    return [];
  }
  const out: InlineMedia[] = [];
  const walkResult = (v: unknown, depth: number): void => {
    if (!v || out.length >= MAX_ITEMS || depth > MAX_DEPTH) return;
    if (Array.isArray(v)) {
      walkElement(v, out, depth + 1);
      return;
    }
    if (typeof v !== "object") return;
    const obj = v as Record<string, unknown>;
    for (const key of ROOT_KEYS) {
      if (key in obj) walkElement(obj[key], out, depth + 1);
    }
    if (obj.result) walkResult(obj.result, depth + 1);
    // 顶层单链接形态：{"url":"data:..."} / {"b64_json":"..."}
    walkElement(obj, out, depth + 1);
  };
  walkResult(root, 0);
  return out.slice(0, MAX_ITEMS);
}
