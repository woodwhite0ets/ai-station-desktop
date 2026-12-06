import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { AlertTriangle, Plus, RefreshCw, Trash2, X } from 'lucide-react'
import { ApiError, loadSettings, StationClient } from '../api/client'
import { explainFailure } from '../api/failures'
import { mockManifest } from '../api/mock'
import type { ManifestFile, ManifestPort, ManifestService, ProbeSpec } from '../api/types'
import { Panel } from './Panel'
import { StatusDot } from './StatusDot'

/* 服务清单编辑器（契约 §GET/PUT /api/manifest）。
   加一个被监控的服务不该需要 SSH 上去手改 JSON 再重启 daemon。
   这里只做三件事：读清单、改字段、一次 PUT 全量写回；校验与备份都归 daemon。

   条目只有六个字段：id / kind / unit / ports / desc / probe。
   保存时一律以 GET 拿到的原始对象为基（{ ...原条目, ...改过的字段 }）：
   界面里没有的东西（例如 ports[].bind）原样带回，绝不静默抹掉。

   三条硬规矩（复审提的，别再退化）：
   1. 内容只在首次挂载、点「重读」、保存成功后覆盖。连接状态变化 / 后台轮询失败
      一律不得替换 rows——那是用户正在编辑的东西。样例数据只在从未成功读过清单时出现。
   2. 后端的 field 是 JSONPath，端口是 services[i].ports[j]（不是 .port）、bind 是
      services[i].ports[j].bind；port 输入要认前者，bind 没有控件就得给出可执行动作。
   3. tcp 探针不做状态码 / 响应体断言：写回时归一掉 status/bodyContains，
      否则磁盘上残留下的值会变成用户改不掉的 400。 */

const KINDS = ['system', 'user', 'docker', 'cmd']
const PROBE_TYPES: { value: '' | 'http' | 'tcp'; label: string }[] = [
  { value: '', label: '无' },
  { value: 'http', label: 'http' },
  { value: 'tcp', label: 'tcp' },
]

const ID_PATTERN = /^[a-z0-9][a-z0-9._-]*$/

/** 这几类失败是「连不上」，连接恢复就没必要继续挂着离线状态 */
const CONNECTION_FAILURES = new Set(['network', 'timeout', 'server'])

type Row = {
  key: string
  /** GET /api/manifest 拿到的原始条目（新加的条目为 null）；保存时以它为基 */
  raw: ManifestService | null
  id: string
  kind: string
  unit: string
  desc: string
  ports: ManifestPort[]
  probe: ProbeSpec | null
}

type Gate = { title: string; hints: string[]; /** 连接类失败：连接恢复即可自动清掉 */ transient?: boolean }
type Banner = { tone: 'ok' | 'err'; text: string; hints?: string[] }

let seq = 0
const keyOf = () => `r${++seq}`

const emptyProbe = (type: 'http' | 'tcp'): ProbeSpec => ({
  type,
  url: '',
  hostPort: '',
  expect: { status: type === 'http' ? 200 : 0, bodyContains: '', maxMs: type === 'http' ? 1500 : 0 },
  timeoutMs: 2000,
})

/** 端口值：数组元素可能是 443，也可能是 { port: 443, bind: "lan" } */
const portValue = (p: ManifestPort): number => (typeof p === 'number' ? p : Number(p?.port) || 0)
const portOk = (p: ManifestPort): boolean => portValue(p) > 0 && portValue(p) <= 65535

/** 磁盘上读到的 tcp 探针是否带着只对 http 有意义的条件（保存时会被归一掉） */
const tcpCarriesHttpOnly = (probe: ProbeSpec | null): boolean =>
  probe?.type === 'tcp' &&
  ((probe.expect?.bodyContains ?? '') !== '' || (probe.expect?.status ?? 0) !== 0)

function toRow(raw: ManifestService): Row {
  return {
    key: keyOf(),
    raw,
    id: raw.id ?? '',
    kind: raw.kind ?? 'system',
    unit: raw.unit ?? '',
    desc: raw.desc ?? '',
    ports: Array.isArray(raw.ports) ? raw.ports : [],
    probe: raw.probe ?? null,
  }
}

/** 空白行：id 交给用户填，其余给可用默认值 */
function blankRow(): Row {
  return { key: keyOf(), raw: null, id: '', kind: 'system', unit: '', desc: '', ports: [], probe: null }
}

