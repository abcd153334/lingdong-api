# 灵动 API 部署手册

> 这份文档从“一台空服务器”讲到“网站可用”。命令都可以直接复制。
> 遇到问题先看最后一节「常见问题」。
>
> **Web 创作端已独立部署**：本仓库不再内嵌 `/canvas/` 静态页；Web 端静态产物（`out/web`，
> 内附 `宝塔部署说明.txt`）是独立静态应用：跨注册域部署只需在 Web 根 `config.js` 配置 `apiBase`，
> 并在本仓库 `deploy/.env` 配置 `LD_ALLOWED_ORIGINS`（精确 https 来源，用于 CORS/CSRF/WS/媒体来源判定），
> 改完执行 `bash deploy/ld.sh up` 生效（`restart` 不会读取新配置）；浏览器业务
> 请求走开放接口 Bearer 面（`/api/user/*`、`/api/canvas-desktop/*`、`/api/apps/*`），
> 认证为应用内登录/注册弹窗 + `/api/user/login` 内存会话票，无第三方 Cookie/CSRF，无需改 Nginx。同源部署 `apiBase` 留空并使用 `/canvas/` 子目录。
> 面向非开发者的完整步骤见主仓库 `docs/guides/web-bt-deploy.md`。

## 目录

0. 你需要准备什么
1. 选择部署方式
2. 服务器一键部署（内置数据库，推荐）
3. 配置 HTTPS
4. 日常运维
5. 升级与回滚
6. 使用外部 PostgreSQL / Redis
7. 多机部署（进阶）
8. 用 AI 帮你部署
9. 配置速查
10. 目录与文件
11. 常见问题
附录 A：手工升级与回滚
附录 B：从旧版本迁移

---

## 0. 你需要准备什么

| 项目 | 要求 |
|---|---|
| 系统 | Linux（Ubuntu/Debian/CentOS/Alibaba Cloud Linux 均可） |
| 软件 | Docker 24+、Docker Compose v2、git、curl |
| 配置 | 2 核 4G 起步；磁盘可用空间 ≥ 20G |
| 权限 | 能执行 `sudo`（安装软件、管理 Docker） |
| 出网 DNS | 宿主机与容器必须能稳定解析外网域名（如支付渠道 `api.xunhupay.com`、镜像仓库 `ghcr.io`/`docker.io`）。**不要假设某个公共 DNS 一定可达**：部分主机出网 53（UDP/TCP）会被限速或整体阻断，表现为 `use-vc` 后仍超时、Docker 报 `dial tcp [2600:...]:443: connect: network is unreachable`。正确做法是先实测（`getent ahostsv4` + `curl`），若 53 不可靠则在本机部署加密 DNS 转发器（如 CoreDNS 监听 `127.0.0.1:53` 与 `docker0` 网关 `172.17.0.1:53`，`forward . tls://1.1.1.1 tls://1.0.0.1`）。**构建容器与运行容器都要覆盖**：Docker 会过滤宿主机 resolv.conf 里的回环 DNS，`/etc/docker/daemon.json` 必须写 `"dns": ["172.17.0.1"]`（否则构建容器回落到不可达的 `8.8.8.8/8.8.4.4`，表现为 `apt-get`/`npm`/`go` 解析失败）；firewalld 需放行 `172.17.0.0/16 → 53/tcp+udp`（否则构建容器访问网关 53 被 reject）；`/etc/resolv.conf` 指向 `127.0.0.1` 并在网卡/NetworkManager 配置持久化（`PEERDNS=no`、`DNS1=127.0.0.1`）；`coredns.service` 设 `After=docker.service` 并常驻。改完必须 `systemctl restart docker`（dockerd 缓存上游 DNS），再分别用构建容器与运行容器内 `nslookup`/`curl` 复验 |
| 端口 | 本机 `8088` 不被占用；要对外提供 HTTPS 时再准备 `80/443` |

先检查：

```bash
docker --version
docker compose version
git --version
curl --version
```

四条命令都能打印版本号，就可以直接跳到第 2 节。

### 缺 Docker / git 怎么装

**Ubuntu / Debian：**

```bash
sudo apt-get update
sudo apt-get install -y ca-certificates curl git
curl -fsSL https://get.docker.com | sudo bash
sudo systemctl enable --now docker
```

