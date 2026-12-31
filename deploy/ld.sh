#!/usr/bin/env bash
# 部署统一入口（v2.2.0）：日常只有一条命令 —— `bash deploy/ld.sh up`。
#
# 只做转发：任何"智能判断"都应该在具体脚本里，否则排障要读两处。

set -euo pipefail
DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# 统一从 common/compose 读取部署形态与编排文件：
#   DEPENDENCY_MODE=builtin（默认）→ docker-compose.yml
#   DEPENDENCY_MODE=external        → docker-compose.external.yml
source "$DIR/scripts/lib/common.sh"
source "$DIR/scripts/lib/compose.sh"

usage() {
  cat <<'EOF'
用法：bash deploy/ld.sh <命令> [参数]

  up [--pull]       启动（自动生成 .env；--pull 优先拉发布镜像，否则本地构建）
  init              只生成/补全 deploy/.env（幂等，不覆盖已有值）
  down              停止（保留卷与数据）
  restart           重启应用容器（不重建、不改配置）
  ps                容器状态
  logs [服务]       跟踪日志（默认 backend）
  health            浅探 + 深探
  preflight         部署前体检
  backup [参数]     备份（转给 scripts/backup.sh）
  restore <参数>    恢复（转给 scripts/restore.sh）
  upgrade <TAG>     切换版本（转给 scripts/upgrade.sh）
  tag <TAG> [--pull]  构建并记录发布（转给 scripts/tag-release.sh）
  updater [install|status|uninstall]  装/查/卸宿主机更新执行器（需要 root）
  config            校验编排文件
EOF
}

