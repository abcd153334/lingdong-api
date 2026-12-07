# 灵动 API · 部署

> **三个数字**：3 个容器、1 个公网入口端口、0 个需要手填的必填配置（密钥自动生成）。
> 页面与 API 在同一个进程里（前端产物 `go:embed` 进二进制），所以没有独立的 nginx 容器，
> 也没有第二层转发头可配错。

```bash
git clone https://github.com/abcd153334/lingdong-api.git lingdong-api
cd lingdong-api
bash deploy/ld.sh up
```

看到 `PASS 深探通过` 就完成了。打开 `http://127.0.0.1:8088`，用账号 `admin` 登录。

生产（`APP_ENV=prod`）的初始口令由 `ld.sh init` 生成并写入 `deploy/.env` 的
`LD_BOOTSTRAP_ADMIN_PASSWORD`（权限 600）；`ld.sh up` 只提示位置，不打印明文。
它只在**首次建号**时生效，且必须 ≥12 位、无空白、至少含 3 类字符。
dev/test 才使用出厂口令 `admin123`，并在首个登录强制改密：

> 想跳过强制改密（CI、自动化建环境）：部署前 `export LD_BOOTSTRAP_ADMIN_PASSWORD='...'`。
> 生产环境不要用 `admin123` 之类的弱口令。

**改过之后忘了怎么办**：库里存的是 bcrypt，读不出原文。库还在就新建一个管理员重置；
库也没了就用备份恢复（见 §6）。

版本号不用手写：`ld.sh up` 会读当前 checkout 的 tag 注入二进制，`/api/health` 的
`version` 与 tag 一致；不带 tag 的 checkout（如直接下压缩包）才会落在 `dev`。

> 生产环境请务必在它前面加一层 TLS（见 §4）。`APP_ENV=prod` 下会话 Cookie 默认按请求协议
> 决定是否带 `Secure`，所以明文入口**能**登录；但会话票据会以明文过链路，只适合首次验证。

---

## 0. 桌面端调用日志前置（报文留存）

桌面端「AI 模型管理 → 调用日志」的云端请求/响应正文来自服务端 `call_io`：

- **默认关闭**；需要时在 `deploy/.env` 显式追加 `LD_CALL_IO=1`。不开启时账单/耗时/token 仍可见，
  详情会提示「未开启调用报文留存或已过保留期」。
- 正文默认 `LD_CALL_IO_BODY=full`（脱敏后保存）；合规收紧可改 `meta`（只留结构摘要）。
- 默认保留 7 天（`LD_CALL_IO_RETENTION_DAYS`）；超过后详情只剩账单。
- 需要逐帧 SSE 原文时额外设 `LD_CALL_IO_SSE=1`（存储成本更高）；默认只留聚合后的最终文本与帧数。

---

## 1. 它长什么样

| 容器 | 作用 | 对外 |
|---|---|---|
| `lingdong-backend` | Go 单进程：页面 + `/api` + `/v1` + `/f/` | 公网入口 `127.0.0.1:8088` |
| `lingdong-postgres` | 业务库（命名卷 `pgdata`） | compose 内网 + 宿主回环 `127.0.0.1:55432`（供更新执行器） |
| `lingdong-redis` | 限流桶、验证码、worker leader 锁（命名卷 `redisdata`） | 仅 compose 内网 |

- **只有一个对外端口** `127.0.0.1:8088`（`.env` 的 `APP_PORT` 可改），且只绑回环 ——
  对外服务必须在它前面放一层终止 TLS 的入口。
- 上传/产物落 `storagedata` 卷（容器内 `/app/data`）。
- 配置只有一个文件：`deploy/.env`，由 `ld.sh init` 生成（3 个随机密钥 + 生产初始管理员口令，权限 600）。
  **它一旦丢失，库内密文（渠道密钥、托管密钥、直链签名）就解不开了** —— 请与数据库备份一起保管。

---

## 2. 日常命令

