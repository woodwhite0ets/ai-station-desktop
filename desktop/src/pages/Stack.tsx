import { useState } from 'react'
import { ChevronRight, RefreshCw } from 'lucide-react'
import type { StackComponentStatus, StackStep } from '../api/types'
import { CopyButton } from '../components/CopyButton'
import { Degrade } from '../components/Degrade'
import { PageHead, Panel } from '../components/Panel'
import { StatusDot, type DotState } from '../components/StatusDot'
import {
  APPLY_HINT,
  applyCommands,
  formatMB,
  planAsText,
  serviceLine,
  planTotalMB,
  roleLabel,
  stackHeadline,
  statusDotFor,
  verifyKindHint,
  verifyLines,
  verifyOutcome,
} from '../lib/stackPlan'
import { useStack, type StackFailure } from '../lib/useStack'
import type { FailureReport, StationMode } from '../lib/useStation'

/* 装配页（M7）：选档位 → 看计划 → 看现状 → 拿一条可复制的装配命令。
 *
 * 这一版**不在应用内执行装配**：三个端点全是 GET，页面上没有任何「点了就动系统」
 * 的东西。06 面板给的是两条能在工作站上直接粘贴的命令（真装配 / --dry-run）。
 * 理由见 `applyCommands` 的注释：应用内一键要一个带进度、可取消、能续跑的任务系统，
 * 那是 M8 的事；在那之前不在最危险的代码路径上留一条没测过的分支。
 *
 * 请求节奏：进页面拉一次清单 + 默认档的 plan/status；切档位只重拉 plan/status；
 * 不挂轮询（status 是真探测，daemon 侧已有 10 秒缓存）。 */

const ROLE_TONE: Record<string, string> = {
  required: 'text-ink',
  recommended: 'text-muted',
  optional: 'text-faint',
  dependency: 'text-line-3',
}

const VERIFY_DOT: Record<'ok' | 'fail' | 'skip', DotState> = { ok: 'ok', fail: 'fail', skip: 'skip' }
const VERIFY_TONE: Record<'ok' | 'fail' | 'skip', string> = {
  ok: 'text-ok',
  fail: 'text-err',
  skip: 'text-line-3',
}

