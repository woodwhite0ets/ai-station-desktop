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
}

export type ServicesResponse = { items: ServiceItem[]; error?: string }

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
  error?: string
}

export type SelftestCase = { name: string; ok: boolean; detail: string }

export type SelftestResult = {
  ranAt: string
  passed: number
  failed: number
  skipped: number
  cases: SelftestCase[]
  error?: string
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
