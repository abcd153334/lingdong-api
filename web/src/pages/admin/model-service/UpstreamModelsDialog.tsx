import { useEffect, useMemo, useState } from "react";
import { toast } from "sonner";

import { Checkbox } from "@/components/common/Checkbox";
import { Dialog } from "@/components/common/Dialog";
import { EmptyState } from "@/components/common/EmptyState";
import { Icon } from "@/components/common/Icon";
import { Input } from "@/components/common/Input";
import { Pagination } from "@/components/common/Pagination";
import { Select } from "@/components/common/Select";
import { Tag } from "@/components/common/StatusTag";
import {
  useChannelUpstreamModelsQuery,
  useImportChannelUpstreamModelsMutation,
} from "@/lib/api";
import { ApiError } from "@/lib/apiClient";
import { MODALITY_LABELS } from "@/lib/format";
import { filterUpstreamModels, importRowStatus, isImportable } from "./modelImport";
import type {
  ChannelItem,
  ChannelUpstreamModel,
  ImportUpstreamModelItem,
  Modality,
  VendorItem,
} from "@/types";

const PAGE_SIZE = 20;
const MAX_IMPORT = 100; // 与后端单次上限一致
const MODALITIES = Object.keys(MODALITY_LABELS) as Modality[];

/**
 * 从上游导入模型。
 *
 * 协议（本渠道原生 / OpenAI 兼容）由后端解析：本弹窗只展示建议值，
 * 不在前端复制“谁优先”的规则；需要强制协议时到绑定面板改。
 */
