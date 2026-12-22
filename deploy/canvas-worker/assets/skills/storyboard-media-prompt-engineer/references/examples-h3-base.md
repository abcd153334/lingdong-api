# H3 基础三字段族完整样例（examples-h3-base）

本文件**只在**「系统已注入【视频提示词格式（本镜必须遵守）】块且块内 `格式族：h3_base`」且处于修复重试
（`repairBlock` 非空）时加载。中文三段族样例见 `examples.md`，
H3 全参考六段样例见 `examples-h3.md`——三者不会同屏。

要点：三字段**段名与正文同行**（`段名: 正文`），段与段之间空一行；首行对齐指令整篇第一行、其后空一行（以注入块给出的完整字面为准）；
正文用英文；台词保留原文语言，包在 `<d>[语言] …</d>` 里；说话人用稳定编号 `(S1)`；本族**没有** `<Audio N>`。
默认开口 `says`（Language 用英文全称 Chinese/English/Korean/Japanese）；画外音判定见 `audio-system.md` §九。

---

## text_video_only（文生视频 · H3 Base / T2VA）

T2VA 没有对齐指令，直接从第 1 段开始。

```json
{
  "prompt_core": "",
  "video_generation_prompt": "integrated_multimodal_description: [Shot 1] Live-action, cinematic, a medium-wide shot frames a baker opening the shutters of a small street bakery before sunrise. The camera pushes in with small amplitude at slow speed as the middle-aged baker with a calm, slightly raspy voice (S1) places a fresh loaf on the wooden counter and says in a calm, slightly raspy voice: <d>[Chinese] 今天第一炉。</d> [Shot 2] At 00:05.000, the camera cuts to a close-up of steam rising from the sliced bread while the baker's final words carry over from the previous shot.\n\noverall_soundscape: Wooden shutters scrape open over a quiet street as trays clink softly inside the bakery. The doorbell rings once, followed by light footsteps and the crisp sound of bread being sliced.\n\nnon_diegetic_music: A soft acoustic-guitar pattern at a moderate tempo, joined by sparse upright-bass notes and a gentle fade at the end."
}
```

---

## single_video_only（单图 · 仅视频 · H3 Base / I2VA）

首行必须是 I2VA 的对齐指令（原样保留，系统会按本镜时长校正时间戳）。

```json
{
  "prompt_core": "",
  "video_generation_prompt": "For the target video, at 0.00 seconds into the target video, <Picture 1> (from [Shot 1]) is fully referenced.\n\nintegrated_multimodal_description: [Shot 1] Live-action, cinematic, the young woman shown in <Picture 1> remains beside the rain-covered train window, preserving her appearance, clothing, seat position, and the carriage layout. The camera trucks right with small amplitude at slow speed as she lifts her gaze from the folded letter toward the passing city lights. Her reflection moves across the glass while the quiet, breathy young woman (S1) says: <d>[Chinese] 我下一站下车。</d> She folds the letter along its existing crease.\n\noverall_soundscape: The train wheels produce a steady metallic rhythm beneath a low ventilation hum. Rain ticks against the window while paper rustles softly in her hands.\n\nnon_diegetic_music: Sustained cello notes at a slow tempo with widely spaced piano tones, gradually decreasing in volume."
}
```

---

## two_view_video_only（首尾帧 · 仅视频 · H3 Base / FL2VA）

首行必须是 FL2VA 的对齐指令，两个时间戳分别对应首帧与尾帧（`{S.SS}` 由系统按本镜时长填；`Shot N` 的 N 为实际末镜号，单镜示例为 `Shot 1`）。

```json
{
  "prompt_core": "",
  "video_generation_prompt": "How the reference pictures align with the target video — Picture 1 (from Shot 1) aligns with the 0.00-second mark of the target video; Picture 2 (from Shot 1) aligns with the 8.00-second mark of the target video.\n\nintegrated_multimodal_description: [Shot 1] Live-action, cinematic, a rain-soaked cyclist begins in the position and framing established by Picture 1, holding a closed black umbrella beside a silver bicycle. The camera pulls out with small amplitude at slow speed as she releases the bicycle handle, raises the umbrella above her shoulder, and presses the runner upward until the canopy opens. Water rolls from the expanding fabric while she steps beneath it, rotates the handle into the final angle, and settles into the pose, spacing, and composition established by Picture 2 at the end of the shot.\n\noverall_soundscape: Rain falls steadily on the pavement, followed by the metallic click of the umbrella runner and the soft snap of the canopy opening. Water drips from the bicycle frame as distant traffic passes.\n\nnon_diegetic_music: N/A"
}
```

---

## H3 基础三字段族反例（修复时对照）

禁止：写成中文三段（参考/叙事/约束）或 Ref2VA 六段；段名与正文分行写；该有对齐指令却缺首行、
或 T2VA 却写了首行对齐指令；自己改对齐指令里的时间戳；用中文写正文；缺段、段体为空、改段名或换段序；
台词未逐字或自创台词；把对白/歌唱抄进 `overall_soundscape`；`non_diegetic_music` 用抽象情绪词；
正文出现 `@图片N` / `@音频N`；出现 `<Audio N>`（本族没有音频参考机制）；
语言标签用缩写（zh/en/ja/ko/zh-CN）；delivery 写进 `<d>` 里面；
把普通对白写成 off-screen voiceover 或加闭嘴描述；齐声拆成每人一个 `<d>`；切镜立刻对白（无 0.3–0.5 秒垫字）。
