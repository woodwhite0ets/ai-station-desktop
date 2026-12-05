/* ============================================================
   水位表：48 段放射刻度（不是柔光圆环）
   ------------------------------------------------------------
   木白官网零圆角、无阴影，仪表就用「刻度 + 1px 线」表达：
   已用段是银灰实心，未用段是 12% 白，中心是大号 mono 数字。
   ============================================================ */

const TICKS = 48

export function MetricRing({
  label,
  value,
  detail,
  size = 128,
  tone = 'accent',
}: {
  label: string
  value: number
  detail?: string
  size?: number
  tone?: 'accent' | 'warn' | 'err'
}) {
  const clamped = Math.max(0, Math.min(100, Number.isFinite(value) ? value : 0))
  const filled = Math.round((clamped / 100) * TICKS)
  const stroke = tone === 'err' ? '#e08a76' : tone === 'warn' ? '#d8b36a' : '#a9bcc3'

  return (
    <div className="flex flex-col items-center gap-2">
      <div className="relative" style={{ width: size, height: size }}>
        <svg viewBox="0 0 120 120" width={size} height={size} aria-hidden="true">
          {Array.from({ length: TICKS }, (_, i) => {
            const a = (i / TICKS) * Math.PI * 2 - Math.PI / 2
            const outer = 56
            const inner = i < filled ? 46 : 50
            return (
              <line
                key={i}
                x1={60 + Math.cos(a) * inner}
                y1={60 + Math.sin(a) * inner}
                x2={60 + Math.cos(a) * outer}
                y2={60 + Math.sin(a) * outer}
                stroke={i < filled ? stroke : 'rgba(255,255,255,0.12)'}
                strokeWidth={i < filled ? 2 : 1}
              />
            )
          })}
        </svg>
        <div className="absolute inset-0 flex flex-col items-center justify-center">
          <span className="mono text-[22px] leading-none text-ink">{clamped.toFixed(1)}</span>
          <span className="meta mt-1 text-[9.5px] tracking-[0.16em]">%</span>
        </div>
      </div>
      <p className="mono text-[11px] tracking-[0.1em] text-muted">{label}</p>
      {detail ? <p className="meta text-center text-[10px]">{detail}</p> : null}
    </div>
  )
}

/* 读数条：一条 1px 底线 + 生长实心段，用于端口/配额这类线性指标。 */
export function ReadoutBar({ value, label, right }: { value: number; label: string; right?: string }) {
  const pct = Math.max(0, Math.min(100, value))
  return (
    <div className="w-full">
      <div className="mb-1.5 flex items-baseline justify-between gap-3">
        <span className="meta">{label}</span>
        <span className="mono text-[11px] text-muted">{right ?? `${pct.toFixed(0)}%`}</span>
      </div>
      <div className="h-[3px] w-full bg-line">
        <div
          className="h-full origin-left bg-accent/80"
          style={{ width: `${pct}%`, animation: 'bar-grow .7s cubic-bezier(.22,.61,.36,1) both', ['--v' as string]: 1 }}
        />
      </div>
    </div>
  )
}