**CentOS / Alibaba Cloud Linux：**

```bash
sudo dnf install -y curl git
curl -fsSL https://get.docker.com | sudo bash
sudo systemctl enable --now docker
```

装完再执行一次 `docker --version && docker compose version` 确认。

> 国内网络拉取镜像慢时，可以给 Docker 配置镜像加速（修改 `/etc/docker/daemon.json`
> 的 `registry-mirrors` 后 `sudo systemctl restart docker`）。
> 构建期镜像源（apt / apk / npm / Go）默认在构建容器内自动探测官方与国内候选源，
> 按可用性与耗时排序并失败自动回退；`deploy/.env` 的 `APK_MIRROR` / `DEBIAN_MIRROR` /
> `NPM_REGISTRY` / `GOPROXY` 仅作首选（留空 = 全自动，填写后失败仍会回退到其余候选）。
> `bash deploy/ld.sh up` 每次先运行 `deploy/scripts/docker-mirror-probe.sh` 探测 Docker Hub
> 与 ghcr 可达性并提示（只提示不改 daemon 配置，`SKIP_MIRROR_CHECK=1` 可跳过）。
> 首次本地构建如果卡在 Alpine 或 npm，优先用预构建镜像：
> `bash deploy/ld.sh up --pull`。

---

## 1. 选择部署方式

| 方式 | 适合谁 | 你会得到什么 | 难度 |
|---|---|---|---|
| 内置数据库（默认） | 单机、试用、小规模 | 9 个容器：PostgreSQL、Redis，以及 7 个应用服务（backend、plugin-runner、5 个 canvas-worker-*） | 低 |
| 外部数据库 | 数据库已有专人维护，或要托管库 | 7 个应用服务容器（不含 PostgreSQL、Redis） | 中 |
| 多机 | 多台应用共用一个库和 Redis | 每台机器运行 7 个应用服务容器（backend、plugin-runner、5 个 canvas-worker-*） | 高，新手不建议 |

第一次部署请选「内置数据库」。确认业务跑通后，再考虑外部库或多机。

---

## 2. 服务器一键部署（内置数据库，推荐）

### 2.1 下载代码

```bash
git clone https://github.com/abcd153334/lingdong-api.git
cd lingdong-api
```

也可以下载最新 Tag 的 ZIP，解压后进入目录。两种方式版本号相同，都不需要手动指定版本。

### 2.2 启动

```bash
bash deploy/ld.sh up
```

仓库已内置统一 `deploy/.env`（仅核心 10 键，密钥默认留空，首次启动由 `init-env.sh` 自动生成各实例独立随机密钥并写回；`LD_ALLOWED_ORIGINS` 默认留空表示同源部署），
无需复制 `.env.example` 或手工填写；需要跨域、外部库或自定义密钥时由管理员直接修改 `deploy/.env`（非空值不会被脚本覆盖）。
`bash deploy/ld.sh up` 会完成：读取 `deploy/.env` → 构建或拉取镜像 → 启动数据库、缓存和应用 →
等待健康检查通过 → 打印管理台地址。

看到类似下面的输出就算成功：

```
PASS 深探通过（200）
  管理台: http://127.0.0.1:8088   账号 admin / admin123（首次登录强制改密）
```

### 2.3 首次登录与初始化

1. 在服务器本机打开 `http://127.0.0.1:8088`；如果人在外部，用 SSH 隧道或先按下一节配置 HTTPS。
   `8088` 默认只监听回环地址，直接用 `服务器IP:8088` 是打不开的。
2. 用 `admin` / `admin123` 登录，按提示修改密码。
3. 打开「渠道」，填一个上游地址和密钥；或启用一个内置预设。
4. 打开「模型」，确认至少一个模型在售。
5. 打开「应用 / 密钥」，创建一个 API KEY。

验证：

```bash
curl -sS http://127.0.0.1:8088/api/health
curl -sS http://127.0.0.1:8088/v1/models -H "Authorization: Bearer <你的KEY>"
```

> `8088` 默认只监听 `127.0.0.1`，**不要直接把 8088 开放到公网**。对外访问请配 HTTPS（下一节）。

---

## 3. 配置 HTTPS

`8088` 是明文端口，生产环境必须在它前面加一层 HTTPS。二选一：

