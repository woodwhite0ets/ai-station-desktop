import { useCallback, useEffect, useState } from 'react'
import { Loader2, RotateCcw, X } from 'lucide-react'
import { StationClient, loadSettings } from '../api/client'
import type { ServiceItem } from '../api/types'
import { StatusDot } from './StatusDot'
import { hasNoUnit, itemHealth } from '../lib/serviceState'

/* 受控运维入口（契约 §7）：
   只看日志、只重启白名单内的服务。黑名单在前端也标出来，
   不让用户点一个注定 403 的按钮。 */

const DENY_PREFIXES = ['ssh', 'sshd', 'wg-quick@', 'wireguard', 'network', 'systemd-networkd', 'firewalld', 'ufw', 'docker.socket', 'containerd']

export function restartForbidden(item: ServiceItem): string | null {
  // 「有没有单元」只认 hasNoUnit，避免和 serviceState 的第二真源
  if (hasNoUnit(item)) return '该条目没有 systemd 单元，无可重启的对象'
  if (!item.unit) return '该条目没有可重启的单元'
  const base = item.unit.replace(/\.service$/, '').toLowerCase()
  const id = item.id.toLowerCase()
  for (const p of DENY_PREFIXES) {
    if (base.startsWith(p) || id.startsWith(p)) return `重启会切断远程通道（${item.unit}），请到本机终端处理`
  }
  return null
}

export function ServiceDrawer({ item, onClose }: { item: ServiceItem; onClose: () => void }) {
  const health = itemHealth(item)
  const [lines, setLines] = useState<string[]>([])
  const [note, setNote] = useState<string | null>(null)
  const [loading, setLoading] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const [restarting, setRestarting] = useState(false)
  const [result, setResult] = useState<string | null>(null)
  const forbidden = restartForbidden(item)

  const loadLogs = useCallback(async () => {
    setLoading(true)
    setNote(null)
    try {
      const res = await new StationClient(loadSettings()).serviceLogs(item.id, 80)
      setLines(res.lines ?? [])
      if (res.available === false) setNote(res.reason ?? '日志不可用')
    } catch (err) {
      setNote(err instanceof Error ? err.message : '读取日志失败')
    } finally {
      setLoading(false)
    }
  }, [item.id])

  useEffect(() => {
    void loadLogs()
  }, [loadLogs])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  const restart = async () => {
    setRestarting(true)
    setResult(null)
    try {
      const res = await new StationClient(loadSettings()).restartService(item.id)
      setResult(res.ok ? '已提交重启' : `未重启：${res.reason ?? '服务返回失败'}`)
      if (res.ok) window.setTimeout(() => void loadLogs(), 1200)
    } catch (err) {
      setResult(err instanceof Error ? err.message : '重启失败')
    } finally {
      setRestarting(false)
      setConfirming(false)
    }
  }

  return (
    <div className="fixed inset-0 z-40 flex justify-end bg-ground/70" onClick={onClose}>
      <aside
        className="flex h-full w-full max-w-[560px] flex-col border-l border-line-2 bg-panel"
        onClick={(e) => e.stopPropagation()}
      >
        <header className="flex items-start justify-between gap-3 border-b border-line px-4 py-3">
          <div className="min-w-0">
            <p className="meta text-[9.5px] tracking-[0.16em]">SERVICE</p>
            <h2 className="mono mt-1 truncate text-[13.5px] text-ink">{item.id}</h2>
            <p className="mono mt-1 truncate text-[10.5px] text-faint">
              {item.kind} · {item.unit || '（无单元）'}
              {item.source === 'discovered' ? ' · 自动发现' : ''}
            </p>
          </div>
          <button onClick={onClose} className="text-faint hover:text-ink" title="关闭 (Esc)">
            <X size={14} />
          </button>
        </header>

        <div className="flex items-center gap-4 border-b border-line px-4 py-2">
          <span className="flex items-center gap-1.5">
            {/* cmd 条目没有 systemd 单元：不说「未运行」，只按探针/中性口径描述 */}
            <StatusDot state={health.state} title={health.title} />
            <span className="mono text-[10.5px] text-muted">{health.label}</span>
          </span>
          <span className="mono ml-auto text-[10.5px] text-line-3">
            {item.ports.length ? `端口 ${item.ports.join(' / ')}` : '无端口'}
          </span>
        </div>

        <div className="flex items-center gap-2 border-b border-line px-4 py-2">
          <button
            onClick={() => void loadLogs()}
            disabled={loading}
            className="cut flex items-center gap-1.5 border border-line-2 px-2.5 py-1 text-[12px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-50"
          >
            {loading ? <Loader2 size={11} className="animate-spin" /> : null}
            刷新日志
          </button>
          <button
            onClick={() => (confirming ? void restart() : setConfirming(true))}
            disabled={!!forbidden || restarting}
            title={forbidden ?? '重启该服务'}
            className="cut flex items-center gap-1.5 border border-line-2 px-2.5 py-1 text-[12px] text-muted transition-colors hover:border-err hover:text-err disabled:cursor-not-allowed disabled:opacity-40"
          >
            {restarting ? <Loader2 size={11} className="animate-spin" /> : <RotateCcw size={11} />}
            {confirming ? '确认重启？' : '重启'}
          </button>
          {forbidden ? <span className="mono text-[10px] leading-tight text-warn">{forbidden}</span> : null}
          {result ? <span className="mono truncate text-[10px] text-accent">{result}</span> : null}
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto bg-ground px-4 py-3">
          {note ? <p className="mono mb-2 text-[10.5px] text-warn">{note}</p> : null}
          {lines.length === 0 && !loading ? (
            <p className="mono text-[11px] text-line-3">没有日志内容</p>
          ) : (
            <pre className="mono whitespace-pre-wrap break-all text-[10.5px] leading-relaxed text-muted">
              {lines.join('\n')}
            </pre>
          )}
        </div>

        <footer className="meta border-t border-line px-4 py-2 text-[9.5px] text-line-3">
          只读日志 + 白名单重启；任何命令都在 daemon 侧固定参数执行，界面无法传入任意命令
        </footer>
      </aside>
    </div>
  )
}
