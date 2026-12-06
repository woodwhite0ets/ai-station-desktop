import { useEffect, useState } from 'react'
import { Check, Download, Minus } from 'lucide-react'
import { Panel } from './Panel'
import type { ToolInfo } from '../api/types'
import { scanLocalTools } from '../lib/localTools'
import { isTauri } from '../lib/tauri'

/* AI 工具就绪面板：左栏是工作站（Linux，走 daemon /api/tools），
   右栏是本机（Windows，走 Tauri 的 scan_tools）。两侧同一个 allowlist、同一套展示。 */

const GROUPS: { key: ToolInfo['category']; label: string }[] = [
  { key: 'agent', label: 'AI AGENT' },
  { key: 'runtime', label: '运行时' },
  { key: 'localmodel', label: '本地模型' },
  { key: 'dev', label: '开发工具' },
]

function counts(items: ToolInfo[]) {
  return { installed: items.filter((t) => t.installed).length, total: items.length }
}

function ToolList({ items, empty }: { items: ToolInfo[]; empty: string }) {
  if (items.length === 0) {
    return <p className="meta px-1 py-3 leading-relaxed">{empty}</p>
  }
  return (
    <div className="space-y-2">
      {GROUPS.map((g) => {
        const rows = items.filter((t) => t.category === g.key)
        if (rows.length === 0) return null
        return (
          <div key={g.key}>
            <p className="mono mb-1 text-[9px] tracking-[0.16em] text-line-3">{g.label}</p>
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
                    <span className="mono ml-auto flex items-center gap-1 truncate text-[10px] text-line-3" title={t.hint ?? ''}>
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
  )
}

export function ToolPanel({
  stationTools,
  stationMode,
}: {
  stationTools: ToolInfo[]
  stationMode: 'live' | 'mock' | 'local'
}) {
  const [local, setLocal] = useState<ToolInfo[] | null>(null)
  const [localTried, setLocalTried] = useState(false)

  useEffect(() => {
    void scanLocalTools().then((rows) => {
      setLocal(rows)
      setLocalTried(true)
    })
  }, [])

  const s = counts(stationTools)
  const l = counts(local ?? [])

  return (
    <Panel
      index="04"
      title="AI 工具就绪"
      unit="TOOLCHAIN"
      actions={
        <span className="meta">
          工作站 {s.installed}/{s.total}
          {local ? ` · 本机 ${l.installed}/${l.total}` : ''}
        </span>
      }
      bodyClassName="py-3"
    >
      <div className="grid grid-cols-1 gap-x-6 gap-y-3 lg:grid-cols-2">
        <div>
          <p className="meta mb-1.5 flex items-center justify-between border-b border-line pb-1">
            <span>工作站（Linux）</span>
            <span className="text-line-3">daemon 扫描</span>
          </p>
          <ToolList
            items={stationTools}
            empty={
              stationMode === 'local'
                ? '本机模式没有连工作站，看不到它的工具清单'
                : '还拿不到工作站工具清单（daemon 需要能执行 --version）'
            }
          />
        </div>

        <div>
          <p className="meta mb-1.5 flex items-center justify-between border-b border-line pb-1">
            <span>本机（Windows）</span>
            <span className="text-line-3">{isTauri ? 'Tauri 本地扫描' : '仅安装版'}</span>
          </p>
          <ToolList
            items={local ?? []}
            empty={
              !isTauri
                ? '浏览器预览没有本机扫描能力；装到 Windows 后这里会列出本机工具'
                : localTried
                  ? '本机扫描没有返回结果'
                  : '正在扫描本机…'
            }
          />
        </div>
      </div>
      <p className="meta mt-3 border-t border-line pt-2 leading-relaxed text-[10px]">
        只探测固定名单里的工具（版本用 `--version` 取），不执行任何自定义命令；两侧用的是同一份名单。
      </p>
    </Panel>
  )
}
