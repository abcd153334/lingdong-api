import { useEffect, useRef, useState } from "react";
import { toast } from "sonner";
import { Dialog, type DialogAction } from "@/components/common/Dialog";
import { confirmDialog } from "@/components/common/ConfirmDialog";
import { ApiError } from "@/lib/apiClient";
import { Input } from "@/components/common/Input";
import {
  useReleaseApplyMutation,
  useReleaseCheckMutation,
  useReleaseDiscardMutation,
  useReleasePrepareMutation,
  useSaveAdminConfigMutation,
} from "@/lib/api";
import { isDevExecutor, releaseConnOf, useReleaseWatch } from "@/lib/useReleaseWatch";
import { APP_VERSION, claimReload } from "@/lib/version";
import type { ReleaseJob, ReleasePhase } from "@/types";

import { ReleaseHero } from "./release/ReleaseHero";
import { ReleaseProgress } from "./release/ReleaseProgress";
import { ReleaseVersionCard } from "./release/ReleaseVersionCard";
import { BLOCKED_HINT, FAIL_HINT, MANIFEST_ERROR, RUNBOOK, terminalView, updaterOutdatedHint } from "./release/phaseCopy";

/** 把清单地址压成 host：错误块要逐源列出，完整 URL 只是噪音。 */
function sourceHost(url: string): string {
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
}

