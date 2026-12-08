import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, resolve } from "node:path";

import { describe, expect, it } from "vitest";

const SRC = resolve(process.cwd(), "src");

function walk(dir: string, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const p = join(dir, name);
    const st = statSync(p);
    if (st.isDirectory()) {
      if (name === "test" || name === "node_modules") continue;
      walk(p, out);
    } else if (/\.(tsx|ts)$/.test(name)) {
      out.push(p);
    }
  }
  return out;
}

/**
 * 原生 select 的唯一实现契约。
 *
 * 项目里所有下拉必须走 `components/common/Select`，否则样式（尤其明暗主题下的
 * 自绘箭头、禁用态、焦点环）会再次分叉。这里只做静态扫描，不验证视觉。
 */
describe("下拉控件收敛规范", () => {
  it("除 Select.tsx 外不再出现裸 <select>", () => {
    const offenders = walk(SRC)
      .filter((f) => !/[\\/]components[\\/]common[\\/]Select\.tsx$/.test(f))
      .filter((f) => {
        // 先剥注释：EntitySelect 的说明文字里会提到原生 <select>，那不是实现代码。
        const code = readFileSync(f, "utf8")
          .replace(/\/\*[\s\S]*?\*\//g, "")
          .replace(/\/\/.*$/gm, "");
        return /<select\b/.test(code);
      });
    expect(offenders).toEqual([]);
  });

  it("全局 select 箭头用主题 token，而不是写死明暗两套 data-URI", () => {
    const css = readFileSync(resolve(SRC, "styles/components/controls.css"), "utf8");
    expect(css).toContain("var(--t3)");
    expect(css).toContain("linear-gradient(45deg");
    expect(css).not.toContain('[data-theme="dark"] select');
  });
});
