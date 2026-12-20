# multipart 与预上传

## 症状

- 上游要 `multipart/form-data`；
- 字段名带 `[]`（`image[]`）或槽位名（`114:image`）；
- 要先把文件上传换 `file_id`/`name`，再提交引用。

## 正例（multipart）

```js
body: {
  multipart: [
    { name: 'prompt', value: input.prompt },
    { name: 'image[]', base64: b64, mime: 'image/png', filename: 'a.png' },
  ],
}
```

## 正例（预上传）

```js
// 1) 上传拿 name
const up = await ctx.fetch(ctx.url('/upload'), {
  method: 'POST',
  headers: ctx.config.headers,
  body: { multipart: [{ name: 'file', base64: b64, mime: 'image/png', filename: 'a.png' }] },
})
const upJson = await up.json()
const fileRef = upJson?.data?.name
if (!fileRef) throw fail('上传没有返回 name', 'PROVIDER', 'sent')

// 2) 提交引用
body: JSON.stringify({ prompt: input.prompt, image: fileRef })
```

## 规则

- `{multipart}` 的元素只能是文本 `value` 或 `{base64,mime,filename}`；
- 不要把 URL 塞进文件字段；
- 请求体总大小 20MB，base64 会膨胀 33%；
- 字段名按上游原样写，不要自己改成 `file`。

## 反例

1. 手拼 `content-type: multipart/form-data; boundary=xxx` 且 body 传字符串：boundary 与内容不一致，上游 400。
2. 把 `image[]` 写成 `image`：上游只收到一张或直接忽略。
3. 预上传后仍传 base64：多一次上传且更慢。
4. 用 JSON 发送文件字段：上游解析失败。
