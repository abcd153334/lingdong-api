# 提交代码与发布更新

## 提交前

```bash
bash scripts/gates/run.sh --fast     # 快速：build/vet/静态/前端 tsc
bash scripts/gates/run.sh            # 全量（CI 同源，需 LD_TEST_DSN）
powershell -File scripts/verify.ps1  # 本地全量（run.sh + Playwright）
```

唯一命令清单是 `scripts/gates/run.sh`；`verify.ps1` 只负责定位 Git Bash、设置 DSN、调用它并补跑 Playwright。

## commit message

`type(scope): 一句话说清"为什么"`，type ∈ `feat` / `fix` / `test` / `docs` / `chore` / `refactor`。

正文写"原来是什么、为什么不对、现在怎么做"，不要写"优化了代码" ——
半年后看 log 的人需要的是**当时的事实**，不是结论。

## 哪些目录不入库

公开仓只收系统代码：`backend/`、`web/`、`deploy/`，以及根级 `README.md`、`CONTRIBUTING.md`、
`.gitignore` 等。

以下**永不入库**，`scripts/check-repo-hygiene.sh` 会拦：

`docs/`、`API文档/`、`_workspace/`、`prototype/`、`lab/`、`data/`、`evidence/`、`.workbuddy/`

工作区布局、临时文件、文档归档与删除安全规则见根目录 [`AGENTS.md`](AGENTS.md)。

密钥、口令、云 AK、生产域名、内网拓扑、个人邮箱 —— **零容忍**。

## 动更新链路之前，先看这三条

1. **`upgrade.sh` 有静态契约**（`deploy/scripts/check-upgrade-contract.sh`，四条断言）。
   其中最关键的一条：`unset DATABASE_URL` 必须在首次 `compose` **之前**。
   执行器的进程环境里带着它自己的 DSN（宿主回环 `127.0.0.1:55432`），不清掉就会被
   `docker compose` 的 `${DATABASE_URL:-...}` 继承进容器 —— 而容器里的 `127.0.0.1`
   是它自己。2026-12-02 的生产崩溃循环就是这么来的。

2. **三层超时之间有不平等约束**（`backend/internal/upgrader/budget_test.go`）：
   后端判死阈值必须**大于**单条命令预算，心跳判死必须大于 3 个心跳间隔，
   停滞判定必须晚于所有单阶段预算（build 900s / backup 1200s / upgrade 900s）。
   曾经它更短，结果是"脚本还在正常跑，库已经判切换中断"。

3. **健康等待只有一条路径**：自动更新调 `upgrade.sh --no-health`，由 Go 的
   `healthWait`（300s）唯一判定；`ld.sh`/手工升级才用脚本内等待。
   新增失败码必须同时改 `codes.go`、`phaseCopy.ts` 的 `FAIL_HINT` 与 `AllCodes`；
   `manual_required` 的危险码（数据迁移 / 切换中断）只允许人工确认后 `force` 重试。

4. **切换/校验阶段没有可信百分比**（`StageIndeterminate`）。
   不要为了让进度条"动起来"给它编数字：那段期间 API 自己就是被重启的对象，
   浏览器根本读不到后端。它只配"进行中"，不配百分比。

## 发布

见 `deploy/README.md` §6C。一句话版本：`vX.Y.Z` → 打 tag → CI 构建多架构镜像并推送 →
按 §6C 的 5 项验收确认。
