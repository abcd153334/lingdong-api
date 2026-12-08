import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { describe, expect, it } from "vitest";

// Vitest 的 cwd 是 web/；直接读源文件，避免 CSS ?raw 在测试环境被清空。
const iconsCss = readFileSync(resolve(process.cwd(), "src/styles/components/icons.css"), "utf8");

/**
 * 复合控件（外框 + 内层 input）的样式契约。
 *
 * 全局控件规则是 `input[type="text"]`（0,1,1）。只写 `.esel-input`（0,1,0）
 * 会被它反杀：内层重新长出自己的边框/背景/高度，叠在外层 .esel 上形成双框；
 * 聚焦时再触发 `input:focus` 的 3px 光环，看起来特别突兀。
 *
 * 这条测试不验证视觉，只锁住“必须用高特异性选择器 + 外层 focus-within”这一结构，
 * 防止后续有人把选择器简化回类名。
 */
describe("可搜索实体下拉的复合控件样式", () => {
  it("内层 input 必须用 input.esel-input[type=text] 压住全局规则", () => {
    expect(iconsCss).toContain('input.esel-input[type="text"]');
    expect(iconsCss).toContain('input.esel-input[type="text"]:focus');
    expect(iconsCss).toContain('input.esel-input[type="text"]:focus-visible');
  });

  it("焦点环由外层 .esel--search 统一表达", () => {
    expect(iconsCss).toContain(".esel--search:focus-within");
  });
});
