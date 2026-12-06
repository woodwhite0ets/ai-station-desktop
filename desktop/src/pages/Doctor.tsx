import { useEffect, useState } from 'react'
import { Copy, RefreshCw, Wrench } from 'lucide-react'
import type { DoctorCheck, DoctorGroup, DoctorStatus, StationAction } from '../api/types'
import { ActionDialog } from '../components/ActionDialog'
import { PageHead, Panel } from '../components/Panel'
import { StatusDot, type DotState } from '../components/StatusDot'
import { formatRanAt } from '../lib/format'
import type { ActionOutcome, ActionsState, DoctorState, FailureReport, StationMode } from '../lib/useStation'

/* 体检页：回答「要把这台机器装好配好，还差什么」，并让每一项能当场补上。
   只调两个只读接口：GET /api/doctor 与 GET /api/actions；
   真正改系统只在用户点了「立即修复」→ 确认弹窗 → POST /api/actions/{id}/run 之后发生。 */

const GROUPS: { key: DoctorGroup; index: string; title: string; unit: string }[] = [
  { key: 'platform', index: '01', title: '平台环境', unit: 'PLATFORM' },
  { key: 'deps', index: '02', title: '依赖', unit: 'DEPENDENCIES' },
  { key: 'config', index: '03', title: '配置', unit: 'CONFIG' },
]

/* 四态语义沿用 StatusDot，不另造色板：绿=已达要求，黄=能用但不合建议，红=缺前提/配置坏了，灰=本机无此前提 */
const DOT: Record<DoctorStatus, DotState> = { ok: 'ok', warn: 'warn', fail: 'fail', skip: 'skip' }
const TONE: Record<DoctorStatus, string> = {
  ok: 'text-ok',
  warn: 'text-warn',
  fail: 'text-err',
  skip: 'text-line-3',
}
const LABEL: Record<DoctorStatus, string> = {
  ok: '已达要求',
  warn: '建议改进',
  fail: '必须处理',
  skip: '本机不适用',
}

/* 契约 §10 的 code（可选，程序用）：目前只有 sudo-rule 给。
   它是给人看「为什么这行是 warn/skip」的关键——wider 时用户才知道自己的规则比需要的宽。 */
const CODE_LABEL: Record<string, string> = {
  installed: '已装且与当前生成一致',
  wider: '比需要的更宽',
  stale: '内容不一致或没生效',
  missing: '没装或生成不出来',
}

