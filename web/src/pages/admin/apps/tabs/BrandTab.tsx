import { useEffect, useRef, useState } from "react";

import { EmptyState } from "@/components/common/EmptyState";
import { Field } from "@/components/common/Field";
import { IconPicker } from "@/components/common/IconPicker";
import { Input } from "@/components/common/Input";
import { Textarea } from "@/components/common/Textarea";
import { toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import {
  useAdminAppBrandQuery,
  useSaveAppBrandMutation,
  useUploadBrandQrMutation,
} from "@/lib/api";
import type { AdminAppBrand, AdminAppItem, BrandDocKey } from "@/types";
import {
  BRAND_DOC_META,
  brandFormOf,
  hasError,
  isBrandDirty,
  runeLen,
  validateBrand,
  type BrandForm,
  type FormErrors,
} from "../validation";
import { BrandDocEditorDrawer } from "./BrandDocEditorDrawer";

/**
 * 品牌信息（终端可见）。
 *
 * 先说清边界：这里填的东西会通过公开接口下发给终端应用，**不含任何经营数据**。
 * 顶部那条提示是刻意留的 —— 运营改之前必须知道"这是对外展示"。
 */
export function BrandTab({
  app,
  onDirtyChange,
}: {
  app: AdminAppItem;
  /** 上报「有未保存修改」，用于页签圆点；切页签不再卸载本面板（见 PageTabs.keepMounted）。 */
  onDirtyChange?: (dirty: boolean) => void;
}) {
  // 只拉品牌 10 个字段（1 条 SQL）：不再为回填表单去等一次近 7 日聚合。
  const q = useAdminAppBrandQuery(app.id);
  if (q.isPending) return <EmptyState variant="loading" title="加载中…" />;
  if (q.isError || !q.data) return <EmptyState variant="error" title="品牌信息加载失败" />;

  // 数据就绪后再挂载表单：useState 的初值只取一次，先挂载会拿到空值。
  return (
    <BrandForm key={app.id} app={app} initial={q.data} onDirtyChange={onDirtyChange} />
  );
}

function BrandForm({
  app,
  initial,
  onDirtyChange,
}: {
  app: AdminAppItem;
  initial: AdminAppBrand;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const [form, setForm] = useState<BrandForm>(() => brandFormOf(initial));
  const [preview, setPreview] = useState(initial.logo_url);
  const [qrPreview, setQrPreview] = useState(initial.wechat_qr_url ?? "");
  const [errors, setErrors] = useState<FormErrors>({});
  const [editingDoc, setEditingDoc] = useState<BrandDocKey | null>(null);
  const save = useSaveAppBrandMutation();
  const uploadQr = useUploadBrandQrMutation();
  const qrFileRef = useRef<HTMLInputElement>(null);

  // 只在"脏/净"翻转时通知父级：父组件传下来的回调每次 render 都是新函数，
  // 不加这层守卫会变成 effect → setState → render → effect 的空转。
  const dirty = isBrandDirty(form, initial);
  const reported = useRef(dirty);
  useEffect(() => {
    if (reported.current === dirty) return;
    reported.current = dirty;
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);

  const set = <K extends keyof BrandForm>(k: K, v: BrandForm[K]) =>
    setForm((prev) => ({ ...prev, [k]: v }));

  const submit = () => {
    const e = validateBrand(form);
    setErrors(e);
    if (hasError(e)) return;
    save.mutate(
      {
        id: app.id,
        payload: {
          display_name: form.displayName.trim(),
          tagline: form.tagline.trim(),
          intro: form.intro.trim(),
          logo_icon: form.logoIcon,
          contact_name: form.contactName.trim(),
          contact_email: form.contactEmail.trim(),
          help_url: form.helpURL.trim(),
          web_url: form.webURL.trim(),
          wechat_qr_icon: form.wechatQrIcon.trim(),
          qq: form.qq.trim(),
          icp_filing: form.icpFiling.trim(),
          wangxin_filing: form.wangxinFiling.trim(),
          model_filing: form.modelFiling.trim(),
        },
      },
      {
        onSuccess: (brand) => {
          toastOk("品牌信息已保存");
          // 用服务端归一化后的值回填：既是"保存即脏值归零"的判据来源，
          // 也让运营看到真正入库的内容（前后空格已被 trim）。
          setForm(brandFormOf(brand));
          setPreview(brand.logo_url);
          setQrPreview(brand.wechat_qr_url ?? "");
          setErrors({});
        },
        onError: (err) => toastApiError(err, "保存失败"),
      },
    );
  };

  const onPickQr = async (file: File | null) => {
    if (!file) return;
    try {
      const res = await uploadQr.mutateAsync(file);
      setForm((prev) => ({ ...prev, wechatQrIcon: res.icon }));
      setQrPreview(res.url);
      setErrors((prev) => ({ ...prev, wechatQrIcon: "" }));
    } catch (err) {
      toastApiError(err, "二维码上传失败");
    }
  };

  return (
    <div className="tab-panel">
      <div className="alert-banner info">
        <span>
          以下信息会通过公开接口下发给终端应用（品牌名、图标、简介、客服信息、协议/关于正文、帮助文档、网页端链接与备案信息），不包含任何经营数据。
          展示名称与图标用于桌面窗口标题/托盘、登录与关于页、Web 标签页等运行时展示，客户端聚焦或重启后生效；安装包、exe 与快捷方式名称不随云端改名。
        </span>
      </div>

      <div className="form-grid">
        <Field
          label="展示名称"
          req
          htmlFor="brand-name"
          labelExtra={<span className="small muted">{runeLen(form.displayName)}/64</span>}
          hint={errors.displayName}
          hintWarn={!!errors.displayName}
        >
          <Input
            id="brand-name"
            value={form.displayName}
            onChange={(e) => set("displayName", e.target.value)}
            placeholder="默认应用"
          />
        </Field>

        <Field
          label="标语"
          htmlFor="brand-tagline"
          labelExtra={<span className="small muted">{runeLen(form.tagline)}/120</span>}
          hint={errors.tagline}
          hintWarn={!!errors.tagline}
        >
          <Input
            id="brand-tagline"
            value={form.tagline}
            onChange={(e) => set("tagline", e.target.value)}
            placeholder="一句话说明这个应用做什么"
          />
        </Field>

        {/* 图标走全项目唯一的 IconPicker：内置图标 / 上传图片 / 清空三种取值
            与模型、渠道、供应商完全同一套。此前这里自造了上传按钮，后果是
            只支持上传（选不了内置）、accept 里写了后端不支持的 SVG、
            以及同一个文件连选两次不触发 change（input.value 未重置）。 */}
        <Field
          label="应用图标"
          span
          hint={errors.logoIcon}
          hintWarn={!!errors.logoIcon}
          tip="可选内置图标或上传图片（PNG / JPG / WebP，≤512KB，边长 ≤1024px）；推荐 1:1 方形透明 PNG 且不小于 512px，客户端会自动归一化为桌面窗口/托盘与网页图标"
        >
          <IconPicker
            value={form.logoIcon}
            valueUrl={preview}
            onChange={(token) => {
              set("logoIcon", token);
              if (!token) setPreview("");
            }}
            name={form.displayName || app.name}
            caption
          />
        </Field>

        <Field label="联系人" htmlFor="brand-contact" hint={errors.contactName} hintWarn={!!errors.contactName}>
          <Input
            id="brand-contact"
            value={form.contactName}
            onChange={(e) => set("contactName", e.target.value)}
            placeholder="客服/运营联系人"
          />
        </Field>

        <Field label="联系邮箱" htmlFor="brand-email" hint={errors.contactEmail} hintWarn={!!errors.contactEmail}>
          <Input
            id="brand-email"
            value={form.contactEmail}
            onChange={(e) => set("contactEmail", e.target.value)}
            placeholder="support@example.com"
          />
        </Field>

        <Field
          label="帮助文档链接"
          htmlFor="brand-support"
          hint={errors.helpURL}
          hintWarn={!!errors.helpURL}
          tip="终端左栏「更多」浮层内会显示「帮助文档」入口并在浏览器中打开；未配置时不显示"
        >
          <Input
            id="brand-support"
            value={form.helpURL}
            onChange={(e) => set("helpURL", e.target.value)}
            placeholder="https://example.com/help"
          />
        </Field>

        <Field
          label="网页端链接"
          htmlFor="brand-web-url"
          hint={errors.webURL}
          hintWarn={!!errors.webURL}
          tip="桌面端左栏底部会显示「网页端」入口并在浏览器中打开；留空则不显示。填写用户访问 Web 端的地址（Web 域名），不要填 API 网关地址；仅支持 http(s)"
        >
          <Input
            id="brand-web-url"
            value={form.webURL}
            onChange={(e) => set("webURL", e.target.value)}
            placeholder="https://app.example.com"
          />
        </Field>

        <Field label="QQ 号" htmlFor="brand-qq" hint={errors.qq} hintWarn={!!errors.qq}>
          <Input
            id="brand-qq"
            value={form.qq}
            onChange={(e) => set("qq", e.target.value)}
            placeholder="客服/群 QQ 号（5-15 位数字）"
          />
        </Field>

        <Field
          label="ICP 备案"
          htmlFor="brand-icp"
          hint={errors.icpFiling}
          hintWarn={!!errors.icpFiling}
        >
          <Input
            id="brand-icp"
            value={form.icpFiling}
            onChange={(e) => set("icpFiling", e.target.value)}
            placeholder="如：京ICP备2023015442号-3 | 京B2-20233026"
          />
        </Field>

        <Field
          label="网信算备"
          htmlFor="brand-wangxin"
          hint={errors.wangxinFiling}
          hintWarn={!!errors.wangxinFiling}
        >
          <Input
            id="brand-wangxin"
            value={form.wangxinFiling}
            onChange={(e) => set("wangxinFiling", e.target.value)}
            placeholder="如：110112129623601230015号"
          />
        </Field>

        <Field
          label="模型备案"
          htmlFor="brand-model-filing"
          hint={errors.modelFiling}
          hintWarn={!!errors.modelFiling}
        >
          <Input
            id="brand-model-filing"
            value={form.modelFiling}
            onChange={(e) => set("modelFiling", e.target.value)}
            placeholder="如：Beijing-PianYu-20240226"
          />
        </Field>

        <Field
          label="微信二维码"
          span
          hint={errors.wechatQrIcon}
          hintWarn={!!errors.wechatQrIcon}
          tip="仅支持上传 PNG / JPG / WebP（≤512KB），用于终端「更多」浮层展示；不会进入图标库选择器"
        >
          <div className="brand-qr-field">
            {qrPreview ? (
              <img className="brand-qr-preview" src={qrPreview} alt="微信二维码预览" />
            ) : (
              <span className="brand-qr-empty">未上传</span>
            )}
            <div className="brand-qr-actions">
              <input
                ref={qrFileRef}
                type="file"
                accept="image/png,image/jpeg,image/webp"
                hidden
                onChange={(e) => {
                  const file = e.target.files?.[0] ?? null;
                  void onPickQr(file);
                  e.target.value = "";
                }}
              />
              <button
                type="button"
                className="btn btn-sm"
                disabled={uploadQr.isPending}
                onClick={() => qrFileRef.current?.click()}
              >
                {uploadQr.isPending ? "上传中…" : qrPreview ? "更换图片" : "上传图片"}
              </button>
              {qrPreview ? (
                <button
                  type="button"
                  className="btn btn-sm btn-text"
                  disabled={uploadQr.isPending}
                  onClick={() => {
                    set("wechatQrIcon", "");
                    setQrPreview("");
                  }}
                >
                  清除
                </button>
              ) : null}
            </div>
          </div>
        </Field>

        <Field
          label="简介"
          span
          htmlFor="brand-intro"
          labelExtra={<span className="small muted">{runeLen(form.intro)}/500</span>}
          hint={errors.intro}
          hintWarn={!!errors.intro}
        >
          <Textarea
            id="brand-intro"
            rows={4}
            value={form.intro}
            onChange={(e) => set("intro", e.target.value)}
            placeholder="纯文本，终端可能展示在「关于」页"
          />
        </Field>
      </div>

      <div className="brand-doc-section">
        <div className="brand-doc-head">
          <span className="brand-doc-title">协议与关于</span>
          <span className="small muted">点击按钮打开抽屉编辑正文；未自定义时使用服务端内置通用模板</span>
        </div>
        <div className="brand-doc-row">
          {BRAND_DOC_META.map((meta) => {
            const summary = (initial.docs ?? []).find((d) => d.key === meta.key);
            const isDefault = summary?.is_default ?? true;
            return (
              <button
                key={meta.key}
                type="button"
                className="brand-doc-btn"
                onClick={() => setEditingDoc(meta.key)}
              >
                <span className="brand-doc-btn__title">{meta.title}</span>
                <span className={isDefault ? "brand-doc-btn__state" : "brand-doc-btn__state is-custom"}>
                  {isDefault ? "默认模板" : "已自定义"}
                </span>
              </button>
            );
          })}
        </div>
      </div>

      <BrandDocEditorDrawer
        appId={app.id}
        docKey={editingDoc}
        open={editingDoc !== null}
        onClose={() => setEditingDoc(null)}
      />

      <div className="form-actions">
        <button
          type="button"
          className="btn btn-text"
          onClick={() => {
            setForm(brandFormOf(initial));
            setPreview(initial.logo_url);
            setQrPreview(initial.wechat_qr_url ?? "");
            setErrors({});
          }}
        >
          还原
        </button>
        <button type="button" className="btn btn-primary" disabled={save.isPending} onClick={submit}>
          {save.isPending ? "保存中…" : "保存品牌信息"}
        </button>
      </div>
    </div>
  );
}
