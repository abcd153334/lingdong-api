import { useEffect, useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { Dialog, type DialogAction } from "@/components/common/Dialog";
import { Tag } from "@/components/common/StatusTag";
import { confirmDialog } from "@/components/common/ConfirmDialog";
import { ApiError } from "@/lib/apiClient";
import {
  queryKeys,
  useAdminReleaseQuery,
  useReleaseCancelMutation,
  useReleaseCheckMutation,
  useReleaseCurrentQuery,
  useReleaseUpdateMutation,
} from "@/lib/api";
import { timeAgo } from "@/lib/device";
import { cn } from "@/lib/utils";
import type { ReleaseJob, ReleaseManifest } from "@/types";

/* ---------------- 阶段 ---------------- */

/**
 * 阶段按 **step** 列排，不按 status。
 *
 * 这两列是两套命名，职责也不同：`status` 只管颜色（进行中 / 成功 / 失败），
 * `step` 只管位置（走到第几步）。旧实现按 status 名建了一张阶段表，
 * 而 agent 写进 step 的是另一套词（build / backup / switch / verify），
 * 所以那张表几乎每次都 miss，最后只能显示 agent 写的中文 message。
 */
const STAGES: { label: string; steps: string[] }[] = [
  { label: "拉取", steps: ["queued", "claim", "fetch", "fetching", "checkout"] },
  { label: "体检", steps: ["preflight"] },
  { label: "镜像", steps: ["build", "built", "building"] },
  { label: "备份", steps: ["backup", "backing_up"] },
  { label: "切换", steps: ["switch", "switching"] },
  { label: "校验", steps: ["verify", "verifying", "rollback", "rolling_back"] },
];

/** progress 是脚本估的粗粒度值，step 缺失时按它回落到位置（阈值取自 ld-updater.sh 的写入点）。 */
const PROGRESS_CUTS: [number, number][] = [
  [90, 5],
  [75, 4],
  [65, 3],
  [20, 2],
  [15, 1],
];

export function stageIndex(step: string, progress: number): number {
  const i = STAGES.findIndex((s) => s.steps.includes(step));
  if (i >= 0) return i;
  return PROGRESS_CUTS.find(([min]) => progress >= min)?.[1] ?? 0;
}

/**
 * 失败停在哪一步。
 *
 * agent 的 `finish` 会把 `step` 覆盖成终态名（`step=:'st'`，见 ld-updater.sh），
 * 于是失败位置只能从 `failure_code` 的前缀反推。未知码按进度回推。
 */
export function failedStageIndex(code: string, progress = 100): number {
  if (/^(agent_offline|tag_|dirty_|fetch_|checkout_)/.test(code)) return 0;
  if (/^(preflight_|disk_)/.test(code)) return 1;
  if (/^build_/.test(code)) return 2;
  if (/^backup_/.test(code)) return 3;
  if (/^(switch_|interrupted_)/.test(code)) return 4;
  return stageIndex("", progress);
}

/* ---------------- 终态分档 ---------------- */

type Tone = "success" | "warning" | "danger" | "info";

/** 失败码 → 下一步做什么。只给机器码等于让管理员自己去翻代码。 */
const FAIL_HINT: Record<string, string> = {
  tag_invalid: "目标版本格式不合法",
  tag_not_found: "远端没有这个 tag，先推 tag 再试",
  commit_mismatch: "tag 指向的提交与清单不一致（tag 可能被移动过）",
  dirty_worktree: "生产目录有未提交改动，先查明来源再更新",
  fetch_failed: "拉取代码失败：检查部署机的仓库凭证与网络",
  checkout_failed: "检出失败，查看 journalctl -u ld-updater",
  preflight_failed: "环境体检未通过，按提示修 .env 或端口",
  build_failed: "构建失败，日志见 journalctl -u ld-updater",
  backup_failed: "备份失败，已中止（无备份不升级）",
  disk_low: "Docker 数据盘空间不足 12GB，先清理旧镜像",
  switch_failed: "新版本启动失败，已回滚",
  verify_failed: "新版本未通过校验，已回滚",
  rollback_unavailable: "回退镜像已被清理，无法自动回滚",
  rollback_failed: "回滚也失败，请立即人工介入",
  agent_offline: "更新程序未运行（未安装或未启动）",
  agent_lost: "更新程序失去联系，本次已中止",
  interrupted_during_switch: "切换容器期间失去联系：服务可能停在新旧之间，请人工确认",
  data_epoch_changed: "更新已完成，但期间执行了数据迁移；回退须连带恢复备份",
};

const MANIFEST_ERROR: Record<string, string> = {
  blocked: "地址被拒绝：必须是 https 公网地址",
  timeout: "抓取超时（目标站点无响应）",
  network: "连不上清单地址（DNS / 证书 / 网络）",
  http_status: "清单地址返回了非 200",
  too_large: "清单内容超过 64KB",
  bad_json: "清单不是合法 JSON，或缺少 latest",
  unsupported_schema: "清单 schema 不是 1",
  invalid_version: "清单里的版本号或 tag 不合法",
  invalid_field: "清单里的 commit 或链接不合法",
};

const BLOCKED_HINT: Record<string, string> = {
  not_configured: "配置发布清单地址后才能更新",
  agent_offline: "更新程序未运行：在部署机执行 sudo bash deploy/ld.sh updater",
  already_running: "已有更新正在进行中",
  manifest_error: "先让清单检查成功",
  version_unparsable: "当前版本不是版本号（本地构建），无法判断先后",
};

/**
 * manual_required 不是一种东西。
 *
 * 「数据迁移跑完」（其实已经成功，只是不能只回退镜像）、
 * 「切换中断」（服务可能停在新旧之间）、「回滚也失败」（必须立刻人工）——
 * 三种的正确动作完全不同，渲染成同一个红色块会让人做错决定。
 */
export function terminalView(job: ReleaseJob): { tone: Tone; title: string; note?: string } {
  const code = job.failure_code ?? "";
  if (job.status === "success") return { tone: "success", title: "已完成" };
  if (job.status === "manual_required") {
    if (code === "data_epoch_changed") {
      return {
        tone: "success",
        title: "已完成·待确认",
        note: "数据迁移已执行：回退时必须连同备份一起恢复",
      };
    }
    if (code === "interrupted_during_switch") {
      return {
        tone: "danger",
        title: "切换中断",
        note: "服务可能停在新旧版本之间，请立即确认后台是否可访问",
      };
    }
    return { tone: "danger", title: "需人工介入", note: FAIL_HINT[code] ?? code };
  }
  if (job.status === "rolled_back") {
    if (job.rollback_result === "ok") {
      return { tone: "warning", title: "已回滚", note: "已自动回退到更新前的版本，服务正常" };
    }
    return { tone: "danger", title: "回滚未完成", note: "回退镜像不可用或回退也失败，请立即人工介入" };
  }
  return { tone: "danger", title: "失败", note: FAIL_HINT[code] ?? code };
}

/* ---------------- 其它 ---------------- */

/** 打开弹窗时，缓存超过这个年龄就重抓一次清单。 */
const FRESH_MS = 60_000;

/**
 * 这份前端 JS 出生的时刻。
 *
 * 用来判断"更新是不是发生在它之后"：是的话必须整页重载，因为新版本的
 * chunk 与 index.html 都换了。用时间戳而不是比版本号 —— `info.current.version`
 * 是 5 分钟缓存 + 旧容器内存值，永远追不上刚完成的任务；而时间戳单调，
 * 刷新后新的 PAGE_LOADED_AT 会晚于 finished_at，按钮自己消失，不会永久粘住。
 */
const PAGE_LOADED_AT = Date.now();

const TERMINAL = new Set(["success", "failed", "rolled_back", "manual_required"]);

export function needReloadAfter(job: ReleaseJob | null, loadedAt: number): boolean {
  if (!job?.finished_at) return false;
  if (job.status !== "success" && job.status !== "manual_required") return false;
  const t = Date.parse(job.finished_at);
  return Number.isFinite(t) && t > loadedAt;
}

function newRequestID(): string {
  const c = globalThis.crypto;
  if (c && typeof c.randomUUID === "function") return c.randomUUID();
  return `req-${Date.now()}-${Math.random().toString(36).slice(2, 10)}`;
}

/** 进度条：复用 `.progress` 样式，但不复用 TaskProgress —— 终态集合不同。 */
function Progress({ value }: { value: number }) {
  const p = Math.max(0, Math.min(100, Math.round(value)));
  return (
    <div className="share-cell">
      <div className="progress">
        <i style={{ width: `${p}%` }} />
      </div>
      <span className="num small">{p}%</span>
    </div>
  );
}

/** mm:ss；超过一小时给 h:mm:ss。 */
function fmtElapsed(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000));
  const h = Math.floor(total / 3600);
  const m = Math.floor((total % 3600) / 60);
  const s = total % 60;
  const mm = h > 0 ? String(m).padStart(2, "0") : String(m);
  return `${h > 0 ? `${h}:` : ""}${mm}:${String(s).padStart(2, "0")}`;
}

