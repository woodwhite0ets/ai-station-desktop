import { useEffect, useState } from 'react'
import type { LinkItem } from '../api/types'

export type LinkProbe = 'ok' | 'fail' | 'skip'

/* 网页探活：浏览器里对同源以外只能发 no-cors 请求，
   能解析并连上就算在线（拿不到状态码），域名解析失败/超时算离线。
   Mock 预览模式不探活（不打外网、也不假装绿灯），统一显示为未探活。 */

const PROBE_TIMEOUT = 4000
const CACHE_TTL = 30_000

const cache = new Map<string, { at: number; value: LinkProbe }>()

async function probeUrl(url: string): Promise<LinkProbe> {
  const hit = cache.get(url)
  if (hit && Date.now() - hit.at < CACHE_TTL) return hit.value

  // https 页面里探测 http 目标会被浏览器当混合内容直接拦掉，
  // 那不是「服务挂了」，所以标成未探活，别误导成红灯。
  if (typeof window !== 'undefined' && window.location.protocol === 'https:' && url.startsWith('http://')) {
    cache.set(url, { at: Date.now(), value: 'skip' })
    return 'skip'
  }

  const controller = new AbortController()
  const timer = window.setTimeout(() => controller.abort(), PROBE_TIMEOUT)
  let value: LinkProbe = 'fail'
  try {
    await fetch(url, { method: 'GET', mode: 'no-cors', cache: 'no-store', signal: controller.signal })
    value = 'ok'
  } catch {
    value = 'fail'
  } finally {
    window.clearTimeout(timer)
  }
  cache.set(url, { at: Date.now(), value })
  return value
}

export function useLinkHealth(items: LinkItem[], enabled: boolean) {
  const [probes, setProbes] = useState<Record<string, LinkProbe>>({})

  useEffect(() => {
    if (!enabled) {
      setProbes(Object.fromEntries(items.map((it) => [it.id, 'skip' as LinkProbe])))
      return
    }
    let cancelled = false
    const queue = [...items]
    setProbes((prev) => {
      const next: Record<string, LinkProbe> = {}
      for (const it of items) next[it.id] = prev[it.id] ?? 'skip'
      return next
    })

    const worker = async () => {
      while (queue.length && !cancelled) {
        const item = queue.shift()
        if (!item) break
        const target = item.healthUrl || item.url
        const value = await probeUrl(target)
        if (cancelled) return
        setProbes((prev) => ({ ...prev, [item.id]: value }))
      }
    }
    void Promise.all([worker(), worker(), worker()])

    return () => {
      cancelled = true
    }
  }, [items, enabled])

  return probes
}
