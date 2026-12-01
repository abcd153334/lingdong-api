import type { ReleaseJob, ReleasePhase, ReleaseStage } from "@/types";

/**
 * 更新弹窗的全部文案。
 *
 * 单独一个文件是为了"改一句话不用翻组件"：组件只按 phase 取文案，不再内嵌判断。
 * 这里**不放任何规则**（能不能更新由后端 phase 决定），只有字。
 */

/** 每个阶段的标题与一句话说明（对齐参考图的三段式）。 */
export const PHASE_COPY: Record<ReleasePhase, { title: string; sub: string }> = {
  off: {
    title: "未启用更新检查",
    sub: "到「系统配置 → 版本与更新」填写发布清单地址后即可检查更新。",
  },
  blocked: {
    title: "暂时无法更新",
    sub: "按下面的提示处理后再试。",
  },
  unchecked: {
    // 不能写"已是最新"：这三种情况（刚启动 / 非 leader 副本 / 清单地址刚改）
    // 都只是"还没查到"，把它们显示成最新会让人以为不需要升级。
    title: "尚未检查更新",
    sub: "还没有拿到发布清单。点「检查更新」获取一次结果。",
  },
  publishing: {
    // 发布窗口：镜像可能还没推完。既不能点更新，也不该说"已是最新"。
    title: "新版本正在发布",
    sub: "构建与推送还在进行，完成后这里会自动出现「发现新版本」。",
  },
  idle: {
    title: "已是最新",
    sub: "当前版本就是最新版本，无需更新。",
  },
  available: {
    title: "发现新版本",
    sub: "有新的版本可用，下载完成后可重启更新。",
  },
  preparing: {
    title: "正在准备更新",
    sub: "正在下载并校验更新包，可以关闭此弹窗继续使用。",
  },
  ready: {
    title: "更新已准备完成",
    sub: "点击“重启并更新”安装新版本，请先完成正在进行的任务。",
  },
  applying: {
    title: "正在重启",
    sub: "服务会中断约 1 分钟，恢复后页面自动继续。",
  },
  failed: {
    title: "更新失败",
    sub: "按下面的原因处理后可以重试。",
  },
  rolled_back: {
    title: "已自动回滚",
    sub: "新版本没有通过检查，已退回原版本，服务正常。",
  },
  manual_required: {
    title: "需要人工处理",
    sub: "这次更新停在了中间状态，请按提示确认。",
  },
};

/** 进度条左侧的短语。只描述"正在做什么"，不参与判断。 */
export const STAGE_LABEL: Record<ReleaseStage, string> = {
  prepare: "下载进度",
  backup: "备份进度",
  restart: "切换进度",
  verify: "校验进度",
};