```bash
bash deploy/ld.sh up            # 启动 / 应用改动（自动生成 .env、构建、等健康）
bash deploy/ld.sh up --pull     # 用发布镜像启动：prod 必须指定 TAG；dev 无 TAG 才用 :latest
                                #  拉不到会自动退回本地构建，国内网络不必先祈祷
bash deploy/ld.sh ps            # 容器状态
bash deploy/ld.sh logs          # 跟踪 backend 日志（默认）
bash deploy/ld.sh health        # 浅探 + 深探（DB/Redis 真可用）
bash deploy/ld.sh restart       # 重启应用容器（不重建）
bash deploy/ld.sh down          # 停止（保留卷与数据）
bash deploy/ld.sh preflight     # 部署前体检（可选）
```

底层就是 `docker compose -f deploy/docker-compose.yml`，没有额外守护进程。

### 2.1 国内网络 / 构建失败（Alpine APK、Docker Hub、GHCR）

最常见的报错是：

```
ERROR: unable to select packages:
  ca-certificates (no such package)
  tzdata (no such package)
  wget (no such package)
```

原因不是 Dockerfile 写错，而是构建期访问 `dl-cdn.alpinelinux.org` 超时/被限速，`apk add`
拿不到包索引。当前 `backend.Dockerfile` 已默认切换到阿里云 APK 源，并在失败时自动尝试
USTC / 清华源；仍失败时用 `--build-arg` 覆盖：

```bash
# 最快：直接用已发布镜像，完全跳过本地构建
TAG=<TAG> bash deploy/ld.sh up --pull

# 需要本地构建：指定可用 APK 源（也可写进 deploy/.env）
APK_MIRROR=https://mirrors.ustc.edu.cn bash deploy/ld.sh up

# 同时覆盖 npm / Go 代理
NPM_REGISTRY=https://registry.npmmirror.com \
GOPROXY=https://goproxy.cn,https://goproxy.io,direct \
bash deploy/ld.sh up
```

Docker Hub 的 `node` / `golang` / `alpine` 基础镜像也可能慢。给 Docker 配镜像加速
（地址用你自己的加速器，不是本仓能内置的）：

写入 `/etc/docker/daemon.json`：

```json
{ "registry-mirrors": ["https://<你的镜像加速地址>"] }
```

```bash
systemctl restart docker
```

GHCR 的预构建镜像慢时，用 `LD_IMAGE` 指向自己的镜像仓库（只写仓库名，不含 tag）：

```bash
# deploy/.env
LD_IMAGE=registry.example.com/you/lingdong-api
```

> 生产 `--pull` 必须带明确 `TAG`（`ld.sh` 会拒绝无 TAG 的 `latest`）。
> 预构建镜像拉不到时 `ld.sh up --pull` 会自动回退本地构建，本地构建再回退上面三个镜像源。

---

## 3. 配置

`ld.sh init` 生成最小键集，全部自动填好：

| 键 | 说明 |
|---|---|
| `APP_ENV` | `prod`（默认）/`dev`/`test`。缺省会拒绝启动 |
| `POSTGRES_PASSWORD` | 库口令，同时用于派生 `DATABASE_URL`；只允许 `A-Za-z0-9_-` |
| `REDIS_PASSWORD` | Redis 口令（限流键与 leader 锁都在里面） |
| `APP_ENCRYPTION_KEY` | 库内密文主密钥，**全节点同值、与备份分开保管** |
| `LD_IMAGE` | 镜像仓库名，**不含 tag**；版本由 `TAG` 决定 |
| `LD_COOKIE_SECURE` | `auto`（默认）/`true`/`false`：`auto` = https 才给 Cookie 加 `Secure` |
| `APP_PORT` | 公网入口端口，默认 8088 |

生产首次启动还会自动生成 `LD_BOOTSTRAP_ADMIN_PASSWORD`（强随机，仅首次建号生效）。

其余开关（时区、可信代理、跨域、指标、留存、并发）都是可选，键名与默认值见
[`.env.example`](.env.example) —— 它是字典，不需要复制。

三条容易踩的：

