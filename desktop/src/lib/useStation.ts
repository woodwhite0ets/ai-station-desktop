import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError, StationClient, loadSettings, type Settings } from '../api/client'
import { explainActionFailure, type ActionFailure } from '../api/actionErrors'
import { explainFailure, type FailureKind } from '../api/failures'
import { mockHealth, mockLinks, mockOverview, mockSelftest, mockServices, mockWireguard } from '../api/mock'
import type {
  ActionRunResult,
  ActionVerify,
  ActionsResponse,
  DoctorResponse,
  DoctorStatus,
  Health,
  LinksFile,
  Overview,
  SelftestResult,
  ServicesResponse,
  WireguardStatus,
} from '../api/types'

export type StationMode = 'live' | 'mock' | 'local'

/** 体检拿不到结果的原因。old-daemon = 接口 404（旧版本），不是「加载失败」 */
export type DoctorFailure = {
  kind: FailureKind | 'old-daemon'
  title: string
  hints: string[]
  /** 原始错误文案：排查时有用，界面小字显示 */
  message: string
}

export type DoctorState = {
  data: DoctorResponse | null
  loading: boolean
  failure: DoctorFailure | null
  /** 冷却期内重复点击的说明，下一次真正请求后清空 */
  notice: string | null
}

/** 动作目录（GET /api/actions）的状态 */
export type ActionsState = {
  data: ActionsResponse | null
  loading: boolean
  /** 拉不到目录的原因：旧 daemon（404）与连不上要分开说 */
  failure: DoctorFailure | null
}

/** 一次执行的去向：拿到响应，或者拿不到（状态码类错误已翻成人话） */
export type ActionOutcome =
  | { ok: true; result: ActionRunResult }
  | { ok: false; failure: ActionFailure }