/** 只在需要时每秒走一次；弹窗卸载即停。 */
function useNow(tick: boolean): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!tick) return;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [tick]);
  return now;
}

/**
 * 版本与更新弹窗。
 *
 * 进度只有一个来源：`GET .../update/current`。它明确说 `active: null` 就是
 * "没有进行中"，**绝不回落到 `info.update.active_job`** —— 那是提交那一刻的快照
 * （progress 0 / queued），回落到它正是"更新完成后进度变 0、状态卡死"的根因。
 *
 * 能不能更新仍由后端 `update.can_update` / `blocked_reason` 决定，前端不重算规则；
 * 这里只额外加一层"数据可不可信"（`snapshot`），避免用过期快照放行或误导。
 */
export function ReleaseDialog({ open, onClose }: { open: boolean; onClose: () => void }) {
  const qc = useQueryClient();
  const release = useAdminReleaseQuery();
  const current = useReleaseCurrentQuery(open);
  const check = useReleaseCheckMutation();
  const update = useReleaseUpdateMutation();
  const cancel = useReleaseCancelMutation();
  const [force, setForce] = useState(false);

  const info = release.data;
  const manifest: ReleaseManifest | undefined = info?.manifest;

  const cur = current.data;
  const snapshot = cur != null; // 有过明确结论（null 也算"没拿到"，别把空响应当成"没有任务"）
  const restarting = snapshot && current.isError; // 有旧数据、这次失败 = 切换容器中
  const connecting = !snapshot; // 首屏在飞，或首屏就失败
  const active = cur?.active ?? null;
  const last = cur?.last ?? null;

  // 打开弹窗就是一次"刷新动作"：缓存超过 60 秒就重抓一次清单。
  // 组件按需挂载，所以不需要在关闭时复位 —— 卸载即复位。
  const autoTried = useRef(false);
  const checkedAtMs = manifest?.checked_at ? Date.parse(manifest.checked_at) : 0;
  useEffect(() => {
    if (autoTried.current) return;
    if (!manifest?.configured) return;
    if (checkedAtMs && Date.now() - checkedAtMs < FRESH_MS) return;
    autoTried.current = true;
    check.mutate();
  }, [manifest?.configured, checkedAtMs, check]);

  // 任务到了终态就让快照重取一次：`can_update` / `current.version` 都是
  // 提交那一刻的值，不重取的话弹窗会永远停在旧版本与禁用按钮上。
  const synced = useRef("");
  useEffect(() => {
    if (!cur) return;
    const key = `${cur.active?.id ?? 0}|${cur.last?.id ?? 0}|${cur.last?.status ?? ""}`;
    if (synced.current === key) return;
    synced.current = key;
    if (!cur.active && cur.last && TERMINAL.has(cur.last.status)) {
      void qc.invalidateQueries({ queryKey: queryKeys.adminRelease });
    }
  }, [cur, qc]);

  const targetTag = manifest?.latest?.tag ?? "";
  const canUpdate = Boolean(info?.update.can_update) && snapshot && !active;
  // 快照里的 already_running 可能已经过期（任务刚结束），别把过时的话写给用户。
  const blocked =
    snapshot && !active && info?.update.blocked_reason === "already_running"
      ? ""
      : (info?.update.blocked_reason ?? "");

  const reloadNeeded = !active && needReloadAfter(last, PAGE_LOADED_AT);
  const stage = active ? stageIndex(active.step, active.progress) : -1;
  const term = !active && last ? terminalView(last) : null;
  const failedAt =
    term && term.tone !== "success" && last
      ? failedStageIndex(last.failure_code ?? "", last.progress)
      : -1;

  const now = useNow(Boolean(active));
  // 客户机时钟可能偏；用服务端的 server_time 校正，避免"已用 -3:20"。
  const skew = cur?.server_time ? Date.parse(cur.server_time) - Date.now() : 0;
  const startedMs = active?.started_at
    ? Date.parse(active.started_at)
    : active?.requested_at
      ? Date.parse(active.requested_at)
      : 0;
  const elapsed = active && startedMs ? fmtElapsed(now + skew - startedMs) : "";

  const heroTag: { tone: Tone; text: string } | null = !manifest
    ? null
    : !manifest.configured
      ? { tone: "info", text: "未配置清单" }
      : manifest.error_kind
        ? { tone: "danger", text: "检查失败" }
        : manifest.update_available
          ? { tone: "warning", text: "有新版本" }
          : manifest.comparable === false
            ? { tone: "info", text: "无法比较" }
            : { tone: "success", text: "已是最新" };

  const metaParts: string[] = [];
  if (info?.current.node) metaParts.push(`节点 ${info.current.node}`);
  if (info) metaParts.push(info.agent.online ? "更新程序在线" : "更新程序未运行");
  if (manifest?.checked_at) metaParts.push(`${timeAgo(manifest.checked_at)}检查过`);
  if ((manifest?.age_sec ?? 0) > 600) metaParts.push("可能已过期");

  const running = info?.running_tasks ?? 0;

  const onUpdate = async () => {
    if (!targetTag) return;
    const ok = await confirmDialog({
      title: `更新到 ${targetTag}？`,
      body: (
        <div className="small">
          <p>将依次执行：拉取 → 环境体检 → 准备镜像 → 备份数据库 → 切换容器。</p>
          <p>
            切换期间管理台与 API 会中断几十秒到 2 分钟；未开始的更新可取消，校验失败会自动回滚。
            {running > 0 ? ` 当前有 ${running} 个任务在排队或运行，不会因此丢失。` : ""}
          </p>
        </div>
      ),
      okText: "开始更新",
      okVariant: "danger",
    });
    if (!ok) return;
    update.mutate(
      { target_tag: targetTag, request_id: newRequestID(), force },
      {
        onSuccess: () => toast.success("已提交，等待更新程序领取"),
        onError: (err) => {
          const e = err as ApiError;
          // 被"同版本刚失败过 / 同版本重装 / 降级"挡下时，给一次显式强制提交的机会：
          // 规则由后端给，人要有最终决定权，否则一条写错的清单就让人无路可走。
          // 「更新程序离线」不给这条路 —— force 只能绕过版本规则，强制一个不在线的
          // 程序等于强制失败，按钮变「强制更新」只会误导人再点一次。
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

  const onCancel = async (job: ReleaseJob) => {
    const ok = await confirmDialog({
      title: "取消这次更新？",
      body: <div className="small">只有尚未开始执行的更新可以取消；已进入构建或切换的不能取消。</div>,
      okText: "取消更新",
      okVariant: "danger",
      cancelText: "返回",
    });
    if (!ok) return;
    cancel.mutate(job.id, {
      onSuccess: () => toast.success("已取消"),
      onError: (err) => toast.error((err as ApiError)?.message || "取消失败"),
    });
  };

  // 按钮**并列**而不是互斥：任何状态下都保留「关闭」与「重新检查」，
  // 否则界面会滑进"只剩一个按钮"的死角（旧实现就是这样）。
  // 最多 3 个：375px 下 `.dl-foot .btn{flex:1}`，四个会互相压字。
  const actions: DialogAction[] = [{ label: "关闭", onClick: onClose }];
  if (active) {
    if (active.status === "queued") {
      actions.push({ label: "取消更新", onClick: () => void onCancel(active) });
    }
  } else {
    actions.push({
      label: check.isPending ? "检查中…" : "重新检查",
      disabled: check.isPending,
      onClick: () => check.mutate(),
    });
    if (reloadNeeded) {
      // 新版本的前端 chunk 与 index.html 都变了：必须整页重载，否则会用到已删除的旧 chunk。
      actions.push({ label: "刷新页面", variant: "primary", onClick: () => window.location.reload() });
    } else if (manifest?.update_available) {
      actions.push({
        label: force ? "强制更新" : "立即更新",
        variant: "primary",
        disabled: !canUpdate || update.isPending,
        onClick: () => void onUpdate(),
      });
    }
  }

  return (
    <Dialog open={open} onClose={onClose} title="版本与更新" size="lg" actions={actions}>
      <div className="rel-body">
        <div className="rel-hero">
          <div className="rel-vers">
            <span className="mono">{info?.current.version ?? "—"}</span>
            <span className="rel-arrow" aria-hidden>
              →
            </span>
            <span className="mono">{manifest?.latest?.version ?? "—"}</span>
            {heroTag ? <Tag tone={heroTag.tone}>{heroTag.text}</Tag> : null}
          </div>
          {metaParts.length > 0 ? <div className="rel-meta">{metaParts.join(" · ")}</div> : null}
        </div>

        {connecting ? (
          <div className="rel-note">
            {current.isError ? "连接中断，可能正在切换容器；正在自动重连…" : "正在获取更新进度…"}
          </div>
        ) : null}

        {manifest && !manifest.configured ? (
          <div className="rel-note">
            还没有配置发布清单地址：到「系统配置 → 版本与更新」填写 https 地址
          </div>
        ) : null}

        {manifest?.configured && manifest.error_kind && !active ? (
          <div className="rel-err">
            无法确认最新版本：{MANIFEST_ERROR[manifest.error_kind] ?? manifest.error_kind}
            {manifest.http_status ? `（HTTP ${manifest.http_status}）` : ""}
          </div>
        ) : null}

        {active ? (
          <div className="rel-run">
            <div className="rel-head">
              <span className="small muted">正在更新到</span>
              <span className="mono small">{active.target_tag}</span>
              {elapsed ? (
                <span className="num small muted rel-elapsed">
                  {active.status === "queued" ? "已等待" : "已用"} {elapsed}
                </span>
              ) : null}
            </div>
            <Progress value={active.progress} />
            <ol className="rel-steps" aria-label="更新步骤">
              {STAGES.map((s, i) => (
                <li
                  key={s.label}
                  className={cn("rel-step", i < stage && "is-done", i === stage && "is-current")}
                  aria-current={i === stage ? "step" : undefined}
                >
                  {s.label}
                </li>
              ))}
            </ol>
            {active.message ? <div className="rel-msg">{active.message}</div> : null}
            {restarting ? <div className="rel-note">服务正在重启，恢复后自动继续刷新</div> : null}
          </div>
        ) : null}

        {term ? (
          <div className="rel-result">
            <div className="rel-head">
              <Tag tone={term.tone}>{term.title}</Tag>
              <span className="mono small">{last?.target_tag}</span>
              <span className="small muted">{timeAgo(last?.finished_at ?? last?.requested_at ?? "")}</span>
            </div>
            {term.note ? (
              <div className={term.tone === "danger" ? "rel-err" : "rel-note"}>{term.note}</div>
            ) : null}
            {failedAt >= 0 ? (
              <div className="rel-note">停在「{STAGES[failedAt].label}」阶段</div>
            ) : null}
          </div>
        ) : null}

        {!active && !reloadNeeded && manifest?.configured && !manifest.error_kind && manifest.latest?.notes ? (
          manifest.latest.notes.length > 60 ? (
            <details className="rel-notes">
              <summary>发布说明 · {manifest.latest.version}</summary>
              <p>{manifest.latest.notes}</p>
            </details>
          ) : (
            <div className="rel-note">{manifest.latest.notes}</div>
          )
        ) : null}

        {!active && !canUpdate && blocked && blocked !== "no_update" ? (
          <div className="rel-note">{BLOCKED_HINT[blocked] ?? ""}</div>
        ) : null}

        {force ? <div className="rel-warn">上次提交被拒；确认继续请点「强制更新」。</div> : null}
      </div>
    </Dialog>
  );
}
