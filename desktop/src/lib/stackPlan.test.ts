import test from 'node:test'
import assert from 'node:assert/strict'
import {
  APPLY_HINT,
  agentConfigLine,
  applyCommands,
  classifyStack404,
  formatMB,
  planAsText,
  serviceLine,
  planTotalMB,
  roleLabel,
  stackHeadline,
  statusDotFor,
  verifyKindFromLine,
  verifyKindHint,
  verifyLines,
  verifyOutcome,
} from './stackPlan.ts'
import type {
  StackComponentStatus,
  StackPlanResponse,
  StackStep,
  StackSummary,
} from '../api/types.ts'

/* 这几条钉的是装配页的三句关键人话：摘要条、验收判据的解释、复制出去的纯文本。
   它们都是纯函数，所以能在 node --test 里直接断言——页面里只负责显示。 */

function component(over: Partial<StackComponentStatus>): StackComponentStatus {
  return {
    id: 'orca',
    title: 'Orca 工作台（host）',
    role: 'required',
    kind: 'user',
    present: false,
    evidence: [],
    verify: [],
    ...over,
  }
}

function summary(over: Partial<StackSummary>): StackSummary {
  return { present: 0, missing: 0, requiredMissing: 0, ...over }
}

function step(over: Partial<StackStep>): StackStep {
  return {
    order: 1,
    componentId: 'ai-stationd',
    title: '本控制面（ai-stationd）',
    role: 'required',
    kind: 'system',
    installer: 'release 二进制 woodwhite0ets/ai-station-desktop ← ai-stationd-linux-{arch}',
    dependsOn: [],
    ports: [7777],
    sizeMB: 7,
    requiresRoot: true,
    verify: ['tcp 127.0.0.1:7777 可连'],
    notes: '',
    ...over,
  }
}

test('必需要素都在位：摘要条是肯定句，不给缺失清单', () => {
  const got = stackHeadline(summary({ present: 3, missing: 4, requiredMissing: 0 }), [
    component({ id: 'ai-stationd', present: true }),
    component({ id: 'orca', present: true }),
    component({ id: 'ollama', role: 'recommended', present: false }),
  ])
  assert.equal(got.tone, 'ok')
  assert.equal(got.text, '必需组件都在位')
  assert.deepEqual(got.missingRequired, [])
})

test('缺必需组件：数量以 daemon 的 requiredMissing 为准，id 按组件顺序列出', () => {
  const got = stackHeadline(summary({ present: 0, missing: 7, requiredMissing: 2 }), [
    component({ id: 'ai-stationd', present: false }),
    component({ id: 'orca', present: false }),
    component({ id: 'ollama', role: 'recommended', present: false }),
  ])
  assert.equal(got.tone, 'warn')
  assert.equal(got.text, '还缺 2 个必需组件：ai-stationd、orca')
  assert.deepEqual(got.missingRequired, ['ai-stationd', 'orca'])
})

test('daemon 计数大于列得出的 id 时：句子只少列名字，绝不改数字', () => {
  const got = stackHeadline(summary({ present: 0, missing: 3, requiredMissing: 3 }), [
    component({ id: 'ai-stationd', present: false }),
  ])
  assert.equal(got.tone, 'warn')
  assert.equal(got.text, '还缺 3 个必需组件：ai-stationd')
})

test('状态点语义：在位正常色；缺失的必需项告警色；缺失的可选项中性灰', () => {
  assert.equal(statusDotFor(component({ present: true, role: 'optional' })), 'ok')
  assert.equal(statusDotFor(component({ present: false, role: 'required' })), 'warn')
  assert.equal(statusDotFor(component({ present: false, role: 'optional' })), 'skip')
  assert.equal(statusDotFor(component({ present: false, role: 'recommended' })), 'skip')
  assert.equal(statusDotFor(component({ present: false, role: 'dependency' })), 'skip')
})

test('四种验收判据各有一句人话，不认识的 kind 如实说', () => {
  for (const kind of ['tcp', 'http', 'command', 'path']) {
    const hint = verifyKindHint(kind)
    assert.ok(hint.label.length > 0 && hint.how.length > 0, `${kind} 缺说明`)
  }
  assert.match(verifyKindHint('tcp').label, /端口/)
  assert.match(verifyKindHint('http').label, /接口/)
  assert.match(verifyKindHint('command').label, /命令/)
  assert.match(verifyKindHint('path').label, /目录/)
  assert.match(verifyKindHint('telepathy').label, /不认识/)
})

test('计划里的判据行按前缀认出类型，认不出就标 other（不硬套成三种之一）', () => {
  assert.equal(verifyKindFromLine('tcp 127.0.0.1:7777 可连'), 'tcp')
  assert.equal(verifyKindFromLine('http GET http://127.0.0.1:7777/api/health → 200'), 'http')
  assert.equal(verifyKindFromLine('命令 restic version 退出码 0'), 'command')
  assert.equal(verifyKindFromLine('目录 ~/ai-workstation/kb 存在且可读'), 'path')
  assert.equal(verifyKindFromLine('随便一句'), 'other')
})

