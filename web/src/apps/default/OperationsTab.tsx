import { useEffect, useRef, useState } from "react";

import { EmptyState } from "@/components/common/EmptyState";
import { Field } from "@/components/common/Field";
import { Select } from "@/components/common/Select";
import { toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import { useAdminAppOperationsQuery, useSaveAppOperationsMutation } from "@/lib/api";
import { formatMoney } from "@/lib/format";
import type { AdminAppItem, AdminAppOperations, AdminAppOperationsPayload } from "@/types";
import type { AppTabProps } from "../types";

/**
 * 应用「运营」页签：自定义模型使用策略。
 *
 * 级联配置：关闭 / 全部开放 / 按用户组开放。
 * 策略以服务端为准，桌面端只消费最终布尔结果；构建期环境变量已彻底移除。
 */
export function OperationsTab({ app, onDirtyChange }: AppTabProps) {
  const q = useAdminAppOperationsQuery(app.id);
  if (q.isPending) return <EmptyState variant="loading" title="加载中…" />;
  if (q.isError || !q.data) return <EmptyState variant="error" title="运营配置加载失败" />;
  return (
    <OperationsForm key={app.id} app={app} initial={q.data} onDirtyChange={onDirtyChange} />
  );
}

function payloadOf(v: AdminAppOperations): AdminAppOperationsPayload {
  return { mode: v.mode, min_group: v.mode === "group" ? v.min_group : "" };
}

function OperationsForm({
  app,
  initial,
  onDirtyChange,
}: {
  app: AdminAppItem;
  initial: AdminAppOperations;
  onDirtyChange?: (dirty: boolean) => void;
}) {
  const [form, setForm] = useState<AdminAppOperationsPayload>(() => payloadOf(initial));
  const [base, setBase] = useState<AdminAppOperationsPayload>(() => payloadOf(initial));
  const save = useSaveAppOperationsMutation();

  const dirty = form.mode !== base.mode || form.min_group !== base.min_group;
  const reported = useRef(dirty);
  useEffect(() => {
    if (reported.current === dirty) return;
    reported.current = dirty;
    onDirtyChange?.(dirty);
  }, [dirty, onDirtyChange]);

  const groupDisabled = !initial.group_upgrade_enabled;
  const needsGroup = form.mode === "group";
  const groups = initial.groups;
  const invalid = needsGroup && (groupDisabled || groups.length === 0 || !form.min_group);

  // 关闭「按用户组开放」时不在下拉里提供该选项；历史配置仍是 group 时
  // 只保留一个不可切换回去的当前值，避免表单显示空白。
  const modeItems: [string, string][] = [
    ["off", "关闭（所有用户不可用）"],
    ["all", "全部开放（登录用户均可使用）"],
  ];
  if (!groupDisabled || form.mode === "group") {
    modeItems.push([
      "group",
      groupDisabled ? "按用户组开放（分组升级未开启）" : "按用户组开放",
    ]);
  }

  const changeMode = (mode: AdminAppOperationsPayload["mode"]) => {
    setForm((prev) => {
      if (mode !== "group") return { mode, min_group: "" };
      const first = groups[0]?.name ?? "";
      return { mode, min_group: prev.min_group || first };
    });
  };

  const submit = () => {
    if (!dirty || save.isPending || invalid) return;
    save.mutate(
      { id: app.id, payload: { mode: form.mode, min_group: form.mode === "group" ? form.min_group : "" } },
      {
        onSuccess: (next) => {
          const p = payloadOf(next);
          setBase(p);
          setForm(p);
          toastOk("运营配置已保存");
        },
        onError: (err) => toastApiError(err, "保存失败"),
      },
    );
  };

  const reset = () => setForm(base);

  return (
    <div className="tab-panel app-ops">
      <section className="card">
        <h3 className="blk-title">自定义模型</h3>
        <p className="muted">
          控制桌面端自定义模型的可用范围（任意厂商接入、自定义插件与适配器、ComfyUI 本机服务）。
          配置以服务端为准，保存后终端自动生效，无需重启客户端。
        </p>

        <Field
          label="使用范围"
          tip="关闭后所有用户都看不到自定义模型入口；全部开放对所有登录用户生效；按用户组开放会在用户升级到所选分组后自动开放。管理员与普通用户同一策略。"
        >
          <Select
            value={form.mode}
            onChange={(e) => changeMode(e.target.value as AdminAppOperationsPayload["mode"])}
            items={modeItems}
          />
        </Field>

        {needsGroup ? (
          <Field
            label="最低用户组"
            hint={
              groupDisabled
                ? "分组升级未开启，暂时无法按用户组开放。"
                : groups.length === 0
                  ? "没有可用的用户组档位，请先配置分组升级阈值。"
                  : undefined
            }
            hintWarn
          >
            <Select
              value={form.min_group}
              onChange={(e) => setForm({ mode: "group", min_group: e.target.value })}
              disabled={groupDisabled || groups.length === 0}
              items={groups.map((g) => [
                g.name,
                `${g.name} · 累计充值 ≥ ${formatMoney(g.threshold)}`,
              ])}
            />
          </Field>
        ) : null}

        {needsGroup && !groupDisabled ? (
          <p className="muted">用户当前分组达到所选档位后自动开放；降档后随之关闭。</p>
        ) : null}

        {groupDisabled ? (
          <div className="alert-banner warn">
            未开启用户分组升级，无法选择按用户组开放。请先到「系统配置 → 计费」开启后再试。
          </div>
        ) : null}

        <div className="site-tab-foot">
          <span className={dirty ? "site-tab-foot__hint is-on" : "site-tab-foot__hint"}>
            {dirty ? "本页有未保存改动" : "本页已保存"}
          </span>
          <button type="button" className="btn btn-ghost btn-sm" onClick={reset} disabled={!dirty || save.isPending}>
            还原本页
          </button>
          <button
            type="button"
            className="btn btn-primary btn-sm"
            onClick={submit}
            disabled={!dirty || save.isPending || invalid}
          >
            {save.isPending ? "保存中…" : "保存本页"}
          </button>
        </div>
      </section>
    </div>
  );
}
