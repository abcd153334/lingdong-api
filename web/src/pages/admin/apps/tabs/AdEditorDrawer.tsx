import { useRef, useState } from "react";

import { Drawer } from "@/components/common/Drawer";
import { Field } from "@/components/common/Field";
import { Input } from "@/components/common/Input";
import { Select } from "@/components/common/Select";
import { SwitchRow } from "@/components/common/SwitchRow";
import { toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import {
  useCreateAppAdMutation,
  useUpdateAppAdMutation,
  useUploadAdImageMutation,
} from "@/lib/api";
import type {
  AdminAppAd,
  AdminHomeAdLinkType,
  AdminHomeAdOpenMode,
  AdminHomeAdPlatform,
  AdminHomeAdSlot,
  AppAdPayload,
  AppAdUpdatePayload,
} from "@/types";
import { adSlotOptions } from "../ad-meta";
import { hasError, runeLen, validateAd, type AdForm, type FormErrors } from "../validation";

const SLOT_OPTIONS = adSlotOptions();

function draftOf(row: AdminAppAd | null, defaultSlot: AdminHomeAdSlot): AdForm {
  return {
    slot: row?.slot ?? defaultSlot,
    title: row?.title ?? "",
    imageIcon: row?.image_icon ?? "",
    imageUrl: row?.image_url ?? "",
    imageWidth: row?.image_width ?? 0,
    imageHeight: row?.image_height ?? 0,
    linkType: row?.link_type ?? "none",
    linkUrl: row?.link_url ?? "",
    openMode: row?.open_mode ?? "new",
    platforms: row?.platforms ?? "all",
    sortOrder: String(row?.sort_order ?? 0),
    enabled: row?.enabled ?? true,
  };
}

function readImageSize(url: string): Promise<{ width: number; height: number }> {
  return new Promise((resolve) => {
    const img = new Image();
    img.onload = () => resolve({ width: img.naturalWidth || 0, height: img.naturalHeight || 0 });
    img.onerror = () => resolve({ width: 0, height: 0 });
    img.src = url;
  });
}

export function AdEditorDrawer({
  appId,
  open,
  session,
  row,
  defaultSlot,
  onClose,
  onCreated,
}: {
  appId: number;
  open: boolean;
  /** 每次打开新的编辑会话都会递增；表单按它重建，不依赖 wasOpen 边沿检测。 */
  session: number;
  row: AdminAppAd | null;
  /** 新建时的默认广告位（继承当前筛选；无筛选为顶部通栏）。 */
  defaultSlot: AdminHomeAdSlot;
  onClose: () => void;
  onCreated?: () => void;
}) {
  return (
    <Drawer open={open} onClose={onClose} portal title={row ? "编辑广告" : "新建广告"}>
      <AdFormPanel
        key={session}
        appId={appId}
        row={row}
        defaultSlot={defaultSlot}
        onClose={onClose}
        onCreated={onCreated}
      />
    </Drawer>
  );
}

function AdFormPanel({
  appId,
  row,
  defaultSlot,
  onClose,
  onCreated,
}: {
  appId: number;
  row: AdminAppAd | null;
  defaultSlot: AdminHomeAdSlot;
  onClose: () => void;
  onCreated?: () => void;
}) {
  const [form, setForm] = useState<AdForm>(() => draftOf(row, defaultSlot));
  const [errors, setErrors] = useState<FormErrors>({});
  const create = useCreateAppAdMutation();
  const update = useUpdateAppAdMutation();
  const uploadImage = useUploadAdImageMutation();
  const fileRef = useRef<HTMLInputElement>(null);
  const busy = create.isPending || update.isPending || uploadImage.isPending;

  const set = <K extends keyof AdForm>(k: K, v: AdForm[K]) =>
    setForm((prev) => ({ ...prev, [k]: v }));

  const pickImage = async (file: File | null) => {
    if (!file) return;
    try {
      const res = await uploadImage.mutateAsync(file);
      const size = await readImageSize(res.url);
      setForm((prev) => ({
        ...prev,
        imageIcon: res.icon,
        imageUrl: res.url,
        imageWidth: size.width,
        imageHeight: size.height,
      }));
      setErrors((prev) => ({ ...prev, imageIcon: "" }));
    } catch (err) {
      toastApiError(err, "图片上传失败");
    }
  };

  const togglePlatform = (kind: "web" | "desktop", checked: boolean) => {
    const current = form.platforms;
    const web = current === "all" || current === "web";
    const desktop = current === "all" || current === "desktop";
    const nextWeb = kind === "web" ? checked : web;
    const nextDesktop = kind === "desktop" ? checked : desktop;
    set("platforms", nextWeb && nextDesktop ? "all" : nextWeb ? "web" : nextDesktop ? "desktop" : "");
  };

  const submit = () => {
    const e = validateAd(form);
    setErrors(e);
    if (hasError(e)) return;
    const base = {
      slot: form.slot,
      title: form.title.trim(),
      image_icon: form.imageIcon.trim(),
      image_width: form.imageWidth,
      image_height: form.imageHeight,
      link_type: form.linkType,
      link_url: form.linkType === "none" ? "" : form.linkUrl.trim(),
      open_mode: form.linkType === "none" ? ("new" as const) : form.openMode,
      platforms: form.platforms as AdminHomeAdPlatform,
      sort_order: Number(form.sortOrder),
    };
    const onError = (err: unknown) => toastApiError(err, "保存失败");
    if (row) {
      const payload: AppAdUpdatePayload = base;
      update.mutate(
        { id: appId, aid: row.id, payload },
        {
          onSuccess: () => {
            toastOk("广告已保存");
            onClose();
          },
          onError,
        },
      );
      return;
    }
    const payload: AppAdPayload = { ...base, enabled: form.enabled };
    create.mutate(
      { id: appId, payload },
      {
        onSuccess: () => {
          toastOk("广告已创建");
          onCreated?.();
          onClose();
        },
        onError,
      },
    );
  };

  const hasLink = form.linkType !== "none";
  const webChecked = form.platforms === "all" || form.platforms === "web";
  const desktopChecked = form.platforms === "all" || form.platforms === "desktop";

  return (
    <div className="tab-panel">
      <Field label="广告位" htmlFor="ad-slot">
        <Select
          id="ad-slot"
          value={form.slot}
          onChange={(e) => set("slot", e.target.value as AdminHomeAdSlot)}
          items={SLOT_OPTIONS}
        />
      </Field>

      <Field
        label="标题"
        req
        htmlFor="ad-title"
        labelExtra={<span className="small muted">{runeLen(form.title)}/100</span>}
        hint={errors.title}
        hintWarn={!!errors.title}
      >
        <Input
          id="ad-title"
          value={form.title}
          onChange={(e) => set("title", e.target.value)}
          placeholder="例如：双十一创作活动"
        />
      </Field>

      <Field label="广告图片" req hint={errors.imageIcon} hintWarn={!!errors.imageIcon}>
        <div className="ad-upload-row">
          <input
            ref={fileRef}
            type="file"
            accept="image/png,image/jpeg,image/webp"
            hidden
            onChange={(e) => {
              const file = e.target.files?.[0] ?? null;
              e.target.value = "";
              void pickImage(file);
            }}
          />
          <button
            type="button"
            className="btn btn-ghost btn-sm"
            disabled={uploadImage.isPending}
            onClick={() => fileRef.current?.click()}
          >
            {uploadImage.isPending ? "上传中…" : form.imageIcon ? "更换图片" : "上传图片"}
          </button>
          {form.imageUrl ? <img src={form.imageUrl} alt="" className="ad-upload-preview" /> : null}
          {form.imageWidth > 0 && form.imageHeight > 0 ? (
            <span className="small muted">
              {form.imageWidth} × {form.imageHeight}px
            </span>
          ) : null}
        </div>
      </Field>

      <Field label="目标平台" req hint={errors.platforms} hintWarn={!!errors.platforms}>
        <div className="ad-platform-row">
          <label className="ad-platform-check">
            <input type="checkbox" checked={webChecked} onChange={(e) => togglePlatform("web", e.target.checked)} />
            Web 端
          </label>
          <label className="ad-platform-check">
            <input
              type="checkbox"
              checked={desktopChecked}
              onChange={(e) => togglePlatform("desktop", e.target.checked)}
            />
            桌面端
          </label>
        </div>
      </Field>

      <Field label="链接类型" htmlFor="ad-link-type">
        <Select
          id="ad-link-type"
          value={form.linkType}
          onChange={(e) => {
            const next = e.target.value as AdminHomeAdLinkType;
            setForm((prev) => ({
              ...prev,
              linkType: next,
              linkUrl: next === "none" ? "" : prev.linkUrl,
              openMode: next === "none" ? "new" : prev.openMode,
            }));
          }}
          items={[
            ["none", "不跳转（仅展示图片）"],
            ["external", "外部链接（http/https）"],
            ["internal", "站内链接"],
          ]}
        />
      </Field>

      {hasLink ? (
        <Field
          label={form.linkType === "external" ? "外部链接地址" : "站内链接地址"}
          req={hasLink}
          htmlFor="ad-link-url"
          hint={errors.linkUrl}
          hintWarn={!!errors.linkUrl}
        >
          <Input
            id="ad-link-url"
            value={form.linkUrl}
            onChange={(e) => set("linkUrl", e.target.value)}
            placeholder={form.linkType === "external" ? "https://example.com/activity" : "/inspiration"}
          />
        </Field>
      ) : null}

      {hasLink ? (
        <Field label="打开方式" htmlFor="ad-open-mode">
          <Select
            id="ad-open-mode"
            value={form.openMode}
            onChange={(e) => set("openMode", e.target.value as AdminHomeAdOpenMode)}
            items={[
              ["new", "新窗口打开"],
              ["same", "当前窗口打开"],
            ]}
          />
        </Field>
      ) : null}

      <Field label="排序" htmlFor="ad-sort" hint={errors.sortOrder} hintWarn={!!errors.sortOrder}>
        <Input
          id="ad-sort"
          type="number"
          value={form.sortOrder}
          onChange={(e) => set("sortOrder", e.target.value)}
        />
      </Field>

      {row ? (
        <Field label="状态">
          <div className="small muted">{row.enabled ? "已启用" : "已停用"}</div>
        </Field>
      ) : (
        <Field label="状态">
          <SwitchRow
            label=""
            ariaLabel="启用该广告"
            checked={form.enabled}
            onChange={(v) => set("enabled", v)}
          />
        </Field>
      )}

      <div className="form-actions">
        <button type="button" className="btn btn-text" onClick={onClose}>
          取消
        </button>
        <button type="button" className="btn btn-primary" disabled={busy} onClick={submit}>
          {busy ? "保存中…" : "保存"}
        </button>
      </div>
    </div>
  );
}
