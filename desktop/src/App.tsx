import { useEffect, useMemo, useRef, useState } from 'react'
import { BootScreen } from './boot/BootScreen'
import { Sidebar, type PageKey } from './components/Sidebar'
import { useStation } from './lib/useStation'
import { useLinkHealth } from './lib/useLinkHealth'
import { loadStations, activeStationId, switchStation } from './lib/stations'
import { useFleet } from './lib/useFleet'
import { OverviewPage } from './pages/Overview'
import { FleetPage } from './pages/Fleet'
import { NetworkPage } from './pages/Network'
import { ProjectsPage } from './pages/Projects'
import { HealthPage } from './pages/Health'
import { SettingsPage } from './pages/Settings'
import { SetupWizard, clearSetupDone, isSetupNeeded } from './pages/Setup'
import { TitleBar } from './components/TitleBar'
import { isTauri, notify } from './lib/tauri'

export default function App() {
  // 每次启动都放一遍开机动画；?noboot 供开发 / 截图时跳过。
  const [booted, setBooted] = useState(() => new URLSearchParams(location.search).has('noboot'))
  // 首次进入先走配置向导：别人拿到应用，三步就能连上，而不是先看到一屏 MOCK
  const [setupDone, setSetupDone] = useState(() => !isSetupNeeded())
  const [page, setPage] = useState<PageKey>('overview')
  const [runningSelftest, setRunningSelftest] = useState(false)

  const station = useStation()
  // 多站聚合：书签列表变了（新增/删除/切换）就重建
  const [stationList, setStationList] = useState(() => loadStations())
  const [activeStation, setActiveStation] = useState<string | null>(() => activeStationId())
  const fleet = useFleet(stationList)
  const items = useMemo(() => station.links.groups.flatMap((g) => g.items), [station.links])
  const probes = useLinkHealth(items, station.mode === 'live' && booted)

  // 托盘菜单「立即自检」→ 前端接到事件后跑一次并跳到自检页
  useEffect(() => {
    if (!isTauri) return
    let off: (() => void) | undefined
    void import('@tauri-apps/api/event').then(({ listen }) =>
      listen('run-selftest', () => {
        setPage('health')
        void runSelftest()
      }).then((unlisten) => {
        off = unlisten
      }),
    )
    return () => off?.()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [])

  // 工作站从正常转为异常（或恢复）时弹一次系统通知；其余情况不打扰
  const prevBad = useRef<boolean | null>(null)
  useEffect(() => {
    if (station.mode !== 'live') return
    const downServices = station.services.items.filter((it) => it.active === false).map((it) => it.id)
    const failed = station.selftest.failed
    const bad = downServices.length > 0 || failed > 0
    if (prevBad.current === false && bad) {
      void notify('工作站异常', `${downServices.length ? `服务未运行：${downServices.slice(0, 3).join('、')}` : ''}${failed ? ` 自检失败 ${failed} 项` : ''}`.trim())
    } else if (prevBad.current === true && !bad) {
      void notify('工作站恢复', '服务与自检均已恢复正常')
    }
    prevBad.current = bad
  }, [station.mode, station.services.items, station.selftest.failed])

  const runSelftest = async () => {
    setRunningSelftest(true)
    try {
      await station.runSelftest()
    } finally {
      setRunningSelftest(false)
    }
  }

  if (!booted) return <BootScreen onDone={() => setBooted(true)} />

  if (!setupDone) {
    return (
      <SetupWizard
        onFinish={() => {
          setSetupDone(true)
          void station.refresh()
        }}
      />
    )
  }

  return (
    <div className="flex h-full min-h-0 flex-col">
      <TitleBar />
      <div className="flex min-h-0 flex-1">
      <Sidebar
        page={page}
        onNavigate={setPage}
        mode={station.mode}
        hostname={station.overview.hostname}
        uptimeSec={station.overview.uptimeSec}
        version={station.health.version}
        lastSync={station.lastSync}
        loading={station.loading}
        onRefresh={() => void station.refresh()}
      />

      <main className="grid-bg min-w-0 flex-1 overflow-y-auto">
        {station.mode === 'local' ? (
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line bg-panel/60 px-6 py-2">
            <span className="mono text-[10px] tracking-[0.14em] text-faint">本机模式</span>
            <span className="text-[12px] text-muted">
              只当启动台用：不连工作站，所以没有硬件水位与服务矩阵（也不给你看假数据）
            </span>
            <button
              className="mono ml-auto text-[11px] text-accent underline-offset-4 hover:underline"
              onClick={() => setPage('settings')}
            >
              连工作站 ›
            </button>
          </div>
        ) : null}

        {station.mode === 'mock' && station.error ? (
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-warn/30 bg-warn-dim px-6 py-2">
            <span className="mono text-[10px] tracking-[0.14em] text-warn">离线预览</span>
            <span className="text-[12px] text-muted">
              没连上 daemon（{station.error}）—— 界面用样例数据照常可用
            </span>
            <button
              className="mono ml-auto text-[11px] text-accent underline-offset-4 hover:underline"
              onClick={() => setPage('settings')}
            >
              去设置 ›
            </button>
          </div>
        ) : null}

        <div key={page} className="rise mx-auto max-w-[1180px] px-6 py-6">
          {page === 'overview' ? (
            <OverviewPage
              overview={station.overview}
              services={station.services}
              links={station.links}
              mode={station.mode}
              probes={probes}
              onSaveLinks={(next) => void station.saveLinks(next)}
            />
          ) : null}
          {page === 'fleet' ? (
            <FleetPage
              rows={fleet.rows}
              online={fleet.online}
              refreshing={fleet.refreshing}
              activeId={activeStation}
              onRefresh={() => void fleet.refresh()}
              onSwitch={(st) => {
                switchStation(st)
                setActiveStation(st.id)
                void station.refresh()
                setPage('overview')
              }}
              onSelftest={(id) => void fleet.runSelftest(id)}
              onSelftestAll={() => void fleet.runSelftest()}
            />
          ) : null}
          {page === 'network' ? <NetworkPage wireguard={station.wireguard} /> : null}
          {page === 'projects' ? <ProjectsPage /> : null}
          {page === 'health' ? (
            <HealthPage selftest={station.selftest} onRun={() => void runSelftest()} running={runningSelftest} />
          ) : null}
          {page === 'settings' ? (
            <SettingsPage
              onSaved={() => {
                setStationList(loadStations())
                setActiveStation(activeStationId())
                void station.refresh()
              }}
              onRerunSetup={() => {
                clearSetupDone()
                setSetupDone(false)
              }}
            />
          ) : null}
        </div>
      </main>
      </div>
    </div>
  )
}
