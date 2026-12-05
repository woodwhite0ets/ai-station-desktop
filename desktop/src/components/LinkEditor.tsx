import { useEffect, useState } from 'react'
import type { LinkItem } from '../api/types'

const ICONS = [
  'terminal', 'cpu', 'activity', 'globe', 'git-branch', 'shield',
  'database', 'server', 'network', 'monitor', 'box', 'book', 'chart', 'link',
]

export type Draft = LinkItem & { groupId: string }

/* 链接编辑弹窗：1px 线、零圆角、mono 标签。
   空值只校验「名称 / 地址」，地址只允许 http/https（与 daemon 的校验口径一致）。 */
export function LinkEditor({
  draft,
  groups,
  onCancel,
  onSave,
}: {
  draft: Draft
  groups: { id: string; title: string }[]
  onCancel: () => void
  onSave: (next: Draft) => void
}) {
  const [form, setForm] = useState<Draft>(draft)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onCancel()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onCancel])

  const set = <K extends keyof Draft>(key: K, value: Draft[K]) =>
    setForm((f) => ({ ...f, [key]: value }))

  const submit = () => {
    const name = form.name.trim()
    const url = form.url.trim()
    if (!name) return setError('名称不能为空')
    let parsed: URL
    try {
      parsed = new URL(url)
    } catch {
      return setError('地址不是合法 URL')
    }
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      return setError('地址只允许 http / https')
    }
    const id = form.id.trim() || name.toLowerCase().replace(/[^a-z0-9\u4e00-\u9fa5]+/g, '-').slice(0, 24) || `link-${Date.now()}`
    onSave({
      ...form,
      id,
      name,
      url,
      desc: form.desc?.trim() || undefined,
      healthUrl: form.healthUrl?.trim() || undefined,
      shortcut: form.shortcut?.trim() || undefined,
      icon: form.icon || 'link',
    })
  }

  return (
    <div className="fixed inset-0 z-40 flex items-center justify-center bg-ground/80 p-4" role="dialog" aria-modal="true">
      <div className="crop relative w-full max-w-[520px] border border-line-2 bg-panel">
        <header className="flex items-baseline justify-between border-b border-line px-4 py-2.5">
          <h2 className="font-serif text-[15px] font-light text-ink">
            {draft.name ? '编辑链接' : '添加链接'}
          </h2>
          <span className="meta text-line-3">QUICK LINK</span>
        </header>

        <div className="space-y-3 px-4 py-4">
          <Field label="名称">
            <input
              autoFocus
              className="w-full border border-line bg-ground px-2.5 py-1.5 text-[13px] text-ink outline-none focus:border-line-3"
              value={form.name}
              onChange={(e) => set('name', e.target.value)}
              placeholder="例：Agent 工作台"
            />
          </Field>
          <Field label="地址">
            <input
              className="mono w-full border border-line bg-ground px-2.5 py-1.5 text-[12.5px] text-ink outline-none focus:border-line-3"
              value={form.url}
              onChange={(e) => set('url', e.target.value)}
              placeholder="http://10.0.0.10:8080 或 https://你的域名"
              spellCheck={false}
            />
          </Field>
          <Field label="一句话说明">
            <input
              className="w-full border border-line bg-ground px-2.5 py-1.5 text-[13px] text-ink outline-none focus:border-line-3"
              value={form.desc ?? ''}
              onChange={(e) => set('desc', e.target.value)}
              placeholder="点开之后能干什么"
            />
          </Field>
          <div className="grid grid-cols-2 gap-3">
            <Field label="图标">
              <select
                className="mono w-full border border-line bg-ground px-2 py-1.5 text-[12px] text-ink outline-none focus:border-line-3"
                value={form.icon ?? 'link'}
                onChange={(e) => set('icon', e.target.value)}
              >
                {ICONS.map((icon) => (
                  <option key={icon} value={icon}>
                    {icon}
                  </option>
                ))}
              </select>
            </Field>
            <Field label="分组">
              <select
                className="w-full border border-line bg-ground px-2 py-1.5 text-[13px] text-ink outline-none focus:border-line-3"
                value={form.groupId}
                onChange={(e) => set('groupId', e.target.value)}
              >
                {groups.map((g) => (
                  <option key={g.id} value={g.id}>
                    {g.title}
                  </option>
                ))}
              </select>
            </Field>
          </div>
          <div className="grid grid-cols-2 gap-3">
            <Field label="探活地址（可选）">
              <input
                className="mono w-full border border-line bg-ground px-2.5 py-1.5 text-[12px] text-ink outline-none focus:border-line-3"
                value={form.healthUrl ?? ''}
                onChange={(e) => set('healthUrl', e.target.value)}
                placeholder="留空用主地址"
                spellCheck={false}
              />
            </Field>
            <Field label="快捷键（可选）">
              <input
                className="mono w-full border border-line bg-ground px-2.5 py-1.5 text-[12px] text-ink outline-none focus:border-line-3"
                value={form.shortcut ?? ''}
                onChange={(e) => set('shortcut', e.target.value)}
                placeholder="Ctrl+5"
                spellCheck={false}
              />
            </Field>
          </div>
          {error ? <p className="mono text-[11.5px] text-err">{error}</p> : null}
        </div>

        <footer className="flex items-center justify-between border-t border-line px-4 py-3">
          <span className="meta text-line-3">Esc 取消 · Enter 保存</span>
          <div className="flex gap-2">
            <button
              className="cut border border-line-2 px-3.5 py-1.5 text-[12.5px] text-muted hover:border-line-3 hover:text-ink"
              onClick={onCancel}
            >
              取消
            </button>
            <button
              className="cut bg-accent px-3.5 py-1.5 text-[12.5px] text-ground hover:bg-white"
              onClick={submit}
            >
              保存
            </button>
          </div>
        </footer>
      </div>
    </div>
  )
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <label className="block">
      <span className="meta mb-1 block">{label}</span>
      {children}
    </label>
  )
}
