import { isTauri, nativeFetch } from '../lib/tauri'
import type {
  ActionRunResult,
  ActionsResponse,
  DoctorResponse,
  Health,
  LinksFile,
  ManifestFile,
  ManifestSaveResult,
  ManifestService,
  Overview,
  SelftestResult,
  ServiceLogs,
  StackListResponse,
  StackPlanResponse,
  StackStatusResponse,
  ToolsResponse,
  ServicesResponse,
  WireguardStatus,
} from './types'

/* 与 daemon 的唯一通道。地址/令牌只从本地设置读取，源码里没有任何真实地址。 */

const SETTINGS_KEY = 'ai-station.settings'

export type Settings = {
  baseUrl: string
  token: string
  forceMock: boolean
  /** 只在本机当启动台用：不连工作站、不显示任何假指标 */
  localOnly: boolean
}

/* 默认永远是同源（空字符串）：所有环境都按 /api/... 请求。
   本机开发由 vite 的 /api 代理转到 daemon；部署由 nginx 反代；
   Tauri 外壳或跨机直连时，由用户在设置里填完整地址（源码不写死任何 host:port）。 */
export const defaultSettings: Settings = {
  baseUrl: '',
  token: '',
  forceMock: false,
  localOnly: false,
}

export function loadSettings(): Settings {
  try {
    const raw = localStorage.getItem(SETTINGS_KEY)
    if (!raw) return { ...defaultSettings }
    const parsed = JSON.parse(raw) as Partial<Settings>
    return {
      // 空字符串是合法值：表示同源（由反代把 /api 转给 daemon）。
      baseUrl: typeof parsed.baseUrl === 'string' ? parsed.baseUrl : defaultSettings.baseUrl,
      token: typeof parsed.token === 'string' ? parsed.token : '',
      forceMock: parsed.forceMock === true,
      localOnly: parsed.localOnly === true,
    }
  } catch {
    return { ...defaultSettings }
  }
}

export function saveSettings(s: Settings) {
  localStorage.setItem(SETTINGS_KEY, JSON.stringify(s))
}

/* 可达性探测：跨域 404/401 没有 CORS 头时，fetch 只会报 "Failed to fetch"，
   和真正的「连不上」混在一起。用 no-cors 再试一次：能拿到响应（哪怕不透明）
   就说明主机可达，问题在接口/CORS，而不是网络。 */
async function reachableNoCors(url: string): Promise<boolean> {
  try {
    const controller = new AbortController()
    const timer = window.setTimeout(() => controller.abort(), 3000)
    try {
      await fetch(url, { mode: 'no-cors', cache: 'no-store', signal: controller.signal })
      return true
    } finally {
      window.clearTimeout(timer)
    }
  } catch {
    return false
  }
}

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    /** 400 时后端会带 field（如 services[1].id），用来高亮具体输入框 */
    readonly field?: string,
    /** 契约约定的 {"error":"一句话","detail":"为什么，怎么办"} 里那句人话 */
    readonly detail?: string,
  ) {
    super(message)
    this.name = 'ApiError'
  }
}

export class StationClient {
  constructor(private readonly settings: Settings) {}

  private async request<T>(path: string, init?: RequestInit, timeoutMs = 8000): Promise<T> {
    const headers = new Headers(init?.headers)
    if (this.settings.token) headers.set('Authorization', `Bearer ${this.settings.token}`)
    if (init?.body) headers.set('Content-Type', 'application/json')

    const controller = new AbortController()
    const timer = window.setTimeout(() => controller.abort(), timeoutMs)
    try {
      // baseUrl 留空时按同源相对路径请求：nginx 反代 /api 到 daemon 的部署形态因此不需要 CORS。
      const base = this.settings.baseUrl.trim().replace(/\/$/, '')
      if (!base && isTauri) {
        throw new ApiError('安装版还没填工作站地址：设置里填 https://你的域名 或 http://内网IP:端口', 0)
      }
      // https 页面调 http 接口会被浏览器当混合内容拦掉，提前说清楚
      if (
        !isTauri &&
        typeof window !== 'undefined' &&
        window.location.protocol === 'https:' &&
        base.startsWith('http://')
      ) {
        throw new ApiError(`混合内容被拦：当前页面是 https，接口是 http（${base}）`, 0)
      }
      // Tauri 外壳里用 Rust 侧请求（http 插件）：daemon 不需要为桌面端开放任何 Origin。
      let res: Response
      try {
        res = isTauri
        ? await Promise.race([
            nativeFetch(`${base}${path}`, { ...init, headers }),
            new Promise<never>((_, reject) =>
              window.setTimeout(() => reject(new Error(`请求超时（${timeoutMs}ms）`)), timeoutMs),
            ),
          ])
        : await fetch(`${base}${path}`, {
            ...init,
            headers,
            signal: controller.signal,
          })
      } catch (err) {
        const msg = err instanceof Error ? err.message.toLowerCase() : ''
        const aborted = err instanceof Error && (err.name === 'AbortError' || msg.includes('超时'))
        // 浏览器里跨域探测一下：可达但读不到 → 不是 daemon / 缺 CORS
        if (!isTauri && !aborted) {
          const target = `${base}${path}`
          if (await reachableNoCors(target)) {
            throw new ApiError('目标可达，但没有返回可读的 API 响应（可能不是 daemon，或缺少 CORS 头）', 0)
          }
        }
        throw err
      }
      if (!res.ok) {
        let message = `HTTP ${res.status}`
        let field: string | undefined
        let detail: string | undefined
        try {
          const body = (await res.json()) as { error?: string; field?: string; detail?: string }
          if (body?.error) message = body.error
          if (typeof body?.field === 'string' && body.field) field = body.field
          if (typeof body?.detail === 'string' && body.detail) detail = body.detail
        } catch {
          /* 保留状态码文案 */
        }
        throw new ApiError(message, res.status, field, detail)
      }
      return (await res.json()) as T
    } finally {
      window.clearTimeout(timer)
    }
  }

