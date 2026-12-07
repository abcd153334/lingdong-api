#!/usr/bin/env bash
# 发布 tag 形状的唯一来源。
#
# 只接受稳定版 vX.Y.Z（每段 1-9 位数字）。预发布不进入 latest / 正式清单，
# 避免“latest 指向 rc，而后端按 core 版本比较”这类不可回滚的歧义。
RELEASE_TAG_RE='^v[0-9]{1,9}\.[0-9]{1,9}\.[0-9]{1,9}$'

is_release_tag() {
  printf '%s' "$1" | grep -Eq "$RELEASE_TAG_RE"
}
