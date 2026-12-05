import { useEffect, useState } from 'react'
import { PageHead, Panel } from '../components/Panel'
import { StatusDot, type DotState } from '../components/StatusDot'
import { loadSettings, saveSettings, StationClient, type Settings } from '../api/client'

export function SettingsPage({
  onSaved,
  onRerunSetup,
}: {
  onSaved: () => void
  onRerunSetup: () => void
}) {
  const [form, setForm] = useState<Settings>(loadSettings())
  const [test, setTest] = useState<{ state: DotState; message: string } | null>(null)
  const [testing, setTesting] = useState(false)

  useEffect(() => setForm(loadSettings()), [])

  const save = () => {
    saveSettings({
      baseUrl: form.baseUrl.trim(),
      token: form.token.trim(),
      forceMock: form.forceMock,
    })
    onSaved()
  }

  const runTest = async () => {
    setTesting(true)
    try {
      const health = await new StationClient({ ...form, forceMock: false }).health()
      setTest({ state: 'ok', message: `连通 · ${health.hostname} · v${health.version}` })
    } catch (err) {
      setTest({ state: 'fail', message: err instanceof Error ? err.message : '连接失败' })
    } finally {
      setTesting(false)
    }
  }

  return (
    <div className="space-y-4">
      <PageHead
        index="05"
        kicker="SETTINGS"
        title="连接与偏好"
        lead="工作站地址和令牌只存在本机；地址不写进源码，令牌不下发到界面以外的任何地方。"
      />

      <div className="grid grid-cols-1 gap-4 xl:grid-cols-[1.2fr_1fr]">
        <Panel index="01" title="守护进程连接" unit="DAEMON">
          <div className="space-y-3">
            <Field label="工作站地址（仅 Tauri 外壳 / 跨机直连时需要）">
              <input
                className="mono w-full border border-line bg-ground px-2.5 py-1.5 text-[12.5px] text-ink outline-none focus:border-line-3"
                value={form.baseUrl}
                onChange={(e) => setForm((f) => ({ ...f, baseUrl: e.target.value }))}
                placeholder="留空 = 同源 /api（推荐：本机 dev 走 vite 代理，部署走 nginx 反代）"
                spellCheck={false}
              />
            </Field>
            <Field label="Bearer Token（daemon 设置 AI_STATION_TOKEN 时必填）">
              <input
                type="password"
                className="mono w-full border border-line bg-ground px-2.5 py-1.5 text-[12.5px] text-ink outline-none focus:border-line-3"
                value={form.token}
                onChange={(e) => setForm((f) => ({ ...f, token: e.target.value }))}
                placeholder="留空则只能由 daemon 本机回环访问"
                spellCheck={false}
              />
            </Field>
            <label className="flex items-center gap-2 pt-1 text-[12.5px] text-muted">
              <input
                type="checkbox"
                checked={form.forceMock}
                onChange={(e) => setForm((f) => ({ ...f, forceMock: e.target.checked }))}
                className="h-3.5 w-3.5 accent-[#a9bcc3]"
              />
              强制离线预览（不请求 daemon，只用样例数据）
            </label>

            <div className="flex flex-wrap items-center gap-2 border-t border-line pt-3">
              <button
                className="cut bg-accent px-3.5 py-1.5 text-[12.5px] text-ground hover:bg-white"
                onClick={save}
              >
                保存并重连
              </button>
              <button
                className="cut border border-line-2 px-3.5 py-1.5 text-[12.5px] text-muted hover:border-line-3 hover:text-ink"
                onClick={onRerunSetup}
                title="重新走一遍连接 → 生成入口 → 完成的流程"
              >
                重新运行向导
              </button>
              <button
                className="cut border border-line-2 px-3.5 py-1.5 text-[12.5px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-50"
                onClick={runTest}
                disabled={testing}
              >
                {testing ? '测试中…' : '测试连接'}
              </button>
              {test ? (
                <span className="flex items-center gap-1.5">
                  <StatusDot state={test.state} />
                  <span className={`mono text-[11px] ${test.state === 'ok' ? 'text-ok' : 'text-err'}`}>
                    {test.message}
                  </span>
                </span>
              ) : null}
            </div>
          </div>
        </Panel>

        <Panel index="02" title="口径说明" unit="NOTES">
          <ul className="space-y-3">
            {[
              ['鉴权', 'daemon 设了 AI_STATION_TOKEN 时，除 /api/health 外都要 Bearer 令牌；没设令牌时只允许本机回环访问。'],
              ['快捷链接', '编辑结果先存本机，连上 daemon 时再原子写回服务端；离线预览改完不会丢。'],
              ['探活', '卡片右上角的点是浏览器实际发起的探活，未探活显示灰点，不假装绿灯。'],
              ['明文边界', '本应用不做 TLS 终结：外网访问请走本机反代，或只在私有网络内使用。'],
            ].map(([k, v]) => (
              <li key={k}>
                <p className="mono text-[11px] tracking-[0.08em] text-accent">{k}</p>
                <p className="mt-1 text-[12px] leading-relaxed text-muted">{v}</p>
              </li>
            ))}
          </ul>
        </Panel>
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