  health() {
    return this.request<Health>('/api/health')
  }

  /* 体检：daemon 侧 10 秒缓存，探测只读文件与 PATH，不产生子进程；
     慢机器的 /proc 与 PATH 扫描仍可能拖到几秒，给比默认宽松的上限。 */
  doctor() {
    return this.request<DoctorResponse>('/api/doctor', undefined, 20_000)
  }

  /* 动作目录（契约 §11）：只读、不产生子进程。running 非空时界面禁用所有按钮。 */
  actions() {
    return this.request<ActionsResponse>('/api/actions', undefined, 15_000)
  }

  /* 执行一个动作。请求体只能是 {"confirm": true}：契约原样只认这一个字段，其它一律忽略。
     超时给到 320 秒——daemon 的动作总预算 300 秒、http.Server.WriteTimeout 320 秒，
     客户端比服务端先放弃只会让界面「看不到结果」而 apt-get 还在跑。 */
  runAction(id: string) {
    return this.request<ActionRunResult>(
      `/api/actions/${encodeURIComponent(id)}/run`,
      { method: 'POST', body: JSON.stringify({ confirm: true }) },
      320_000,
    )
  }

  overview() {
    return this.request<Overview>('/api/overview')
  }

  services() {
    return this.request<ServicesResponse>('/api/services')
  }

  wireguard() {
    return this.request<WireguardStatus>('/api/wireguard')
  }

  // 自检首次会真的跑一遍（本机约 12s，慢的机器更久），单独给宽松超时。
  selftest() {
    return this.request<SelftestResult>('/api/selftest', undefined, 200_000)
  }

  runSelftest() {
    return this.request<SelftestResult>('/api/selftest/run', { method: 'POST' }, 200_000)
  }

  tools() {
    return this.request<ToolsResponse>('/api/tools', undefined, 20_000)
  }

  serviceLogs(id: string, lines = 50) {
    return this.request<ServiceLogs>(`/api/services/${encodeURIComponent(id)}/logs?lines=${lines}`)
  }

  restartService(id: string) {
    return this.request<{ ok: boolean; id: string; reason?: string }>(
      `/api/services/${encodeURIComponent(id)}/restart`,
      { method: 'POST' },
      20_000,
    )
  }

  links() {
    return this.request<LinksFile>('/api/links')
  }

  putLinks(file: LinksFile) {
    return this.request<LinksFile>('/api/links', {
      method: 'PUT',
      body: JSON.stringify(file),
    })
  }

  /** 服务清单：GET 拿磁盘上的清单 + 是否可写，PUT 全量覆盖（后端负责校验与备份）。 */
  getManifest() {
    return this.request<ManifestFile>('/api/manifest')
  }

  putManifest(services: ManifestService[]) {
    return this.request<ManifestSaveResult>(
      '/api/manifest',
      { method: 'PUT', body: JSON.stringify({ services }) },
      15_000,
    )
  }

  /* 装配（契约 §13）：三个端点全部只读，没有 apply。
     清单是纯计算（不探测），status 是探测类（daemon 侧 10 秒缓存），超时给宽一点。 */

  /** 有哪些档位可选：只读配方文件，不探测、不缓存 */
  stackList() {
    return this.request<StackListResponse>('/api/stack/list', undefined, 15_000)
  }

  /** 装配计划：有序步骤 + 代价 + 验收判据；生成它不碰系统 */
  stackPlan(stackId: string) {
    return this.request<StackPlanResponse>(
      `/api/stack?stack=${encodeURIComponent(stackId)}`,
      undefined,
      20_000,
    )
  }

  /** 逐组件现状 + 验收结论：真探测（PATH / systemctl / docker / 端口 / 固定 argv），比其它 GET 慢 */
  stackStatus(stackId: string) {
    return this.request<StackStatusResponse>(
      `/api/stack/status?stack=${encodeURIComponent(stackId)}`,
      undefined,
      60_000,
    )
  }
}

/* 工作站主机名：用于「从本机服务生成 http://主机:端口」这类入口。
   优先取配置里的地址（Tauri/跨机），否则取当前页面主机（同源反代部署）。 */
export function stationHost(): string {
  const { baseUrl } = loadSettings()
  if (baseUrl) {
    try {
      return new URL(baseUrl).hostname
    } catch {
      /* 非法地址回落到页面主机 */
    }
  }
  if (typeof window !== 'undefined' && window.location.hostname) {
    return window.location.hostname
  }
  return 'localhost'
}
