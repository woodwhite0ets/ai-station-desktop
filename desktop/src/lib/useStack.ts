import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError, StationClient, loadSettings } from '../api/client'
import { explainFailure, type FailureKind } from '../api/failures'
import type { StackListResponse, StackPlanResponse, StackStatusResponse } from '../api/types'

/* 装配页的数据源：三个只读端点（契约 §13 list / plan / status）。
 *
 * 请求节奏是刻意的：进页面拉一次清单 + 默认档的 plan/status；切档位只重拉 plan/status；
 * **不挂轮询**——status 是真探测（PATH / systemctl / docker / 端口 / 固定 argv），
 * daemon 侧还有 10 秒缓存，跟着全局刷新或定时器跑只会白耗机器。
 *
 * 失败分类复用 failures.ts 的口径（401 / 连不上 / 403 各有各的说法），只额外拆出两种
 * 装配特有的情况：404 = 旧 daemon 没这个接口；400 = 配方不合法被 daemon 拒了（原文要显示）。 */

/** 契约 §13 的配方版本：不认识就不渲染，不猜、不降级 */
const STACK_SCHEMA_VERSION = 1

export type StackFailureKind = FailureKind | 'old-daemon' | 'bad-recipe' | 'contract'

export type StackFailure = {
  kind: StackFailureKind
  title: string
  hints: string[]
  /** daemon 的原话（error 字段）：排查时有用，界面小字显示，绝不吞 */
  message: string
  /** daemon 给的 detail：为什么、怎么办 */
  detail?: string
  /** 400 时可能带：哪一个字段不合规 */
  field?: string
}

export type StackSlice<T> = {
  data: T | null
  loading: boolean
  failure: StackFailure | null
}

export type StackState = {
  list: StackSlice<StackListResponse>
  plan: StackSlice<StackPlanResponse>
  status: StackSlice<StackStatusResponse>
  /** 当前选中的档位 id：清单回来后由 isDefault 的那个填上 */
  selected: string | null
  /** 清单拉到了但一个档位都没有：不是加载失败，是 recipes 目录空了 */
  empty: boolean
}

const emptySlice = <T,>(): StackSlice<T> => ({ data: null, loading: false, failure: null })

const initial: StackState = {
  list: emptySlice<StackListResponse>(),
  plan: emptySlice<StackPlanResponse>(),
  status: emptySlice<StackStatusResponse>(),
  selected: null,
  empty: false,
}

/** 失败 → 人能看懂的一段。`what` 决定「404」该被说成哪一种 */
function describeStackFailure(err: unknown, what: 'list' | 'plan' | 'status'): StackFailure {
  const settings = loadSettings()
  const message = err instanceof Error ? err.message : String(err)
  const detail = err instanceof ApiError ? err.detail : undefined
  const field = err instanceof ApiError ? err.field : undefined

  // 404：旧 daemon 只有 /api/health 这些常见接口，装配面是后来加的
  if (err instanceof ApiError && err.status === 404) {
    if (what === 'list') {
      return {
        kind: 'old-daemon',
        title: 'daemon 版本较旧，没有装配接口',
        hints: [
          '这台 daemon 不认识 GET /api/stack/list（返回 404）：它还没升级到带装配接口的版本',
          '升级后这一屏才有内容：换上新的 ai-stationd 二进制，再 systemctl restart ai-stationd',
          '也可以先用 CLI 看同一份数据：ai-stationd stack list / stack plan',
        ],
        message,
        detail,
      }
    }
    return {
      kind: 'old-daemon',
      title: 'daemon 说没有这个档位',
      hints: [
        '装配接口在，但这个档位它不认识：多半是配方目录刚被改过（用户目录里的 stacks/*.json）',
        '回上一行重新选一个档位；要核对 daemon 到底认哪些档位，跑 ai-stationd stack list',
      ],
      message,
      detail,
    }
  }

  // 400：配方不合法 / schemaVersion 不认。daemon 的原话必须原样露出来，不吞、不改写
  if (err instanceof ApiError && err.status === 400) {
    return {
      kind: 'bad-recipe',
      title: '配方不合法，daemon 拒了这次请求',
      hints: [
        ...(detail ? [detail] : ['配方文件有问题：整份请求被拒，daemon 不跳过、不降级解析。']),
        ...(field ? [`出问题的字段：${field}`] : []),
        '按上面的位置改配方文件（内置的在 recipes/，用户的在 --recipes 指的目录），改完再重试',
      ],
      message,
      detail,
      field,
    }
  }

  const guidance = explainFailure(err, {
    baseUrl: settings.baseUrl,
    pageProtocol: typeof window === 'undefined' ? undefined : window.location.protocol,
  })
  return { kind: guidance.kind, title: guidance.title, hints: guidance.hints, message, detail }
}

