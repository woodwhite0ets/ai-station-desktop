import { useEffect, useMemo, useState } from 'react'
import { Check, ChevronRight, Copy, Loader2, PlugZap, Server, X } from 'lucide-react'
import { PixelMark } from '../boot/PixelMark'
import { StationClient, loadSettings, saveSettings, type Settings } from '../api/client'
import { isTauri } from '../lib/tauri'
import { explainFailure, type Guidance } from '../api/failures'
import type { Health, LinksFile, ServiceItem } from '../api/types'

/* ============================================================
   首次进入向导
   ------------------------------------------------------------
   目标：别人拿到这个应用，进来三步就能跑——
   ① 确认工作站地址（同源 / 自填）+ Token，点「测试连接」
   ② 从服务清单勾选并批量生成快捷入口（没有域名也行：http://主机:端口）
   ③ 一次写回：前端设置存本地，快捷链接 PUT 给 daemon
   也允许「先离线看看」，不进向导就卡在 Mock 不是产品该有的样子。
   ============================================================ */

type Step = 'connect' | 'links' | 'done'

const SETUP_KEY = 'ai-station.setup.done'

export function isSetupNeeded(): boolean {
  try {
    return localStorage.getItem(SETUP_KEY) !== '1'
  } catch {
    return true
  }
}

export function markSetupDone() {
  try {
    localStorage.setItem(SETUP_KEY, '1')
  } catch {
    /* 隐私模式下忽略 */
  }
}

export function clearSetupDone() {
  try {
    localStorage.removeItem(SETUP_KEY)
  } catch {
    /* ignore */
  }
}

function guessIcon(svc: ServiceItem): string {
  const key = `${svc.id} ${svc.desc}`.toLowerCase()
  if (/monitor|hwmon|温度|硬件/.test(key)) return 'monitor'
  if (/gateway|model|模型|网关/.test(key)) return 'cpu'
  if (/workbench|agent|terminal|工作台/.test(key)) return 'terminal'
  if (/db|database|数据库|postgres|redis/.test(key)) return 'database'
  if (/proxy|nginx|caddy|反代/.test(key)) return 'proxy'
  if (/backup|备份/.test(key)) return 'box'
  return 'link'
}

function urlFor(host: string, port: number): string {
  if (port === 443) return `https://${host}`
  if (port === 80) return `http://${host}`
  return `http://${host}:${port}`
}

