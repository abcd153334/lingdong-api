# 灵动 API · 开发与工作区规则（唯一入口）

本文件是工作区布局、临时文件、文档生命周期、删除安全流程的唯一入口。
领域铁律（计费、认证、渠道、存储等）在 `docs/工程铁律-项目长期约定.md`；本文件不复制其内容。

> 公开仓只承载系统代码。`docs/`、`_workspace/`、`.dev/`、`.trae/` 都是本地工作区内容，不入公开仓。

---

## 1. 工作区布局

| 区域 | 放什么 | 不放什么 |
|---|---|---|
| `backend/` `web/` `deploy/` `scripts/` `testdata/` `.github/` | 系统代码、测试、交付脚本 | 临时脚本、截图、个人笔记、厂商资料 |
| `docs/` | 长期有效、需要检索的知识 | 过程稿、v1/v2 并存、一次性审计 |
| `docs/README.md` | 文档唯一索引 | 具体长文 |
| `.dev/` | 本地工具链、测试库、运行日志 | 业务文档、临时脚本 |
| `.trae/documents/` | 当前 AI 计划文件 | 历史计划（完成后归档） |
| `_workspace/tmp/` | 任务级临时产物 | 需要长期保留的文档 |
| `_workspace/archive/` | 已结束的过程文档、旧工具状态 | 仍需频繁查阅的活跃文档 |
| `_workspace/reference/` | 厂商原始资料（只读参考） | 平台自己的设计文档 |
| `_workspace/backup/` | 清理前备份（有期限） | 长期知识 |

### 1.1 本地目录（不入公开仓）

- `docs/`：长期知识库。
- `_workspace/`：统一非系统区，已在 `.gitignore` 中忽略。
- `.dev/`：本地工具链与测试库，**受保护，禁止删除/移动**。
- `.trae/`：AI 计划目录，只保留当前计划。

---

## 2. 临时文件硬规则

1. 任何临时脚本、截图、日志、导出的 JSON/CSV、实验代码，必须放在：
   `_workspace/tmp/<yyyyMMdd>-<task-slug>/`
2. 禁止在仓库根目录、`backend/`、`web/`、`scripts/` 下直接创建临时文件。
3. 任务结束前必须清理本次产生的临时文件；需要保留的证据移到
   `_workspace/archive/` 或 `_workspace/reports/`。
4. `_workspace/tmp/` 中超过 7 天的内容由 `scripts/workspace-clean.ps1 -Apply` 清理。
5. 任何工具自动创建的临时目录（包括旧的 `.workbuddy/`）都按临时物处理，
   不得留在根目录过夜。

---

## 3. 文档硬规则

1. 新文档只有两个去处：
   - 长期有效 → `docs/`，并在 `docs/README.md` 登记；
   - 过程/一次性 → `_workspace/archive/<yyyy-MM>/`。
2. `docs/` **根级**禁止同时保留 v1/v2/v3；只保留最新版，旧版归档。
3. 带日期的方案/审计/报告，在事项结束后 7 天内归档。
4. `docs/开放API参考.md` 是生成物，路径不可变；修改契约后按既有流程重新生成。
5. 归档文档默认不再维护，链接可能过期；活跃文档不得链接到不存在的归档目标。

---

## 4. 删除与移动安全规则

1. 删除前必须先备份到 `_workspace/backup/<yyyyMMdd>/`，并生成仓库全量凭据：
   `git bundle create ... --all` + `git bundle verify`。
2. **禁止** `git clean -Xdf` / `git clean -X`。只按显式路径操作。
3. 每个目标先执行 `git ls-files -- <path>`：
   - 非空 → 不得删除；只能 `git rm` 并走评审；
   - 为空 → 才可按计划移动/删除。
4. 先移动、后删除；门禁通过并稳定 7 天后，才删除备份。
5. 备份不得包含 `backend/.env`、`deploy/.env`、`.dev/`、`web/node_modules/`。
6. 删除后若 `git status` 出现意外 `D`，立即 `git checkout -- <path>` 并中止。

---

## 5. 受保护路径（禁止删除/移动）

- `.git/`
- `.dev/`（测试库、工具链、运行中二进制、日志）
- `backend/.env`、`deploy/.env`
- `deploy/.release*`、`deploy/backups/`
- `backend/internal/assets/brandicon/icons/*.png`
- `backend/internal/webui/dist/.keep`
- `docs/开放API参考.md`
- `testdata/spec_payloads.json`
- 任何 `git ls-files` 中的文件

---

## 6. 门禁

| 场景 | 命令 |
|---|---|
| 快速 | `bash scripts/gates/run.sh --fast` |
| 后端 | `LD_TEST_DSN=... LD_REQUIRE_TEST_DSN=1 bash scripts/gates/run.sh --backend` |
| 全量 | `bash scripts/gates/run.sh` 或 `powershell -File scripts/verify.ps1` |
| 仓库卫生 | `bash scripts/check-repo-hygiene.sh` |
| 工作区审计 | `powershell -File scripts/workspace-clean.ps1 -DryRun` |

涉及后端、资金、契约的改动必须跑 `--backend`；只改文档/前端可跑 `--fast`。

---

## 7. 任务完成检查清单

- [ ] 本次临时文件已清理或归档到 `_workspace/`
- [ ] 新增/修改文档已登记 `docs/README.md`
- [ ] `git status --porcelain -uall` 无意外文件
- [ ] 至少跑过 `bash scripts/gates/run.sh --fast`
- [ ] 涉及后端/资金/契约的改动跑过 `--backend`
- [ ] 没有在根目录留下新文件/新目录

---

## 8. AI 工具约定

1. 计划文件放 `.trae/documents/`，只保留当前计划；完成后归档到
   `_workspace/archive/plans/<yyyy-MM>/`。
2. 不得在仓库根目录创建临时分析脚本、截图、导出文件；一律放 `_workspace/tmp/`。
3. 读取 `docs/工程铁律-项目长期约定.md` 作为领域修改依据；本文件只负责工作区规则。
4. 发现工作区出现计划外的新目录/新文件，先按本文件分类，再决定归档或清理。
