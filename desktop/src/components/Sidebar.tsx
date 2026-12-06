import {
  FolderGit2, Layers, LayoutDashboard, Network, RefreshCw, Settings2, ShieldCheck,
} from 'lucide-react'
import { PixelMark } from '../boot/PixelMark'
import { StatusDot } from './StatusDot'
import { formatUptime } from '../lib/format'

export type PageKey = 'overview' | 'fleet' | 'network' | 'projects' | 'health' | 'settings'

const NAV: { key: PageKey; index: string; label: string; en: string; icon: typeof LayoutDashboard }[] = [
  { key: 'overview', index: '01', label: '驾驶舱', en: 'OVERVIEW', icon: LayoutDashboard },
  { key: 'fleet', index: '02', label: '多站', en: 'FLEET', icon: Layers },
  { key: 'network', index: '03', label: '网络', en: 'NETWORK', icon: Network },
  { key: 'projects', index: '04', label: '项目', en: 'PROJECTS', icon: FolderGit2 },
  { key: 'health', index: '05', label: '自检与备份', en: 'SELFTEST', icon: ShieldCheck },
  { key: 'settings', index: '06', label: '设置', en: 'SETTINGS', icon: Settings2 },
]

export function Sidebar({
  page,
  onNavigate,
  mode,
  hostname,
  uptimeSec,
  version,
  lastSync,
  loading,
  onRefresh,
}: {
  page: PageKey
  onNavigate: (key: PageKey) => void
  mode: 'live' | 'mock' | 'local'
  hostname: string
  uptimeSec: number
  version: string
  lastSync: number | null
  loading: boolean
  onRefresh: () => void
}) {
  return (
    <aside className="flex w-[212px] shrink-0 flex-col border-r border-line bg-ground-2">
      {/* 品牌行：像素标 + mono 字标，与公司站同一套标记口径 */}
      <div className="flex items-center gap-2.5 border-b border-line px-4 py-4">
        <PixelMark height={17} />
        <div className="leading-none">
          <p className="mono text-[11px] tracking-[0.22em] text-ink">AI STATION</p>
          <p className="meta mt-1 text-[9.5px] tracking-[0.2em] text-line-3">DESKTOP</p>
        </div>
      </div>

      <nav className="flex-1 py-3">
        {NAV.map((item) => {
          const active = page === item.key
          const Icon = item.icon
          return (
            <button
              key={item.key}
              onClick={() => onNavigate(item.key)}
              aria-current={active ? 'page' : undefined}
              className={`group relative flex w-full items-center gap-2.5 px-4 py-2.5 text-left transition-colors ${
                active ? 'bg-panel text-ink' : 'text-muted hover:bg-panel/60 hover:text-ink'
              }`}
            >
              <span
                className={`absolute left-0 top-0 h-full w-px ${active ? 'bg-accent' : 'bg-transparent'}`}
                aria-hidden="true"
              />
              <span className="meta w-5 text-[10px] text-line-3">{item.index}</span>
              <Icon size={14} strokeWidth={1.5} className={active ? 'text-accent' : 'text-faint'} />
              <span className="flex-1 text-[13px]">{item.label}</span>
              <span className="mono text-[9px] tracking-[0.14em] text-line-3 opacity-0 transition-opacity group-hover:opacity-100">
                {item.en}
              </span>
            </button>
          )
        })}
      </nav>

      {/* 连接块：模式 / 主机 / 运行时长 / 版本，单点显示真相 */}
      <div className="border-t border-line px-4 py-3">
        <div className="mb-2 flex items-center justify-between">
          <span className="flex items-center gap-1.5">
            <StatusDot state={mode === 'live' ? 'ok' : mode === 'local' ? 'skip' : 'warn'} pulse={mode === 'live'} />
            <span
              className={`mono text-[10px] tracking-[0.16em] ${
                mode === 'live' ? 'text-ok' : mode === 'local' ? 'text-faint' : 'text-warn'
              }`}
            >
              {mode === 'live' ? 'LIVE' : mode === 'local' ? 'LOCAL' : 'MOCK'}
            </span>
          </span>
          <button
            onClick={onRefresh}
            title="立即刷新"
            className="text-faint transition-colors hover:text-ink disabled:opacity-40"
            disabled={loading}
          >
            <RefreshCw size={12} className={loading ? 'animate-spin' : ''} />
          </button>
        </div>
        <dl className="space-y-1">
          <Row k="主机" v={hostname} />
          <Row k="运行" v={formatUptime(uptimeSec)} />
          <Row k="版本" v={`v${version}`} />
        </dl>
        <p className="meta mt-2 text-[9.5px] text-line-3">
          {lastSync ? `同步 ${new Date(lastSync).toLocaleTimeString('zh-CN', { hour12: false })}` : '尚未同步'}
        </p>
      </div>
    </aside>
  )
}

function Row({ k, v }: { k: string; v: string }) {
  return (
    <div className="flex items-baseline justify-between gap-2">
      <dt className="meta text-[10px]">{k}</dt>
      <dd className="mono truncate text-[10.5px] text-muted" title={v}>
        {v}
      </dd>
    </div>
  )
}
