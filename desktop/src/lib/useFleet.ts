import { useCallback, useEffect, useRef, useState } from 'react'
import { StationClient, type Settings } from '../api/client'
import type { Health, Overview, SelftestResult } from '../api/types'
import type { Station } from './stations'

/* 多站聚合：把书签里的每台工作站并发探一遍，给「一屏看全部」用。
   只读（health + overview），自检要用户显式点，避免同时触发 N 台跑 12 秒的命令。 */

export type FleetStatus = 'loading' | 'ok' | 'warn' | 'offline'

export type FleetRow = {
  station: Station
  status: FleetStatus
  health?: Health
  overview?: Overview
  selftest?: Pick<SelftestResult, 'passed' | 'failed' | 'skipped' | 'available' | 'reason'> | null
  error?: string
  checkedAt?: number
}

const toSettings = (s: Station): Settings => ({
  baseUrl: s.baseUrl,
  token: s.token,
  forceMock: false,
  localOnly: false,
})

function judge(overview?: Overview): FleetStatus {
  if (!overview) return 'warn'
  const { servicesTotal, servicesHealthy, selftestPassed, selftestTotal } = overview.summary
  const servicesBad = servicesTotal > 0 && servicesHealthy < servicesTotal
  const selftestBad = selftestTotal > 0 && selftestPassed < selftestTotal
  return servicesBad || selftestBad ? 'warn' : 'ok'
}

export function useFleet(stations: Station[]) {
  const [rows, setRows] = useState<FleetRow[]>([])
  const [refreshing, setRefreshing] = useState(false)
  const inFlight = useRef(false)

  const refresh = useCallback(async () => {
    if (inFlight.current) return
    inFlight.current = true
    setRefreshing(true)
    setRows((prev) =>
      stations.map((station) => {
        const old = prev.find((r) => r.station.id === station.id)
        return old ? { ...old, station } : { station, status: 'loading' as FleetStatus }
      }),
    )
    const results = await Promise.all(
      stations.map(async (station) => {
        const client = new StationClient(toSettings(station))
        try {
          const [health, overview] = await Promise.all([client.health(), client.overview()])
          return { station, status: judge(overview), health, overview, checkedAt: Date.now() } as FleetRow
        } catch (err) {
          return {
            station,
            status: 'offline' as FleetStatus,
            error: err instanceof Error ? err.message : '连接失败',
            checkedAt: Date.now(),
          } as FleetRow
        }
      }),
    )
    setRows(results)
    setRefreshing(false)
    inFlight.current = false
  }, [stations])

  useEffect(() => {
    void refresh()
    const timer = window.setInterval(() => void refresh(), 30_000)
    return () => window.clearInterval(timer)
  }, [refresh])

  /** 对某台（或全部）显式跑一次自检；返回结果写回对应行。 */
  const runSelftest = useCallback(
    async (stationId?: string) => {
      const targets = stationId ? rows.filter((r) => r.station.id === stationId) : rows
      await Promise.all(
        targets.map(async (row) => {
          try {
            const res = await new StationClient(toSettings(row.station)).runSelftest()
            setRows((prev) =>
              prev.map((r) =>
                r.station.id === row.station.id
                  ? {
                      ...r,
                      selftest: {
                        passed: res.passed,
                        failed: res.failed,
                        skipped: res.skipped,
                        available: res.available,
                        reason: res.reason,
                      },
                    }
                  : r,
              ),
            )
          } catch {
            setRows((prev) =>
              prev.map((r) => (r.station.id === row.station.id ? { ...r, status: 'offline' } : r)),
            )
          }
        }),
      )
    },
    [rows],
  )

  const online = rows.filter((r) => r.status === 'ok' || r.status === 'warn').length
  return { rows, refresh, refreshing, runSelftest, online }
}
