#!/usr/bin/env bash
# 健康判据的"跨语言同口径"断言。
#
# 同一个事实——"运行中的版本是不是我要的那一版"——有两份实现：
#   Go   backend/internal/upgrader/health.go    got == want || HasPrefix(got, want)
#   Shell deploy/scripts/healthcheck.sh          case "$seen_version" in "$EXPECT"*)
#
# 两边必须都是**前缀匹配**。任何一边被改成严格相等，都会把 "v2.8.1-dirty"
# 这类合法版本判成失败，并触发一次不必要的回滚 —— 而回滚本身是有风险的。
#
# 这里只断言"形态"，不重复实现逻辑。
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 2
fail=0
ok() { printf '  \033[32m✓\033[0m %s\n' "$1"; }
ng() { printf '  \033[31m✗\033[0m %s\n' "$1"; fail=1; }

GO_F=backend/internal/upgrader/health.go
SH_F=deploy/scripts/healthcheck.sh

if [ ! -f "$GO_F" ] || [ ! -f "$SH_F" ]; then
  ng "找不到 $GO_F 或 $SH_F"
  exit 1
fi

if grep -q 'HasPrefix' "$GO_F"; then
  ok "Go 侧使用前缀匹配（HasPrefix）"
else
  ng "Go 侧不再使用 HasPrefix：判据被改成了严格相等？"
fi

if grep -qF 'in "$EXPECT"*' "$SH_F"; then
  ok "脚本侧使用前缀匹配（case \"\$EXPECT\"*）"
else
  ng "脚本侧不再使用前缀匹配：与 Go 侧口径不一致"
fi

if [ "$fail" -eq 0 ]; then
  printf '健康判据同口径检查通过\n'
fi
exit "$fail"
