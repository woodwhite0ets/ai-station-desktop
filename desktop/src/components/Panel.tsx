import type { ReactNode } from 'react'

/* 图纸面板：1px 线 + 左上/右下裁切角标 + 骑线编号。
   编号和单位是骨架信息，一律 mono；标题用 300 字重衬线。 */
export function Panel({
  index,
  title,
  unit,
  actions,
  children,
  className = '',
  bodyClassName = '',
}: {
  index?: string
  title: string
  unit?: string
  actions?: ReactNode
  children: ReactNode
  className?: string
  bodyClassName?: string
}) {
  return (
    <section className={`crop relative border border-line bg-panel ${className}`}>
      <header className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-2 border-b border-line px-4 py-2.5">
        <div className="flex items-baseline gap-3">
          {index ? <span className="meta text-line-3">{index}</span> : null}
          <h2 className="font-serif text-[15px] font-light tracking-[0.03em] text-ink">{title}</h2>
          {unit ? <span className="meta">{unit}</span> : null}
        </div>
        {actions ? <div className="flex items-center gap-2">{actions}</div> : null}
      </header>
      <div className={`px-4 py-4 ${bodyClassName}`}>{children}</div>
    </section>
  )
}

/* 页面标题块：kicker（mono 大写）+ 衬线大标题 + 一句导语 + 右侧遥测条。 */
export function PageHead({
  index,
  kicker,
  title,
  lead,
  aside,
}: {
  index: string
  kicker: string
  title: string
  lead: string
  aside?: ReactNode
}) {
  return (
    <header className="rise flex flex-wrap items-end justify-between gap-6 border-b border-line pb-5">
      <div className="min-w-0">
        <p className="meta mb-3 flex items-center gap-2 text-line-3">
          <span>{index}</span>
          <span className="h-px w-6 bg-line-2" />
          <span className="tracking-[0.22em] text-muted">{kicker}</span>
        </p>
        <h1 className="font-serif text-[26px] font-light leading-tight tracking-[0.01em] text-ink">
          {title}
        </h1>
        <p className="mt-2 max-w-[46em] font-serif text-[13.5px] font-light leading-relaxed text-muted">
          {lead}
        </p>
      </div>
      {aside ? <div className="shrink-0">{aside}</div> : null}
    </header>
  )
}
