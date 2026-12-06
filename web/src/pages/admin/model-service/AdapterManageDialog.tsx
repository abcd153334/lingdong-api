import { useEffect, useState } from "react";
import { toast } from "sonner";

import { Dialog } from "@/components/common/Dialog";
import { EmptyState } from "@/components/common/EmptyState";
import { EntityIcon } from "@/components/common/EntityIcon";
import { Field } from "@/components/common/Field";
import { IconPicker } from "@/components/common/IconPicker";
import { Input } from "@/components/common/Input";
import { btnClass } from "@/components/common/PageHead";
import { SwitchRow } from "@/components/common/SwitchRow";
import { Textarea } from "@/components/common/Textarea";
import { confirmDialog } from "@/components/common/ConfirmDialog";
import {
  useAdapterSpecImpactQuery,
  useAdminAdapterSpecQuery,
  useDeleteAdapterSpecMutation,
  useUpdateAdapterSpecMutation,
} from "@/lib/api";
import { ApiError } from "@/lib/apiClient";
import type { AdapterInfo } from "@/types";

import { channelStatusLabel } from "./grouping";

interface FormState {
  id: number;
  label: string;
  vendor: string;
  icon: string;
  iconUrl: string;
  specText: string;
  enabled: boolean;
  version: number;
}

function errorText(err: unknown): string {
  if (err instanceof ApiError && err.code === 409) {
    return `${err.message}（规格已被他人修改，请关闭后重新打开）`;
  }
  return err instanceof Error ? err.message : "操作失败，请重试";
}

/**
 * 自建适配器管理弹窗。
 *
 * 只服务 adapter_specs（内置适配器是 Go 代码，列表不渲染入口）。
 * 名称、图标、启停、代码在同一个 PUT 里提交：状态单独走 PATCH 会让
 * version 被改两次，用户在代码编辑中途切一下启停就会保存失败。
 */
