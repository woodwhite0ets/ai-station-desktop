import { ArrowRightLeft, RefreshCw, ShieldCheck } from 'lucide-react'
import type { Station } from '../lib/stations'
import type { FleetRow } from '../lib/useFleet'
import { PageHead, Panel } from '../components/Panel'
import { StatusDot, type DotState } from '../components/StatusDot'
import { formatUptime } from '../lib/format'
import { explainFailure } from '../api/failures'

const DOT: Record<FleetRow['status'], DotState> = {
  ok: 'ok',
  warn: 'warn',
  offline: 'fail',
  loading: 'skip',
}

export function FleetPage({
  rows,
  online,
  refreshing,
  activeId,
  onRefresh,
  onSwitch,
  onSelftest,
  onSelftestAll,
}: {
  rows: FleetRow[]
  online: number
  refreshing: boolean
  activeId: string | null
  onRefresh: () => void
  onSwitch: (station: Station) => void
  onSelftest: (id: string) => void
  onSelftestAll: () => void
}) {
  return (
    <div className="space-y-4">
      <PageHead
        index="02"
        kicker="FLEET"
        title="多工作站"
        lead="把书签里的每台工作站并发探一遍：一屏看到谁在线、谁有异常。切换后用驾驶舱看单台细节。"
        aside={
          <div className="crop relative flex items-center gap-5 border border-line-2 bg-panel/70 px-3.5 py-2.5">
            <div>
              <p className="meta text-[9.5px]">在线</p>
              <p className="mono text-[13px] text-ok">
                {online}/{rows.length}
              </p>
            </div>
            <button
              onClick={onRefresh}
              disabled={refreshing}
              className="cut flex items-center gap-1 border border-line-2 px-2.5 py-1 text-[12px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-50"
            >
              <RefreshCw size={11} className={refreshing ? 'animate-spin' : ''} /> 刷新
            </button>
            <button
              onClick={onSelftestAll}
              disabled={rows.length === 0}
              className="cut flex items-center gap-1 border border-line-2 px-2.5 py-1 text-[12px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-40"
              title="对每台工作站跑一次自检（可能要十几秒）"
            >
              <ShieldCheck size={11} /> 全部自检
            </button>
          </div>
        }
      />

      <Panel index="01" title="工作站清单" unit="STATIONS" bodyClassName="p-0">
        {rows.length === 0 ? (
          <div className="hatch px-4 py-10 text-center">
            <p className="text-[12.5px] text-muted">还没有保存任何工作站</p>
            <p className="meta mt-2">
              去「设置 → 多工作站」存一条，或在新机器上跑 bootstrap 后把地址填进向导
            </p>
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full">
              <thead>
                <tr className="border-b border-line">
                  <Th className="w-8 pl-4" />
                  <Th>工作站</Th>
                  <Th className="hidden sm:table-cell">主机 / 版本</Th>
                  <Th className="hidden md:table-cell">运行</Th>
                  <Th className="text-right">服务</Th>
                  <Th className="text-right">自检</Th>
                  <Th className="w-[120px] text-right">操作</Th>
                </tr>
              </thead>
              <tbody>
                {rows.map((row) => {
                  const act = row.station.id === activeId
                  const sum = row.overview?.summary
                  const svcBad = sum ? sum.servicesTotal - sum.servicesHealthy : 0
                  const selftestBad = sum ? sum.selftestTotal - sum.selftestPassed : 0
                  return (
                    <tr key={row.station.id} className="border-b border-line/60 last:border-0 hover:bg-panel-2/40">
                      <td className="py-2.5 pl-4">
                        <StatusDot state={DOT[row.status]} pulse={row.status === 'ok'} />
                      </td>
                      <td className="py-2.5">
                        <p className="flex items-center gap-1.5 text-[12.5px] text-ink">
                          {row.station.name}
                          {act ? (
                            <span className="mono border border-ok-line px-1 text-[9px] text-ok">当前</span>
                          ) : null}
                        </p>
                        <p className="mono truncate text-[10.5px] text-faint" title={row.station.baseUrl}>
                          {row.station.baseUrl || '同源 /api'}
                        </p>
                        {row.error ? (
                          <p
                            className="mono mt-0.5 truncate text-[10px] text-err"
                            title={row.error}
                          >
                            {explainFailure(new Error(row.error), { baseUrl: row.station.baseUrl }).title}
                          </p>
                        ) : null}
                      </td>
                      <td className="hidden py-2.5 sm:table-cell">
                        <span className="mono text-[11.5px] text-muted">
                          {row.health ? `${row.health.hostname} · v${row.health.version}` : '—'}
                        </span>
                      </td>
                      <td className="hidden py-2.5 md:table-cell">
                        <span className="mono text-[11px] text-faint">
                          {row.overview ? formatUptime(row.overview.uptimeSec) : '—'}
                        </span>
                      </td>
                      <td className="py-2.5 text-right">
                        <span className={`mono text-[11.5px] ${svcBad > 0 ? 'text-warn' : 'text-muted'}`}>
                          {sum ? `${sum.servicesHealthy}/${sum.servicesTotal}` : '—'}
                        </span>
                      </td>
                      <td className="py-2.5 text-right">
                        <span className={`mono text-[11.5px] ${selftestBad > 0 ? 'text-err' : 'text-muted'}`}>
                          {row.selftest
                            ? row.selftest.available === false
                              ? '不可用'
                              : `${row.selftest.passed} 过 / ${row.selftest.failed} 败`
                            : sum && sum.selftestTotal > 0
                              ? `${sum.selftestPassed}/${sum.selftestTotal}`
                              : '—'}
                        </span>
                      </td>
                      <td className="py-2.5 pr-4 text-right">
                        <div className="flex items-center justify-end gap-1">
                          <button
                            onClick={() => onSelftest(row.station.id)}
                            disabled={row.status === 'offline'}
                            className="cut border border-line-2 px-1.5 py-0.5 text-[11px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-30"
                            title="对这台跑一次自检"
                          >
                            <ShieldCheck size={10} />
                          </button>
                          <button
                            onClick={() => onSwitch(row.station)}
                            disabled={act || row.status === 'offline'}
                            className="cut flex items-center gap-1 border border-line-2 px-1.5 py-0.5 text-[11px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-30"
                            title={act ? '已是当前工作站' : '切换为当前'}
                          >
                            <ArrowRightLeft size={10} /> 切换
                          </button>
                        </div>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Panel>

      <p className="meta text-line-3">
        每 30 秒自动刷新；「全部自检」会对每台跑一次外部/内置自检（十秒级），只读、不改配置。
      </p>
    </div>
  )
}

function Th({ children, className = '' }: { children?: React.ReactNode; className?: string }) {
  return <th className={`meta px-2 py-2 text-left text-[9.5px] font-normal ${className}`}>{children}</th>
}