export function DoctorPage({
  mode,
  stationError,
  stationFailure,
  doctor,
  onLoad,
  onRecheck,
  actions,
  onRunAction,
}: {
  mode: StationMode
  /** 离线预览时的原始错误，用来说明「为什么这屏是空的」 */
  stationError: string | null
  /** 站级失败原因（401 / 连不上 / 403…）：决定离线预览那句到底该说哪一种 */
  stationFailure: FailureReport | null
  doctor: DoctorState
  /** 进页面取一次（不看 10 秒闸门）；挂载即触发，掉线/切站不触发 */
  onLoad: () => void
  onRecheck: () => void
  /** 动作目录：verifyCheckId === check.id 的那条就能当场补上 */
  actions: ActionsState
  /** 执行动作：界面只发 {"confirm": true}，结果与错误都落在这个弹窗里 */
  onRunAction: (id: string) => Promise<ActionOutcome>
}) {
  const [copied, setCopied] = useState<{ id: string; ok: boolean } | null>(null)
  /** 正在确认 / 正在看结果的那个动作 */
  const [activeAction, setActiveAction] = useState<StationAction | null>(null)

  // 体检只在进入这一页时请求一次：它要真探测（sudo-rule 那条还起子进程），不能跟着全局轮询跑
  const hasResult = doctor.data !== null || doctor.failure !== null
  useEffect(() => {
    if (mode === 'live' && !hasResult && !doctor.loading) onLoad()
  }, [mode, hasResult, doctor.loading, onLoad])

  // 复制了才敢说「已复制」；剪贴板不可用时把命令原文真的选中，让 Ctrl+C 能直接生效
  const copy = (id: string, command: string, block?: HTMLElement | null) => {
    void (async () => {
      let ok = true
      try {
        if (!navigator.clipboard) throw new Error('当前环境没有剪贴板接口')
        await navigator.clipboard.writeText(command)
      } catch {
        ok = false
        const selection = window.getSelection()
        if (block && selection) {
          const range = document.createRange()
          range.selectNodeContents(block)
          selection.removeAllRanges()
          selection.addRange(range)
        }
      }
      setCopied({ id, ok })
      window.setTimeout(() => setCopied((cur) => (cur?.id === id ? null : cur)), ok ? 1500 : 2600)
    })()
  }

  const report = doctor.data
  const summary = report?.summary
  const checks = report?.checks ?? []
  const platform = report?.platform

  const pending = summary ? summary.fail + summary.warn : 0
  const headline = !summary ? '' : summary.ready ? '就绪' : summary.fail > 0 ? `还有 ${pending} 项要处理` : '能用，建议改进'

  /* 动作目录：按 verifyCheckId 挂到对应的检查项上。
     能不能跑只看 daemon 给的 available（契约 §11 的四条推导），界面不自己猜：
     已经 ok 的 install.* / set.* 在 daemon 侧就已经是 available:false，按钮不会出现；
     只有 enable.autostart（availableWhen=check-present）会在对应的 systemd 项为 ok 时
     可用——那正是它唯一可用的时机（是否已注册在 POST 时按幂等判定）。 */
  const actionByCheck = new Map<string, StationAction>()
  for (const action of actions.data?.actions ?? []) actionByCheck.set(action.verifyCheckId, action)
  const running = actions.data?.running ?? null
  const canFix = mode === 'live'

  // 平台画像：只显示 daemon 真探测到的字段，探测不到就留空不补
  const platformLine = platform
    ? [
        platform.distro || platform.os,
        platform.kernel ? `内核 ${platform.kernel}` : '',
        platform.arch,
        platform.user ? `以 ${platform.user} 运行` : '',
      ]
        .filter(Boolean)
        .join(' · ')
    : ''

  return (
    <div className="space-y-4">
      <PageHead
        index="06"
        kicker="DOCTOR"
        title="体检"
        lead="这一屏回答一件事：要把这台机器装好配好，还差什么。只读体检，不改任何东西；缺的那几项能当场补上——点「立即修复」先看清要跑什么，确认后才动系统。"
        aside={
          <div className="crop relative flex items-center gap-3 border border-line-2 bg-panel/70 px-3.5 py-2.5">
            {report ? (
              <div className="leading-tight">
                <p className="meta text-[9.5px]">结果生成</p>
                <p className="mono text-[10.5px] text-muted">{formatRanAt(report.generatedAt)}</p>
              </div>
            ) : null}
            <button
              onClick={onRecheck}
              disabled={doctor.loading || mode !== 'live'}
              className="cut flex items-center gap-1.5 border border-line-2 px-2.5 py-1 text-[12px] text-muted transition-colors hover:border-line-3 hover:text-ink disabled:opacity-50"
            >
              <RefreshCw size={11} className={doctor.loading ? 'animate-spin' : ''} />
              {doctor.loading ? '正在体检…' : '重新体检'}
            </button>
          </div>
        }
      />

      {/* 本机模式：没有工作站就没有体检，这是刻意的空白，不是加载失败 */}
      {mode === 'local' ? (
        <Degrade
          tone="skip"
          tag="本机模式"
          title="本机模式只当启动台用，不连工作站，也就没有体检"
          hints={[
            '体检要在一台真的 Linux 工作站上做：读的是它的 PATH、systemd、配置与服务清单',
            '在「设置」里填工作站地址（或按 docs/BOOTSTRAP.md 一条命令把某台 Linux 变成工作站），这一屏就会逐项说清还差什么',
          ]}
        />
      ) : null}

      {/* 离线预览：按真实失败原因说话——token 不对和连不上是两件事，界面不能混成一句 */}
      {mode === 'mock' ? (
        <Degrade
          tone={stationFailure?.kind === 'auth' ? 'err' : 'warn'}
          tag={stationFailure?.kind === 'auth' ? '需要令牌' : '离线预览'}
          title={stationFailure ? `${stationFailure.title}，体检做不了` : '没连上 daemon，体检做不了'}
          hints={[
            ...(stationFailure
              ? stationFailure.hints
              : ['当前是离线预览状态，没有可体检的工作站']),
            stationError ? `最近一次请求失败：${stationError}` : '',
            '界面上其他数字是样例值，体检这类「结论」一律不编：修好上面这条再回这一屏',
          ].filter(Boolean)}
        />
      ) : null}

      {/* 接口层面拿不到结果：401 / 连不上 / 404（旧 daemon）各有各的说法 */}
      {mode === 'live' && doctor.failure ? (
        <Degrade
          tone={doctor.failure.kind === 'old-daemon' ? 'warn' : 'err'}
          tag={doctor.failure.kind === 'old-daemon' ? 'OLD DAEMON' : 'ERROR'}
          title={doctor.failure.title}
          hints={[...doctor.failure.hints, `原始错误：${doctor.failure.message}`]}
        />
      ) : null}

      {/* 动作目录拉不到：只有体检本身能出结论时才单独提示，否则上面的块已经说清了 */}
      {mode === 'live' && actions.failure && !doctor.failure ? (
        <Degrade
          tone={actions.failure.kind === 'old-daemon' ? 'warn' : 'err'}
          tag={actions.failure.kind === 'old-daemon' ? 'OLD DAEMON' : 'ACTIONS ERROR'}
          title={actions.failure.title}
          hints={[...actions.failure.hints, `原始错误：${actions.failure.message}`]}
        />
      ) : null}

      {/* running 非空：同一时刻只充一个动作（契约 §11），所有按钮禁用 */}
      {running ? (
        <p className="flex flex-wrap items-center gap-x-3 gap-y-1 border border-warn/30 bg-warn-dim px-3.5 py-2">
          <StatusDot state="warn" />
          <span className="text-[12px] text-ink">另一个动作正在执行</span>
          <span className="mono text-[10px] text-faint">
            {running.id} · 开始于 {formatRanAt(running.startedAt)}
          </span>
          <span className="text-[11px] text-muted">
            这期间所有「立即修复」都禁用：daemon 同一时刻只允许一个动作
          </span>
        </p>
      ) : null}

      {doctor.notice ? (
        <p className="border border-line border-l-accent/60 bg-panel/60 px-3.5 py-2 text-[12px] text-muted">
          <span className="mono mr-2 text-[10px] tracking-[0.12em] text-line-3">CACHED</span>
          {doctor.notice}
        </p>
      ) : null}

      {mode === 'live' && !report && !doctor.failure ? (
        <p className="hatch border border-line px-4 py-10 text-center text-[12px] text-faint">
          {doctor.loading ? '正在体检：读 PATH、/proc 与配置，通常 1 秒内回来' : '还没有体检结果：点右上「重新体检」'}
        </p>
      ) : null}

      {summary ? (
        <div className="crop relative border border-line bg-panel">
          <div className="flex flex-wrap items-center gap-x-5 gap-y-2 px-4 py-3">
            <span className="flex items-center gap-2">
              <StatusDot
                state={summary.ready ? 'ok' : summary.fail > 0 ? 'fail' : 'warn'}
                pulse={summary.ready}
                title={summary.ready ? LABEL.ok : summary.fail > 0 ? LABEL.fail : LABEL.warn}
              />
              <span
                className={`font-serif text-[16px] font-light ${
                  summary.ready ? 'text-ok' : summary.fail > 0 ? 'text-err' : 'text-warn'
                }`}
              >
                {headline}
              </span>
              {summary.ready ? (
                <span className="meta text-[10px]">这一台没有要补的东西</span>
              ) : null}
            </span>
            <span className="mono ml-auto flex items-center gap-2 text-[11px]">
              <Count k="ok" n={summary.ok} tone="text-ok" />
              <span className="text-line-3">·</span>
              <Count k="warn" n={summary.warn} tone="text-warn" />
              <span className="text-line-3">·</span>
              <Count k="fail" n={summary.fail} tone="text-err" />
              <span className="text-line-3">·</span>
              <Count k="skip" n={summary.skip} tone="text-line-3" />
            </span>
          </div>
          {platformLine ? (
            <p className="mono border-t border-line px-4 py-1.5 text-[10px] tracking-[0.06em] text-line-3">
              {platformLine}
            </p>
          ) : null}
        </div>
      ) : null}

      {GROUPS.map((group) => {
        const items = checks.filter((c) => c.group === group.key)
        if (items.length === 0) return null
        const todo = items.filter((c) => c.status === 'fail' || c.status === 'warn').length
        const skipped = items.filter((c) => c.status === 'skip').length
        return (
          <Panel
            key={group.key}
            index={group.index}
            title={group.title}
            unit={group.unit}
            bodyClassName="p-0"
            actions={
              <span className="meta flex items-center gap-2 text-[10px]">
                <span>{items.length} 项</span>
                {todo ? <span className="text-warn">{todo} 项待处理</span> : <span className="text-ok">全部达标</span>}
                {skipped ? <span className="text-line-3">{skipped} 项不适用</span> : null}
              </span>
            }
          >
            {items.map((check) => (
              <CheckRow
                key={check.id}
                check={check}
                copyState={copied?.id === check.id ? copied.ok : null}
                onCopy={(block) => copy(check.id, check.fix?.command ?? '', block)}
                action={canFix ? (actionByCheck.get(check.id) ?? null) : null}
                running={running !== null}
                onFix={(action) => setActiveAction(action)}
              />
            ))}
          </Panel>
        )
      })}

      {report && checks.length === 0 ? (
        <p className="hatch border border-line px-4 py-10 text-center text-[12px] text-faint">
          daemon 返回的体检结果是空的（checks 为 0 条）：这是 daemon 侧的问题，不是界面没加载。
        </p>
      ) : null}

      {activeAction ? (
        <ActionDialog
          key={activeAction.id}
          action={activeAction}
          catalog={actions.data}
          busy={running !== null}
          onClose={() => setActiveAction(null)}
          onRun={onRunAction}
          onPick={(id) => {
            const next = actions.data?.actions.find((a) => a.id === id)
            if (next) setActiveAction(next)
          }}
        />
      ) : null}
    </div>
  )
}

