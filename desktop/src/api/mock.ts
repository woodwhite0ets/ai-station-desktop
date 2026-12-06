import type {
  Health,
  LinksFile,
  ManifestFile,
  Overview,
  SelftestResult,
  ServicesResponse,
  WireguardStatus,
} from './types'
// 快捷链接的唯一真源是 config/links.example.json —— 前端不再抄一份，
// 否则界面上的默认链接会和仓库里的配置悄悄分叉。
import linksExample from '../../../config/links.example.json'

/* 离线 Mock 数据 —— 没连上 daemon 也能看到完整界面。
   这里只有「主机指标 + 服务 + 设备 + 自检」的虚构样例（预览用），
   地址/网段一律用 RFC 5737 文档地址，不含任何真实域名或 IP；
   快捷链接不在此处定义，直接引用 config/links.example.json。 */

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
    {
      id: 'model-gateway',
      kind: 'user',
      unit: 'model-gateway',
      active: true,
      probeOk: true,
      ports: [3425],
      desc: '统一模型路由与配额',
      probe: { type: 'http', ok: true, ms: 12, error: '' },
    },
    { id: 'kb-mcp', kind: 'user', unit: 'kb-mcp-http', active: true, probeOk: true, ports: [19095], desc: '共享上下文 / 知识库 MCP' },
    {
      id: 'workbench',
      kind: 'user',
      unit: 'workbench',
      active: true,
      probeOk: true,
      ports: [6768],
      desc: 'Agent 工作台（headless）',
      probe: { type: 'tcp', ok: true, ms: 4, error: '' },
    },
    { id: 'selftest-timer', kind: 'system', unit: 'selftest.timer', active: true, probeOk: true, ports: [], desc: '每日自检定时器' },
    { id: 'restic-timer', kind: 'system', unit: 'restic.timer', active: true, probeOk: true, ports: [], desc: '加密备份定时器' },
    {
      id: 'preview-server',
      kind: 'user',
      unit: 'preview-server',
      active: false,
      probeOk: false,
      ports: [5173],
      desc: '按需项目预览（当前未启动）',
      probe: { type: 'http', ok: false, ms: 2000, error: 'dial tcp 127.0.0.1:5173: connect: connection refused' },
    },
  ],
}

/* 服务清单样例：离线预览 / 后端还没合并时的界面填充。
   它只用于「看界面长什么样」：读出来就是只读，保存按钮一律禁用，绝不伪装成保存成功。
   故意留了两条带 bind 的端口（reverse-proxy / workbench），用来验证保存时 bind 是否原样透传。 */
export const mockManifest: ManifestFile = {
  source: 'mock',
  path: '（离线预览：没有真实清单）',
  readOnly: true,
  services: [
    {
      id: 'model-gateway',
      kind: 'user',
      unit: 'model-gateway',
      ports: [3425],
      desc: '统一模型路由与配额',
      probe: {
        type: 'http',
        url: 'http://127.0.0.1:3425/v1/models',
        hostPort: '',
        expect: { status: 200, bodyContains: '', maxMs: 1500 },
        timeoutMs: 2000,
      },
    },
    {
      id: 'reverse-proxy',
      kind: 'system',
      unit: 'caddy',
      ports: [{ port: 443, bind: 'lan' }],
      desc: '反向代理 / 泛域名 HTTPS',
      probe: {
        type: 'http',
        url: 'http://127.0.0.1:2019/config/',
        hostPort: '',
        expect: { status: 200, bodyContains: '', maxMs: 800 },
        timeoutMs: 1500,
      },
    },
    {
      id: 'workbench',
      kind: 'user',
      unit: 'workbench',
      ports: [{ port: 6768, bind: 'local' }],
      desc: 'Agent 工作台（headless）',
      probe: {
        type: 'tcp',
        url: '',
        hostPort: '127.0.0.1:6768',
        expect: { status: 0, bodyContains: '', maxMs: 0 },
        timeoutMs: 2000,
      },
    },
    {
      id: 'restic-timer',
      kind: 'system',
      unit: 'restic.timer',
      ports: [],
      desc: '加密备份定时器（每日 03:20）',
      probe: null,
    },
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

export const mockLinks: LinksFile = linksExample as LinksFile