| 方案 | 适合 | 做法 |
|---|---|---|
| 宝塔面板反代 | 机器上已经装了宝塔 | 建站 → 反向代理到 `http://127.0.0.1:8088` → 申请证书 → 用仓库模板覆盖 |
| 独立 nginx | 干净云主机 | 用 `deploy/edge/nginx/*.template` + certbot |

不管选哪种，下面 5 个值必须改：

| 配置 | 改成 | 不改的后果 |
|---|---|---|
| `proxy_read_timeout` | `960s` | 出图等长请求固定第 60 秒收到 504 |
| `proxy_send_timeout` | `960s` | 大响应或流式输出被中途掐断 |
| `proxy_buffering` | `off` | 图片和流式输出被缓冲，首字节很慢 |
| `client_max_body_size` | `256m` | 超过 1M 的参考图直接 413 |
| `/api/canvas/realtime`、`/api/canvas-desktop/realtime` Upgrade/Connection | 按模板透传升级请求（两个路径都要覆盖） | WebSocket 握手失败，实时协作/任务/聊天/助手事件全断 |

另外必须传 `X-Forwarded-Host $http_host`，否则登录可能 403、图片直链会指错地址。

详细步骤：

- 宝塔：[`deploy/edge/bt/README.md`](edge/bt/README.md)
- 独立 nginx：[`deploy/edge/README.md`](edge/README.md)

上线顺序：先只开 80 端口签证书 → 开 443 先不加 HSTS，验证通过 → 再加 HSTS。
浏览器记住 HSTS 后很难撤回，所以最后一步别急。

---

## 4. 日常运维

| 场景 | 命令 |
|---|---|
| 启动 / 应用改动 | `bash deploy/ld.sh up` |
| 停止（保留数据） | `bash deploy/ld.sh down` |
| 重启应用 | `bash deploy/ld.sh restart` |
| 容器状态 | `bash deploy/ld.sh ps` |
| 查看日志 | `bash deploy/ld.sh logs`（默认后端） |
| 健康检查 | `bash deploy/ld.sh health` |
| 部署前体检 | `bash deploy/ld.sh preflight` |
| 备份 | `bash deploy/ld.sh backup` |

备份建议放到独立目录并保留 14 天：

```bash
bash deploy/scripts/backup.sh --out /var/backups/lingdong --keep-days 14
```

备份包含数据库 dump、校验文件和可选的存储文件。`APP_ENCRYPTION_KEY` 不要放进备份包，
单独保管；它丢了，库里的渠道密钥和 API KEY 就解不开。

---

## 5. 升级与回滚

### 5.1 一键更新（推荐）

先在服务器上装一次更新执行器（只需要装一次）：

```bash
sudo bash deploy/ld.sh updater
```

之后：登录管理台 → 点击顶栏右侧的版本号 → 打开「版本与更新」→ 按提示更新。
执行器会自己下载新版本、备份、切换、等健康检查；失败会自动回滚。

查看执行器状态：

```bash
sudo bash deploy/ld.sh updater status
```

### 5.2 更新前要知道的一件事

有些新版本会同时改数据库里的数据。这种版本更新后，**不能只把程序退回去**，
必须连更新前的备份一起恢复。更新弹窗会明确提示；看到“数据已迁移”时不要手工降级。

### 5.3 手工升级与回滚

没有安装执行器、或者执行器不可用时，看附录 A。

---

## 6. 使用外部 PostgreSQL / Redis

### 6.1 什么时候用

- 数据库由 DBA 或云厂商托管；
- 多台应用要共用一个库；
- 本机不想跑数据库和 Redis 容器。

外部库模式下，`deploy/ld.sh up` 只启动全部应用服务容器（backend、plugin-runner、5 个 canvas-worker-*，共 7 个），PostgreSQL 和 Redis 由你准备。

### 6.2 准备数据库

在数据库服务器上执行（口令换成自己的强口令）：

```sql
CREATE ROLE lingdong LOGIN PASSWORD '<强口令>';
CREATE DATABASE lingdong OWNER lingdong;
```

确认三件事：

1. 数据库监听内网地址，防火墙只放行应用服务器 IP。
2. 应用服务器能连通数据库端口。
3. 数据库用户是库的 owner（需要建表、改表权限）。

