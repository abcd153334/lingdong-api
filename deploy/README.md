# 灵动 API · 部署指南

> 一份文档完成部署：内置数据库、外部数据库、多机三种形态。
> 命令都在仓库根目录执行；页面与 API 在同一个进程里，只对外一个端口。

---

## 1. 3 分钟启动（内置数据库）

前置：Docker Engine ≥ 24、Docker Compose v2、`curl`；推荐有 `git` 与 `openssl`。

```bash
# 方式一：git（默认分支 main 即最新发布，不需要指定版本号）
git clone https://github.com/abcd153334/lingdong-api.git
cd lingdong-api
bash deploy/ld.sh up

# 方式二：下载 Tag 的 ZIP，解压后
bash deploy/ld.sh up
```

看到 `PASS 深探通过` 即完成。打开 `http://127.0.0.1:8088`，账号 `admin` / `admin123`。

> 发布身份来自仓库根 `VERSION`：git 克隆（含默认分支 main）与 Tag ZIP 得到同一个
> 版本号，更新走发布包下载 + 校验 + 切换，不再依赖 `.git` 或 checkout 到 tag。
>
> **一次性迁移**：`v2.10.5` 及更早的 ZIP 包没有发布包更新器，旧执行器无法自升级。
> 请手动解压 `v2.10.6` 覆盖一次（保留 `deploy/.env` 与 `deploy/backups`），执行
> `bash deploy/ld.sh up && bash deploy/ld.sh updater`；之后 ZIP 也能一键更新。

- **所有环境统一**使用出厂口令 `admin123`，首次登录强制改密。
- `ld.sh up` 结束时会直接打印这组账号口令，不需要翻日志或 `.env`。
- 初始口令只在**第一次建号**时生效；库已有管理员时不会重置密码。
- 旧版本的 `LD_BOOTSTRAP_ADMIN_PASSWORD` 已废弃；即使 `.env` 里还留着也会被忽略。

### 1.1 国内网络 / 构建失败

首次本地构建若卡在 Alpine APK、Docker Hub 或 GHCR：

```bash
# 直接用已发布镜像（推荐）
TAG=<TAG> bash deploy/ld.sh up --pull

# 或指定可用的构建源
APK_MIRROR=https://mirrors.ustc.edu.cn \
NPM_REGISTRY=https://registry.npmmirror.com \
GOPROXY=https://goproxy.cn,https://goproxy.io,direct \
bash deploy/ld.sh up
```

仍慢时给 Docker 配镜像加速（`/etc/docker/daemon.json` 的 `registry-mirrors`），
或用 `LD_IMAGE` 指向自己的镜像仓库（只写仓库名，不带 tag）。

---

## 2. 先选部署方式

| 形态 | 适用 | 启动方式 | 启动的容器 |
|---|---|---|---|
| 内置数据库（默认） | 单机、试用、小规模 | `bash deploy/ld.sh up` | backend + PostgreSQL + Redis |
| 外部数据库 | 数据库/缓存在其它服务器、托管库 | `bash deploy/ld.sh init --external` 后 `up` | 只有 backend |
| 多机 | 多台应用共用一个库与 Redis | 见 §11 | 每台一个 backend |

外部模式不会启动本地 PostgreSQL/Redis；数据库与 Redis 由你准备。

---

## 3. 使用外部 PostgreSQL + Redis

### 3.1 准备 PostgreSQL（在数据库服务器上）

推荐 PostgreSQL 14+（内置版本为 16）。用一个专用库和 owner 用户：

```sql
CREATE ROLE lingdong LOGIN PASSWORD '<强口令>';
CREATE DATABASE lingdong OWNER lingdong;
```

然后确认：

