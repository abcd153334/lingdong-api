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
  // 用管理员看得懂的词，不用工程术语（拉取 / 体检 / 镜像 / 切换 / 校验）。
  { label: "准备", steps: ["queued", "claim", "fetch", "fetching", "checkout"] },
  { label: "检查", steps: ["preflight"] },
  { label: "下载", steps: ["build", "built", "building"] },
  { label: "备份", steps: ["backup", "backing_up"] },
  { label: "重启", steps: ["switch", "switching"] },
  { label: "验证", steps: ["verify", "verifying", "rollback", "rolling_back"] },
];

/**
 * 更新内容来自发布清单的 `notes`，CI 会把它写成「上一版以来的提交标题」，
 * 每行一条；也可能带着 `fix(update):` / `feat:` 这样的前缀 —— 那是写给版本库
 * 看的，不是写给管理员看的。只在这里剥掉前缀，不改数据源（清单仍保留原样）。
 */
export function noteLinesOf(raw: string): string[] {
  return raw
    .split(/\r?\n/)
    .map((s) => s.replace(/^[（(【\[]?[a-z]{2,10}(\([^)]*\))?!?\s*[:：]\s*/i, "").trim())
    .filter(Boolean);
}

export function cleanNote(raw: string): string {
  return noteLinesOf(raw).join("\n");
}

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

/** 失败码 → 一句话说清"出了什么事、要不要动手"。技术细节留给服务器日志。 */
const FAIL_HINT: Record<string, string> = {
  tag_invalid: "版本号格式不对",
  tag_not_found: "服务器上找不到这个版本",
  commit_mismatch: "版本与代码对不上，可能是版本号被改动过",
  dirty_worktree: "服务器上的代码有未提交改动，先处理再更新",
  fetch_failed: "拉取代码失败，检查服务器网络",
  checkout_failed: "切换代码版本失败",
  preflight_failed: "环境检查没通过，按提示处理后再试",
  build_failed: "准备新版本文件失败",
  backup_failed: "数据库备份失败，已中止（没有备份不升级）",
  disk_low: "磁盘空间不足（需要 12GB 以上），先清理旧镜像",
  switch_failed: "新版本启动失败，已自动回滚",
  verify_failed: "新版本没通过检查，已自动回滚",
  rollback_unavailable: "旧版本文件已被清理，无法自动回滚",
  rollback_failed: "回滚也失败了，请立即人工处理",
  agent_offline: "更新程序没在运行，本次已中止",
  agent_lost: "与更新程序失去联系，本次已中止",
  interrupted_during_switch: "重启过程中失去联系，请确认后台是否还能打开",
  data_epoch_changed: "数据已迁移，回退时要连备份一起恢复",
};

const MANIFEST_ERROR: Record<string, string> = {
  blocked: "地址必须是 https 公网地址",
  timeout: "连接超时",
  network: "连不上这个地址",
  http_status: "地址返回了错误状态",
  too_large: "内容太大（上限 64KB）",
  bad_json: "内容格式不正确",
  unsupported_schema: "清单格式不受支持",
  invalid_version: "版本号不合法",
  invalid_field: "清单里的字段不合法",
};

/**
 * 把清单地址压成 host：错误块要逐源列出行，完整 URL（含分支名）只是噪音，
 * 而"哪个域名失败了"才是运维要的判据。
 */
function sourceHost(url: string): string {
  try {
    return new URL(url).host;
  } catch {
    return url;
  }
}

const BLOCKED_HINT: Record<string, string> = {
  not_configured: "先填写发布清单地址",
  agent_offline: "更新程序没在运行：在服务器执行 sudo bash deploy/ld.sh updater",
  already_running: "已有一次更新正在进行",
  // manifest_error 不给话术：上面的错误块已经写清原因，再说一遍是噪音。
  version_unparsable: "当前是内部构建版本，无法自动更新",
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
        title: "已完成",
        note: "数据已迁移，回退时要连备份一起恢复",
      };
    }
    if (code === "interrupted_during_switch") {
      return {
        tone: "danger",
        title: "更新中断",
        note: "请先确认后台是否还能打开，打不开请联系运维",
      };
    }
    return { tone: "danger", title: "需人工处理", note: FAIL_HINT[code] ?? "请查看服务器日志" };
  }
  if (job.status === "rolled_back") {
    if (job.rollback_result === "ok") {
      return { tone: "warning", title: "已回滚", note: "已退回原版本，服务正常" };
    }
    return { tone: "danger", title: "回滚未完成", note: "旧版本文件不可用，请立即人工处理" };
  }
  return { tone: "danger", title: "更新失败", note: FAIL_HINT[code] ?? "请查看服务器日志" };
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
  // 更新完成后必须换掉这份 JS：新版本的 index.html 与 chunk 都变了，
  // 继续跑旧代码只会把旧快照画在屏幕上 —— 「已完成却显示 v2.3.4 → —」正是这样来的。
  // 留 2.5 秒让人看清结果再重载；「刷新页面」按钮作为兜底（自动重载被拦时还能手动点）。
  useEffect(() => {
    if (!reloadNeeded) return;
    const id = window.setTimeout(() => window.location.reload(), 2500);
    return () => window.clearTimeout(id);
  }, [reloadNeeded]);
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
      ? { tone: "info", text: "未配置" }
      : manifest.error_kind
        ? { tone: "danger", text: "检查失败" }
        : manifest.update_available
          ? { tone: "warning", text: "有新版本" }
          : manifest.comparable === false
            ? { tone: "info", text: "内部构建" }
            : { tone: "success", text: "已是最新" };

  const running = info?.running_tasks ?? 0;
  // 版本已经一致时不要再画一个"v2.3.4 → v2.3.4"——箭头只在真的能比的时候才有意义。
  // 同理，拿不到清单（`latest` 缺失）时也不画箭头，否则右边会是一个"→ —"。
  const curVer = info?.current.version ?? "";
  const latestVer = manifest?.latest?.version ?? "";
  const sameVer = Boolean(curVer) && Boolean(latestVer) && curVer === latestVer;
  const showPair = Boolean(latestVer) && !sameVer;
  // 更新内容是判断"要不要更新"的唯一依据，必须显示。
  // 但只在真有新版本时显示：已是最新或正在更新时，它只会占地方。
  const showNotes = !active && !reloadNeeded && Boolean(manifest?.update_available);
  const noteLines = showNotes ? noteLinesOf(manifest?.latest?.notes ?? "") : [];

  const onUpdate = async () => {
    if (!targetTag) return;
    const ok = await confirmDialog({
      title: `更新到 ${targetTag}？`,
      body: (
        <div className="small">
          <p>更新期间服务会中断约 1 分钟，页面可能断连，恢复后自动继续。</p>
          <p>更新前会自动备份数据库；新版本启动失败会自动退回原版本。</p>
          {running > 0 ? <p>当前有 {running} 个任务在运行，不受影响。</p> : null}
        </div>
      ),
      okText: "开始更新",
      okVariant: "danger",
    });
    if (!ok) return;
    update.mutate(
      { target_tag: targetTag, request_id: newRequestID(), force },
      {
        onSuccess: () => toast.success("已提交，马上开始"),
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
      label: check.isPending ? "检查中…" : "检查更新",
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
        {/* 一、版本。三种状态共用同一套版式（小标题 + 大版本号），
            所以从"可更新"切到"更新中"再切到"已完成"时，版面不会跳。
            不显示节点 ID / 心跳 / 检查时间 / 提交号：它们回答的是"系统怎么实现的"，
            不是管理员问的"要不要更新、能不能更新"。 */}
        {active ? (
          <div className="rel-hero">
            <div className="rel-vcol">
              <span className="rel-vk">正在更新</span>
              <span className="rel-vv mono">{active.target_tag}</span>
            </div>
            {elapsed ? (
              <span className="num small muted rel-elapsed">
                {active.status === "queued" ? "已等待" : "已用"} {elapsed}
              </span>
            ) : null}
          </div>
        ) : term ? (
          <div className="rel-hero">
            <div className="rel-vcol">
              <Tag tone={term.tone}>{term.title}</Tag>
              <span className="rel-vv mono">{last?.target_tag}</span>
            </div>
            <span className="small muted rel-elapsed">
              {timeAgo(last?.finished_at ?? last?.requested_at ?? "")}
            </span>
          </div>
        ) : (
          <div className="rel-hero">
            <div className="rel-vcol">
              <span className="rel-vk">当前版本</span>
              <span className="rel-vv mono">{curVer || "—"}</span>
            </div>
            {showPair ? (
              <>
                <span className="rel-arrow" aria-hidden>
                  →
                </span>
                <div className="rel-vcol">
                  {/* 本次没抓到清单时，右边那份来自上次成功的结果，必须说清楚 */}
                  <span className="rel-vk">
                    {manifest?.latest_stale ? "上次检查到" : "最新版本"}
                  </span>
                  <span className="rel-vv mono">{latestVer}</span>
                </div>
              </>
            ) : null}
            {heroTag ? <Tag tone={heroTag.tone}>{heroTag.text}</Tag> : null}
          </div>
        )}

        {connecting ? (
          <div className="rel-note">
            {current.isError ? "连接中断，正在重试…" : "正在读取版本信息…"}
          </div>
        ) : null}

        {manifest && !manifest.configured ? (
          <div className="rel-note">还没有填写发布清单地址，去「系统配置 → 版本与更新」填上就能检查更新。</div>
        ) : null}

        {manifest?.configured && manifest.error_kind && !active ? (
          <div className="rel-err">
            <div>
              检查更新失败：{MANIFEST_ERROR[manifest.error_kind] ?? "未知原因"}
              {manifest.http_status ? `（HTTP ${manifest.http_status}）` : ""}
            </div>
            {/*
              为什么要把每个源都列出来：默认清单地址是一条候选链（raw → jsDelivr），
              只显示最后一个状态码时，运维无法区分"这台机器出不了网"和
              "只有某个源被中间设备挡成 5xx" —— 而这两种情况的处置完全不同。
            */}
            {manifest.attempts && manifest.attempts.length > 1 ? (
              <div className="rel-note">
                {manifest.attempts.map((a) => (
                  <div key={a.url}>
                    <span className="mono">{sourceHost(a.url)}</span>
                    {" · "}
                    {a.error_kind ? (MANIFEST_ERROR[a.error_kind] ?? a.error_kind) : "成功"}
                    {a.http_status ? `（HTTP ${a.http_status}）` : ""}
                  </div>
                ))}
              </div>
            ) : null}
            {manifest.http_status && manifest.http_status >= 500 ? (
              <div className="rel-note">
                上游暂时不可用（不是配置错误）。备用源已自动尝试过，可稍后重试；
                长期如此请检查服务器的出站网络。
              </div>
            ) : null}
            {/*
              只有一个源被尝试过 ⇒ 这是运营自己填的地址（出厂默认是候选链）。
              这句话必须给：自定义地址挂掉时若不提示，管理员只会反复点"重试"。
            */}
            {manifest.attempts?.length === 1 && manifest.url ? (
              <div className="rel-note">
                当前用的是自定义地址（{sourceHost(manifest.url)}）。若它已废弃，
                到「系统配置 → 版本与更新」清空该项即可回到官方默认源。
              </div>
            ) : null}
          </div>
        ) : null}

        {/* 主源失败、备用源顶上时必须说出来：否则"版本号没变"会被误读成"没有新版本" */}
        {manifest?.configured && !manifest.error_kind && (manifest.attempts?.length ?? 0) > 1 ? (
          <div className="rel-note">
            主源不可用，本次版本信息由备用源（{sourceHost(manifest.source ?? "")}）返回，可能有延迟。
          </div>
        ) : null}

        {/* 二、进度。只有一行主信息 + 进度条 + 六格阶段，不再重复版本号 */}
        {active ? (
          <div className="rel-run">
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
            {restarting ? <div className="rel-note">服务重启中，恢复后自动继续</div> : null}
          </div>
        ) : null}

        {/* 三、结果。三档语气由 terminalView 决定，这里只排版 */}
        {term ? (
          term.note ? (
            <div className={term.tone === "danger" ? "rel-err" : "rel-note"}>{term.note}</div>
          ) : failedAt >= 0 ? (
            <div className="rel-note">中断在「{STAGES[failedAt].label}」这一步</div>
          ) : reloadNeeded ? (
            <div className="rel-note">页面即将自动刷新，载入新版本…</div>
          ) : null
        ) : null}

        {/* 四、更新内容。这是管理员判断"要不要升"的唯一依据，所以给它独立区块
            和明确标题（带目标版本号），不跟状态提示挤成一段灰字。 */}
        {showNotes ? (
          <section className="rel-notes" aria-label="更新内容">
            <div className="rel-notes-t">{latestVer ? `${latestVer} 更新内容` : "更新内容"}</div>
            {noteLines.length ? (
              <ul>
                {noteLines.map((line, i) => (
                  <li key={i}>{line}</li>
                ))}
              </ul>
            ) : (
              // 清单里没有 notes 时也要把这块画出来：否则"没有说明"和"没渲染"看起来一样。
              <div className="rel-note">发布方没有提供这一版的更新说明。</div>
            )}
          </section>
        ) : null}

        {manifest?.update_available && !active && !reloadNeeded ? (
          <div className="rel-hint">更新约需 1 分钟，期间服务会短暂中断；新版本启动失败会自动退回。</div>
        ) : null}

        {!active && !canUpdate && blocked && blocked !== "no_update" && BLOCKED_HINT[blocked] ? (
          <div className="rel-note">{BLOCKED_HINT[blocked]}</div>
        ) : null}

        {force ? <div className="rel-warn">上次提交被拒绝了，确认要继续请点「强制更新」。</div> : null}
      </div>
    </Dialog>
  );
}