1. **`LD_TRUSTED_PROXIES` 必须含 `127.0.0.1/32`**（编排默认已含）。入口在宿主机上时，
   容器看到的来源是回环；不信任它，所有公网用户会被当成同一个 IP，限流与登录锁定互相误伤。
2. **`APP_ENCRYPTION_KEY` 不要改**。改了口令只需重建库；改了密钥，库还在但密文全废。
3. **数据库只绑宿主回环**（默认 `127.0.0.1:55432`，公网不可达；给更新执行器直连用）。
   排障用 `docker compose exec postgres psql -U lingdong -d lingdong`。

---

## 4. 对外提供服务（二选一）

两条路的共同点：**在 443 上终止 TLS，然后把请求原样转给 `http://127.0.0.1:8088`**。
gzip、静态缓存头、安全响应头都由应用自己下发，入口层不需要再配一遍
（重复配置只会出现两套真相源）。

### A. 宝塔面板反代（已有面板的机器）

1. 网站 → 添加站点（纯静态即可，PHP 选「静态」）→ 申请 Let's Encrypt 证书 → 开强制 HTTPS。
2. 网站 → 设置 → 反向代理 → 目标 `http://127.0.0.1:8088`，发送域名 `$http_host`。
3. 面板生成的 `/www/server/panel/vhost/nginx/proxy/<域名>/proxy.conf` 会被面板改写，
   建议直接用仓里的模板整体覆盖（含超时、请求体上限、`X-Forwarded-Host`）：

```bash
F=/www/server/panel/vhost/nginx/proxy/<域名>/proxy.conf
cp "$F" "$F.bak.$(date +%s)"
sed -e 's|__UPSTREAM__|http://127.0.0.1:8088|g' deploy/edge/bt/proxy.conf.template > "$F"
/www/server/nginx/sbin/nginx -t && /www/server/nginx/sbin/nginx -s reload
```

细节（为什么单独给 `/api/icons/` 一段、为什么要 `$http_host`）见
[`deploy/edge/bt/README.md`](edge/bt/README.md)。

### B. 独立 nginx（干净机器）

```bash
apt install -y nginx certbot
sed -e 's|__DOMAIN__|api.example.com|g' \
    -e 's|__WEBROOT__|/var/www/letsencrypt|g' \
    -e 's|__UPSTREAM__|http://127.0.0.1:8088|g' \
    deploy/edge/nginx/lingdong.tls.conf.template > /etc/nginx/conf.d/lingdong.conf
mkdir -p /var/www/letsencrypt
cp deploy/edge/nginx/snippets/*.conf /etc/nginx/snippets/
nginx -t && nginx -s reload
certbot certonly --webroot -w /var/www/letsencrypt -d api.example.com
nginx -s reload
curl -sS https://api.example.com/api/health
```

HSTS 建议先不加、跑通后再加（浏览器记住一年，撤回只能 `max-age=0`）。细节见
[`deploy/edge/README.md`](edge/README.md)。

> **不要把 8088 直接开放到公网**。它是明文口；正确姿势永远是在它前面放 TLS。

---

## 5. 备份与恢复

```bash
bash deploy/ld.sh backup
# → deploy/backups/lingdong-<时间戳>.dump
#   deploy/backups/lingdong-<时间戳>.verify.txt（sha256 + 账务指纹）
#   deploy/backups/lingdong-storage-<时间戳>.tgz（本地存储时的产物包）

bash deploy/scripts/restore.sh deploy/backups/lingdong-<时间戳>.dump \
     --target-dsn 'postgres://lingdong:<口令>@postgres:5432/lingdong_drill?sslmode=disable' --i-know
```

恢复脚本 **必须**给 `--target-dsn`（默认不碰生产库）和 `--i-know`（承认会清空目标库），
并在恢复后逐项比对 9 项账务指纹（用户数/余额/冻结/流水条数/流水金额/消耗……）。

> 为什么非要这 9 个数：`sha256` 只能证明"文件没坏"，证明不了"钱是对的"。
> 这是一个计费系统，恢复后余额与流水对不上，比恢复失败更难发现。