1. PostgreSQL 监听内网地址，安全组/防火墙只放行应用服务器 IP。
2. `pg_hba.conf` 允许应用服务器以 `scram-sha-256` 登录。
3. 数据库用户是库的 owner（需要建表、改表、建索引权限）。
4. 跨机器访问建议 `sslmode=require` 或 `verify-full`；内网可信环境才用 `disable`。
5. 连接数预算：`LD_DB_MAX_OPEN + 10 < max_connections`。
   很多托管库 `max_connections=100`，所以外部模式默认 `LD_DB_MAX_OPEN=30`。
6. 如果前面有 PgBouncer：必须用 session pooling 或直连；事务池会让
   `pg_advisory_lock` 失效，迁移可能失败。

验证：

```bash
psql "postgres://lingdong:<口令>@<db-host>:5432/lingdong?sslmode=require" -c 'select 1'
```

### 3.2 准备 Redis（在缓存服务器上）

推荐 Redis 7。当前后端只支持**单地址 + 密码认证**：

- 不支持 TLS、Sentinel、Cluster，也不支持 Redis 6+ 的自定义 ACL 用户名。
- 必须使用 `default` 用户 + `requirepass`。
- 放在内网/私网，或通过 stunnel/TCP 代理提供 TLS。

`redis.conf` 关键项：

```conf
requirepass <强口令>
bind 127.0.0.1 <本机内网IP>
protected-mode yes
maxmemory-policy noeviction
```

`noeviction` 很重要：Redis 里存限流键和 leader 锁，被淘汰会导致限流失效或定时任务异常。
建议使用独立 Redis 实例或独立 `REDIS_DB`，避免与其它系统 key 冲突。

验证：

```bash
REDISCLI_AUTH='<口令>' redis-cli -h <redis-host> -p 6379 --no-auth-warning ping
```

### 3.3 应用服务器配置（只改 3 行）

```bash
bash deploy/ld.sh init --external
```

它会生成 `deploy/.env`，并自动填好加密密钥、管理员口令、镜像仓库等。你只需要改：

```dotenv
DATABASE_URL=postgres://lingdong:<口令>@<db-host>:5432/lingdong?sslmode=require
REDIS_ADDR=<redis-host>:6379
REDIS_PASSWORD=<redis口令>
```

注意：

- 地址必须用数据库服务器的内网 IP/域名；**不能写 `127.0.0.1`、`localhost`、`postgres`、`redis`**。
  后端运行在容器里，这些值会连到容器自己或不存在的主机。
- 口令建议只使用 `[A-Za-z0-9_-]`，或在 URL 中做百分号编码。
- `APP_ENCRYPTION_KEY` 不要改；它是库内密文的主密钥，必须与备份同源。
- 单机外部库保持 `LD_CLUSTER_MODE=0`；设 1 是多机语义，会要求云存储。

### 3.4 启动与验证

```bash
bash deploy/ld.sh preflight
bash deploy/ld.sh up
curl -sS http://127.0.0.1:8088/api/health?deep=1
```

预期健康检查中 `db` 与 `redis` 都是 `ok`。`preflight` 会检查：

- 占位地址、回环地址、内置服务名；
- 宿主机 `psql`/`redis-cli` 能否连通（没有客户端时只告警）；
- 数据库用户是否有建表权限；
- `LD_DB_MAX_OPEN + 10 < max_connections`；
- Redis `maxmemory-policy` 是否是 `noeviction`。

如果数据库只允许容器网段访问、宿主机 `psql` 连不上，可临时：

```bash
SKIP_EXTERNAL_CHECK=1 bash deploy/ld.sh preflight
```

跳过后必须用 `/api/health?deep=1` 验证。

### 3.5 外部库注意事项

| 事项 | 要求 |
|---|---|
| 地址 | 内网 IP/域名；禁止 `127.0.0.1` / `localhost` / `postgres` / `redis` |
| 数据迁移 | 新库首次启动会自动建表、写种子、创建管理员 |
| 多机 | 必须同一个 PostgreSQL、同一个 Redis、同一个 `APP_ENCRYPTION_KEY` |
| 存储 | 单机可用本地卷；多机必须云存储 |
| 备份/升级 | 宿主机需要 `pg_dump`/`psql`/`pg_restore`；缺失时脚本会明确报错 |
| Redis | 无 TLS/Cluster/Sentinel/自定义 ACL；用内网或代理 |
| 连接数 | 外部模式默认 30/10；大库可调高，但要满足预算 |