case "${1-}" in
  up)
    shift
    pull=0; args=()
    # args 常为空：bash < 4.4（CentOS 7 自带 4.2）在 `set -u` 下展开空数组的
    # `"${args[@]}"` 会直接报 unbound variable，所以下面各展开处统一写成
    # `"${args[@]+"${args[@]}"}"` —— 空时展开成零个词，非空时逐个保留（含空格）。
    for a in "$@"; do
      case "$a" in
        --pull) pull=1 ;;
        *) args+=("$a") ;;
      esac
    done
    # 没有 .env 就先造一个：3 个密钥自动生成，用户不需要手填任何值。
    bash "$DIR/scripts/init-env.sh"
    # init 可能补写 DEPENDENCY_MODE；重新选择编排文件（显式 COMPOSE_FILE 不会被覆盖）。
    refresh_dependency_mode
    # 基础镜像拉取源探测：独立脚本、并发 ≤3s、只提示不阻塞（SKIP_MIRROR_CHECK=1 可跳过）。
    LD_MIRROR_PROBED=1 bash "$DIR/scripts/docker-mirror-probe.sh" || true
    export LD_MIRROR_PROBED
    # 外部库占位配置没填时，直接启动只会得到崩溃循环；先体检，失败即停。
    if [ "$DEPENDENCY_MODE" = "external" ]; then
      bash "$DIR/scripts/preflight.sh" || exit 1
    fi
    # 版本号：显式 TAG > 根 VERSION > deploy/.release > git exact tag。
    # 在线更新只更新 VERSION 与 deploy/、不改 git checkout；旧 git tag 不能覆盖 VERSION。
    if [ -z "${TAG:-}" ]; then
      if resolve_deployed_version; then
        TAG="$DEPLOYED_TAG"
        export TAG
        echo "版本：$TAG（来源：$DEPLOYED_TAG_SOURCE）"
      fi
    fi
    # 既不在 tag 上、也没有 VERSION：来源不明，才拒绝静默发布 dev。
    if [ -z "${TAG:-}" ]; then
      app_env="$(sed -n 's/^APP_ENV=//p' "$ENV_FILE" 2>/dev/null | tail -1)"
      if [ "$app_env" = "prod" ]; then
        warn "无法确定发布版本（既不在 tag 上，也没有仓库根 VERSION）：构建版本会记为 dev，自动更新不可用。"
        warn "请用发布 tag 或对应 Tag 的源码包部署。"
      fi
    fi
    # --pull 不带 TAG = 拉 latest，无法回答“回滚到哪一版”。生产直接拒绝。
    if [ "$pull" = "1" ] && [ -z "${TAG:-}" ]; then
      app_env="$(sed -n 's/^APP_ENV=//p' "$ENV_FILE" 2>/dev/null | tail -1)"
      case "$app_env" in
        prod)
          echo "FAIL APP_ENV=prod 时 --pull 必须指定 TAG（禁止 latest）：先 git checkout <TAG> 或 export TAG=<TAG>" >&2
          exit 1
          ;;
        *)
          echo "WARN 未指定 TAG，--pull 将使用 :latest（仅适合试用，不可回滚到明确版本）" >&2
          ;;
      esac
    fi
    # 内置库先对账口令：pgdata 卷已存在时 POSTGRES_PASSWORD 不生效（镜像只在空卷
    # 建角色），而 pg_isready 不校验口令。跳过这一步，结果是 postgres 报 healthy、
    # 后端以 28P01 无限重启、`up` 卡在"探测地址"。ensure-db.sh 会认证一次并
    # 在必要时把角色口令对齐到 .env（数据不动）。
    if [ "$DEPENDENCY_MODE" = "builtin" ]; then
      bash "$DIR/scripts/ensure-db.sh"
    fi
    # 源码/镜像一致性守卫：在线更新后旧 checkout 的 git tag 与 VERSION 可能不一致；
    # 此时禁止用旧源码按新 TAG 重新构建（会把旧代码披上新版本号）。
    checkout_coherent=0
    if [ -n "${TAG:-}" ]; then
      cur_src="$(current_checkout_version || true)"
      if [ -z "$cur_src" ] || [ "$cur_src" = "$TAG" ]; then
        if [ -d "$DIR/../.git" ]; then
          git_tag="$(git -C "$DIR/.." describe --tags --exact-match 2>/dev/null || true)"
          if [ -n "$git_tag" ] && [ "$git_tag" != "$TAG" ]; then
            checkout_coherent=0
          else
            checkout_coherent=1
          fi
        else
          checkout_coherent=1
        fi
      fi
    fi
    local_image="$(app_image "$TAG")"
    local_image_exists=0
    if [ -n "${TAG:-}" ] && docker image inspect "$local_image" >/dev/null 2>&1; then
      local_image_exists=1
    fi
    release_matches=0
    if [ -n "${TAG:-}" ] && [ -f "$DIR/.release" ]; then
      rel_ver="$(grep -E '^version=' "$DIR/.release" 2>/dev/null | cut -d= -f2- || true)"
      [ "$rel_ver" = "$TAG" ] && release_matches=1
    fi
    if [ "$pull" = "1" ]; then
      # --pull 拉预构建镜像（几十秒）。拉不到时：源码与 TAG 一致才允许本地构建回退。
      svc_list="$(app_services)"
      if compose pull $svc_list; then
        compose up -d --remove-orphans "${args[@]+"${args[@]}"}"
      elif [ "$checkout_coherent" = "1" ]; then
        echo "⚠ 拉取预构建镜像失败（网络或仓库权限），改用本地构建" >&2
        compose up -d --build --remove-orphans "${args[@]+"${args[@]}"}"
      else
        echo "FAIL 拉取镜像失败，且当前源码/checkout 与目标版本 $TAG 不一致；禁止用旧源码构建新 TAG。" >&2
        echo "     请先执行 git fetch --tags --force && git checkout $TAG 后重试，或修复镜像仓库网络后重新执行 --pull" >&2
        exit 1
      fi
    else
      if [ "$checkout_coherent" = "1" ]; then
        if [ ! -d "$DIR/../.git" ] && [ "$local_image_exists" = "1" ] && [ "$release_matches" = "1" ]; then
          # 无 git 的发布包目录经在线更新后源码树仍是旧内容：优先使用本地目标镜像，避免旧源码重建。
          compose up -d --remove-orphans "${args[@]+"${args[@]}"}"
        else
          # 正常源码部署：默认本地构建（Docker 复用层缓存）。
          compose up -d --build --remove-orphans "${args[@]+"${args[@]}"}"
        fi
      elif [ "$local_image_exists" = "1" ]; then
        # 在线更新后的旧 checkout：本地已有目标版本镜像，直接使用，不重建旧源码。
        compose up -d --remove-orphans "${args[@]+"${args[@]}"}"
      elif [ -z "${TAG:-}" ]; then
        compose up -d --build --remove-orphans "${args[@]+"${args[@]}"}"
      else
        echo "FAIL 当前源码/checkout 与目标版本 $TAG 不一致，且本地没有镜像 $local_image；禁止用旧源码构建新 TAG。" >&2
        echo "     请先执行 git fetch --tags --force && git checkout $TAG 后重试，或执行 bash deploy/ld.sh up --pull" >&2
        exit 1
      fi
    fi
    bash "$DIR/scripts/healthcheck.sh" --wait 900 --require-db
    # 记账：让 deploy/.release 与"正在跑的版本"一致。
    # agent 用它回答"上一版是谁"（回退点）、upgrade.sh 用它打印回滚命令，
    # 而它们只认 tag-release.sh 写的格式 —— `up` 是另一条起站路径，必须补这一步。
    if [ -n "${TAG:-}" ]; then
      bash "$DIR/scripts/tag-release.sh" "$TAG" --record-only >/dev/null 2>&1 \
        || echo "⚠ 写 deploy/.release 失败（不影响运行；自动回退点会缺失）" >&2
    fi
    # 所有环境统一出厂口令，直接提示，避免部署后不知道去哪找密码。
    port="$(sed -n 's/^APP_PORT=//p' "$ENV_FILE" 2>/dev/null | tail -1)"
    echo "  管理台: http://127.0.0.1:${port:-8088}   账号 admin / admin123（首次登录强制改密）"
    ;;
  init)        shift; bash "$DIR/scripts/init-env.sh" "$@" ;;
  down)
    shift
    # 不加 -t：让 compose 使用各服务的 stop_grace_period（默认 10s 会硬切在途请求）
    compose down "$@"
    ;;
  restart)     compose restart $(app_services) ;;
  ps)          compose ps ;;
  logs)
    svc="${2:-backend}"
    compose logs -f --tail=200 "$svc"
    ;;
  health)      bash "$DIR/scripts/healthcheck.sh" "${@:2}" ;;
  preflight)   bash "$DIR/scripts/preflight.sh" ;;
  backup)      bash "$DIR/scripts/backup.sh" "${@:2}" ;;
  restore)     bash "$DIR/scripts/restore.sh" "${@:2}" ;;
  upgrade)     bash "$DIR/scripts/upgrade.sh" "${@:2}" ;;
  tag)         bash "$DIR/scripts/tag-release.sh" "${@:2}" ;;
  # 一键更新的执行者住在宿主机（要 git + docker 控制权），不在容器里也不在仓库里。
  # 这里只负责把 --repo 填对：install.sh 的默认值是 /opt/lingdong/app，
  # 而实际部署目录是 /opt/lingdong-api/app —— 让人记路径就是让人答错。
  updater)
    shift
    repo="$(cd "$DIR/.." && pwd)"
    case "${1-}" in
      uninstall) bash "$DIR/optional/agent/install.sh" --uninstall ;;
      # status 看两样东西：systemd 说它活着，和它**最近有没有报到**。
      # 只看第一样会把"服务 active 但连不上库"当成正常 —— 那种情况的表现
      # 恰好是"点了更新没反应"，而日志里才有真相。
      status)
        systemctl --no-pager --lines=6 status lingdong-updater || true
        echo
        echo "服务结果："
        systemctl show -p ActiveState,SubState,Result,ExecMainStatus,NRestarts,ExecMainStartTimestamp lingdong-updater 2>/dev/null || true
        echo
        echo "最近日志（30 行）："
        journalctl -u lingdong-updater -n 30 --no-pager 2>/dev/null || true
        echo
        echo "执行器状态文件："
        cat /run/lingdong-updater.state 2>/dev/null || echo "（旧版本或未写入）"
        echo
        echo "最近心跳（release_agent_state，最多 5 条）："
        if [ "$DEPENDENCY_MODE" = "external" ]; then
          if command -v psql >/dev/null 2>&1; then
            dsn="$(resolve_dsn)"
            psql "$dsn" --no-psqlrc -tA \
              -c "select id, executor, host, version, build_version, now()-seen_at as age from release_agent_state order by seen_at desc limit 5" \
              || echo "（读不到：外部数据库不可达或无权限）"
          else
            echo "（外部库模式：宿主机未安装 psql，跳过心跳查询）"
          fi
        else
          # 在容器内用容器自己的 POSTGRES_USER/DB 连本地 socket，不需要宿主有 psql，
          # 也不需要把口令拼进命令行（拼了就会出现在 ps 里）。
          ( cd "$DIR" && compose exec -T postgres \
              sh -c 'psql -U "$POSTGRES_USER" -d "$POSTGRES_DB" --no-psqlrc -tA -c "select id, executor, host, version, build_version, now()-seen_at as age from release_agent_state order by seen_at desc limit 5"' ) \
            || echo "（读不到：数据库未运行或无权限）"
        fi
        echo
        echo "提示：若最新一行 id 不是 1、但服务 active 且 age 很小，说明命中了旧版“只读 id=1”缺陷；"
        echo "      升级到 v3.1.1 即可根治（现场也可按发布说明做一次心跳行热修）。"
        ;;
      ""|install) bash "$DIR/optional/agent/install.sh" --repo "$repo" ;;
      # 其余参数原样透传（--image 等）；用户自己给 --repo 会覆盖前面那个。
      *) bash "$DIR/optional/agent/install.sh" --repo "$repo" "$@" ;;
    esac
    ;;
  config)
    compose config -q && echo "compose OK"
    ;;
  ""|-h|--help) usage ;;
  *) usage; exit 1 ;;
esac
