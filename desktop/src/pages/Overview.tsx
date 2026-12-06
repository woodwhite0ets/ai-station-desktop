import { useState } from 'react'
import { Activity, ArrowUpRight } from 'lucide-react'
import type { ServiceItem } from '../api/types'
import { ServiceDrawer } from '../components/ServiceDrawer'
import { FleetStrip } from '../components/FleetStrip'
import { ToolPanel } from '../components/ToolPanel'
import type { Station } from '../lib/stations'
import type { FleetRow } from '../lib/useFleet'
import type { DoctorSummary, LinksFile, Overview as OverviewData, ServicesResponse } from '../api/types'
import type { LinkProbe } from '../lib/useLinkHealth'
import { MetricRing, ReadoutBar } from '../components/MetricRing'
import { PageHead, Panel } from '../components/Panel'
import { QuickLinks } from '../components/QuickLinks'
import { StatusDot } from '../components/StatusDot'
import { hasNoUnit, itemHealth, unitColumnText } from '../lib/serviceState'
import { formatBytes, formatUptime } from '../lib/format'
import { stationHost } from '../api/client'

export function OverviewPage({
  overview,
  services,
  links,
  mode,
  probes,
  onSaveLinks,
  onOpenSettings,
  onOpenDoctor,
  doctor,
  fleet,
}: {
  overview: OverviewData
  services: ServicesResponse
  links: LinksFile
  mode: 'live' | 'mock' | 'local'
  probes: Record<string, LinkProbe>
  onSaveLinks: (next: LinksFile) => void
  /** 空态里「去设置 → 服务清单」的跳转 */
  onOpenSettings: () => void
  /** 体检横幅里「去体检」的跳转 */
  onOpenDoctor: () => void
  /** 体检摘要：只有真拿到结果才给（不就绪时才在顶部露一条横幅） */
  doctor: DoctorSummary | null
  fleet: {
    rows: FleetRow[]
    online: number
    refreshing: boolean
    activeId: string | null
    onRefresh: () => void
    onSwitch: (station: Station) => void
    onSelftestAll: () => void
  }
}) {
  const [opened, setOpened] = useState<ServiceItem | null>(null)
  const { cpu, memory, disks, summary } = overview
  const primaryDisk = disks[0]
  // 「没有单元的东西不参与单元健康判定」：cmd 恒 active=false，不能拿它当故障
  const unitItems = services.items.filter((it) => !hasNoUnit(it))
  const healthy = unitItems.filter((it) => it.active && it.probeOk).length
  const unitlessCount = services.items.length - unitItems.length

  return (
    <div className="space-y-4">
      <PageHead
        index="01"
        kicker="OVERVIEW"
        title="工作站驾驶舱"
        lead="一眼看到三件事：常用入口能不能打开、硬件还有多少余量、核心服务是不是都在跑。"
        aside={
          <div className="crop relative grid grid-cols-2 gap-x-6 gap-y-1.5 border border-line-2 bg-panel/70 px-3.5 py-2.5 backdrop-blur">
            <Stat k="服务" v={`${summary.servicesHealthy}/${summary.servicesTotal}`} />
            <Stat k="自检" v={`${summary.selftestPassed}/${summary.selftestTotal}`} />
            <Stat k="在线" v={formatUptime(overview.uptimeSec)} />
            <Stat k="主机" v={overview.hostname} />
          </div>
        }
      />

      {/* 体检不就绪时才出现：就绪或没结果都不占地方 */}
      {mode === 'live' && doctor && !doctor.ready ? (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border border-warn/30 bg-warn-dim px-3.5 py-2">
          <StatusDot state={doctor.fail > 0 ? 'fail' : 'warn'} />
          <span className="text-[12px] text-ink">这台工作站还有 {doctor.fail + doctor.warn} 项要处理</span>
          <span className="mono text-[10px] text-faint">
            ok {doctor.ok} · warn {doctor.warn} · fail {doctor.fail} · skip {doctor.skip}
          </span>
          <button
            className="mono ml-auto text-[11px] text-accent underline-offset-4 hover:underline"
            onClick={onOpenDoctor}
          >
            去体检 ›
          </button>
        </div>
      ) : null}

      {mode === 'local' ? (
        <div className="crop relative border border-line bg-panel px-4 py-6 text-center">
          <p className="font-serif text-[13.5px] font-light text-ink">本机模式：只有启动台</p>
          <p className="meta mt-2 leading-relaxed">
            硬件水位、服务矩阵、自检都需要一台 Linux 工作站——没有就不显示，也不拿样例数据充数。
            <br />
            想接工作站：设置里填地址，或按 docs/BOOTSTRAP.md 一条命令把某台 Linux 变成工作站。
          </p>
        </div>
      ) : null}

      <FleetStrip
        rows={fleet.rows}
        online={fleet.online}
        refreshing={fleet.refreshing}
        activeId={fleet.activeId}
        onRefresh={fleet.onRefresh}
        onSwitch={fleet.onSwitch}
        onSelftestAll={fleet.onSelftestAll}
      />

      <QuickLinks
        links={links}
        mode={mode}
        probes={probes}
        canOpen
        onSave={onSaveLinks}
        services={services.items}
        stationHost={stationHost()}
      />

      {mode !== 'local' ? (
      <div className="grid grid-cols-1 gap-4 xl:grid-cols-[1.15fr_1fr]">
        <Panel index="02" title="硬件水位" unit="HARDWARE" bodyClassName="py-5">
          <div className="flex flex-wrap items-start justify-around gap-6">
            <MetricRing
              label="CPU"
              value={cpu.usagePct}
              detail={`${cpu.cores} 核 · load ${cpu.load1.toFixed(2)}`}
              tone={cpu.usagePct > 85 ? 'warn' : 'accent'}
            />
            <MetricRing
              label="内存"
              value={memory.usedPct}
              detail={`${formatBytes(memory.usedBytes)} / ${formatBytes(memory.totalBytes)}`}
              tone={memory.usedPct > 85 ? 'warn' : 'accent'}
            />
            {primaryDisk ? (
              <MetricRing
                label={`磁盘 ${primaryDisk.mount}`}
                value={primaryDisk.usedPct}
                detail={`${formatBytes(primaryDisk.usedBytes)} / ${formatBytes(primaryDisk.totalBytes)}`}
                tone={primaryDisk.usedPct > 90 ? 'err' : primaryDisk.usedPct > 75 ? 'warn' : 'accent'}
              />
            ) : null}
          </div>

          <div className="mt-6 space-y-3 border-t border-line pt-4">
            <p className="meta flex items-center gap-1.5">
              <Activity size={11} /> {cpu.model}
            </p>
            {disks.map((d) => (
              <ReadoutBar
                key={d.mount}
                label={`${d.mount} 已用`}
                value={d.usedPct}
                right={`${d.usedPct.toFixed(1)}% · ${formatBytes(d.usedBytes)}`}
              />
            ))}
          </div>
        </Panel>

        <Panel
          index="03"
          title="核心服务矩阵"
          unit="SERVICES"
          actions={
            <span className="meta flex items-center gap-2">
              <span>
                {unitItems.length ? `${healthy}/${unitItems.length} 健康` : '— 健康'}
              </span>
              {unitlessCount ? <span className="text-line-3">{unitlessCount} 条无单元</span> : null}
            </span>
          }
          bodyClassName="p-0"
        >
          {services.available === false && services.reason ? (
            <p className="border-b border-warn/30 bg-warn-dim px-4 py-2 text-[11.5px] leading-relaxed text-warn">
              {services.reason}
            </p>
          ) : null}
          <div className="max-h-[330px] overflow-y-auto">
            <table className="w-full">
              <thead className="sticky top-0 bg-panel">
                <tr className="border-b border-line">
                  <Th className="w-8" />
                  <Th>服务</Th>
                  <Th className="w-20">端口</Th>
                  <Th className="w-24">探针</Th>
                  <Th className="w-24 text-right">单元</Th>
                </tr>
              </thead>
              <tbody>
                {services.items.map((it) => {
                  const health = itemHealth(it)
                  const probe = it.probe
                  const unitless = hasNoUnit(it)
                  const unitCol = unitColumnText(it)
                  return (
                    <tr
                      key={it.id}
                      onClick={() => setOpened(it)}
                      className="cursor-pointer border-b border-line/60 last:border-0 hover:bg-panel-2/50"
                      title="查看日志 / 重启"
                    >
                      <td className="py-2 pl-4">
                        <StatusDot state={health.state} pulse={health.state === 'ok'} title={health.title} />
                      </td>
                      <td className="py-2">
                        <p className="mono flex items-center gap-1.5 text-[12px] text-ink">
                          {it.id}
                          {it.source === 'discovered' ? (
                            <span className="mono border border-line px-1 text-[9px] text-line-3">发现</span>
                          ) : null}
                        </p>
                        <p className="text-[11px] leading-snug text-faint">{it.desc}</p>
                      </td>
                      <td className="py-2">
                        <span className="mono text-[11px] text-muted">
                          {it.ports.length ? it.ports.join(' · ') : '—'}
                        </span>
                      </td>
                      <td className="py-2">
                        {probe ? (
                          <span
                            className="flex items-center gap-1.5"
                            title={
                              probe.ok
                                ? `${probe.type} 探针通过 · ${probe.ms}ms`
                                : probe.error || `${probe.type} 探针失败`
                            }
                          >
                            <StatusDot state={probe.ok ? 'ok' : unitless ? 'warn' : 'fail'} />
                            <span
                              className={`mono text-[10.5px] ${
                                probe.ok ? 'text-muted' : unitless ? 'text-warn' : 'text-err'
                              }`}
                            >
                              {probe.ok ? `${probe.ms}ms` : '失败'}
                            </span>
                          </span>
                        ) : (
                          <span className="mono text-[10px] text-line-3">—</span>
                        )}
                      </td>
                      <td className="py-2 pr-4 text-right">
                        <span
                          className={`mono block max-w-[132px] truncate text-[10px] text-line-3 ${
                            unitless ? '' : 'uppercase'
                          }`}
                          title={unitCol.title}
                        >
                          {unitCol.text}
                        </span>
                      </td>
                    </tr>
                  )
                })}
                {services.items.length === 0 ? (
                  <tr>
                    <td colSpan={5} className="hatch px-4 py-8 text-center">
                      <p className="text-[12px] text-muted">
                        服务清单为空：
                        <button
                          className="text-accent underline-offset-4 hover:underline"
                          onClick={onOpenSettings}
                        >
                          在设置 → 服务清单里添加
                        </button>
                      </p>
                      <p className="meta mt-1.5">
                        也可以在 daemon 的 config.json 里设置 servicesPath（指向服务清单 JSON）
                      </p>
                    </td>
                  </tr>
                ) : null}
              </tbody>
            </table>
          </div>
        </Panel>
      </div>
      ) : null}

      {opened ? <ServiceDrawer item={opened} onClose={() => setOpened(null)} /> : null}

      <ToolPanel stations={fleet.rows.map((r) => r.station)} activeStationId={fleet.activeId} />

      <p className="meta flex items-center gap-1.5 text-line-3">
        <ArrowUpRight size={11} />
        {mode === 'live' ? '数据来自本机 daemon，每 15 秒刷新一次' : '离线预览：数字为样例值，连接 daemon 后替换为真实读数'}
      </p>
    </div>
  )
}

function Stat({ k, v }: { k: string; v: string }) {
  return (
    <div className="min-w-0">
      <p className="meta text-[9.5px]">{k}</p>
      <p className="mono truncate text-[12px] text-ink" title={v}>
        {v}
      </p>
    </div>
  )
}

function Th({ children, className = '' }: { children?: React.ReactNode; className?: string }) {
  return (
    <th className={`meta px-0 py-1.5 text-left text-[9.5px] font-normal ${className}`}>{children}</th>
  )
}
