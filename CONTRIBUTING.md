# 提交代码与发布更新

## 提交前

```bash
bash scripts/gates/run.sh --fast     # 快速：build / vet / 静态 / 前端类型检查
bash scripts/gates/run.sh            # 全量（需 LD_TEST_DSN，与 CI 同源）
powershell -File scripts/verify.ps1  # 本地全量：run.sh + Playwright
```

唯一命令清单是 `scripts/gates/run.sh`；`verify.ps1` 只负责定位 Git Bash、设置测试库地址、
调用 `run.sh` 并补跑 Playwright。

只改文档时跑 `--fast` 即可；改后端、资金、接口契约时必须跑 `--backend` 或全量。

## commit message

`type(scope): 一句话说清“为什么”`，type ∈ `feat` / `fix` / `test` / `docs` / `chore` / `refactor`。

正文写“原来是什么、为什么不对、现在怎么做”。不要只写“优化了代码”——半年后看日志的人
需要的是当时的事实。

## 哪些目录不入库

公开仓只收系统代码：`backend/`、`web/`、`deploy/`、`scripts/`、`testdata/`，以及根级
`README.md`、`CONTRIBUTING.md`、`AGENTS.md`、`VERSION` 等元信息文件。

以下永不入库，`scripts/check-repo-hygiene.sh` 会拦：

`docs/`、`API文档/`、`_workspace/`、`prototype/`、`lab/`、`data/`、`evidence/`、`.workbuddy/`

密钥、口令、云 AK、生产域名、内网 IP、个人邮箱、个人目录 —— 零容忍。

## 改更新链路前必须知道的四条

1. **`upgrade.sh` 有静态契约**（`deploy/scripts/check-upgrade-contract.sh`）。
   最关键的一条：`unset DATABASE_URL` 必须在第一次 `compose` 之前。执行器进程环境里带着
   自己的数据库地址，不清掉会被 compose 继承进容器；容器里的 `127.0.0.1` 是它自己。
2. **三层超时有不平等约束**（`backend/internal/upgrader/budget_test.go`）：
   后端判死阈值 > 单条命令预算；心跳判死 > 3 个心跳间隔；停滞判定晚于所有阶段预算。
3. **健康等待只有一条路径**：自动更新用 `upgrade.sh --no-health`，由 Go 的 `healthWait`
   唯一判定；`ld.sh` 和手工升级才用脚本内等待。新增失败码必须同时改 `codes.go`、
   `phaseCopy.ts` 的 `FAIL_HINT` 与 `AllCodes`。
4. **切换阶段没有可信百分比**（`StageIndeterminate`）。不要为了让进度条动起来编数字：
   那段时间 API 自己就是被重启的对象，浏览器读不到后端。

## 发布

1. 更新仓库根 `VERSION` 为目标版本（`tag-release.sh` 与 CI 都会校验 `VERSION == TAG`）。
2. 提交并打 tag：`git tag -a vX.Y.Z -m "..." && git push origin main vX.Y.Z`。
3. CI 构建多架构镜像并更新发布清单；完成后按 `deploy/README.md` 的「升级与回滚」验收。
4. ZIP 与 git 克隆共用同一份 `VERSION`，发布包更新不依赖 `.git`。

## 文档

文档怎么写、放哪里、何时归档，见 `docs/README.md` 的「写作约定」（本地知识库）。
公开仓文档只保留部署与使用必需的那几篇，过程稿、审计报告、设计方案都放本地 `docs/`。
