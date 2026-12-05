import type {
  Health,
  LinksFile,
  Overview,
  SelftestResult,
  ServicesResponse,
  WireguardStatus,
} from './types'

/* 离线 Mock 数据 —— 没连上 daemon 也能看到完整界面。
   数字全部是虚构样例，不要当成真实主机指标。 */

const now = () => Date.now()
const STARTED = now() - 1000 * 60 * 60 * 51 + 1000 * 60 * 13

export const mockHealth: Health = {
  ok: true,
  version: '0.1.0',
  hostname: 'workstation',
  uptimeSec: Math.round((now() - STARTED) / 1000),
}

export const mockOverview: Overview = {
  hostname: 'workstation',
  uptimeSec: mockHealth.uptimeSec,
  cpu: { model: 'AMD Ryzen 9 7945HX', cores: 16, load1: 0.42, usagePct: 12.4 },
  memory: {
    totalBytes: 64 * 1024 ** 3,
    usedBytes: Math.round(64 * 1024 ** 3 * 0.38),
    usedPct: 38,
  },
  disks: [
    { mount: '/', totalBytes: 512 * 1024 ** 3, usedBytes: Math.round(512 * 1024 ** 3 * 0.41), usedPct: 41 },
    { mount: '/data', totalBytes: 2048 * 1024 ** 3, usedBytes: Math.round(2048 * 1024 ** 3 * 0.12), usedPct: 12 },
  ],
  summary: { servicesTotal: 8, servicesHealthy: 7, selftestPassed: 11, selftestTotal: 12 },
}

export const mockServices: ServicesResponse = {
  items: [
    { id: 'wireguard', kind: 'system', unit: 'wg-quick@wg0', active: true, probeOk: true, ports: [], desc: '私有网络入口（单 UDP 端口）' },
    { id: 'caddy', kind: 'system', unit: 'caddy', active: true, probeOk: true, ports: [443], desc: '泛域名 HTTPS 反代（DNS-01）' },
    { id: 'model-gateway', kind: 'user', unit: 'model-gateway', active: true, probeOk: true, ports: [3425], desc: '统一模型路由与配额' },
    { id: 'kb-mcp', kind: 'user', unit: 'kb-mcp-http', active: true, probeOk: true, ports: [19095], desc: '共享上下文 / 知识库 MCP' },
    { id: 'workbench', kind: 'user', unit: 'workbench', active: true, probeOk: true, ports: [6768], desc: 'Agent 工作台（headless）' },
    { id: 'selftest-timer', kind: 'system', unit: 'selftest.timer', active: true, probeOk: true, ports: [], desc: '每日自检定时器' },
    { id: 'restic-timer', kind: 'system', unit: 'restic.timer', active: true, probeOk: true, ports: [], desc: '加密备份定时器' },
    { id: 'preview-server', kind: 'user', unit: 'preview-server', active: false, probeOk: false, ports: [5173], desc: '按需项目预览（当前未启动）' },
  ],
}

export const mockWireguard: WireguardStatus = {
  interface: 'wg0',
  listenPort: 51820,
  peers: [
    { name: 'ipad', allowedIp: '10.0.0.2/32', endpoint: '198.51.100.24:51820', latestHandshakeSec: 96, rxBytes: 8_412_160, txBytes: 41_226_240, online: true },
    { name: 'laptop', allowedIp: '10.0.0.3/32', endpoint: '198.51.100.77:51820', latestHandshakeSec: 1840, rxBytes: 2_097_152, txBytes: 9_437_184, online: false },
  ],
}

export const mockSelftest: SelftestResult = {
  ranAt: new Date(Date.now() - 1000 * 60 * 42).toISOString(),
  passed: 11,
  failed: 1,
  skipped: 0,
  cases: [
    { name: '私有网络入口在线', ok: true, detail: 'wg0 握手正常，1 台在线' },
    { name: '泛域名证书有效', ok: true, detail: '剩余 61 天，自动续期已排期' },
    { name: '模型网关可达', ok: true, detail: 'health 200，延迟 12ms' },
    { name: '知识库真能查到', ok: true, detail: 'find 命中 3 条' },
    { name: '工作台进程存活', ok: true, detail: '端口 6768 可连' },
    { name: '定时自检 enabled', ok: true, detail: '下一次 03:20' },
    { name: '备份产物新鲜', ok: true, detail: '最近一次 6 小时前' },
    { name: '恢复演练通过', ok: true, detail: 'restic-drill 校验一致' },
    { name: '入站端口收敛', ok: true, detail: '仅 1 个 UDP 端口对外' },
    { name: '磁盘水位安全', ok: true, detail: '/ 41%，/data 12%' },
    { name: '告警出口可用', ok: true, detail: '推送通道 2/2 可达' },
    { name: '预览服务探活', ok: false, detail: '端口 5173 未监听（按需启动）' },
  ],
}

export const mockLinks: LinksFile = {
  groups: [
    {
      id: 'workstation',
      title: '工作站核心',
      items: [
        { id: 'workbench', name: 'Agent 工作台', url: 'https://workbench.home.example.com', icon: 'terminal', desc: '多 Agent 编排与项目管理', healthUrl: 'https://workbench.home.example.com/health', shortcut: 'Ctrl+1' },
        { id: 'gateway', name: '模型网关', url: 'https://gateway.home.example.com', icon: 'cpu', desc: '模型路由、配额与费用面板', healthUrl: 'https://gateway.home.example.com/', shortcut: 'Ctrl+2' },
        { id: 'hwmon', name: '硬件监控', url: 'https://hwmon.home.example.com', icon: 'activity', desc: 'CPU / 内存 / GPU 温度与负载', healthUrl: 'https://hwmon.home.example.com/', shortcut: 'Ctrl+3' },
        { id: 'preview', name: '开发预览', url: 'https://preview.home.example.com', icon: 'globe', desc: '当前项目按需前端预览', shortcut: 'Ctrl+4' },
      ],
    },
    {
      id: 'external',
      title: '常用外部站点',
      items: [
        { id: 'github', name: 'GitHub', url: 'https://github.com', icon: 'git-branch', desc: '代码仓库与 Actions' },
        { id: 'dns', name: '云 DNS 控制台', url: 'https://console.cloud.tencent.com/cns', icon: 'shield', desc: '域名解析管理' },
      ],
    },
  ],
}