`APP_ENCRYPTION_KEY` 不在数据库里：备份文件 + `.env` 才是完整的一套。

---

## 6. 升级与回滚

镜像标签即版本。`/api/health` 的 `version` 必须等于标签（构建时用 `-X` 注入），
否则「回滚后跑的是哪一版」又变成靠猜。

### A. 命令行（适合脚本与无人值守）

```bash
# 升级前必须先把源码与编排切到目标 tag：
#   upgrade.sh 用的是**工作区里的 docker-compose.yml**。不 checkout 会出现
#   "镜像是新版、编排是旧版"—— 新加的环境变量/端口不会生效。脚本会警告，但不会替你切。
git fetch --tags --force && git checkout <TAG>

# 用发布镜像升级（推荐）：本地没有该 tag 会自动拉，拉不到会明确报错且不做任何变更
bash deploy/scripts/upgrade.sh <TAG> --app-only

# 自己构建（改了代码 / 离线）
bash deploy/scripts/tag-release.sh <TAG>       # 构建 + 记账到 deploy/.release
bash deploy/scripts/upgrade.sh <TAG> --app-only
```

`upgrade.sh` 的顺序是：**preflight（体检）→ 备份（失败即中止）→ 短排空（默认 60s，最长 120s）
→ 切换应用容器 → 等健康（默认 300s，`--health-wait` 可调）并核对版本 + 深探 DB**。
失败会直接打印可执行的回滚命令。

管理台自动更新路径会传 `--no-health`：脚本只做"容器建出来是否在运行"的即时判定，
版本与 DB 由 Go 执行器统一等待（300s），避免脚本与执行器各等一次把超时翻倍。
直接手工执行 `upgrade.sh` 时不要传 `--no-health`。

**图像密集型发布**：同步出图最长等 780–900s，短排空等不到它。此时先手动排空，再切换：

```bash
bash deploy/scripts/drain.sh --wait 960
bash deploy/scripts/upgrade.sh <TAG> --app-only --no-drain
```

不要把 900s 长排空塞进一键更新：执行器给 `upgrade.sh` 的命令预算是 900s，
超时会被判为切换中断。`drain.sh` 默认在旧版本没有 `inflight` 字段时失败；
首次上线该功能时人工确认无长请求，再加 `--allow-missing`。

**`--app-only` 不要省**：不带它会执行全量 `up -d`，一旦新 tag 改动了 postgres/redis 段，
数据库容器会被重建（`upgrade.sh` 头部注释记录过这类事故）。

回滚：先 checkout 上一版，再 `bash deploy/scripts/upgrade.sh <上一版> --app-only --no-backup --no-drain`
（当前版本不健康时排空必然失败，回滚必须能绕过它）。

**`upgrade.sh` 不会替你判断 `data_epoch` 是否变过** —— 它只读取并打印 `.release` 里的值。
回滚前请自行确认有没有跑过数据迁移；跑过就必须连备份一起恢复（`restore.sh`），
只回退镜像会得到「旧代码 + 新数据」。管理台的一键更新会自动比较，手工回滚不会。

### B. 管理台一键更新（两段式：先下载，再重启）

装一次就够了，之后在管理台点按钮：

```bash
sudo bash deploy/ld.sh updater              # 装（自动带上当前部署目录，不用记路径）
sudo bash deploy/ld.sh updater uninstall    # 卸（任务表与备份不受影响）
```

侧栏顶部站名右侧点版本号 → 「版本与更新」。按钮是**两段**：

| 步骤 | 按钮 | 实际动作 | 对服务的影响 |
|---|---|---|---|
| 1 | **下载更新** | 拉取/构建镜像，只写 `deploy/.release.staged` | 不改运行版本、不改回滚点、**不中断服务** |
| 2 | **重启并更新** | 备份 → 切换 → 校验 → 比对 `data_epoch` → 回收旧镜像 | 接口中断约 1 分钟；失败自动回滚 |

灰着时弹窗会直接写原因。真实原因码只有这些：

