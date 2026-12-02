import type { FocusEvent } from "react";

import { Input } from "./Input";
import { Textarea } from "./Textarea";

interface SecretInputProps {
  /** 表单值：可能是脱敏哨兵（`******`）、空串，或用户新输入的明文。 */
  value: string;
  onChange: (value: string) => void;
  /** true → 多行（PEM 类私钥），否则单行密码框。 */
  multiline?: boolean;
  placeholder?: string;
  className?: string;
  /** 聚焦时全选哨兵（默认 true）：直接输入即整体替换，杜绝「新值拼接到 ******」。 */
  selectOnFocus?: boolean;
  autoComplete?: string;
  spellCheck?: boolean;
  rows?: number;
}

/**
 * 脱敏字段输入框（聚焦即全选）。
 *
 * 为什么需要它：系统配置的凭据字段回显 `******` 哨兵（=「保持原值」）。把这个
 * 哨兵直接当输入框 `value` 时，运营首次点击输入新值会与哨兵拼接（`******新值`），
 * 后端 `restoreSensitive` 只认整串等于 `******`，拼接值被当全新明文落库——界面
 * 提示「保存成功」，实际密钥已损坏。
 *
 * 聚焦全选解决三态：
 *   - 不动 → 表单值仍是哨兵 → 提交还原旧值；
 *   - 聚焦后输入 → 全选哨兵被整体覆盖（无拼接）；
 *   - 聚焦后 Backspace → 清空 → 提交即清空。
 *
 * 注意：本组件**不新增任何 tip/hint/术语文案**（check-ui-contracts 的 M19/M21
 * 基线为 0，新增即门禁失败）；「已设置/未设置」的提示由调用方在 label 侧表达。
 */
export function SecretInput({
  value,
  onChange,
  multiline = false,
  placeholder,
  className,
  selectOnFocus = true,
  autoComplete,
  spellCheck,
  rows,
}: SecretInputProps) {
  const handleFocus = (e: FocusEvent<HTMLInputElement> | FocusEvent<HTMLTextAreaElement>) => {
    if (selectOnFocus) e.currentTarget.select();
  };

  if (multiline) {
    return (
      <Textarea
        className={className}
        value={value}
        placeholder={placeholder}
        spellCheck={spellCheck ?? false}
        autoComplete={autoComplete ?? "off"}
        rows={rows}
        onFocus={handleFocus}
        onChange={(e) => onChange(e.target.value)}
      />
    );
  }
  return (
    <Input
      type="password"
      className={className}
      value={value}
      placeholder={placeholder}
      spellCheck={spellCheck ?? false}
      autoComplete={autoComplete ?? "off"}
      onFocus={handleFocus}
      onChange={(e) => onChange(e.target.value)}
    />
  );
}
