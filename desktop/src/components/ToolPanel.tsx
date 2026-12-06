import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Check, Download, Loader2, Minus, RefreshCw } from 'lucide-react'
import { Panel } from './Panel'
import { StationClient } from '../api/client'
import type { ToolInfo } from '../api/types'
import type { Station } from '../lib/stations'
import { scanLocalTools } from '../lib/localTools'
import { isTauri } from '../lib/tauri'

/* AI 工具就绪面板
   ------------------------------------------------------------
   机器列表 = 你收藏的工作站 + 本机（安装版才有）。选哪台看哪台，
   每台的扫描结果各自缓存 5 分钟，不再跟着 15 秒轮询一起跑。 */

const GROUP_ORDER: ToolInfo['category'][] = ['agent', 'runtime', 'localmodel', 'dev']
const GROUP_LABEL: Record<ToolInfo['category'], string> = {
  agent: 'AI AGENT',
  runtime: '运行时',
  localmodel: '本地模型',
  dev: '开发工具',
}
const CLIENT_TTL = 5 * 60_000

type Machine = {
  key: string
  name: string
  kind: 'station' | 'local'
  station?: Station
}

type ScanState = {
  items: ToolInfo[] | null
  at: number
  loading: boolean
  error?: string
}

function toSettings(s: Station) {
  return { baseUrl: s.baseUrl, token: s.token, forceMock: false, localOnly: false }
}

