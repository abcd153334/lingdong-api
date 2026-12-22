import { useRef, useState } from "react";

import { EntityIcon } from "@/components/common/EntityIcon";
import { Field } from "@/components/common/Field";
import { Icon } from "@/components/common/Icon";
import { Input } from "@/components/common/Input";
import { Textarea } from "@/components/common/Textarea";
import { formatSize } from "./format";
import { useUploadContentIconMutation } from "./plugins-api";
import { errorText, KIND_LABEL } from "./plugins-meta";
import type { ContentIconAsset, ContentPackageAsset } from "./plugins-types";

/**
 * 插件图标上传：一块可点的图标砖（沿用 .ipick 视觉），点击直接选择图片。
 *
 * 与通用 IconPicker 的边界：IconPicker 提交平台图标令牌（builtin:/upload:），
 * 插件图标是应用媒资（usage=icon 上传后拿 media_id），不是同一资源域。
 */
export function PluginIconUpload({
  appId,
  name,
  url,
  disabled,
  onChange,
}: {
  appId: number;
  name: string;
  url: string;
  disabled?: boolean;
  onChange: (icon: ContentIconAsset | null) => void;
}) {
  const upload = useUploadContentIconMutation();
  const fileRef = useRef<HTMLInputElement | null>(null);
  const [error, setError] = useState("");
  const busy = upload.isPending;

  async function pick(file: File | undefined): Promise<void> {
    if (!file) return;
    setError("");
    try {
      onChange(await upload.mutateAsync({ appId, file }));
    } catch (err) {
      setError(errorText(err, "图标上传失败"));
    } finally {
      // 同一文件二次选择也要能触发 change
      if (fileRef.current) fileRef.current.value = "";
    }
  }

  return (
    <div className="plugin-icon-pick">
      <button
        type="button"
        className="ipick ipick--lg"
        aria-label={url ? "更换插件图标" : "上传插件图标"}
        title="点击上传或替换图标"
        disabled={disabled || busy}
        onClick={() => fileRef.current?.click()}
      >
        <EntityIcon url={url} name={name} size="lg" />
        <span className="ipick-badge" aria-hidden="true">
          <Icon name={url ? "edit" : "plus"} size={9} />
        </span>
      </button>
      {busy ? <span className="small muted">上传中…</span> : null}
      {!busy && url ? (
        <button
          type="button"
          className="btn btn-ghost btn-sm"
          disabled={disabled}
          onClick={() => onChange(null)}
        >
          移除图标
        </button>
      ) : null}
      {error ? <span className="hint warn">{error}</span> : null}
      <input
        ref={fileRef}
        type="file"
        accept=".png,.jpg,.jpeg,.webp,.gif"
        hidden
        onChange={(event) => void pick(event.target.files?.[0])}
      />
    </div>
  );
}

/** 插件包选择：实体按钮 + 隐藏 input；两个弹窗共用，避免出现第二套上传控件。 */
export function PluginPackagePicker({
  asset,
  busy,
  onPick,
  onClear,
}: {
  asset: ContentPackageAsset | null;
  busy?: boolean;
  onPick: (file: File) => void;
  onClear: () => void;
}) {
  const fileRef = useRef<HTMLInputElement | null>(null);

  function pick(file: File | undefined): void {
    if (!file) return;
    onPick(file);
    // 同一文件二次选择（上传失败后重试）必须能再次触发 change
    if (fileRef.current) fileRef.current.value = "";
  }

  return (
    <div className="plugin-upload">
      {asset ? (
        <>
          <span className="plugin-upload__file mono" title={asset.file_name}>
            {asset.file_name} · {formatSize(asset.size)} · sha256 {asset.sha256.slice(0, 8)}
          </span>
          <button
            type="button"
            className="btn btn-ghost btn-sm"
            disabled={busy}
            onClick={() => fileRef.current?.click()}
          >
            <Icon name="upload" size={14} /> 重新选择
          </button>
          <button type="button" className="btn btn-ghost btn-sm" disabled={busy} onClick={onClear}>
            移除所选包
          </button>
          {busy ? <span className="small muted">解析中…</span> : null}
        </>
      ) : (
        <button
          type="button"
          className="btn btn-primary"
          disabled={busy}
          onClick={() => fileRef.current?.click()}
        >
          <Icon name="upload" size={14} /> {busy ? "解析中…" : "选择插件包"}
        </button>
      )}
      <input
        ref={fileRef}
        type="file"
        accept=".zip"
        hidden
        onChange={(event) => pick(event.target.files?.[0])}
      />
    </div>
  );
}

/** 上传后只读的包内清单（新建弹窗用；版本单独作为可编辑字段）。 */
export function PluginDetectedSummary({ asset }: { asset: ContentPackageAsset }) {
  return (
    <>
      <Field label="类型">
        <Input value={KIND_LABEL[asset.detected.kind]} disabled />
      </Field>
      <Field label="标识">
        <Input value={asset.detected.slug} disabled className="mono" />
      </Field>
      <Field label="名称">
        <Input value={asset.detected.display_name} disabled />
      </Field>
      <Field label="作者">
        <Input value={asset.detected.author || "—"} disabled />
      </Field>
      <Field label="描述" span>
        <Textarea rows={3} value={asset.detected.description || "—"} disabled />
      </Field>
      {asset.detected.kind === "agent" ? (
        <Field label="依赖技能" span>
          <Textarea
            rows={Math.min(6, 1 + (asset.detected.dependencies?.length ?? 0))}
            value={
              asset.detected.dependencies?.length
                ? asset.detected.dependencies
                    .map(
                      (dep) =>
                        `${dep.slug} · ${
                          dep.kind === "builtin"
                            ? "内置引用"
                            : dep.kind === "bundled"
                              ? "随包携带"
                              : "外部（需已发布或目标端已装）"
                        }`,
                    )
                    .join("\n")
                : "无依赖技能"
            }
            disabled
          />
        </Field>
      ) : null}
    </>
  );
}
