# 非标鉴权：Token、裸 Key、query、双头、HMAC

## 症状

- 上游要 `Authorization: Token xxx`、`Authorization: <key>`、`x-api-key`；
- key 要放 query（`?key=`）；
- 需要时间戳 + HMAC 签名；
- 需要两个头（key + secret）。

## 规则

1. **优先直接用 `ctx.config.headers`**：宿主已按厂商的 authStyle 算好。
2. 只有上游明确要求 query key 时，才用 `ctx.config.apiKey` 拼：
   ```js
   ctx.url('/videos?key=' + encodeURIComponent(ctx.config.apiKey))
   ```
3. 需要签名时用 `crypto.subtle`（扫描器放行），不要引第三方库：
   ```js
   const enc = new TextEncoder()
   const ts = String(Math.floor(Date.now() / 1000))
   const key = await crypto.subtle.importKey(
     'raw', enc.encode(ctx.config.apiKey), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign'],
   )
   const sig = await crypto.subtle.sign('HMAC', key, enc.encode(ts + '\n' + path))
   const hex = [...new Uint8Array(sig)].map(b => b.toString(16).padStart(2, '0')).join('')
   headers['x-signature'] = hex
   headers['x-timestamp'] = ts
   ```
4. 双密钥：ABI 只有一把 `apiKey`。把第二把放进厂商 `extraHeaders`（用户可配），不要写死在代码里。

## 正例

```js
const headers = { ...ctx.config.headers }
if (upstreamNeedsRawKey) headers.authorization = ctx.config.apiKey   // 仅当 authStyle=raw 不适用时
```

## 反例

1. 自己拼 `'Bearer ' + ctx.config.apiKey`：厂商选 `raw` 时变成 `Bearer raw-key`，恒 401。
2. 签名用毫秒时间戳而上游要秒：签名永远不匹配。
3. 把 secret 写进源码：换 key 要改代码，且泄露。
4. 每次调用现场换 OAuth token：没有缓存，几分钟后限流。
