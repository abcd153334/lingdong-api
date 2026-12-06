import { useEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { Field } from "@/components/common/Field";
import { Icon } from "@/components/common/Icon";
import { Input } from "@/components/common/Input";
import { MediaLightbox } from "@/components/common/MediaPreview";
import { toastApiError } from "@/lib/apiToast";
import { apiUrl } from "@/lib/apiBase";
import { cn } from "@/lib/utils";

/** 上传上限与后端 `uploads` 的站点媒资口径一致（64MB）。 */
const MAX_BYTES = 64 * 1024 * 1024;

export interface MediaUploadFieldProps {
  label: string;
  /** 字段值：空串 / `http(s)://...` / `asset:<id>`。 */
  value: string;
  kind: "image" | "video";
  /** 应用 slug：把 `asset:<id>` 解析成同源可预览地址。 */
  slug?: string;
  /** 上传成功后由父层缓存的预览地址（同一 asset 不必重复推导）。 */
  previewUrl?: string;
  accept?: string;
  aspect?: "video" | "square" | "wide";
  hint?: string;
  /** 在 `.form-grid` 里占满一行（默认每项占一列）。 */
  span?: boolean;
  disabled?: boolean;
  onChange: (value: string) => void;
  onUpload: (file: File) => Promise<{ asset: string; url: string }>;
}

/**
 * 统一的图片 / 视频媒资字段。
 *
 * 缩略图只用于确认「传的是哪一张」，不承担预览职责：点击缩略图复用
 * `MediaLightbox` 全屏查看大图/播放视频；卡片本身保持紧凑（148px），
 * 避免 12 个图位把表单撑成一面墙。
 */
export function MediaUploadField({
  label,
  value,
  kind,
  slug,
  previewUrl,
  accept,
  aspect = kind === "video" ? "video" : "wide",
  hint,
  span,
  disabled,
  onChange,
  onUpload,
}: MediaUploadFieldProps) {
  const fileRef = useRef<HTMLInputElement | null>(null);
  const [busy, setBusy] = useState(false);
  const [dragOver, setDragOver] = useState(false);
  const [error, setError] = useState("");
  const [linkOpen, setLinkOpen] = useState(false);
  const [linkDraft, setLinkDraft] = useState("");
  const [uploadedUrl, setUploadedUrl] = useState("");
  const [previewOpen, setPreviewOpen] = useState(false);

  // value 变化（还原 / 外部改写）时清掉上传时缓存的地址，避免预览与值脱节。
  useEffect(() => {
    setUploadedUrl("");
    setError("");
    setPreviewOpen(false);
  }, [value]);

  const preview = previewOf(value, slug, previewUrl || uploadedUrl);
  const canPreview =
    /^https?:\/\//i.test(preview) || preview.startsWith("data:") || preview.startsWith("/");

  const pick = () => {
    if (disabled || busy) return;
    fileRef.current?.click();
  };

  const onFile = async (file: File | undefined) => {
    if (!file) return;
    if (file.size > MAX_BYTES) {
      setError("文件超过 64MB 上限");
      return;
    }
    const want = kind === "image" ? "image/" : "video/";
    if (!file.type.startsWith(want)) {
      setError(kind === "image" ? "请选择图片文件" : "请选择视频文件");
      return;
    }
    setError("");
    setBusy(true);
    try {
      const res = await onUpload(file);
      setUploadedUrl(res.url);
      onChange(res.asset);
    } catch (e) {
      toastApiError(e, "上传失败");
      setError("上传失败，请重试");
    } finally {
      setBusy(false);
      if (fileRef.current) fileRef.current.value = "";
    }
  };

  const applyLink = () => {
    const v = linkDraft.trim();
    if (v && !/^https?:\/\//i.test(v)) {
      setError("外链必须以 http:// 或 https:// 开头");
      return;
    }
    setError("");
    onChange(v);
    setLinkOpen(false);
    setLinkDraft("");
  };

  const openLink = () => {
    setLinkDraft(/^https?:\/\//i.test(value) ? value : "");
    setLinkOpen(true);
  };

  return (
    <>
      <Field label={label} hint={error || hint} hintWarn={!!error} span={span}>
        <div className="media-field">
          <div className="media-field__row">
            <div
              className={cn(
                "media-thumb",
                `media-thumb--${aspect}`,
                dragOver && "is-drag",
                busy && "is-busy",
                canPreview && "is-previewable",
              )}
              title={canPreview ? (kind === "video" ? "点击播放预览" : "点击查看大图") : undefined}
              onClick={() => {
                if (canPreview) setPreviewOpen(true);
                else pick();
              }}
              onDragOver={(e) => {
                if (disabled || busy) return;
                e.preventDefault();
                setDragOver(true);
              }}
              onDragLeave={() => setDragOver(false)}
              onDrop={(e) => {
                e.preventDefault();
                setDragOver(false);
                if (disabled || busy) return;
                void onFile(e.dataTransfer.files?.[0]);
              }}
            >
              {canPreview ? (
                kind === "video" ? (
                  <video className="media-thumb__el" src={preview} muted playsInline preload="metadata" />
                ) : (
                  <img className="media-thumb__el" src={preview} alt="" loading="lazy" />
                )
              ) : (
                <button
                  type="button"
                  className="media-thumb__empty"
                  onClick={(e) => {
                    e.stopPropagation();
                    pick();
                  }}
                  disabled={disabled || busy}
                >
                  <Icon name={kind === "video" ? "video" : "image"} size={16} />
                  <span>{kind === "video" ? "上传视频" : "上传图片"}</span>
                </button>
              )}
              {busy ? <div className="media-thumb__busy">上传中…</div> : null}
            </div>

            <div className="media-field__meta">
              {linkOpen ? (
                <div className="media-link">
                  <Input
                    value={linkDraft}
                    placeholder="https://..."
                    onChange={(e) => setLinkDraft(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === "Enter") applyLink();
                    }}
                  />
                  <button type="button" className="btn btn-primary btn-sm" onClick={applyLink}>
                    应用
                  </button>
                  <button type="button" className="btn btn-ghost btn-sm" onClick={() => setLinkOpen(false)}>
                    取消
                  </button>
                </div>
              ) : (
                <>
                  <div className="media-field__acts">
                    <button type="button" className="btn btn-ghost btn-sm" onClick={pick} disabled={disabled || busy}>
                      {value ? "替换" : "上传"}
                    </button>
                    <button
                      type="button"
                      className="btn btn-ghost btn-sm"
                      onClick={openLink}
                      disabled={disabled || busy}
                    >
                      使用外链
                    </button>
                    {value ? (
                      <button
                        type="button"
                        className="btn btn-ghost btn-sm"
                        onClick={() => onChange("")}
                        disabled={disabled || busy}
                      >
                        移除
                      </button>
                    ) : null}
                  </div>
                  {value ? (
                    <span className="media-field__value mono" title={value}>
                      {value}
                    </span>
                  ) : (
                    <span className="small muted">
                      {kind === "video" ? "视频首帧由官网自动截取，无需上传封面" : "未设置"}
                    </span>
                  )}
                </>
              )}
            </div>
          </div>

          <input
            ref={fileRef}
            type="file"
            accept={accept ?? (kind === "image" ? "image/*" : "video/mp4,video/webm")}
            hidden
            onChange={(e) => void onFile(e.target.files?.[0])}
          />
        </div>
      </Field>

      {previewOpen && canPreview
        ? createPortal(
            <MediaLightbox
              items={[{ kind, url: preview }]}
              index={0}
              admin
              onClose={() => setPreviewOpen(false)}
              onIndex={() => {}}
            />,
            document.body,
          )
        : null}
    </>
  );
}

/** 把字段值解析成可直接用于 `<img>` / `<video>` 的地址。 */
function previewOf(value: string, slug: string | undefined, uploadedUrl: string): string {
  // 刚上传完先乐观显示本地缓存地址：父层写回 value 有一帧延迟，空窗会让预览闪一下。
  if (!value) return uploadedUrl;
  if (/^https?:\/\//i.test(value) || value.startsWith("data:")) return value;
  if (uploadedUrl) return uploadedUrl;
  if (slug && value.startsWith("asset:")) {
    const id = value.slice("asset:".length);
    if (id) return apiUrl(`/apps/${slug}/assets/${id}`);
  }
  return "";
}