`not_configured`（清单没配）/ `manifest_error`（清单抓不到）/ `manifest_regression`（清单回退到旧版本）/
`version_unparsable`（版本号不可比）/ `no_update`（已是最新）/ `agent_offline`（执行器没在跑）/
`agent_outdated`（执行器协议过旧）。

"有任务在跑"**不在**这张表里 —— 它表现为 `preparing` / `ready` / `applying` 阶段，
或在提交时返回 `releaseupdate_in_progress`。

**执行器是怎么自升级的**：每次成功切换后，从新镜像 `docker cp /app/server` 再 `rename`
原子替换自身（运行副本在 `/opt/lingdong/updater`，故意放在仓库之外 —— 否则更新的
`checkout` 会改写正在执行的脚本）。**没有"哈希比较"这回事**；启动时只做一件事：
修复上次替换中断留下的 `.next` / `.prev`。

**什么时候必须重装执行器**：只有 `AgentModeVersion` 上调时。旧执行器会被永久判成
`agent_outdated`（协议版本对不上，自升级的前提就不成立）。判据：

```bash
sudo bash deploy/ld.sh updater status   # 心跳里的协议版本应等于当前代码里的常量
```

正常升级成功后**不需要**人工重装。

执行器的执行序列（两段，失败自动回滚）：

```
Prepare（下载段）
  Capture 回退点 → 校验 tag/commit → 查脏工作区 → 磁盘检查
  → checkout → preflight.sh → tag-release.sh --pull --stage
  → 只写 .release.staged → 还原工作区

Apply（切换段，用户点「重启并更新」后）
  backup.sh → 再次 checkout
  → upgrade.sh --from-staged --app-only --no-backup --no-preflight --no-health
  → Go 侧唯一健康等待（300s：版本 + 深探 DB）→ 比对 data_epoch → 回收旧镜像 → 自升级执行器
```

### C. 版本号与发布

`vMAJOR.MINOR.PATCH`：

- **MAJOR**：破坏兼容（协议版本上调、数据迁移不可逆）
- **MINOR**：新增功能，向后兼容
- **PATCH**：修复

打 tag 即发布：CI 构建多架构镜像 → 推 GHCR → 更新 `release-manifest` 分支。
`tag-release.sh` 与 CI 共用 `deploy/scripts/check-release-tag.sh`，只接受稳定版
`^v[0-9]+\.[0-9]+\.[0-9]+$`；预发布不要进入 `latest`/正式清单。

发布后 5 项验收：

1. `deploy/.release` 的 `version` 与 `/api/health` 的 `version` 一致
2. `bash deploy/scripts/healthcheck.sh --expect-version <TAG> --require-db` 通过
3. 三个容器都是 `healthy`
4. `data_epoch` 与升级前一致（不一致则已知情并备份在手）
5. 抽一条真实请求（登录或一段对话）确认业务可用

**发布清单**是"有没有新版本"的唯一来源。出厂默认指向官方清单，所以克隆部署的实例
开箱即可检查更新；fork 后想跟自己的发布，在「系统配置 → 版本与更新」里换地址，
填 `off` 则彻底关闭（连自动检查也不出站）。

### D. 本地开发环境一键更新（无 Docker）

