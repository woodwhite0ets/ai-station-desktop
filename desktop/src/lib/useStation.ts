import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError, StationClient, loadSettings, type Settings } from '../api/client'
import { explainActionFailure, type ActionFailure } from '../api/actionErrors'
import { explainFailure, type FailureKind } from '../api/failures'
import { mockHealth, mockLinks, mockOverview, mockSelftest, mockServices, mockWireguard } from '../api/mock'
import { activeStationId } from './stations'
import { applyVerify as applyVerifyToReport, freshVerify, verifyStationKey, type RecentVerify } from './verifyGuard'
import type {
  ActionRunResult,
  ActionVerify,
  ActionsResponse,
  DoctorResponse,
  Health,
  LinksFile,
  Overview,
  SelftestResult,
  ServicesResponse,
  WireguardStatus,
} from '../api/types'

export type StationMode = 'live' | 'mock' | 'local'

/* 请求失败的原因：分类一律复用 failures.ts 的口径（401 = 鉴权，而不是「连不上」），
   只有体检的 404 单独认作 old-daemon（接口不存在 ≠ 地址填错）。 */
export type FailureReport = {
  kind: FailureKind | 'old-daemon'
  title: string
  hints: string[]
  /** 原始错误文案：排查时有用，界面小字显示 */
  message: string
}

export type DoctorState = {
  data: DoctorResponse | null
  loading: boolean
  failure: FailureReport | null
  /** 冷却期内重复点击的说明，下一次真正请求后清空 */
  notice: string | null
}