/** 契约版本不认：别渲染，把两边版本都摆出来 */
function contractFailure(generator: { version: string; schemaVersion: number }): StackFailure {
  return {
    kind: 'contract',
    title: '装配契约版本不认识，界面不渲染',
    hints: [
      `daemon 是 ${generator.version}，配方契约 schemaVersion=${generator.schemaVersion}；这个界面只认 ${STACK_SCHEMA_VERSION}`,
      '两边版本对不上时不猜、不降级解析（与配方文件的 schemaVersion 同一条规矩）',
      '把桌面端和 daemon 升到同一版本再回这一屏',
    ],
    message: `schemaVersion ${generator.schemaVersion}`,
  }
}

export type StackController = StackState & {
  /** 切档位：只重拉 plan + status，不重拉清单 */
  select: (id: string) => void
  /** 手动重拉当前档位的 plan + status（status 在 daemon 侧有 10 秒缓存） */
  reload: () => void
}

/**
 * `enabled` = 是否连着一台真工作站（本机模式 / 离线预览一律 false）：
 * 关着就一个请求都不发，页面显示「没有可读的装配数据」，不编样例。
 */
export function useStack(enabled: boolean): StackController {
  const [state, setState] = useState<StackState>(initial)
  /** 每次切换档位 +1：晚到的旧响应不许覆盖新选择 */
  const gen = useRef(0)
  const inFlight = useRef(false)
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  const loadPlanAndStatus = useCallback(async (id: string) => {
    const settings = loadSettings()
    const myGen = ++gen.current
    const client = new StationClient(settings)

    setState((s) => ({
      ...s,
      plan: { ...s.plan, loading: true, failure: null },
      status: { ...s.status, loading: true, failure: null },
    }))

    // 两个请求各管各的结论：status 探测慢或失败，不该把已经拿到的 plan 一起抹掉
    const [plan, status] = await Promise.allSettled([client.stackPlan(id), client.stackStatus(id)])
    if (!mounted.current || myGen !== gen.current) return

    setState((s) => ({
      ...s,
      plan:
        plan.status === 'fulfilled'
          ? { data: plan.value, loading: false, failure: null }
          : { data: null, loading: false, failure: describeStackFailure(plan.reason, 'plan') },
      status:
        status.status === 'fulfilled'
          ? { data: status.value, loading: false, failure: null }
          : { data: null, loading: false, failure: describeStackFailure(status.reason, 'status') },
    }))
  }, [])

  const select = useCallback(
    (id: string) => {
      setState((s) => (s.selected === id ? s : { ...s, selected: id }))
      void loadPlanAndStatus(id)
    },
    [loadPlanAndStatus],
  )

  /** 拉一次清单：回来定下默认档，再拉它的 plan + status */
  const loadList = useCallback(async () => {
    if (inFlight.current) return
    inFlight.current = true
    const settings = loadSettings()
    setState((s) => ({ ...s, list: { ...s.list, loading: true, failure: null } }))
    try {
      const data = await new StationClient(settings).stackList()
      if (!mounted.current) return
      if (data.generator && data.generator.schemaVersion !== STACK_SCHEMA_VERSION) {
        setState((s) => ({
          ...s,
          list: { data: null, loading: false, failure: contractFailure(data.generator) },
          empty: false,
        }))
        return
      }
      const stacks = data.stacks ?? []
      const pick = stacks.find((s) => s.isDefault) ?? stacks[0] ?? null
      setState((s) => ({
        ...s,
        list: { data, loading: false, failure: null },
        empty: stacks.length === 0,
        selected: pick ? pick.id : null,
      }))
      if (pick) await loadPlanAndStatus(pick.id)
    } catch (err) {
      if (!mounted.current) return
      setState((s) => ({
        ...s,
        list: { data: null, loading: false, failure: describeStackFailure(err, 'list') },
        empty: false,
      }))
    } finally {
      inFlight.current = false
    }
  }, [loadPlanAndStatus])

  /** 手动重读：有选中档位就只重拉它的 plan + status（清单是纯计算，不随档位变）；
      清单本身拉失败过（或一个档位都没选中）时，重试清单——否则用户只能刷新整页。 */
  const reload = useCallback(() => {
    if (state.selected) void loadPlanAndStatus(state.selected)
    else void loadList()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [state.selected, loadPlanAndStatus, loadList])

  // 进页面拉一次清单。失败不自动重试（离线时别狂发请求）：要点「重新读配方」。
  useEffect(() => {
    if (!enabled) {
      // 掉线 / 切到本机模式：结论一律作废，不拿上一台机器的结论糊这一屏
      gen.current++
      setState(initial)
      return
    }
    if (state.list.data !== null || state.list.loading || state.list.failure !== null) return
    void loadList()
    // state.list 只用来判断「拉过没有 / 正在拉 / 已经失败过」，故意不进依赖
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, loadList])

  return { ...state, select, reload }
}
