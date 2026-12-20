import { Fragment, useRef, useState, type ChangeEvent } from "react";

import { confirmDialog } from "@/components/common/ConfirmDialog";
import { EmptyState } from "@/components/common/EmptyState";
import { Select } from "@/components/common/Select";
import { Tag } from "@/components/common/StatusTag";
import { toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import type { AppTabProps } from "../types";
import { formatSize } from "./format";
import {
  useInstallLocalModelMutation,
  useLocalModelsQuery,
  useSetLocalModelEnabledMutation,
  useUninstallLocalModelMutation,
  useUploadLocalModelMutation,
  type AdminLocalModelCatalogItem,
} from "./local-models-api";
import "./local-models.css";

/** 下载路线为空 = 自动换源（服务端逐源重试）。 */
const AUTO_SOURCE = "";

const PHASE_LABEL: Record<string, string> = { downloading: "下载中", verifying: "校验中" };

/**
 * 应用管理「本地模型」页签：安装 / 上传 / 卸载 / 启停平台级权重，并展示当前配额。
 *
 * 权重是平台级资源（不按用户隔离）：这里装好后，Web 与桌面用户的画布工具都能用
 * 服务端执行节点跑超分/补帧等处理。安装、卸载、启停都写审计。
 *
 * 安装是异步任务：请求只做同步校验，依赖闭包由服务端按「缺失依赖 → 主模型」安装，
 * 进度随列表响应下发；闭包内任一模型的行都禁用动作，失败可换源重试。
 */
export function LocalModelsTab({ app }: AppTabProps) {
  const list = useLocalModelsQuery(app.id);
  const install = useInstallLocalModelMutation(app.id);
  const uploadModel = useUploadLocalModelMutation(app.id);
  const remove = useUninstallLocalModelMutation(app.id);
  const setEnabled = useSetLocalModelEnabledMutation(app.id);
  const [busyModel, setBusyModel] = useState<string | null>(null);
  const [sourceIds, setSourceIds] = useState<Record<string, string>>({});
  const fileInput = useRef<HTMLInputElement>(null);
  const uploadTarget = useRef<AdminLocalModelCatalogItem | null>(null);

  const records = new Map((list.data?.models ?? []).map((item) => [item.model_id, item]));
  const catalog = list.data?.catalog ?? [];
  const rows = catalog.filter((item) => !item.internal);
  const installs = list.data?.installs ?? [];
  const quota = list.data?.quota;
  const nameOf = (id: string): string => catalog.find((item) => item.id === id)?.displayName ?? id;

  async function startInstall(item: AdminLocalModelCatalogItem) {
    setBusyModel(item.id);
    try {
      await install.mutateAsync({ modelId: item.id, sourceId: sourceIds[item.id] || undefined });
      toastOk(`已开始安装「${item.displayName}」`);
    } catch (error) {
      toastApiError(error, "安装失败");
    } finally {
      setBusyModel(null);
    }
  }

  async function uploadFile(event: ChangeEvent<HTMLInputElement>) {
    const file = event.target.files?.[0];
    const item = uploadTarget.current;
    event.target.value = "";
    uploadTarget.current = null;
    if (!file || !item) return;
    setBusyModel(item.id);
    try {
      await uploadModel.mutateAsync({ modelId: item.id, file });
      toastOk(`已上传并校验「${item.displayName}」`);
    } catch (error) {
      toastApiError(error, "上传失败");
    } finally {
      setBusyModel(null);
    }
  }

  async function uninstall(item: AdminLocalModelCatalogItem) {
    const ok = await confirmDialog({
      title: "卸载本地模型",
      body: `卸载后「${item.displayName}」的权重文件会被删除，依赖它的模型将无法执行。`,
      okText: "卸载",
      okVariant: "danger",
    });
    if (!ok) return;
    setBusyModel(item.id);
    try {
      await remove.mutateAsync(item.id);
      toastOk("已卸载");
    } catch (error) {
      toastApiError(error, "卸载失败");
    } finally {
      setBusyModel(null);
    }
  }

  async function toggle(item: AdminLocalModelCatalogItem, enabled: boolean) {
    setBusyModel(item.id);
    try {
      await setEnabled.mutateAsync({ modelId: item.id, enabled });
      toastOk(enabled ? "已启用" : "已停用");
    } catch (error) {
      toastApiError(error, "操作失败");
    } finally {
      setBusyModel(null);
    }
  }

  return (
    <div className="tab-panel">
      <div className="lm-toolbar">
        <div className="lm-stat">
          <span>
            已安装 <b className="mono">{records.size}</b>
          </span>
          <span>
            可安装 <b className="mono">{rows.length}</b>
          </span>
          {quota ? (
            <span>
              配额：每用户并发 <b className="mono">{quota.concurrency}</b> · 单作业{" "}
              <b className="mono">{Math.round(quota.job_seconds / 60)}</b> 分钟 · 每日{" "}
              <b className="mono">{quota.daily_minutes}</b> 分钟
            </span>
          ) : null}
        </div>
        <button type="button" onClick={() => void list.refetch()} disabled={list.isFetching}>
          刷新
        </button>
      </div>

      {list.isPending ? (
        <EmptyState variant="loading" title="加载中…" />
      ) : list.isError ? (
        <EmptyState variant="error" title="本地模型列表加载失败" desc="请稍后重试" />
      ) : rows.length === 0 ? (
        <EmptyState title="当前平台没有可安装的本地模型" desc="服务端目录里没有适配本机平台的权重。" />
      ) : (
        <div className="table-wrap">
          <div className="lm-row lm-row--head">
            <span>模型</span>
            <span>版本</span>
            <span>体积</span>
            <span>下载路线</span>
            <span>状态</span>
            <span />
          </div>
          {rows.map((item) => {
            const record = records.get(item.id);
            const missing = item.requires.filter((part) => !records.get(part)?.enabled);
            const busy = busyModel === item.id;
            // 进行中的任务（闭包内任一模型都算）；失败条目不占键，可直接换源重试。
            const running = installs.find(
              (entry) => entry.phase !== "failed" && entry.modelIds.includes(item.id),
            );
            const failed = installs.find(
              (entry) => entry.phase === "failed" && entry.modelId === item.id,
            );
            const locked = busy || Boolean(running);
            const isTarget = running?.modelId === item.id;
            const percent =
              running && running.total > 0
                ? Math.min(100, Math.round((running.received / running.total) * 100))
                : 0;
            return (
              <Fragment key={item.id}>
                <div className="lm-row" data-testid="local-model-row">
                  <span className="lm-row__name" title={`${item.displayName}（${item.fileName}）`}>
                    {item.displayName}
                    <small className="mono">{item.id}</small>
                  </span>
                  <span className="mono">{record?.version ?? item.version}</span>
                  <span className="mono">{formatSize(item.size)}</span>
                  <span>
                    <Select
                      aria-label={`${item.displayName} 下载路线`}
                      items={[
                        [AUTO_SOURCE, "自动（失败自动换源）"],
                        ...item.sources.map(
                          (source): [string, string] => [source.id, source.label],
                        ),
                      ]}
                      value={sourceIds[item.id] ?? AUTO_SOURCE}
                      disabled={locked}
                      onChange={(event) =>
                        setSourceIds((previous) => ({ ...previous, [item.id]: event.target.value }))
                      }
                    />
                  </span>
                  <span>
                    {record?.enabled ? (
                      <Tag tone="success">已安装</Tag>
                    ) : record ? (
                      <Tag tone="gray">已停用</Tag>
                    ) : missing.length ? (
                      <Tag tone="warning" title={missing.map(nameOf).join("、")}>
                        缺组成文件
                      </Tag>
                    ) : (
                      <Tag tone="gray">未安装</Tag>
                    )}
                  </span>
                  <span className="lm-row__actions">
                    {busy ? <span className="mono">处理中…</span> : null}
                    <button type="button" disabled={locked} onClick={() => void startInstall(item)}>
                      {record ? "重新安装" : "安装"}
                    </button>
                    {!record ? (
                      <button
                        type="button"
                        disabled={locked}
                        onClick={() => {
                          uploadTarget.current = item;
                          fileInput.current?.click();
                        }}
                      >
                        上传
                      </button>
                    ) : (
                      <>
                        <button
                          type="button"
                          disabled={locked}
                          onClick={() => void toggle(item, !record.enabled)}
                        >
                          {record.enabled ? "停用" : "启用"}
                        </button>
                        <button
                          type="button"
                          className="danger"
                          disabled={locked}
                          onClick={() => void uninstall(item)}
                        >
                          卸载
                        </button>
                      </>
                    )}
                  </span>
                </div>
                {running && isTarget ? (
                  <div className="lm-progress" data-testid="local-model-progress">
                    <div className="progress">
                      <i style={{ width: `${percent}%` }} />
                    </div>
                    <span className="mono">
                      {formatSize(running.received)} / {formatSize(running.total)} ·{" "}
                      {PHASE_LABEL[running.phase] ?? running.phase} · {percent}%
                    </span>
                    {running.current && running.current !== running.modelId ? (
                      <span>正在下载依赖：{nameOf(running.current)}</span>
                    ) : null}
                  </div>
                ) : null}
                {running && !isTarget ? (
                  <div className="lm-progress" data-testid="local-model-progress">
                    <span>随「{nameOf(running.modelId)}」安装中</span>
                    {running.current === item.id ? <span className="mono">正在下载本依赖</span> : null}
                  </div>
                ) : null}
                {!running && failed ? (
                  <div className="lm-progress lm-progress--failed" data-testid="local-model-progress">
                    <span>安装失败：{failed.error}</span>
                    <span>可换下载路线后重试</span>
                  </div>
                ) : null}
              </Fragment>
            );
          })}
        </div>
      )}
      <input ref={fileInput} type="file" hidden onChange={(event) => void uploadFile(event)} />
    </div>
  );
}