export function UpstreamModelsDialog({
  open,
  channel,
  vendors,
  onClose,
  onImported,
}: {
  open: boolean;
  channel: ChannelItem | null;
  vendors: VendorItem[];
  onClose: () => void;
  onImported: () => void;
}) {
  const q = useChannelUpstreamModelsQuery(open ? channel?.id ?? null : null, open);
  const importMut = useImportChannelUpstreamModelsMutation();
  const [keyword, setKeyword] = useState("");
  const [page, setPage] = useState(1);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [modalities, setModalities] = useState<Record<string, Modality>>({});
  const [modelIDs, setModelIDs] = useState<Record<string, string>>({});
  const [vendor, setVendor] = useState("");
  const [failures, setFailures] = useState<{ upstream_model: string; reason: string }[]>([]);
  const [skipped, setSkipped] = useState<{ upstream_model: string; reason: string }[]>([]);

  const items = q.data?.items ?? [];

  useEffect(() => {
    if (!open) return;
    setKeyword("");
    setPage(1);
    setSelected(new Set());
    setModalities({});
    setModelIDs({});
    setFailures([]);
    setSkipped([]);
    setVendor("");
  }, [open, channel?.id]);

  // 等上游列表就绪后再按 owned_by 精确匹配；匹配不到就留空让管理员选，
  // 不再默认取 vendors[0]（会把新模型静默挂到错误供应商）。
  useEffect(() => {
    if (!open || vendor || !q.data) return;
    const owner = (items.find((it) => !it.binding_exists)?.owned_by ?? "").toLowerCase();
    const matched = owner ? vendors.find((v) => v.id.toLowerCase() === owner) : undefined;
    if (matched) setVendor(matched.id);
  }, [open, q.data, items, vendors, vendor]);

  const filtered = useMemo(() => filterUpstreamModels(items, keyword), [items, keyword]);

  useEffect(() => {
    setPage(1);
  }, [keyword]);

  const pageRows = useMemo(() => {
    const start = (page - 1) * PAGE_SIZE;
    return filtered.slice(start, start + PAGE_SIZE);
  }, [filtered, page]);

  const idCount = useMemo(() => {
    const count = new Map<string, number>();
    for (const it of items) {
      if (it.binding_exists) continue;
      const id = modelIDs[it.id] ?? it.suggested_model_id;
      if (!id) continue;
      count.set(id, (count.get(id) ?? 0) + 1);
    }
    return count;
  }, [items, modelIDs]);

  const importable = (it: ChannelUpstreamModel) => {
    const id = modelIDs[it.id] ?? it.suggested_model_id;
    return isImportable(it, id, (idCount.get(id) ?? 0) > 1);
  };

  const toggle = (it: ChannelUpstreamModel, on: boolean) => {
    setSelected((prev) => {
      if (on && !prev.has(it.id) && prev.size >= MAX_IMPORT) {
        toast.error(`单次最多导入 ${MAX_IMPORT} 个模型，请分批提交`);
        return prev;
      }
      const next = new Set(prev);
      if (on) next.add(it.id);
      else next.delete(it.id);
      return next;
    });
  };

  const pageImportable = pageRows.filter(importable);
  const allPageSelected = pageImportable.length > 0 && pageImportable.every((it) => selected.has(it.id));

  const toggleAllPage = (on: boolean) => {
    setSelected((prev) => {
      const next = new Set(prev);
      if (!on) {
        for (const it of pageImportable) next.delete(it.id);
        return next;
      }
      let capped = false;
      for (const it of pageImportable) {
        if (next.size >= MAX_IMPORT) {
          capped = true;
          break;
        }
        next.add(it.id);
      }
      if (capped) toast.error(`单次最多导入 ${MAX_IMPORT} 个模型，请分批提交`);
      return next;
    });
  };

  const payloadOf = (it: ChannelUpstreamModel): ImportUpstreamModelItem => ({
    upstream_model: it.id,
    model_id: modelIDs[it.id] ?? it.suggested_model_id,
    display_name: it.name !== it.id ? it.name : undefined,
    modality: modalities[it.id] ?? it.suggested_modality,
  });

  const runImport = (list: ChannelUpstreamModel[]) => {
    if (!channel) return;
    if (list.some((it) => it.model_exists === false) && !vendor) {
      toast.error("新建模型需要先选择供应商");
      return;
    }
    importMut.mutate(
      { channelId: channel.id, vendor, items: list.map(payloadOf) },
      {
        onSuccess: (res) => {
          const skippedRows = res.skipped ?? [];
          setFailures(res.failed);
          setSkipped(skippedRows);
          // 新建与“绑定已有模型”的语义不同：前者是停用待定价草稿，后者沿用原模型状态。
          const parts: string[] = [];
          if (res.created.length > 0) parts.push(`新建 ${res.created.length} 个（停用，待定价）`);
          if (res.bound.length > 0) parts.push(`绑定已有模型 ${res.bound.length} 个`);
          if (parts.length > 0) toast.success(`已导入：${parts.join("；")}`);
          if (skippedRows.length > 0) {
            toast.warning(`已跳过 ${skippedRows.length} 个已绑定本渠道的模型`);
          }
          for (const w of res.warnings ?? []) toast.warning(w);
          onImported();
          if (res.failed.length === 0 && skippedRows.length === 0) onClose();
          else void q.refetch();
        },
        onError: (e) => {
          setFailures([]);
          toast.error(e instanceof ApiError ? e.message : "导入失败，请稍后重试");
        },
      },
    );
  };

  const single = (it: ChannelUpstreamModel) => runImport([it]);
  const selectedRows = items.filter((it) => selected.has(it.id) && importable(it));
  const channelDisabled = channel?.status !== 1;
  const needVendor = selectedRows.some((it) => !it.model_exists);
  const vendorMissing = needVendor && !vendor;

  return (
    <Dialog
      open={open}
      // 导入在途时不允许关闭：否则旧请求的回调会写进已重开的弹窗。
      onClose={() => {
        if (!importMut.isPending) onClose();
      }}
      title={channel ? `从上游导入模型 · ${channel.name}` : "从上游导入模型"}
      size="xl"
      actions={[
        { label: "取消", onClick: onClose, disabled: importMut.isPending },
        {
          label: `导入选中（${selectedRows.length}）`,
          variant: "primary",
          disabled: selectedRows.length === 0 || importMut.isPending || channelDisabled || vendorMissing,
          onClick: () => runImport(selectedRows),
        },
      ]}
    >
      {!open ? null : (
        <div className="ms-pull">
          {channel?.status !== 1 ? (
            <div className="alert-banner warn" role="status">
              渠道已停用：当前只可查看上游列表，启用渠道后才能导入模型。
            </div>
          ) : null}

          {vendors.length === 0 ? (
            <div className="alert-banner warn" role="status">
              没有可用供应商：新建模型前请先在模型页创建供应商。
            </div>
          ) : null}

          {failures.length > 0 ? (
            <div className="alert-banner warn" role="status">
              <span>
                <b>{failures.length} 条导入失败</b>
                <ul>
                  {failures.slice(0, 5).map((f) => (
                    <li key={f.upstream_model}>
                      {f.upstream_model}：{f.reason}
                    </li>
                  ))}
                </ul>
              </span>
            </div>
          ) : null}

          {skipped.length > 0 ? (
            <div className="alert-banner warn" role="status">
              <span>
                <b>{skipped.length} 条已绑定本渠道，已跳过</b>
                <ul>
                  {skipped.slice(0, 5).map((f) => (
                    <li key={f.upstream_model}>
                      {f.upstream_model}：{f.reason}
                    </li>
                  ))}
                </ul>
              </span>
            </div>
          ) : null}

          <div className="ms-pull__tools">
            <button
              type="button"
              className="btn btn-sm ms-pull__refresh"
              disabled={q.isFetching}
              onClick={() => void q.refetch()}
            >
              <Icon name="refresh" size={14} />
              刷新
            </button>
            <Input
              aria-label="搜索上游模型"
              className="ms-pull__search"
              placeholder="搜索模型 ID / 名称 / 归属"
              value={keyword}
              onChange={(e) => setKeyword(e.target.value)}
            />
            <Select
              aria-label="供应商"
              className="ms-pull__vendor"
              value={vendor}
              onChange={(e) => setVendor(e.target.value)}
              items={vendors.map((v) => [v.id, v.name || v.id] as [string, string])}
            />
            <Checkbox
              ariaLabel="全选本页"
              checked={allPageSelected}
              disabled={pageImportable.length === 0}
              onChange={toggleAllPage}
            />
            <span className="small muted ms-pull__count">已选 {selectedRows.length}</span>
          </div>

          {q.isLoading ? (
            <EmptyState variant="loading" title="正在拉取上游模型…" />
          ) : q.isError ? (
            <EmptyState
              variant="error"
              title="拉取失败"
              desc={q.error instanceof ApiError ? q.error.message : "上游没有返回模型列表，可关闭后使用「新建模型」手动添加。"}
              action={
                <button type="button" className="btn" onClick={() => void q.refetch()}>
                  重试
                </button>
              }
            />
          ) : filtered.length === 0 ? (
            <EmptyState title="没有可导入的模型" desc="上游返回了空列表，或搜索没有命中。" />
          ) : (
            <>
              <div className="ms-pull__list">
                {pageRows.map((it) => {
                  const id = modelIDs[it.id] ?? it.suggested_model_id;
                  const duplicate = (idCount.get(id) ?? 0) > 1;
                  const status = importRowStatus(it, id, duplicate);
                  const disabled = status === "bound" || status === "duplicate";
                  return (
                    <div key={it.id} className={`ms-pull-row${disabled ? " ms-pull-row--done" : ""}`}>
                      <Checkbox
                        ariaLabel={`选择 ${it.id}`}
                        checked={selected.has(it.id) && !disabled}
                        disabled={disabled}
                        onChange={(on) => toggle(it, on)}
                      />
                      <div className="ms-pull-row__model">
                        <div className="mono">{it.id}</div>
                        <div className="small muted">
                          {it.name !== it.id ? `${it.name} · ` : ""}
                          {it.owned_by || "未知归属"}
                        </div>
                      </div>
                      <Select
                        aria-label={`${it.id} 类型`}
                        value={modalities[it.id] ?? it.suggested_modality}
                        disabled={it.model_exists}
                        onChange={(e) =>
                          setModalities((prev) => ({ ...prev, [it.id]: e.target.value as Modality }))
                        }
                        items={MODALITIES.map((m) => [m, MODALITY_LABELS[m]] as [string, string])}
                      />
                      <Input
                        aria-label={`${it.id} 平台模型 ID`}
                        className="mono"
                        value={id}
                        disabled={it.model_exists}
                        onChange={(e) => setModelIDs((prev) => ({ ...prev, [it.id]: e.target.value }))}
                      />
                      <div className="ms-pull-row__tag">
                        {status === "bound" ? (
                          <Tag tone="gray">已绑定本渠道</Tag>
                        ) : status === "duplicate" ? (
                          <Tag tone="danger">{id ? "平台 ID 冲突" : "需填写平台 ID"}</Tag>
                        ) : status === "existing" ? (
                          <Tag tone="gray">绑定已有模型</Tag>
                        ) : status === "supported" ? (
                          <Tag tone="success">可导入</Tag>
                        ) : (
                          <Tag tone="warning" title={it.unsupported_reason}>
                            可能不支持
                          </Tag>
                        )}
                      </div>
                      <button
                        type="button"
                        className="btn btn-sm"
                        disabled={
                          disabled ||
                          importMut.isPending ||
                          channelDisabled ||
                          (!it.model_exists && !vendor)
                        }
                        onClick={() => single(it)}
                      >
                        {it.model_exists ? "绑定" : "导入"}
                      </button>
                    </div>
                  );
                })}
              </div>
              <Pagination
                total={filtered.length}
                page={page}
                pageSize={PAGE_SIZE}
                onPageChange={setPage}
              />
            </>
          )}
        </div>
      )}
    </Dialog>
  );
}
