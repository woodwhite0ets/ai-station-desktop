import type {
  StackAgentConfig,
  StackComponentStatus,
  StackPlanResponse,
  StackService,
  StackStep,
  StackSummary,
  StackVerifyResult,
} from '../api/types'

/* 装配页要那几句「人话」都在这里，不在页面里就地拼字符串：
   摘要条、验收判据的解释、复制出去的纯文本清单。
   理由和 verifyGuard 一样——这些话必须能被 node --test 直接钉住，
   否则同样的文案会在页面、测试和导出文本里长成三个版本。 */

/** 四种验收判据各一句人话（契约 §2.4：命令返回 0 不算完成，验收过了才算） */
export const VERIFY_KINDS: Record<string, { label: string; how: string }> = {
  tcp: { label: '端口能连上', how: '对 127.0.0.1 建一条 TCP 连接；连不上就是没过' },
  http: { label: '接口真答话', how: '状态码要对，响应体还要含关键片段——挡住 404 页或别人的服务冒充' },
  command: { label: '命令跑得通', how: '跑配方里写死的 argv（不走 shell），退出码要符合期望' },
  path: { label: '目录还在', how: '目录存在且可读——markdown 知识库没有端口，判据只能是目录本身' },
}

/** 判据类型的说明；不认识的 kind 如实说「不认识」，不硬套成三种之一 */
export function verifyKindHint(kind: string): { label: string; how: string } {
  return VERIFY_KINDS[kind] ?? { label: `不认识的判据：${kind}`, how: 'daemon 与界面版本不一致时会出现' }
}

/** 计划里的 verify 是压好的一行文本（`tcp …` / `http …` / `命令 …` / `目录 …`），据此认出判据类型 */
export function verifyKindFromLine(line: string): string {
  const s = line.trim()
  if (s.startsWith('tcp ')) return 'tcp'
  if (s.startsWith('http ')) return 'http'
  if (s.startsWith('命令 ')) return 'command'
  if (s.startsWith('目录 ')) return 'path'
  return 'other'
}

/** 角色标签。dependency = 档位没写、被 dependsOn 补进来的组件 */
export function roleLabel(role: string): string {
  switch (role) {
    case 'required':
      return '必需'
    case 'recommended':
      return '建议'
    case 'optional':
      return '可选'
    case 'dependency':
      return '依赖带入'
    default:
      return role
  }
}

/**
 * 「运行方式」一行：装完怎么常驻。env 只给键名——值一律不出现在这里
 * （真机 magpie 的 unit 带 MAGPIE_WEB_KEY，界面与复制文本都不该带它）。
 */
export function serviceLine(service: StackService | undefined): string {
  if (!service) return ''
  if (service.manager === 'none') return '不需要服务管理器（容器自带 restart 策略，或这本身不是服务）'
  const parts = [`${service.manager} ${service.unit}`]
  if (service.exec) {
    const args = service.args?.length ? ` ${service.args.join(' ')}` : ''
    parts.push(`← ${service.exec}${args}`)
  }
  if (service.envKeys?.length) parts.push(`env: ${service.envKeys.join('、')}（值打码）`)
  parts.push(service.enable ? 'enable --now' : '只写 unit 不 enable')
  return parts.join(' · ')
}

/** 一份 agent 配置压成一行：写到哪个文件、按哪种方式合并 */
export function agentConfigLine(agent: StackAgentConfig): string {
  const keys = (agent.keys ?? []).map((kv) => `${kv.key} = ${kv.value}`).join('、')
  return `${agent.path}（${agent.format}）${keys ? `：${keys}` : ''}`
}

/** 计划里一步的验收到行：带判据类型的一句人话（展开那一行时显示） */
export type VerifyLine = { text: string; kind: string; label: string; how: string }

export function verifyLines(lines: string[]): VerifyLine[] {
  return (lines ?? []).map((text) => {
    const kind = verifyKindFromLine(text)
    const hint = verifyKindHint(kind)
    return { text, kind, label: hint.label, how: hint.how }
  })
}

