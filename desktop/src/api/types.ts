/* 与 docs/API-CONTRACT.md 一一对应的类型定义。字段名不得改动。 */

export type Health = {
  ok: boolean
  version: string
  hostname: string
  uptimeSec: number
}

export type Overview = {
  hostname: string
  uptimeSec: number
  cpu: { model: string; cores: number; load1: number; usagePct: number }
  memory: { totalBytes: number; usedBytes: number; usedPct: number }
  disks: { mount: string; totalBytes: number; usedBytes: number; usedPct: number }[]
  summary: {
    servicesTotal: number
    servicesHealthy: number
    selftestPassed: number
    selftestTotal: number
  }
}

/** 服务清单里的探针运行结果（`/api/services` 条目上的 `probe`，可缺省） */
export type ServiceProbe = {
  type: string
  ok: boolean
  ms: number
  error: string
}

export type ServiceItem = {
  id: string
  kind: string
  unit: string
  active: boolean
  probeOk: boolean
  ports: number[]
  desc: string
  /** inventory = 用户清单；discovered = 本机自动发现（契约 §6.1） */
  source?: 'inventory' | 'discovered'
  /** 配了探针才有：概览矩阵用它显示绿点与耗时 */
  probe?: ServiceProbe
}

/** 契约 §7：可选能力缺失时 200 + available:false + reason，绝不 5xx */
export type ServicesResponse = { items: ServiceItem[]; available?: boolean; reason?: string }

export type ServiceLogs = { id: string; lines: string[]; available?: boolean; reason?: string }

/** AI 工具就绪情况（daemon 与 Tauri 本地扫描返回同一结构） */
export type ToolInfo = {
  id: string
  name: string
  category: 'agent' | 'runtime' | 'localmodel' | 'dev'
  installed: boolean
  version?: string
  path?: string
  note?: string
  hint?: string
}

export type ToolsResponse = { items: ToolInfo[]; available?: boolean; reason?: string }

export type WireguardPeer = {
  name: string
  allowedIp: string
  endpoint: string
  latestHandshakeSec: number
  rxBytes: number
  txBytes: number
  online: boolean
}

export type WireguardStatus = {
  interface: string
  listenPort: number
  peers: WireguardPeer[]
  available?: boolean
  reason?: string
}

export type SelftestCase = { name: string; ok: boolean; detail: string }

export type SelftestResult = {
  ranAt: string
  passed: number
  failed: number
  skipped: number
  cases: SelftestCase[]
  available?: boolean
  reason?: string
}

export type LinkItem = {
  id: string
  name: string
  url: string
  icon?: string
  desc?: string
  healthUrl?: string
  shortcut?: string
}

export type LinkGroup = { id: string; title: string; items: LinkItem[] }

export type LinksFile = { groups: LinkGroup[] }

/* ---------- 体检（GET /api/doctor，契约 §10） ----------
   只读：daemon 不执行 fix.command，那份命令只是给用户复制的文本。 */

/** 单条检查的结论。skip = 本机没有这个前提（detail 必须解释），不算缺口 */
export type DoctorStatus = 'ok' | 'warn' | 'fail' | 'skip'

/** 检查分组：前端按这三组显示，组内顺序沿用 daemon 给的顺序（契约固定 15 条顺序） */
export type DoctorGroup = 'platform' | 'deps' | 'config'

/** 怎么补。summary 有 fix 就一定有；command 缺省 = 没有一条命令能代劳，不要渲染空代码框 */
export type DoctorFix = {
  summary: string
  command?: string
}

export type DoctorCheck = {
  id: string
  group: DoctorGroup
  title: string
  status: DoctorStatus
  /** daemon 写给人看的原话，界面必须原样显示（skip 项靠它说明为什么不适用） */
  detail: string
  /** 给程序用的细分结论（可选）。目前只有 `sudo-rule` 给：
      installed（已装且与当前生成一致）/ wider（比需要的更宽）/ stale（内容不一致或没生效）/
      missing（没装或生成不出来）。动作目录据此决定「需要 root 的动作」能不能亮。 */
  code?: string
  fix?: DoctorFix
}

/** 四态计数；ready = fail 与 warn 都为 0 */
export type DoctorSummary = {
  ok: number
  warn: number
  fail: number
  skip: number
  ready: boolean
}

/** 本机平台画像；探测不到的字段留空字符串或 false，不编造 */
export type DoctorPlatform = {
  os: string
  distro: string
  kernel: string
  arch: string
  systemd: boolean
  container: boolean
  wsl: boolean
  user: string
  isRoot: boolean
}

export type DoctorResponse = {
  generatedAt: string
  platform: DoctorPlatform
  summary: DoctorSummary
  checks: DoctorCheck[]
}