### 3.6 从内置库迁移到外部库

有存量数据时，不能直接改 `.env` 后启动一个空外部库。顺序：

1. 内置模式运行 `bash deploy/scripts/backup.sh`，拿到 dump + verify 文件。
2. 在外部 PostgreSQL 建空库与 owner 用户。
3. 用宿主 `pg_restore` 把 dump 恢复到外部库，并用 verify 文件核对 9 项账务指纹。
4. 保留原 `APP_ENCRYPTION_KEY` 不变。
5. 停掉内置栈：`bash deploy/ld.sh down`（**改 `.env` 之前执行**；不要用 `down -v`）。
6. 编辑 `.env`：`DEPENDENCY_MODE=external`、`DATABASE_URL`、`REDIS_ADDR`、`REDIS_PASSWORD`。
7. `bash deploy/ld.sh up`，确认旧 `postgres`/`redis` 容器被移除、`storagedata` 卷还在。
   `ld.sh up` 会带 `--remove-orphans` 清理旧容器，但不会删除数据卷。
8. 用 `/api/health?deep=1` 与随机抽样产物验证。

Redis 不需要迁移：它只存限流计数与 leader 锁，换新实例后计数归零、leader 最迟约 90 秒重新选出。

---

## 4. 对外 HTTPS

本系统只暴露 `127.0.0.1:8088`，前面必须有一层终止 TLS 的入口。二选一：

| | 宝塔面板反代 | 独立 nginx |
|---|---|---|
| 适用 | 机器已有宝塔 | 干净云主机 |
| 配置 | 网站 → 反向代理 → `http://127.0.0.1:8088` | `deploy/edge/nginx/*.template` + certbot |
| 模板 | `deploy/edge/bt/` | `deploy/edge/nginx/` |

宝塔面板默认值有 4 个必须改：

| 配置 | 改成 | 不改的后果 |
|---|---|---|
| `proxy_read_timeout` | `960s` | 同步等图请求固定第 60 秒 504 |
| `proxy_send_timeout` | `960s` | 大响应/流式回程被掐断 |
| `proxy_buffering` | `off` | 图片与 SSE 被缓冲 |
| `client_max_body_size` | `256m` | 超过 1 MiB 的参考图直接 413 |

另外必须传 `X-Forwarded-Host $http_host`。细节见 `deploy/edge/README.md` 与 `deploy/edge/bt/README.md`。

> 不要把 8088 直接开放公网。它是明文口，生产会话 Cookie 只应在 HTTPS 上传输。

---

## 5. 首次登录与初始化

1. 浏览器打开 `https://<域名>/`（或本机 `http://127.0.0.1:8088`）。
2. 用 `admin` / `admin123` 登录；首次强制改密。
3. 管理台 → 渠道：填上游地址与密钥，或启用一个内置预设。
4. 管理台 → 模型：确认至少一个模型在售（没有在售模型时网关回 503）。
5. 管理台 → 应用/密钥：创建 API KEY。

最小验证：

```bash
curl -sS https://<域名>/v1/models -H "Authorization: Bearer $KEY" | head -c 400
```

---

## 6. 日常运维

