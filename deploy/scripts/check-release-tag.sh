#!/usr/bin/env bash
# 校验发布 tag 形状：vX.Y.Z（稳定版）。CI 与本地发版共用同一实现。
#
# 用法：bash deploy/scripts/check-release-tag.sh <TAG>
# 退出：0 = 合法；1 = 不合法；2 = 用法错误
set -euo pipefail

source "$(dirname "${BASH_SOURCE[0]}")/lib/version.sh"

TAG="${1-}"
if [ -z "$TAG" ]; then
  echo "用法：bash deploy/scripts/check-release-tag.sh <TAG>" >&2
  exit 2
fi
if is_release_tag "$TAG"; then
  exit 0
fi
echo "FAIL 发布 tag 必须是稳定版 vX.Y.Z（收到：$TAG）。预发布请不要进入 latest/正式清单。" >&2
exit 1