function newRequestID(): string {
  const c = globalThis.crypto;
  if (c && typeof c.randomUUID === "function") return c.randomUUID();
  return `req-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
}

/**
 * 版本更新弹窗。
 *
 * 三条设计约束（也是这次重构的全部理由）：
 * 1. **只认后端 phase**：前端不再维护 STAGES / TERMINAL / 进度阈值 —— 状态机只有一处；
 * 2. **两段式**：下载完停在"已就绪"，重启由人点；下载期间可以关掉弹窗；
 * 3. **刷新只由版本决定**：页面构建版本 ≠ 运行版本才刷，且每版只刷一次
 *    （lib/version.ts）。旧实现拿客户端时间戳和服务端 finished_at 比大小，
 *    时钟一偏就会"更新完刷一次、重开弹窗又刷一次"。
 */
export function ReleaseDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const release = useReleaseWatch();
  // 连接态：决定"重启中"那句话到底是"正在连"还是"后端没起来"。
  const conn = releaseConnOf(release.error, release.dataUpdatedAt);
  const info = release.data;
  const phase: ReleasePhase = info?.phase ?? "preparing";
  const check = useReleaseCheckMutation();
  const prepare = useReleasePrepareMutation();
  const apply = useReleaseApplyMutation();
  const discard = useReleaseDiscardMutation();
  const [force, setForce] = useState(false);

  // 更新源就地可改。它决定"要不要把线上换掉"，放在"看到有没有更新"的地方
  // 比埋在「系统配置」里更贴近使用现场；null = 未编辑，跟随服务端值。
  const saveSrc = useSaveAdminConfigMutation();
  const [srcDraft, setSrcDraft] = useState<string | null>(null);
  // **不回显任何源地址**：这一格是"覆盖官方源"的输入口，不是"当前源"的展示。
  // 把官方地址填进来会让人以为那是他配的，误改后也不知道怎么回到官方源；
  // 把自定义地址填进来则等于把它当默认值，容易在只想改一半时手滑清掉。
  // 所以永远是空输入 + 一句状态提示。
  const srcValue = srcDraft ?? "";
  const srcCustom = info?.manifest?.custom === true;
  const srcDirty = srcDraft !== null;
  const srcInputRef = useRef<HTMLInputElement>(null);
  // 打开弹窗时不要把光标放进「更新源」：它不是每次都要动的东西，
  // 一进来就占住键盘，顺手敲回车就会白白保存一次配置。
  // 用 setTimeout(0) 而不是直接 blur —— 有些浏览器/输入法是在挂载后才给焦点。
  useEffect(() => {
    if (!open) return;
    const t = window.setTimeout(() => {
      if (document.activeElement === srcInputRef.current) srcInputRef.current?.blur();
    }, 0);
    return () => window.clearTimeout(t);
  }, [open]);
  const onSaveSrc = () => {
    saveSrc.mutate(
      { release_manifest_url: srcValue.trim() },
      {
        onSuccess: () => {
          toast.success("已保存，正在按新地址检查");
          setSrcDraft(null);
          void release.refetch();
        },
        onError: (err) => toast.error((err as ApiError)?.message || "保存失败"),
      },
    );
  };

  // 本地开发执行器（dev）：更新成功**不自动刷新** —— 前后端各自启动，整页刷新
  // 会打断本地 vite dev server 的 HMR。改为给一个显式"刷新页面"按钮（见底部动作区）。
  const devExecutor = isDevExecutor(info);

  const manifest = info?.manifest;
  const staged = info?.staged;
  // ready 的主按钮依赖 active_job：它不是可从 staged 推断的字段，
  // 读不到时禁用按钮，避免 onApply(null) 静默什么都不做。
  const activeJob = info?.update.active_job ?? null;
  const curVer = info?.current.version ?? APP_VERSION;
  const latestVer = manifest?.latest?.version ?? "";
  const notes = manifest?.latest?.notes ?? "";
  const running = info?.running_tasks ?? 0;
  // force 只对"当前这次被拒"生效：换版本或提交成功后必须清掉，
  // 否则下一次正常下载会带着隐形 force，绕过服务端的安全闸。
  useEffect(() => setForce(false), [latestVer]);
  // 进度**只有一个来源**（`/admin/system/release`）。
  //
  // 原来这里还有 `/update/current` 的轮询兜底：两个端点每 2 秒各打一次、
  // 各自都跑一次 Sweep（每条 4 个 UPDATE），而进度是同一份数据 —— 多源合并
  // 除了双倍写入没有任何收益，还会在两份数据短暂不一致时闪烁。
  const progress = info?.progress;

  // ---- 任务记录对账（前端 only） ----
  // 后端不再下发独立的 drift 字段：现有 current.version / agent.current_tag /
  // last_job 已足够表达。只在两边都是正式版本号时比较，避免 dev 构建
  // （dev+短提交号）与任务 tag 必然不同造成长期误报。
  const TAG_RE = /^v\d+\.\d+\.\d+/;
  const lastJob = info?.update.last_job ?? null;
  const runningTag = devExecutor
    ? (info?.current.version ?? "")
    : (info?.agent.current_tag ?? "");
  const drift =
    !!lastJob &&
    lastJob.status === "success" &&
    TAG_RE.test(runningTag) &&
    TAG_RE.test(lastJob.target_tag) &&
    !runningTag.startsWith(lastJob.target_tag) &&
    !lastJob.target_tag.startsWith(runningTag);

  // ---- 刷新判据：版本不等 + 每版一次 ----
  // 生产（agent 执行器）更新成功后自动整页刷新，换掉旧 JS chunk；每版只刷一次。
  // 本地（dev 执行器）**不自动刷**：整页刷新会打断 vite dev server，改为下面给按钮。
  const serverVer = info?.current.version ?? "";
  useEffect(() => {
    if (!serverVer) return;
    if (devExecutor) return;
    if (claimReload(APP_VERSION, serverVer)) window.location.reload();
  }, [serverVer, devExecutor]);

  // 自动检查已统一由 useReleaseWatch 在页面加载/数据过期时发起；弹窗只保留
  // blocked 状态下的手动「重新检查」，不再承担“让侧栏红点亮起来”的职责。
  useEffect(() => {
    if (!open) setForce(false);
  }, [open]);

  const onDownload = async (tag: string) => {
    if (!tag) return;
    const ok = await confirmDialog({
      title: `下载 ${tag}？`,
      body: (
        <div className="small">
          <p>下载与校验在后台进行，可以关闭这个弹窗继续使用。</p>
          <p>下载完成后会再询问你是否重启；重启前会自动备份数据库。</p>
        </div>
      ),
      okText: "开始下载",
    });
    if (!ok) return;
    prepare.mutate(
      { target_tag: tag, request_id: newRequestID(), force },
      {
        onSuccess: () => {
          setForce(false);
          toast.success("已开始下载");
        },
        onError: (err) => {
          const e = err as ApiError;
          // 被"同版本刚失败过 / 降级"挡下时给一次显式强制机会；程序离线不给。
          if (
            e?.errorCode === "release_update_blocked" &&
            !String(e.message ?? "").includes("更新程序")
          ) {
            setForce(true);
          }
          toast.error(e?.message || "提交失败");
        },
      },
    );
  };

  const onApply = async (job: ReleaseJob | null) => {
    if (!job) return;
    const ok = await confirmDialog({
      title: `重启并更新到 ${job.target_tag}？`,
      body: (
        <div className="small">
          <p>
            {devExecutor
              ? "会先备份数据库，再在本机切换代码并重启服务；中断约 1 分钟。"
              : "会先备份数据库，再切换容器；服务中断约 1 分钟，期间页面可能断连。"}
          </p>
          <p>新版本启动失败会自动退回原版本。</p>
          {running > 0 ? <p>当前有 {running} 个任务在运行，重启会打断它们的连接。</p> : null}
        </div>
      ),
      okText: "重启并更新",
      okVariant: "danger",
    });
    if (!ok) return;
    apply.mutate(
      { job_id: job.id, confirm_tag: job.target_tag },
      {
        onSuccess: () => toast.success("正在重启，请稍候"),
        onError: (err) => toast.error((err as ApiError)?.message || "提交失败"),
      },
    );
  };

  // 「重新读取状态」必须有可见反馈：否则点击后界面毫无变化，会被当成"没反应"。
  const onRefresh = async () => {
    try {
      const res = await release.refetch();
      if (res.error) {
        toast.error("读取失败：" + ((res.error as ApiError)?.message || "网络异常"));
        return;
      }
      toast.success("已重新读取");
    } catch (err) {
      toast.error("读取失败：" + ((err as ApiError)?.message || "网络异常"));
    }
  };

  // 丢弃暂存：ready 的排他状态由它解除（stagedTTL 仍是产品策略，不缩短）。
  const onDiscardStaged = async (jobId: number) => {
    const ok = await confirmDialog({
      title: "丢弃已下载的更新包？",
      body: <div className="small">丢弃后需要重新下载（几十秒到几分钟不等）。</div>,
      okText: "丢弃",
      okVariant: "danger",
    });
    if (!ok) return;
    discard.mutate(jobId, {
      onSuccess: () => {
        toast.success("已丢弃暂存更新包");
        void release.refetch();
      },
      onError: (err) => toast.error((err as ApiError)?.message || "操作失败"),
    });
  };

  const onDownloadNewer = async (jobId: number, tag: string) => {
    const ok = await confirmDialog({
      title: "丢弃已下载的更新包？",
      body: <div className="small">丢弃后需要重新下载（几十秒到几分钟不等）。</div>,
      okText: "丢弃并下载新版",
      okVariant: "danger",
    });
    if (!ok) return;
    discard.mutate(jobId, {
      onSuccess: () => void onDownload(tag),
      onError: (err) => toast.error((err as ApiError)?.message || "操作失败"),
    });
  };

  const last = info?.update.last_job ?? null;
  const term = phase === "failed" || phase === "rolled_back" || phase === "manual_required";
  const termView = term && last ? terminalView(last) : null;
  // 人工处理的步骤按失败码取；并允许把结论 + 诊断 + 步骤一次性复制给运维。
  const runbook = RUNBOOK[last?.failure_code ?? ""] ?? [];
  const copyDiag = async () => {
    if (!last) return;
    const text = [
      `状态：${last.status} / ${last.failure_code ?? "-"}`,
      `消息：${last.message}`,
      last.backup_path ? `备份：${last.backup_path}` : "",
      last.failure_detail ? `诊断：\n${last.failure_detail}` : "",
      runbook.length ? `步骤：\n${runbook.map((s, i) => `${i + 1}. ${s}`).join("\n")}` : "",
    ]
      .filter(Boolean)
      .join("\n\n");
    try {
      await navigator.clipboard.writeText(text);
      toast.success("诊断信息已复制");
    } catch {
      toast.error("复制失败，请手动选择文本");
    }
  };

  // 本地执行器刚更新成功 → 给显式「刷新页面」按钮（见动作区）。
  // 为什么不是版本对比：dev 场景下前端由 vite 提供、APP_VERSION 恒为 "dev"，
  // 与后端"dev+短提交号"永远对不上，比版本必判"需要刷新"。改用「上一次任务成功」
  // 作为判据 —— 它只在真正完成一次更新后才出现，刷新后 last_job 仍是 success，
  // 但 phase 会回到 idle，用户自然明白"已经更新完"。
  const devNeedsReload = devExecutor && last?.status === "success" && phase === "idle";

  // 底部最多两个按钮：关闭 + 一个主行动。
  const actions: DialogAction[] = [{ label: "关闭", onClick: onClose }];
  if (phase === "available") {
    actions.push({
      label: prepare.isPending ? "提交中…" : "下载更新",
      variant: "primary",
      disabled: prepare.isPending || !latestVer,
      onClick: () => void onDownload(latestVer),
    });
  } else if (phase === "ready") {
    if (staged?.stale) {
      actions.push({
        label: "下载新版本",
        variant: "primary",
        disabled: discard.isPending,
        onClick: () => void onDownloadNewer(staged.job_id, latestVer),
      });
    } else {
      actions.push({
        label: apply.isPending ? "正在重启…" : "重启并更新",
        variant: "danger",
        disabled: apply.isPending || !activeJob,
        onClick: () => void onApply(activeJob),
      });
    }
  } else if (phase === "preparing" || phase === "applying") {
    actions.push({
      label: phase === "preparing" ? "下载中…" : "正在重启…",
      variant: "primary",
      disabled: true,
      onClick: () => {},
    });
  } else if (devNeedsReload) {
    actions.push({
      label: "刷新页面",
      variant: "primary",
      onClick: () => window.location.reload(),
    });
  } else if (phase === "manual_required") {
    // 人工处理态**不给一键重试**：机器可能停在新旧之间或"旧代码 + 新数据"，
    // 重试等于把事故再推一遍。只提供"重新读取状态"，不提交任何任务。
    actions.push({
      label: release.isFetching ? "读取中…" : "重新读取状态",
      variant: "primary",
      disabled: release.isFetching,
      onClick: () => void onRefresh(),
    });
  } else if (phase === "failed" || phase === "rolled_back") {
    actions.push({
      label: "重试",
      variant: "primary",
      disabled: prepare.isPending || !latestVer,
      onClick: () => void onDownload(latestVer),
    });
  } else if (phase === "blocked" && manifest?.error_kind) {
    actions.push({
      label: check.isPending ? "检查中…" : "重新检查",
      variant: "primary",
      disabled: check.isPending,
      onClick: () => check.mutate(),
    });
  }

  // 首帧还没有快照：给一句"正在读取"，不要拿默认 phase 画出"正在准备更新" ——
  // 那会让人以为已经在下东西了（旧实现的默认分支就有这个毛病）。
  if (!info) {
    return (
      <Dialog open={open} onClose={onClose} title="版本更新" size="lg" actions={[{ label: "关闭", onClick: onClose }]}>
        <div className="rel-body">
          <div className="rel-note">{release.isError ? "连接中断，正在重试…" : "正在读取版本信息…"}</div>
        </div>
      </Dialog>
    );
  }

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title="版本更新"
      size="lg"
      actions={actions}
      headExtra={
        <>
          <Input
            ref={srcInputRef}
            className="rel-upstream-input"
            aria-label="发布清单地址"
            value={srcValue}
            placeholder={
              srcCustom ? "已自定义，输入新地址覆盖；清空后保存可恢复官方" : "留空 = 官方源；填 off = 关闭检查"
            }
            onChange={(e) => setSrcDraft(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Enter") onSaveSrc();
            }}
          />
          <button
            type="button"
            className="btn btn-sm rel-upstream-btn"
            disabled={saveSrc.isPending || !srcDirty}
            onClick={onSaveSrc}
          >
            {saveSrc.isPending ? "保存中…" : "保存"}
          </button>
          <span
            className="rel-upstream-tip"
            title="留空 = 官方源；填 off = 不再检查更新。只接受 https 地址：清单决定把线上换成哪一版，明文链路可能被篡改。"
            aria-label="更新源说明"
          >
            ?
          </span>
        </>
      }
    >
      <div className="rel-body">
        <ReleaseHero phase={phase} />

        {term && termView ? (
          <div className={termView.tone === "danger" ? "rel-err" : "rel-note"}>
            {/* 优先后端的原话：它说的是这次更新**实际**发生了什么。
                静态文案（termView）只在后端没给 message 时兜底 —— 否则
                "更新已完成，回退需连带恢复备份"这句永远显示不出来。 */}
            <div>{last?.message || termView.note || termView.title}</div>
            {last?.backup_path ? (
              <div className="rel-sub">备份：{last.backup_path}</div>
            ) : null}
            {last?.failure_detail ? (
              <details className="rel-sub">
                <summary>查看详细诊断</summary>
                <pre className="mono">{last.failure_detail}</pre>
              </details>
            ) : null}
          </div>
        ) : null}

        {/* 人工处理：给出可执行步骤与诊断，而不是只留一个"重新读取状态"。 */}
        {phase === "manual_required" && last ? (
          <div className="rel-err">
            {last.failure_code ? (
              <div>{FAIL_HINT[last.failure_code] ?? "请按下方步骤处理"}</div>
            ) : null}
            <div className="rel-sub">
              服务现状：管理接口可用（后端与数据库正常）；更新程序
              {info.agent.online ? "在线" : "离线"}，当前记录版本{" "}
              {info.agent.current_tag || curVer}。
            </div>
            {runbook.length > 0 ? (
              <ol className="rel-sub">
                {runbook.map((s) => (
                  <li key={s}>{s}</li>
                ))}
              </ol>
            ) : null}
            <button type="button" className="btn btn-sm" onClick={() => void copyDiag()}>
              复制诊断
            </button>
          </div>
        ) : null}

        {/* 更新**成功**但期间跑过数据迁移：status 是 success（不再显示成"需要人工处理"），
            可"回退需连带恢复备份"这句话必须看得见，否则等于把警告丢了。 */}
        {!term && last?.failure_code === "data_epoch_changed" && last.message ? (
          <div className="rel-note">
            <div>{last.message}</div>
            {last.backup_path ? <div className="rel-sub">备份：{last.backup_path}</div> : null}
          </div>
        ) : null}

        {phase === "blocked" && info?.update.blocked_reason && !manifest?.error_kind ? (
          <div className="rel-note">{BLOCKED_HINT[info.update.blocked_reason] ?? "暂时不能更新"}</div>
        ) : null}

        {/* 清单抓取失败的诊断：保留逐源结果（503 那次事故的教训，不能因重构丢掉） */}
        {phase === "blocked" && manifest?.error_kind ? (
          <div className="rel-err">
            <div>
              检查更新失败：{MANIFEST_ERROR[manifest.error_kind] ?? "未知原因"}
              {manifest.http_status ? `（HTTP ${manifest.http_status}）` : ""}
            </div>
            {manifest.attempts && manifest.attempts.length > 1 ? (
              <div className="rel-src">
                {manifest.attempts.map((a) => (
                  <span key={a.url}>
                    <span className="mono">{sourceHost(a.url)}</span>
                    {" · "}
                    {a.error_kind ? (MANIFEST_ERROR[a.error_kind] ?? a.error_kind) : "成功"}
                    {a.http_status ? `（HTTP ${a.http_status}）` : ""}
                  </span>
                ))}
              </div>
            ) : null}
            {manifest.http_status && manifest.http_status >= 500 ? (
              <div className="rel-note">
                上游暂时不可用（不是配置错误）。备用源已自动尝试过，可稍后重试；长期如此请检查服务器的出站网络。
              </div>
            ) : null}
            {manifest.attempts?.length === 1 && manifest.url ? (
              <div className="rel-note">
                当前用的是自定义地址（{sourceHost(manifest.url)}）。若它已废弃，把上方「更新源」清空并保存即可回到官方默认源。
              </div>
            ) : null}
          </div>
        ) : null}

        {phase === "preparing" && progress ? <ReleaseProgress progress={progress} /> : null}
        {phase === "applying" && progress ? <ReleaseProgress progress={progress} /> : null}
        {/* ready 不画进度条：重启还没开始，一个 100% 的条会被读成"马上就完成"，
            而实际上它可能在等几小时。已就绪这件事由下面的文案表达。 */}

        {info?.manifest?.same_build && latestVer && curVer && latestVer !== curVer ? (
          <div className="rel-note">
            当前代码已经是 {latestVer} 的提交，只是版本号自述为 {curVer}（本地构建常见），无需更新。
          </div>
        ) : null}

        <ReleaseVersionCard
          current={curVer}
          latest={latestVer || undefined}
          notes={notes}
          latestLabel={manifest?.latest_stale ? "上次检查到" : "最新版本"}
        />

        {/* 记录对账：任务说成功，但实际运行的版本不是它。只提示事实，不自动改库。 */}
        {drift && lastJob ? (
          <div className="rel-note">
            实际运行版本（{runningTag}）与任务记录（{lastJob.target_tag}）不一致；可能是记录未刷新或机器被手工改过。
            <button
              type="button"
              className="btn btn-sm"
              disabled={release.isFetching}
              onClick={() => void onRefresh()}
            >
              {release.isFetching ? "读取中…" : "重新读取状态"}
            </button>
          </div>
        ) : null}

        {phase === "available" ? (
          <div className="rel-hint">
            下载约需几十秒到几分钟（取决于镜像大小与网络），期间不影响使用。
          </div>
        ) : null}
        {phase === "preparing" ? (
          <div className="rel-hint">下载期间可以关闭弹窗；完成后侧栏会出现「已就绪」提示。</div>
        ) : null}
        {phase === "ready" && staged ? (
          <div className="rel-hint">
            已下载 {staged.tag}
            {staged.stale ? (
              `，清单已有更新版本 ${latestVer}，建议改为下载新版。`
            ) : (
              <>
                {activeJob ? "，随时可以重启安装。" : "，正在读取重启任务…"}
                <button
                  type="button"
                  className="btn btn-sm"
                  disabled={discard.isPending}
                  onClick={() => void onDiscardStaged(staged.job_id)}
                >
                  {discard.isPending ? "丢弃中…" : "丢弃暂存"}
                </button>
              </>
            )}
          </div>
        ) : null}
        {phase === "applying" ? (
          conn === "givingUp" ? (
            <div className="rel-err">
              后端已经 3 分钟没有响应，可能没有成功启动。请检查更新执行器日志后重启服务。
            </div>
          ) : conn === "reconnecting" ? (
            <div className="rel-note">服务重启中，正在重连…（连上后会自动继续）</div>
          ) : (
            <div className="rel-note">服务重启中，页面会随状态自动继续。</div>
          )
        ) : null}
        {phase === "blocked" && info?.update.blocked_reason === "agent_outdated" ? (
          <div className="rel-note">
            {updaterOutdatedHint(info?.agent.executor, info?.agent.build_version)}
          </div>
        ) : null}
        {/* 过旧提示已经带了构建号，这里不重复；正常时把它显示出来，便于确认执行器版本。 */}
        {info?.agent.online &&
        info.agent.build_version &&
        info.update.blocked_reason !== "agent_outdated" ? (
          <div className="rel-sub">
            更新程序构建：<span className="mono">{info.agent.build_version}</span>
          </div>
        ) : null}
        {force ? <div className="rel-warn">上次提交被拒绝了，再点一次将以「强制」提交。</div> : null}
      </div>
    </Dialog>
  );
}