| 场景 | 命令 |
|---|---|
| 启动/应用改动 | `bash deploy/ld.sh up` |
| 停止（保留数据） | `bash deploy/ld.sh down` |
| 容器状态 | `bash deploy/ld.sh ps` |
| 日志 | `bash deploy/ld.sh logs`（默认 backend） |
| 浅探 + 深探 | `bash deploy/ld.sh health` |
| 体检 | `bash deploy/ld.sh preflight` |
| 备份 | `bash deploy/ld.sh backup` |
| 恢复 | `bash deploy/ld.sh restore <dump> --target-dsn <DSN> --i-know` |
| 升级 | `git checkout <TAG>` → `bash deploy/scripts/upgrade.sh <TAG> --app-only` |
| 回滚 | `git checkout <旧TAG>` → `upgrade.sh <旧TAG> --app-only --no-backup --no-drain` |
| 一键更新代理 | `sudo bash deploy/ld.sh updater` |

本地开发（无 Docker）的更新见 `deploy/optional/agent/README.md` 最后一节。

---

## 7. 备份与恢复

备份三件套，缺一不可：

1. PostgreSQL（`backup.sh` → dump + 9 项账务指纹 + sha256）。
2. 对象存储或 `storagedata` 卷（云厂商版本控制，或 `--with-storage`）。
3. `APP_ENCRYPTION_KEY`（单独保管，**不要**放进备份包）。

内置库 / 外部库都使用：

```bash
bash deploy/scripts/backup.sh --out /var/backups/lingdong --keep-days 14
```

外部库模式需要宿主机有 `pg_dump`/`psql`；没有时脚本会给出安装命令与手工命令。
建议把 dump + verify 复制到异机，并单独保管 `APP_ENCRYPTION_KEY`。

恢复必须恢复到**新库**：

```bash
bash deploy/scripts/restore.sh lingdong-<时间戳>.dump \
  --target-dsn "postgres://lingdong:<口令>@<db-host>:5432/lingdong_restore?sslmode=require" \
  --verify lingdong-<时间戳>.verify.txt --i-know
```

脚本会拒绝非空目标库（除非 `--force`），并比对 9 项账务指纹。

---

## 8. 升级与回滚

> 发布前先更新仓库根 `VERSION` 为目标 tag；`tag-release.sh` 与 CI 会校验
> `VERSION == TAG`。Tag ZIP 和 git 克隆都靠它识别发布身份。

镜像标签即版本，禁止 `latest` 进生产：

```bash
git fetch --tags --force
git checkout <TAG>
bash deploy/scripts/upgrade.sh <TAG> --app-only
```

- `--app-only` 只切应用容器，不重建数据库/Redis。
- `upgrade.sh` 会依次做：体检 → 备份 → 排空 → 切换 → 等健康。
- `deploy/.release` 里的 `data_epoch` 记录数据迁移指纹；它变了，回滚必须连备份一起恢复。

回滚：

```bash
git checkout <旧TAG>
bash deploy/scripts/upgrade.sh <旧TAG> --app-only --no-backup --no-drain
```

`data_epoch` 变过时，只回退镜像会得到「旧代码 + 新数据」，必须走 `restore.sh`。

---

## 9. 常见问题

**打开 502 / 连不上**
```bash
curl -sS http://127.0.0.1:8088/api/health?deep=1
```
本机通、域名不通 → 入口上游写错了（应为 `http://127.0.0.1:8088`）。

**登录 200，之后全 401 / 立刻掉线**
入口不是 HTTPS，或 `LD_COOKIE_SECURE=true` 但访问 http。改回 `auto` 或配 TLS。

**所有用户 IP 都是 127.0.0.1**
`LD_TRUSTED_PROXIES` 少了 `127.0.0.1/32`。

**固定第 60 秒收到 HTML 504**
入口层 `proxy_read_timeout` 还是 60s；改成 960s。

**上传图片 413**
入口层 `client_max_body_size` 还是 1m；改成 256m。

**定时任务不跑**
Redis 不可用且 `LD_LEADER_LOCK_STRICT=1`。修 Redis；单实例可临时设 0。

**历史产物/图片 410，新生成的正常**
对象只落在一台机器；多机必须切云存储。

