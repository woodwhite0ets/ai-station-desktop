import { useState } from 'react'
import { Check, Copy } from 'lucide-react'

/* 复制按钮：复制成功才敢说「已复制」；剪贴板不可用时如实说「手动复制」，
   并让命令块整块可选（select-all），用户仍然能 Ctrl+C。 */
export function CopyButton({
  value,
  label = '复制',
  className = '',
}: {
  value: string
  label?: string
  className?: string
}) {
  const [state, setState] = useState<'idle' | 'ok' | 'fail'>('idle')

  const copy = () => {
    void (async () => {
      let ok = true
      try {
        if (!navigator.clipboard) throw new Error('当前环境没有剪贴板接口')
        await navigator.clipboard.writeText(value)
      } catch {
        ok = false
      }
      setState(ok ? 'ok' : 'fail')
      window.setTimeout(() => setState('idle'), ok ? 1500 : 2600)
    })()
  }

  return (
    <button
      onClick={copy}
      title={state === 'fail' ? '剪贴板不可用：内容已整块选中，按 Ctrl+C 复制' : '复制到剪贴板'}
      className={`cut flex shrink-0 items-center gap-1 border border-line-2 px-2 py-1 text-[11px] text-muted transition-colors hover:border-line-3 hover:text-ink ${className}`}
    >
      {state === 'ok' ? <Check size={10} className="text-ok" /> : <Copy size={10} />}
      {state === 'idle' ? label : state === 'ok' ? '已复制' : '手动复制'}
    </button>
  )
}