### 6.3 准备 Redis

推荐 Redis 7，设置密码，并保持 `maxmemory-policy noeviction`。
Redis 里存限流计数和定时任务锁，被淘汰会导致限流失效或任务不执行。

### 6.4 配置并启动

仓库默认 `deploy/.env` 是内置数据库模式。切外部库时由管理员修改 `deploy/.env`（或删除它后执行 `bash deploy/ld.sh init --external` 重新生成外部模板），只需修改以下键：

```dotenv
DEPENDENCY_MODE=external
DATABASE_URL=postgres://lingdong:<口令>@<数据库IP>:5432/lingdong?sslmode=require
REDIS_ADDR=<RedisIP>:6379
REDIS_PASSWORD=<Redis口令>
```

同时移除或注释内置模式使用的 `POSTGRES_PASSWORD` 键。外部编排固定使用 30/10 连接池，无需配置连接池变量。

注意：

- 地址必须写数据库服务器的内网 IP 或域名，**不能写 `127.0.0.1`、`localhost`、
  `postgres`、`redis`**——这些在容器里指向容器自己。
- 口令建议只用字母、数字、下划线、短横线；有特殊字符时需要在 URL 里转义。
- `APP_ENCRYPTION_KEY` 不要改；它是库内密文的主密钥，必须和备份同源。

然后：

```bash
bash deploy/ld.sh preflight
bash deploy/ld.sh up
curl -sS http://127.0.0.1:8088/api/health?deep=1
```

健康检查里 `db` 和 `redis` 都是 `ok` 才算成功。
容器 healthcheck 用浅探 `/api/health` 作 liveness，`?deep=1` 留给监控/发布检查（避免依赖抖动触发 unhealthy/重启循环）。
上传/大体积路由可用 `LD_HTTP_UPLOAD_READ_TIMEOUT`（秒，默认 600）放宽读超时；内置连接池默认 100/20（内置 PostgreSQL 已显式 `max_connections=200`），外部编排固定 30/10，请保证外部库上限大于 30。

### 6.5 常见错误

| 现象 | 原因 | 处理 |
|---|---|---|
| 启动即退出 | 地址写了 `127.0.0.1` / `postgres` | 换成数据库服务器的内网 IP |
| 认证失败 | 口令错、URL 未转义、库用户无权限 | 用 `psql` 手工连一次确认 |
| 连接数不够 | 外部库 `max_connections` 过低 | 保证数据库上限大于 30（外部编排固定 30/10 连接池） |
| 定时任务不跑 | Redis 不可用（严格 leader 锁固定开启） | 修 Redis |

---

## 7. 多机部署（进阶）

> 新手请先用单机内置数据库。多机不是“性能开关”，配置错会比单机更脆弱。

多机要求下面各项同时满足：

1. 所有节点连**同一个** PostgreSQL 主库。
2. 所有节点连**同一个** Redis。
3. 所有节点的 `APP_ENCRYPTION_KEY` 完全一致（不一致会导致 A 机签的链接 B 机打不开）。
4. 对象存储必须是云存储（本地磁盘只属于一台机器）。
5. 所有节点时区一致，并开启 NTP 时间同步。
6. 每个实例设置唯一的 `LD_INSTANCE_ID`（默认取 hostname，容器同 hostname 时会冲突）。
7. 生产已预迁移或多机滚动升级时，可在 `.env` 设置 `LD_SCHEMA_MIGRATE=off` 跳过阻塞 DDL（启动仍校验 schema/索引）。
8. HTTPS/跨注册域部署按需设置 `LD_COOKIE_SECURE=true` 与 `LD_COOKIE_SAMESITE=none`（跨站必须配合 Secure）。

每台机器执行：

```bash
TAG="$(cat VERSION)"
TAG="$TAG" docker compose -p <节点名> \
  -f deploy/optional/cluster/docker-compose.node.yml up -d
```

`<节点名>` 每台不同（例如 `node1`、`node2`）。

多机的备份、恢复、升级按实际数据库和对象存储的运维方式执行；单机的
`backup.sh` / `ld.sh updater` 依赖本机数据库，不适用于多机。

---

## 8. 用 AI 帮你部署

你可以把 SSH 信息和一段提示词交给支持终端操作的 AI，让它按本手册部署。
提示词、验收标准和禁止事项在：