/**
 * `GET /api/stack` 的 404 有两种，界面必须分开说（契约 §13 的状态码表）：
 *
 * - `old-daemon`：旧 daemon 压根没有这个端点。Go 的 ServeMux 回的是纯文本
 *   `404 page not found`，前端解析不出 JSON，拿到的 message 只有 `HTTP 404`——
 *   所以「message 里没有『没有这个档位』」就是端点不存在。
 * - `unknown-stack`：仅仅是不认识这个 id（配方目录在列表与点击之间被改过），
 *   daemon 的 message 是「没有这个档位：<id>」、`detail` 列着别的可用档位。
 *
 * 「一个档位都没有」不是 404：那是合法但为空的状态，daemon 回 200 + `availableStacks: []`
 * （契约 §13），界面按空档位渲染，不在这条判断里。
 *
 * 这个判断写成纯函数是为了能被测试钉住：两种 404 混成一句，用户就不知道该升级还是该换档位。
 */
export type Stack404Kind = 'old-daemon' | 'unknown-stack'

export function classifyStack404(message: string): Stack404Kind {
  return /没有这个档位/.test(message) ? 'unknown-stack' : 'old-daemon'
}

export type StackHeadline = {
  /** ok = 必需组件都在位；warn = 还缺必需组件（这个档位还不能用） */
  tone: 'ok' | 'warn'
  /** 摘要条那句人话 */
  text: string
  /** 缺失的必需组件 id，按计划顺序；tone=ok 时为空 */
  missingRequired: string[]
}

/**
 * 摘要条：`summary` + 一句人话。
 *
 * 判定只看 daemon 给的 `summary.requiredMissing`（它就是 CLI 退出码 1 的判据，界面不另立一套）；
 * 缺的那几个 id 从 `components` 里按顺序挑出来展示——数量仍以 daemon 的计数为准，
 * 万一两边对不上（daemon 计数 > 列得出的 id），句子只少列名字，绝不改数字。
 */
export function stackHeadline(summary: StackSummary, components: StackComponentStatus[]): StackHeadline {
  const missingRequired = (components ?? [])
    .filter((c) => !c.present && c.role === 'required')
    .map((c) => c.id)

  if (summary.requiredMissing <= 0) {
    return { tone: 'ok', text: '必需组件都在位', missingRequired: [] }
  }
  const shown = missingRequired.slice(0, 8)
  const list = shown.length > 0 ? `：${shown.join('、')}${missingRequired.length > shown.length ? ' 等' : ''}` : ''
  return {
    tone: 'warn',
    text: `还缺 ${summary.requiredMissing} 个必需组件${list}`,
    missingRequired,
  }
}

/** 体积：0 = 配方没填（不是「零字节」），如实显示「—」 */
export function formatMB(mb: number): string {
  if (!Number.isFinite(mb) || mb <= 0) return '—'
  if (mb < 1024) return `${Math.round(mb)} MB`
  return `${(mb / 1024).toFixed(1)} GB`
}

/** 计划的总代价：各步 sizeMB 之和（只算二进制，不含模型权重与数据） */
export function planTotalMB(steps: StackStep[]): number {
  return (steps ?? []).reduce((sum, s) => sum + (Number.isFinite(s.sizeMB) && s.sizeMB > 0 ? s.sizeMB : 0), 0)
}

/** 状态点语义：present → 正常色；缺失但必需 → 告警色；缺失且非必需 → 中性灰 */
export function statusDotFor(c: StackComponentStatus): 'ok' | 'warn' | 'skip' {
  if (c.present) return 'ok'
  return c.role === 'required' ? 'warn' : 'skip'
}

/** 验收结论一句话：ok / 没过 / 跳过（detail 里写着「跳过：…」时不算失败） */
export function verifyOutcome(v: StackVerifyResult): 'ok' | 'fail' | 'skip' {
  if (v.ok) return 'ok'
  return v.detail.trim().startsWith('跳过') ? 'skip' : 'fail'
}

