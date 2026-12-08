# 用 AI 部署（提示词模板）

> 把下面的提示词复制给支持终端操作的 AI（Trae、Claude、Cursor 等），
> 它会按 [`deploy/README.md`](README.md) 的步骤在服务器上执行。
> 你也可以只把这份文件交给 AI，让它自己读步骤。

## 安全前提（先读）

- 建议新建一个**临时 SSH 密钥**给 AI 使用，部署完成后删除。
- 不要把数据库口令、支付密钥、云厂商 AK 写进聊天记录；让 AI 从服务器上的
  `deploy/.env` 读取。
- AI 遇到下面操作必须先问你：删除数据、重建服务器、开放公网端口、执行 `down -v`。
- 部署前确认服务器上没有正在运行的同名业务；如果有，先备份。

## 提示词：部署到 Linux 服务器

把尖括号里的内容换成你的信息，然后整段发给 AI：

```text
你是一名运维工程师。请通过 SSH 登录我的服务器，部署「灵动 API」。

服务器信息：
- 地址：<服务器IP>
- SSH 端口：<22>
- 用户名：<root 或你的用户>
- 认证方式：<密钥路径 / 密码>
- 部署目录：</www/wwwroot/lingdong-api>
- 是否有域名：<没有 / 域名是 api.example.com>

要求：
1. 先检查系统版本、CPU/内存/磁盘，执行：
   docker --version
   docker compose version
   git --version
   curl --version
2. 缺 Docker 或 git 时按 Ubuntu/Debian 或 CentOS 系安装；装完再次检查版本。
3. 下载代码并启动：
   git clone https://github.com/abcd153334/lingdong-api.git
   cd <部署目录>
   bash deploy/ld.sh up
   如果服务器上已有旧目录，不要删除；先备份 deploy/.env 和 deploy/backups。
4. 启动完成后验证：
   curl -sS http://127.0.0.1:8088/api/health
   curl -sS http://127.0.0.1:8088/api/health?deep=1
   两个请求都应返回 200。
5. 告诉我：访问地址、初始账号（admin / admin123）、当前版本号、
   下一步该在管理台做什么（改密、配渠道、建 KEY）。
6. 不要把 8088 开放到公网；需要 HTTPS 时，按 deploy/README.md 第 3 节操作，
   先只开 80 签证书，再加 443。
7. 遇到以下情况必须先停下来问我：
   - 需要删除数据或执行 docker compose down -v
   - 端口被占用、数据库口令不一致、服务反复重启
   - 需要修改防火墙或开放新端口

完成后请输出一份简短报告：执行了哪些命令、健康检查结果、访问地址、遗留问题。
```

## 提示词：已有部署，升级到最新版

```text
请登录 <服务器IP>，把 <部署目录> 的灵动 API 升级到最新版本。

要求：
1. 先记录当前版本和容器状态：
   bash deploy/ld.sh ps
   curl -sS http://127.0.0.1:8088/api/health
2. 先做备份：
   bash deploy/ld.sh backup
3. 按 deploy/README.md 第 5 节升级；优先使用管理台「版本与更新」。
   如果执行器不可用，再用附录 A 的手工方式。
4. 升级后验证 /api/health 和 /api/health?deep=1 都是 200，并确认 version 变了。
5. 如果新版本起不来，不要删除数据；按升级日志回滚，并把失败原因告诉我。
```

## 提示词：本地开发环境

```text
请在我的电脑上搭好「灵动 API」的本地开发环境。
先检测操作系统，以及 Go、Node、pnpm、PostgreSQL、Redis 是否已安装；
缺什么告诉我安装命令，不要直接改业务代码。

本机要求：
- Go 1.22+
- Node 22+、pnpm 12
- PostgreSQL 16（业务库和测试库）
- Redis 7（或兼容版本）

启动方式：
- 后端：在 backend/ 下 `go build ./...`，按 README「开发」章节启动；
- 前端：在 web/ 下 `pnpm install && pnpm build`；
- 数据库和 Redis 可以用 Docker 起临时实例，也可以装本机版。

完成后验证：
- 后端 /api/health 返回 200
- 前端开发地址可以打开
- 管理台可以用 admin / admin123 登录

遇到需要管理员权限、修改系统配置、删除数据目录时先问我。
```

## 验收清单

让 AI 在结束前逐条确认：

- [ ] `docker compose version` 正常
- [ ] `bash deploy/ld.sh ps` 三个容器都是 running（外部库模式只有后端）
- [ ] `/api/health` 返回 200，`/api/health?deep=1` 返回 200
- [ ] 版本号不是 `dev`
- [ ] 管理台能登录，首次登录触发了改密
- [ ] 8088 只监听 `127.0.0.1`
- [ ] 已告诉我去哪里改密码、建渠道、建 KEY

## 禁止事项

- 不要在提示词或聊天里写明文数据库口令、支付密钥、云 AK。
- 不要让 AI 执行 `docker compose down -v`（会删数据卷）。
- 不要把 8088 直接开放公网。
- 不要在未备份的情况下升级或恢复数据库。