/** 以原始条目为基，只覆盖界面上真正能编辑的字段；探针按类型做完整归一。 */
function toWire(row: Row): ManifestService {
  const base: Partial<ManifestService> = row.raw ?? {}
  const probe = row.probe
  const isHttp = probe?.type === 'http'
  return {
    ...base,
    id: row.id.trim(),
    kind: row.kind,
    unit: row.unit,
    desc: row.desc,
    // 数字还是 { port, bind } 保持原形状，bind 一字不改地带回去
    ports: row.ports.map((p) => (typeof p === 'number' ? Number(p) || 0 : { ...p, port: Number(p.port) || 0 })),
    probe: probe
      ? {
          ...(base.probe ?? {}),
          type: probe.type,
          url: isHttp ? probe.url : '',
          hostPort: isHttp ? '' : probe.hostPort,
          expect: {
            ...(base.probe?.expect ?? {}),
            // tcp 只连端口：不做状态码 / 响应体断言（后端对 tcp 带这些值直接 400）
            status: isHttp ? Number(probe.expect?.status) || 0 : 0,
            bodyContains: isHttp ? (probe.expect?.bodyContains ?? '') : '',
            maxMs: Number(probe.expect?.maxMs) || 0,
          },
          timeoutMs: Number(probe.timeoutMs) || 0,
        }
      : null,
  }
}

function fingerprint(rows: ManifestService[]): string {
  return JSON.stringify(rows)
}

