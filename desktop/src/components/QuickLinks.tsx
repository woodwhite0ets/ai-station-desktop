import { useEffect, useMemo, useRef, useState } from 'react'
import {
  Activity, Book, Box, ChartLine, Cpu, Database, GitBranch, Globe, Link2,
  Monitor, Network, Plus, Server, Shield, Terminal, Check, Pencil, Trash2,
} from 'lucide-react'
import type { LinksFile, LinkItem, ServiceItem } from '../api/types'
import { openExternalUrl } from '../lib/tauri'
import { LinkEditor, type Draft } from './LinkEditor'
import { StatusDot, type DotState } from './StatusDot'
import type { LinkProbe } from '../lib/useLinkHealth'
import { bumpUsage, loadUsage, sortByUsage, type UsageMap } from '../lib/linkUsage'

const ICON_MAP: Record<string, typeof Terminal> = {
  terminal: Terminal,
  cpu: Cpu,
  activity: Activity,
  globe: Globe,
  'git-branch': GitBranch,
  shield: Shield,
  database: Database,
  server: Server,
  network: Network,
  monitor: Monitor,
  box: Box,
  book: Book,
  chart: ChartLine,
  link: Link2,
}

const PROBE_TO_DOT: Record<LinkProbe, DotState> = { ok: 'ok', fail: 'fail', skip: 'skip' }

// 一个分组先摆 8 张，再多就折叠——启动台是「常用入口」，不是资源清单
const GROUP_LIMIT = 8

export function openExternal(url: string) {
  // Tauri 2 外壳走原生 opener；纯 Web 预览回退新标签页（见 lib/tauri.ts）。
  void openExternalUrl(url)
}

// 从服务清单里挑一个像样的图标；挑不到就用通用链接图标。
function guessIcon(svc: ServiceItem): string {
  const key = `${svc.id} ${svc.desc}`.toLowerCase()
  if (/monitor|hwmon|温度|硬件/.test(key)) return 'monitor'
  if (/gateway|model|模型|网关/.test(key)) return 'cpu'
  if (/workbench|agent|terminal|工作台/.test(key)) return 'terminal'
  if (/db|database|数据库|postgres|redis/.test(key)) return 'database'
  if (/proxy|nginx|caddy|反代/.test(key)) return 'network'
  if (/backup|备份/.test(key)) return 'box'
  return 'link'
}