export function SetupWizard({ onFinish }: { onFinish: () => void }) {
  const origin = typeof window !== 'undefined' ? window.location.origin : ''
  const [step, setStep] = useState<Step>('connect')
  // 安装版页面 origin 是 tauri://localhost，没有同源 /api —— 默认就必须填地址。
  const [mode, setMode] = useState<'same-origin' | 'custom'>(isTauri ? 'custom' : 'same-origin')
  const [customUrl, setCustomUrl] = useState(() => loadSettings().baseUrl || '')
  const [token, setToken] = useState('')
  const [testing, setTesting] = useState(false)
  const [health, setHealth] = useState<Health | null>(null)
  const [services, setServices] = useState<ServiceItem[]>([])
  const [error, setError] = useState<Guidance | null>(null)

  const [showNewMachine, setShowNewMachine] = useState(false)
  const [copied, setCopied] = useState(false)
  const [picked, setPicked] = useState<Record<string, boolean>>({})
  const [existing, setExisting] = useState(0)
  const [groupTitle, setGroupTitle] = useState('本机入口')
  const [saving, setSaving] = useState(false)
  const [saved, setSaved] = useState<number | null>(null)

  const host = useMemo(() => {
    if (mode === 'custom' && customUrl) {
      try {
        return new URL(customUrl).hostname
      } catch {
        return ''
      }
    }
    return window.location.hostname
  }, [mode, customUrl])

  // 一个服务只给一张卡：优先 443/80/3000/8080 这类网页端口，避免 nginx 开 8 个端口
  // 就在启动台上出 8 张卡。
  const candidates = useMemo(() => {
    const preferred = [443, 80, 3000, 8080, 8000, 5000, 5173]
    const seen = new Set<string>()
    return services.flatMap((svc) => {
      const ports = [...new Set(svc.ports)]
      if (ports.length === 0) return []
      const port = preferred.find((p) => ports.includes(p)) ?? ports[0]
      const url = urlFor(host || 'localhost', port)
      if (seen.has(url)) return []
      seen.add(url)
      return [{ key: `${svc.id}:${port}`, svc, port, url }]
    })
  }, [services, host])

  const settingsForUse = (): Settings => ({
    baseUrl: mode === 'same-origin' ? '' : customUrl.trim(),
    token: token.trim(),
    forceMock: false,
    localOnly: false,
  })

  const test = async () => {
    setTesting(true)
    setError(null)
    setHealth(null)
    try {
      const client = new StationClient(settingsForUse())
      const [h, s, l] = await Promise.all([
        client.health(),
        client.services(),
        client.links().catch(() => null),
      ])
      setHealth(h)
      setServices(s.items)
      // 默认一个都不勾：ssh / samba 这类端口不是网页入口，全选只会制造噪音。
      setPicked({})
      setExisting(l ? l.groups.reduce((n, g) => n + g.items.length, 0) : 0)
    } catch (err) {
      setError(
        explainFailure(err, {
          baseUrl: mode === 'same-origin' ? '' : customUrl.trim(),
          pageProtocol: typeof window !== 'undefined' ? window.location.protocol : undefined,
        }),
      )
    } finally {
      setTesting(false)
    }
  }

  // 浏览器预览下同源通常直接能连，进来先替他试一次；安装版必须等他填地址
  useEffect(() => {
    if (!isTauri && mode === 'same-origin' && !health && !testing) void test()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [mode])

  const goLinks = () => {
    saveSettings(settingsForUse())
    setStep('links')
  }

  const generate = async () => {
    setSaving(true)
    setError(null)
    try {
      const items = candidates
        .filter((c) => picked[c.key])
        .map((c) => ({
          id: `${c.svc.id}-${c.port}`,
          name: c.svc.id,
          url: c.url,
          icon: guessIcon(c.svc),
          desc: `${c.svc.desc || c.svc.unit || '本机服务'} · 端口 ${c.port}`,
        }))
      const file: LinksFile = {
        groups: [{ id: 'local', title: groupTitle.trim() || '本机入口', items }],
      }
      const client = new StationClient(settingsForUse())
      const current = await client.links().catch(() => null)
      // 已有配置就合并，不要一键抹掉人家手动加过的入口
      const merged: LinksFile =
        current && current.groups.some((g) => g.items.length > 0)
          ? {
              groups: current.groups.map((g) =>
                g.id === 'local'
                  ? { ...g, items: [...g.items, ...items.filter((it) => !g.items.some((e) => e.url === it.url))] }
                  : g,
              ),
            }
          : file
      if (current && !current.groups.some((g) => g.id === 'local') && merged !== file) {
        merged.groups = [...merged.groups, file.groups[0]]
      }
      await client.putLinks(merged)
      setSaved(items.length)
      setStep('done')
    } catch (err) {
      setError(
        explainFailure(err, {
          baseUrl: mode === 'same-origin' ? '' : customUrl.trim(),
          pageProtocol: typeof window !== 'undefined' ? window.location.protocol : undefined,
        }),
      )
    } finally {
      setSaving(false)
    }
  }

  const startOffline = () => {
    saveSettings({ baseUrl: '', token: '', forceMock: true, localOnly: false })
    finish()
  }

  // 只在本机用：不连工作站，启动台照常可用，其他页面如实显示「未连接」
  const startLocalOnly = () => {
    saveSettings({ baseUrl: '', token: '', forceMock: false, localOnly: true })
    finish()
  }

  const finish = () => {
    markSetupDone()
    onFinish()
  }

  return (
    <div className="grid-bg flex min-h-full items-start justify-center bg-ground px-6 py-12">
      <div className="w-full max-w-[720px]">
        <header className="flex items-center gap-3 border-b border-line pb-4">
          <PixelMark height={18} />
          <div>
            <p className="mono text-[11px] tracking-[0.2em] text-ink">AI STATION</p>
            <p className="meta mt-0.5 text-[9.5px] tracking-[0.18em] text-line-3">FIRST RUN SETUP</p>
          </div>
          <ol className="mono ml-auto flex items-center gap-2 text-[10px] tracking-[0.12em]">
            {(['connect', 'links', 'done'] as Step[]).map((s, i) => (
              <li
                key={s}
                className={`flex items-center gap-2 ${
                  step === s ? 'text-accent' : 'text-line-3'
                }`}
              >
                <span>{`0${i + 1}`}</span>
                <span className={step === s ? '' : 'hidden sm:inline'}>
                  {s === 'connect' ? '连接' : s === 'links' ? '入口' : '完成'}
                </span>
                {i < 2 ? <ChevronRight size={11} /> : null}
              </li>
            ))}
          </ol>
        </header>

        {step === 'connect' ? (
          <section className="crop relative mt-6 border border-line bg-panel px-5 py-5">
            <h1 className="font-serif text-[22px] font-light text-ink">先连上你的工作站</h1>
            <p className="mt-1.5 max-w-[46em] font-serif text-[13px] font-light leading-relaxed text-muted">
              工作站地址和令牌只存在这台机器上。用同一台机器打开、或有反向代理时，选「同源」即可，不用填任何地址。
            </p>

            <div className="mt-5 space-y-3">
              <label
                className={`block border px-3 py-2.5 ${
                  isTauri
                    ? 'border-line opacity-50'
                    : mode === 'same-origin'
                      ? 'border-ok-line bg-ok-dim/40'
                      : 'border-line'
                }`}
              >
                <span className="flex items-center gap-2">
                  <input
                    type="radio"
                    checked={mode === 'same-origin'}
                    disabled={isTauri}
                    onChange={() => setMode('same-origin')}
                    className="accent-[#a9bcc3]"
                  />
                  <span className="text-[13px] text-ink">同源 /api（仅浏览器预览）</span>
                </span>
                <span className="mono mt-1 block pl-5 text-[10.5px] text-faint">
                  {isTauri
                    ? '安装版页面 origin 是 tauri://localhost，没有同源接口，必须填下面的地址'
                    : `${origin || '当前页面'} → /api/*（由本机反代或开发代理转发）`}
                </span>
              </label>

              <label className={`block border px-3 py-2.5 ${mode === 'custom' ? 'border-ok-line bg-ok-dim/40' : 'border-line'}`}>
                <span className="flex items-center gap-2">
                  <input
                    type="radio"
                    checked={mode === 'custom'}
                    onChange={() => setMode('custom')}
                    className="accent-[#a9bcc3]"
                  />
                  <span className="text-[13px] text-ink">
                    填工作站地址{isTauri ? '（安装版必填）' : ''}
                  </span>
                </span>
                <input
                  value={customUrl}
                  onChange={(e) => setCustomUrl(e.target.value)}
                  onFocus={() => setMode('custom')}
                  placeholder="https://station.你的域名 或 http://内网IP:端口"
                  spellCheck={false}
                  className="mono mt-2 w-full border border-line bg-ground px-2.5 py-1.5 text-[12px] text-ink outline-none focus:border-line-3"
                />
              </label>

              <label className="block">
                <span className="meta mb-1 block">
                  Bearer Token（daemon 设了 token 才需要）
                </span>
                <input
                  type="password"
                  value={token}
                  onChange={(e) => setToken(e.target.value)}
                  placeholder="留空表示没设令牌"
                  spellCheck={false}
                  className="mono w-full border border-line bg-ground px-2.5 py-1.5 text-[12px] text-ink outline-none focus:border-line-3"
                />
              </label>
            </div>

            <div className="mt-4 flex flex-wrap items-center gap-3">
              <button
                onClick={() => void test()}
                disabled={testing}
                className="cut flex items-center gap-1.5 bg-accent px-3.5 py-1.5 text-[12.5px] text-ground hover:bg-white disabled:opacity-60"
              >
                {testing ? <Loader2 size={12} className="animate-spin" /> : <PlugZap size={12} />}
                {testing ? '测试中…' : '测试连接'}
              </button>
              {health ? (
                <span className="flex items-center gap-1.5">
                  <Check size={12} className="text-ok" />
                  <span className="mono text-[11px] text-ok">
                    {health.hostname} · v{health.version} · {services.length} 个服务
                  </span>
                </span>
              ) : null}
              {error ? (
                <span className="flex items-center gap-1.5">
                  <X size={12} className="text-err" />
                  <span className="text-[12px] text-err">{error.title}</span>
                </span>
              ) : null}
            </div>

            {error ? (
              <div className="mt-3 border border-err/40 bg-err-dim px-3 py-2.5">
                <p className="text-[12.5px] text-err">{error.title}</p>
                <ul className="mt-1.5 space-y-1">
                  {error.hints.map((h) => (
                    <li key={h} className="mono text-[10.5px] leading-relaxed text-muted">
                      · {h}
                    </li>
                  ))}
                </ul>
                {error.command ? (
                  <div className="mt-2 flex items-center gap-2">
                    <code className="mono min-w-0 flex-1 overflow-x-auto border border-line bg-ground px-2 py-1 text-[10px] text-accent">
                      {error.command}
                    </code>
                    <button
                      className="cut border border-line-2 px-2 py-0.5 text-muted hover:border-line-3 hover:text-ink"
                      title="复制命令"
                      onClick={() => void navigator.clipboard?.writeText(error.command ?? '')}
                    >
                      <Copy size={10} />
                    </button>
                  </div>
                ) : null}
              </div>
            ) : null}

            {/* 新机器引导：这台机器还没有工作站时，一条命令把它变成工作站 */}
            <div className="mt-4 border border-line bg-panel-2/40">
              <button
                onClick={() => setShowNewMachine((v) => !v)}
                className="flex w-full items-center gap-2 px-3 py-2 text-left text-[12.5px] text-muted hover:text-ink"
              >
                <Server size={12} />
                还没有工作站？在 Linux 机器上一条命令搭起来
                <ChevronRight size={12} className={`ml-auto transition-transform ${showNewMachine ? 'rotate-90' : ''}`} />
              </button>
              {showNewMachine ? (
                <div className="border-t border-line px-3 py-3">
                  <p className="meta mb-2 leading-relaxed">
                    需要：一台常开的 Linux（x86_64 / arm64）。脚本会装二进制、生成配置、注册 systemd、探活，重复执行安全；令牌不用自己准备，脚本会自动生成。
                  </p>
                  <pre className="mono overflow-x-auto border border-line bg-ground px-2.5 py-2 text-[10.5px] leading-relaxed text-muted">
{`# 1) 把仓库拷到那台机器（或只拷 scripts/ 与 dist-bin/），然后：
sudo bash scripts/bootstrap.sh --addr 0.0.0.0:7777

# 没有现成二进制时，先在本机构建：
just release-daemon`}
                  </pre>
                  <p className="mt-2 text-[10.5px] leading-relaxed text-muted">
                    装完脚本会打印一段「⚠️ 访问令牌（只显示这一次）」，那一行就是令牌——复制到上面的 Bearer Token 框；错过只能清空 config.json 里的 token 后重跑脚本。
                  </p>
                  <p className="mt-2 text-[10.5px] leading-relaxed text-muted">
                    注意：这条命令把 7777 端口开到你的内网，同一内网的设备都能连（跨机连必须这样）。那串令牌就是唯一一道门，别贴到公开的地方；只在本机用的话，去掉{' '}
                    <span className="mono">--addr 0.0.0.0:7777</span> 更安全——默认只监听 127.0.0.1，局域网里的设备连不上。
                  </p>
                  <div className="mt-2 flex items-center gap-2">
                    <button
                      className="cut flex items-center gap-1 border border-line-2 px-2 py-1 text-[11.5px] text-muted hover:border-line-3 hover:text-ink"
                      onClick={() => {
                        const cmd = 'sudo bash scripts/bootstrap.sh --addr 0.0.0.0:7777'
                        void navigator.clipboard?.writeText(cmd)
                        setCopied(true)
                        window.setTimeout(() => setCopied(false), 1500)
                      }}
                    >
                      <Copy size={11} /> {copied ? '已复制' : '复制命令'}
                    </button>
                    <span className="meta text-[10px]">
                      装完在浏览器打开 http://那台机器IP:7777/api/health 确认，再回来填地址
                    </span>
                  </div>
                  <p className="meta mt-2 text-[10px] leading-relaxed text-line-3">
                    想绑回环又要在别的设备访问：用反向代理把 /api 转过去，地址填反代后的 https 域名（同源，不需要 CORS）。
                  </p>
                </div>
              ) : null}
            </div>

            <div className="mt-5 flex items-center justify-between border-t border-line pt-3">
              <div className="flex flex-wrap items-center gap-4">
                <button onClick={startLocalOnly} className="meta underline-offset-4 hover:text-muted hover:underline">
                  只在本机当启动台用 ›
                </button>
                <button onClick={startOffline} className="meta underline-offset-4 hover:text-muted hover:underline">
                  先不连，离线看看界面 ›
                </button>
              </div>
              <button
                onClick={goLinks}
                disabled={!health}
                className="cut border border-line-2 px-3.5 py-1.5 text-[12.5px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-40"
              >
                下一步
              </button>
            </div>
          </section>
        ) : null}

        {step === 'links' ? (
          <section className="crop relative mt-6 border border-line bg-panel px-5 py-5">
            <h1 className="font-serif text-[22px] font-light text-ink">顺手把入口生成好</h1>
            <p className="mt-1.5 max-w-[46em] font-serif text-[13px] font-light leading-relaxed text-muted">
              从工作站的服务清单里挑，自动生成 <span className="mono text-accent">{`http://${host || '主机'}:端口`}</span> 形式的入口——没有域名也能用。
              只监听 127.0.0.1 的服务需要反代或隧道，之后在界面里改地址即可。
            </p>

            <div className="mt-4 flex items-end gap-3">
              <label className="block">
                <span className="meta mb-1 block">分组名</span>
                <input
                  value={groupTitle}
                  onChange={(e) => setGroupTitle(e.target.value)}
                  className="w-40 border border-line bg-ground px-2.5 py-1.5 text-[12.5px] text-ink outline-none focus:border-line-3"
                />
              </label>
              <p className="meta mb-1.5">
                已选 {candidates.filter((c) => picked[c.key]).length} / {candidates.length}
              </p>
              <div className="mb-1 flex gap-1.5">
                <button
                  className="cut border border-line-2 px-2 py-0.5 text-[11px] text-muted hover:border-line-3 hover:text-ink"
                  onClick={() => setPicked(Object.fromEntries(candidates.map((c) => [c.key, true])))}
                >
                  全选
                </button>
                <button
                  className="cut border border-line-2 px-2 py-0.5 text-[11px] text-muted hover:border-line-3 hover:text-ink"
                  onClick={() => setPicked({})}
                >
                  清空
                </button>
              </div>
            </div>

            {existing > 0 ? (
              <p className="meta mt-2 text-[10.5px] text-faint">
                工作站已有 {existing} 个入口：这里只做追加，不会覆盖你手动加过的。
              </p>
            ) : null}

            <div className="mt-3 max-h-[280px] overflow-y-auto border border-line">
              {candidates.length === 0 ? (
                <p className="hatch px-3 py-8 text-center text-[12px] text-faint">
                  服务清单里没有带端口的服务 —— 可以直接跳过，进入后在界面里手动添加
                </p>
              ) : (
                candidates.map((c) => (
                  <label
                    key={c.key}
                    className="flex items-center gap-2.5 border-b border-line/60 px-3 py-2 last:border-0 hover:bg-panel-2/40"
                  >
                    <input
                      type="checkbox"
                      checked={picked[c.key] ?? false}
                      onChange={(e) => setPicked((p) => ({ ...p, [c.key]: e.target.checked }))}
                      className="accent-[#a9bcc3]"
                    />
                    <span className="mono w-32 shrink-0 truncate text-[12px] text-ink">{c.svc.id}</span>
                    <span className="mono flex-1 truncate text-[11px] text-faint">{c.url}</span>
                    <span className="mono shrink-0 text-[10.5px] text-line-3">:{c.port}</span>
                  </label>
                ))
              )}
            </div>

            {error ? <p className="mono mt-3 text-[11px] text-err">{error.title}</p> : null}

            <div className="mt-4 flex items-center justify-between border-t border-line pt-3">
              <button onClick={() => setStep('done')} className="meta underline-offset-4 hover:text-muted hover:underline">
                跳过这步（保持现有入口不变）›
              </button>
              <div className="flex gap-2">
                <button
                  onClick={() => setStep('connect')}
                  className="cut border border-line-2 px-3 py-1.5 text-[12.5px] text-muted hover:border-line-3 hover:text-ink"
                >
                  上一步
                </button>
                <button
                  onClick={() => void generate()}
                  disabled={saving || candidates.length === 0 || Object.values(picked).every((v) => !v)}
                  className="cut bg-accent px-3.5 py-1.5 text-[12.5px] text-ground hover:bg-white disabled:opacity-50"
                >
                  {saving ? '写入中…' : '生成并继续'}
                </button>
              </div>
            </div>
          </section>
        ) : null}

        {step === 'done' ? (
          <section className="crop relative mt-6 border border-line bg-panel px-5 py-5">
            <h1 className="font-serif text-[22px] font-light text-ink">配置好了</h1>
            <dl className="mt-4 space-y-2 border-y border-line py-3">
              <Row k="工作站" v={health ? `${health.hostname} · v${health.version}` : '未连接（离线预览）'} />
              <Row k="地址" v={mode === 'same-origin' ? '同源 /api' : customUrl || '—'} />
              <Row k="令牌" v={token ? '已设置（仅存本机）' : '未设置'} />
              <Row k="生成的入口" v={saved === null ? '跳过' : `${saved} 个`} />
            </dl>

            {services.length === 0 && health ? (
              <p className="mt-3 border border-warn/40 bg-warn-dim px-3 py-2 text-[12px] leading-relaxed text-warn">
                工作站侧还没配服务清单：编辑 daemon 的 <span className="mono">config.json</span>，把
                <span className="mono"> servicesPath</span> 指向你的清单（模板见
                <span className="mono"> config/services.example.json</span>），否则服务矩阵会是空的。
              </p>
            ) : null}

            <div className="mt-5 flex items-center justify-between">
              <button onClick={() => setStep('connect')} className="meta underline-offset-4 hover:text-muted hover:underline">
                重新配置 ›
              </button>
              <button onClick={finish} className="cut bg-accent px-4 py-1.5 text-[12.5px] text-ground hover:bg-white">
                进入驾驶舱
              </button>
            </div>
          </section>
        ) : null}

        <p className="meta mt-4 text-center text-[10px] text-line-3">
          之后随时可以在「设置」里改地址、令牌，或重新跑一遍这个向导
        </p>
      </div>
    </div>
  )
}

function Row({ k, v }: { k: string; v: string }) {
  return (
    <div className="flex items-baseline justify-between gap-4">
      <dt className="meta">{k}</dt>
      <dd className="mono truncate text-[12px] text-ink" title={v}>
        {v}
      </dd>
    </div>
  )
}
