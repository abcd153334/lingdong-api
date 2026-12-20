---
name: video-sop-ecommerceads
description: 品牌广告、信息流广告、直播切片、产品推荐、产品视频、销售口播。当用户要做电商广告类视频时使用。
metadata:
  category: 场景
  displayName: 电商广告 SOP
  agents: [canvas]
  kind: scenario
  version: 1.0.0
---

# 电商广告 SOP

让人买、让人点：商品视频、带货口播、信息流广告、品牌广告、直播切片、种草视频。

## 什么时候用

用户要卖货、要点击、要留资，或要剪直播回放、做种草内容时读本包，再按子类选具体那一份。

## 目录

| 文件 | 这一份在做什么 |
|---|---|
| [商品视频](references/workflow/sop/ecommerceAds/productVideo.md) | 回答长什么样、多大、什么材质、怎么用 |
| [带货口播](references/workflow/sop/ecommerceAds/salesPitch.md) | 卖「我信这个人」：人是主角，产品是证据 |
| [信息流广告](references/workflow/sop/ecommerceAds/feedAds.md) | 手指划走前让他停住，开头做 3–5 个变体去测 |
| [品牌广告](references/workflow/sop/ecommerceAds/brandAds.md) | 不求当场买，求记住一句能复述的话 |
| [直播切片](references/workflow/sop/ecommerceAds/livestreamClips.md) | 从直播回放剪出独立短视频，一条只切一个完整段落 |
| [种草视频](references/workflow/sop/ecommerceAds/productRecommendation.md) | 让人收藏、去搜、进店，一条只讲一个变化 |

## 怎么进

先读 `skill://video-workflow/references/workflow/sopRouting.md` 判手上有什么、做哪一类、选哪个子类，并按其中的阶段口径 S0–S7 推进；再读本包对应的那一份 SOP，先过第二节「开工必问」，一次一问。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-sop-ecommerceads", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
