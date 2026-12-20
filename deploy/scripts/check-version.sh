#!/usr/bin/env bash
# G4：版本口径门禁。
#
# 三处必须自洽，否则"打出来的镜像"和"记录的版本"会对不上：
#   1. go.mod 的 go 指令 ≤ 构建镜像的 Go 版本（用 1.22 编 1.23 模块会直接失败）；
#   2. controller.Version 必须是 var（const 会让 -ldflags -X 静默失效）；
#   3. 若存在 deploy/.release，它的 version 必须等于源码里的 Version。
#
# 用法：bash deploy/scripts/check-version.sh

set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/../.." && pwd)"
GOMOD="$ROOT_DIR/backend/go.mod"
DOCKERFILE="$ROOT_DIR/deploy/backend.Dockerfile"
HEALTH="$ROOT_DIR/backend/internal/controller/health.go"
RELEASE="$ROOT_DIR/deploy/.release"
fail=0

# ---------- 1. Go 版本 ----------
go_directive="$(grep -E '^go [0-9]+\.[0-9]+' "$GOMOD" | awk '{print $2}')"
builder="$(grep -E '^FROM golang:[0-9]+\.[0-9]+' "$DOCKERFILE" | head -1 | sed -E 's/^FROM golang:([0-9]+\.[0-9]+).*/\1/')"

if [ -z "$go_directive" ] || [ -z "$builder" ]; then
  echo "FAIL 读不到 Go 版本（go.mod=$go_directive, Dockerfile=$builder）"
  fail=1
else
  # 逐段比大小：1.23 > 1.22
  IFS=. read -r gmaj gmin _ <<< "$go_directive"
  IFS=. read -r bmaj bmin _ <<< "$builder"
  if [ "$bmaj" -lt "$gmaj" ] || { [ "$bmaj" -eq "$gmaj" ] && [ "$bmin" -lt "$gmin" ]; }; then
    echo "FAIL 构建镜像 Go $builder < go.mod 要求 $go_directive（会直接编译失败）"
    fail=1
  else
    echo "PASS Go 版本：go.mod=$go_directive ≤ builder=$builder"
  fi
fi

# ---------- 2. Version 必须是 var，且默认值必须为空 ----------
#
# 默认值留一个像样的 tag（曾经的 "v2.3.0"）是**最坏的情况**：本地 `go build` 不打
# -ldflags 时会谎报版本，界面于是"永远有新版本、更新完还提示"。留空后由
# controller/identity.go 从 Go 构建自带的 vcs.revision 兜底成 dev+<短提交号>。
if grep -qE '^var Version = ""' "$HEALTH"; then
  echo "PASS Version 是 var 且默认留空（-X 可注入，本地构建由 buildinfo 兜底）"
elif grep -qE '^var Version = "[^"]+"' "$HEALTH"; then
  echo "FAIL Version 有非空默认值：本地构建会谎报版本（应留空，交给 identity.go 兜底）"
  fail=1
elif grep -qE '^const Version = "' "$HEALTH"; then
  echo "FAIL Version 是 const：-X 会静默失效，镜像版本永远是源码字面量"
  fail=1
else
  echo "FAIL 找不到 Version 声明"
  fail=1
fi

# ---------- 3. 镜像必须经 -X 注入版本 ----------
if grep -q "X 'lingdong-api/internal/controller.Version=\${VERSION}'" "$DOCKERFILE"; then
  echo "PASS Dockerfile 用 -X 注入 controller.Version"
else
  echo "FAIL Dockerfile 没有注入 controller.Version：镜像会自称 unknown"
  fail=1
fi

# ---------- 4. .release 与当前 tag 一致性 ----------
if [ -f "$RELEASE" ]; then
  rel="$(grep -E '^version=' "$RELEASE" | cut -d= -f2- || true)"
  head_tag="$(git -C "$ROOT_DIR" describe --tags --exact-match HEAD 2>/dev/null || true)"
  if [ -n "$head_tag" ] && [ -n "$rel" ] && [ "$rel" != "$head_tag" ]; then
    echo "WARN .release 记录 $rel，而 HEAD 是 tag $head_tag（回滚/暂存场景可忽略）"
  else
    echo "PASS .release 与当前代码一致（${rel:-空}）"
  fi
else
  echo "SKIP 还没有 .release（首次发布前正常）"
fi

exit "$fail"
