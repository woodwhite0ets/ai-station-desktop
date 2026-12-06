import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { BootScreen } from './boot/BootScreen'
import { Sidebar, type PageKey } from './components/Sidebar'
import { useStation } from './lib/useStation'
import { useLinkHealth } from './lib/useLinkHealth'
import { loadStations, activeStationId, switchStation } from './lib/stations'
import { useFleet } from './lib/useFleet'
import { OverviewPage } from './pages/Overview'
import { HealthPage } from './pages/Health'
import { DoctorPage } from './pages/Doctor'
import { StackPage } from './pages/Stack'
import { SettingsPage } from './pages/Settings'
import { SetupWizard, clearSetupDone, isSetupNeeded } from './pages/Setup'
import { TitleBar } from './components/TitleBar'
import { isTauri, notify } from './lib/tauri'
import { hasNoUnit } from './lib/serviceState'

export default function App() {
  // 每次启动都放一遍开机动画；?noboot 供开发 / 截图时跳过。
  const [booted, setBooted] = useState(() => new URLSearchParams(location.search).has('noboot'))
  // 首次进入先走配置向导：别人拿到应用，三步就能连上，而不是先看到一屏 MOCK
  const [setupDone, setSetupDone] = useState(() => !isSetupNeeded())
  const [page, setPage] = useState<PageKey>('overview')
  const [runningSelftest, setRunningSelftest] = useState(false)
  // 服务清单有未保存修改时，离开设置页要先过一次确认（别静默丢）
  const [manifestDirty, setManifestDirty] = useState(false)
  const [pendingPage, setPendingPage] = useState<PageKey | null>(null)

  // 导航只有这一个入口：读最新值用 ref，托盘回调里的旧闭包也不会绕过守卫
  const pageRef = useRef(page)
  pageRef.current = page
  const manifestDirtyRef = useRef(manifestDirty)
  manifestDirtyRef.current = manifestDirty
  const navigate = useCallback((next: PageKey) => {
    if (next === pageRef.current) return
    if (pageRef.current === 'settings' && manifestDirtyRef.current) {
      setPendingPage(next)
      return
    }
    setPage(next)
  }, [])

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
        navigate('health')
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
    // 没有 systemd 单元的条目恒 active=false，不能算「服务未运行」。
    // 「有没有单元」只认 serviceState.hasNoUnit 这一处判定，别再就地写 kind === 'cmd'。
    const downServices = station.services.items
      .filter((it) => it.active === false && !hasNoUnit(it))
      .map((it) => it.id)
    const failed = station.selftest.failed
    const bad = downServices.length > 0 || failed > 0
    if (prevBad.current === false && bad) {
      void notify('工作站异常', `${downServices.length ? `服务未运行：${downServices.slice(0, 3).join('、')}` : ''}${failed ? ` 自检失败 ${failed} 项` : ''}`.trim())
    } else if (prevBad.current === true && !bad) {
      void notify('工作站恢复', '服务与自检均已恢复正常')
    }
    prevBad.current = bad
  }, [station.mode, station.services.items, station.selftest.failed])

  useEffect(() => {
    if (!pendingPage) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setPendingPage(null)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [pendingPage])

  const leaveSettings = () => {
    const next = pendingPage
    setPendingPage(null)
    setManifestDirty(false)
    if (next) setPage(next)
  }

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
        onNavigate={navigate}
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
              onClick={() => navigate('settings')}
            >
              连工作站 ›
            </button>
          </div>
        ) : null}

        {station.mode === 'mock' && station.error ? (
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-warn/30 bg-warn-dim px-6 py-2">
            <span className="mono text-[10px] tracking-[0.14em] text-warn">离线预览</span>
            <span className="text-[12px] text-muted">
              {station.failure?.title ?? '没连上 daemon'}（{station.error}）—— 界面用样例数据照常可用
            </span>
            <button
              className="mono ml-auto text-[11px] text-accent underline-offset-4 hover:underline"
              onClick={() => navigate('settings')}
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
              doctor={station.doctor.data?.summary ?? null}
              onSaveLinks={(next) => void station.saveLinks(next)}
              onOpenSettings={() => navigate('settings')}
              onOpenDoctor={() => navigate('doctor')}
              fleet={{
                rows: fleet.rows,
                online: fleet.online,
                refreshing: fleet.refreshing,
                activeId: activeStation,
                onRefresh: () => void fleet.refresh(),
                onSwitch: (st) => {
                  switchStation(st)
                  setActiveStation(st.id)
                  void station.refresh()
                },
                onSelftestAll: () => void fleet.runSelftest(),
              }}
            />
          ) : null}
          {page === 'health' ? (
            <HealthPage selftest={station.selftest} onRun={() => void runSelftest()} running={runningSelftest} />
          ) : null}
          {page === 'doctor' ? (
            <DoctorPage
              mode={station.mode}
              stationError={station.error}
              stationFailure={station.failure}
              doctor={station.doctor}
              onLoad={station.reloadDoctor}
              onRecheck={station.checkDoctor}
              actions={station.actions}
              onRunAction={station.runAction}
            />
          ) : null}
          {page === 'stack' ? (
            <StackPage
              mode={station.mode}
              stationError={station.error}
              stationFailure={station.failure}
            />
          ) : null}
          {page === 'settings' ? (
            <SettingsPage
              mode={station.mode}
              stationError={station.error}
              onSaved={() => {
                setStationList(loadStations())
                setActiveStation(activeStationId())
                void station.refresh()
              }}
              onManifestSaved={() => void station.refresh()}
              onManifestDirty={setManifestDirty}
              onRerunSetup={() => {
                clearSetupDone()
                setSetupDone(false)
              }}
            />
          ) : null}
        </div>
      </main>
      </div>

      {pendingPage ? (
        <div
          className="fixed inset-0 z-40 flex items-center justify-center bg-ground/70 p-6"
          role="dialog"
          aria-modal="true"
          aria-labelledby="unsaved-title"
          onClick={() => setPendingPage(null)}
        >
          <div
            className="crop relative w-full max-w-[420px] border border-line-2 bg-panel px-4 py-4"
            onClick={(e) => e.stopPropagation()}
          >
            <p className="meta text-[9.5px] tracking-[0.16em]">UNSAVED</p>
            <p id="unsaved-title" className="mt-2 font-serif text-[15px] font-light text-ink">
              有未保存的服务清单修改
            </p>
            <p className="mt-1.5 text-[12px] leading-relaxed text-muted">
              离开设置页会丢弃这些修改。要保留就先回「设置 → 服务清单」点保存。
            </p>
            <div className="mt-3 flex items-center gap-2 border-t border-line pt-3">
              <button
                className="cut bg-accent px-3 py-1 text-[12px] text-ground hover:bg-white"
                onClick={() => setPendingPage(null)}
              >
                留在这页
              </button>
              <button
                className="cut border border-err/50 px-3 py-1 text-[12px] text-err hover:bg-err-dim"
                onClick={leaveSettings}
              >
                离开并丢弃
              </button>
              <span className="meta ml-auto">Esc 取消</span>
            </div>
          </div>
        </div>
      ) : null}
    </div>
  )
}
