# 灵动 API

一个可以自己部署的 AI 模型中转站：对外提供 OpenAI / Claude / Gemini 兼容接口，
对内做渠道选择、参数适配、计费与异步任务。

## 核心能力

| 能力 | 说明 |
|---|---|
| 多协议接入 | OpenAI、Claude、Gemini、SUNO；支持流式输出 |
| 模型路由 | 按分组、能力、在售状态选渠道；失败自动熔断、恢复探测 |
| 计费 | 按 token / 张 / 秒 / 条 / 次计费，支持分组折扣 |
| 异步任务 | 提交、轮询、产物转存、超时退款 |
| 运营 | 渠道、模型、价格、应用、密钥、公告全部在管理台维护 |
| 观测 | 调用记录、`/api/health` 健康检查、`/metrics` 指标 |

## 3 分钟开始

### 1. 检查环境

```bash
docker --version
docker compose version
git --version
curl --version
```

需要 Docker 24+、Docker Compose v2、git、curl。命令能打印版本号即可。

### 2. 缺什么装什么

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

> 国内网络拉取 Docker 镜像慢时，可给 Docker 配镜像加速（修改
> `/etc/docker/daemon.json` 的 `registry-mirrors`），或直接看
> [`deploy/README.md`](deploy/README.md) 的「国内网络」一节。

### 3. 启动

```bash
git clone https://github.com/abcd153334/lingdong-api.git
cd lingdong-api
bash deploy/ld.sh up
```

也可以下载最新 Tag 的 ZIP，解压后执行同一条 `bash deploy/ld.sh up`。
不需要指定版本号，也不需要额外 checkout。仓库已内置统一 `deploy/.env`（核心默认配置，密钥留空由首次启动自动生成各实例独立随机值，`LD_ALLOWED_ORIGINS` 默认留空），直接部署即可；管理员按需修改 `deploy/.env`。

### 4. 打开

浏览器访问 `http://127.0.0.1:8088`，账号 `admin`，初始口令 `admin123`。
第一次登录会强制修改密码。

> `8088` 默认只监听服务器本机。如果代码部署在远程服务器，请在服务器上打开，
> 或用 SSH 隧道：`ssh -L 8088:127.0.0.1:8088 <用户>@<服务器IP>`，或按部署手册配置 HTTPS。

初始化只需要三步：改密码 → 在「渠道」里填上游地址和密钥 → 在「应用/密钥」里创建 API KEY。

```bash
curl -sS http://127.0.0.1:8088/v1/models -H "Authorization: Bearer <你的KEY>"
```

## 版本与更新

- 版本号来自仓库根 `VERSION`，git 克隆和 Tag ZIP 使用同一个版本号。
- 生产更新推荐在管理台「版本与更新」里一键完成；首次使用需安装更新执行器：

  ```bash
  sudo bash deploy/ld.sh updater
  ```

- 手工升级、回滚、数据迁移说明见 [`deploy/README.md`](deploy/README.md)。

## 文档

| 文档 | 内容 |
|---|---|
| [`deploy/README.md`](deploy/README.md) | 部署、HTTPS、升级回滚、备份、外部库、多机、排障 |
| [`deploy/AI-DEPLOY-PROMPT.md`](deploy/AI-DEPLOY-PROMPT.md) | 让 AI 帮你部署到服务器或搭本地环境 |
| [`deploy/edge/`](deploy/edge/README.md) | HTTPS 入口配置（宝塔 / 独立 nginx） |
| [`CONTRIBUTING.md`](CONTRIBUTING.md) | 提交代码、质量门禁、发布约定 |
| 管理台 → 文档站 | 部署后查看完整 API 文档（`/admin/docs`） |

> `docs/` 是本地长期知识库，不随公开仓发布；克隆公开仓只会得到系统代码。

## 开发

前置：Go 1.22+、Node 22+、pnpm 12、PostgreSQL、Redis。

```bash
# 后端
cd backend
go build ./...
go vet ./...
go test ./...

# 前端
cd web
pnpm install
pnpm build        # tsc --noEmit && vite build

# 全量门禁
bash scripts/gates/run.sh --fast
```

集成测试需要 PostgreSQL，设置 `LD_TEST_DSN` 后跑 `bash scripts/gates/run.sh --backend`。
本地环境搭建见本地知识库 `docs/本地开发环境.md`（不在公开仓，从原工作区获取）。

## 目录

```
backend/        Go + Gin（入口 main.go）
web/            前端（Vite + React + TypeScript）
deploy/         部署编排、镜像、脚本、更新执行器
scripts/        质量门禁
testdata/       前后端共用测试数据
```

## 对外入口说明

`8088` 是应用在宿主机上的唯一端口，默认只绑定 `127.0.0.1`，**不要直接对公网开放**。
生产环境请在它前面加一层 HTTPS 入口（宝塔反代或 nginx），步骤见
[`deploy/README.md`](deploy/README.md) 的「配置 HTTPS」。

## 仓库约定

公开仓只放系统代码。提交前必须通过：

```bash
bash scripts/check-repo-hygiene.sh
```

它会检查白名单、敏感值和误产物。工作区规则见 [`AGENTS.md`](AGENTS.md)。
