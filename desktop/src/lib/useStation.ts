import { useCallback, useEffect, useRef, useState } from 'react'
import { StationClient, loadSettings, type Settings } from '../api/client'
import { mockHealth, mockLinks, mockOverview, mockSelftest, mockServices, mockWireguard } from '../api/mock'
import type {
  Health,
  ToolsResponse,
  LinksFile,
  Overview,
  SelftestResult,
  ServicesResponse,
  WireguardStatus,
} from '../api/types'

export type StationMode = 'live' | 'mock' | 'local'

export type StationState = {
  mode: StationMode
  health: Health
  overview: Overview
  services: ServicesResponse
  wireguard: WireguardStatus
  selftest: SelftestResult
  tools: ToolsResponse
  links: LinksFile
  error: string | null
  loading: boolean
  lastSync: number | null
  settings: Settings
}

const LINKS_LOCAL_KEY = 'ai-station.links'

function readLocalLinks(): LinksFile {
  try {
    const raw = localStorage.getItem(LINKS_LOCAL_KEY)
    if (raw) return JSON.parse(raw) as LinksFile
  } catch {
    /* 损坏的本地配置按样例处理，不阻塞界面 */
  }
  return mockLinks
}

function writeLocalLinks(file: LinksFile) {
  localStorage.setItem(LINKS_LOCAL_KEY, JSON.stringify(file))
}

const emptyLinks: LinksFile = { groups: [{ id: 'local', title: '本机入口', items: [] }] }

const initial: StationState = {
  mode: 'mock',
  health: mockHealth,
  overview: mockOverview,
  services: mockServices,
  wireguard: mockWireguard,
  selftest: mockSelftest,
  tools: { items: [], available: false },
  links: mockLinks,
  error: null,
  loading: true,
  lastSync: null,
  settings: loadSettings(),
}

/* 站点数据源：优先连 daemon；连不上就整站落到离线 Mock，界面照常可用。
   这个「连不上就降级」是刻意的：预览、演示、daemon 未启动时不出现白屏。 */
export function useStation() {
  const [state, setState] = useState<StationState>(initial)
  const inFlight = useRef(false)

  const refresh = useCallback(async () => {
    if (inFlight.current) return
    const settings = loadSettings()
    // 本机模式：只当启动台，不发任何请求，也不显示样例指标（避免假数据）
    if (settings.localOnly) {
      setState((s) => ({
        ...s,
        settings,
        mode: 'local',
        error: null,
        loading: false,
        lastSync: Date.now(),
        services: { items: [] },
        links: s.mode === 'local' ? s.links : (readLocalLinks() ?? emptyLinks),
      }))
      return
    }
    if (settings.forceMock) {
      setState((s) => ({ ...s, settings, mode: 'mock', loading: false, error: null, lastSync: Date.now() }))
      return
    }
    inFlight.current = true
    const client = new StationClient(settings)
    try {
      // 自检首次会真的跑一遍（十几秒）。它绝不能挡住主界面：
      // 先拿核心数据进 LIVE，再异步把自检结果回填（真实踩过的坑：等自检会把整站拖在 Mock 十几秒）。
      const selftestPromise = client.selftest().catch(() => null)
      const [health, overview, services, wireguard, links] = await Promise.all([
        client.health(),
        client.overview(),
        client.services(),
        client.wireguard(),
        client.links(),
      ])
      setState((s) => ({
        ...s,
        mode: 'live',
        health,
        overview,
        services,
        wireguard,
        links,
        error: null,
        loading: false,
        lastSync: Date.now(),
        settings,
      }))
      void client
        .tools()
        .then((tools) => setState((s) => (s.mode === 'live' ? { ...s, tools } : s)))
        .catch(() => {
          /* 工具扫描失败不影响主界面 */
        })
      void selftestPromise.then((selftest) => {
        if (!selftest) return
        setState((s) => (s.mode === 'live' ? { ...s, selftest } : s))
      })
    } catch (err) {
      setState((s) => ({
        ...s,
        settings,
        mode: 'mock',
        error: err instanceof Error ? err.message : '未知错误',
        loading: false,
        lastSync: Date.now(),
        links: s.mode === 'live' ? mockLinks : readLocalLinks(),
      }))
    } finally {
      inFlight.current = false
    }
  }, [])

  useEffect(() => {
    void refresh()
    const timer = window.setInterval(() => void refresh(), 15000)
    return () => window.clearInterval(timer)
  }, [refresh])

  const runSelftest = useCallback(async () => {
    if (loadSettings().forceMock) return
    setState((s) => ({ ...s, selftest: { ...s.selftest, available: true, reason: undefined } }))
    try {
      const result = await new StationClient(loadSettings()).runSelftest()
      setState((s) => ({ ...s, selftest: result }))
    } catch (err) {
      setState((s) => ({
        ...s,
        selftest: {
          ...s.selftest,
          available: false,
          reason: err instanceof Error ? err.message : '执行失败',
        },
      }))
    }
  }, [])

  const saveLinks = useCallback(async (next: LinksFile) => {
    // 先落本地，保证离线预览下增删改不丢；连上 daemon 时再原子写回服务端。
    writeLocalLinks(next)
    setState((s) => ({ ...s, links: next }))
    if (loadSettings().forceMock || state.mode !== 'live') return
    try {
      const saved = await new StationClient(loadSettings()).putLinks(next)
      setState((s) => ({ ...s, links: saved, error: null }))
    } catch (err) {
      setState((s) => ({ ...s, error: err instanceof Error ? err.message : '保存失败' }))
    }
  }, [state.mode])

  return { ...state, refresh, runSelftest, saveLinks }
}