/** 清单抓取失败的原因（与后端 releasecheck.Kind* 一一对应）。 */
export const MANIFEST_ERROR: Record<string, string> = {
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

/** 不能更新的原因（与后端 releaseupdate.Reason* 一一对应）。 */
export const BLOCKED_HINT: Record<string, string> = {
  not_configured: "先填写发布清单地址",
  manifest_error: "检查更新失败，见下方每个源的返回",
  agent_offline: "更新程序没在运行，按执行器类型启动后重试",
  agent_outdated: "更新程序版本过旧，先升级再试",
  version_unparsable: "当前是内部构建版本，无法自动更新",
  no_update: "已经是最新版本",
};

/**
 * 「更新程序」的命令文案，按执行器分流（agent=生产 Docker，dev=本地脚本）。
 *
 * 为什么收进 phaseCopy：命令串是唯一文案的一部分，散在组件里会各写一份、
 * 改一处就漂移。这里给一个按 executor 取命令的入口，组件只传种类、不自己拼命令。
 */
export function updaterCommand(executor: string | undefined, kind: "install" | "upgrade"): string {
  if (executor === "dev") {
    return "powershell -NoProfile -ExecutionPolicy Bypass -File scripts/dev-updater.ps1";
  }
  // 缺省按生产 agent 处理（含 executor 未下发的老版本后端）。
  return kind === "install" ? "sudo bash deploy/ld.sh updater" : "sudo bash deploy/ld.sh updater";
}

/** 更新程序离线时的一句话（按 executor 分流）。 */
export function updaterOfflineHint(executor: string | undefined): string {
  if (executor === "dev") {
    return "本地更新器不在运行：在仓库根执行 scripts/dev-updater.ps1 后重试";
  }
  return "更新程序不在线：在部署机执行 sudo bash deploy/ld.sh updater 后重试";
}

/** 更新程序过旧时的一句话（按 executor 分流）。 */
export function updaterOutdatedHint(executor: string | undefined): string {
  if (executor === "dev") {
    return "本地更新器版本过旧：重新执行 scripts/dev-updater.ps1 升级后再试";
  }
  return "更新程序版本过旧：在部署机执行 sudo bash deploy/ld.sh updater 升级后再试";
}

/** 失败码 → 一句人话。技术细节留给服务器日志。 */
export const FAIL_HINT: Record<string, string> = {
  tag_invalid: "版本号格式不对",
  tag_not_found: "服务器上找不到这个版本",
  commit_mismatch: "版本与代码对不上，可能是版本号被改动过",
  dirty_worktree: "服务器上的代码有未提交改动，先处理再更新",
  fetch_failed: "拉取代码失败，检查服务器网络",
  checkout_failed: "切换代码版本失败",
  preflight_failed: "环境检查没通过，按提示处理后再试",
  build_failed: "下载或构建更新包失败（检查服务器到镜像仓库的网络）",
  backup_failed: "数据库备份失败，已中止（没有备份不升级）",
  disk_low: "磁盘空间不足（需要 12GB 以上），先清理旧镜像",
  switch_failed: "新版本启动失败，已自动回滚",
  verify_failed: "新版本没通过检查，已自动回滚",
  rollback_unavailable: "旧版本镜像已被清理，无法自动回滚",
  rollback_failed: "回滚也失败了，请立即人工处理",
  agent_offline: "更新程序没在运行，本次已作废",
  agent_lost: "与更新程序失去联系，本次已中止",
  agent_stalled: "更新程序还在，但长时间没有进展，本次已中止（可重试）",
  interrupted_during_switch: "重启过程中失去联系，请确认后台是否还能打开",
  data_epoch_changed: "数据已迁移，回退时要连备份一起恢复",
  staged_expired: "暂存的更新包已过期，需要重新下载",
  // 包是好的，只是"已就绪"这个状态没写进库。重试通常能成，不必让人去翻日志。
  staged_write_failed: "更新包已就绪但状态没记上，请重新点一次",
  cancelled: "已取消，可以重新提交",
};

/**
 * 更新内容来自清单 `notes`，CI 会写成"上一版以来的提交标题"，每行一条，
 * 可能带 `fix(update):` 这类前缀 —— 那是写给版本库看的，这里剥掉。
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

export type Tone = "success" | "warning" | "danger" | "info";

/**
 * 终态分档。
 *
 * manual_required 不是一种东西：「数据迁移跑完」其实是成功，只是不能只回退镜像；
 * 「切换中断」可能停在新旧之间；「回滚也失败」必须立刻人工。三者动作完全不同。
 */
export function terminalView(job: ReleaseJob): { tone: Tone; title: string; note?: string } {
  const code = job.failure_code ?? "";
  if (job.status === "success") return { tone: "success", title: "已完成" };
  // 取消不是失败：之前它写的是 status=failed，界面显示"更新失败 / 请查看服务器日志"，
  // 而用户只是自己点了取消 —— 方向性错误比不显示更糟。
  if (job.status === "cancelled") {
    return { tone: "info", title: "已取消", note: "没有做任何变更，可以重新提交" };
  }
  if (job.status === "manual_required") {
    if (code === "data_epoch_changed") {
      return { tone: "success", title: "已完成", note: "数据已迁移，回退时要连备份一起恢复" };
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
    return { tone: "danger", title: "回滚未完成", note: "旧版本镜像不可用，请立即人工处理" };
  }
  return { tone: "danger", title: "更新失败", note: FAIL_HINT[code] ?? "请查看服务器日志" };
}