**部署停在「探测地址」**
不是网络慢，是后端没起来（容器可能在重启循环）。`ld.sh up` 现在会自动打印后端
最近日志；首行若是 `password authentication failed for user "lingdong" (SQLSTATE 28P01)`：
`deploy/.env` 的数据库凭据与已有 `pgdata` 卷不一致。`ld.sh up` 会在启动编排前按
**后端实际使用的连接串**自动认证并对齐数据库口令（数据不动）。若提示无法自动修正，
恢复原来的 `.env`，或按提示手工 `ALTER ROLE`。**不要 `down -v`**，那会清空数据。
内置模式若同时存在 `DATABASE_URL`，它会覆盖 `POSTGRES_*`，建议删掉让口令只有一个来源。

**容器反复重启**
```bash
docker compose logs --tail=80 backend | head -20
```
常见首行：密钥配置不安全、数据库连不上、集群模式要求云存储。按提示改。

**外部库模式启动失败**
先看 `preflight` 输出：占位地址、回环地址、口令、SSL、权限、连接数都会被指出。

---

## 10. 配置速查

| 键 | 用途 | 默认 |
|---|---|---|
| `APP_ENV` | prod/dev/test | 必填 |
| `APP_ENCRYPTION_KEY` | 库内密文主密钥 | 必填，至少 16 位 |
| `LD_IMAGE` | 镜像仓库名（不含 tag） | init 自动写入 |
| `DEPENDENCY_MODE` | `builtin` / `external` | 不写 = builtin |
| `POSTGRES_PASSWORD` | 内置库口令 | 内置模式必填 |
| `DATABASE_URL` | 外部库地址 | 外部模式必填 |
| `REDIS_ADDR` | Redis 地址 | 内置 `redis:6379`，外部必填 |
| `REDIS_PASSWORD` | Redis 口令 | 内置必填，外部建议 |
| `APP_PORT` | 宿主入口端口 | 8088 |
| `LD_COOKIE_SECURE` | Cookie Secure | auto |
| `LD_TRUSTED_PROXIES` | 反代网段 | `172.29.0.0/24,127.0.0.1/32` |
| `LD_DB_MAX_OPEN` | 数据库连接池 | 内置 100，外部 30 |
| `LD_CLUSTER_MODE` | 多机共库 | 0 |

完整字典见 `deploy/.env.example`。

---

## 11. 多机（进阶）

多机要求同时满足：

1. 同一个 PostgreSQL 主库。
2. 同一个 Redis。
3. 同一个 `APP_ENCRYPTION_KEY`（不一致会导致 A 机签的链接 B 机 410）。
4. 对象存储必须是云存储（本地磁盘只属于一台机器）。
5. `LD_TZ` 一致，且机器 NTP 同步。
6. 连接数预算：`节点数 × LD_DB_MAX_OPEN + 10 < max_connections`。

每台机器：

```bash
TAG=<TAG> docker compose -p <节点名> \
  -f deploy/optional/cluster/docker-compose.node.yml up -d
```

单机的 `backup.sh`/`restore.sh`/`ld.sh updater` 依赖本地 PostgreSQL；多机的备份、
恢复与升级请按数据库/对象存储的实际运维方式执行。

---

## 12. 目录与脚本

```
deploy/
  ld.sh                        统一入口（up/down/logs/health/backup/upgrade…）
  docker-compose.yml           内置数据库：backend + postgres + redis
  docker-compose.external.yml  外部数据库：只有 backend
  backend.Dockerfile           前端构建 → Go 构建（内嵌 dist）→ 运行镜像
  .env.example                 配置字典（不是让你整份复制）
  scripts/                     init-env / preflight / backup / restore / upgrade / tag-release
  edge/                        TLS 入口模板（宝塔 / 独立 nginx）
  optional/agent/              管理台一键更新执行器
  optional/cluster/            多机编排
```

发布镜像由 GitHub Actions 在打 tag 时构建并推送到
`ghcr.io/abcd153334/lingdong-api`（amd64 + arm64）。