本机 `go run` / `pnpm dev` 的开发者，更新不需要容器：本地执行器用「git + go build +
进程替换」完成同样的两段式更新（下载与重启分开、失败自动回滚、旧二进制可秒回）。

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/dev.ps1
```

**不需要另开窗口跑执行器**：后端启动时会以子进程方式拉起 `lingdong-api updater --kind dev`，
它退出后按退避重启（成功切换后的退出会立刻用新二进制重启）。`LD_UPDATER=external` 可关闭自动拉起。

与管理台里的「版本与更新」配对：生产环境靠 `ld.sh updater` 装的 agent 领取
`executor=agent` 的任务，本地靠上面这个脚本领取 `executor=dev` 的任务，两者不互抢。

约束：
- `APP_ENV` 必须是 `dev`/`test`；生产形态（agent）不做本地 `.env` 兜底，避免误读开发配置；
- 脏工作区拒绝更新，**不自动 stash**；构建在独立 `git worktree`（`.dev/build/<tag>-<jobID>`）里做，
  失败时主工作区一个字节都不动；构建前会 `git worktree prune` 并清理同名目录；
  异常残留可手工清：`git worktree prune && rm -rf .dev/build/<tag>-<jobID>`；
- 切换只能 `rename`（Windows 允许给运行中的 exe 改名，但不允许覆盖），`.prev` 是唯一备份；
- 回滚用 `.prev` 里的旧二进制 + `checkout` 回切换前的 commit，不重新编译。

### E. 用自己的镜像

`upgrade.sh` 在本地缺镜像时会拉 `LD_IMAGE:<TAG>` 预构建镜像；`ld.sh up` 默认本地构建，
只有 `--pull` 才拉。想换成自己构建的，两种做法：

```bash
# 1) 本地构建并记账（不推送任何仓库），之后的 up / upgrade 就用这个 TAG
bash deploy/scripts/tag-release.sh v1.0.0

# 2) 推到自己的镜像仓库：在 deploy/.env 里改 LD_IMAGE，再正常 up / upgrade
LD_IMAGE=registry.example.com/you/lingdong-api   # 只写仓库名，不带 tag；版本由 TAG 决定
```

镜像由 `deploy/backend.Dockerfile` 单文件多阶段构建，前端静态资源 `go:embed` 进二进制，
所以产出只有一个应用镜像（没有独立的 web 容器，也没有 nginx）。

清单地址同样可以指向你自己的：管理台「系统配置 → 版本与更新」改地址，
或填 `off` 关闭检查。判据只有一条 —— 清单里的 `commit` 必须与被拉取镜像的
`VERSION` 同源，否则会出现"说有新版但装上去版本号没变"。

---

## 7. 常见问题

**登录接口 200，之后所有请求 401？**
会话 Cookie 带了 `Secure` 而你在用 http 访问。把 `LD_COOKIE_SECURE` 设回 `auto`（默认），
或给入口配上 TLS。`bash deploy/ld.sh preflight` 会把这种情况指出来。

**打开页面 502 / 连不上？**
先分清是入口错还是栈没起：

```bash
curl -sS http://127.0.0.1:8088/api/health?deep=1
```

本机通、域名不通 → 入口的上游写错了（应为 `http://127.0.0.1:8088`）。

**8088 被占用？**
改 `deploy/.env` 的 `APP_PORT`，再 `ld.sh up`。脚本和体检都读同一个键。

**所有用户的 IP 都是 127.0.0.1？**
`LD_TRUSTED_PROXIES` 少了 `127.0.0.1/32`（入口与容器同机时必须信任回环）。

**初始口令是什么？**
- 生产（`APP_ENV=prod`）：`ld.sh init` 生成强随机 `LD_BOOTSTRAP_ADMIN_PASSWORD` 写入
  `deploy/.env`（权限 600）；`ld.sh up` 只提示位置，不打印明文。
- dev/test：出厂口令 `admin` / `admin123`，首个登录强制改密。
- 只在**首次建号**时生效：账号已存在时 seed 走 `ON CONFLICT DO NOTHING`，改这个值不会重置
  任何已有账号的口令。
生产环境未设置 `LD_BOOTSTRAP_ADMIN_PASSWORD` 且尚未建号时会拒绝启动，避免公开默认口令；
显式设置时必须 ≥12 位、无空白、至少含 3 类字符。

**改过之后忘了怎么办？**
口令存的是 bcrypt，从库里读不出原文。库还在就新建一个管理员重置（或从上一次备份恢复）；
`down -v` 重建过库的话，下个启动会重新建 admin：生产继续使用 `deploy/.env` 里自动生成的
`LD_BOOTSTRAP_ADMIN_PASSWORD`；dev/test 才是 `admin123`。

**按钮灰着？**
「下载更新」/「重启并更新」能不能点由后端判定，弹窗会写原因，按原因处理：

