# HTTPS 入口配置（附录）

> 主部署流程见 [`deploy/README.md`](../README.md)。这一层只做一件事：
> 把明文 HTTP 变成 HTTPS，并且不在长请求上掐断连接。

## 先记住两个端口

| 端口 | 作用 |
|---|---|
| `8088` | 应用在宿主机上的唯一端口，默认只监听 `127.0.0.1` |
| `443` | 用户真正访问的端口，由下面两种入口之一提供 |

入口层**不要**再配静态缓存、gzip 或多套安全响应头——这些应用自己会下发。
入口层只保留 `X-Content-Type-Options: nosniff`，HSTS 按下面的顺序单独开。

## Web 端独立静态站（跨域）

Web 端（画布 SPA）不再由服务端内嵌 `/canvas/`，独立部署到同站子域或独立域名（如 `web.example.com`）。
部署不需要修改 API 入口的 Nginx：在主仓库执行 `pnpm build:web` 后，把 `apps/desktop/out/web`
全部文件上传到宝塔静态站点根目录，按产物内附的 `宝塔部署说明.txt` 操作（修改 `config.js`
并在本仓库 `deploy/.env` 配置 `LD_ALLOWED_ORIGINS`，执行 `bash deploy/ld.sh up` 生效）。
完整说明见主仓库 `docs/guides/web-bt-deploy.md`。本仓库入口层只负责 API 域名反代（见下）。

## 两种入口，选一种

| | 宝塔面板反代 | 独立 nginx |
|---|---|---|
| 适合 | 机器上已经装了宝塔 | 干净云主机 |
| 做法 | 建站 → 反向代理到 `http://127.0.0.1:8088` → 申请证书 | 用本目录模板 + certbot |
| 配置文件 | [`bt/README.md`](bt/README.md) | [`nginx/`](nginx/) |
| 证书 | 面板一键申请 | `certbot certonly --webroot` |

宝塔入口请直接看 [`bt/README.md`](bt/README.md)。下面只讲独立 nginx。

## 独立 nginx：4 步

```bash
# 1) 替换占位符：__DOMAIN__ 域名 / __WEBROOT__ 证书校验目录 / __UPSTREAM__ 应用地址
sed -e 's|__DOMAIN__|api.example.com|g' \
    -e 's|__WEBROOT__|/var/www/letsencrypt|g' \
    -e 's|__UPSTREAM__|http://127.0.0.1:8088|g' \
    deploy/edge/nginx/lingdong.tls.conf.template > /etc/nginx/conf.d/lingdong.conf

# 2) 复制公共片段
cp deploy/edge/nginx/snippets/*.conf /etc/nginx/snippets/

# 3) 检查语法
nginx -t

# 4) 重载
nginx -s reload
```

### 必改的 5 个值

不管用哪种入口，下面 5 项必须改，否则会出现用户可见的故障：

| 配置 | 改成 | 不改的后果 |
|---|---|---|
| `proxy_read_timeout` | `960s` | 出图等长请求固定第 60 秒收到 504 |
| `proxy_send_timeout` | `960s` | 大响应或流式输出被中途掐断 |
| `proxy_buffering` | `off` | 图片和流式输出被缓冲，首字节很慢 |
| `client_max_body_size` | `256m` | 超过 1M 的参考图直接 413 |
| `Upgrade` / `Connection` | 模板 `map $http_upgrade $connection_upgrade` + 片段透传 | `/api/canvas/realtime` WebSocket 握手 400，实时协作/任务/聊天/助手事件全断 |

模板已内置 `map`、透传与 `proxy_cache off`；不要把 `proxy-common.conf` 里的 `Connection` 改回空字符串（那只适用于纯 HTTP）。若宿主机全局 `proxy.conf` 开启了 `proxy_cache`，API location 必须显式关闭，否则媒体 Range 请求会退化成 200 整文件，视频拖动/断点续传失效。

还必须传：

- `X-Forwarded-Host $http_host`：告诉后端用户实际访问的地址（含端口）。用 `$host` 会丢端口，
  非 443 端口访问时登录可能 403。
- `X-Forwarded-Proto $scheme`：后端据此判断是不是 HTTPS，决定 Cookie 是否加 `Secure`。

## HSTS 的上线顺序

1. 先只开 80，确认 `/.well-known/acme-challenge/` 能访问，签下证书。
2. 开 443，**先不要加 HSTS**，用浏览器和 `curl` 各验一遍。
3. 确认没问题后，再打开 `Strict-Transport-Security`。
4. 出问题时只能把 `max-age` 改成 0 撤回；浏览器已经记住的那一年撤不掉。

模板里 HSTS 默认是注释状态，按需取消注释。

## 三条规则

1. **超时是阶梯**：客户端 ≥ 960s > 入口 960s > 应用同步等待 780s > 单次上游 60s。
   只改一层等于没改。
2. **`Host` 与 `X-Forwarded-Host` 各管一件事**：前者是“请求发给谁”，后者是
   “用户实际访问的是什么”。后者必须用 `$http_host`。
3. **必须关闭 HTTP/3**：QUIC 的空闲超时固定 60s，且没有配置项能调大；
   同步等图会在第 60 秒被掐断。模板里不启用 `quic` / `http3` / `Alt-Svc`。

## 验证

```bash
curl -sS http://127.0.0.1:8088/api/health          # 应用本身通
nginx -t                                           # 配置语法
curl -sSI http://<域名> | head -1                  # 301 → https
curl -sS  https://<域名>/api/health                # 200，version 正确
```

需要验证长请求不被掐断时（先配置 `LD_DIAG_HOLD_TOKEN`）：

```bash
curl -sS -H "X-Diag-Token: <token>" "https://<域名>/api/diag/hold?seconds=120"
```
