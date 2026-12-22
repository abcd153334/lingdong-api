# H3 全参考六段族完整样例（examples-h3）

本文件**只在**「系统已注入【视频提示词格式（本镜必须遵守）】块且块内 `格式族：h3_ref2va`」且处于修复重试
（`repairBlock` 非空）时加载。中文三段族的样例见 `examples.md`，
H3 基础三字段的样例见 `examples-h3-base.md`——三者不会同屏。

段名与顺序不可增删、不可改名、不可换序。`subject_definitions` 与 `retention_analysis`
的音色行以系统注入的参考绑定为准（编号不得改写；音色行为机器字面，见 `audio-system.md` §八）。正文用英文；台词保留原文语言，包在
`<d>[语言] …</d>` 里；音色只写 `reference`；说话人用稳定编号 `(S1)`，**但 `retention_analysis` 里不写 `(Sx)`**。
默认开口 `says`（Language 用英文全称 Chinese/English/Korean/Japanese）；画外音判定见 `audio-system.md` §九。
纯素材引用（角色/场景/道具）写进 `<Subject N>`，**不要**另开 `<Picture N>` 行——`<Picture N>` 只给帧锚点/分镜规划用。

---

## library_video_only（库多参考 · 仅视频 · H3）

编号只跟系统注入的参考清单走。

```json
{
  "prompt_core": "",
  "video_generation_prompt": "subject_definitions:\n<Subject 1> is the character "雷恩" taken from reference image 1; it governs appearance, costume, and build.\n<Subject 2> is the scene "荒地水槽" taken from reference image 2; it governs spatial layout and color tone.\n<Subject 3> is the prop "金属水壶" taken from reference image 3; it governs appearance and material.\n<Audio 1> is the voice-timbre reference for the character "雷恩" — only timbre and delivery are referenced; the original signal is not copied and its dialogue is not carried over.\n\nsummary:\n[reference generation + audio reference] The target video shows <Subject 1> setting <Subject 3> down beside <Subject 2>, using <Audio 1> only as the voice-timbre reference.\n\nretention_analysis:\n<Subject 1> (appears in [Shot 1]): fully_preserved - the character's identity, costume, and build are retained.\n<Subject 2> (appears in [Shot 1]): fully_preserved - the spatial layout and color tone are retained.\n<Subject 3> (appears in [Shot 1]): fully_preserved - the prop's appearance and material are retained.\n<Audio 1>: reference - the target speaker for the character "雷恩" follows <Audio 1>'s voice timbre and delivery without copying the original signal, and no dialogue from <Audio 1> is carried into the target video.\n\ndetailed_description:\nThe target video uses a realistic style with cold overcast light.\n[Shot 1] <Subject 1> (S1), the character from reference image 1, stands beside <Subject 2>, the dry canal. He grips <Subject 3>, the metal canteen, and sets it down against the concrete, then turns his head to check the ground. A light scraping sound rises as the canteen touches the surface. Using the timbre referenced from <Audio 1>, <Subject 1> (S1) says under his breath, <d>[Chinese] 先别动。</d> The camera pans a short distance along his line of sight and settles.\n\noverall_soundscape:\nDry wind and faint grit scraping across concrete continue through the shot.\n\nnon_diegetic_music:\nN/A"
}
```

---

## H3 全参考六段族反例（修复时对照）

禁止：把 `<Audio N>` 写成 `fully_copy` / `partially_copy`；出现 `@图片N` / `@音频N`；
出现中文三段标题（参考/叙事/约束）；用中文写正文；缺段、段体为空、改段名或换段序；
把 `subject_definitions` 的编号改写或删行；把纯素材图单列成 `<Picture N>`；
把对白或歌唱抄进 `overall_soundscape`；在 `retention_analysis` 里写 `(Sx)`；给从不发声的角色编号；
语言标签用缩写（zh/en/ja/ko/zh-CN）；delivery 写进 `<d>` 里面；
把普通对白写成 off-screen voiceover 或加闭嘴描述；齐声拆成每人一个 `<d>`；切镜立刻对白（无 0.3–0.5 秒垫字）。