| `blocked_reason` | 怎么办 |
|---|---|
| `not_configured` | 清单地址被设成了 `off`（留空即用官方清单） |
| `agent_offline` | 执行器没装或没起：`sudo bash deploy/ld.sh updater`，再 `systemctl status lingdong-updater` |
| `agent_outdated` | 执行器协议过旧（`AgentModeVersion` 上调过）：重跑 `sudo bash deploy/ld.sh updater` |
| `no_update` | 真的是最新版（`update_available=false`） |
| `manifest_error` | 抓不到清单：看 `error_kind`（`blocked` = 非 https/内网、`http_status` = 404 或重定向、`timeout` = 出站被拦） |
| `manifest_regression` | 清单退回到比当前更旧的版本（CDN 缓存了旧文件）：检查清单地址的内容 |
| `version_unparsable` | 有一侧版本号不是 `vX.Y.Z`：本地 dev 构建常见，见下方"同一提交不同 tag" |

"有任务在跑"**不是** `blocked_reason` —— 它表现为 `preparing` / `ready` / `applying` 阶段，
或提交时返回 `releaseupdate_in_progress`。

**点了「重启并更新」之后什么都没发生？**
先确认执行器还活着：`systemctl status lingdong-updater`。它停了，任务会一直 `queued`，
60 秒后被后端判 `agent_offline`（弹窗里能看到这个失败码）。

如果日志（`journalctl -u lingdong-updater`）里是"语法不通过，保留当前版本"，
说明仓库里那份执行器二进制有语法错，需要人工看 —— 正常情况下它会用新镜像里的
`/app/server` 原子替换自己，不需要重装。

**一键更新中途失败，站点是好的吗？**
是。更新只在最后一步切容器，之前任何一步失败都会把检出恢复原样、容器与库都没动。
切换后校验不过会自动回滚到上一版镜像；若期间跑过数据迁移（`data_epoch` 变了）则不自动回滚，
而是转 `manual_required` 并提示必须连带恢复备份 —— 因为那是"旧代码配新数据"。

**能不能多机部署？**
可以，但那是可选组件：[`deploy/optional/cluster/`](optional/cluster/docker-compose.node.yml)
（多节点共用一个库与一个 Redis，见 §3 关于 `APP_ENCRYPTION_KEY` 必须同值的说明）。

> cluster 目前是进阶形态：单机的 `backup.sh` / `restore.sh` / `ld.sh updater` 依赖本地
> `postgres` 容器，不覆盖外部库；集群的升级/备份/恢复按 `docs/deployment/multi-node.md`
> 手工执行，脚本遇到无本地 PG 会明确报错，不会静默失败。

---

## 8. 目录说明

```
deploy/
  ld.sh                    入口（up/down/logs/health/backup/upgrade…）
  docker-compose.yml       唯一编排：3 个容器、1 个端口
  backend.Dockerfile       前端构建 → Go 构建（内嵌 dist）→ 运行镜像
  .env.example             变量字典（不是模板，别复制）
  scripts/
    init-env.sh            生成/补全 .env（幂等，不覆盖已有值）
    healthcheck.sh         浅探 + 深探 + 版本核对
    backup.sh restore.sh   备份与恢复（9 项账务指纹）
    upgrade.sh             体检 → 备份 → 切版本 → 核对
    tag-release.sh         准备镜像（--pull 优先拉）+ 记账到 .release
    preflight.sh           部署前体检（可选）
    gen-release-manifest.sh  手工生成发布清单（只在离线 / 自建发布渠道时需要）
  edge/                    两种正式入口的模板（宝塔 / 独立 nginx）
  optional/                agent（管理台一键更新）、cluster（多机）—— 单机不需要
```

发布镜像由 GitHub Actions 在打 tag 时构建并推送到
`ghcr.io/abcd153334/lingdong-api`（amd64 + arm64），**同一次构建还会把发布清单
推到 `release-manifest` 分支**，见 [`.github/workflows/docker.yml`](../.github/workflows/docker.yml)。
