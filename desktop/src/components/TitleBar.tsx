import { Minus, Square, X } from 'lucide-react'
import { isTauri } from '../lib/tauri'

/* 无边框窗口的自绘标题栏（仅 Tauri 外壳）。
   data-tauri-drag-region 负责拖动；关闭按钮走「最小化到托盘」的语义在 Rust 侧处理。 */
export function TitleBar() {
  if (!isTauri) return null

  const act = async (action: 'min' | 'max' | 'close') => {
    const { getCurrentWindow } = await import('@tauri-apps/api/window')
    const win = getCurrentWindow()
    if (action === 'min') await win.minimize()
    else if (action === 'max') await win.toggleMaximize()
    else await win.close()
  }

  return (
    <div
      data-tauri-drag-region
      className="flex h-9 shrink-0 select-none items-center justify-between border-b border-line bg-ground-2 px-3"
    >
      <span className="mono text-[10px] tracking-[0.22em] text-line-3" data-tauri-drag-region>
        AI STATION · DESKTOP
      </span>
      <div className="flex items-center">
        <button
          onClick={() => void act('min')}
          title="最小化"
          className="px-3 py-1 text-faint transition-colors hover:bg-panel hover:text-ink"
        >
          <Minus size={13} />
        </button>
        <button
          onClick={() => void act('max')}
          title="最大化"
          className="px-3 py-1 text-faint transition-colors hover:bg-panel hover:text-ink"
        >
          <Square size={11} />
        </button>
        <button
          onClick={() => void act('close')}
          title="收进托盘（进程继续探活）"
          className="px-3 py-1 text-faint transition-colors hover:bg-err/80 hover:text-ground"
        >
          <X size={13} />
        </button>
      </div>
    </div>
  )
}
