export type DotState = 'ok' | 'fail' | 'warn' | 'skip'

const STYLE: Record<DotState, { box: string; label: string }> = {
  ok: { box: 'bg-ok', label: '在线' },
  fail: { box: 'bg-err', label: '离线' },
  warn: { box: 'bg-warn', label: '降级' },
  skip: { box: 'bg-line-3', label: '未探活' },
}

/* 状态点：方形 6px（与木白官网 .wb-pulse 同一形状），在线时带方环外扩。 */
export function StatusDot({ state, pulse = false, title }: { state: DotState; pulse?: boolean; title?: string }) {
  const s = STYLE[state]
  return (
    <span
      className={`inline-block h-1.5 w-1.5 shrink-0 ${s.box} ${pulse && state === 'ok' ? 'pulse-dot' : ''}`}
      role="img"
      aria-label={title ?? s.label}
      title={title ?? s.label}
    />
  )
}
