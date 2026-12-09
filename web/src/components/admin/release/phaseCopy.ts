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
    sub: "在上方「更新源」里填发布清单地址，保存后即可检查更新。",
  },
  blocked: {
    title: "暂时无法更新",
    sub: "按下面的提示处理后再试。",
  },
  unchecked: {
    // 不能写"已是最新"：这三种情况（刚启动 / 非 leader 副本 / 清单地址刚改）
    // 都只是"还没查到"，把它们显示成最新会让人以为不需要升级。
    // 自动检查由 useReleaseWatch 在页面加载/数据过期时发起，这里只表达"正在查"。
    title: "尚未检查更新",
    sub: "正在自动检查更新…稍候即可看到结果。",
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
    title: "已回滚",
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
  restart: "正在切换",
  verify: "正在校验",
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
  // 清单版本比见过的还旧：绝不能显示成"已是最新"，否则回退被伪装成正常。
  manifest_regression: "发布清单的版本比已见过的更旧（疑似缓存回旧），已暂停更新",
  agent_offline: "更新程序没在运行，按执行器类型启动后重试",
  agent_outdated: "更新程序版本过旧，先升级再试",
  version_unparsable: "当前是内部构建版本，无法自动更新",
  no_update: "已经是最新版本",
};

/** 更新程序过旧时的一句话（按 executor 分流，带上实际构建号）。 */
export function updaterOutdatedHint(executor: string | undefined, buildVersion?: string): string {
  const at = buildVersion ? `（当前构建 ${buildVersion}）` : "";
  if (executor === "dev") {
    return `本地更新器版本过旧${at}：重启 scripts/dev.ps1（它会用最新二进制重新拉起执行器）`;
  }
  return `更新程序版本过旧${at}：在部署机执行 sudo bash deploy/ld.sh updater 升级后再试`;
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
  build_timeout: "构建超时（机器太慢或网络太慢），可重试",
  deps_failed: "安装依赖失败（检查网络或镜像源）",
  backup_failed: "数据库备份失败，已中止（没有备份不升级）",
  disk_low: "磁盘空间不足（需要 12GB 以上），先清理旧镜像",
  switch_failed: "新版本启动失败（是否已回滚见上方结论）",
  verify_failed: "新版本没通过检查（是否已回滚见上方结论）",
  port_conflict: "宿主端口被占用，新版本无法监听（检查 8088 是否被其它进程/项目占用）",
  docker_unavailable: "Docker 守护不可用，无法切换容器",
  db_auth_failed: "新版本连接数据库认证失败（检查口令与角色）",
  migration_failed: "新版本执行数据迁移失败",
  container_exited: "新容器启动后退出或不健康",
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
 * 失败码 → 恢复步骤（只放步骤，不复述 FAIL_HINT 的那句话）。
 *
 * 分工是刻意的：FAIL_HINT 回答"为什么失败"，RUNBOOK 回答"现在做什么"。
 * 命令只用稳定的运维入口（ld.sh / compose），不要内联脚本内部细节。
 */
export const RUNBOOK: Record<string, string[]> = {
  switch_failed: [
    "先确认站点与管理台是否还能打开。",
    "在部署机执行 sudo bash deploy/ld.sh ps 查看容器状态。",
    "查看日志：cd deploy && docker compose logs --tail=200 backend。",
    "按「查看详细诊断」定位；若容器未运行，执行 sudo bash deploy/ld.sh upgrade <当前版本> 恢复。",
  ],
  verify_failed: [
    "先确认站点与管理台是否还能打开。",
    "打开「查看详细诊断」，重点看健康探测与后端日志。",
    "若数据库不可用，先恢复数据库，再重新执行更新。",
  ],
  rollback_failed: [
    "立即确认站点是否可访问（首页与管理台都试一次）。",
    "执行 sudo bash deploy/ld.sh ps，确认后端容器是否在运行。",
    "执行 cd deploy && docker compose logs --tail=200 backend 查看启动错误。",
    "按「查看详细诊断」处理；服务仍不可用时联系运维，不要反复点更新。",
  ],
  interrupted_during_switch: [
    "先确认管理台是否还能打开。",
    "能打开就点「重新读取状态」，让界面与后台对齐。",
    "执行 sudo bash deploy/ld.sh updater status 查看更新程序状态。",
    "服务不可用时按「查看详细诊断」处理，必要时联系运维。",
  ],
  data_epoch_changed: [
    "先确认站点是否可用。",
    "不要只回退镜像：新版本已改过数据库，会出现「旧代码 + 新数据」。",
    "用本次备份恢复：bash deploy/scripts/restore.sh --target-dsn <DSN> <备份文件> --i-know。",
    "恢复完成后再重新执行更新。",
  ],
  rollback_unavailable: [
    "先确认站点是否可用。",
    "旧版本镜像已被清理，无法自动回滚。",
    "重新下载同版本（或更高版本）后再试；仍失败请联系运维。",
  ],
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
      // 成功路径从 v2.8.2 起写 success，不会再到这里。
      // 走到这里说明是**回滚时**发现数据已迁移、放弃自动回滚 —— 容器可能停在
      // 新版起不来的状态，必须按危险处理；原来它显示"已完成"（绿），是反向误导。
      return {
        tone: "danger",
        title: "更新失败且未回滚",
        note: job.message || "数据已迁移，无法只回退镜像；请确认服务是否在运行",
      };
    }
    if (code === "interrupted_during_switch") {
      // step 区分"切换中断"与"回滚中断"：后者机器可能停在新旧之间，
      // 与前者动作相同（人工确认），但标题必须说清楚当前在退。
      if (job.step === "interrupted_rollback") {
        return {
          tone: "danger",
          title: "回滚中断",
          note: "回滚过程中失去联系，容器可能停在新旧之间；请先确认服务状态",
        };
      }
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