/* ---------- 受控执行动作（GET /api/actions & POST /api/actions/{id}/run，契约 §11） ----------
   字段名逐字对齐契约，界面不自创字段，也不在前端重算「能不能跑」：
   available / blockedReason 全部由 daemon 按 §11 的四条推导给出，前端只负责显示。 */

/** 提权状态（只有 needsRoot 的动作带 privilege）。四种取值就是契约 §11 的全部可能 */
export type ActionPrivilegeMode =
  /** daemon 本身以 root 运行 */
  | 'root'
  /** 装了提权规则且与当前生成一致，走 sudo -n */
  | 'installed'
  /** 这台机器的用户本来就能免密跑更多东西；最小规则不带来额外限制 */
  | 'wider'
  /** 没有可用规则：只能给出命令 */
  | 'missing'

export type ActionPrivilege = { mode: ActionPrivilegeMode; detail: string }

/** 动作目录里的一项。注意：契约没有给 argv——命令全部编译进 daemon 二进制，界面无法预览或传参 */
export type StationAction = {
  id: string
  title: string
  summary: string
  group: 'deps' | 'config'
  needsRoot: boolean
  undoable: boolean
  requiresRestart: boolean
  /** v1 恒为 []，契约保留给后续版本；界面不依赖它非空 */
  dependsOn: string[]
  /** 动作跑完自动复检的那条检查（必须是 §10 的 check id） */
  verifyCheckId: string
  available: boolean
  /** available=false 时的人话原因，直接显示，不塞 tooltip */
  blockedReason: string
  privilege?: ActionPrivilege
}

/** 正在跑的动作；非 null 时目录里所有按钮都要禁用 */
export type ActionRunning = { id: string; startedAt: string }

export type ActionsResponse = { running: ActionRunning | null; actions: StationAction[] }

/** 一步的执行事实。argv 为空数组 = 这一步不是子进程，而是 daemon 自己做的文件操作 */
export type ActionStepResult = {
  title: string
  argv: string[]
  exitCode: number
  durationMs: number
  /** 尾部最多 8 KiB（daemon 上限），truncated 标记被截断 */
  output: string
  truncated: boolean
}

/** 执行后自动重跑的体检结论：界面据此直接刷新那一行，不用用户再点体检 */
export type ActionVerify = { checkId: string; status: string; detail: string }

/** enable.privileged 的产物：只生成、不写盘、不安装 */
export type PreparedSudoRule = {
  path: string
  mode: string
  content: string
  sha256: string
  /** 单行 printf | sudo tee，需要用户自己以管理员权限执行 */
  installCommand: string
  /** sudo rm -f …，删掉即收回授权 */
  revertCommand: string
  /** 解析不到可信路径、没能进规则的动作及原因 */
  omitted: string[]
}

/** POST /api/actions/{id}/run 的响应。失败也是 200 + ok:false */
export type ActionRunResult = {
  id: string
  ok: boolean
  skipped: boolean
  skipReason?: string
  startedAt: string
  finishedAt: string
  steps: ActionStepResult[]
  verify?: ActionVerify
  error?: string
  /** set.token 成功时一次性返回的明文 token；只显示这一次 */
  secret?: string
  /** enable.privileged 成功时出现 */
  prepared?: PreparedSudoRule
}

/* ---------- 服务清单（GET/PUT /api/manifest） ----------
   字段名与 daemon 契约逐字对齐；这里既是最新读到的清单，也是 PUT 的入参形状。 */

/** http/tcp 探针的判定条件 */
export type ProbeExpect = {
  /** 期望的 HTTP 状态码（tcp 探针用不到，写 0） */
  status: number
  /** 响应体必须包含的片段，空串 = 不检查 */
  bodyContains: string
  /** 超过这个耗时算失败，0 = 不限制 */
  maxMs: number
}

/** 单条服务的探针参数。`type` 只有 http / tcp（契约明确不接受 cmd）。 */
export type ProbeSpec = {
  type: 'http' | 'tcp'
  /** type=http 时必填 */
  url: string
  /** type=tcp 时必填，形如 127.0.0.1:7777 */
  hostPort: string
  expect: ProbeExpect
  timeoutMs: number
}

export type ManifestService = {
  id: string
  /** system / user / docker / cmd（下拉里的四个值，后端校验） */
  kind: string
  unit: string
  /** 一行一个端口：元素可以是 443，也可以是 { port: 443, bind: 'lan' } */
  ports: ManifestPort[]
  /** 显示名 / 一句话描述，可为空（空时界面显示 id） */
  desc: string
  /** null = 不配探针（契约未定义 type="none"，这里用 null 表示「无」） */
  probe: ProbeSpec | null
}

/** 清单里的端口。bind ∈ lan / local / public，可省略；v1 不在界面里编辑，只原样透传。 */
export type ManifestPort = number | { port: number; bind?: string }

