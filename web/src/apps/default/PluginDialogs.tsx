import { useEffect, useState } from "react";

import { confirmDialog } from "@/components/common/ConfirmDialog";
import { Dialog, type DialogAction } from "@/components/common/Dialog";
import { Field } from "@/components/common/Field";
import { Input } from "@/components/common/Input";
import { RowActions, type RowAction } from "@/components/common/RowActions";
import { Select } from "@/components/common/Select";
import { Tag } from "@/components/common/StatusTag";
import { Textarea } from "@/components/common/Textarea";
import { toastErr, toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import {
  useContentPackageStatusMutation,
  useCreateContentPackageMutation,
  useCreateContentPackageVersionMutation,
  useDeleteContentPackageVersionMutation,
  useUpdateContentPackageMutation,
  useUploadContentPackageMutation,
} from "./plugins-api";
import { formatSize } from "./format";
import {
  apiFieldOf,
  errorText,
  GROUP_STATUS_META,
  PLATFORM_LABEL,
  PLUGIN_VERSION_MAX,
  PLUGIN_VERSION_RE,
  VERSION_STATUS_META,
  versionConflict,
} from "./plugins-meta";
import type {
  ContentIconAsset,
  ContentPackageAsset,
  ContentPackageGroup,
  ContentPackagePlatform,
  ContentPackageVersion,
} from "./plugins-types";
import {
  PluginDetectedSummary,
  PluginIconUpload,
  PluginPackagePicker,
} from "./PluginFields";

const PLATFORM_ITEMS = (Object.keys(PLATFORM_LABEL) as ContentPackagePlatform[]).map(
  (value) => [value, PLATFORM_LABEL[value]] as [string, string],
);

/** 新建插件：上传 zip → 识别身份 → 可改版本 → 保存草稿/发布。 */
export function PluginUploadDialog({
  appId,
  open,
  onClose,
}: {
  appId: number;
  open: boolean;
  onClose: () => void;
}) {
  const upload = useUploadContentPackageMutation();
  const create = useCreateContentPackageMutation(appId);
  const [asset, setAsset] = useState<ContentPackageAsset | null>(null);
  const [icon, setIcon] = useState<ContentIconAsset | null>(null);
  const [version, setVersion] = useState("");
  const [platform, setPlatform] = useState<ContentPackagePlatform>("all");
  const [uploadError, setUploadError] = useState("");
  const [versionError, setVersionError] = useState("");

  useEffect(() => {
    if (!open) return;
    setAsset(null);
    setIcon(null);
    setVersion("");
    setPlatform("all");
    setUploadError("");
    setVersionError("");
  }, [open]);

  const busy = upload.isPending || create.isPending;

  async function pick(file: File): Promise<void> {
    setUploadError("");
    setVersionError("");
    setAsset(null);
    try {
      const next = await upload.mutateAsync({ appId, file });
      setAsset(next);
      setVersion(next.detected.version);
    } catch (error) {
      setUploadError(errorText(error, "上传插件包失败"));
    }
  }

  function clearAsset(): void {
    setAsset(null);
    setVersion("");
    setUploadError("");
    setVersionError("");
  }

  async function submit(publish: boolean): Promise<void> {
    if (!asset) return;
    const value = version.trim();
    if (!PLUGIN_VERSION_RE.test(value) || value.length > PLUGIN_VERSION_MAX) {
      setVersionError("版本号必须是 x.y.z（如 1.2.0）");
      return;
    }
    setVersionError("");
    try {
      await create.mutateAsync({
        asset_id: asset.media_id,
        platform,
        version: value,
        ...(icon ? { icon_media_id: icon.media_id } : {}),
        publish,
      });
      toastOk(publish ? `已发布 v${value}` : `已保存草稿 v${value}`);
      onClose();
    } catch (error) {
      const field = apiFieldOf(error);
      if (field === "version") {
        setVersionError(errorText(error, "该版本已存在，请修改版本号"));
      } else if (field === "asset_id") {
        setUploadError(errorText(error, "插件包不可用，请重新上传"));
      } else if (field === "icon_media_id") {
        setUploadError(errorText(error, "图标不可用，请重新上传"));
      } else {
        toastApiError(error, "保存失败");
      }
    }
  }

  /** 上传/提交中禁止关闭（含遮罩、Esc、关闭按钮），避免悬挂请求与未引用媒资。 */
  const requestClose = () => {
    if (!busy) onClose();
  };

  return (
    <Dialog
      open={open}
      onClose={requestClose}
      title="上传插件"
      size="lg"
      actions={[
        { label: "取消", onClick: requestClose, disabled: busy },
        { label: "保存草稿", onClick: () => void submit(false), disabled: !asset || busy },
        {
          label: "保存并发布",
          variant: "primary",
          onClick: () => void submit(true),
          disabled: !asset || busy,
        },
      ]}
    >
      <div className="form-grid">
        <div className="app-card-head span-2">
          <PluginIconUpload
            appId={appId}
            name={asset?.detected.display_name || "待识别插件"}
            url={icon?.url ?? ""}
            disabled={busy}
            onChange={setIcon}
          />
          <div className="app-card-title">
            <div className="name">{asset?.detected.display_name || "待识别插件"}</div>
            <div className="mono slug">
              {asset
                ? `${asset.detected.kind}:${asset.detected.slug}`
                : "上传 zip 后自动识别类型与标识"}
            </div>
          </div>
        </div>

        <Field label="插件包" req span hint={uploadError} hintWarn>
          <PluginPackagePicker
            asset={asset}
            busy={upload.isPending}
            onPick={(file) => void pick(file)}
            onClear={clearAsset}
          />
        </Field>
        {upload.isPending ? (
          <div className="small muted span-2">正在解析包内清单…</div>
        ) : null}

        {asset ? (
          <>
            <PluginDetectedSummary asset={asset} />
            <Field label="版本" req hint={versionError} hintWarn>
              <Input
                value={version}
                disabled={busy}
                className="mono"
                onChange={(event) => setVersion(event.target.value)}
              />
            </Field>
            <Field label="平台" tip="同一版本号只能对应一个平台；多平台请使用不同版本号">
              <Select
                value={platform}
                items={PLATFORM_ITEMS}
                onChange={(event) => setPlatform(event.target.value as ContentPackagePlatform)}
              />
            </Field>
          </>
        ) : (
          <div className="small muted span-2">
            上传 zip 后自动识别类型、标识与版本；名称、描述、作者取自包内清单。
          </div>
        )}
      </div>
    </Dialog>
  );
}

/** 编辑插件：组信息、图标、发布新版本、版本历史合并为一个弹窗。 */
export function PluginEditDialog({
  appId,
  group,
  onClose,
}: {
  appId: number;
  group: ContentPackageGroup;
  onClose: () => void;
}) {
  const update = useUpdateContentPackageMutation(appId);
  const createVersion = useCreateContentPackageVersionMutation(appId);
  const deleteVersion = useDeleteContentPackageVersionMutation(appId);
  const statusMutation = useContentPackageStatusMutation(appId);
  const upload = useUploadContentPackageMutation();

  const [form, setForm] = useState(() => ({
    display_name: group.display_name,
    description: group.description,
    author: group.author,
  }));
  const [iconUrl, setIconUrl] = useState(group.icon_url);
  const [iconMediaId, setIconMediaId] = useState<string | undefined>(undefined);
  const [removeIcon, setRemoveIcon] = useState(false);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [asset, setAsset] = useState<ContentPackageAsset | null>(null);
  const [version, setVersion] = useState("");
  const [platform, setPlatform] = useState<ContentPackagePlatform>("all");
  const [uploadError, setUploadError] = useState("");

  const busy =
    update.isPending ||
    createVersion.isPending ||
    deleteVersion.isPending ||
    statusMutation.isPending ||
    upload.isPending;
  const mismatch = Boolean(
    asset && (asset.detected.kind !== group.kind || asset.detected.slug !== group.slug),
  );

  function onIcon(next: ContentIconAsset | null) {
    if (!next) {
      setIconUrl("");
      setIconMediaId(undefined);
      setRemoveIcon(true);
      return;
    }
    setIconUrl(next.url);
    setIconMediaId(next.media_id);
    setRemoveIcon(false);
  }

  async function pick(file: File): Promise<void> {
    setUploadError("");
    setErrors((prev) => ({ ...prev, version: "" }));
    setAsset(null);
    setVersion("");
    try {
      const next = await upload.mutateAsync({ appId, file });
      setAsset(next);
      setVersion(next.detected.version);
    } catch (error) {
      setUploadError(errorText(error, "上传插件包失败"));
    }
  }

  function clearAsset(): void {
    setAsset(null);
    setVersion("");
    setUploadError("");
    setErrors((prev) => ({ ...prev, version: "" }));
  }

  function applyGroup(next: ContentPackageGroup) {
    setForm({
      display_name: next.display_name,
      description: next.description,
      author: next.author,
    });
    setIconUrl(next.icon_url);
    setIconMediaId(undefined);
    setRemoveIcon(false);
    setErrors({});
  }

  async function save(publish: boolean) {
    const nextErrors: Record<string, string> = {};
    const value = version.trim();
    if (asset) {
      if (!value) nextErrors.version = "请填写版本号";
      else if (!PLUGIN_VERSION_RE.test(value) || value.length > PLUGIN_VERSION_MAX) {
        nextErrors.version = "版本号必须是 x.y.z（如 1.2.0）";
      } else if (versionConflict(group, value)) {
        nextErrors.version = "该版本已存在，请修改版本号";
      }
    } else {
      if (!form.display_name.trim()) nextErrors.display_name = "请填写名称";
      if (form.description.length > 500) nextErrors.description = "描述不能超过 500 个字符";
      if (form.author.length > 64) nextErrors.author = "作者不能超过 64 个字符";
    }
    setErrors(nextErrors);
    if (Object.keys(nextErrors).length || (asset && mismatch)) return;

    try {
      if (!asset) {
        const saved = await update.mutateAsync({
          kind: group.kind,
          slug: group.slug,
          payload: {
            display_name: form.display_name.trim(),
            description: form.description.trim(),
            author: form.author.trim(),
            ...(removeIcon ? { icon_media_id: "" } : iconMediaId ? { icon_media_id: iconMediaId } : {}),
          },
        });
        applyGroup(saved);
        toastOk("插件信息已保存");
        return;
      }

      // 有 zip 时先建版本（元数据由包内清单同步），仅在需要移除图标时再补一次 PUT，
      // 避免「信息已改、版本没建成」的半保存。
      let view = await createVersion.mutateAsync({
        kind: group.kind,
        slug: group.slug,
        payload: {
          asset_id: asset.media_id,
          platform,
          version: value,
          ...(iconMediaId ? { icon_media_id: iconMediaId } : {}),
          publish,
        },
      });
      if (removeIcon) {
        try {
          view = await update.mutateAsync({
            kind: group.kind,
            slug: group.slug,
            payload: { icon_media_id: "" },
          });
        } catch (error) {
          applyGroup(view);
          setAsset(null);
          setVersion("");
          setRemoveIcon(true);
          toastErr(
            `v${value} 已${publish ? "发布" : "保存为草稿"}，图标未更新，可再次保存`,
          );
          return;
        }
      }
      applyGroup(view);
      setAsset(null);
      setVersion("");
      setPlatform("all");
      setUploadError("");
      toastOk(publish ? `已保存并发布 v${value}` : `已保存草稿 v${value}`);
    } catch (error) {
      const field = apiFieldOf(error);
      if (field === "version") {
        setErrors((prev) => ({
          ...prev,
          version: errorText(error, "该版本已存在，请修改版本号"),
        }));
      } else if (field === "asset_id") {
        setUploadError(errorText(error, "插件包不可用，请重新上传"));
      } else {
        toastApiError(error, "保存失败");
      }
    }
  }

  async function setVersionStatus(version: ContentPackageVersion, status: 2 | 3) {
    try {
      await statusMutation.mutateAsync({ id: version.id, status });
      toastOk(status === 2 ? `已发布 v${version.version}` : "已撤回");
    } catch (error) {
      toastApiError(error, "操作失败");
    }
  }

  async function removeDraft(version: ContentPackageVersion) {
    const ok = await confirmDialog({
      title: "删除草稿版本",
      body: `删除草稿 v${version.version}？该版本包体无其它引用时会一并清理。`,
      okText: "删除",
      okVariant: "danger",
    });
    if (!ok) return;
    try {
      await deleteVersion.mutateAsync(version.id);
      toastOk("草稿版本已删除");
    } catch (error) {
      toastApiError(error, "删除失败");
    }
  }

  const requestClose = () => {
    if (!busy) onClose();
  };

  const actions: DialogAction[] = asset
    ? [
        { label: "关闭", onClick: requestClose, disabled: busy },
        {
          label: "保存为草稿",
          onClick: () => void save(false),
          disabled: busy || mismatch,
        },
        {
          label: "保存并发布",
          variant: "primary",
          onClick: () => void save(true),
          disabled: busy || mismatch,
        },
      ]
    : [
        { label: "关闭", onClick: requestClose, disabled: busy },
        {
          label: "保存信息",
          variant: "primary",
          onClick: () => void save(true),
          disabled: busy,
        },
      ];

  return (
    <Dialog
      open
      onClose={requestClose}
      title={`编辑插件 · ${group.display_name}`}
      size="lg"
      actions={actions}
    >
      <div className="tab-panel">
        <div className="app-card-head">
          <PluginIconUpload
            appId={appId}
            name={form.display_name || group.display_name}
            url={iconUrl}
            disabled={busy}
            onChange={onIcon}
          />
          <div className="app-card-title">
            <div className="name">{form.display_name || group.display_name}</div>
            <div className="mono slug">
              {group.kind}:{group.slug}
            </div>
          </div>
          <Tag tone={GROUP_STATUS_META[group.status][0]}>{GROUP_STATUS_META[group.status][1]}</Tag>
        </div>

        <div className="form-grid">
          <Field label="名称" req hint={errors.display_name} hintWarn>
            <Input
              value={asset ? asset.detected.display_name : form.display_name}
              disabled={busy || Boolean(asset)}
              onChange={(event) =>
                setForm((prev) => ({ ...prev, display_name: event.target.value }))
              }
            />
          </Field>
          <Field label="作者" hint={errors.author} hintWarn>
            <Input
              value={asset ? asset.detected.author : form.author}
              disabled={busy || Boolean(asset)}
              onChange={(event) => setForm((prev) => ({ ...prev, author: event.target.value }))}
            />
          </Field>
          <Field label="描述" span hint={errors.description} hintWarn>
            <Textarea
              rows={3}
              value={asset ? asset.detected.description : form.description}
              disabled={busy || Boolean(asset)}
              onChange={(event) =>
                setForm((prev) => ({ ...prev, description: event.target.value }))
              }
            />
          </Field>
          {asset ? (
            <div className="small muted span-2">保存时会以新包清单同步名称/描述/作者。</div>
          ) : null}
        </div>

        <section className="panel-item">
          <div className="panel-item__head">
            <span className="panel-item__title">发布新版本</span>
          </div>
          <div className="form-grid">
            <Field label="插件包" span hint={uploadError} hintWarn>
              <PluginPackagePicker
                asset={asset}
                busy={upload.isPending}
                onPick={(file) => void pick(file)}
                onClear={clearAsset}
              />
            </Field>
            {upload.isPending ? (
              <div className="small muted span-2">正在解析包内清单…</div>
            ) : null}
            {asset ? (
              <>
                <Field label="版本" req hint={errors.version} hintWarn>
                  <Input
                    value={version}
                    disabled={busy}
                    className="mono"
                    onChange={(event) => setVersion(event.target.value)}
                  />
                </Field>
                <Field label="平台" tip="同一版本号只能对应一个平台；多平台请使用不同版本号">
                  <Select
                    value={platform}
                    items={PLATFORM_ITEMS}
                    onChange={(event) =>
                      setPlatform(event.target.value as ContentPackagePlatform)
                    }
                  />
                </Field>
                {mismatch ? (
                  <div className="small hint warn span-2">
                    包内标识为 {asset.detected.kind}:{asset.detected.slug}，与当前插件{" "}
                    {group.kind}:{group.slug} 不一致，请选择对应插件的包。
                  </div>
                ) : null}
              </>
            ) : (
              <div className="small muted span-2">
                选择一个 zip 后保存：以包内清单同步名称/描述/作者，并把该版本加入版本历史。
              </div>
            )}
          </div>
        </section>

        <div className="panel-list">
          <div className="panel-item__head">
            <span className="panel-item__title">版本历史</span>
          </div>
          {group.versions.length ? (
            group.versions.map((versionRow) => {
              const [tone, label] = VERSION_STATUS_META[versionRow.status];
              const rowActions: RowAction[] = [];
              if (versionRow.status === 1 || versionRow.status === 3) {
                rowActions.push({
                  icon: "upload",
                  label: versionRow.status === 3 ? "重新发布" : "发布",
                  busy: statusMutation.isPending,
                  onClick: () => void setVersionStatus(versionRow, 2),
                });
              }
              if (versionRow.status === 2) {
                rowActions.push({
                  icon: "undo",
                  label: "撤回",
                  busy: statusMutation.isPending,
                  onClick: () => void setVersionStatus(versionRow, 3),
                });
              }
              if (versionRow.status === 1) {
                rowActions.push({
                  icon: "trash",
                  label: "删除草稿",
                  tone: "danger",
                  busy: deleteVersion.isPending,
                  onClick: () => void removeDraft(versionRow),
                });
              }
              return (
                <div className="app-list-row" key={versionRow.id}>
                  <div className="main">
                    <div className="title mono">v{versionRow.version}</div>
                    <div className="small muted">
                      {PLATFORM_LABEL[versionRow.platform]} · {formatSize(versionRow.size)}
                    </div>
                  </div>
                  <Tag tone={tone}>{label}</Tag>
                  <RowActions actions={rowActions} />
                </div>
              );
            })
          ) : (
            <div className="small muted">还没有版本。</div>
          )}
        </div>
      </div>
    </Dialog>
  );
}
