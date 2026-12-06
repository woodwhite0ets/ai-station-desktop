import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError, StationClient, loadSettings } from '../api/client'
import { explainFailure, type FailureKind } from '../api/failures'
import { classifyStack404 } from './stackPlan'
import type { AvailableStack, StackPlanResponse, StackStatusResponse } from '../api/types'

/* 装配页的数据源：两个只读端点（契约 §13）。
 *
 * 请求节奏是刻意的：进页面**一次请求**拿 `/api/stack`——它既给档位清单
 * （availableStacks）又给这个档位的计划，省掉一次往返；现状 `/api/stack/status`
 * 单独拉（它是真探测：PATH / systemctl / docker / 端口 / 固定 argv，daemon 侧有
 * 10 秒缓存）。切档位 = 再拉一次 plan + status；**不挂轮询**。
 *
 * 两条硬规矩（复审打回过一次，别再改回去）：
 * 1. **高亮只认数据**：`selected` 是「响应里实际生效的档位」，用户点的那一枚记在
 *    `pendingId` 里。切档位时旧请求作废（generation），新数据没回来之前高亮不动——
 *    界面不会先跳到新档位再显示旧档位的计划。
 * 2. **失败不清场**：拉不到新数据时保留上一次成功的 `availableStacks` / 计划，
 *    选择器永远是可点的出口；提示语说的「回选择器」必须真的存在。 */

/** 契约 §13 的配方版本：不认识就不渲染，不猜、不降级 */
const STACK_SCHEMA_VERSION = 1

export type StackFailureKind = FailureKind | 'old-daemon' | 'unknown-stack' | 'bad-recipe' | 'contract'

export type StackFailure = {
  kind: StackFailureKind
  title: string
  hints: string[]
  /** 原始错误（daemon 的 error 字段，或浏览器/网络层的原话） */
  message: string
  /** true = 这句是 daemon 回的 JSON 错误；false = 浏览器/网络层（别标成「daemon 原话」） */
  fromDaemon: boolean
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
  /** `/api/stack`：availableStacks + 生效档位 + 计划 */
  plan: StackSlice<StackPlanResponse>
  /** `/api/stack/status`：逐组件现状 */
  status: StackSlice<StackStatusResponse>
  /** 数据里实际生效的档位（高亮只认它，不认点击） */
  selected: string | null
  /** 点了、但数据还没回来的档位；用来在那一枚上显示「载入中」 */
  pendingId: string | null
  /** 一句说明（例如「上次选的档位不存在，已回到默认档」），下一次用户操作时清掉 */
  notice: string | null
}

const emptySlice = <T,>(): StackSlice<T> => ({ data: null, loading: false, failure: null })

const initial: StackState = {
  plan: emptySlice<StackPlanResponse>(),
  status: emptySlice<StackStatusResponse>(),
  selected: null,
  pendingId: null,
  notice: null,
}

/** 失败 → 人能看懂的一段。404 分两种（旧 daemon / 不认识这个档位），400 单独说。 */
function describeStackFailure(err: unknown): StackFailure {
  const settings = loadSettings()
  const message = err instanceof Error ? err.message : String(err)
  const fromDaemon = err instanceof ApiError && err.status > 0
  const detail = err instanceof ApiError ? err.detail : undefined
  const field = err instanceof ApiError ? err.field : undefined

  if (err instanceof ApiError && err.status === 404) {
    if (classifyStack404(message) === 'old-daemon') {
      return {
        kind: 'old-daemon',
        title: 'daemon 版本较旧，没有装配接口',
        hints: [
          '这台 daemon 不认识 GET /api/stack（返回 404）：它还没升级到带装配接口的版本',
          '升级后这一屏才有内容：换上新的 ai-stationd 二进制，再 systemctl restart ai-stationd',
          '也可以先用 CLI 看同一份数据：ai-stationd stack list / stack plan',
        ],
        message,
        fromDaemon: false, // 旧 daemon 的 404 是 ServeMux 的纯文本，解析不出 JSON
        detail,
      }
    }
    return {
      kind: 'unknown-stack',
      title: 'daemon 不认这个档位',
      hints: [
        '装配接口在，但这次请求的档位它不认识：多半是配方目录刚被改过（用户目录里的 stacks/*.json）',
        '回上面的选择器重新选一个档位；要核对 daemon 到底认哪些档位，跑 ai-stationd stack list',
      ],
      message,
      fromDaemon: true,
      detail,
    }
  }

  // 400：配方不合法 / schemaVersion 不认 / 用户配方带了 command 判据。
  // daemon 的原话必须原样露出来，不吞、不改写。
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
      fromDaemon: true,
      detail,
      field,
    }
  }

  const guidance = explainFailure(err, {
    baseUrl: settings.baseUrl,
    pageProtocol: typeof window === 'undefined' ? undefined : window.location.protocol,
  })
  return {
    kind: guidance.kind,
    title: guidance.title,
    hints: guidance.hints,
    message,
    fromDaemon,
    detail,
  }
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
    fromDaemon: true,
  }
}

export type StackController = StackState & {
  /** 切档位：重拉这个档位的 plan + status（在途的旧请求作废） */
  select: (id: string) => void
  /** 手动重读当前档位（status 在 daemon 侧有 10 秒缓存） */
  reload: () => void
}

/**
 * `enabled` = 是否连着一台真工作站（本机模式 / 离线预览一律 false）：
 * 关着就一个请求都不发，页面显示「没有可读的装配数据」，不编样例。
 */
