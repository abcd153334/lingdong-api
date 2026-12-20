import { useEffect, useRef, useState } from "react";

import { confirmDialog } from "@/components/common/ConfirmDialog";
import { Drawer } from "@/components/common/Drawer";
import { EmptyState } from "@/components/common/EmptyState";
import { Field } from "@/components/common/Field";
import { Textarea } from "@/components/common/Textarea";
import { toastOk } from "@/components/common/Toaster";
import { toastApiError } from "@/lib/apiToast";
import {
  useAdminAppBrandDocQuery,
  useResetAppBrandDocMutation,
  useSaveAppBrandDocMutation,
} from "@/lib/api";
import type { BrandDocKey } from "@/types";
import { BRAND_DOC_META, DOC_MAX_RUNES, runeLen } from "../validation";

/**
 * 协议/关于正文编辑抽屉。
 *
 * `portal` 必须开：它挂在应用管理弹窗内部，而 `.dl-body` 是 overflow:auto 且有
 * transform —— 不 portal 会被直接裁掉。
 */
export function BrandDocEditorDrawer({
  appId,
  docKey,
  open,
  onClose,
}: {
  appId: number;
  docKey: BrandDocKey | null;
  open: boolean;
  onClose: () => void;
}) {
  const meta = docKey ? BRAND_DOC_META.find((d) => d.key === docKey) : null;
  return (
    <Drawer
      open={open && docKey !== null}
      onClose={onClose}
      portal
      title={meta ? `编辑${meta.title}` : "编辑文档"}
    >
      {docKey ? (
        <BrandDocForm appId={appId} docKey={docKey} open={open} onClose={onClose} />
      ) : null}
    </Drawer>
  );
}

function BrandDocForm({
  appId,
  docKey,
  open,
  onClose,
}: {
  appId: number;
  docKey: BrandDocKey;
  open: boolean;
  onClose: () => void;
}) {
  const q = useAdminAppBrandDocQuery(appId, docKey, open);
  const save = useSaveAppBrandDocMutation();
  const reset = useResetAppBrandDocMutation();
  const [content, setContent] = useState("");
  const [error, setError] = useState("");
  const busy = save.isPending || reset.isPending;
  const loadedKey = useRef<string>("");

  // 每次打开或切换文档时回填草稿；用边沿/文档标识判定，避免后台 refetch 冲掉正在输入的内容。
  useEffect(() => {
    if (!open || !q.data) return;
    const stamp = `${appId}:${docKey}`;
    if (loadedKey.current === stamp) return;
    loadedKey.current = stamp;
    setContent(q.data.content);
    setError("");
  }, [open, appId, docKey, q.data]);

  useEffect(() => {
    if (!open) {
      loadedKey.current = "";
      setError("");
    }
  }, [open]);

  const submit = () => {
    const trimmed = content.trim();
    if (!trimmed) {
      setError("文档正文不能为空");
      return;
    }
    if (runeLen(trimmed) > DOC_MAX_RUNES) {
      setError("文档正文不超过 20000 个字符");
      return;
    }
    setError("");
    save.mutate(
      { id: appId, key: docKey, content: trimmed },
      {
        onSuccess: () => {
          toastOk("文档已保存");
          onClose();
        },
        onError: (err) => toastApiError(err, "保存失败"),
      },
    );
  };

  const restoreDefault = async () => {
    const ok = await confirmDialog({
      title: "恢复默认模板？",
      body: "当前自定义正文将被覆盖，恢复为服务端内置通用模板。",
      okText: "恢复默认",
      okVariant: "danger",
    });
    if (!ok) return;
    reset.mutate(
      { id: appId, key: docKey },
      {
        onSuccess: (view) => {
          setContent(view.content);
          setError("");
          toastOk("已恢复默认模板");
        },
        onError: (err) => toastApiError(err, "恢复失败"),
      },
    );
  };

  if (q.isPending) return <EmptyState variant="loading" title="加载中…" />;
  if (q.isError || !q.data) {
    return (
      <EmptyState
        variant="error"
        title="文档加载失败"
        desc="请检查网络后重试"
        action={
          <button type="button" className="btn" onClick={() => void q.refetch()}>
            重试
          </button>
        }
      />
    );
  }

  return (
    <div className="tab-panel">
      <div className="alert-banner info">
        <span>
          当前状态：{q.data.is_default ? "默认模板" : "已自定义"}。正文会通过公开接口下发给终端，
          支持空行分段、`## 小标题`、`- 列表`、`1. 有序列表` 与 `**加粗**`。
        </span>
      </div>

      <Field
        label="正文"
        req
        htmlFor="brand-doc-content"
        labelExtra={
          <span className="small muted">
            {runeLen(content)}/{DOC_MAX_RUNES}
          </span>
        }
        hint={error}
        hintWarn={!!error}
        tip="纯文本/轻量格式，不解析 HTML；未自定义时使用服务端内置通用模板"
      >
        <Textarea
          id="brand-doc-content"
          rows={18}
          value={content}
          onChange={(e) => setContent(e.target.value)}
          placeholder="请输入文档正文…"
        />
      </Field>

      <div className="form-actions">
        <button type="button" className="btn btn-text" onClick={onClose}>
          取消
        </button>
        <button
          type="button"
          className="btn btn-text"
          disabled={busy || q.data.is_default}
          onClick={() => void restoreDefault()}
        >
          {reset.isPending ? "恢复中…" : "恢复默认模板"}
        </button>
        <button type="button" className="btn btn-primary" disabled={busy} onClick={submit}>
          {save.isPending ? "保存中…" : "保存"}
        </button>
      </div>
    </div>
  );
}
