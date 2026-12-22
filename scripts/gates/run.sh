#!/usr/bin/env bash
# 门禁的**唯一清单**。
#
# 这里列什么，就是"什么算通过"。gates.yml / verify.ps1 都只调用本脚本，
# 不再各写一份命令列表 —— 改一处必须只改这里。
#
# 用法：
#   bash scripts/gates/run.sh            全量（CI）
#   bash scripts/gates/run.sh --fast     快速：build/vet/静态/前端 tsc
#   bash scripts/gates/run.sh --backend  仅后端：build/vet/adapter schema/go test/静态
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 2

MODE="full"
case "${1:-}" in
  "") ;;
  --fast) MODE="fast" ;;
  --backend) MODE="backend" ;;
  *)
    printf '未知参数：%s\n用法：bash scripts/gates/run.sh [--fast|--backend]\n' "$1" >&2
    exit 2
    ;;
esac

FAIL=0
step() { printf '\n\033[1m== %s ==\033[0m\n' "$1"; }
run() { if "$@"; then :; else FAIL=1; printf '\033[31mFAILED: %s\033[0m\n' "$*"; fi; }

ps_cmd() {
  if command -v pwsh >/dev/null 2>&1; then
    printf 'pwsh'
  elif command -v powershell >/dev/null 2>&1; then
    printf 'powershell'
  else
    return 1
  fi
}
PS_CMD="$(ps_cmd || true)"

run_ps() {
  local script="$1"
  shift
  if [ -z "$PS_CMD" ]; then
    printf '\033[31mFAILED: 未找到 pwsh/powershell，无法运行 %s\033[0m\n' "$script"
    FAIL=1
    return
  fi
  if [ "$PS_CMD" = "pwsh" ]; then
    run "$PS_CMD" -NoProfile -File "$script" "$@"
  else
    run "$PS_CMD" -NoProfile -ExecutionPolicy Bypass -File "$script" "$@"
  fi
}

# full/backend 必须有测试库；缺 DSN 直接失败，禁止集成用例 skip 成绿。
if [ "$MODE" != "fast" ] && [ -z "${LD_TEST_DSN:-}" ]; then
  printf '\033[31mFAIL 未设置 LD_TEST_DSN：全量/后端门禁不允许跳过集成用例\033[0m\n' >&2
  exit 2
fi
if [ "$MODE" != "fast" ]; then
  export LD_REQUIRE_TEST_DSN=1
fi

step "go build"
run bash -c 'cd backend && go build ./...'

step "go vet"
run bash -c 'cd backend && go vet ./...'

step "adapter options schema"
run bash -c 'cd backend && go run ./cmd/dump-adapter-options -check'

if [ "$MODE" != "fast" ]; then
  step "go test -p 1 ./..."
  run bash -c 'cd backend && go test -p 1 ./... -count=1'
fi

step "部署脚本语法"
run bash -c 'for f in deploy/scripts/*.sh deploy/scripts/lib/*.sh deploy/ld.sh; do [ -f "$f" ] && { bash -n "$f" || exit 1; }; done'

step "upgrade.sh 契约（unset / 健康参数 / 运行态 / 备份顺序）"
run bash deploy/scripts/check-upgrade-contract.sh

step "健康判据跨语言同口径"
run bash deploy/scripts/check-health-parity.sh

step "仓库卫生（公开仓白名单 / 敏感值 / 误产物）"
run bash scripts/check-repo-hygiene.sh

step "环境变量覆盖"
run bash deploy/scripts/check-env-coverage.sh

step "compose 编排"
run bash deploy/scripts/check-compose.sh

step "超时不等式（stop_grace / shutdown / task drain）"
run bash deploy/scripts/check-timeouts.sh

step "版本一致性（制品自称 vs 源码）"
run bash deploy/scripts/check-version.sh

step "应用模块生成物"
run node scripts/app-modules.mjs verify

step "画布内置技能资产一致性"
run node scripts/check-canvas-assets.mjs

step "支付包依赖（禁止 core/downloader）"
run_ps scripts/check-payment-downloader.ps1

if [ "$MODE" != "backend" ]; then
  step "UI 契约"
  run_ps scripts/check-ui-contracts.ps1

  step "前端类型检查"
  run bash -c 'cd web && pnpm typecheck'

  if [ "$MODE" = "full" ]; then
    step "前端单测"
    run bash -c 'cd web && pnpm test'

    step "前端构建"
    run bash -c 'cd web && pnpm build'

    step "前端产物体积"
    run node scripts/check-bundle-size.mjs
  fi
fi

if [ "$FAIL" -ne 0 ]; then
  printf '\n\033[31m门禁未通过\033[0m\n'
  exit 1
fi
printf '\n\033[32m门禁全部通过\033[0m\n'
