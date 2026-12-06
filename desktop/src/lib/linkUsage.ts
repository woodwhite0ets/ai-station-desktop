import type { LinkItem } from '../api/types'

/* 入口使用频率：只记在本机（localStorage），不上报、不同步。
   目的就一个——常点的入口自己往前排，不让人每次都找。 */

export type Usage = { count: number; last: number }
export type UsageMap = Record<string, Usage>

const KEY = 'ai-station.link.usage'
const MAX_ENTRIES = 200

export function loadUsage(): UsageMap {
  try {
    const raw = localStorage.getItem(KEY)
    if (!raw) return {}
    const parsed = JSON.parse(raw) as UsageMap
    return parsed && typeof parsed === 'object' ? parsed : {}
  } catch {
    return {}
  }
}

export function bumpUsage(id: string): UsageMap {
  const map = loadUsage()
  const prev = map[id]
  map[id] = { count: (prev?.count ?? 0) + 1, last: Date.now() }
  // 防止无限增长：条目多了就砍掉最少用的
  const entries = Object.entries(map)
  if (entries.length > MAX_ENTRIES) {
    entries
      .sort((a, b) => (a[1].count - b[1].count) || (a[1].last - b[1].last))
      .slice(0, entries.length - MAX_ENTRIES)
      .forEach(([k]) => delete map[k])
  }
  try {
    localStorage.setItem(KEY, JSON.stringify(map))
  } catch {
    /* 隐私模式忽略 */
  }
  return map
}

/** 稳定的「常用优先」排序：点击数降序 → 最近使用降序 → 保持原顺序。 */
export function sortByUsage(items: LinkItem[], usage: UsageMap): LinkItem[] {
  return [...items].sort((a, b) => {
    const ua = usage[a.id]
    const ub = usage[b.id]
    const ca = ua?.count ?? 0
    const cb = ub?.count ?? 0
    if (ca !== cb) return cb - ca
    const la = ua?.last ?? 0
    const lb = ub?.last ?? 0
    if (la !== lb) return lb - la
    return 0 // 相等时保持配置里的顺序（Array.sort 稳定）
  })
}
