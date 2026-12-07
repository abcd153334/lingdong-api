# 灵动 API

全类型 AI 模型中转网关：对外提供 OpenAI / Claude / Gemini 兼容协议，对内做渠道选路、
规格适配、计费与任务编排。定位是**可自托管的平台基座**，不是某个上游的 SDK 封装。

## 核心能力

| 面 | 能力 |
|---|---|
| 接入 | OpenAI / Claude / Gemini / SUNO 协议；流式（SSE）与非流式 |
| 路由 | 按分组、能力、在售状态选渠道；熔断与自动探测恢复 |
| 计费 | 按 token / 按张 / 按秒 / 按条 / 按次；分组折扣与最低消费 |
| 任务 | 异步提交、轮询、产物转存、终态复查、超时退款 |
| 运营 | 渠道/模型/定价/应用/密钥/公告，全部存库、全节点共享 |
| 可观测 | 调用记录（含报文留痕）、`/api/health` 分层探针、`/metrics` |

## 协议与接口

```
POST /v1/chat/completions      POST /v1/messages        POST /v1beta/models/*:generateContent
POST /v1/images/generations    POST /v1/videos          POST /v1/audio/speech
GET  /v1/tasks/{id}            GET  /v1/tasks/{id}/artifacts
POST /suno/submit/{kind}       GET  /suno/fetch/{id}
```

完整端点与字段：部署后打开管理台「文档站」（`/admin/docs`），内容由数据库驱动。

## 快速开始

前置：Docker、Docker Compose v2、`curl`（健康检查）；推荐有 `git`（版本推导）与 `openssl`（随机密钥）。

```bash
# 方式一：git（<TAG> 换成最新发布 tag，如 v2.10.6）
git clone --branch <TAG> --depth 1 https://github.com/abcd153334/lingdong-api.git
cd lingdong-api
bash deploy/ld.sh up

# 方式二：下载对应 Tag 的 ZIP，解压后直接执行
bash deploy/ld.sh up
```

> 发布包自带 `VERSION`，git 克隆和 Tag ZIP 都会得到同一个版本号，也都能走
> 发布包更新链路；不再需要手动 `TAG=...` 或额外 `git checkout`。
>
> 国内网络首次本地构建若卡在 Alpine APK / Docker Hub，优先用预构建镜像：
> `TAG=<TAG> bash deploy/ld.sh up --pull`；或按
> [`deploy/README.md`](deploy/README.md)「国内网络 / 构建失败」覆盖 `APK_MIRROR` / Docker 镜像加速。

使用外部 PostgreSQL/Redis：`bash deploy/ld.sh init --external`，再按
[`deploy/README.md`](deploy/README.md)「使用外部 PostgreSQL + Redis」填写 3 个地址。

初始管理员账号是 `admin`，所有环境统一使用出厂口令 `admin123`，首次登录强制改密。
该口令只在首次建号时生效，已有管理员不会被重置；`ld.sh up` 会直接提示这组账号口令。
旧版本的 `LD_BOOTSTRAP_ADMIN_PASSWORD` 已废弃；即使 `deploy/.env` 里还留着也会被忽略。

本机 `http://127.0.0.1:8088` 即可打开站点（管理员登录 → 首次强制改密 → 建渠道 → 建 KEY）。
**这个 8088 是整套系统唯一的公网入口端口**，且只绑回环（仅内置模式下宿主回环另有 PG 55432，仅供更新执行器）；
对外服务要在它前面放一层终止 TLS 的入口，
两种都随仓提供 —— 宝塔面板反代见 [`deploy/edge/bt/`](deploy/edge/bt/README.md)，
独立 nginx 见 [`deploy/edge/`](deploy/edge/README.md)。完整步骤见
[`deploy/README.md`](deploy/README.md)。

> **页面与 API 在同一个进程里**：前端产物用 `go:embed` 打进二进制，所以没有独立的
> nginx 容器，也没有第二层转发头可配错。生产建议加 TLS；明文入口能登录，
> 但会话票据会以明文过链路（仅适合首次验证）。

> 本系统**不支持 SQLite，Redis 不可省**。Redis 用于限流桶、验证码与 worker leader 锁；
> 默认 `LD_LEADER_LOCK_STRICT=1` 时 Redis 不可用会暂停定时任务，Web 仍可启动但功能降级，
> 不是“没有也能完整运行”的可选缓存。

### 部署与运维命令

| 场景 | 命令 |
|---|---|
| 起停 | `bash deploy/ld.sh up\|down\|restart` |
| 升级 | `git checkout <TAG>` → `bash deploy/scripts/upgrade.sh <TAG> --app-only`（**必须先 checkout**：编排随 tag 变） |
| 回滚 | `git checkout <旧TAG>` → `bash deploy/scripts/upgrade.sh <旧TAG> --app-only --no-backup --no-drain`（当前版本不健康时排空会失败；`data_epoch` 变过须连带恢复备份） |
| 备份 / 恢复 | `bash deploy/scripts/backup.sh` / `bash deploy/scripts/restore.sh` |
| 健康检查 | `bash deploy/scripts/healthcheck.sh --expect-version <TAG> --require-db` |
| 本地构建镜像 | `bash deploy/scripts/tag-release.sh <TAG>`（构建 + 记账，不推送） |
| 一键更新代理 | `bash deploy/ld.sh updater`（systemd 常驻的宿主机 root 进程，需要 Docker 控制权；`docker.sock` 不挂进 Web 容器；直接跑 `install.sh` 需要手填仓库路径） |

## 开发与构建

```bash
# 后端
cd backend && go build ./... && go vet ./... && go test -p 1 ./internal/...

# 前端
cd web && pnpm install && pnpm build        # tsc --noEmit && vite build

# 全量门禁
powershell -File scripts/verify.ps1
```

集成测试需要 PostgreSQL：

```bash
LD_TEST_DSN='postgres://user:pass@127.0.0.1:5432/ldtest_ci?sslmode=disable' \
LD_REQUIRE_TEST_DSN=1 go test -p 1 ./internal/...
```

`LD_REQUIRE_TEST_DSN=1` 会让缺失 DSN 的集成用例**失败而不是跳过**——不带它跑出的
「全绿」不算数。

## 目录结构

```
backend/            Go + Gin（入口 main.go，业务在 internal/）
web/                前端（Vite + React + TS）
deploy/             编排、镜像、部署与升级脚本、更新代理
scripts/            质量门禁（verify.ps1、check-repo-hygiene.sh、workspace-clean.ps1）
testdata/           前后端共用的规格夹具

# 以下为本地工作区（不入公开仓）
AGENTS.md           开发与工作区规则唯一入口
docs/               长期知识库（索引见 docs/README.md）
.dev/               本地工具链与测试库
_workspace/         统一临时区（tmp / reports / archive / reference / backup）
```

> 克隆公开仓只会得到系统代码；`docs/`、`_workspace/`、`.dev/` 需要从原工作区单独带走。

## 仓库约定

本仓**只承载系统代码**：设计文档、厂商资料、原型、备份、第三方源码副本一律不入库。
工作区布局、临时文件与删除安全规则见 [`AGENTS.md`](AGENTS.md)。
提交前必须通过：

```bash
bash scripts/check-repo-hygiene.sh
```

它做白名单校验、敏感值扫描（含藏在预签名 URL 里的云厂商 AK）与误产物识别，
是「哪些文件能进仓库」的唯一判据。
