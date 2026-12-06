import { useEffect, useRef, useState } from "react";

import { EmptyState } from "@/components/common/EmptyState";
import { Field } from "@/components/common/Field";
import { Icon } from "@/components/common/Icon";
import { Input } from "@/components/common/Input";
import { MediaUploadField } from "@/components/common/MediaUploadField";
import { PageTabs } from "@/components/common/PageTabs";
import { Select } from "@/components/common/Select";
import { SwitchRow } from "@/components/common/SwitchRow";
import { Textarea } from "@/components/common/Textarea";
import { toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import {
  useAdminAppSiteQuery,
  useSaveAppSiteMutation,
  useUploadAppSiteAssetMutation,
} from "@/lib/api";
import type { AdminAppItem, AdminAppSite, AdminAppSiteAsset, AdminAppSitePayload } from "@/types";
import type { PageTab } from "@/lib/pageTabs";
import type { AppTabProps } from "../types";

/** 页面图位的 key/文案。合法白名单最终由官网 normalizeSiteImages 收口。 */
const IMAGE_SLOTS: { key: string; label: string }[] = [
  { key: "home.hero", label: "首屏主视觉" },
  { key: "home.pipeline.01", label: "生产线 01 · 故事大纲" },
  { key: "home.pipeline.02", label: "生产线 02 / 04 · 制作手册与资产" },
  { key: "home.pipeline.03", label: "生产线 03 · 本集剧本" },
  { key: "home.pipeline.05", label: "生产线 05 · 生成分镜" },
  { key: "home.continuity", label: "人物与场景一致性" },
  { key: "home.modes", label: "五种分镜模式" },
  { key: "home.queue", label: "任务队列与时间线" },
  { key: "home.comfyui", label: "ComfyUI 本地视频生成" },
  { key: "home.local.01", label: "本地交付 · 密钥自持" },
  { key: "home.local.02", label: "本地交付 · 双入口建项" },
  { key: "home.local.03", label: "本地交付 · 时间线与导出" },
  { key: "home.get", label: "收尾下载区" },
];

type SiteTabKey = "general" | "hero" | "content" | "tutorials" | "download" | "images";

const SITE_TABS: readonly PageTab<SiteTabKey>[] = [
  { key: "general", label: "通用", icon: "gear" },
  { key: "hero", label: "首屏", icon: "image" },
  { key: "content", label: "演示与作品", icon: "video" },
  { key: "tutorials", label: "教程与导航", icon: "book" },
  { key: "download", label: "下载", icon: "download" },
  { key: "images", label: "页面配图", icon: "grid3x3" },
];

/**
 * 列表顺序是唯一真相：保存前按当前数组顺序重写 sort。
 *
 * 视频封面统一由官网截首帧：这里同时清掉历史封面字段（hero/demo 的
 * video_poster_url、教程 poster_url、自动截取的 gallery 封面），
 * 避免旧封面盖住新视频的首帧。
 */
function normalizePayload(p: AdminAppSitePayload): AdminAppSitePayload {
  return {
    ...p,
    hero: { ...p.hero, video_poster_url: "" },
    demo: { ...p.demo, video_poster_url: "" },
    gallery: p.gallery.map((g, i) => ({
      ...g,
      sort: i,
      poster_auto: false,
      image_url: g.poster_auto ? "" : g.image_url,
    })),
    tutorials: p.tutorials.map((t, i) => ({ ...t, sort: i, poster_url: "" })),
    nav_links: p.nav_links.map((n, i) => ({ ...n, sort: i })),
  };
}

function payloadOf(s: AdminAppSite): AdminAppSitePayload {
  return normalizePayload({
    enabled: s.enabled,
    favicon_url: s.favicon_url,
    hero: { ...s.hero },
    demo: { ...s.demo },
    gallery: s.gallery.map((g) => ({ ...g })),
    tutorials: s.tutorials.map((t) => ({ ...t })),
    nav_links: s.nav_links.map((n) => ({ ...n })),
    images: s.images.map((img) => ({ ...img })),
    download_windows_url: s.download.windows_url,
    download_mac_url: s.download.mac_url,
    seo: { ...s.seo },
    contact: { ...s.contact },
    filing: { ...s.filing },
  });
}

function snapshotOf(p: AdminAppSitePayload): string {
  return JSON.stringify(p);
}

/** 单个页签拥有的字段：每页只保存/还原自己的那部分。 */
function tabSlice(p: AdminAppSitePayload, key: SiteTabKey): Partial<AdminAppSitePayload> {
  switch (key) {
    case "general":
      return {
        enabled: p.enabled,
        favicon_url: p.favicon_url,
        seo: p.seo,
        contact: p.contact,
        filing: p.filing,
      };
    case "hero":
      return { hero: p.hero };
    case "content":
      return { demo: p.demo, gallery: p.gallery };
    case "tutorials":
      return { tutorials: p.tutorials, nav_links: p.nav_links };
    case "download":
      return {
        download_windows_url: p.download_windows_url,
        download_mac_url: p.download_mac_url,
      };
    case "images":
      return { images: p.images };
  }
}

/** 用 source 的某个页签字段覆盖 current，其余页签保持 current。 */
function mergeTab(
  current: AdminAppSitePayload,
  source: AdminAppSitePayload,
  key: SiteTabKey,
): AdminAppSitePayload {
  return { ...current, ...tabSlice(source, key) };
}

/** 上移 / 下移（返回新数组；越界时原样返回）。 */
function moveAt<T>(list: T[], index: number, delta: -1 | 1): T[] {
  const next = index + delta;
  if (next < 0 || next >= list.length) return list;
  const copy = list.slice();
  const [item] = copy.splice(index, 1);
  copy.splice(next, 0, item);
  return copy;
}

export function SiteTab({ app, onDirtyChange }: AppTabProps) {
  const q = useAdminAppSiteQuery(app.id, app.has_module);
  if (!app.has_module) {
    return (
      <EmptyState
        variant="empty"
        title="该应用暂无代码模块"
        desc="应用仍可使用密钥、公告、版本与维护能力；需要官网等独立页面时，请生成应用包后同步。"
      />
    );
  }
  if (q.isPending) return <EmptyState variant="loading" title="加载中…" />;
  if (q.isError || !q.data) return <EmptyState variant="error" title="官网配置加载失败" />;
  return <SiteForm key={app.id} app={app} initial={q.data} onDirtyChange={onDirtyChange} />;
}

function SiteForm({
  app,
  initial,
  onDirtyChange,
}: {
  app: AdminAppItem;
  initial: AdminAppSite;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const [form, setForm] = useState<AdminAppSitePayload>(() => payloadOf(initial));
  const [base, setBase] = useState<AdminAppSite>(initial);
  const [assetUrls, setAssetUrls] = useState<Record<string, string>>({});
  const [tab, setTab] = useState<SiteTabKey>("general");
  const [savingTab, setSavingTab] = useState<SiteTabKey | null>(null);
  const save = useSaveAppSiteMutation();
  const upload = useUploadAppSiteAssetMutation();

  const baseP = payloadOf(base);
  const formP = normalizePayload(form);
  const dirtyOf = (key: SiteTabKey) =>
    JSON.stringify(tabSlice(formP, key)) !== JSON.stringify(tabSlice(baseP, key));
  const dirty = SITE_TABS.some((t) => dirtyOf(t.key));
  const reported = useRef(dirty);
  useEffect(() => {
    if (reported.current === dirty) return;
    reported.current = dirty;
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);

  const patch = <K extends keyof AdminAppSitePayload>(k: K, v: AdminAppSitePayload[K]) =>
    setForm((prev) => ({ ...prev, [k]: v }));

  const uploadFile = async (file: File): Promise<AdminAppSiteAsset> => {
    const res = await upload.mutateAsync({ id: app.id, file });
    setAssetUrls((prev) => ({ ...prev, [res.asset]: res.url }));
    return res;
  };

  /** 只提交当前页签的字段；其它页签即使有改动也不会被这次保存带走。 */
  const submitTab = (key: SiteTabKey) => {
    if (!dirtyOf(key) || savingTab) return;
    setSavingTab(key);
    save.mutate(
      { id: app.id, payload: normalizePayload(mergeTab(baseP, formP, key)) },
      {
        onSuccess: (next) => {
          const nextP = payloadOf(next);
          setBase(next);
          // 服务端结果只回填本页；其它页签保留用户还没保存的改动。
          setForm((prev) => mergeTab(nextP, normalizePayload(prev), key));
          toastOk("本页配置已保存");
        },
        onError: (err) => toastApiError(err, "保存失败"),
        onSettled: () => setSavingTab(null),
      },
    );
  };

  const resetTab = (key: SiteTabKey) =>
    setForm((prev) => mergeTab(normalizePayload(prev), baseP, key));

  const setImages = (slotKey: string, url: string, alt: string) => {
    setForm((prev) => {
      const rest = prev.images.filter((x) => x.slot_key !== slotKey);
      if (!url.trim() && !alt.trim()) return { ...prev, images: rest };
      return { ...prev, images: [...rest, { slot_key: slotKey, url, alt }] };
    });
  };

  /** 每个页签底部独立的状态 + 保存/还原，不放在顶部。 */
  const tabFooter = (key: SiteTabKey) => {
    const d = dirtyOf(key);
    const busy = savingTab === key;
    return (
      <div className="site-tab-foot">
        <span className={d ? "site-tab-foot__hint is-on" : "site-tab-foot__hint"}>
          {d ? "本页有未保存改动" : "本页已保存"}
        </span>
        <button type="button" className="btn btn-ghost btn-sm" onClick={() => resetTab(key)} disabled={!d || !!savingTab}>
          还原本页
        </button>
        <button
          type="button"
          className="btn btn-primary btn-sm"
          onClick={() => submitTab(key)}
          disabled={!d || !!savingTab}
        >
          {busy ? "保存中…" : "保存本页"}
        </button>
      </div>
    );
  };

  return (
    <div className="site-config">
      <PageTabs
        tabs={SITE_TABS}
        value={tab}
        onChange={setTab}
        idPrefix="app-site"
        label="官网配置"
      >
        {(k) => {
          switch (k) {
            case "general":
              return (
                <div className="tab-panel">
                  <section className="card">
                    <h3 className="blk-title">上线状态</h3>
                    <SwitchRow
                      label="官网已上线"
                      checked={form.enabled}
                      onChange={(v) => patch("enabled", v)}
                      tip="关闭后官网只显示关站提示，不影响公告、版本与 API"
                    />
                  </section>

                  <section className="card">
                    <h3 className="blk-title">联系方式</h3>
                    <div className="form-grid">
                      <Field label="QQ 群">
                        <Input
                          value={form.contact.qq_group}
                          onChange={(e) => patch("contact", { ...form.contact, qq_group: e.target.value })}
                        />
                      </Field>
                      <Field label="客服 QQ">
                        <Input
                          value={form.contact.qq_support}
                          onChange={(e) => patch("contact", { ...form.contact, qq_support: e.target.value })}
                        />
                      </Field>
                      <MediaUploadField
                        label="客服二维码"
                        kind="image"
                        aspect="square"
                        slug={app.slug}
                        value={form.contact.qr_url}
                        previewUrl={assetUrls[form.contact.qr_url]}
                        onChange={(v) => patch("contact", { ...form.contact, qr_url: v })}
                        onUpload={uploadFile}
                      />
                    </div>
                  </section>

                  <section className="card">
                    <h3 className="blk-title">SEO 与图标</h3>
                    <div className="form-grid">
                      <MediaUploadField
                        label="Favicon"
                        kind="image"
                        aspect="square"
                        slug={app.slug}
                        value={form.favicon_url}
                        previewUrl={assetUrls[form.favicon_url]}
                        onChange={(v) => patch("favicon_url", v)}
                        onUpload={uploadFile}
                      />
                      <MediaUploadField
                        label="分享图"
                        kind="image"
                        slug={app.slug}
                        value={form.seo.og_image_url}
                        previewUrl={assetUrls[form.seo.og_image_url]}
                        onChange={(v) => patch("seo", { ...form.seo, og_image_url: v })}
                        onUpload={uploadFile}
                      />
                      <Field
                        label="SEO 标题"
                        labelExtra={<span className="small muted">{form.seo.title.length}/80</span>}
                        span
                      >
                        <Input
                          value={form.seo.title}
                          maxLength={80}
                          onChange={(e) => patch("seo", { ...form.seo, title: e.target.value })}
                        />
                      </Field>
                      <Field
                        label="SEO 描述"
                        labelExtra={<span className="small muted">{form.seo.description.length}/200</span>}
                        span
                      >
                        <Textarea
                          rows={3}
                          value={form.seo.description}
                          maxLength={200}
                          onChange={(e) => patch("seo", { ...form.seo, description: e.target.value })}
                        />
                      </Field>
                    </div>
                  </section>

                  <section className="card">
                    <h3 className="blk-title">备案</h3>
                    <div className="form-grid">
                      <Field label="ICP 备案号">
                        <Input
                          value={form.filing.icp}
                          onChange={(e) => patch("filing", { ...form.filing, icp: e.target.value })}
                        />
                      </Field>
                      <Field label="公安备案号">
                        <Input
                          value={form.filing.police}
                          onChange={(e) => patch("filing", { ...form.filing, police: e.target.value })}
                        />
                      </Field>
                    </div>
                  </section>
                  {tabFooter("general")}
                </div>
              );

            case "hero":
              return (
                <div className="tab-panel">
                  <section className="card">
                    <h3 className="blk-title">首屏</h3>
                    <div className="form-grid">
                      <MediaUploadField
                        label="首屏背景视频"
                        kind="video"
                        slug={app.slug}
                        value={form.hero.video_url}
                        previewUrl={assetUrls[form.hero.video_url]}
                        onChange={(v) => patch("hero", { ...form.hero, video_url: v, video_poster_url: "" })}
                        onUpload={uploadFile}
                      />
                      <MediaUploadField
                        label="首屏背景图"
                        kind="image"
                        slug={app.slug}
                        value={form.hero.image_url}
                        previewUrl={assetUrls[form.hero.image_url]}
                        onChange={(v) => patch("hero", { ...form.hero, image_url: v })}
                        onUpload={uploadFile}
                      />
                      <MediaUploadField
                        label="右侧应用截图"
                        kind="image"
                        slug={app.slug}
                        value={form.hero.preview_url}
                        previewUrl={assetUrls[form.hero.preview_url]}
                        onChange={(v) => patch("hero", { ...form.hero, preview_url: v })}
                        onUpload={uploadFile}
                      />
                    </div>
                  </section>
                  {tabFooter("hero")}
                </div>
              );

            case "content":
              return (
                <div className="tab-panel">
                  <section className="card">
                    <h3 className="blk-title">演示视频</h3>
                    <div className="form-grid">
                      <MediaUploadField
                        label="演示视频"
                        kind="video"
                        slug={app.slug}
                        value={form.demo.video_url}
                        previewUrl={assetUrls[form.demo.video_url]}
                        onChange={(v) => patch("demo", { ...form.demo, video_url: v, video_poster_url: "" })}
                        onUpload={uploadFile}
                      />
                    </div>
                  </section>

                  <section className="card">
                    <h3 className="blk-title">作品（最多 12 条）</h3>
                    {form.gallery.length === 0 ? (
                      <p className="small muted">暂无作品，点击下方「添加作品」。</p>
                    ) : null}
                    <div className="site-list">
                      {form.gallery.map((g, i) => (
                        <div className="site-item" key={i}>
                          <div className="site-item__head">
                            <span className="site-item__title">作品 {i + 1}</span>
                            <div className="site-item__acts">
                              <button
                                type="button"
                                className="icon-btn"
                                aria-label={`上移作品 ${i + 1}`}
                                disabled={i === 0}
                                onClick={() => patch("gallery", moveAt(form.gallery, i, -1))}
                              >
                                <Icon name="chevronUp" size={14} />
                              </button>
                              <button
                                type="button"
                                className="icon-btn"
                                aria-label={`下移作品 ${i + 1}`}
                                disabled={i === form.gallery.length - 1}
                                onClick={() => patch("gallery", moveAt(form.gallery, i, 1))}
                              >
                                <Icon name="chevronDown" size={14} />
                              </button>
                              <button
                                type="button"
                                className="icon-btn"
                                aria-label={`删除作品 ${i + 1}`}
                                onClick={() => patch("gallery", form.gallery.filter((_, j) => j !== i))}
                              >
                                <Icon name="trash" size={14} />
                              </button>
                            </div>
                          </div>
                          <div className="form-grid">
                            <MediaUploadField
                              label="作品视频"
                              kind="video"
                              slug={app.slug}
                              value={g.video_url}
                              previewUrl={assetUrls[g.video_url]}
                              onChange={(v) =>
                                patch(
                                  "gallery",
                                  form.gallery.map((x, j) =>
                                    j === i ? { ...x, video_url: v, image_url: "", poster_auto: false } : x,
                                  ),
                                )
                              }
                              onUpload={uploadFile}
                            />
                            <MediaUploadField
                              label="作品图片（图片作品填写；视频作品留空）"
                              kind="image"
                              slug={app.slug}
                              value={g.image_url}
                              previewUrl={assetUrls[g.image_url]}
                              onChange={(v) =>
                                patch(
                                  "gallery",
                                  form.gallery.map((x, j) => (j === i ? { ...x, image_url: v } : x)),
                                )
                              }
                              onUpload={uploadFile}
                            />
                            <Field label="说明" span>
                              <Input
                                value={g.alt}
                                maxLength={120}
                                onChange={(e) =>
                                  patch(
                                    "gallery",
                                    form.gallery.map((x, j) => (j === i ? { ...x, alt: e.target.value } : x)),
                                  )
                                }
                              />
                            </Field>
                          </div>
                        </div>
                      ))}
                    </div>
                    <button
                      type="button"
                      className="btn btn-ghost btn-sm"
                      disabled={form.gallery.length >= 12}
                      onClick={() =>
                        patch("gallery", [
                          ...form.gallery,
                          { video_url: "", image_url: "", poster_auto: false, alt: "", sort: form.gallery.length },
                        ])
                      }
                    >
                      添加作品
                    </button>
                  </section>
                  {tabFooter("content")}
                </div>
              );

            case "tutorials":
              return (
                <div className="tab-panel">
                  <section className="card">
                    <h3 className="blk-title">教程（最多 20 条）</h3>
                    {form.tutorials.length === 0 ? (
                      <p className="small muted">暂无教程，点击下方「添加教程」。</p>
                    ) : null}
                    <div className="site-list">
                      {form.tutorials.map((t, i) => (
                        <div className="site-item" key={i}>
                          <div className="site-item__head">
                            <span className="site-item__title">教程 {i + 1}</span>
                            <div className="site-item__acts">
                              <button
                                type="button"
                                className="icon-btn"
                                aria-label={`上移教程 ${i + 1}`}
                                disabled={i === 0}
                                onClick={() => patch("tutorials", moveAt(form.tutorials, i, -1))}
                              >
                                <Icon name="chevronUp" size={14} />
                              </button>
                              <button
                                type="button"
                                className="icon-btn"
                                aria-label={`下移教程 ${i + 1}`}
                                disabled={i === form.tutorials.length - 1}
                                onClick={() => patch("tutorials", moveAt(form.tutorials, i, 1))}
                              >
                                <Icon name="chevronDown" size={14} />
                              </button>
                              <button
                                type="button"
                                className="icon-btn"
                                aria-label={`删除教程 ${i + 1}`}
                                onClick={() => patch("tutorials", form.tutorials.filter((_, j) => j !== i))}
                              >
                                <Icon name="trash" size={14} />
                              </button>
                            </div>
                          </div>
                          <div className="form-grid">
                            <Field label="标题">
                              <Input
                                value={t.title}
                                maxLength={40}
                                onChange={(e) =>
                                  patch(
                                    "tutorials",
                                    form.tutorials.map((x, j) =>
                                      j === i ? { ...x, title: e.target.value } : x,
                                    ),
                                  )
                                }
                              />
                            </Field>
                            <Field label="类型">
                              <Select
                                items={[
                                  ["link", "外链 / 站内路径"],
                                  ["video", "视频"],
                                ]}
                                value={t.kind}
                                onChange={(e) =>
                                  patch(
                                    "tutorials",
                                    form.tutorials.map((x, j) =>
                                      j === i ? { ...x, kind: e.target.value as "link" | "video" } : x,
                                    ),
                                  )
                                }
                              />
                            </Field>
                            {t.kind === "video" ? (
                              <MediaUploadField
                                label="视频"
                                kind="video"
                                slug={app.slug}
                                value={t.url}
                                previewUrl={assetUrls[t.url]}
                                onChange={(v) =>
                                  patch(
                                    "tutorials",
                                    form.tutorials.map((x, j) =>
                                      j === i ? { ...x, url: v, poster_url: "" } : x,
                                    ),
                                  )
                                }
                                onUpload={uploadFile}
                              />
                            ) : (
                              <Field label="地址" span>
                                <Input
                                  value={t.url}
                                  placeholder="https://... 或 /路径"
                                  onChange={(e) =>
                                    patch(
                                      "tutorials",
                                      form.tutorials.map((x, j) => (j === i ? { ...x, url: e.target.value } : x)),
                                    )
                                  }
                                />
                              </Field>
                            )}
                          </div>
                        </div>
                      ))}
                    </div>
                    <button
                      type="button"
                      className="btn btn-ghost btn-sm"
                      disabled={form.tutorials.length >= 20}
                      onClick={() =>
                        patch("tutorials", [
                          ...form.tutorials,
                          { title: "", url: "", kind: "link", poster_url: "", sort: form.tutorials.length },
                        ])
                      }
                    >
                      添加教程
                    </button>
                  </section>

                  <section className="card">
                    <h3 className="blk-title">顶部导航外链（最多 4 条）</h3>
                    {form.nav_links.length === 0 ? (
                      <p className="small muted">暂无导航外链，点击下方「添加导航」。</p>
                    ) : null}
                    <div className="site-list">
                      {form.nav_links.map((n, i) => (
                        <div className="site-item site-item--compact" key={i}>
                          <div className="site-item__head">
                            <span className="site-item__title">导航 {i + 1}</span>
                            <div className="site-item__acts">
                              <button
                                type="button"
                                className="icon-btn"
                                aria-label={`上移导航 ${i + 1}`}
                                disabled={i === 0}
                                onClick={() => patch("nav_links", moveAt(form.nav_links, i, -1))}
                              >
                                <Icon name="chevronUp" size={14} />
                              </button>
                              <button
                                type="button"
                                className="icon-btn"
                                aria-label={`下移导航 ${i + 1}`}
                                disabled={i === form.nav_links.length - 1}
                                onClick={() => patch("nav_links", moveAt(form.nav_links, i, 1))}
                              >
                                <Icon name="chevronDown" size={14} />
                              </button>
                              <button
                                type="button"
                                className="icon-btn"
                                aria-label={`删除导航 ${i + 1}`}
                                onClick={() => patch("nav_links", form.nav_links.filter((_, j) => j !== i))}
                              >
                                <Icon name="trash" size={14} />
                              </button>
                            </div>
                          </div>
                          <div className="form-grid">
                            <Field label="文案">
                              <Input
                                value={n.label}
                                maxLength={10}
                                onChange={(e) =>
                                  patch(
                                    "nav_links",
                                    form.nav_links.map((x, j) =>
                                      j === i ? { ...x, label: e.target.value } : x,
                                    ),
                                  )
                                }
                              />
                            </Field>
                            <Field label="地址（http/https）">
                              <Input
                                value={n.href}
                                placeholder="https://..."
                                onChange={(e) =>
                                  patch(
                                    "nav_links",
                                    form.nav_links.map((x, j) => (j === i ? { ...x, href: e.target.value } : x)),
                                  )
                                }
                              />
                            </Field>
                          </div>
                        </div>
                      ))}
                    </div>
                    <button
                      type="button"
                      className="btn btn-ghost btn-sm"
                      disabled={form.nav_links.length >= 4}
                      onClick={() =>
                        patch("nav_links", [
                          ...form.nav_links,
                          { label: "", href: "", sort: form.nav_links.length },
                        ])
                      }
                    >
                      添加导航
                    </button>
                  </section>
                  {tabFooter("tutorials")}
                </div>
              );

            case "download":
              return (
                <div className="tab-panel">
                  <section className="card">
                    <h3 className="blk-title">下载</h3>
                    <div className="form-grid">
                      <Field
                        label="Windows 下载覆盖地址"
                        hint="留空时自动使用「版本」分区里最近发布的下载地址"
                        span
                      >
                        <Input
                          value={form.download_windows_url}
                          placeholder="https://..."
                          onChange={(e) => patch("download_windows_url", e.target.value)}
                        />
                      </Field>
                      <Field label="macOS 下载地址" span>
                        <Input
                          value={form.download_mac_url}
                          placeholder="https://..."
                          onChange={(e) => patch("download_mac_url", e.target.value)}
                        />
                      </Field>
                    </div>
                  </section>
                  {tabFooter("download")}
                </div>
              );

            case "images":
              return (
                <div className="tab-panel">
                  <section className="card">
                    <h3 className="blk-title">页面配图</h3>
                    <p className="small muted">留空使用内置插画；点击缩略图可查看大图。</p>
                    <div className="form-grid">
                      {IMAGE_SLOTS.map((slot) => {
                        const row = form.images.find((x) => x.slot_key === slot.key);
                        return (
                          <MediaUploadField
                            key={slot.key}
                            label={slot.label}
                            kind="image"
                            slug={app.slug}
                            value={row?.url ?? ""}
                            previewUrl={assetUrls[row?.url ?? ""]}
                            onChange={(v) => setImages(slot.key, v, row?.alt ?? "")}
                            onUpload={uploadFile}
                          />
                        );
                      })}
                    </div>
                  </section>
                  {tabFooter("images")}
                </div>
              );

            default:
              return null;
          }
        }}
      </PageTabs>
    </div>
  );
}
