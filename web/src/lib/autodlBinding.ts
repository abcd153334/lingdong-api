/**
 * AutoDL 绑定的「上游模型名」字段语义（纯函数，ModelDialog / BindingsDialog 共用）。
 *
 * AutoDL 的上游协议里没有 model 概念：绑定里显式填写的 upstream_model 就是
 * ComfyUI workflow ID（单工作流形态）；留空或旧哨兵 autodl-video 走渠道四模式映射。
 * 字符集与后端 `relay/adapters/autodl.go` 的 autodlWorkflowPattern 保持一致。
 */

export const AUTODL_LEGACY_UPSTREAM = "autodl-video";

const AUTODL_WORKFLOW_PATTERN = /^[A-Za-z0-9_-]{1,64}$/;

export function isAutodlAdapter(adapterId: string | null | undefined): boolean {
  return String(adapterId ?? "").trim() === "autodl";
}

export function autodlUpstreamLabel(adapterId: string | null | undefined): string {
  return isAutodlAdapter(adapterId) ? "工作流 ID（上游模型名）" : "上游模型名";
}

export function autodlUpstreamPlaceholder(
  adapterId: string | null | undefined,
  fallback: string,
): string {
  return isAutodlAdapter(adapterId) ? "如 minimax_h3_image_audio_to_video" : fallback;
}

export function autodlUpstreamTip(
  adapterId: string | null | undefined,
  fallback?: string,
): string | undefined {
  return isAutodlAdapter(adapterId)
    ? "填写后该模型走单工作流；留空走渠道四模式映射"
    : fallback;
}

/** 返回就地错误文案；空串/哨兵/非 AutoDL 均合法。 */
export function autodlUpstreamError(
  adapterId: string | null | undefined,
  value: string | null | undefined,
): string | undefined {
  if (!isAutodlAdapter(adapterId)) return undefined;
  const v = String(value ?? "").trim();
  if (!v || v === AUTODL_LEGACY_UPSTREAM) return undefined;
  if (!AUTODL_WORKFLOW_PATTERN.test(v)) {
    return "工作流 ID 只能是 1-64 位字母/数字/下划线/连字符";
  }
  return undefined;
}

/** 旧哨兵值提示：提示运营该值走旧四模式。 */
export function autodlLegacyUpstreamHint(
  adapterId: string | null | undefined,
  value: string | null | undefined,
): string | undefined {
  if (!isAutodlAdapter(adapterId)) return undefined;
  return String(value ?? "").trim() === AUTODL_LEGACY_UPSTREAM
    ? "旧四模式保留值：留空或填写工作流 ID 才会生效"
    : undefined;
}
