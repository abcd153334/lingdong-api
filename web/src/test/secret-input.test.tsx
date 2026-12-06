import { describe, expect, it, vi } from "vitest";
import { fireEvent, render, screen } from "@testing-library/react";

import { SecretInput } from "@/components/common/SecretInput";

/**
 * 脱敏输入框（聚焦即全选）的行为契约。
 *
 * 这里钉死的是「回显哨兵 `******` 时聚焦即全选」，它是「首次填写不再拼接损坏
 * 密钥」的根修：全选后任何输入都会整体替换哨兵，而不是与它拼接。
 */
describe("SecretInput", () => {
  it("单行：聚焦时全选哨兵，输入整体替换而非拼接", () => {
    const onChange = vi.fn();
    render(<SecretInput value="******" onChange={onChange} />);
    const input = screen.getByDisplayValue("******") as HTMLInputElement;

    fireEvent.focus(input);
    // jsdom 对 .select() 会设置 selectionStart/End
    expect(input.selectionStart).toBe(0);
    expect(input.selectionEnd).toBe(input.value.length);

    fireEvent.change(input, { target: { value: "sk-new" } });
    expect(onChange).toHaveBeenCalledWith("sk-new");
  });

  it("多行：PEM 类字段同样聚焦全选", () => {
    const onChange = vi.fn();
    render(<SecretInput value="******" multiline onChange={onChange} />);
    const ta = screen.getByDisplayValue("******") as HTMLTextAreaElement;

    fireEvent.focus(ta);
    expect(ta.selectionStart).toBe(0);
    expect(ta.selectionEnd).toBe(ta.value.length);
  });

  it("selectOnFocus=false 时聚焦不全选", () => {
    render(<SecretInput value="******" selectOnFocus={false} onChange={() => {}} />);
    const input = screen.getByDisplayValue("******") as HTMLInputElement;
    fireEvent.focus(input);
    expect(input.selectionStart).toBe(input.selectionEnd);
  });
});
