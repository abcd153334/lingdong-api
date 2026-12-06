#!/usr/bin/env bash
# 门禁的**唯一清单**。
#
# 这里列什么，就是"什么算通过"。gates.yml / .githooks/pre-push / ci.ps1 都只调用
# 本脚本，不再各写一份命令列表 —— 四个地方各列一遍，改一处必然漏三处，
# 那正是"多真相源"在工程流程上的同一种形态。
#
# 用法：
#   bash scripts/gates/run.sh          全量（CI 用）
#   bash scripts/gates/run.sh --fast   跳过前端单测（pre-push 用，几秒内出结果）
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 2

FAST=0
[ "${1:-}" = "--fast" ] && FAST=1

FAIL=0
step() { printf '\n\033[1m== %s ==\033[0m\n' "$1"; }
run() { if "$@"; then :; else FAIL=1; printf '\033[31mFAILED: %s\033[0m\n' "$*"; fi; }

step "go build"
run bash -c 'cd backend && go build ./...'

step "go vet"
run bash -c 'cd backend && go vet ./...'

step "go test（upgrader + releaseupdate）"
# 注意：集成用例在没有 LD_TEST_DSN 时会 **skip**，而 skip 不等于通过。
# CI 里由 workflow 提供 postgres service 与 LD_REQUIRE_TEST_DSN=1，
# 让 skip 变成失败；本地跑时如果没有 DSN，这里至少会打印提醒。
if [ -z "${LD_TEST_DSN:-}" ]; then
  printf '  \033[33m! 未设置 LD_TEST_DSN：集成用例会被跳过，不算验证\033[0m\n'
fi
run bash -c 'cd backend && go test ./internal/upgrader/ ./internal/service/releaseupdate/ -count=1'

step "部署脚本语法"
run bash -c 'for f in deploy/scripts/*.sh deploy/ld.sh; do [ -f "$f" ] && { bash -n "$f" || exit 1; }; done'

step "upgrade.sh 契约（unset / 健康参数 / 运行态 / 备份顺序）"
run bash deploy/scripts/check-upgrade-contract.sh

step "健康判据跨语言同口径"
run bash deploy/scripts/check-health-parity.sh

step "仓库卫生（公开仓白名单 / 敏感值 / 误产物）"
if [ -f scripts/check-repo-hygiene.sh ]; then
  run bash scripts/check-repo-hygiene.sh
else
  printf '  \033[33m! 未找到 scripts/check-repo-hygiene.sh，跳过\033[0m\n'
fi

step "版本一致性（制品自称 vs 源码）"
if [ -f deploy/scripts/check-version.sh ]; then
  run bash deploy/scripts/check-version.sh
else
  printf '  \033[33m! 未找到 deploy/scripts/check-version.sh，跳过\033[0m\n'
fi

if [ "$FAST" -eq 0 ]; then
  step "前端类型检查"
  run bash -c 'cd web && npx tsc --noEmit'

  step "前端单测"
  run bash -c 'cd web && npx vitest run'
else
  printf '\n\033[33m--fast：已跳过前端类型检查与单测\033[0m\n'
fi

if [ "$FAIL" -ne 0 ]; then
  printf '\n\033[31m门禁未通过\033[0m\n'
  exit 1
fi
printf '\n\033[32m门禁全部通过\033[0m\n'