/** 动作目录（GET /api/actions）的状态 */
export type ActionsState = {
  data: ActionsResponse | null
  loading: boolean
  /** 拉不到目录的原因：旧 daemon（404）与连不上要分开说 */
  failure: FailureReport | null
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
  /** 站级请求失败的原因（401 / 连不上 / 403 …），按它决定界面怎么说 */
  failure: FailureReport | null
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

/* 失败原因：404 是「旧 daemon 没这个接口」，其余一律复用 failures.ts 的口径，
   不要把「daemon 版本旧」报成「加载失败」，也不要把「token 不对」报成「连不上」。 */
function describeFailure(err: unknown, settings: Settings): FailureReport {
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
  failure: null,
  actions: emptyActions,
  error: null,
  loading: true,
  lastSync: null,
  settings: loadSettings(),
}

/* 动作目录拉不到的原因。同样不能把「旧 daemon 没这个接口」报成「加载失败」：
   后者会让人误以为要查网络，实际要做的是升级 daemon。 */
function describeActionsFailure(err: unknown, settings: Settings): FailureReport {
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

/* 把一条 verify 写进当前这份体检报告（契约 §11：动作成功后自动重跑并回填）。
   判断「该不该套」与「怎么写」都在 verifyGuard 里：换站、过期、报告更新、来源不明的 verify
   一律不动，免得把别台机器的结论糊到这一台的体检行上。 */
function applyVerify(state: StationState, verify: ActionVerify): StationState {
  const report = state.doctor.data
  const next = report ? applyVerifyToReport(report, verify) : null
  return next ? { ...state, doctor: { ...state.doctor, data: next } } : state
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
  const stationKeyRef = useRef<string | null>(activeStationId())
  /* 这一会话里已经替哪几台工作站主动取过体检（首屏那次）。
     同一站不重复补发；切到新站才允许再取一次。 */
  const primedStationsRef = useRef<Set<string>>(new Set())
  /** 刚执行过动作的那一条 verify：daemon 的体检缓存有 10 秒，这段时间内再拉体检
      拿到的是「动之前」的结论；用 verify 覆盖它，别让刚打上的勾又翻回黄的。
      记录里带站点键与动作 id：换站之后它就不再算数（见 resetDoctor）。 */
  const recentVerify = useRef<RecentVerify | null>(null)

  /* 体检**不挂在 15 秒轮询上**：它每跑一遍都是真探测（读 PATH / /proc / 配置），
     第 15 条 sudo-rule 还会起一个 `sudo -n -l` 子进程。只有四个触发点：
     ① 首次连上工作站（primeDoctor，每会话每站一次，给总览横幅用）
     ② 进入体检页（reloadDoctor） ③ 点「重新体检」（checkDoctor，带 10 秒闸门）
     ④ 一次动作执行成功之后（actions 界面调 reloadDoctor）
     掉线不请求；旧的结论一律作废——不拿上一台的结论糊这一台。 */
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
    // 请求发出时是哪台站，回包就只能算哪台站（中途切站时这份报告已经不属于当前站）
    const stationKey = verifyStationKey(activeStationId())
    setState((s) => ({ ...s, doctor: { ...s.doctor, loading: true, notice: null } }))
    try {
      const data = await new StationClient(settings).doctor()
      doctorRef.current.fetchedAt = Date.now()
      // 缓存期内的报告比 verify 旧，允许 verify 压过它；更旧的记录（换站、过期、报告更新）一律不套用
      const fresh = freshVerify(recentVerify.current, {
        stationKey,
        reportGeneratedAt: data.generatedAt,
        now: Date.now(),
      })
      setState((s) => {
        const next = { ...s, doctor: { data, loading: false, failure: null, notice: null } }
        return fresh ? applyVerify(next, fresh) : next
      })
    } catch (err) {
      // 复查失败就不留旧结论：宁愿这一屏空着说清原因，也不能让总览继续显示「还差 4 项」
      setState((s) => ({
        ...s,
        doctor: { data: null, loading: false, failure: describeFailure(err, settings), notice: null },
      }))
    } finally {
      doctorRef.current.inFlight = false
    }
  }, [])

  /** 进页面 / 动作执行成功后调用：不看 10 秒闸门，直接取一份新的 */
  const reloadDoctor = useCallback(() => void loadDoctor(), [loadDoctor])
  /** 手动「重新体检」：10 秒内重复点击只提示、不重复请求 */
  const checkDoctor = useCallback(() => void loadDoctor({ manual: true }), [loadDoctor])
  /** 切站 / 掉线：结论、10 秒窗口、以及那条等着回填的 verify 一起作废 */
  const resetDoctor = useCallback(() => {
    doctorRef.current.fetchedAt = null
    // 上一台的 verify 绝不能跨站生效：A 站装上的 node 不是 B 站的事实
    recentVerify.current = null
    setState((s) => ({ ...s, doctor: emptyDoctor }))
  }, [])

  /* 首屏那次：首次连上工作站成功时取一次，让总览横幅不必等用户点进体检页。
     三条自我约束：同一站同一会话只取一次（失败也不重试，免得离线时狂发）；
     10 秒内刚取过就不再来一次；本机模式 / 离线预览不取。
     失败只留在 doctor.failure 里（体检页会显示原因），总览不因此冒任何提示。 */
  const primeDoctor = useCallback(() => {
    const settings = loadSettings()
    if (settings.localOnly || settings.forceMock) return
    const key = activeStationId() ?? 'same-origin'
    if (primedStationsRef.current.has(key)) return
    const last = doctorRef.current.fetchedAt
    if (last !== null && Date.now() - last < DOCTOR_MIN_INTERVAL_MS) return
    primedStationsRef.current.add(key)
    void loadDoctor()
  }, [loadDoctor])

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
      // 动作是发给「此刻这台站」的：请求发出前先记下站点键，跑的过程中切站了就不回填
      const stationKey = verifyStationKey(activeStationId())
      try {
        const result = await new StationClient(settings).runAction(id)
        if (result.verify) {
          // 刚跑过的这一项不再是「检查缓存里 10 秒前的结论」：允许手动重体检立刻生效
          doctorRef.current.fetchedAt = null
          recentVerify.current = { stationKey, actionId: id, at: Date.now(), verify: result.verify }
          const fresh = freshVerify(recentVerify.current, {
            stationKey: verifyStationKey(activeStationId()),
            now: Date.now(),
          })
          if (fresh) setState((s) => applyVerify(s, fresh))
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
    // 切到另一台工作站：体检结论与 10 秒窗口都属于上一台，直接作废（不发请求）
    const stationKey = activeStationId()
    if (stationKey !== stationKeyRef.current) {
      stationKeyRef.current = stationKey
      resetDoctor()
    }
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
        failure: null,
        actions: emptyActions,
        links: s.mode === 'local' ? s.links : (readLocalLinks() ?? emptyLinks),
      }))
      return
    }
    if (settings.forceMock) {
      setState((s) => ({
        ...s,
        settings,
        mode: 'mock',
        loading: false,
        error: null,
        failure: null,
        // 离线预览不保留任何体检结论：那是另一台机器的、另一段时间的
        doctor: emptyDoctor,
        lastSync: Date.now(),
      }))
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
        failure: null,
        loading: false,
        lastSync: Date.now(),
        settings,
      }))
      void selftestPromise.then((selftest) => {
        if (!selftest) return
        setState((s) => (s.mode === 'live' ? { ...s, selftest } : s))
      })
      // 首屏那一次体检：primeDoctor 自己会挡住「同一站第二次」与 15 秒轮询（见它的注释）
      primeDoctor()
      void loadActions()
    } catch (err) {
      setState((s) => ({
        ...s,
        settings,
        mode: 'mock',
        error: err instanceof Error ? err.message : '未知错误',
        // 401 说的是「token 不对」，不是「连不上」：分类结果一起存下来，界面按它措辞
        failure: describeFailure(err, settings),
        // 掉线后旧的体检结论一律作废：不能让总览继续显示「还差 4 项」
        doctor: emptyDoctor,
        loading: false,
        lastSync: Date.now(),
        links: s.mode === 'live' ? mockLinks : readLocalLinks(),
      }))
    } finally {
      inFlight.current = false
    }
  }, [resetDoctor, primeDoctor, loadActions])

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

  return {
    ...state,
    refresh,
    runSelftest,
    saveLinks,
    checkDoctor,
    reloadDoctor,
    runAction,
    refreshActions: loadActions,
  }
}
