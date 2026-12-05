import { useEffect, useMemo, useRef, useState } from 'react'
import {
  Activity, Book, Box, ChartLine, Cpu, Database, GitBranch, Globe, Link2,
  Monitor, Network, Plus, Server, Shield, Terminal, Check, Pencil, Trash2,
} from 'lucide-react'
import type { LinksFile, LinkItem } from '../api/types'
import { LinkEditor, type Draft } from './LinkEditor'
import { StatusDot, type DotState } from './StatusDot'
import type { LinkProbe } from '../lib/useLinkHealth'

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

export function openExternal(url: string) {
  // Tauri 2 外壳里走原生 opener；纯 Web 预览走新标签页。
  const tauri = (window as unknown as { __TAURI__?: { opener?: { openUrl?: (u: string) => Promise<void> } } }).__TAURI__
  if (tauri?.opener?.openUrl) {
    void tauri.opener.openUrl(url)
    return
  }
  window.open(url, '_blank', 'noopener,noreferrer')
}

export function QuickLinks({
  links,
  mode,
  probes,
  canOpen,
  onSave,
}: {
  links: LinksFile
  mode: 'live' | 'mock'
  probes: Record<string, LinkProbe>
  canOpen: boolean
  onSave: (next: LinksFile) => void
}) {
  const [editing, setEditing] = useState(false)
  const [draft, setDraft] = useState<Draft | null>(null)
  const dragRef = useRef<{ groupId: string; index: number } | null>(null)
  const [dragOver, setDragOver] = useState<string | null>(null)

  const flat = useMemo(
    () =>
      links.groups.flatMap((g) =>
        g.items.map((item) => ({ groupId: g.id, item })),
      ),
    [links],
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
          <span className="meta hidden sm:inline">
            {mode === 'mock' ? '离线预览 · 改动存本地' : '已同步 daemon'}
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
            disabled={links.groups.length === 0}
            title={links.groups.length === 0 ? 'daemon 返回的配置里没有分组' : '添加链接'}
            onClick={() => setDraft({ id: '', groupId: links.groups[0]?.id ?? '', name: '', url: '', icon: 'link' })}
          >
            <Plus size={12} /> 添加
          </button>
        </div>
      </header>

      <div className="space-y-5 px-4 py-4">
        {links.groups.length === 0 ? (
          <p className="hatch border border-dashed border-line-2 px-4 py-8 text-center text-[12px] leading-relaxed text-faint">
            daemon 返回的配置里没有分组。
            <br />
            <span className="mono text-[10.5px] text-line-3">
              检查 daemon 启动日志里的「链接 / 样例」两个路径是否指到了 config/links.example.json
            </span>
          </p>
        ) : null}
        {links.groups.map((group) => (
          <div key={group.id}>
            <div className="mb-2 flex items-baseline gap-3">
              <h3 className="mono text-[11px] tracking-[0.16em] text-muted">{group.title}</h3>
              <span className="h-px flex-1 bg-line" />
              <span className="meta text-line-3">{String(group.items.length).padStart(2, '0')}</span>
            </div>

            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 xl:grid-cols-4">
              {group.items.map((item, index) => {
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
                        if (!editing && canOpen) openExternal(item.url)
                      }}
                      draggable={false}
                      className="scan-line relative block px-3 py-3"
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
                      <p className="mt-1.5 line-clamp-2 min-h-[2.6em] text-[11.5px] leading-[1.55] text-faint">
                        {item.desc ?? item.url.replace(/^https?:\/\//, '')}
                      </p>
                      <div className="mt-2 flex items-center justify-between">
                        <span className="mono text-[10px] tracking-[0.1em] text-line-3">
                          {item.url.replace(/^https?:\/\//, '').split('/')[0]}
                        </span>
                        {item.shortcut ? (
                          <span className="mono border border-line px-1.5 py-0.5 text-[10px] text-faint">
                            {item.shortcut}
                          </span>
                        ) : null}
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

              {editing ? (
                <button
                  className="hatch flex min-h-[92px] items-center justify-center gap-1.5 border border-dashed border-line-2 text-[12px] text-faint hover:border-line-3 hover:text-ink"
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
