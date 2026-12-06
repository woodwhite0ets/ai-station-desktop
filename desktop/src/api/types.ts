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
