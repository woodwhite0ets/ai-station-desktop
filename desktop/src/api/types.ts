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