export function StackPage({
  mode,
  stationError,
  stationFailure,
}: {
  mode: StationMode
  /** 离线预览时的原始错误，用来说明「为什么这屏是空的」 */
  stationError: string | null
  /** 站级失败原因（401 / 连不上 / 403…）：决定降级块到底该说哪一种 */
  stationFailure: FailureReport | null
}) {
  const stack = useStack(mode === 'live')
  /** 展开的那一行（componentId）；一次只展开一个，免得一屏全是验收判据 */
  const [expanded, setExpanded] = useState<string | null>(null)

  const live = mode === 'live'
  const plan = stack.plan.data
  /** 档位清单与计划是同一次 `/api/stack` 请求带回来的，不再有第二次往返。
      失败时保留上一次成功的清单：选择器是唯一的出口，不能跟着失败一起消失。 */
  const availableStacks = plan?.availableStacks ?? []
  /** 一个档位都没有 = 合法但为空的状态（daemon 回 200 + availableStacks: []），不是错误 */
  const isEmpty = plan !== null && availableStacks.length === 0
  const status = stack.status.data
  const headline = status && !isEmpty ? stackHeadline(status.summary, status.components) : null
  /** 06 面板的命令：档位取自这一屏实际生效的计划，不在前端另拼一个默认值。
      契约里现在没有「daemon 是否支持 apply」的字段，所以这一块不做好坏判断，
      只把命令交出去；将来契约真加了这个信号，再照实提示。 */
  const commands = plan ? applyCommands(plan.stack.id) : null

  return (
    <div className="space-y-4">
      <PageHead
        index="07"
        kicker="ASSEMBLY"
        title="装配"
        lead="这一屏回答两件事：这个档位要装什么（计划），现在还差什么（现状）。全部只读——应用内装配还没做，这一屏给一条可复制的命令，你自己在这台工作站上跑。"
        aside={
          <div className="crop relative flex items-center gap-3 border border-line-2 bg-panel/70 px-3.5 py-2.5">
            {status ? (
              <div className="leading-tight">
                <p className="meta text-[9.5px]">档位</p>
                <p className="mono text-[10.5px] text-muted">{status.stack.id}</p>
              </div>
            ) : null}
            <button
              onClick={stack.reload}
              disabled={!live || stack.plan.loading || stack.status.loading}
              className="cut flex items-center gap-1.5 border border-line-2 px-2.5 py-1 text-[12px] text-muted transition-colors hover:border-line-3 hover:text-ink disabled:opacity-50"
            >
              <RefreshCw
                size={11}
                className={stack.plan.loading || stack.status.loading ? 'animate-spin' : ''}
              />
              {stack.plan.loading
                ? '正在读配方…'
                : stack.status.loading
                  ? '正在探测…'
                  : stack.selected
                    ? '重新读现状'
                    : '重新读配方'}
            </button>
          </div>
        }
      />

      {/* 本机模式：没有工作站就没有装配，这是刻意的空白，不是加载失败 */}
      {mode === 'local' ? (
        <Degrade
          tone="skip"
          tag="本机模式"
          title="本机模式只当启动台用，不连工作站，也就没有装配计划"
          hints={[
            '装配要在一台真的 Linux 工作站上做：读它的配方目录，探测它的 PATH、systemd、容器与端口',
            '在「设置」里填工作站地址（或按 docs/BOOTSTRAP.md 一条命令把某台 Linux 变成工作站），这一屏就会出现档位',
          ]}
        />
      ) : null}

      {/* 离线预览：按真实失败原因说话——token 不对和连不上是两件事 */}
      {mode === 'mock' ? (
        <Degrade
          tone={stationFailure?.kind === 'auth' ? 'err' : 'warn'}
          tag={stationFailure?.kind === 'auth' ? '需要令牌' : '离线预览'}
          title={stationFailure ? `${stationFailure.title}，装配页读不到东西` : '没连上 daemon，装配页读不到东西'}
          hints={[
            ...(stationFailure ? stationFailure.hints : ['当前是离线预览状态，没有可装配的工作站']),
            stationError ? `最近一次请求失败：${stationError}` : '',
            '装配计划与现状一律不编：这一屏宁可空着，也不给你看一份假配方',
          ].filter(Boolean)}
        />
      ) : null}

      {/* 一句说明：例如「上次选的档位不存在，已回到默认档」——恢复动作做了，就得说出来 */}
      {live && stack.notice ? (
        <p className="border border-line border-l-accent/60 bg-panel/60 px-3.5 py-2 text-[12px] text-muted">
          <span className="mono mr-2 text-[10px] tracking-[0.12em] text-line-3">NOTE</span>
          {stack.notice}
        </p>
      ) : null}

      {/* `/api/stack` 本身拿不到：404（旧 daemon / 不认识这个档位）、400（配方不合法，含用户配方
          带 command 判据）、连不上，各有各的说法。失败不清场：上一次的档位清单与计划还在下面，
          选择器照样能点。 */}
      {live && stack.plan.failure ? <FailureBlock failure={stack.plan.failure} /> : null}

      {/* 空档位列表：不是加载失败，是 recipes 目录里一个档位都没有（200 + availableStacks: []） */}
      {live && isEmpty ? (
        <Degrade
          tone="warn"
          tag="NO STACKS"
          title="没有找到任何档位，检查 daemon 的 recipes 目录"
          hints={[
            'daemon 能加载配方，但一个档位都没有：内置配方应当自带 minimal 与 orca 两档',
            '内置配方在 ai-stationd 二进制里（构建时 embed），用户配方用 --recipes <dir> 或 AI_STATION_RECIPES 追加',
            '核对一下：ai-stationd stack list 在同一台机器上应当列出至少两个档位',
          ]}
        />
      ) : null}

      {/* 01 档位选择器 */}
      {live && availableStacks.length > 0 ? (
        <Panel
          index="01"
          title="档位"
          unit="STACK"
          actions={<span className="meta text-[10px]">{availableStacks.length} 个可选</span>}
        >
          <div className="flex flex-wrap gap-2">
            {availableStacks.map((s) => {
              // 高亮只认「数据里生效的档位」；点了还没回来的是 pending（显示载入中）
              const active = s.id === stack.selected
              const pending = s.id === stack.pendingId && stack.plan.loading
              return (
                <button
                  key={s.id}
                  onClick={() => stack.select(s.id)}
                  aria-pressed={active}
                  aria-busy={pending}
                  className={`cut min-w-[180px] max-w-[280px] border px-3 py-2 text-left transition-colors ${
                    active
                      ? 'border-accent/60 bg-panel-2'
                      : 'border-line-2 bg-panel hover:border-line-3 hover:bg-panel-2/60'
                  }`}
                >
                  <p className="flex items-baseline gap-2">
                    <span className={`mono text-[11px] tracking-[0.08em] ${active ? 'text-accent' : 'text-faint'}`}>
                      {s.id}
                    </span>
                    {pending ? (
                      <span className="mono ml-auto text-[9px] tracking-[0.1em] text-accent">载入中…</span>
                    ) : s.isDefault ? (
                      <span className="mono ml-auto border border-line px-1 text-[9px] tracking-[0.1em] text-line-3">
                        默认
                      </span>
                    ) : null}
                  </p>
                  <p className={`mt-1 text-[12.5px] ${active ? 'text-ink' : 'text-muted'}`}>{s.title}</p>
                  {s.desc ? (
                    <p className="mt-0.5 line-clamp-2 text-[11px] leading-relaxed text-faint">{s.desc}</p>
                  ) : null}
                </button>
              )
            })}
          </div>
          <p className="mono mt-2.5 text-[10px] leading-relaxed text-line-3">
            档位清单与计划来自同一次 GET /api/stack（availableStacks + steps）；切档位重拉这一次，
            现状另走 /api/stack/status。高亮只在数据真的切过去之后才动——旧数据不会挂在别的档位名下。
          </p>
        </Panel>
      ) : null}

      {/* 02 摘要条 */}
      {live && headline && status ? (
        <div className="crop relative border border-line bg-panel">
          <div className="flex flex-wrap items-center gap-x-5 gap-y-2 px-4 py-3">
            <span className="meta text-line-3">02</span>
            <span className="flex items-center gap-2">
              <StatusDot
                state={headline.tone === 'ok' ? 'ok' : 'warn'}
                pulse={headline.tone === 'ok'}
                title={headline.tone === 'ok' ? '必需组件都在位' : '缺必需组件'}
              />
              <span
                className={`font-serif text-[16px] font-light ${headline.tone === 'ok' ? 'text-ok' : 'text-warn'}`}
              >
                {headline.text}
              </span>
            </span>
            <span className="mono ml-auto flex items-baseline gap-2 text-[11px]">
              <span className="text-[10px] tracking-[0.1em] text-line-3">在位</span>
              <span className="text-ok">{status.summary.present}</span>
              <span className="text-line-3">·</span>
              <span className="text-[10px] tracking-[0.1em] text-line-3">缺失</span>
              <span className="text-muted">{status.summary.missing}</span>
              <span className="text-line-3">·</span>
              <span className="text-[10px] tracking-[0.1em] text-line-3">必需缺失</span>
              <span className={status.summary.requiredMissing > 0 ? 'text-warn' : 'text-ok'}>
                {status.summary.requiredMissing}
              </span>
            </span>
          </div>
          {headline.missingRequired.length > 0 ? (
            <p className="mono border-t border-line px-4 py-1.5 text-[10px] tracking-[0.06em] text-warn">
              缺的必需组件：{headline.missingRequired.join('、')}
            </p>
          ) : null}
          {status.stack.title ? (
            <p className="mono border-t border-line px-4 py-1.5 text-[10px] tracking-[0.06em] text-line-3">
              {status.stack.id} · {status.stack.title}
              {plan ? ` · 计划 ${plan.steps.length} 步` : ''}
            </p>
          ) : null}
        </div>
      ) : null}

      {/* 计划或现状单独失败：各自说清，不互相掩盖 */}
      {live && stack.status.failure ? <FailureBlock failure={stack.status.failure} what="现状" /> : null}

      {live && !plan && !stack.plan.failure && !stack.plan.loading ? (
        <p className="hatch border border-line px-4 py-8 text-center text-[12px] text-faint">
          还没有计划：先在上面选一个档位
        </p>
      ) : null}

      {/* 03 计划表 */}
      {live && plan && !isEmpty ? (
        <Panel
          index="03"
          title="计划"
          unit="PLAN"
          bodyClassName="p-0"
          actions={
            <span className="meta flex items-center gap-2 text-[10px]">
              <span>{plan.steps.length} 步</span>
              <span>合计 {formatMB(planTotalMB(plan.steps))}</span>
            </span>
          }
        >
          <div className="grid grid-cols-[34px_minmax(0,1.5fr)_minmax(0,1.2fr)_66px_62px_46px_minmax(0,0.9fr)] border-b border-line px-4 py-1.5">
            {['#', '组件', '安装方式', '端口', '体积', 'ROOT', '依赖'].map((h) => (
              <span key={h} className="meta text-[9px] tracking-[0.12em]">
                {h}
              </span>
            ))}
          </div>
          {plan.steps.map((s) => (
            <PlanRow
              key={s.componentId}
              step={s}
              open={expanded === s.componentId}
              onToggle={() => setExpanded(expanded === s.componentId ? null : s.componentId)}
            />
          ))}
          {plan.steps.length === 0 ? (
            <p className="px-4 py-8 text-center text-[12px] text-faint">这个档位没有任何步骤。</p>
          ) : null}
          <p className="mono border-t border-line px-4 py-2 text-[10px] leading-relaxed text-line-3">
            顺序是拓扑序：依赖总排在依赖者之前，同层按档位里写的顺序。安装方式与验收是压成一行的说明文本，
            不是可执行命令——这一版不会执行任何安装。
          </p>
        </Panel>
      ) : null}

      {/* 04 配置：把已装的 agent 接到网关。这是配置，不是安装步；key 只以打码形态出现 */}
      {live && plan && !isEmpty && (plan.agents ?? []).length > 0 ? (
        <Panel
          index="04"
          title="配置"
          unit="AGENTS"
          bodyClassName="p-0"
          actions={
            <span className="meta text-[10px]">
              {plan.agents.length} 份 · 写入在 M6
            </span>
          }
        >
          {plan.agents.map((a) => (
            <div key={a.id} className="border-b border-line/60 px-4 py-2.5 last:border-0 hover:bg-panel-2/40">
              <div className="flex flex-wrap items-baseline gap-x-2.5 gap-y-1">
                <span className="mono text-[10px] text-line-3">{String(a.order).padStart(2, '0')}</span>
                <span className="text-[12.5px] text-ink">{a.title}</span>
                <span className="mono text-[9.5px] tracking-[0.1em] text-line-3">{a.id}</span>
                <span className="mono text-[10px] text-accent">{a.format}</span>
                <span className="mono min-w-0 truncate text-[10.5px] text-muted" title={a.path}>
                  {a.path}
                </span>
              </div>
              <div className="mono mt-1 flex flex-wrap gap-x-3 gap-y-1 pl-[26px] text-[10.5px]">
                {(a.keys ?? []).map((kv) => (
                  <span key={kv.key} className="text-muted">
                    {kv.key}
                    <span className="text-line-3"> = </span>
                    <span className={kv.value === '***' ? 'text-line-3' : 'text-ink'}>{kv.value}</span>
                  </span>
                ))}
              </div>
            </div>
          ))}
          <p className="mono border-t border-line px-4 py-2 text-[10px] leading-relaxed text-line-3">
            这些不是安装步：agent 由你自己的渠道装，装配只负责接线（只改点名的键、写前备份、幂等、
            解析失败停手）。key 一律打码，真值只在执行时从 magpie 读。
          </p>
        </Panel>
      ) : null}

      {/* 05 状态明细 */}
      {live && status && !isEmpty ? (
        <Panel
          index="05"
          title="现状"
          unit="STATUS"
          bodyClassName="p-0"
          actions={
            <span className="meta text-[10px]">
              逐组件探测 · daemon 侧缓存 10 秒
            </span>
          }
        >
          {status.components.map((c) => (
            <StatusRow key={c.id} component={c} />
          ))}
          {status.components.length === 0 ? (
            <p className="px-4 py-8 text-center text-[12px] text-faint">daemon 返回的组件列表是空的。</p>
          ) : null}
        </Panel>
      ) : null}

      {/* 06 执行面：这一版不在应用内执行装配（见 applyCommands 的理由）。
          这里只给两条命令 + 一句说明：没有假的「执行中」，没有进度条，
          复制成功也只会说「已复制」（CopyButton 的现有行为）。 */}
      {live && plan && !isEmpty && commands && commands.apply ? (
        <Panel
          index="06"
          title="执行"
          unit="APPLY · CLI"
          actions={<CopyButton value={planAsText(plan)} label="复制计划为纯文本" />}
        >
          <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
            <CopyButton value={commands.apply} label="复制装配命令" />
            <code className="mono min-w-0 flex-1 select-all break-all border border-line bg-ground-2/60 px-2.5 py-1.5 text-[11.5px] text-ink">
              {commands.apply}
            </code>
          </div>
          <p className="mono mt-2 text-[10.5px] leading-relaxed text-line-3">
            想先看会做什么：
            <code className="ml-1 select-all break-all text-muted">{commands.dryRun}</code>
          </p>
          <p className="mt-2.5 text-[12px] leading-relaxed text-muted">{APPLY_HINT}</p>
          <p className="mono mt-2 text-[10px] leading-relaxed text-line-3">
            这一页本身仍然只读：不会 POST、不会装包、不会改配置。应用内一键装配要等一个带进度、可取消、能续跑的任务系统（M8）；在那之前，装配由上面那条命令负责。
          </p>
        </Panel>
      ) : null}

      {live && stack.plan.loading && !plan ? (
        <p className="hatch border border-line px-4 py-8 text-center text-[12px] text-faint">
          正在读配方、排依赖…
        </p>
      ) : null}
    </div>
  )
}