function CheckRow({
  check,
  copyState,
  onCopy,
  action,
  running,
  onFix,
}: {
  check: DoctorCheck
  /** null = 没点过；true = 复制成功，false = 剪贴板不可用 */
  copyState: boolean | null
  /** 参数是命令块本身：剪贴板不可用时用它把原文选中 */
  onCopy: (block: HTMLElement | null) => void
  /** verifyCheckId === check.id 的那个动作；没有就是 null（这一项不能当场补） */
  action: StationAction | null
  /** 目录里 running 非空：所有按钮禁用 */
  running: boolean
  onFix: (action: StationAction) => void
}) {
  const neutral = check.status === 'skip'
  return (
    <div className="border-b border-line/60 px-4 py-3 last:border-0 hover:bg-panel-2/40">
      <div className="flex items-start gap-2.5">
        <span className="mt-[7px] shrink-0">
          <StatusDot state={DOT[check.status]} title={LABEL[check.status]} />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-baseline gap-x-2.5 gap-y-1">
            <span className={`text-[12.5px] ${neutral ? 'text-muted' : 'text-ink'}`}>{check.title}</span>
            <span className={`mono text-[9.5px] tracking-[0.1em] ${TONE[check.status]}`}>{LABEL[check.status]}</span>
            {check.code ? (
              <span
                className="mono border border-line px-1 text-[9.5px] text-faint"
                title={`code: ${check.code}`}
              >
                {check.id === 'sudo-rule' ? '规则状态' : 'code'}：{CODE_LABEL[check.code] ?? check.code}
              </span>
            ) : null}
            <span className="mono ml-auto text-[9.5px] text-line-3">{check.id}</span>
          </div>
          {/* detail 是 daemon 写给人看的原话：整段原样显示，不截断、不省略 */}
          <p className="mt-1 text-[12px] leading-relaxed text-muted">{check.detail}</p>

          {check.fix ? (
            <div className="mt-2 border-l border-line-2 pl-2.5">
              <p className="text-[11.5px] leading-relaxed text-faint">
                <span className="mono mr-1.5 text-[9.5px] tracking-[0.1em] text-line-3">FIX</span>
                {check.fix.summary}
              </p>
              {/* command 缺省 = 没有一条命令能代劳，不渲染空代码框 */}
              {check.fix.command ? (
                <div className="mt-1.5 flex items-stretch gap-2">
                  <code className="mono min-w-0 flex-1 select-all overflow-x-auto border border-line bg-ground px-2.5 py-1.5 text-[11px] leading-relaxed text-accent">
                    {check.fix.command}
                  </code>
                  <button
                    onClick={(e) => onCopy(e.currentTarget.previousElementSibling as HTMLElement | null)}
                    title={copyState === false ? '剪贴板不可用：已替你选中，按 Ctrl+C 复制' : '复制这条命令'}
                    className="cut flex shrink-0 items-center gap-1 border border-line-2 px-2 text-[11px] text-muted transition-colors hover:border-line-3 hover:text-ink"
                  >
                    <Copy size={10} />
                    {copyState === null ? '复制' : copyState ? '已复制' : '手动复制'}
                  </button>
                </div>
              ) : null}
            </div>
          ) : null}

          {action ? (
            <div className="mt-2 flex flex-wrap items-center gap-x-2.5 gap-y-1.5">
              {action.available ? (
                <button
                  onClick={() => onFix(action)}
                  disabled={running}
                  className="cut flex shrink-0 items-center gap-1.5 border border-accent/40 bg-panel-2 px-2.5 py-1 text-[11.5px] text-ink transition-colors hover:border-accent hover:bg-panel disabled:opacity-40"
                >
                  <Wrench size={10} />
                  立即修复
                </button>
              ) : null}
              {/* 不可用时把 blockedReason 直接写出来，不藏进 tooltip */}
              {!action.available && action.blockedReason ? (
                <p className="min-w-0 flex-1 text-[11px] leading-relaxed text-line-3">{action.blockedReason}</p>
              ) : null}
              {!action.available ? (
                <button
                  onClick={() => onFix(action)}
                  className="mono shrink-0 text-[10.5px] text-accent underline-offset-4 hover:underline"
                >
                  看怎么补 ›
                </button>
              ) : null}
              <span className="mono ml-auto text-[9.5px] text-line-3">{action.id}</span>
            </div>
          ) : null}
        </div>
      </div>
    </div>
  )
}