export function AdapterManageDialog({
  adapter,
  onClose,
}: {
  adapter: AdapterInfo | null;
  onClose: () => void;
}) {
  const specId = adapter?.spec_id ?? null;
  const detailQ = useAdminAdapterSpecQuery(specId);
  const impactQ = useAdapterSpecImpactQuery(specId);
  const update = useUpdateAdapterSpecMutation();
  const del = useDeleteAdapterSpecMutation();

  const detail = detailQ.data?.item;
  const impact = impactQ.data?.impact;
  const [form, setForm] = useState<FormState | null>(null);
  const [error, setError] = useState("");

  // 换适配器 / 关闭时先清空草稿；详情到达后再按服务端值初始化一次。
  useEffect(() => {
    setForm(null);
    setError("");
  }, [specId]);

  useEffect(() => {
    if (!detail || detail.id !== specId) return;
    setForm((prev) =>
      prev?.id === detail.id
        ? prev
        : {
            id: detail.id,
            label: detail.label,
            vendor: detail.vendor,
            icon: detail.icon ?? "",
            iconUrl: detail.icon_url ?? "",
            specText: JSON.stringify(detail.spec ?? {}, null, 2),
            enabled: detail.status === 1,
            version: detail.version,
          },
    );
  }, [detail, specId]);

  const canDelete =
    !!form && !!impact && impact.channel_count === 0 && !impactQ.isFetching && !del.isPending;

  const handleSave = () => {
    if (!form) return;
    if (!form.label.trim()) {
      setError("名称不能为空");
      return;
    }
    let parsed: unknown;
    try {
      parsed = JSON.parse(form.specText);
    } catch (err) {
      setError(`代码不是合法 JSON：${err instanceof Error ? err.message : "请检查语法"}`);
      return;
    }
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      setError("适配器代码必须是一个 JSON 对象");
      return;
    }
    setError("");
    update.mutate(
      {
        id: form.id,
        body: {
          label: form.label.trim(),
          vendor: form.vendor,
          status: form.enabled ? 1 : 2,
          version: form.version,
          spec: parsed as Record<string, unknown>,
          icon: form.icon,
        },
      },
      {
        onSuccess: () => {
          toast.success("已保存");
          onClose();
        },
        onError: (err) => setError(errorText(err)),
      },
    );
  };

  const handleDelete = async () => {
    if (!form || !impact || impact.channel_count > 0) return;
    const ok = await confirmDialog({
      title: "删除适配器",
      body: (
        <div>
          将物理删除适配器 <b>{form.label}</b>（{adapter?.id}），此操作不可恢复。
        </div>
      ),
      okText: "删除",
      okVariant: "danger",
    });
    if (!ok) return;
    del.mutate(form.id, {
      onSuccess: () => {
        toast.success("适配器已删除");
        onClose();
      },
      onError: (err) => {
        setError(errorText(err));
        // 弹窗打开后可能新增了渠道：刷新引用清单，避免继续显示“可删除”。
        void impactQ.refetch();
      },
    });
  };

  return (
    <Dialog
      open={!!adapter}
      onClose={onClose}
      title={adapter ? `管理适配器 · ${adapter.label}` : "管理适配器"}
      size="xl"
      closeButton
      footerStart={
        <button
          type="button"
          className={btnClass("ghost-danger")}
          disabled={!canDelete}
          title={
            impact && impact.channel_count > 0
              ? "仍有渠道引用，请先删除或改绑渠道"
              : "物理删除该适配器"
          }
          onClick={() => void handleDelete()}
        >
          {del.isPending ? "删除中…" : "删除适配器"}
        </button>
      }
      actions={[
        { label: "取消", onClick: onClose },
        {
          label: update.isPending ? "保存中…" : "保存",
          variant: "primary",
          disabled: !form || update.isPending,
          onClick: handleSave,
        },
      ]}
    >
      {detailQ.isLoading ? (
        <EmptyState variant="loading" title="加载中…" />
      ) : detailQ.isError ? (
        <EmptyState
          variant="error"
          title="加载适配器失败"
          desc={detailQ.error instanceof Error ? detailQ.error.message : undefined}
          action={
            <button type="button" className="btn btn-sm" onClick={() => void detailQ.refetch()}>
              重试
            </button>
          }
        />
      ) : form ? (
        <div className="form-grid">
          <Field
            label="标识"
            tip="创建后不可修改；渠道通过 spec:<slug> 引用它。"
          >
            <Input value={adapter?.id ?? ""} readOnly disabled />
          </Field>

          <Field
            label="名称"
            req
            tip="管理台展示名，以本输入框为准；代码里的 label 会在保存时同步覆盖。"
          >
            <Input
              value={form.label}
              onChange={(e) => setForm((prev) => (prev ? { ...prev, label: e.target.value } : prev))}
            />
          </Field>

          <Field label="图标">
            <IconPicker
              value={form.icon}
              valueUrl={form.iconUrl}
              name={form.label}
              onChange={(icon) => setForm((prev) => (prev ? { ...prev, icon } : prev))}
            />
          </Field>

          <Field label="启用">
            <SwitchRow
              label=""
              ariaLabel="启用该适配器"
              checked={form.enabled}
              onChange={(enabled) => setForm((prev) => (prev ? { ...prev, enabled } : prev))}
            />
          </Field>

          <Field
            label="适配器代码（JSON 规格）"
            span
            tip="字段语义由服务端校验；slug 必须与上方标识一致，label 以名称字段为准。"
          >
            <Textarea
              className="ms-spec-code"
              rows={14}
              spellCheck={false}
              value={form.specText}
              onChange={(e) =>
                setForm((prev) => (prev ? { ...prev, specText: e.target.value } : prev))
              }
            />
          </Field>

          {error ? <div className="ms-spec-error">{error}</div> : null}

          <div className="ms-spec-impact">
            <div className="ms-spec-impact__title">引用情况</div>
            {impactQ.isError ? (
              <div>
                引用检查失败：
                {impactQ.error instanceof Error ? impactQ.error.message : "请重试"}
                <button
                  type="button"
                  className="btn btn-ghost btn-sm"
                  onClick={() => void impactQ.refetch()}
                >
                  重试
                </button>
              </div>
            ) : impactQ.isLoading ? (
              <div>正在检查引用…</div>
            ) : impact && impact.channel_count === 0 ? (
              <div>暂无渠道引用，可安全删除。</div>
            ) : impact ? (
              <>
                <div>仍有 {impact.channel_count} 个渠道引用，需先删除或改绑：</div>
                <ul>
                  {impact.channels.map((ch) => {
                    const status = channelStatusLabel(ch.status);
                    return (
                      <li key={ch.id}>
                        <EntityIcon size="xs" url={ch.icon_url} name={ch.name} />
                        <span>{ch.name}</span>
                        {status ? <span className="ms-spec-impact__off">{status}</span> : null}
                      </li>
                    );
                  })}
                </ul>
                {impact.models.length ? (
                  <div>受影响模型：{impact.models.map((m) => m.name).join("、")}</div>
                ) : null}
              </>
            ) : null}
          </div>
        </div>
      ) : null}
    </Dialog>
  );
}