test('verifyLines 带上类型与人话，顺序不变', () => {
  const lines = verifyLines([
    'tcp 127.0.0.1:6333 可连',
    'http GET http://127.0.0.1:6333/healthz → 200',
    '命令 restic version 退出码 0',
  ])
  assert.deepEqual(
    lines.map((l) => l.kind),
    ['tcp', 'http', 'command'],
  )
  assert.equal(lines[0].text, 'tcp 127.0.0.1:6333 可连')
})

test('验收结论：ok / 没过 / 跳过（detail 写「跳过」的不算失败）', () => {
  assert.equal(verifyOutcome({ kind: 'tcp', ok: true, detail: 'tcp 127.0.0.1:7777 可连' }), 'ok')
  assert.equal(verifyOutcome({ kind: 'tcp', ok: false, detail: 'tcp 127.0.0.1:7777 连不上：connection refused' }), 'fail')
  assert.equal(verifyOutcome({ kind: 'http', ok: false, detail: '跳过：没有注入 http 探针' }), 'skip')
})

test('体积：0 = 配方没填，显示「—」而不是「0 MB」', () => {
  assert.equal(formatMB(0), '—')
  assert.equal(formatMB(7), '7 MB')
  assert.equal(formatMB(1536), '1.5 GB')
  assert.equal(planTotalMB([step({ sizeMB: 7 }), step({ sizeMB: 300 }), step({ sizeMB: 0 })]), 307)
})

test('角色标签覆盖四种角色', () => {
  assert.equal(roleLabel('required'), '必需')
  assert.equal(roleLabel('recommended'), '建议')
  assert.equal(roleLabel('optional'), '可选')
  assert.equal(roleLabel('dependency'), '依赖带入')
})

test('复制出去的纯文本：有步骤、有验收、且明说尚未安装（应用内不执行，只给命令）', () => {
  const plan: StackPlanResponse = {
    generator: { name: 'ai-stationd', version: '0.6.4', schemaVersion: 1 },
    availableStacks: [
      { id: 'orca', title: '以 Orca 为工作台（默认档）', desc: '常开 Linux 上跑 Orca host', isDefault: true },
    ],
    stack: { id: 'orca', title: '以 Orca 为工作台（默认档）', desc: '常开 Linux 上跑 Orca host', components: [] },
    steps: [
      step({}),
      step({
        order: 2,
        componentId: 'restic',
        title: '加密备份（restic）',
        role: 'optional',
        installer: '发行版包 apt:restic pacman:restic',
        ports: [],
        sizeMB: 30,
        requiresRoot: false,
        verify: ['命令 restic version 退出码 0'],
        notes: '备份仓库自己挑位置',
      }),
    ],
    agents: [
      {
        order: 1,
        id: 'claude',
        title: 'Claude Code',
        path: '~/.claude/settings.json',
        format: 'json-merge',
        keys: [
          { key: 'env.ANTHROPIC_AUTH_TOKEN', value: '***' },
          { key: 'env.ANTHROPIC_BASE_URL', value: '{{gateway.baseUrl}}' },
        ],
      },
    ],
  }
  const text = planAsText(plan)

  assert.match(text, /以 Orca 为工作台（默认档）（orca）/)
  assert.match(text, /共 2 步/)
  assert.match(text, /37 MB/)
  assert.match(text, /1\. 本控制面（ai-stationd）｜必需/)
  assert.match(text, /安装：release 二进制/)
  assert.match(text, /端口：7777 ｜ 体积：7 MB ｜ 需要 root/)
  assert.match(text, /2\. 加密备份（restic）｜可选/)
  assert.match(text, /端口：— ｜ 体积：30 MB ｜ 不需要 root/)
  assert.match(text, /· 命令 restic version 退出码 0/)
  assert.match(text, /备注：备份仓库自己挑位置/)
  // 配置区块：是配置不是安装步，且 key 只能以打码形态出现
  assert.match(text, /配置（把本机已装的 agent 接到网关，共 1 份；这是配置，不是安装步）/)
  assert.match(text, /env\.ANTHROPIC_AUTH_TOKEN = \*\*\*/)
  assert.doesNotMatch(text, /sk-|Bearer /)
  // 关键一句：不能让人以为复制出去的是「已经装过」的记录
  assert.match(text, /尚未安装：这份导出是只读的/)
  // 真装配的那条命令与 06 面板同源：档位必须是这份计划里的 orca
  assert.match(text, /真装配在这台工作站上跑：ai-stationd stack apply --stack orca\n/)
  assert.match(text, /想先看会做什么：ai-stationd stack apply --stack orca --dry-run/)
  assert.doesNotMatch(text, /还没实现/)
})

