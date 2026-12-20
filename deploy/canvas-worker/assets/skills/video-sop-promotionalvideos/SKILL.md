---
name: video-sop-promotionalvideos
description: 产品宣传、企业宣传、政府宣传、城市文旅、公益宣传、招聘宣传。当用户要做宣传片类视频时使用。
metadata:
  category: 场景
  displayName: 宣传片 SOP
  agents: [canvas]
  kind: scenario
  version: 1.0.0
---

# 宣传片 SOP

让人信、让人来：企业宣传片、产品宣传片、招聘宣传片、城市文旅、公益宣传片、政务宣传片。

## 什么时候用

用户要介绍公司、产品、岗位、城市，或做公益、政务类宣传片时读本包，再按子类选具体那一份。

## 目录

| 文件 | 这一份在做什么 |
|---|---|
| [企业宣传片](references/workflow/sop/promotionalVideos/companyPromo.md) | 让人相信这家公司做得到，主片 2–5 分钟，另出切片与竖版 |
| [产品宣传片](references/workflow/sop/promotionalVideos/productPromo.md) | 解决一个具体的购买阻力，30–90 秒，横竖双版本 |
| [招聘宣传片](references/workflow/sop/promotionalVideos/recruitmentPromo.md) | 降低申请阻力，用可验证的细节说服 |
| [城市文旅](references/workflow/sop/promotionalVideos/cityTourism.md) | 给一个非来不可的理由，主片 2–4 分钟加竖版切片 |
| [公益宣传片](references/workflow/sop/promotionalVideos/publicServicePromo.md) | 为一个具体的行为改变做片子 |
| [政务宣传片](references/workflow/sop/promotionalVideos/governmentPromo.md) | 报工作、树形象、讲政策、报项目，周期更长 |

## 怎么进

先读 `skill://video-workflow/references/workflow/sopRouting.md` 判手上有什么、做哪一类、选哪个子类，并按其中的阶段口径 S0–S7 推进；再读本包对应的那一份 SOP，先过第二节「开工必问」，一次一问。

## 按需读取

本包资料：`skillOperator({ action: "read", name: "video-sop-promotionalvideos", path: "references/..." })`。
跨包资料（链接形如 `skill://<包目录>/<路径>`）：把包目录与路径填入上面的 name/path 读取，例如
`skill://video-methods/references/workflow/methods/promptWriting.md`
→ `skillOperator({ action: "read", name: "video-methods", path: "references/workflow/methods/promptWriting.md" })`。
