import { loadSettings, saveSettings } from '../api/client'

/* 多工作站：一个客户端可以记住多台 Linux 工作站，随时切换（ARCHITECTURE §7.2.4）。
   只存本机 localStorage；切换时把选中那台的地址/令牌写进当前设置。 */

export type Station = { id: string; name: string; baseUrl: string; token: string }

const LIST_KEY = 'ai-station.stations'
const ACTIVE_KEY = 'ai-station.station.active'

export function loadStations(): Station[] {
  try {
    const raw = localStorage.getItem(LIST_KEY)
    if (!raw) return []
    const list = JSON.parse(raw) as Station[]
    return Array.isArray(list) ? list : []
  } catch {
    return []
  }
}

export function saveStations(list: Station[]) {
  localStorage.setItem(LIST_KEY, JSON.stringify(list))
}

export function activeStationId(): string | null {
  return localStorage.getItem(ACTIVE_KEY)
}

/** 把当前设置收进列表（首次使用时自动建一条「当前工作站」）。 */
export function ensureCurrentStation(name?: string): Station[] {
  const list = loadStations()
  const s = loadSettings()
  const id = activeStationId()
  if (id && list.some((st) => st.id === id)) return list
  const station: Station = {
    id: `st-${Date.now()}`,
    name: name || (s.baseUrl ? new URL(s.baseUrl).hostname : '当前工作站'),
    baseUrl: s.baseUrl,
    token: s.token,
  }
  const next = [...list, station]
  saveStations(next)
  localStorage.setItem(ACTIVE_KEY, station.id)
  return next
}

export function switchStation(station: Station) {
  saveSettings({ baseUrl: station.baseUrl, token: station.token, forceMock: false, localOnly: false })
  localStorage.setItem(ACTIVE_KEY, station.id)
}
