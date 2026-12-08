# 一键更新执行器（可选）

> 主部署流程见 [`deploy/README.md`](../../README.md)。不装它也能部署，只是不能在管理台一键更新。

## 它是什么

后端二进制的一个子命令，常驻在宿主机上，负责：

```
下载新版本发布包 → 校验版本 → 备份 → 切换容器 → 健康检查 → 失败自动回滚
```

它必须运行在宿主机、而不是容器里：容器没有 Docker 控制权；
而且切换要重启后端，“新版本起不来”时得有一个还活着的进程负责回滚。

它下载的是对应 Tag 的**发布包**，不依赖 `git`，所以 ZIP 解压目录也能用。

## 安装 / 查看 / 卸载

```bash
sudo bash deploy/ld.sh updater            # 安装或重装（幂等）
sudo bash deploy/ld.sh updater status     # 查看状态和最近心跳
sudo bash deploy/ld.sh updater uninstall  # 卸载（不影响任务记录和备份）
```

装好后，登录管理台 → 点击顶栏右侧版本号 →「版本与更新」即可一键更新。

## 什么时候需要重装

通常不用。更新成功后执行器会把自己也换成新版本。

只有一种情况必须重装：程序提示“执行器过旧 / 协议版本不匹配”。
这时重跑一次 `sudo bash deploy/ld.sh updater` 即可（幂等，安全）。

## 它怎么连数据库

- 内置数据库：直连宿主机回环端口 `127.0.0.1:55432`。
- 外部数据库：使用 `deploy/.env` 里的 `DATABASE_URL`。
- 配置写在 `/etc/lingdong/updater.conf`（权限 600，含口令）。

## 排障

```bash
sudo systemctl status lingdong-updater
sudo journalctl -u lingdong-updater -n 100 --no-pager
sudo bash deploy/ld.sh updater status
```

- `status` 同时看两件事：systemd 说它活着，以及它最近有没有向数据库报到。
- 更新失败的文案和各阶段含义在管理台弹窗里直接显示；需要看代码时，
  失败码定义在 `backend/internal/service/releaseupdate/codes.go`，
  前端文案在 `web/src/components/admin/release/phaseCopy.ts`。

> 本地开发不需要装：`scripts/dev.ps1` 会自动以子进程方式拉起执行器，
> 设置 `LD_UPDATER=external` 可关闭。