export function QuickLinks({
  links,
  mode,
  probes,
  canOpen,
  onSave,
  services,
  stationHost,
}: {
  links: LinksFile
  mode: 'live' | 'mock' | 'local'
  probes: Record<string, LinkProbe>
  canOpen: boolean
  onSave: (next: LinksFile) => void
  services: ServiceItem[]
  stationHost: string
}) {
  const [hint, setHint] = useState<string | null>(null)
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})
  // 常用优先（默认开）；关掉就回到配置里的顺序
  const [usageFirst, setUsageFirst] = useState(() => localStorage.getItem('ai-station.usageFirst') !== '0')
  // 排序用「快照」：点击只落盘计数，不立刻重排——否则卡片会在鼠标底下跳走。
  // 下次进入/切换数据时再按最新计数排序。
  const [usage, setUsage] = useState<UsageMap>(() => loadUsage())

  useEffect(() => {
    if (usageFirst) setUsage(loadUsage())
  }, [links, usageFirst])
  const emptyGroup = (): LinksFile => ({
    groups: [{ id: 'local', title: '本机入口', items: [] }],
  })

  // 没有域名也能量产入口：服务清单里每个有端口的服务 → http://<主机>:<端口>
  const generateFromServices = () => {
    const base = links.groups.length > 0 ? links : emptyGroup()
    const existing = new Set(base.groups.flatMap((g) => g.items.map((it) => it.url)))
    const host = stationHost || 'localhost'
    // 一个服务一张卡：多个端口时选一个网页端口，别把 nginx 的 8 个端口都列出来
    const preferred = [443, 80, 3000, 8080, 8000, 5000, 5173]
    const proposals: LinkItem[] = []
    const seenUrl = new Set(existing)
    for (const svc of services) {
      const ports = [...new Set(svc.ports)]
      if (ports.length === 0) continue
      const port = preferred.find((p) => ports.includes(p)) ?? ports[0]
      const url =
        port === 443 ? `https://${host}` : port === 80 ? `http://${host}` : `http://${host}:${port}`
      if (seenUrl.has(url)) continue
      seenUrl.add(url)
      proposals.push({
        id: svc.id,
        name: svc.id,
        url,
        icon: guessIcon(svc),
        desc: `${svc.desc || svc.unit || '本机服务'} · 端口 ${port}`,
      })
    }
    if (proposals.length === 0) {
      setHint('服务清单里还没有带端口的服务，先手动添加一个。')
      return
    }
    setHint(
      `已生成 ${proposals.length} 个入口；只监听 127.0.0.1 的服务需要反代或隧道才能从别的设备访问，建好后可逐个改。`,
    )
    commit({
      groups: base.groups.map((g, i) =>
        i === 0 ? { ...g, items: [...g.items, ...proposals] } : g,
      ),
    })
  }

  const addManually = () => {
    const base = links.groups.length > 0 ? links : emptyGroup()
    if (base !== links) onSave(base)
    setDraft({ id: '', groupId: base.groups[0].id, name: '', url: '', icon: 'link' })
  }
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState<Draft | null>(null)
  const dragRef = useRef<{ groupId: string; index: number } | null>(null)
  const [dragOver, setDragOver] = useState<string | null>(null)

  // 每组按使用频率排序（关闭开关则保持配置顺序）
  const groupsView = useMemo(
    () =>
      links.groups.map((g) => ({
        ...g,
        items: usageFirst ? sortByUsage(g.items, usage) : g.items,
      })),
    [links, usage, usageFirst],
  )

  const flat = useMemo(
    () => groupsView.flatMap((g) => g.items.map((item) => ({ groupId: g.id, item }))),
    [groupsView],
  )

  // Ctrl/Cmd + 1..9：按扁平顺序打开第 n 个入口
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (!(e.ctrlKey || e.metaKey) || e.altKey) return
      const n = Number(e.key)
      if (!Number.isInteger(n) || n < 1 || n > 9) return
      const target = flat[n - 1]
      if (!target) return
      e.preventDefault()
      openExternal(target.item.url)
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [flat])

  const commit = (next: LinksFile) => {
    onSave(next)
    setEditing(false)
  }

  const removeItem = (groupId: string, id: string) => {
    commit({
      groups: links.groups.map((g) =>
        g.id === groupId ? { ...g, items: g.items.filter((it) => it.id !== id) } : g,
      ),
    })
  }

  const saveDraft = (saved: Draft) => {
    const groups = links.groups.map((g) => {
      const withoutItem = g.items.filter((it) => it.id !== saved.id)
      return { ...g, items: withoutItem }
    })
    const target = groups.find((g) => g.id === saved.groupId) ?? groups[0]
    if (!target) return
    const isExisting = links.groups.some((g) => g.items.some((it) => it.id === saved.id))
    const nextItem: LinkItem = {
      id: saved.id,
      name: saved.name,
      url: saved.url,
      icon: saved.icon,
      desc: saved.desc,
      healthUrl: saved.healthUrl,
      shortcut: saved.shortcut,
    }
    if (isExisting) {
      // 编辑保持原位置（除非换了分组，那就追加到目标分组末尾）
      const sameGroup = links.groups.find((g) => g.id === saved.groupId)?.items.some((it) => it.id === saved.id)
      if (sameGroup) {
        commit({
          groups: links.groups.map((g) =>
            g.id === saved.groupId
              ? { ...g, items: g.items.map((it) => (it.id === saved.id ? nextItem : it)) }
              : g,
          ),
        })
        return
      }
    }
    commit({
      groups: groups.map((g) =>
        g.id === target.id ? { ...g, items: [...g.items, nextItem] } : g,
      ),
    })
  }

  const reorder = (groupId: string, from: number, to: number) => {
    if (from === to) return
    commit({
      groups: links.groups.map((g) => {
        if (g.id !== groupId) return g
        const items = [...g.items]
        const [moved] = items.splice(from, 1)
        items.splice(to, 0, moved)
        return { ...g, items }
      }),
    })
  }

  return (
    <section className="crop relative border border-line bg-panel">
      <header className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-2 border-b border-line px-4 py-2.5">
        <div className="flex items-baseline gap-3">
          <span className="meta text-line-3">00</span>
          <h2 className="font-serif text-[15px] font-light tracking-[0.03em] text-ink">常用网页启动台</h2>
          <span className="meta">QUICK LINKS</span>
        </div>
        <div className="flex items-center gap-2">
          <button
            onClick={() => {
              const next = !usageFirst
              setUsageFirst(next)
              localStorage.setItem('ai-station.usageFirst', next ? '1' : '0')
            }}
            className={`meta hidden sm:inline hover:text-ink ${usageFirst ? 'text-accent' : ''}`}
            title="按点击次数排序；关掉则是配置里的顺序"
          >
            {usageFirst ? '常用优先' : '配置顺序'}
          </button>
          <span className="meta hidden sm:inline">
            {mode === 'live'
              ? '已同步 daemon'
              : mode === 'local'
                ? '本机保存（未连工作站）'
                : '离线预览 · 改动存本地'}
          </span>
          <button
            className={`cut border px-2.5 py-1 text-[12px] transition-colors ${
              editing
                ? 'border-ok-line bg-ok-dim text-ok'
                : 'border-line-2 text-muted hover:border-line-3 hover:text-ink'
            }`}
            onClick={() => setEditing((v) => !v)}
          >
            {editing ? (
              <span className="flex items-center gap-1.5">
                <Check size={12} /> 完成
              </span>
            ) : (
              <span className="flex items-center gap-1.5">
                <Pencil size={12} /> 编辑
              </span>
            )}
          </button>
          <button
            className="cut flex items-center gap-1.5 border border-line-2 px-2.5 py-1 text-[12px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-40"
            title="添加链接"
            onClick={addManually}
          >
            <Plus size={12} /> 添加
          </button>
        </div>
      </header>

      <div className="space-y-5 px-4 py-4">
        {links.groups.length === 0 ? (
          <div className="hatch border border-dashed border-line-2 px-4 py-9 text-center">
            <p className="font-serif text-[13.5px] font-light text-ink">还没有网页入口</p>
            <p className="meta mt-2 leading-relaxed">
              没有域名也能用：服务清单里带端口的服务可以一键生成 <span className="text-accent">http://主机:端口</span> 形式的入口
            </p>
            <div className="mt-4 flex flex-wrap items-center justify-center gap-2">
              <button
                className="cut bg-accent px-3 py-1.5 text-[12px] text-ground hover:bg-white"
                onClick={generateFromServices}
              >
                从本机服务生成入口
              </button>
              <button
                className="cut border border-line-2 px-3 py-1.5 text-[12px] text-muted hover:border-line-3 hover:text-ink"
                onClick={addManually}
              >
                手动添加
              </button>
            </div>
            {hint ? <p className="mono mt-3 text-[10.5px] text-warn">{hint}</p> : null}
          </div>
        ) : null}
        {groupsView.map((group) => (
          <div key={group.id}>
            <div className="mb-2 flex items-baseline gap-3">
              <h3 className="mono text-[11px] tracking-[0.16em] text-muted">{group.title}</h3>
              <span className="h-px flex-1 bg-line" />
              <span className="meta text-line-3">{String(group.items.length).padStart(2, '0')}</span>
            </div>

            {group.items.length === 0 && !editing ? (
              <div className="mb-2 flex flex-wrap items-center gap-2 border border-dashed border-line-2 px-3 py-2.5">
                <span className="meta">这个分组还是空的</span>
                <button
                  className="cut border border-line-2 px-2 py-0.5 text-[11.5px] text-muted hover:border-line-3 hover:text-ink"
                  onClick={generateFromServices}
                >
                  从本机服务生成
                </button>
                <button
                  className="cut border border-line-2 px-2 py-0.5 text-[11.5px] text-muted hover:border-line-3 hover:text-ink"
                  onClick={addManually}
                >
                  手动添加
                </button>
                {hint ? <span className="mono text-[10.5px] text-warn">{hint}</span> : null}
              </div>
            ) : null}

            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 xl:grid-cols-4">
              {(expanded[group.id] ? group.items : group.items.slice(0, GROUP_LIMIT)).map((item, index) => {
                const Icon = ICON_MAP[item.icon ?? 'link'] ?? Link2
                const probe = probes[item.id] ?? 'skip'
                const isDragTarget = dragOver === `${group.id}:${index}`
                return (
                  <article
                    key={item.id}
                    draggable={editing}
                    onDragStart={() => (dragRef.current = { groupId: group.id, index })}
                    onDragOver={(e) => {
                      if (!editing) return
                      e.preventDefault()
                      setDragOver(`${group.id}:${index}`)
                    }}
                    onDragLeave={() => setDragOver(null)}
                    onDrop={(e) => {
                      e.preventDefault()
                      setDragOver(null)
                      const src = dragRef.current
                      dragRef.current = null
                      if (src && src.groupId === group.id) reorder(group.id, src.index, index)
                    }}
                    className={`group relative border bg-panel-2/40 transition-colors ${
                      isDragTarget ? 'border-ok-line' : 'border-line hover:border-line-3'
                    } ${editing ? 'cursor-grab' : ''}`}
                  >
                    <a
                      href={item.url}
                      onClick={(e) => {
                        e.preventDefault()
                        if (editing || !canOpen) return
                        openExternal(item.url)
                        bumpUsage(item.id) // 只记数，排序留给下次进入
                      }}
                      draggable={false}
                      className="scan-line relative block px-3 py-2.5"
                      title={item.url}
                    >
                      <div className="flex items-start justify-between gap-2">
                        <div className="flex items-center gap-2">
                          <Icon size={14} className="mt-0.5 shrink-0 text-accent" strokeWidth={1.5} />
                          <span className="font-serif text-[13.5px] font-light leading-snug text-ink">
                            {item.name}
                          </span>
                        </div>
                        <StatusDot
                          state={PROBE_TO_DOT[probe]}
                          title={probe === 'ok' ? '探活通过' : probe === 'fail' ? '探活失败' : '未探活'}
                        />
                      </div>
                      <p className="mt-1 line-clamp-1 text-[11.5px] leading-[1.5] text-faint" title={item.desc ?? ''}>
                        {item.desc ?? item.url.replace(/^https?:\/\//, '')}
                      </p>
                      <div className="mt-1.5 flex items-center justify-between">
                        <span className="mono text-[10px] tracking-[0.1em] text-line-3">
                          {item.url.replace(/^https?:\/\//, '').split('/')[0]}
                        </span>
                        {(() => {
                          const idx = flat.findIndex((f) => f.item.id === item.id && f.groupId === group.id)
                          const hint = idx >= 0 && idx < 9 ? `Ctrl+${idx + 1}` : item.shortcut
                          return hint ? (
                            <span className="mono border border-line px-1.5 py-0.5 text-[10px] text-faint">
                              {hint}
                            </span>
                          ) : null
                        })()}
                      </div>
                    </a>

                    {editing ? (
                      <div className="absolute right-1.5 top-1.5 flex gap-1">
                        <button
                          className="border border-line bg-ground/90 p-1 text-muted hover:border-line-3 hover:text-ink"
                          title="编辑"
                          onClick={() => setDraft({ ...item, groupId: group.id })}
                        >
                          <Pencil size={11} />
                        </button>
                        <button
                          className="border border-line bg-ground/90 p-1 text-muted hover:border-err hover:text-err"
                          title="删除"
                          onClick={() => removeItem(group.id, item.id)}
                        >
                          <Trash2 size={11} />
                        </button>
                      </div>
                    ) : null}
                  </article>
                )
              })}

              {!editing && group.items.length > GROUP_LIMIT ? (
                <button
                  onClick={() => setExpanded((e) => ({ ...e, [group.id]: !e[group.id] }))}
                  className="hatch flex min-h-[76px] flex-col items-center justify-center gap-1 border border-dashed border-line-2 text-[12px] text-faint hover:border-line-3 hover:text-ink"
                >
                  {expanded[group.id] ? '收起' : `还有 ${group.items.length - GROUP_LIMIT} 个`}
                  <span className="mono text-[10px] text-line-3">
                    {expanded[group.id] ? '只显示常用' : '展开全部'}
                  </span>
                </button>
              ) : null}

              {editing ? (
                <button
                  className="hatch flex min-h-[76px] items-center justify-center gap-1.5 border border-dashed border-line-2 text-[12px] text-faint hover:border-line-3 hover:text-ink"
                  onClick={() => setDraft({ id: '', groupId: group.id, name: '', url: '', icon: 'link' })}
                >
                  <Plus size={12} /> 添加到「{group.title}」
                </button>
              ) : null}
            </div>
          </div>
        ))}
      </div>

      {draft ? (
        <LinkEditor
          draft={draft}
          groups={links.groups.map((g) => ({ id: g.id, title: g.title }))}
          onCancel={() => setDraft(null)}
          onSave={(next) => {
            saveDraft(next)
            setDraft(null)
          }}
        />
      ) : null}
    </section>
  )
}