/** 计划表的一行：整行可点，展开后是这一步的验收判据（三种 kind 各一句人话） */
function PlanRow({ step, open, onToggle }: { step: StackStep; open: boolean; onToggle: () => void }) {
  const verify = verifyLines(step.verify)
  return (
    <div className="border-b border-line/60 last:border-0">
      <div
        role="button"
        tabIndex={0}
        aria-expanded={open}
        onClick={onToggle}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault()
            onToggle()
          }
        }}
        className="grid cursor-pointer grid-cols-[34px_minmax(0,1.5fr)_minmax(0,1.2fr)_66px_62px_46px_minmax(0,0.9fr)] items-baseline gap-x-0 px-4 py-2 hover:bg-panel-2/40 focus:outline-none focus-visible:bg-panel-2/60"
      >
        <span className="mono flex items-center gap-1 text-[10.5px] text-line-3">
          <ChevronRight size={10} className={`transition-transform ${open ? 'rotate-90' : ''}`} />
          {String(step.order).padStart(2, '0')}
        </span>
        <span className="min-w-0 pr-2">
          <span className="block truncate text-[12.5px] text-ink" title={step.title}>
            {step.title}
          </span>
          <span className="mono block truncate text-[9.5px] text-line-3">
            {step.componentId}
            <span className={`ml-1.5 ${ROLE_TONE[step.role] ?? 'text-faint'}`}>· {roleLabel(step.role)}</span>
          </span>
        </span>
        <span className="mono min-w-0 truncate pr-2 text-[10.5px] text-muted" title={step.installer}>
          {step.installer || '—'}
        </span>
        <span className="mono text-[10.5px] text-muted tabular-nums">
          {step.ports && step.ports.length ? step.ports.join(', ') : '—'}
        </span>
        <span className="mono text-[10.5px] text-muted tabular-nums">{formatMB(step.sizeMB)}</span>
        <span className={`mono text-[10.5px] ${step.requiresRoot ? 'text-warn' : 'text-line-3'}`}>
          {step.requiresRoot ? '要' : '不要'}
        </span>
        <span className="mono min-w-0 truncate text-[10px] text-faint" title={(step.dependsOn ?? []).join(', ')}>
          {step.dependsOn && step.dependsOn.length ? step.dependsOn.join(', ') : '—'}
        </span>
      </div>

      {open ? (
        <div className="border-t border-line/60 bg-ground-2/60 px-4 py-2.5 pl-[46px]">
          <p className="meta text-[9px] tracking-[0.12em]">运行方式 · SERVICE</p>
          <p className="mt-1 text-[11.5px] leading-relaxed text-ink">
            {serviceLine(step.service) || '配方没写 service 块：装完不会自动跑起来，需要自己起。'}
          </p>
          <p className="meta mt-2.5 text-[9px] tracking-[0.12em]">
            验收判据 · {verify.length ? `${verify.length} 条` : '无'}
          </p>
          {verify.length === 0 ? (
            <p className="mt-1 text-[11.5px] text-faint">配方没写验收判据：装完不算验收过，这一项需要人工确认。</p>
          ) : (
            <ul className="mt-1.5 space-y-1.5">
              {verify.map((v) => (
                <li key={v.text} className="flex flex-wrap items-baseline gap-x-2">
                  <span className="mono shrink-0 border border-line px-1 text-[9px] tracking-[0.1em] text-line-3">
                    {v.kind === 'other' ? '判据' : v.kind}
                  </span>
                  <span className="text-[11.5px] text-ink">{v.text}</span>
                  <span className="text-[11px] text-faint">
                    {v.label} —— {v.how}
                  </span>
                </li>
              ))}
            </ul>
          )}
          {step.notes ? (
            <p className="mt-2 text-[11.5px] leading-relaxed text-muted">
              <span className="mono mr-1.5 text-[9px] tracking-[0.1em] text-line-3">备注</span>
              {step.notes}
            </p>
          ) : null}
        </div>
      ) : null}
    </div>
  )
}