export type ManifestFile = {
  /** 清单来源，后端给什么就显示什么（如 file） */
  source: string
  /** 磁盘上的清单路径，只读展示 */
  path: string
  /** true = 当前清单不可写（daemon 侧决定） */
  readOnly: boolean
  services: ManifestService[]
}

/** PUT /api/manifest 成功后的回执 */
export type ManifestSaveResult = {
  ok: boolean
  path: string
  count: number
  backup: string
}

/* ---------- 装配（GET /api/stack & /api/stack/status，契约 §13） ----------
   字段名逐字对齐契约 §13，界面不自创字段。语义与安全边界见 docs/STACK-CONTRACT.md。
   这一版只读：界面不调 POST，也不执行任何安装（apply 是 M6）。 */

/** 谁生成的这份数据、按哪版配方契约；schemaVersion 不认就别渲染（不猜、不降级） */
export type StackGenerator = { name: string; version: string; schemaVersion: number }

/** 可选档位的一行（契约 §13 `GET /api/stack` 的 `availableStacks[]`）。
    它只回答「有哪些档位、哪个是默认」；组件规模看同一响应的 `steps`。 */
export type AvailableStack = {
  id: string
  title: string
  desc: string
  /** 恰有一个 true：契约的默认档（当前 orca） */
  isDefault: boolean
}

/** required / recommended / optional 来自档位文件；dependency = 档位没写、被 dependsOn 补进来的 */
export type StackRole = 'required' | 'recommended' | 'optional' | 'dependency'

/** 装完之后怎么常驻（契约 §13 `service`）。envKeys 只有键名：值一律不出现在 HTTP 响应里 */
export type StackService = {
  /** systemd-user | systemd-system | none */
  manager: string
  /** 已规范化成带 .service 的名字 */
  unit: string
  exec: string
  args: string[]
  /** 只有键名（PATH / MAGPIE_WEB_KEY 之类）；值打码，执行时才用真值 */
  envKeys: string[]
  /** true = enable --now；false = 只写 unit 不启动 */
  enable: boolean
}

/** 一份 agent 配置里要设的一个键。value 已打码：含 key 的显示 *** */
export type StackAgentKey = { key: string; value: string }

/** 「把已装的 agent 接到网关」的一条配置（契约 §13 `agents`）。它是配置，不是安装步 */
export type StackAgentConfig = {
  order: number
  id: string
  title: string
  path: string
  /** json-merge | toml-merge | yaml-merge | env-append */
  format: string
  keys: StackAgentKey[]
  notes?: string
}

/** 计划里的一步（拓扑序）。installer / verify 是压成一行的说明文本，不是可执行字符串 */
export type StackStep = {
  order: number
  /** 配方 id（契约里唯一改名的字段：避免和步骤序号混淆） */
  componentId: string
  title: string
  role: StackRole
  kind: string
  installer: string
  dependsOn: string[]
  ports: number[]
  sizeMB: number
  requiresRoot: boolean
  /** 只有配方写了 service 块才有（当前 orca / magpie 一定有） */
  service?: StackService
  verify: string[]
  notes: string
}

/** 档位里写明的一行组件 */
export type StackViewComponent = { id: string; title: string; role: StackRole }

export type StackView = { id: string; title: string; desc: string; components: StackViewComponent[] }

export type StackPlanResponse = {
  generator: StackGenerator
  /** 档位选择器就吃这一段：与计划同一次请求，省一次往返 */
  availableStacks: AvailableStack[]
  /** 本次请求实际生效的档位（`stack` 参数缺省时就是默认档） */
  stack: StackView
  steps: StackStep[]
  /** 配置区块：怎么把本机已装的 agent 接到网关（与 steps 并列，不是安装步） */
  agents: StackAgentConfig[]
}

/** 状态里的档位引用：只要 id 与标题 */
export type StackRef = { id: string; title: string }

/** 一条验收判据的实际结论。ok 与 present 是两件事：在位不等于验收过 */
export type StackVerifyResult = {
  /** tcp | http | command */
  kind: string
  ok: boolean
  /** daemon 写给人看的原话：说得清差在哪（连不上 / 状态码不对 / 退出码不是期望值） */
  detail: string
}

export type StackComponentStatus = {
  id: string
  title: string
  role: StackRole
  kind: string
  /** 只认「装过」的证据（二进制在 PATH / unit active / 容器 running），端口有应答只作 evidence */
  present: boolean
  version?: string
  evidence: string[]
  verify: StackVerifyResult[]
}

/** requiredMissing 就是 CLI `stack status` 退出码 1 的判据，界面不另立一套 */
export type StackSummary = { present: number; missing: number; requiredMissing: number }

export type StackStatusResponse = {
  generator: StackGenerator
  stack: StackRef
  components: StackComponentStatus[]
  summary: StackSummary
}
