# 宝塔面板反向代理配置（附录）

> 主部署流程见 [`deploy/README.md`](../../README.md)。本文只讲宝塔这一种 HTTPS 入口。
>
> Web 创作端是独立纯静态站点，不在这里配置：主仓库执行 `pnpm build:web` 后上传 `out/web`
> （内附 `宝塔部署说明.txt`），跨域部署无需修改 Nginx，按主仓库 `docs/guides/web-bt-deploy.md` 操作。
>
> **不适用于宝塔 Docker 项目管理站点**（`Docker → 网站 → 创建网站 → 反代容器`，2027-01-02 实测）：
> 这类站点的代理块内联在 `/www/server/panel/vhost/nginx/<域名>.conf` 的
> `#PROXY-CONF-START..#PROXY-CONF-END`，默认已带 `Host $http_host`、`X-Forwarded-Proto`、
> `X-Forwarded-Host` 与 WebSocket 升级，**不是** `proxy/<域名>/proxy.conf`，请勿用本模板整份覆盖。
> 只在出图 >600s 报 504 或单次上传 >50MB 报 413 时，到站点「设置 → 配置文件」把
> `proxy_read_timeout`/`proxy_send_timeout` 改为 `960s`，并在 `location ^~ /` 内加
> `client_max_body_size 256m;`。本模板仅作经典站点（纯静态站 + 面板反向代理）手工参考。

## 4 步操作

1. 宝塔「网站」→ 添加站点：填域名，纯静态，不要选 PHP。
2. 「设置」→「反向代理」→ 目标填 `http://127.0.0.1:8088`。
3. 「SSL」→「Let's Encrypt」→ 申请证书 → 打开「强制 HTTPS」。
4. 用仓库模板覆盖面板生成的 `proxy.conf`，然后重载 nginx（命令见下）。

```bash
F=/www/server/panel/vhost/nginx/proxy/<域名>/proxy.conf
cp "$F" "$F.bak.$(date +%s)"
sed -e 's|__UPSTREAM__|http://127.0.0.1:8088|g' \
    -e 's|__DOMAIN__|<域名>|g' deploy/edge/bt/proxy.conf.template > "$F"
/www/server/nginx/sbin/nginx -t && /www/server/nginx/sbin/nginx -s reload
```

> 每次在面板里点开「反向代理」再保存，都会重写这个文件。改完必须 `nginx -t` 并做一次
> 真实请求复核。

## 必改的 5 个值

| 配置 | 面板默认 | 改成 | 不改的后果 |
|---|---|---|---|
| `proxy_read_timeout` | 60s | `960s` | 出图等长请求固定第 60 秒收到 504 |
| `proxy_send_timeout` | 60s | `960s` | 大响应或流式输出被中途掐断 |
| `proxy_buffering` | on | `off` | 图片和流式输出被缓冲，首字节很慢 |
| `client_max_body_size` | 1m | `256m` | 超过 1M 的参考图直接 413 |
| `/api/canvas/realtime`、`/api/canvas-desktop/realtime` `Upgrade/Connection` | 只给 `/api/canvas/realtime` 升级，Bearer 面走通用 location `Connection ""` | 独立正则 location 同时覆盖两个路径并显式透传 `Upgrade` + `Connection "upgrade"` | Web/桌面 Bearer 面 WebSocket 握手失败，实时协作/任务/聊天/助手事件全断 |

另外几处不是性能问题，是功能错误：

- 宝塔全局 `proxy.conf` 可能默认开启 `proxy_cache cache_one`；反代 API 必须显式 `proxy_cache off`，
  否则 Nginx 会吞掉 `Range` 请求头、把媒体 206 降级为 200 整文件（视频拖动/断点续传失效）。
- `X-Forwarded-Host` 必须传 `$http_host`（不是 `$host`）。`$host` 会砍掉端口，
  非 443 端口访问时登录可能 403。
- `/api/icons/` 必须单独一段，且**不要加任何 `add_header`**：
  图标路由没有扩展名，会被面板的静态规则追加 `Cache-Control: no-cache`，
  覆盖后端下发的一年缓存。

## 验收

```bash
curl -sSI https://<域名> | head -1                    # 200 或 301
curl -sS  https://<域名>/api/health                   # 200
```

浏览器再走一遍：登录 → 建 KEY → `GET /v1/models`。
如果登录提示成功但马上 401，检查站点是否开启了「强制 HTTPS」。