/**
 * 装配命令：这一版不在应用内执行，页面上给的是两条能在工作站上直接粘贴的命令。
 *
 * 为什么是命令而不是按钮（M7 的决定，写进 PR 描述）：应用内跑 apply 需要一个带进度、
 * 可取消、能续跑的任务系统（下载 178 MB 的 orca 要几分钟，一次性 POST 必然超时、
 * 也看不到进度）。仓促做出来就是在最危险的代码路径上留一条没测过的分支。
 *
 * 档位 id 一律取自当前生效的 `GET /api/stack` 响应（`plan.stack.id`），前端不拼默认值：
 * 界面显示的必须是这一屏正在预览的那个档位。没有 id 时返回空串，页面据此不渲染命令块
 * （宁可空着，也不给一条 `--stack` 后面缺参数的假命令）。
 */
export type ApplyCommands = {
  /** 完整命令：在这一屏选中的档位上真装配 */
  apply: string
  /** 同一条命令加 --dry-run：只打印每一步会做什么 */
  dryRun: string
}

export function applyCommands(stackId: string): ApplyCommands {
  const id = (stackId ?? '').trim()
  if (!id) return { apply: '', dryRun: '' }
  const base = `ai-stationd stack apply --stack ${id}`
  return { apply: base, dryRun: `${base} --dry-run` }
}

/** 06 面板那句说明：命令在哪里跑、会做什么、要不要 sudo。
 *  写成常量是为了能钉住口径（不许出现「已装配完成」这类没发生的话），
 *  也避开 JSX 换行把中文句子断开成多余的空格。*/
export const APPLY_HINT =
  '这条命令要在这台工作站上执行（不是 Windows 这边）。装配会下载 orca 与 magpie、建知识库目录、把它们配成 user 级服务，并把本机已装的 agent 接到网关上。不需要 sudo。'

/**
 * 把计划渲染成可粘贴的纯文本清单（「复制计划为纯文本」）。
 *
 * 文本里必须写明「尚未安装」，并且给出真装配的那条命令（与 06 面板同一份
 * `applyCommands`，免得两处文案长成两个版本）。
 *
 * 不能让人以为复制出去的是一份已经执行过的记录。
 */
export function planAsText(plan: StackPlanResponse): string {
  const steps = plan.steps ?? []
  const head = `${plan.stack.title || plan.stack.id}（${plan.stack.id}）`
  const out: string[] = [
    `AI Station 装配计划 · ${head}`,
    ...(plan.stack.desc ? [`${plan.stack.desc}`] : []),
    `导出：ai-stationd ${plan.generator.version} 的 GET /api/stack（只读，未执行任何安装）`,
    `共 ${steps.length} 步 · 体积合计 ${formatMB(planTotalMB(steps))}（只算二进制，不含模型权重与数据）`,
    '',
  ]

  for (const s of steps) {
    out.push(`${s.order}. ${s.title}｜${roleLabel(s.role)}`)
    out.push(`   安装：${s.installer || '—'}`)
    out.push(
      `   端口：${s.ports && s.ports.length ? s.ports.join(', ') : '—'} ｜ 体积：${formatMB(s.sizeMB)} ｜ ${
        s.requiresRoot ? '需要 root' : '不需要 root'
      }`,
    )
    out.push(`   依赖：${s.dependsOn && s.dependsOn.length ? s.dependsOn.join(', ') : '—'}`)
    const service = serviceLine(s.service)
    if (service) out.push(`   运行：${service}`)
    if (s.verify && s.verify.length) {
      out.push('   验收：')
      for (const v of s.verify) out.push(`     · ${v}`)
    }
    if (s.notes) out.push(`   备注：${s.notes}`)
    out.push('')
  }

  const agents = plan.agents ?? []
  if (agents.length) {
    out.push(`配置（把本机已装的 agent 接到网关，共 ${agents.length} 份；这是配置，不是安装步）`)
    for (const a of agents) out.push(`  ${a.order}. ${a.title}（${a.id}）  ${agentConfigLine(a)}`)
    out.push('')
  }

  if (steps.length === 0) out.push('（这个档位没有任何步骤）', '')
  out.push('尚未安装：这份导出是只读的，没有执行任何一步。')
  const cmd = applyCommands(plan.stack.id)
  if (cmd.apply) {
    out.push(`真装配在这台工作站上跑：${cmd.apply}`)
    out.push(`想先看会做什么：${cmd.dryRun}`)
  }
  return out.join('\n')
}
