# 产物落地：绝对 URL、有效期、防盗链、base64

## 症状

- 上游返回 `/files/a.png` 或 `//cdn/a.png`；
- URL 24h/30 天过期；
- 下载需要 Referer / 防盗链；
- 产物是 base64 或二进制流。

## 规则

1. 产物 URL 必须是 `http(s)` 绝对地址；相对路径会被宿主**直接报错**。
2. 短时效 URL 在拿到的那一轮就返回，不要缓存后再给。
3. base64 只用于小图；大图会让响应体撞 40MB 上限。
4. 防盗链：宿主下载不带自定义 Referer，若上游强制，提前在 `message` 里说明“该产物可能无法下载”。

## 正例

```js
function absolute(url, ctx) {
  if (/^https?:\/\//i.test(url)) return url
  if (url.startsWith('//')) return 'https:' + url
  return ctx.url(url.startsWith('/') ? url : '/' + url)
}

return {
  images: urls.map(u => ({ kind: 'url', url: absolute(u, ctx) })),
  status: 'succeeded',
}
```

base64 产物：

```js
return { images: [{ kind: 'base64', base64, mime: 'image/png' }], status: 'succeeded' }
```

## 反例

1. 返回 `/files/a.png`：旧版静默丢，现在抛错。
2. 把过期 URL 存进队列，隔天才下载：404。
3. 把 20MB 图塞 base64：请求/响应体超限。
4. 用 `res.json()` 读二进制：`PLUGIN_THROW`，用户看到“插件 bug”。
