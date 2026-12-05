import { useMemo, useState } from 'react'
import { BootScreen } from './boot/BootScreen'
import { Sidebar, type PageKey } from './components/Sidebar'
import { useStation } from './lib/useStation'
import { useLinkHealth } from './lib/useLinkHealth'
import { OverviewPage } from './pages/Overview'
import { NetworkPage } from './pages/Network'
import { ProjectsPage } from './pages/Projects'
import { HealthPage } from './pages/Health'
import { SettingsPage } from './pages/Settings'

export default function App() {
  // 每次启动都放一遍开机动画；?noboot 供开发 / 截图时跳过。
  const [booted, setBooted] = useState(() => new URLSearchParams(location.search).has('noboot'))
  const [page, setPage] = useState<PageKey>('overview')
  const [runningSelftest, setRunningSelftest] = useState(false)

  const station = useStation()
  const items = useMemo(() => station.links.groups.flatMap((g) => g.items), [station.links])
  const probes = useLinkHealth(items, station.mode === 'live' && booted)

  const runSelftest = async () => {
    setRunningSelftest(true)
    try {
      await station.runSelftest()
    } finally {
      setRunningSelftest(false)
    }
  }

  if (!booted) return <BootScreen onDone={() => setBooted(true)} />

  return (
    <div className="flex h-full min-h-0">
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
          {page === 'network' ? <NetworkPage wireguard={station.wireguard} /> : null}
          {page === 'projects' ? <ProjectsPage /> : null}
          {page === 'health' ? (
            <HealthPage selftest={station.selftest} onRun={() => void runSelftest()} running={runningSelftest} />
          ) : null}
          {page === 'settings' ? <SettingsPage onSaved={() => void station.refresh()} /> : null}
        </div>
      </main>
    </div>
  )
}