[`deploy/AI-DEPLOY-PROMPT.md`](AI-DEPLOY-PROMPT.md)

安全建议：

- 给 AI 用临时 SSH 密钥，部署完成后删除。
- 不要把数据库口令、支付密钥写进提示词。
- 要求 AI 遇到删除数据、重装系统、开放公网端口时先向你确认。

---

## 9. 配置速查

仓库已内置 `deploy/.env`（开箱即用默认值，仅保留核心 10 键）；完整说明见 `deploy/.env.example`。

| 键 | 用途 | 默认 |
|---|---|---|
| `APP_ENV` | 运行环境，生产填 `prod` | `prod` |
| `DEPENDENCY_MODE` | `builtin` 或 `external` | `builtin` |
| `APP_ENCRYPTION_KEY` | 库内密文主密钥 | 留空，首次 init 自动生成，勿随意更换 |
| `POSTGRES_PASSWORD` | 内置数据库口令 | 留空，首次 init 自动生成 |
| `REDIS_PASSWORD` | Redis 口令 | 留空，首次 init 自动生成 |
| `LD_IMAGE` | 镜像仓库名（不含版本号；runner/worker 镜像由它派生） | 已配置 |
| `APP_PORT` | 宿主机端口 | `8088` |
| `LD_ALLOWED_ORIGINS` | 跨域 Web 允许来源（留空 = 只允许同源） | 留空 |
| `PLUGIN_RUNNER_TOKEN` | 工具 runner 内部鉴权 token | 留空，首次 init 自动生成 |
| `LD_CANVAS_WORKER_SECRET` | 画布执行面共享密钥 | 留空，首次 init 自动生成 |

外部库模式额外填写 `DATABASE_URL`、`REDIS_ADDR`、`REDIS_PASSWORD`；特殊部署可按需在 `deploy/.env` 追加可选覆盖项（见 `.env.example`）：`LD_NODE_MODE`、`LD_CLUSTER_MODE`、`LD_TRUSTED_PROXIES`、`LD_TZ`、`LD_UPSTREAM_ALLOW_PRIVATE`、`LD_COOKIE_SECURE`、`LD_COOKIE_SAMESITE`、`LD_SCHEMA_MIGRATE`、`LD_INSTANCE_ID`、`LD_HTTP_READ_TIMEOUT`、`LD_HTTP_UPLOAD_READ_TIMEOUT`、`LD_ARCHIVE_BASE`。其余内部参数已硬编码，不再支持环境变量覆盖。

`LD_ALLOWED_ORIGINS` 默认留空（只允许同源）；独立 Web 跨域部署时在 `deploy/.env` 填写精确来源并执行 `bash deploy/ld.sh up`。
管理员修改 `deploy/.env` 后请自行管理该文件的版本差异。

旧版本 `.env` 中残留的已移除键不会报错（代码不再读取），可保留或清理为新 10 键；如旧部署自定义过数据库用户/库名/宿主端口或辅助服务镜像仓库名，请按新固定值（`lingdong`/`55432`）与 `LD_IMAGE` 派生规则调整。

---

## 10. 目录与文件

```
deploy/
  ld.sh                         统一入口
  docker-compose.yml            内置数据库编排
  docker-compose.external.yml   外部数据库编排
  backend.Dockerfile            应用镜像
  plugin-runner.Dockerfile      工具插件执行节点镜像
  canvas-worker.Dockerfile      画布执行节点镜像（助手 / 导出 / 白模 / Kiln / 本地模型）
  plugin-runner/                runner 运行产物（由主仓库脚本生成）
  canvas-worker/                画布执行节点运行产物（由主仓库脚本生成）
  .env                          默认部署配置（入库，开箱即用；管理员可修改）
  .env.example                  配置字典与默认值参考
  scripts/                      初始化、体检、备份、恢复、升级
  edge/                         HTTPS 入口模板（宝塔 / nginx）
  optional/agent/               一键更新执行器
  optional/cluster/             多机编排
```

---

## 11. 常见问题

**部署停在「探测地址」**
后端没起来，不是网络慢。先看日志：

```bash
( cd deploy && docker compose logs --tail=80 backend )
```