export function ManifestEditor({
  mode,
  stationError,
  onSaved,
  onDirtyChange,
}: {
  mode: 'live' | 'mock' | 'local'
  stationError: string | null
  /** 保存成功后重拉 /api/services，让概览矩阵立刻反映探针状态 */
  onSaved: () => void
  /** 有未保存修改时通知外层：切换页面要先过一次确认，别静默丢 */
  onDirtyChange?: (dirty: boolean) => void
}) {
  const [rows, setRows] = useState<Row[]>([])
  const [loaded, setLoaded] = useState<string>('[]')
  const [file, setFile] = useState<ManifestFile | null>(null)
  const [loading, setLoading] = useState(true)
  const [saving, setSaving] = useState(false)
  /** 这是样例数据（从未成功读过清单时才会有） */
  const [sample, setSample] = useState(false)
  /** 最近一次读取失败的原因；只用来提示 + 禁止保存，绝不清空内容 */
  const [offline, setOffline] = useState<Gate | null>(null)
  const [banner, setBanner] = useState<Banner | null>(null)
  const [fieldError, setFieldError] = useState<string | null>(null)
  const [confirmAt, setConfirmAt] = useState<string | null>(null)
  const [confirmReload, setConfirmReload] = useState(false)

  const everLoaded = useRef(false)
  const prevMode = useRef(mode)

  // load 只依赖「用户动作」，不依赖连接状态：mode/stationError 变化不得触发重拉，
  // 否则后台轮询一抖就把正在编辑的内容换掉。用 ref 拿最新值。
  const modeRef = useRef(mode)
  modeRef.current = mode
  const dirtyRef = useRef(false)

  const load = useCallback(async (opts?: { force?: boolean }) => {
    // 有未保存的修改就不覆盖，除非用户显式确认过「重读」
    if (dirtyRef.current && !opts?.force) return
    setLoading(true)
    setBanner(null)
    setFieldError(null)
    setConfirmAt(null)
    setConfirmReload(false)
    // 重读就从干净状态重新判：旧结论不许挂在那里等下一次点击
    setOffline(null)
    // 本机模式不发任何请求：它就是「没有工作站」，别拿样例冒充清单
    if (modeRef.current === 'local') {
      setFile(null)
      setRows([])
      setLoaded('[]')
      setSample(false)
      setOffline({
        title: '本机模式：不连工作站，所以没有服务清单',
        hints: ['只当启动台用时服务清单无从谈起', '在「设置 → 连接」里填工作站地址后，这里就能编辑'],
      })
      setLoading(false)
      return
    }
    // 「强制离线预览」是用户明确选的模式：不连工作站，直接给样例（同样只读）
    if (loadSettings().forceMock) {
      setFile(mockManifest)
      setRows(mockManifest.services.map(toRow))
      setLoaded(fingerprint(mockManifest.services.map(toRow).map(toWire)))
      setSample(true)
      setOffline(null)
      setLoading(false)
      return
    }
    try {
      const manifest = await new StationClient(loadSettings()).getManifest()
      const next = manifest.services.map((svc) =>
        toRow({ ...svc, ports: Array.isArray(svc.ports) ? svc.ports : [], desc: svc.desc ?? '', probe: svc.probe ?? null }),
      )
      setFile(manifest)
      setRows(next)
      setLoaded(fingerprint(next.map(toWire)))
      setSample(false)
      setOffline(null)
      everLoaded.current = true
    } catch (err) {
      const g = explainFailure(err, {
        baseUrl: loadSettings().baseUrl.trim(),
        pageProtocol: typeof window !== 'undefined' ? window.location.protocol : undefined,
      })
      setOffline({
        title: g.title,
        hints:
          err instanceof ApiError && err.status === 404
            ? ['工作站上的 daemon 可能是还没有 /api/manifest 的版本', ...g.hints]
            : g.hints,
        transient: CONNECTION_FAILURES.has(g.kind),
      })
      // 只有「从来没读到过真清单」才退到样例；已经读到过的内容原样留着
      if (!everLoaded.current) {
        setFile(mockManifest)
        setRows(mockManifest.services.map(toRow))
        setLoaded(fingerprint(mockManifest.services.map(toRow).map(toWire)))
        setSample(true)
      }
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  // 连接恢复（轮询从非 live 回到 live）时，清掉上一次读清单失败留下的离线状态：
  // 否则保存会一直禁用，非得再点一次「重读」才恢复。manifest 专属的失败（401 / 404）
  // 期间 mode 一直是 live、没有这次翻转，所以不会被误清。
  useEffect(() => {
    const recovered = prevMode.current !== 'live' && mode === 'live'
    prevMode.current = mode
    if (recovered) setOffline((cur) => (cur && cur.transient ? null : cur))
  }, [mode])


  const dirty = useMemo(() => fingerprint(rows.map(toWire)) !== loaded, [rows, loaded])
  dirtyRef.current = dirty

  // 有未保存修改时告诉外层：切页要先确认，别静默丢掉
  useEffect(() => {
    onDirtyChange?.(dirty)
  }, [dirty, onDirtyChange])

  // 卸载（= 用户确认离开）时把标记清掉，别让外层一直以为还有未保存修改
  useEffect(() => () => onDirtyChange?.(false), [onDirtyChange])

  const isLocal = mode === 'local'
  const hasRealContent = file !== null && !sample
  /** 连接断了但手里还有上次读到的清单：保留内容，只禁保存 */
  const connectionLost = !isLocal && mode !== 'live' && hasRealContent
  const readOnly = isLocal || mode !== 'live' || offline !== null || sample || (file?.readOnly ?? false) || file === null
  const disabled = readOnly || saving || loading
  const emptyId = rows.some((r) => r.id.trim() === '')
  const badPort = rows.some((r) => r.ports.some((p) => !portOk(p)))
  const blocked = emptyId || badPort

  const notice: Gate | null = (() => {
    if (isLocal) return offline ?? { title: '本机模式：不连工作站，所以没有服务清单', hints: [] }
    if (sample)
      return {
        title: offline ? `离线预览：样例清单只读（${offline.title}）` : '离线预览：下面是样例清单，只读',
        hints: [
          stationError ? `daemon 返回：${stationError}` : '这是「强制离线预览」模式，没有连任何工作站',
          ...(offline?.hints ?? []).slice(0, 2),
          '接上工作站后，这里才能真的增删改并写回磁盘；现在保存按钮是禁用的',
        ],
      }
    if (connectionLost)
      return {
        title: '连接中断：正在显示上次读取的清单，暂时无法保存',
        hints: [
          stationError ? `daemon 返回：${stationError}` : '工作站暂时连不上',
          '内容不会被样例数据替换；连上之后照常保存，或点「重读」拉最新的',
        ],
      }
    if (offline)
      return hasRealContent
        ? {
            title: `连接中断：正在显示上次读取的清单，暂时无法保存（${offline.title}）`,
            hints: [stationError ? `daemon 返回：${stationError}` : '这次读取清单失败', ...offline.hints],
          }
        : { title: offline.title, hints: offline.hints }
    if (file?.readOnly)
      return {
        title: '这份清单现在是只读的',
        hints: ['daemon 以只读方式加载了清单；先解决文件权限或配置，再回来编辑'],
      }
    return null
  })()

  // 一动手就撤掉上一次的字段高亮：红框是「这个还没改对」的提示，不是装饰
  const patch = (key: string, next: Partial<Pick<Row, 'id' | 'kind' | 'unit' | 'desc'>>) => {
    setFieldError(null)
    setRows((list) => list.map((r) => (r.key === key ? { ...r, ...next } : r)))
  }

  const patchProbe = (key: string, next: Partial<ProbeSpec>) => {
    setFieldError(null)
    setRows((list) =>
      list.map((r) => (r.key === key && r.probe ? { ...r, probe: { ...r.probe, ...next } } : r)),
    )
  }

  const patchExpect = (key: string, next: Partial<ProbeSpec['expect']>) => {
    setFieldError(null)
    setRows((list) =>
      list.map((r) =>
        r.key === key && r.probe
          ? { ...r, probe: { ...r.probe, expect: { ...r.probe.expect, ...next } } }
          : r,
      ),
    )
  }

  const changeProbeType = (key: string, value: '' | 'http' | 'tcp') => {
    setFieldError(null)
    setRows((list) =>
      list.map((r) => {
        if (r.key !== key) return r
        if (value === '') return { ...r, probe: null }
        if (r.probe?.type === value) return r
        return { ...r, probe: emptyProbe(value) }
      }),
    )
  }

  // ports：一行一个数字；元素原来是 { port, bind } 的就地改 port，bind 留着
  const setPort = (key: string, index: number, value: number) => {
    setFieldError(null)
    setRows((list) =>
      list.map((r) =>
        r.key === key
          ? {
              ...r,
              ports: r.ports.map((p, i) =>
                i !== index ? p : typeof p === 'number' ? value : { ...p, port: value },
              ),
            }
          : r,
      ),
    )
  }

  const addPort = (key: string) => {
    setFieldError(null)
    setRows((list) => list.map((r) => (r.key === key ? { ...r, ports: [...r.ports, 0] } : r)))
  }

  const removePort = (key: string, index: number) => {
    setFieldError(null)
    setRows((list) =>
      list.map((r) => (r.key === key ? { ...r, ports: r.ports.filter((_, i) => i !== index) } : r)),
    )
  }

  const save = async () => {
    if (disabled || blocked) return
    setSaving(true)
    setBanner(null)
    setFieldError(null)
    const payload = rows.map(toWire)
    try {
      const res = await new StationClient(loadSettings()).putManifest(payload)
      const backup = res.backup ? ` · 备份 ${res.backup}` : ''
      setBanner({ tone: 'ok', text: `已写入 ${res.path}（${res.count} 条）${backup}` })
      setLoaded(fingerprint(payload))
      // 概览矩阵的探针状态需要重拉一次 /api/services 才会更新
      onSaved()
    } catch (err) {
      const g = explainFailure(err, {
        baseUrl: loadSettings().baseUrl.trim(),
        pageProtocol: typeof window !== 'undefined' ? window.location.protocol : undefined,
      })
      const field = err instanceof ApiError ? err.field : undefined
      setFieldError(field ?? null)
      // 后端 4xx 自带人话（"第 2 条的服务 id 重复：orca"），原样显示；连不上的才走 failures.ts 的口径
      if (err instanceof ApiError && err.status > 0) {
        setBanner({ tone: 'err', text: err.message })
      } else {
        setBanner({ tone: 'err', text: g.title, hints: g.hints })
      }
    } finally {
      setSaving(false)
    }
  }

  // field 是 JSONPath：services[1].desc / services[1].ports[0] / services[1].ports[0].bind / services[1].probe.url
  const hl = (index: number, path: string) =>
    fieldError === `services[${index}].${path}` || fieldError === `services[${index}]`
  /** 端口：后端发的是 services[i].ports[j]（端口不合法）或 services[i].ports[j].bind */
  const hlPort = (index: number, j: number) => {
    const base = `services[${index}].ports[${j}]`
    const f = fieldError ?? ''
    return f === base || f.startsWith(`${base}.`) || f === `services[${index}]`
  }
  /** bind 没有控件，只能给一句可执行的动作 */
  const bindErrorAt = (index: number) => {
    const f = fieldError ?? ''
    return f.startsWith(`services[${index}].ports[`) && f.endsWith('.bind')
  }
  // 后端只说 "services[1]" 时整行描红，细到字段时只描那个输入框
  const rowFlagged = (index: number) => (fieldError ?? '').startsWith(`services[${index}]`)

  const counts = `${rows.length} 条${dirty ? ' · 有未保存修改' : ''}`

  return (
    <Panel
      index="03"
      title="服务清单"
      unit="MANIFEST"
      actions={
        <div className="flex items-center gap-2">
          {sample ? (
            <span className="mono border border-line-2 px-1 text-[9px] tracking-[0.16em] text-warn">MOCK</span>
          ) : null}
          {dirty ? (
            <span className="mono text-[10px] text-warn" title="重读会丢弃这些修改">
              未保存
            </span>
          ) : null}
          <button
            className="cut flex items-center gap-1 border border-line-2 px-2 py-0.5 text-[11px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-40"
            onClick={() => (dirty ? setConfirmReload(true) : void load({ force: true }))}
            disabled={loading || saving}
            title={dirty ? '有未保存的修改，重读前要确认' : '重新读取工作站上的清单'}
          >
            <RefreshCw size={10} /> 重读
          </button>
          <button
            className="cut bg-accent px-3 py-1 text-[12px] text-ground hover:bg-white disabled:opacity-40"
            onClick={() => void save()}
            disabled={disabled || blocked}
            title={
              readOnly
                ? '当前不可写'
                : emptyId
                  ? '还有条目的 id 没填'
                  : badPort
                    ? '还有端口没填对（1–65535）'
                    : dirty
                      ? '把整份清单写回工作站'
                      : '没有改动'
            }
          >
            {saving ? '保存中…' : '保存'}
          </button>
        </div>
      }
    >
      <div className="space-y-3">
        <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1 border-b border-line pb-2.5">
          <span className="meta">{counts}</span>
          {file?.source && !sample ? <span className="meta">来源 {file.source}</span> : null}
          {file?.path && !sample ? (
            <span className="mono min-w-0 truncate text-[10px] text-line-3" title={file.path}>
              {file.path}
            </span>
          ) : null}
          <span className="meta ml-auto">
            把 id / 单元名填对就能加一个被监控的服务；校验与备份由 daemon 负责
          </span>
        </div>

        {confirmReload ? (
          <div className="flex flex-wrap items-center gap-2 border border-warn/40 bg-warn-dim px-3 py-2">
            <AlertTriangle size={12} className="shrink-0 text-warn" />
            <span className="text-[12px] leading-relaxed text-warn">
              有未保存的修改，重读会用工作站上的最新清单覆盖它们
            </span>
            <button
              className="cut border border-warn/60 px-2 py-0.5 text-[11px] text-warn hover:bg-warn-dim"
              onClick={() => void load({ force: true })}
            >
              确认重读（丢弃修改）
            </button>
            <button
              className="cut border border-line-2 px-2 py-0.5 text-[11px] text-muted hover:text-ink"
              onClick={() => setConfirmReload(false)}
            >
              取消
            </button>
          </div>
        ) : null}

        {notice ? (
          <div className="flex gap-2 border border-warn/40 bg-warn-dim px-3 py-2">
            <AlertTriangle size={12} className="mt-1 shrink-0 text-warn" />
            <div className="min-w-0">
              <p className="text-[12px] leading-relaxed text-warn">{notice.title}</p>
              <ul className="mt-1 space-y-0.5">
                {notice.hints.map((h) => (
                  <li key={h} className="mono text-[10.5px] leading-relaxed text-muted">
                    · {h}
                  </li>
                ))}
              </ul>
            </div>
          </div>
        ) : null}

        {banner ? (
          <div
            className={`flex gap-2 border px-3 py-2 ${
              banner.tone === 'ok' ? 'border-ok-line bg-ok-dim' : 'border-err/40 bg-err-dim'
            }`}
          >
            <StatusDot state={banner.tone === 'ok' ? 'ok' : 'fail'} />
            <div className="min-w-0">
              <p
                className={`mono text-[11px] leading-relaxed ${
                  banner.tone === 'ok' ? 'text-ok' : 'text-err'
                }`}
              >
                {banner.text}
              </p>
              {banner.hints ? (
                <ul className="mt-1 space-y-0.5">
                  {banner.hints.map((h) => (
                    <li key={h} className="mono text-[10.5px] leading-relaxed text-muted">
                      · {h}
                    </li>
                  ))}
                </ul>
              ) : null}
            </div>
          </div>
        ) : null}

        {loading ? (
          <p className="hatch px-3 py-8 text-center text-[12px] text-faint">正在读取清单…</p>
        ) : null}

        {!loading && rows.length === 0 ? (
          <div className="hatch px-3 py-8 text-center">
            <p className="text-[12px] text-faint">
              {readOnly ? '读不到可编辑的清单' : '清单还是空的：点下面「添加条目」加第一个服务'}
            </p>
          </div>
        ) : null}

        <ul className="space-y-2.5">
          {rows.map((row, i) => {
            const confirmed = confirmAt === row.key
            const probeType: '' | 'http' | 'tcp' = row.probe?.type ?? ''
            return (
              <li
                key={row.key}
                className={`border px-3 py-2.5 ${rowFlagged(i) ? 'border-err/50' : 'border-line'}`}
              >
                <div className="mb-2 flex items-center gap-2">
                  <span className="meta w-5 shrink-0 text-line-3">{String(i + 1).padStart(2, '0')}</span>
                  <span className="mono min-w-0 truncate text-[11px] text-muted" title={row.desc || row.id}>
                    {row.desc || row.id || '（新条目）'}
                  </span>
                  <span className="meta ml-auto">
                    {row.kind}
                    {row.unit ? ` · ${row.unit}` : ''}
                  </span>
                  {confirmed ? (
                    <span className="flex items-center gap-1.5">
                      <span className="mono text-[10px] text-warn">删除 · 保存后生效</span>
                      <button
                        className="cut border border-err/50 px-2 py-0.5 text-[11px] text-err hover:bg-err-dim"
                        onClick={() => {
                          setRows((list) => list.filter((r) => r.key !== row.key))
                          setConfirmAt(null)
                        }}
                      >
                        确认删除
                      </button>
                      <button
                        className="cut border border-line-2 px-2 py-0.5 text-[11px] text-muted hover:text-ink"
                        onClick={() => setConfirmAt(null)}
                      >
                        取消
                      </button>
                    </span>
                  ) : (
                    <button
                      className="text-faint hover:text-err disabled:opacity-30"
                      disabled={disabled}
                      title="删除这条（需二次确认）"
                      aria-label={`删除第 ${i + 1} 条（需二次确认）`}
                      onClick={() => setConfirmAt(row.key)}
                    >
                      <Trash2 size={12} />
                    </button>
                  )}
                </div>

                <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-4">
                  <Field
                    label="id"
                    hint={
                      row.id && !ID_PATTERN.test(row.id.trim())
                        ? 'id 只允许小写字母、数字、点、下划线、短横，且不能以符号开头'
                        : '必填，形如 reverse-proxy'
                    }
                  >
                    <input
                      className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                        hl(i, 'id') ? 'border-err' : 'border-line'
                      }`}
                      value={row.id}
                      disabled={disabled}
                      spellCheck={false}
                      maxLength={64}
                      placeholder="reverse-proxy"
                      onChange={(e) => patch(row.key, { id: e.target.value })}
                    />
                  </Field>
                  <Field label="desc" hint="显示名 / 一句话描述，可空；空着界面就显示 id">
                    <input
                      className={`w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                        hl(i, 'desc') ? 'border-err' : 'border-line'
                      }`}
                      value={row.desc}
                      disabled={disabled}
                      maxLength={80}
                      placeholder="反向代理 / 泛域名 HTTPS"
                      onChange={(e) => patch(row.key, { desc: e.target.value })}
                    />
                  </Field>
                  <Field label="kind">
                    <select
                      className={`w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                        hl(i, 'kind') ? 'border-err' : 'border-line'
                      }`}
                      value={row.kind}
                      disabled={disabled}
                      onChange={(e) => patch(row.key, { kind: e.target.value })}
                    >
                      {(KINDS.includes(row.kind) ? KINDS : [row.kind, ...KINDS]).map((k) => (
                        <option key={k} value={k}>
                          {k}
                        </option>
                      ))}
                    </select>
                  </Field>
                  <Field label="unit" hint="systemd 单元或容器名，≤200">
                    <input
                      className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                        hl(i, 'unit') ? 'border-err' : 'border-line'
                      }`}
                      value={row.unit}
                      disabled={disabled}
                      spellCheck={false}
                      maxLength={200}
                      placeholder="caddy"
                      onChange={(e) => patch(row.key, { unit: e.target.value })}
                    />
                  </Field>
                </div>

                <div className="mt-2">
                  <p className="meta mb-1 text-[9.5px]">
                    ports
                    <span className="ml-2 text-line-3">一行一个端口；原条目里的 bind 原样保留，v1 不在界面里编辑</span>
                  </p>
                  <div className="flex flex-wrap items-center gap-1.5">
                    {row.ports.map((p, pi) => (
                      <span key={pi} className="flex items-center">
                        <input
                          type="number"
                          aria-label={`第 ${i + 1} 条的第 ${pi + 1} 个端口`}
                          className={`mono w-[96px] border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                            hlPort(i, pi) ? 'border-err' : 'border-line'
                          }`}
                          value={portValue(p) ? String(portValue(p)) : ''}
                          disabled={disabled}
                          placeholder="443"
                          onChange={(e) => setPort(row.key, pi, Number(e.target.value) || 0)}
                        />
                        <button
                          className="ml-1 text-faint hover:text-err disabled:opacity-30"
                          disabled={disabled}
                          title="删掉这个端口"
                          aria-label={`删掉第 ${i + 1} 条的第 ${pi + 1} 个端口`}
                          onClick={() => removePort(row.key, pi)}
                        >
                          <X size={11} />
                        </button>
                      </span>
                    ))}
                    <button
                      className="cut flex items-center gap-1 border border-line-2 px-2 py-0.5 text-[11px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-40"
                      disabled={disabled}
                      onClick={() => addPort(row.key)}
                    >
                      <Plus size={10} /> 端口
                    </button>
                    {row.ports.length === 0 ? (
                      <span className="meta">没有端口：这类服务只看 systemd / docker 状态</span>
                    ) : null}
                  </div>
                  {bindErrorAt(i) ? (
                    <p className="mono mt-1.5 text-[10.5px] leading-relaxed text-err">
                      bind 只接受 lan / local / public；界面上没有 bind 编辑器——删掉这个端口再加回来会丢掉 bind，
                      或者直接改工作站上的清单文件。
                    </p>
                  ) : null}
                  {tcpCarriesHttpOnly(row.probe) ? (
                    <p className="mono mt-1.5 text-[10.5px] leading-relaxed text-warn">
                      tcp 探针不校验响应体与状态码：保存时会把磁盘上残留的 bodyContains / status 归一为空 / 0
                    </p>
                  ) : null}
                </div>

                <div className="mt-2 border-t border-line pt-2">
                  <div className="grid grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-4">
                    <Field label="probe.type" hint="只支持 http / tcp；不配就按 systemd / docker 状态判断">
                      <select
                        className={`w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                          hl(i, 'probe.type') ? 'border-err' : 'border-line'
                        }`}
                        value={probeType}
                        disabled={disabled}
                        onChange={(e) =>
                          changeProbeType(row.key, e.target.value as '' | 'http' | 'tcp')
                        }
                      >
                        {PROBE_TYPES.map((p) => (
                          <option key={p.value || 'none'} value={p.value}>
                            {p.label}
                          </option>
                        ))}
                      </select>
                    </Field>

                    {row.probe?.type === 'http' ? (
                      <>
                        <Field label="probe.url" className="sm:col-span-2" hint="http 探针必填">
                          <input
                            className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                              hl(i, 'probe.url') ? 'border-err' : 'border-line'
                            }`}
                            value={row.probe.url}
                            disabled={disabled}
                            spellCheck={false}
                            placeholder="http://127.0.0.1:2019/config/"
                            onChange={(e) => patchProbe(row.key, { url: e.target.value })}
                          />
                        </Field>
                        <Field label="probe.timeoutMs">
                          <input
                            type="number"
                            className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                              hl(i, 'probe.timeoutMs') ? 'border-err' : 'border-line'
                            }`}
                            value={String(row.probe.timeoutMs || '')}
                            disabled={disabled}
                            placeholder="2000"
                            onChange={(e) => patchProbe(row.key, { timeoutMs: Number(e.target.value) || 0 })}
                          />
                        </Field>
                        <Field label="probe.expect.status">
                          <input
                            type="number"
                            className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                              hl(i, 'probe.expect.status') ? 'border-err' : 'border-line'
                            }`}
                            value={String(row.probe.expect?.status ?? 0)}
                            disabled={disabled}
                            placeholder="200"
                            onChange={(e) => patchExpect(row.key, { status: Number(e.target.value) || 0 })}
                          />
                        </Field>
                        <Field label="probe.expect.maxMs">
                          <input
                            type="number"
                            className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                              hl(i, 'probe.expect.maxMs') ? 'border-err' : 'border-line'
                            }`}
                            value={String(row.probe.expect?.maxMs ?? 0)}
                            disabled={disabled}
                            placeholder="1500"
                            onChange={(e) => patchExpect(row.key, { maxMs: Number(e.target.value) || 0 })}
                          />
                        </Field>
                        <Field label="probe.expect.bodyContains" className="sm:col-span-2" hint="空 = 不检查">
                          <input
                            className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                              hl(i, 'probe.expect.bodyContains') ? 'border-err' : 'border-line'
                            }`}
                            value={row.probe.expect?.bodyContains ?? ''}
                            disabled={disabled}
                            spellCheck={false}
                            placeholder="（留空）"
                            onChange={(e) => patchExpect(row.key, { bodyContains: e.target.value })}
                          />
                        </Field>
                      </>
                    ) : null}

                    {row.probe?.type === 'tcp' ? (
                      <>
                        <Field label="probe.hostPort" className="sm:col-span-2" hint="形如 127.0.0.1:6768">
                          <input
                            className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                              hl(i, 'probe.hostPort') ? 'border-err' : 'border-line'
                            }`}
                            value={row.probe.hostPort}
                            disabled={disabled}
                            spellCheck={false}
                            placeholder="127.0.0.1:6768"
                            onChange={(e) => patchProbe(row.key, { hostPort: e.target.value })}
                          />
                        </Field>
                        <Field label="probe.timeoutMs">
                          <input
                            type="number"
                            className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                              hl(i, 'probe.timeoutMs') ? 'border-err' : 'border-line'
                            }`}
                            value={String(row.probe.timeoutMs || '')}
                            disabled={disabled}
                            placeholder="2000"
                            onChange={(e) => patchProbe(row.key, { timeoutMs: Number(e.target.value) || 0 })}
                          />
                        </Field>
                        <Field label="probe.expect.maxMs">
                          <input
                            type="number"
                            className={`mono w-full border bg-ground px-2 py-1 text-[12px] text-ink outline-none focus:border-line-3 disabled:opacity-60 ${
                              hl(i, 'probe.expect.maxMs') ? 'border-err' : 'border-line'
                            }`}
                            value={String(row.probe.expect?.maxMs ?? 0)}
                            disabled={disabled}
                            placeholder="0"
                            onChange={(e) => patchExpect(row.key, { maxMs: Number(e.target.value) || 0 })}
                          />
                        </Field>
                      </>
                    ) : null}
                  </div>
                  {probeType === '' ? (
                    <p className="meta mt-1.5">不配置探针：只按 systemd / docker 状态判断这个服务活没活</p>
                  ) : null}
                </div>
              </li>
            )
          })}
        </ul>

        <div className="flex flex-wrap items-center gap-2 border-t border-line pt-3">
          <button
            className="cut flex items-center gap-1 border border-line-2 px-2.5 py-1 text-[12px] text-muted hover:border-line-3 hover:text-ink disabled:opacity-40"
            disabled={disabled}
            onClick={() => setRows((list) => [...list, blankRow()])}
          >
            <Plus size={11} /> 添加条目
          </button>
          {emptyId && !disabled ? (
            <span className="mono text-[10.5px] text-warn">
              有 {rows.filter((r) => !r.id.trim()).length} 条还没填 id，填完才能保存
            </span>
          ) : null}
          {badPort && !disabled ? (
            <span className="mono text-[10.5px] text-warn">
              有端口没填对（要 1–65535），补上或删掉那一行
            </span>
          ) : null}
          {rows.some((r) => r.id.trim() && !ID_PATTERN.test(r.id.trim())) && !disabled ? (
            <span className="mono text-[10.5px] text-warn">
              有 id 不符合 ^[a-z0-9][a-z0-9._-]*$，保存时 daemon 会拒
            </span>
          ) : null}
          <span className="meta ml-auto">
            {readOnly ? '当前只读（内容不会被样例替换）' : '保存 = 一次 PUT 全量覆盖；daemon 会先备份旧文件'}
          </span>
        </div>
      </div>
    </Panel>
  )
}

function Field({
  label,
  hint,
  className = '',
  children,
}: {
  label: string
  hint?: string
  className?: string
  children: React.ReactNode
}) {
  return (
    <label className={`block min-w-0 ${className}`} title={hint}>
      <span className="meta mb-0.5 block text-[9.5px]">{label}</span>
      {children}
    </label>
  )
}