export function useStack(enabled: boolean): StackController {
  const [state, setState] = useState<StackState>(initial)
  /** 每次请求 +1：晚到的旧响应（以及它的 status）一律丢弃 */
  const gen = useRef(0)
  /** 在途请求的目标档位：只用来挡「同一目标重复发」（StrictMode 双挂载 / 连点同一枚） */
  const inflight = useRef<{ gen: number; target: string | null } | null>(null)
  /** 最近一次成功响应里的档位清单：失败恢复时用它找默认档（不靠 state，免得 load 依赖乱跳） */
  const lastStacks = useRef<AvailableStack[]>([])
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  const load = useCallback(async (id?: string, opts: { notice?: string } = {}) => {
    const target = id ?? null
    // 同一目标正在跑就不重复发；**不同**目标一律覆盖（切档位不许被吞掉）
    if (inflight.current && inflight.current.target === target) return
    const myGen = ++gen.current
    inflight.current = { gen: myGen, target }
    const done = () => {
      if (inflight.current?.gen === myGen) inflight.current = null
    }

    const settings = loadSettings()
    const client = new StationClient(settings)
    setState((s) => ({
      ...s,
      // 保留上一次成功的数据：失败也不清场（选择器是唯一的出口）
      plan: { ...s.plan, loading: true, failure: null },
      status: { ...s.status, loading: true, failure: null },
      pendingId: target,
      notice: opts.notice ?? null,
    }))

    let plan: StackPlanResponse | null = null
    try {
      const data = await client.stackPlan(id)
      if (!mounted.current || myGen !== gen.current) {
        done()
        return
      }
      if (data.generator && data.generator.schemaVersion !== STACK_SCHEMA_VERSION) {
        setState((s) => ({
          ...s,
          plan: { data: null, loading: false, failure: contractFailure(data.generator) },
          status: { data: null, loading: false, failure: null },
          pendingId: null,
        }))
        done()
        return
      }
      plan = data
      lastStacks.current = data.availableStacks ?? []
      // 高亮这一刻才跟着数据走（之前一直停在旧档位上，界面不说谎）
      setState((s) => ({
        ...s,
        plan: { data, loading: false, failure: null },
        selected: data.stack.id || null,
        pendingId: null,
      }))
    } catch (err) {
      if (!mounted.current || myGen !== gen.current) {
        done()
        return
      }
      const failure = describeStackFailure(err)
      // 不认识这个档位：不摆一个「错误」吓人，回默认档重发一次并说明（选择器不消失）
      if (failure.kind === 'unknown-stack' && target !== null) {
        const fallback = lastStacks.current.find((x) => x.isDefault)?.id ?? null
        const notice = `上次选的档位不存在（${target}），已回到默认档${fallback ? `（${fallback}）` : ''}`
        setState((s) => ({
          ...s,
          plan: { ...s.plan, loading: false, failure: null },
          status: { ...s.status, loading: false, failure: null },
          pendingId: null,
          notice,
        }))
        done()
        void load(undefined, { notice })
        return
      }
      setState((s) => ({
        ...s,
        plan: { ...s.plan, loading: false, failure },
        status: { data: null, loading: false, failure: null },
        pendingId: null,
      }))
      done()
      return
    }

    if (!plan) {
      done()
      return
    }
    if (!plan.stack.id) {
      // 一个档位都没有：没有「生效档位」，也就没有组件可探——不再发第二个请求
      setState((s) => ({ ...s, status: { data: null, loading: false, failure: null } }))
      done()
      return
    }

    // 计划拿到了：现状单独拉（第二个请求，也是唯一的后续请求）
    try {
      const data = await client.stackStatus(plan.stack.id)
      if (!mounted.current || myGen !== gen.current) {
        done()
        return
      }
      setState((s) => ({ ...s, status: { data, loading: false, failure: null } }))
    } catch (err) {
      if (!mounted.current || myGen !== gen.current) {
        done()
        return
      }
      setState((s) => ({
        ...s,
        status: { data: null, loading: false, failure: describeStackFailure(err) },
      }))
    } finally {
      done()
    }
  }, [])

  const select = useCallback(
    (id: string) => {
      if (id === state.selected) {
        // 点回「正在显示的那一枚」：
        // ① 有别的档位在途 → 取消这次切换（旧响应作废），界面立刻回到已显示的数据；
        // ② 上次请求失败过 → 重试这一刻；
        // ③ 其它情况（就是在看它）→ 不发请求，省掉一次无意义的往返。
        if (inflight.current) {
          gen.current++
          inflight.current = null
          setState((s) => ({
            ...s,
            plan: { ...s.plan, loading: false, failure: null },
            status: { ...s.status, loading: false },
            pendingId: null,
          }))
          return
        }
        if (!state.plan.failure) return
      }
      void load(id)
    },
    [state.selected, state.plan.failure, load],
  )

  const reload = useCallback(() => {
    void load(state.selected ?? undefined)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [state.selected, load])

  // 进页面拉一次（默认档由 daemon 定）。失败不自动重试：离线时别狂发请求，点「重新读配方」。
  useEffect(() => {
    if (!enabled) {
      // 掉线 / 切到本机模式：结论一律作废，不拿上一台机器的结论糊这一屏
      gen.current++
      inflight.current = null
      setState(initial)
      return
    }
    if (state.plan.data !== null || state.plan.loading || state.plan.failure !== null) return
    void load()
    // state.plan 只用来判断「拉过没有 / 正在拉 / 已经失败过」，故意不进依赖
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, load])

  return { ...state, select, reload }
}
