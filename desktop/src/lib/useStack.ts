import { useCallback, useEffect, useRef, useState } from 'react'
import { ApiError, StationClient, loadSettings } from '../api/client'
import { explainFailure, type FailureKind } from '../api/failures'
import { classifyStack404 } from './stackPlan'
import type { StackPlanResponse, StackStatusResponse } from '../api/types'

/* 装配页的数据源：两个只读端点（契约 §13）。
 *
 * 请求节奏是刻意的：进页面**一次请求**拿 `/api/stack`——它既给档位清单
 * （availableStacks）又给这个档位的计划，省掉一次往返；现状 `/api/stack/status`
 * 单独拉（它是真探测：PATH / systemctl / docker / 端口 / 固定 argv，daemon 侧有
 * 10 秒缓存）。切档位 = 再拉一次 plan + status；**不挂轮询**。
 *
 * 失败分类复用 failures.ts 的口径（401 / 连不上 / 403 各有各的说法），只额外拆出
 * 装配特有的几种：404（旧 daemon / 未知档位 / 一个档位都没有）与 400（配方不合法）。 */

/** 契约 §13 的配方版本：不认识就不渲染，不猜、不降级 */
const STACK_SCHEMA_VERSION = 1

export type StackFailureKind = FailureKind | 'old-daemon' | 'unknown-stack' | 'empty-stacks' | 'bad-recipe' | 'contract'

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
  /** `/api/stack`：availableStacks + 生效档位 + 计划 */
  plan: StackSlice<StackPlanResponse>
  /** `/api/stack/status`：逐组件现状 */
  status: StackSlice<StackStatusResponse>
  /** 当前请求的档位 id（以请求参数为准；响应里的 stack.id 才是权威） */
  selected: string | null
  /** availableStacks 为空：不是加载失败，是 recipes 目录里一个档位都没有 */
  empty: boolean
}

const emptySlice = <T,>(): StackSlice<T> => ({ data: null, loading: false, failure: null })

const initial: StackState = {
  plan: emptySlice<StackPlanResponse>(),
  status: emptySlice<StackStatusResponse>(),
  selected: null,
  empty: false,
}

/** 失败 → 人能看懂的一段。plan 与 status 是同一套口径：404/400/连不上各有各的说法 */
function describeStackFailure(err: unknown): StackFailure {
  const settings = loadSettings()
  const message = err instanceof Error ? err.message : String(err)
  const detail = err instanceof ApiError ? err.detail : undefined
  const field = err instanceof ApiError ? err.field : undefined

  if (err instanceof ApiError && err.status === 404) {
    // 三种 404 不能混成一句：旧 daemon 没这个接口 / 没有这个档位 / 一个档位都没有
    switch (classifyStack404(message, detail)) {
      case 'old-daemon':
        return {
          kind: 'old-daemon',
          title: 'daemon 版本较旧，没有装配接口',
          hints: [
            '这台 daemon 不认识 GET /api/stack（返回 404）：它还没升级到带装配接口的版本',
            '升级后这一屏才有内容：换上新的 ai-stationd 二进制，再 systemctl restart ai-stationd',
            '也可以先用 CLI 看同一份数据：ai-stationd stack list / stack plan',
          ],
          message,
          detail,
        }
      case 'empty-stacks':
        return {
          kind: 'empty-stacks',
          title: '没有找到任何档位，检查 daemon 的 recipes 目录',
          hints: [
            'daemon 能加载配方，但一个档位都没有：内置配方应当自带 minimal 与 orca 两档',
            '内置配方在 ai-stationd 二进制里（构建时 embed），用户配方用 --recipes <dir> 或 AI_STATION_RECIPES 追加',
            '核对一下：ai-stationd stack list 在同一台机器上应当列出至少两个档位',
          ],
          message,
          detail,
        }
      default:
        return {
          kind: 'unknown-stack',
          title: 'daemon 不认这个档位',
          hints: [
            '装配接口在，但这次请求的档位它不认识：多半是配方目录刚被改过（用户目录里的 stacks/*.json）',
            '回上面的选择器重新选一个档位；要核对 daemon 到底认哪些档位，跑 ai-stationd stack list',
          ],
          message,
          detail,
        }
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
  /** 切档位：重拉这个档位的 plan + status */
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
  /** 每次请求 +1：晚到的旧响应不许覆盖新选择 */
  const gen = useRef(0)
  const inFlight = useRef(false)
  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  /**
   * 拉一个档位：`id` 省略 = 让 daemon 用默认档，响应里的 `stack.id` 是权威。
   * plan 与 status 各自独立收尾：status 探测慢或失败，不该把已经拿到的计划抹掉。
   */
  const load = useCallback(async (id?: string) => {
    if (inFlight.current) return
    inFlight.current = true
    const settings = loadSettings()
    const myGen = ++gen.current
    const client = new StationClient(settings)

    setState((s) => ({
      ...s,
      plan: { ...s.plan, loading: true, failure: null },
      status: { ...s.status, loading: true, failure: null },
    }))

    let plan: StackPlanResponse | null = null
    try {
      const data = await client.stackPlan(id)
      if (!mounted.current || myGen !== gen.current) return
      if (data.generator && data.generator.schemaVersion !== STACK_SCHEMA_VERSION) {
        setState((s) => ({
          ...s,
          plan: { data: null, loading: false, failure: contractFailure(data.generator) },
          status: { data: null, loading: false, failure: null },
          empty: false,
        }))
        return
      }
      plan = data
      const stacks = data.availableStacks ?? []
      setState((s) => ({
        ...s,
        plan: { data, loading: false, failure: null },
        selected: data.stack.id || (stacks.find((x) => x.isDefault)?.id ?? null),
        empty: stacks.length === 0,
      }))
    } catch (err) {
      if (!mounted.current || myGen !== gen.current) return
      const failure = describeStackFailure(err)
      setState((s) => ({
        ...s,
        plan: { data: null, loading: false, failure },
        status: { data: null, loading: false, failure: null },
        // 一个档位都没有也是 404（默认档都不存在），这时选择器没有东西可选
        empty: failure.kind === 'empty-stacks',
      }))
      inFlight.current = false
      return
    }

    // 计划拿到了：现状单独拉（第二个请求，且只有这一个后续请求）
    if (!plan) {
      inFlight.current = false
      return
    }
    const statusId = plan.stack.id
    try {
      const data = await client.stackStatus(statusId)
      if (!mounted.current || myGen !== gen.current) return
      setState((s) => ({ ...s, status: { data, loading: false, failure: null } }))
    } catch (err) {
      if (!mounted.current || myGen !== gen.current) return
      setState((s) => ({
        ...s,
        status: { data: null, loading: false, failure: describeStackFailure(err) },
      }))
    } finally {
      inFlight.current = false
    }
  }, [])

  const select = useCallback(
    (id: string) => {
      setState((s) => (s.selected === id ? s : { ...s, selected: id }))
      void load(id)
    },
    [load],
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
      inFlight.current = false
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
