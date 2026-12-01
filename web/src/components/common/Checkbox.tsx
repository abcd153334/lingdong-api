import { cn } from "@/lib/utils";

export interface CheckboxProps {
  /** 可视文本（可选，端点区里就是端点 key 的标签） */
  label?: string;
  /** 副文案（如 `POST /v1/images/generations`） */
  sublabel?: string;
  checked: boolean;
  onChange: (checked: boolean) => void;
  disabled?: boolean;
  className?: string;
  /** 无障碍名覆盖 */
  ariaLabel?: string;
  /** 测试锚点 */
  testId?: string;
}

/**
 * 单复选行（页面层统一控件：`check-ui-contracts.ps1` M7 禁止裸 `<input type=checkbox>`）。
 *
 * 端点编辑器与绑定面板共用：语义是「勾上 = 声明/绑定」，不是一个开关，
 * 所以不用 SwitchRow（那是实体启停的视觉语言）。
 */
export function Checkbox({
  label,
  sublabel,
  checked,
  onChange,
  disabled,
  className,
  ariaLabel,
  testId,
}: CheckboxProps) {
  return (
    <label className={cn("checkbox-row", className)}>
      <input
        type="checkbox"
        data-testid={testId}
        aria-label={ariaLabel ?? label}
        checked={checked}
        disabled={disabled}
        onChange={(e) => onChange(e.target.checked)}
      />
      {label ? (
        <span className="checkbox-row__text">
          <span className="checkbox-row__label">{label}</span>
          {sublabel ? <span className="checkbox-row__sub mono muted small">{sublabel}</span> : null}
        </span>
      ) : null}
    </label>
  );
}
