/* 降级块：说清原因与下一步，不填充任何假数据。
   体检页与装配页共用同一块——降级的口径必须长一个样，不能各写一版。 */

export function Degrade({
  tone,
  tag,
  title,
  hints,
}: {
  tone: 'err' | 'warn' | 'skip'
  /** 左上角的 mono 标签：本机模式 / 离线预览 / OLD DAEMON / ERROR … */
  tag: string
  title: string
  hints: string[]
}) {
  const style =
    tone === 'err'
      ? 'border-err/40 bg-err-dim text-err'
      : tone === 'warn'
        ? 'border-warn/30 bg-warn-dim text-warn'
        : 'border-line bg-panel text-faint'
  return (
    <div className={`border px-3.5 py-2.5 ${style}`}>
      <p className="flex flex-wrap items-baseline gap-x-2.5">
        <span className="mono text-[9.5px] tracking-[0.14em]">{tag}</span>
        <span className="text-[12.5px]">{title}</span>
      </p>
      <ul className="mt-1.5 space-y-1">
        {hints.map((h) => (
          <li key={h} className="mono text-[10.5px] leading-relaxed text-muted">
            · {h}
          </li>
        ))}
      </ul>
    </div>
  )
}