test('空计划也给出可读文本，不吐半截清单', () => {
  const text = planAsText({
    generator: { name: 'ai-stationd', version: 'dev', schemaVersion: 1 },
    availableStacks: [{ id: 'minimal', title: '最小可用', desc: '', isDefault: true }],
    stack: { id: 'minimal', title: '最小可用', desc: '', components: [] },
    steps: [],
    agents: [],
  })
  assert.match(text, /共 0 步/)
  assert.match(text, /这个档位没有任何步骤/)
  assert.match(text, /尚未安装/)
})

test('装配命令：档位跟着这一屏生效的计划走，dry-run 是同一条命令加一个 flag', () => {
  const cmd = applyCommands('orca')
  assert.equal(cmd.apply, 'ai-stationd stack apply --stack orca')
  assert.equal(cmd.dryRun, 'ai-stationd stack apply --stack orca --dry-run')
  // 换档位就换整条命令（不是拼「默认 orca」）
  assert.equal(applyCommands('minimal').apply, 'ai-stationd stack apply --stack minimal')
  // 没有档位 id 时宁可不给命令：`--stack` 后面缺参数的半截命令比空着更坏
  assert.deepEqual(applyCommands(''), { apply: '', dryRun: '' })
  assert.deepEqual(applyCommands('   '), { apply: '', dryRun: '' })
})

test('装配命令只承诺 CLI 会做的事：不带 --yes、不带 sudo、不说已完成', () => {
  const cmd = applyCommands('orca')
  // 这一版给的是「你自己在终端里跑」的命令：不加 --yes（tty 下会先打印计划再确认），
  // 也不教人用 sudo（sudo 会把 HOME 变成 /root，全装给 root 账号）
  assert.doesNotMatch(cmd.apply, /--yes|sudo/)
  assert.doesNotMatch(cmd.dryRun, /--yes|sudo/)
  // 命令就是命令，不夹带任何「已完成」的说法
  assert.doesNotMatch(cmd.apply, /完成|已装|已装配/)
})

test('执行区那句说明：说清在哪跑、做什么、不需要 sudo，且不说「已完成」', () => {
  assert.match(APPLY_HINT, /在这台工作站上执行/)
  assert.match(APPLY_HINT, /不需要 sudo/)
  assert.match(APPLY_HINT, /下载 orca 与 magpie/)
  assert.match(APPLY_HINT, /user 级服务/)
  assert.match(APPLY_HINT, /接到网关/)
  // 应用内什么都没执行：这句说明不许出现任何「已经装好」的说法
  assert.doesNotMatch(APPLY_HINT, /已完成|已装配|已装好|正在装/)
  // 中文句子不许被 JSX 换行拼出多余空格（这条钉的是文案本身，页面直接整段渲染）
  assert.doesNotMatch(APPLY_HINT, /\s{2,}/)
})

test('两种 404 分开认：旧 daemon / 未知档位（空档位是 200，不走这条）', () => {
  // 旧 daemon：ServeMux 回纯文本，前端只拿到 HTTP 404，解析不出 daemon 的原文
  assert.equal(classifyStack404('HTTP 404'), 'old-daemon')
  assert.equal(classifyStack404('404 page not found'), 'old-daemon')
  // 未知档位：daemon 说了「没有这个档位」
  assert.equal(classifyStack404('没有这个档位：mine'), 'unknown-stack')
  assert.equal(classifyStack404('没有这个档位：orca'), 'unknown-stack')
})

test('运行方式一行：unit / exec / args / env 键名，值不出现', () => {
  const line = serviceLine({
    manager: 'systemd-user',
    unit: 'orca-serve.service',
    exec: '~/.local/bin/orca-ide',
    args: ['serve', '--port', '6768'],
    envKeys: ['PATH'],
    enable: true,
  })
  assert.match(line, /systemd-user orca-serve\.service/)
  assert.match(line, /~\/\.local\/bin\/orca-ide serve --port 6768/)
  assert.match(line, /env: PATH（值打码）/)
  assert.match(line, /enable --now/)
  assert.equal(serviceLine(undefined), '')
  assert.match(
    serviceLine({ manager: 'none', unit: '', exec: '', args: [], envKeys: [], enable: false }),
    /不需要服务管理器/,
  )
  assert.match(
    serviceLine({
      manager: 'systemd-user',
      unit: 'magpie.service',
      exec: '~/.local/bin/magpie',
      args: ['serve'],
      envKeys: ['PATH'],
      enable: false,
    }),
    /只写 unit 不 enable/,
  )
})

test('agent 配置一行：写哪个文件、按哪种方式合并、哪些键（值已打码）', () => {
  const line = agentConfigLine({
    order: 1,
    id: 'codex',
    title: 'Codex CLI',
    path: '~/.codex/config.toml',
    format: 'toml-merge',
    keys: [{ key: 'openai_base_url', value: '{{gateway.baseUrl}}/backend-api/codex' }],
  })
  assert.match(line, /~\/\.codex\/config\.toml（toml-merge）/)
  assert.match(line, /openai_base_url = \{\{gateway\.baseUrl\}\}\/backend-api\/codex/)
})
