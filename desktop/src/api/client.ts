import type {
  Health,
  LinksFile,
  Overview,
  SelftestResult,
  ServicesResponse,
  WireguardStatus,
} from './types'

/* 与 daemon 的唯一通道。地址/令牌只从本地设置读取，源码里没有任何真实地址。 */

const SETTINGS_KEY = 'ai-station.settings'

export type Settings = { baseUrl: string; token: string; forceMock: boolean }

const isRemoteWeb =
  typeof window !== 'undefined' &&
  (window.location.protocol === 'http:' || window.location.protocol === 'https:') &&
  window.location.hostname !== '127.0.0.1' &&
  window.location.hostname !== 'localhost'

export const defaultSettings: Settings = {
  baseUrl: isRemoteWeb ? '' : 'http://127.0.0.1:7777',
  token: '',
  forceMock: false,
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
    }
  } catch {
    return { ...defaultSettings }
  }
}

export function saveSettings(s: Settings) {
  localStorage.setItem(SETTINGS_KEY, JSON.stringify(s))
}

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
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
      const res = await fetch(`${base}${path}`, {
        ...init,
        headers,
        signal: controller.signal,
      })
      if (!res.ok) {
        let message = `HTTP ${res.status}`
        try {
          const body = (await res.json()) as { error?: string }
          if (body?.error) message = body.error
        } catch {
          /* 保留状态码文案 */
        }
        throw new ApiError(message, res.status)
      }
      return (await res.json()) as T
    } finally {
      window.clearTimeout(timer)
    }
  }

  health() {
    return this.request<Health>('/api/health')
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

  links() {
    return this.request<LinksFile>('/api/links')
  }

  putLinks(file: LinksFile) {
    return this.request<LinksFile>('/api/links', {
      method: 'PUT',
      body: JSON.stringify(file),
    })
  }
}
