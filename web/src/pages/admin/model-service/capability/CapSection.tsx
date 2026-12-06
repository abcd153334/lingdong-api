import type { ReactNode } from 'react'

import { Icon, type IconName } from '@/components/common/Icon'

/** 能力表单分区：发丝分隔线 + 图标标题 + 右侧动作。 */
export function CapSection({
  icon,
  title,
  action,
  children,
}: {
  icon?: IconName
  title: string
  /** 分区级动作（如「按预设填充」「添加组合」） */
  action?: ReactNode
  children: ReactNode
}) {
  return (
    <section className="cap-sec">
      <div className="cap-sec__head">
        <h4 className="cap-sec__title">
          {icon ? <Icon name={icon} size={14} /> : null}
          <span>{title}</span>
        </h4>
        {action ? <div className="cap-sec__act">{action}</div> : null}
      </div>
      <div className="cap-sec__body">{children}</div>
    </section>
  )
}
