import { useState } from 'react'
import { ChevronDown, RefreshCw, ShieldCheck } from 'lucide-react'
import type { Station } from '../lib/stations'
import type { FleetRow } from '../lib/useFleet'
import { StatusDot, type DotState } from '../components/StatusDot'
import { formatUptime } from '../lib/format'

/* 多站条：只在总览顶部占一行。
   默认只显示「哪几台、谁在线、当前是哪台」；要看细节再展开，不占页面主视觉。 */

const DOT: Record<FleetRow['status'], DotState> = {
  ok: 'ok',
  warn: 'warn',
  offline: 'fail',
  loading: 'skip',
}

export function FleetStrip({
  rows,
  online,
  refreshing,
  activeId,
  onRefresh,
  onSwitch,
  onSelftestAll,
}: {
  rows: FleetRow[]
  online: number
  refreshing: boolean
  activeId: string | null
  onRefresh: () => void
  onSwitch: (station: Station) => void
  onSelftestAll: () => void
}) {
  const [open, setOpen] = useState(false)

  if (rows.length === 0) return null

  return (
    <section className="border border-line bg-panel/60">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-3 py-2">
        <span className="meta shrink-0">
          工作站 {online}/{rows.length} 在线
        </span>
        <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
          {rows.map((row) => {
            const act = row.station.id === activeId
            const sum = row.overview?.summary
            return (
              <button
                key={row.station.id}
                onClick={() => !act && onSwitch(row.station)}
                title={row.error ?? row.station.baseUrl}
                className={`flex items-center gap-1.5 border px-2 py-0.5 text-[11.5px] transition-colors ${
                  act
                    ? 'border-ok-line bg-ok-dim/50 text-ink'
                    : 'border-line text-muted hover:border-line-3 hover:text-ink'
                }`}
              >
                <StatusDot state={DOT[row.status]} pulse={row.status === 'ok' && act} />
                <span className="max-w-[9rem] truncate">{row.station.name}</span>
                <span className="mono text-[10px] text-line-3">
                  {row.status === 'offline' ? '离线' : sum ? `${sum.servicesHealthy}/${sum.servicesTotal}` : '…'}
                </span>
              </button>
            )
          })}
        </div>
        <div className="flex items-center gap-1.5">
          <button
            onClick={onRefresh}
            disabled={refreshing}
            title="刷新全部工作站"
            className="text-faint hover:text-ink disabled:opacity-40"
          >
            <RefreshCw size={11} className={refreshing ? 'animate-spin' : ''} />
          </button>
          {rows.length > 1 ? (
            <button
              onClick={onSelftestAll}
              title="对每台跑一次自检"
              className="flex items-center gap-1 text-[11px] text-faint hover:text-ink"
            >
              <ShieldCheck size={11} /> 全部自检
            </button>
          ) : null}
          <button
            onClick={() => setOpen((v) => !v)}
            title="展开明细"
            className="flex items-center gap-0.5 text-[11px] text-faint hover:text-ink"
          >
            <ChevronDown size={12} className={open ? 'rotate-180 transition-transform' : 'transition-transform'} />
          </button>
        </div>
      </div>

      {open ? (
        <div className="overflow-x-auto border-t border-line">
          <table className="w-full">
            <tbody>
              {rows.map((row) => {
                const sum = row.overview?.summary
                const bad = sum ? sum.servicesTotal - sum.servicesHealthy : 0
                return (
                  <tr key={row.station.id} className="border-b border-line/50 last:border-0">
                    <td className="py-1.5 pl-3">
                      <StatusDot state={DOT[row.status]} />
                    </td>
                    <td className="py-1.5 text-[12px] text-ink">{row.station.name}</td>
                    <td className="mono py-1.5 text-[10.5px] text-faint">{row.station.baseUrl || '同源 /api'}</td>
                    <td className="mono py-1.5 text-[10.5px] text-muted">
                      {row.health ? `${row.health.hostname} · v${row.health.version}` : '—'}
                    </td>
                    <td className="mono py-1.5 text-[10.5px] text-faint">
                      {row.overview ? formatUptime(row.overview.uptimeSec) : '—'}
                    </td>
                    <td className="mono py-1.5 pr-3 text-right text-[11px]">
                      <span className={bad > 0 ? 'text-warn' : 'text-muted'}>
                        {sum ? `${sum.servicesHealthy}/${sum.servicesTotal}` : '—'}
                      </span>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      ) : null}
    </section>
  )
}