export type StationState = {
  mode: StationMode
  health: Health
  overview: Overview
  services: ServicesResponse
  wireguard: WireguardStatus
  selftest: SelftestResult
  links: LinksFile
  doctor: DoctorState
  actions: ActionsState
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

const emptyDoctor: DoctorState = {
  data: null,
  loading: false,
  failure: null,
  notice: null,
}

const emptyActions: ActionsState = { data: null, loading: false, failure: null }

/** daemon 侧缓存 10 秒：这期间重复点「重新体检」不会拿到新结论，前端就别再发请求 */
const DOCTOR_MIN_INTERVAL_MS = 10_000

/** 动作的 verify 覆盖体检缓存的时间窗：daemon 缓存 10 秒，留一点余量 */
const VERIFY_OVERRIDE_MS = 12_000

/* 体检失败原因：404 是「旧 daemon 没这个接口」，其余一律复用 failures.ts 的口径，
   不要把「daemon 版本旧」报成「加载失败」或「这个地址不是 daemon」。 */
function describeDoctorFailure(err: unknown, settings: Settings): DoctorFailure {
  const message = err instanceof Error ? err.message : String(err)
  if (err instanceof ApiError && err.status === 404) {
    return {
      kind: 'old-daemon',
      title: 'daemon 版本较旧，没有体检接口',
      hints: [
        '这台 daemon 不认识 GET /api/doctor（返回 404）：它还没升级到带体检的版本',
        '升级后这一屏就有内容：重跑 scripts/bootstrap.sh，或换上新的 ai-stationd 二进制再 systemctl restart ai-stationd',
      ],
      message,
    }
  }
  const guidance = explainFailure(err, {
    baseUrl: settings.baseUrl,
    pageProtocol: typeof window === 'undefined' ? undefined : window.location.protocol,
  })
  return { kind: guidance.kind, title: guidance.title, hints: guidance.hints, message }
}

const initial: StationState = {
  mode: 'mock',
  health: mockHealth,
  overview: mockOverview,
  services: mockServices,
  wireguard: mockWireguard,
  selftest: mockSelftest,
  links: mockLinks,
  doctor: emptyDoctor,
  actions: emptyActions,
  error: null,
  loading: true,
  lastSync: null,
  settings: loadSettings(),
}

/* 动作目录拉不到的原因。同样不能把「旧 daemon 没这个接口」报成「加载失败」：
   后者会让人误以为要查网络，实际要做的是升级 daemon。 */
function describeActionsFailure(err: unknown, settings: Settings): DoctorFailure {
  const message = err instanceof Error ? err.message : String(err)
  if (err instanceof ApiError && err.status === 404) {
    return {
      kind: 'old-daemon',
      title: 'daemon 版本较旧，没有受控执行接口',
      hints: [
        '这台 daemon 不认识 GET /api/actions（返回 404）：它还没升级到带体检与动作的版本',
        '升级后体检页才会出现「立即修复」按钮：换上新的 ai-stationd 二进制，再 systemctl restart ai-stationd',
      ],
      message,
    }
  }
  const guidance = explainFailure(err, {
    baseUrl: settings.baseUrl,
    pageProtocol: typeof window === 'undefined' ? undefined : window.location.protocol,
  })
  return { kind: guidance.kind, title: guidance.title, hints: guidance.hints, message }
}

const DOCTOR_STATUSES: DoctorStatus[] = ['ok', 'warn', 'fail', 'skip']

/* 动作的 verify 回来后直接改那一行的体检结论（契约 §11：成功后自动重跑并回填，
   用户不用再点一次体检）。四态计数一起重算，否则会出现「行是绿的、计数还是红的」。 */
function applyVerify(state: StationState, verify: ActionVerify): StationState {
  const report = state.doctor.data
  if (!report) return state
  const status = DOCTOR_STATUSES.find((s) => s === verify.status)
  if (!status) return state
  const checks = report.checks.map((c) =>
    c.id === verify.checkId ? { ...c, status, detail: verify.detail } : c,
  )
  const count = (s: DoctorStatus) => checks.filter((c) => c.status === s).length
  const ok = count('ok')
  const warn = count('warn')
  const fail = count('fail')
  const skip = count('skip')
  return {
    ...state,
    doctor: {
      ...state.doctor,
      data: { ...report, checks, summary: { ok, warn, fail, skip, ready: fail === 0 && warn === 0 } },
    },
  }
}

/* 站点数据源：优先连 daemon；连不上就整站落到离线 Mock，界面照常可用。
   这个「连不上就降级」是刻意的：预览、演示、daemon 未启动时不出现白屏。 */
export function useStation() {
  const [state, setState] = useState<StationState>(initial)
  const inFlight = useRef(false)
  const doctorRef = useRef<{ fetchedAt: number | null; inFlight: boolean }>({
    fetchedAt: null,
    inFlight: false,
  })
  /** 刚执行过动作的那一条 verify：daemon 的体检缓存有 10 秒，这段时间内再拉体检
      拿到的是「动之前」的结论；用 verify 覆盖它，别让刚打上的勾又翻回黄的。 */
  const recentVerify = useRef<{ at: number; verify: ActionVerify } | null>(null)

  /* 体检：只有真 daemon 才请求。本机模式与离线预览下不编造结论——
     这屏的价值就在于说真话，编一份「全绿」等于把它废了。 */
  const loadDoctor = useCallback(async (opts: { manual?: boolean } = {}) => {
    const settings = loadSettings()
    if (settings.localOnly || settings.forceMock) {
      doctorRef.current.fetchedAt = null
      setState((s) => ({ ...s, doctor: emptyDoctor }))
      return
    }
    const now = Date.now()
    const last = doctorRef.current.fetchedAt
    // daemon 侧 10 秒缓存：冷却期内再点一次拿到的还是同一份结论，说清楚，别假装在转圈
    if (opts.manual && last !== null && now - last < DOCTOR_MIN_INTERVAL_MS) {
      const waitSec = Math.ceil((DOCTOR_MIN_INTERVAL_MS - (now - last)) / 1000)
      setState((s) => ({
        ...s,
        doctor: { ...s.doctor, notice: `10 秒内刚查过，结论不会变；${waitSec} 秒后再点会真的重新探测` },
      }))
      return
    }
    if (doctorRef.current.inFlight) return
    doctorRef.current.inFlight = true
    setState((s) => ({ ...s, doctor: { ...s.doctor, loading: true, notice: null } }))
    try {
      const data = await new StationClient(settings).doctor()
      doctorRef.current.fetchedAt = Date.now()
      const rv = recentVerify.current
      const fresh = rv && Date.now() - rv.at < VERIFY_OVERRIDE_MS ? rv.verify : null
      setState((s) => {
        const next = { ...s, doctor: { data, loading: false, failure: null, notice: null } }
        return fresh ? applyVerify(next, fresh) : next
      })
    } catch (err) {
      // 失败不扔掉旧结果：失败的是这次复查，上次的结论仍是真的，页面会标出生成时间
      setState((s) => ({
        ...s,
        doctor: { ...s.doctor, loading: false, failure: describeDoctorFailure(err, settings), notice: null },
      }))
    } finally {
      doctorRef.current.inFlight = false
    }
  }, [])

  const checkDoctor = useCallback(() => void loadDoctor({ manual: true }), [loadDoctor])

  /* 动作目录：和体检一样只在真 daemon 下拉取。它决定「哪几项能当场补上」，
     所以宁可没有按钮，也不编一份可用性出来。 */
  const loadActions = useCallback(async () => {
    const settings = loadSettings()
    if (settings.localOnly || settings.forceMock) {
      setState((s) => ({ ...s, actions: emptyActions }))
      return
    }
    setState((s) => ({ ...s, actions: { ...s.actions, loading: true } }))
    try {
      const data = await new StationClient(settings).actions()
      setState((s) => ({ ...s, actions: { data, loading: false, failure: null } }))
    } catch (err) {
      setState((s) => ({
        ...s,
        actions: { ...s.actions, loading: false, failure: describeActionsFailure(err, settings) },
      }))
    }
  }, [])

  /* 执行一个动作：请求体只有 {"confirm": true}。
     结果拿回来后做两件事：verify 回填那一行、目录重拉一次（available 与 running 都变了）。 */
  const runAction = useCallback(
    async (id: string): Promise<ActionOutcome> => {
      const settings = loadSettings()
      try {
        const result = await new StationClient(settings).runAction(id)
        if (result.verify) {
          // 刚跑过的这一项不再是「检查缓存里 10 秒前的结论」：允许手动重体检立刻生效
          doctorRef.current.fetchedAt = null
          recentVerify.current = { at: Date.now(), verify: result.verify }
          setState((s) => applyVerify(s, result.verify as ActionVerify))
        }
        void loadActions()
        return { ok: true, result }
      } catch (err) {
        void loadActions()
        const daemonOld = state.actions.failure?.kind === 'old-daemon' || state.doctor.failure?.kind === 'old-daemon'
        return {
          ok: false,
          failure: explainActionFailure(err, { daemonOld, baseUrl: settings.baseUrl }),
        }
      }
    },
    [loadActions, state.actions.failure, state.doctor.failure],
  )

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
        doctor: emptyDoctor,
        actions: emptyActions,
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
      void selftestPromise.then((selftest) => {
        if (!selftest) return
        setState((s) => (s.mode === 'live' ? { ...s, selftest } : s))
      })
      void loadDoctor()
      void loadActions()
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
  }, [loadDoctor, loadActions])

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

  return { ...state, refresh, runSelftest, saveLinks, checkDoctor, runAction, refreshActions: loadActions }
}
