# 一键更新执行器（`lingdong-api updater`）

> 部署主流程见 [`deploy/README.md`](../../README.md)；本文只说明执行器的安装与原理。

后端只写一条任务行，执行器领取后按固定顺序执行：拉代码 → 体检 → 构建 → 备份 → 切换 → 校验，失败自动回滚。

## 它是什么

**同一个后端二进制的一个子命令**，不是第二个程序：

```bash
/opt/lingdong/updater/lingdong-api updater          # systemd 常驻（生产）
lingdong-api updater --once --dry-run --kind dev    # 排障：只打印将执行的命令
```

为什么不做成独立程序：执行器与后端**必须同源**。拆开就会出现"执行器 v2.4 + 后端 v2.6"的组合，而更新协议本身在变（两段式 prepare/apply、失败码、进度刻度）—— 版本错配的表现是"更新卡住"，且看不出原因。

## 为什么它必须独立于后端进程

后端容器里没有 Docker 控制权，也不该有：把 `docker.sock` 挂进一个对外提供 API 的进程，等于用一个 RCE 换一个按钮。所以执行器在宿主机上、以 root 运行，只调 `deploy/scripts/*` 里的白名单脚本。

同理它不能是后端的 goroutine：`apply` 要杀掉后端并替换它的二进制，"新版起不来"时必须还有活着的进程做回滚。

## 为什么装到 `/opt/lingdong/updater`

一次更新会 `git checkout` 工作区。运行中的程序不能依赖"自己的工作目录不会被改写"，更不能用 `bash` 边读边执行一个正在被替换的脚本（会读到半截语句）。运行副本必须在仓库之外。

`install.sh` 从**当前发布镜像**里抽 `/app/server` 装到该路径 —— 抽出来的就是"这次要跑的那一版"，不需要另发安装包，也就不会版本错配。

## 安装 / 升级

```bash
sudo bash deploy/ld.sh updater            # 装或重装（幂等），装完自动重启服务
sudo bash deploy/ld.sh updater status     # systemd 状态 + 库里最近心跳
sudo bash deploy/ld.sh updater uninstall  # 卸载（任务表与备份不受影响）
```

直接调用 `install.sh` 时必须显式传 `--repo`（它的默认路径与部署目录不是同一套布局）；
`deploy/ld.sh updater` 已自动带上当前部署目录，日常安装不需要记这个参数。

**升级应用后通常不需要重装执行器**：切换成功后它会用新镜像里的 `/app/server` 原子替换自己（`rename`，不是"哈希比较"），再由 systemd 拉起。启动时只修一件事：上次替换中断留下的 `.next` / `.prev`。

**只有一种情况必须重装**：`AgentModeVersion` 上调（协议版本变了）。此时旧执行器会被永久判成 `agent_outdated` —— 因为自升级的前提是"它认得新协议"。判据：

```bash
sudo bash deploy/ld.sh updater status    # 心跳里的协议版本应等于当前代码里的常量
```

拿不准时重跑一次 `sudo bash deploy/ld.sh updater` 也是安全的（幂等），它只是把"版本对得上"这件事变成确定的。

## 它怎么连数据库

- 内置库模式：直连宿主回环端口（compose 把 PG 发布到 `127.0.0.1:${PG_HOST_PORT:-55432}`）。
- 外部库模式：`deploy/.env` 的 `DATABASE_URL` 会写进 `/etc/lingdong/updater.conf`。
- 配置在 `/etc/lingdong/updater.conf`（权限 600，含口令）。

不走 `docker compose exec postgres psql` 的原因：docker 出问题时，那条路连"把失败原因写回任务表"都做不到，而那时最需要它。

## 自升级与启动自检

- 切换成功后：`docker cp <新镜像>:/app/server → <self>.next` → 当前文件备份为 `.prev` → `rename(next, self)` → 退出
- 下次启动时自检：`.next` 补齐半完成的替换，或从 `.prev` 恢复（断电/被 kill 的现场）
- 失败只记日志，不影响已完成的更新结果

## 排障

```bash
journalctl -u lingdong-updater -f          # 生产
tail -f <repo>/.dev/logs/updater.log       # 本地（由后端 supervise 拉起）
```

常见失败码与含义见 `web/src/components/admin/release/phaseCopy.ts` 的 `FAIL_HINT`（与 `backend/internal/service/releaseupdate/codes.go` 一一对应，有契约测试守住）。

**本地开发不需要装这个**：`scripts/dev.ps1` 启动后端时会自动以子进程方式拉起 `lingdong-api updater --kind dev`，退出后按退避重启。`LD_UPDATER=external` 可关闭自动拉起。