如果是 `password authentication failed ... 28P01`：`deploy/.env` 的口令和旧数据卷不一致。
`bash deploy/ld.sh up` 会自动对齐；不要执行 `down -v`，那会清空数据。

**版本显示 `dev`**
说明当前代码里没有可识别的 `VERSION`。用最新代码重新部署即可；不要手工改版本号。

**脚本报 `#!/usr/bin/env: No such file or directory`**
脚本带了 Windows 的 BOM 或换行符。重新拉取最新版本，或确认在服务器上用 `bash deploy/ld.sh up`。

**登录成功但马上 401**
前面没开 HTTPS，或 `LD_COOKIE_SECURE=true` 但访问的是 http。保持默认 `auto` 或配置 TLS。

**所有用户 IP 都是 127.0.0.1**
入口层没传真实 IP，或 `LD_TRUSTED_PROXIES` 少了 `127.0.0.1/32`。

**长请求固定第 60 秒 504**
入口层 `proxy_read_timeout` 还是 60s，改成 960s。

**上传图片 413**
入口层 `client_max_body_size` 还是 1m，改成 256m。

**历史图片/产物 410，新生成的正常**
对象只存在一台机器上；多机必须用云存储。

**定时任务不跑**
Redis 不可用（Worker 严格 leader 锁固定开启，不会自认 leader）。修 Redis。

---

## 附录 A：手工升级与回滚

### 手工升级

1. 下载目标版本的源码包：GitHub 仓库 → Tags → 选择版本 → Download ZIP。
2. 解压覆盖原目录，**保留** `deploy/.env` 和 `deploy/backups`。
3. 执行：

```bash
bash deploy/ld.sh up
```

`up` 会按包内 `VERSION` 构建并切换，数据卷不动。

如果用的是 git 克隆，也可以：

```bash
git fetch --tags --force
git checkout <目标版本>
bash deploy/ld.sh up
```

> 新版本仓库已内置默认 `deploy/.env`。已有部署如果原 `deploy/.env` 是未跟踪文件，直接 `git checkout` 可能因会被覆盖而失败：先备份并移走旧 `.env`，检出后再恢复管理员配置（可用 `git update-index --skip-worktree deploy/.env` 避免本地配置让 git 变脏）。管理员改过入库 `.env` 后，`git pull` 冲突需自行合并。

### 手工回滚

1. 下载上一版源码包，覆盖原目录（保留 `.env` 与 `backups`）。
2. `bash deploy/ld.sh up`。
3. 如果更新时提示过“数据已迁移”，先按备份恢复数据库，再启动旧版本。

> 只切镜像、不改源码的进阶做法：`bash deploy/scripts/upgrade.sh <版本> --app-only`。
> 它要求当前目录的编排与目标版本一致；普通用户不建议使用。

---

## 附录 B：从旧版本迁移

`v2.10.6` 以前的 ZIP 包没有发布包更新器，旧执行器无法自升级。
请手动解压 `v2.10.6` 或更新版本覆盖一次（保留 `deploy/.env` 与 `deploy/backups`），执行：

```bash
bash deploy/ld.sh up
sudo bash deploy/ld.sh updater
```

之后就可以在管理台一键更新。

---

## 附录 C：在线更新进度、资源清理与 `ld.sh up` 版本来源

- 管理台在线更新会显示真实进度：源码包下载字节、各镜像拉取字节；若回退到本地构建（无法获取字节总数），显示“进行中/本地构建中”而非固定百分比。
- 成功更新后只保留当前版本、上一版回滚镜像与仍在暂存的镜像；旧应用容器、旧镜像 tag、悬空镜像、7 天前构建缓存、`.update` 旧目录/备份与 `.release.rollback-*` 会清理。失败/回滚现场保留。悬空镜像清理固定开启，构建缓存固定保留 168 小时。
- 版本解析统一优先级：显式 `TAG` > 根 `VERSION` > `deploy/.release` > git exact tag。在线更新后旧 git checkout 不会再让 `bash deploy/ld.sh up` 拉取/启动旧版本；若源码与目标版本不一致且本地无镜像，请先 `git fetch --tags --force && git checkout <TAG>` 或执行 `bash deploy/ld.sh up --pull`。
- 发布包流程下 `.release.commit` 由执行器传入目标提交；`upgrade.sh` 的源码对齐检查与 `ld.sh` 使用同一口径。