function Count({ k, n, tone }: { k: string; n: number; tone: string }) {
  return (
    <span className="flex items-baseline gap-1">
      <span className="text-[10px] tracking-[0.1em] text-line-3">{k}</span>
      <span className={tone}>{n}</span>
    </span>
  )
}

/* 降级块：说清原因与下一步，不填充任何假数据 */
function Degrade({
  tone,
  tag,
  title,
  hints,
}: {
  tone: 'err' | 'warn' | 'skip'
  tag: string
  title: string
  hints: string[]
}) {
  const style =
    tone === 'err'
      ? 'border-err/40 bg-err-dim text-err'
      : tone === 'warn'
        ? 'border-warn/30 bg-warn-dim text-warn'
        : 'border-line bg-panel text-faint'
  return (
    <div className={`border px-3.5 py-2.5 ${style}`}>
      <p className="flex flex-wrap items-baseline gap-x-2.5">
        <span className="mono text-[9.5px] tracking-[0.14em]">{tag}</span>
        <span className="text-[12.5px]">{title}</span>
      </p>
      <ul className="mt-1.5 space-y-1">
        {hints.map((h) => (
          <li key={h} className="mono text-[10.5px] leading-relaxed text-muted">
            · {h}
          </li>
        ))}
      </ul>
    </div>
  )
}