/** 版本号：daemon 有时给「1.4.286」，有时给整行 `restic 0.19.1 compiled with …`（二进制自己报的）。
    只有裸版本号才补 v，整行的原话就原样显示——不裁剪、不改写。 */
function versionLabel(version: string): string {
  const v = version.trim()
  return /^\d+(\.\d+)+/.test(v) ? `v${v}` : v
}

/** 现状的一行：在不在位 + 证据原文 + 每条验收判据的结论 */
function StatusRow({ component: c }: { component: StackComponentStatus }) {
  return (
    <div className="border-b border-line/60 px-4 py-2.5 last:border-0 hover:bg-panel-2/40">
      <div className="flex items-start gap-2.5">
        <span className="mt-[6px] shrink-0">
          <StatusDot
            state={statusDotFor(c)}
            title={c.present ? '在位' : c.role === 'required' ? '缺失（必需）' : '缺失（非必需）'}
          />
        </span>
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-baseline gap-x-2.5 gap-y-1">
            <span className={`text-[12.5px] ${c.present ? 'text-ink' : 'text-muted'}`}>{c.title}</span>
            <span className={`mono text-[9.5px] tracking-[0.1em] ${ROLE_TONE[c.role] ?? 'text-faint'}`}>
              {roleLabel(c.role)}
            </span>
            <span className={`mono text-[9.5px] ${c.present ? 'text-ok' : c.role === 'required' ? 'text-warn' : 'text-line-3'}`}>
              {c.present ? '在位' : '没有'}
            </span>
            {c.version ? (
              <span className="mono text-[9.5px] text-faint" title={c.version}>
                {versionLabel(c.version)}
              </span>
            ) : null}
            <span className="mono ml-auto text-[9.5px] text-line-3">{c.id}</span>
          </div>

          {/* evidence 是 daemon 的原话（包括否定证据与「跳过」说明）：整段原样显示 */}
          {c.evidence.length ? (
            <ul className="mt-1 space-y-0.5">
              {c.evidence.map((e, i) => (
                <li key={`${i}-${e}`} className="mono text-[10.5px] leading-relaxed text-muted">
                  · {e}
                </li>
              ))}
            </ul>
          ) : null}

          {c.verify.length ? (
            <ul className="mt-1.5 space-y-0.5">
              {c.verify.map((v, i) => {
                const outcome = verifyOutcome(v)
                const hint = verifyKindHint(v.kind)
                return (
                  <li key={`${i}-${v.kind}-${v.detail}`} className="flex items-baseline gap-2">
                    <span className="mt-[5px] shrink-0">
                      <StatusDot state={VERIFY_DOT[outcome]} title={hint.label} />
                    </span>
                    <span className={`mono shrink-0 text-[9.5px] tracking-[0.08em] ${VERIFY_TONE[outcome]}`}>
                      {v.kind}
                    </span>
                    <span className="min-w-0 text-[11px] leading-relaxed text-muted">{v.detail}</span>
                  </li>
                )
              })}
            </ul>
          ) : (
            <p className="mt-1 text-[11px] text-faint">配方没写验收判据：在位不等于验收过。</p>
          )}
        </div>
      </div>
    </div>
  )
}

