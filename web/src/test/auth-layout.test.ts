import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { describe, expect, it } from "vitest";

const read = (p: string) => readFileSync(resolve(process.cwd(), p), "utf8");

describe("登录 / 注册页面布局约束", () => {
  it("登录页不再展示首次部署默认账号提示", () => {
    const login = read("src/pages/Login.tsx");
    expect(login).not.toContain("首次部署默认账号");
    expect(login).not.toContain("admin / admin123");
    expect(login).toContain("auth-shell");
  });

  it("登录与注册共用同一张 auth-card 壳与紧凑表单结构", () => {
    const register = read("src/pages/Register.tsx");
    expect(register).toContain("auth-shell");
    expect(register).toContain("auth-card");
    expect(register).toContain('className="auth-form"');
    expect(register).toContain("auth-form-grid");
  });

  it("小屏/矮屏下页面可纵向滚动且卡片不被裁切", () => {
    const css = read("src/styles/components/auth.css");
    expect(css).toContain("overflow-y: auto");
    expect(css).not.toMatch(/\.aurora\s*\{[^}]*overflow:\s*hidden/s);
    expect(css).toContain(".auth-shell");
    expect(css).toContain("@media (max-height: 720px)");
    expect(css).toContain("@media (max-width: 480px)");
  });
});