export function ToolPanel({
  stations,
  activeStationId,
}: {
  stations: Station[]
  activeStationId: string | null
}) {
  const machines = useMemo<Machine[]>(() => {
    const list: Machine[] = stations.map((s) => ({
      key: s.id,
      name: s.name,
      kind: 'station' as const,
      station: s,
    }))
    if (isTauri) list.push({ key: '__local__', name: '本机（Windows）', kind: 'local' })
    return list
  }, [stations])

  const [selected, setSelected] = useState<string>('')
  const [scans, setScans] = useState<Record<string, ScanState>>({})
  const scansRef = useRef(scans)
  const inflight = useRef<Set<string>>(new Set())
  useEffect(() => {
    scansRef.current = scans
  }, [scans])

  // 默认看当前连接的那台；没有就取列表第一台
  useEffect(() => {
    if (selected && machines.some((m) => m.key === selected)) return
    setSelected(activeStationId && machines.some((m) => m.key === activeStationId) ? activeStationId : (machines[0]?.key ?? ''))
  }, [machines, activeStationId, selected])

  const load = useCallback(async (machine: Machine, force = false) => {
    // 缓存判断和去重都在发请求之前，避免「setState 里返回 prev 但请求照发」的循环
    const cur = scansRef.current[machine.key]
    if (!force && cur?.items && Date.now() - cur.at < CLIENT_TTL) return
    if (inflight.current.has(machine.key)) return
    inflight.current.add(machine.key)
    setScans((prev) => ({
      ...prev,
      [machine.key]: { items: prev[machine.key]?.items ?? null, at: prev[machine.key]?.at ?? 0, loading: true },
    }))
    try {
      const items =
        machine.kind === 'local'
          ? await scanLocalTools(force)
          : await new StationClient(toSettings(machine.station!)).tools().then((r) => r.items)
      if (!items) throw new Error('这台机器没有返回工具清单')
      setScans((prev) => ({ ...prev, [machine.key]: { items, at: Date.now(), loading: false } }))
    } catch (err) {
      setScans((prev) => ({
        ...prev,
        [machine.key]: {
          items: prev[machine.key]?.items ?? null,
          at: prev[machine.key]?.at ?? 0,
          loading: false,
          error: err instanceof Error ? err.message : '扫描失败',
        },
      }))
    } finally {
      inflight.current.delete(machine.key)
    }
  }, [])

  const current = machines.find((m) => m.key === selected)
  const scan = current ? scans[current.key] : undefined
  // 只在「选中的机器」变化时扫描；machines 数组每次渲染都是新引用，不能进依赖
  const currentKey = current?.key ?? ''
  useEffect(() => {
    const machine = machines.find((m) => m.key === currentKey)
    if (machine) void load(machine)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [currentKey, load])

  const items = scan?.items ?? []
  const installed = items.filter((t) => t.installed).length

  return (
    <Panel
      index="04"
      title="AI 工具就绪"
      unit="TOOLCHAIN"
      actions={
        <div className="flex items-center gap-2">
          <span className="meta">
            {items.length > 0 ? `${installed}/${items.length}` : '—'}
          </span>
          <button
            onClick={() => current && void load(current, true)}
            disabled={!current || scan?.loading}
            title="重新扫描这台机器"
            className="text-faint hover:text-ink disabled:opacity-40"
          >
            <RefreshCw size={11} className={scan?.loading ? 'animate-spin' : ''} />
          </button>
        </div>
      }
      bodyClassName="py-3"
    >
      {/* 机器选择：有什么机器就列什么 */}
      <div className="mb-3 flex flex-wrap items-center gap-1.5">
        {machines.map((m) => {
          const act = m.key === selected
          const s = scans[m.key]
          const n = s?.items ? `${s.items.filter((t) => t.installed).length}/${s.items.length}` : ''
          return (
            <button
              key={m.key}
              onClick={() => setSelected(m.key)}
              className={`flex items-center gap-1.5 border px-2 py-0.5 text-[11.5px] transition-colors ${
                act ? 'border-ok-line bg-ok-dim/50 text-ink' : 'border-line text-muted hover:border-line-3 hover:text-ink'
              }`}
            >
              <span className="max-w-[10rem] truncate">{m.name}</span>
              <span className="mono text-[10px] text-line-3">{n || '…'}</span>
            </button>
          )
        })}
        {machines.length === 0 ? (
          <span className="meta">还没有保存任何机器：先在设置里存一条，或在新机器上跑 bootstrap</span>
        ) : null}
      </div>

      {!current ? null : scan?.loading && !scan.items ? (
        <p className="meta flex items-center gap-1.5 py-3">
          <Loader2 size={11} className="animate-spin" /> 正在扫描 {current.name}…
        </p>
      ) : scan?.error && !scan.items ? (
        <p className="mono py-3 text-[11px] text-err">{scan.error}</p>
      ) : (
        <div className="grid grid-cols-1 gap-x-6 gap-y-2 md:grid-cols-2">
          {GROUP_ORDER.map((cat) => {
            const rows = items.filter((t) => t.category === cat)
            if (rows.length === 0) return null
            return (
              <div key={cat}>
                <p className="mono mb-1 text-[9px] tracking-[0.16em] text-line-3">{GROUP_LABEL[cat]}</p>
                <ul>
                  {rows.map((t) => (
                    <li key={t.id} className="flex items-baseline gap-1.5 py-[3px]">
                      <span className="mt-0.5 shrink-0">
                        {t.installed ? (
                          <Check size={11} className="text-ok" strokeWidth={2} />
                        ) : (
                          <Minus size={11} className="text-line-3" />
                        )}
                      </span>
                      <span className={`shrink-0 text-[12px] ${t.installed ? 'text-ink' : 'text-faint'}`}>
                        {t.name}
                      </span>
                      {t.installed ? (
                        <span className="mono ml-auto truncate text-[10.5px] text-muted" title={t.path ?? ''}>
                          {t.version ?? t.note ?? '已安装'}
                        </span>
                      ) : (
                        <span
                          className="mono ml-auto flex items-center gap-1 truncate text-[10px] text-line-3"
                          title={t.hint ?? ''}
                        >
                          <Download size={9} />
                          {t.hint ?? '未安装'}
                        </span>
                      )}
                    </li>
                  ))}
                </ul>
              </div>
            )
          })}
        </div>
      )}

      <p className="meta mt-3 border-t border-line pt-2 text-[10px] leading-relaxed">
        只探测固定名单里的工具（版本用 `--version` 取），不执行自定义命令；每台结果缓存 5 分钟，右上角可手动重扫。
      </p>
    </Panel>
  )
}