/** 单个请求失败块：daemon 回的 JSON 错误标「daemon 原话」，浏览器/网络层的错误标「原始错误」——
    别把 `Failed to fetch` 说成 daemon 说的话。`what` 说明这是哪一段失败（计划 / 现状）。 */
function FailureBlock({ failure, what }: { failure: StackFailure; what?: string }) {
  // 两种「不是坏了、是该升级或该换档位」的情况用告警色：它们不是网络/服务错误
  const soft = failure.kind === 'old-daemon' || failure.kind === 'unknown-stack'
  const tone = soft ? 'warn' : 'err'
  const tag =
    failure.kind === 'old-daemon'
      ? 'OLD DAEMON'
      : failure.kind === 'unknown-stack'
        ? 'UNKNOWN STACK'
        : failure.kind === 'bad-recipe'
          ? 'BAD RECIPE'
          : failure.kind === 'contract'
            ? 'CONTRACT'
            : 'ERROR'
  return (
    <Degrade
      tone={tone}
      tag={what ? `${tag} · ${what}` : tag}
      title={failure.title}
      hints={[
        ...failure.hints,
        `${failure.fromDaemon ? 'daemon 原话' : '原始错误'}：${failure.message}`,
        ...(failure.detail && !failure.hints.includes(failure.detail) ? [`detail：${failure.detail}`] : []),
      ]}
    />
  )
}
