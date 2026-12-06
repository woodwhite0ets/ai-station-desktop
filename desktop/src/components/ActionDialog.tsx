import { useEffect, useState, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { AlertTriangle, Loader2, Play, X } from 'lucide-react'
import type {
  ActionPrivilege,
  ActionRunResult,
  ActionStepResult,
  ActionsResponse,
  PreparedSudoRule,
  StationAction,
} from '../api/types'
import type { ActionOutcome } from '../lib/useStation'
import { formatMs, formatRanAt } from '../lib/format'
import { CopyButton } from './CopyButton'
import { StatusDot } from './StatusDot'

/* ============================================================
   受控执行动作的二次确认 + 结果面板（契约 §11）
   ------------------------------------------------------------
   这一屏的前提是：daemon 只接受固定 argv + {"confirm": true}。
   所以确认弹窗不假装能编辑命令，执行结果把每一步的 argv / exitCode /
   耗时 / 输出尾部原样摆出来——「点了会发生什么」必须写在点之前。
   ============================================================ */

/** requiresRestart 的动作成功后要重启 daemon 才生效（契约 §10/§11：改配置重启） */
const RESTART_COMMAND = 'sudo systemctl restart ai-stationd'

const PRIVILEGE_LABEL: Record<ActionPrivilege['mode'], string> = {
  root: 'daemon 本身以 root 运行，直接执行，不需要规则',
  installed: '已装提权规则，走 sudo -n --',
  wider: '本机本来就能免密执行更多命令，这份最小规则没有额外价值',
  missing: '没有可用的提权规则：需要先在 enable.privileged 里生成一份，再由你自己装',
}

/** wider 必须说清楚：装这条规则不会让人变安全（契约 §11 的威胁模型就写在它旁边） */
const WIDER_NOTE =
  '你这台机器的用户本来就能免密执行任意命令，这条最小规则不会带来额外限制：它只是把「本来就能做的事」写成一张清单，不会让你更安全。'

/** 机器的提权状态：契约 §11 里 privilege 只挂在 needsRoot 的动作上，
    而四个 needsRoot 动作的 mode 是同一个值（同一次推导），取任意一个即可。 */
export function machinePrivilege(catalog: ActionsResponse | null): ActionPrivilege | null {
  return catalog?.actions.find((a) => a.needsRoot && a.privilege)?.privilege ?? null
}

export function ActionDialog({
  action,
  catalog,
  busy,
  onClose,
  onRun,
  onPick,
}: {
  action: StationAction
  catalog: ActionsResponse | null
  /** 目录里 running 非空：另一个动作正在跑，所有按钮禁用 */
  busy: boolean
  onClose: () => void
  onRun: (id: string) => Promise<ActionOutcome>
  /** 引导到另一个动作（missing 时指到 enable.privileged） */
  onPick: (id: string) => void
}) {
  const [outcome, setOutcome] = useState<ActionOutcome | null>(null)
  const [submitting, setSubmitting] = useState(false)
  /** 目录刷新后这条动作已经不是打开时的样子：点下去时才发现，就不发请求 */
  const [stale, setStale] = useState(false)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  /* 弹窗里的 action 是打开那一刻的快照，而目录每 15 秒（以及每次动作之后）会重拉：
     available / blockedReason / 提权状态都可能变。所以真发请求前按 id 回最新目录里再取一次，
     取不到或已经不可用就明说「状态已变化」，不照旧发——界面不替 daemon 保证一件过时的事。 */
  const submit = () => {
    const latest = catalog?.actions.find((a) => a.id === action.id) ?? null
    if (!latest || !latest.available) {
      setStale(true)
      return
    }
    setStale(false)
    setSubmitting(true)
    void (async () => {
      const res = await onRun(latest.id)
      setOutcome(res)
      setSubmitting(false)
    })()
  }

  // 需要管理员权限、但本机没有提权规则：先引导去 enable.privileged，不让按钮亮着骗人
  const needsRuleFirst = action.needsRoot && action.privilege?.mode === 'missing'
  const canRun = action.available && !busy && !needsRuleFirst && !submitting
  const privilege = action.privilege ?? machinePrivilege(catalog)

  // 挂到 body：页面容器带动画/滚动，弹窗不该受它的定位与裁剪影响
  return createPortal(
    <div
      className="fixed inset-0 z-40 flex items-start justify-center overflow-y-auto bg-ground/80 p-6"
      role="dialog"
      aria-modal="true"
      aria-labelledby="action-title"
      onClick={onClose}
    >
      <div
        className="crop relative my-auto w-full max-w-[760px] border border-line-2 bg-panel"
        onClick={(e) => e.stopPropagation()}
      >
        <header className="flex items-start justify-between gap-4 border-b border-line px-4 py-3">
          <div className="min-w-0">
            <p className="meta flex items-center gap-2 text-[9.5px] tracking-[0.16em] text-line-3">
              <span>ACTION</span>
              <span className="h-px w-4 bg-line-2" />
              <span>{action.group === 'deps' ? '依赖' : '配置'}</span>
            </p>
            <h2 id="action-title" className="mt-1.5 font-serif text-[17px] font-light leading-tight text-ink">
              {action.title}
            </h2>
            <p className="mono mt-1 text-[10px] text-line-3">{action.id}</p>
          </div>
          <button
            onClick={onClose}
            aria-label="关闭"
            className="cut flex shrink-0 items-center gap-1 border border-line-2 px-2 py-1 text-[11px] text-muted transition-colors hover:border-line-3 hover:text-ink"
          >
            <X size={11} />
            关闭
          </button>
        </header>

        <div className="max-h-[calc(100vh-14rem)] overflow-y-auto px-4 py-4">
          {stale ? (
            <p className="mb-3 border border-warn/30 bg-warn-dim px-3.5 py-2 text-[11.5px] leading-relaxed text-warn">
              <span className="mono mr-2 text-[9.5px] tracking-[0.14em]">STALE</span>
              动作状态已变化，请关闭重试：最新目录里 {action.id}{' '}
              {catalog?.actions.some((a) => a.id === action.id) ? '已经不可执行' : '已经没有这一条'}，刚才没有发出任何请求。
            </p>
          ) : null}
          {outcome ? (
            outcome.ok ? (
              <ResultBody action={action} result={outcome.result} privilege={privilege} />
            ) : (
              <FailureBody failure={outcome.failure} />
            )
          ) : (
            <ConfirmBody
              action={action}
              privilege={privilege}
              needsRuleFirst={needsRuleFirst}
              busy={busy}
              submitting={submitting}
              onPick={onPick}
            />
          )}
        </div>

        <footer className="flex flex-wrap items-center gap-2 border-t border-line px-4 py-3">
          {outcome ? (
            <>
              <button
                onClick={onClose}
                className="cut bg-accent px-3 py-1 text-[12px] text-ground transition-colors hover:bg-white"
              >
                关闭
              </button>
              {action.available && !busy ? (
                <button
                  onClick={submit}
                  disabled={submitting || needsRuleFirst}
                  className="cut border border-line-2 px-3 py-1 text-[12px] text-muted transition-colors hover:border-line-3 hover:text-ink disabled:opacity-50"
                >
                  {submitting ? '正在执行…' : '再执行一次'}
                </button>
              ) : null}
            </>
          ) : (
            <>
              <button
                onClick={submit}
                disabled={!canRun}
                className="cut flex items-center gap-1.5 bg-accent px-3 py-1 text-[12px] text-ground transition-colors hover:bg-white disabled:opacity-40"
              >
                {submitting ? <Loader2 size={11} className="animate-spin" /> : <Play size={11} />}
                {submitting ? '正在执行…' : '确认执行'}
              </button>
              <button
                onClick={onClose}
                className="cut border border-line-2 px-3 py-1 text-[12px] text-muted transition-colors hover:border-line-3 hover:text-ink"
              >
                取消
              </button>
              {needsRuleFirst ? (
                <button
                  onClick={() => onPick('enable.privileged')}
                  className="cut border border-line-3 px-3 py-1 text-[12px] text-ink transition-colors hover:bg-panel-2"
                >
                  先看提权规则（enable.privileged）
                </button>
              ) : null}
              {busy ? (
                <span className="mono ml-auto text-[10.5px] text-warn">另一个动作正在执行</span>
              ) : null}
            </>
          )}
        </footer>
      </div>
    </div>,
    document.body,
  )
}

/* ---------- 确认：点之前就把「会发生什么」写清楚 ---------- */

function ConfirmBody({
  action,
  privilege,
  needsRuleFirst,
  busy,
  submitting,
  onPick,
}: {
  action: StationAction
  privilege: ActionPrivilege | null
  needsRuleFirst: boolean
  busy: boolean
  submitting: boolean
  onPick: (id: string) => void
}) {
  return (
    <div className="space-y-4">
      <p className="text-[12.5px] leading-relaxed text-muted">{action.summary}</p>

      <Block title="将要执行的命令">
        {/* 契约 §11 的 GET /api/actions 没有 argv 字段：命令全部编译进 daemon 二进制。
            这里不假装能预览，说清楚为什么，并指出真正会跑的命令在执行结果里。 */}
        <p className="text-[12px] leading-relaxed text-ink">命令由 daemon 内置，界面不可传入参数。</p>
        <p className="mt-1.5 text-[11.5px] leading-relaxed text-faint">
          动作 id 只做枚举查表（查不到就 404），argv 全部编译进二进制，不走 shell；请求体只有{' '}
          <span className="mono text-accent">{`{"confirm": true}`}</span>
          。每一步真正跑的 argv 会在执行结果的 steps[] 里原样返回。
        </p>
      </Block>

      <Block title="权限与副作用">
        <dl className="grid grid-cols-[7.5rem_1fr] gap-x-4 gap-y-1.5 text-[12px]">
          <dt className="text-faint">需要管理员（root）</dt>
          <dd className="text-ink">{action.needsRoot ? '是' : '否'}</dd>

          <dt className="text-faint">当前提权状态</dt>
          <dd className="min-w-0">
            {action.needsRoot && privilege ? (
              <>
                <span className={`mono text-[11px] ${privilege.mode === 'missing' ? 'text-warn' : 'text-ok'}`}>
                  {privilege.mode}
                </span>
                <span className="ml-2 text-[11.5px] text-muted">{PRIVILEGE_LABEL[privilege.mode]}</span>
                <p className="mt-1 text-[11px] leading-relaxed text-faint">{privilege.detail}</p>
              </>
            ) : (
              <span className="text-[11.5px] text-muted">
                {action.needsRoot ? '这台 daemon 没给 privilege 字段，无法判断提权状态' : '不需要 root，普通用户身份执行'}
              </span>
            )}
          </dd>

          <dt className="text-faint">是否改配置要重启</dt>
          <dd className="text-ink">
            {action.requiresRestart ? (
              <>
                是：写完要重启 daemon 才生效（
                <span className="mono text-accent">{RESTART_COMMAND}</span>）
              </>
            ) : (
              '否'
            )}
          </dd>
        </dl>
        {privilege?.mode === 'wider' && action.needsRoot ? <WiderNote /> : null}
      </Block>

      {needsRuleFirst ? (
        <div className="border border-warn/30 bg-warn-dim px-3.5 py-2.5">
          <p className="flex items-center gap-2 text-[12px] text-warn">
            <AlertTriangle size={12} />
            这条动作需要管理员权限，但本机还没有提权规则
          </p>
          <p className="mt-1.5 text-[11.5px] leading-relaxed text-muted">
            daemon 从不自己提权：没有规则时它只会失败（sudo -n 不交互）。先执行 enable.privileged 生成一份最小规则，你自己以管理员权限装一次，这条动作才真的能一键。
          </p>
          <button
            onClick={() => onPick('enable.privileged')}
            className="cut mt-2 border border-line-3 px-2.5 py-1 text-[11.5px] text-ink transition-colors hover:bg-panel-2"
          >
            查看提权规则 ›
          </button>
        </div>
      ) : null}

      {!action.available ? (
        <div className="border border-line bg-ground/60 px-3.5 py-2.5">
          <p className="meta text-[9.5px] tracking-[0.14em] text-line-3">不可用</p>
          <p className="mt-1 text-[11.5px] leading-relaxed text-muted">{action.blockedReason}</p>
        </div>
      ) : null}

      {busy ? (
        <p className="border border-warn/30 bg-warn-dim px-3.5 py-2 text-[11.5px] text-warn">
          另一个动作正在执行：同一时刻只允许一个动作，等它跑完再点。
        </p>
      ) : null}

      {submitting ? (
        <p className="mono text-[10.5px] text-faint">
          正在执行：daemon 的动作总预算 300 秒（单步 120 秒），慢镜像下装包可能要几分钟，期间别关这一页。
        </p>
      ) : null}
    </div>
  )
}

function WiderNote() {
  return (
    <p className="mt-2 border-l border-warn/50 pl-2.5 text-[11.5px] leading-relaxed text-warn">{WIDER_NOTE}</p>
  )
}

/* ---------- 结果：每一步都是执行事实，失败也照原样给 ---------- */

function ResultBody({
  action,
  result,
  privilege,
}: {
  action: StationAction
  result: ActionRunResult
  privilege: ActionPrivilege | null
}) {
  const steps = result.steps ?? []
  const started = new Date(result.startedAt).getTime()
  const finished = new Date(result.finishedAt).getTime()
  const total = Number.isFinite(started) && Number.isFinite(finished) ? finished - started : NaN

  return (
    <div className="space-y-3.5">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
        <span className="flex items-center gap-2">
          <StatusDot state={result.ok ? 'ok' : 'fail'} pulse={result.ok} />
          <span className={`font-serif text-[15px] font-light ${result.ok ? 'text-ok' : 'text-err'}`}>
            {result.ok ? (result.skipped ? '跳过（已经是目标状态）' : '执行成功') : '执行失败'}
          </span>
        </span>
        <span className="mono ml-auto text-[10px] text-line-3">
          {formatRanAt(result.startedAt)} → {formatRanAt(result.finishedAt)}
          {Number.isFinite(total) ? ` · ${formatMs(total)}` : ''}
        </span>
      </div>

      {result.skipped && result.skipReason ? (
        <Note tone="warn" tag="SKIP">
          {result.skipReason}
        </Note>
      ) : null}

      {!result.ok && result.error ? (
        <Note tone="err" tag="ERROR">
          {result.error}
        </Note>
      ) : null}

      {/* set.token 的明文只在这一份响应里出现一次，界面必须说清「只显示这一次」 */}
      {result.secret ? (
        <div className="border border-ok-line bg-ok-dim px-3.5 py-2.5">
          <p className="text-[12px] text-ok">新的访问令牌（只显示这一次）</p>
          <div className="mt-1.5 flex items-stretch gap-2">
            <pre className="mono min-w-0 flex-1 select-all overflow-x-auto whitespace-pre border border-line bg-ground px-2.5 py-2 text-[11px] text-accent">
              {result.secret}
            </pre>
            <CopyButton value={result.secret} label="复制令牌" />
          </div>
          <p className="mt-1.5 text-[11px] leading-relaxed text-muted">
            离开这一屏就再也拿不到了：daemon 不会在任何后续接口里返回它。重启 daemon 后按新令牌访问。
          </p>
        </div>
      ) : null}

      {result.prepared ? <PreparedBlock prepared={result.prepared} privilege={privilege} /> : null}

      {steps.length > 0 ? (
        <div className="space-y-2">
          <p className="meta flex items-center gap-2 text-[9.5px] tracking-[0.14em] text-line-3">
            <span>STEPS</span>
            <span className="h-px w-4 bg-line-2" />
            <span>{steps.length} 步</span>
          </p>
          {steps.map((step, i) => (
            <StepBlock key={`${i}-${step.title}`} step={step} index={i + 1} />
          ))}
        </div>
      ) : (
        <p className="border border-line px-3.5 py-2.5 text-[11.5px] leading-relaxed text-faint">
          {result.ok
            ? 'daemon 没有返回任何步骤：幂等跳过就是跳过，不假装执行过。'
            : '没有执行任何步骤（可能在准备阶段就被拒绝），原因见上方错误信息。'}
        </p>
      )}

      {/* verify 是「刚才那一下改对了吗」，回来后对应的体检行已经就地刷新 */}
      {result.verify ? (
        <div className="border border-line bg-panel-2/50 px-3.5 py-2.5">
          <p className="meta text-[9.5px] tracking-[0.14em] text-line-3">自动复检 · VERIFY</p>
          <p className="mt-1 flex flex-wrap items-baseline gap-x-2">
            <span className="mono text-[11px] text-ink">{result.verify.checkId}</span>
            <span
              className={`mono text-[10px] ${
                result.verify.status === 'ok'
                  ? 'text-ok'
                  : result.verify.status === 'warn'
                    ? 'text-warn'
                    : result.verify.status === 'fail'
                      ? 'text-err'
                      : 'text-line-3'
              }`}
            >
              {result.verify.status}
            </span>
            <span className="text-[11.5px] leading-relaxed text-muted">{result.verify.detail}</span>
          </p>
          <p className="mt-1 text-[10.5px] text-line-3">
            体检页对应那一行已经按这条结论就地更新，不用再点一次体检。
          </p>
        </div>
      ) : null}

      {action.requiresRestart && result.ok && !result.skipped ? (
        <div className="border border-line-2 bg-panel-2/60 px-3.5 py-2.5">
          <p className="meta text-[9.5px] tracking-[0.14em] text-line-3">需要重启 daemon 才生效</p>
          <div className="mt-1.5 flex items-stretch gap-2">
            <pre className="mono min-w-0 flex-1 select-all overflow-x-auto whitespace-pre border border-line bg-ground px-2.5 py-2 text-[11px] text-accent">
              {RESTART_COMMAND}
            </pre>
            <CopyButton value={RESTART_COMMAND} label="复制命令" />
          </div>
          <p className="mt-1.5 text-[11px] leading-relaxed text-muted">
            daemon 不会自己重启（重启会掐掉正在跑的请求）：到工作站上执行一次，新配置才开始生效。
          </p>
        </div>
      ) : null}
    </div>
  )
}

function StepBlock({ step, index }: { step: ActionStepResult; index: number }) {
  const argv = step.argv ?? []
  const failed = step.exitCode !== 0
  return (
    <div className="border border-line bg-ground/50">
      <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1 border-b border-line/60 px-3 py-1.5">
        <span className="meta text-[9.5px] text-line-3">{String(index).padStart(2, '0')}</span>
        <span className="text-[12px] text-ink">{step.title}</span>
        <span className={`mono text-[10px] ${failed ? 'text-err' : 'text-line-3'}`}>exit {step.exitCode}</span>
        <span className="mono text-[10px] text-line-3">{formatMs(step.durationMs)}</span>
        {step.truncated ? (
          <span className="mono text-[9.5px] text-warn" title="daemon 每步只保留尾部 8 KiB">
            输出只保留尾部 8 KiB
          </span>
        ) : null}
        {step.output ? <CopyButton value={step.output} label="复制输出" className="ml-auto" /> : null}
      </div>
      <div className="px-3 py-2">
        {argv.length > 0 ? (
          // argv 完整可见：长命令横向滚动，不折成一句
          <pre className="mono select-all overflow-x-auto whitespace-pre text-[11px] leading-relaxed text-accent">
            {argv.join(' ')}
          </pre>
        ) : (
          <p className="mono text-[10.5px] text-line-3">
            argv 为空数组：这一步不是子进程，是 daemon 自己做的文件操作（写 config.json / 写 systemd 单元）
          </p>
        )}
        {step.output ? (
          <pre className="mono mt-1.5 max-h-[240px] select-all overflow-auto whitespace-pre border-t border-line/60 pt-1.5 text-[11px] leading-relaxed text-muted">
            {step.output}
          </pre>
        ) : (
          <p className="mono mt-1 text-[10.5px] text-line-3">这一步没有输出</p>
        )}
      </div>
    </div>
  )
}

/* ---------- enable.privileged：只生成不安装，界面必须把三件事说清 ---------- */

function PreparedBlock({
  prepared,
  privilege,
}: {
  prepared: PreparedSudoRule
  privilege: ActionPrivilege | null
}) {
  // 只从生成的内容里取 Cmnd_Alias 那一行展示，不自己重写描述（契约 §11）
  const aliasLine =
    prepared.content.split('\n').find((line) => line.trimStart().startsWith('Cmnd_Alias'))?.trim() ?? ''

  return (
    <section className="border border-line-2 bg-panel-2/50">
      <header className="flex flex-wrap items-baseline gap-x-3 gap-y-1 border-b border-line px-3.5 py-2">
        <span className="meta text-[9.5px] tracking-[0.14em] text-line-3">PREPARED</span>
        <span className="font-serif text-[13.5px] font-light text-ink">提权规则已生成（没有写盘，也没有安装）</span>
        <span className="mono ml-auto text-[10px] text-line-3">
          {prepared.path} · {prepared.mode}
        </span>
      </header>
      <div className="space-y-3 px-3.5 py-3">
        {privilege?.mode === 'wider' ? <WiderNote /> : null}

        {aliasLine ? (
          <div>
            <p className="meta text-[9.5px] tracking-[0.12em] text-line-3">这条规则只允许下面这几条命令</p>
            <pre className="mono mt-1 select-all overflow-x-auto whitespace-pre border border-line bg-ground px-2.5 py-2 text-[11px] leading-relaxed text-accent">
              {aliasLine}
            </pre>
          </div>
        ) : null}

        <div>
          <div className="flex items-baseline justify-between gap-2">
            <p className="meta text-[9.5px] tracking-[0.12em] text-line-3">规则内容（只读）</p>
            <CopyButton value={prepared.content} label="复制内容" />
          </div>
          <pre className="mono mt-1 max-h-[220px] select-all overflow-auto whitespace-pre border border-line bg-ground px-2.5 py-2 text-[11px] leading-relaxed text-muted">
            {prepared.content}
          </pre>
        </div>

        <div>
          <p className="meta text-[9.5px] tracking-[0.12em] text-line-3">
            安装命令 · 需要你自己执行，需要管理员权限
          </p>
          <div className="mt-1 flex items-stretch gap-2">
            <pre className="mono min-w-0 flex-1 select-all overflow-x-auto whitespace-pre border border-line bg-ground px-2.5 py-2 text-[11px] leading-relaxed text-accent">
              {prepared.installCommand}
            </pre>
            <CopyButton value={prepared.installCommand} label="复制命令" />
          </div>
          <p className="mt-1 text-[11px] leading-relaxed text-faint">
            daemon 绝不自己写 /etc/sudoers.d：这条命令只给你复制，装不装由你决定。
          </p>
        </div>

        {/* 确定性摘要：同一环境两次生成内容一致，是事后核对「盘上那份是不是这里生成的」的唯一凭据 */}
        <div>
          <div className="flex items-baseline justify-between gap-2">
            <p className="meta text-[9.5px] tracking-[0.12em] text-line-3">内容摘要 · sha256</p>
            <CopyButton value={prepared.sha256} label="复制摘要" />
          </div>
          <pre className="mono mt-1 select-all overflow-x-auto whitespace-pre border border-line bg-ground px-2.5 py-2 text-[11px] leading-relaxed text-muted">
            {prepared.sha256}
          </pre>
          <p className="mt-1 text-[11px] leading-relaxed text-faint">
            同一台机器同一环境下两次生成的内容一致：装好之后跑一次{' '}
            <span className="mono text-accent">sha256sum {prepared.path}</span>
            {' '}对一下，就知道盘上那份是不是这里生成的这份。
          </p>
        </div>

        <div>
          <div className="flex items-baseline justify-between gap-2">
            <p className="meta text-[9.5px] tracking-[0.12em] text-line-3">收回命令 · 随时可以删掉收回授权</p>
            <CopyButton value={prepared.revertCommand} label="复制命令" />
          </div>
          <pre className="mono mt-1 select-all overflow-x-auto whitespace-pre border border-line bg-ground px-2.5 py-2 text-[11px] leading-relaxed text-muted">
            {prepared.revertCommand}
          </pre>
          <p className="mt-1 text-[11px] leading-relaxed text-faint">
            删掉这个文件后，四个需要 root 的动作立刻回到「只给命令、不能一键」。
          </p>
        </div>

        {prepared.omitted.length > 0 ? (
          <div>
            <p className="meta text-[9.5px] tracking-[0.12em] text-warn">没能进规则的部分</p>
            <ul className="mt-1 space-y-0.5">
              {prepared.omitted.map((line) => (
                <li key={line} className="mono text-[10.5px] leading-relaxed text-muted">
                  · {line}
                </li>
              ))}
            </ul>
          </div>
        ) : null}
      </div>
    </section>
  )
}

function FailureBody({ failure }: { failure: Extract<ActionOutcome, { ok: false }>['failure'] }) {
  return (
    <div className="space-y-3">
      <p className="flex items-center gap-2 font-serif text-[15px] font-light text-err">
        <StatusDot state="fail" />
        {failure.title}
      </p>
      <ul className="space-y-1.5 border border-err/40 bg-err-dim px-3.5 py-2.5">
        {failure.hints.map((hint) => (
          <li key={hint} className="text-[11.5px] leading-relaxed text-muted">
            · {hint}
          </li>
        ))}
      </ul>
      <p className="mono text-[10px] leading-relaxed text-line-3">原始错误：{failure.message}</p>
    </div>
  )
}

function Block({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section>
      <p className="meta mb-1.5 text-[9.5px] tracking-[0.14em] text-line-3">{title}</p>
      {children}
    </section>
  )
}

function Note({ tone, tag, children }: { tone: 'warn' | 'err'; tag: string; children: ReactNode }) {
  const style = tone === 'err' ? 'border-err/40 bg-err-dim text-err' : 'border-warn/30 bg-warn-dim text-warn'
  return (
    <p className={`border px-3.5 py-2 text-[11.5px] leading-relaxed ${style}`}>
      <span className="mono mr-2 text-[9.5px] tracking-[0.14em]">{tag}</span>
      {children}
    </p>
  )
}
