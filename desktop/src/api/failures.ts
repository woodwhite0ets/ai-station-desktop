import { isTauri } from '../lib/tauri'
import { ApiError } from './client'

/* 连接失败的分类与引导。
   目标：向导/设置里不要只甩一句 "Failed to fetch"，
   而是告诉用户「哪一类问题 + 下一步做什么」。 */

export type FailureKind =
  | 'network' // 连不上：地址/端口/防火墙/没装
  | 'timeout' // 超时：网络慢或被墙/被劫持
  | 'tls' // 证书问题
  | 'mixed-content' // https 页面调 http 接口被浏览器拦
  | 'auth' // 401：需要 token
  | 'forbidden' // 403：daemon 只允许回环
  | 'not-api' // 不是 daemon（静态站/反代没转 /api/路径写错）
  | 'same-origin-in-app' // 安装版没填地址
  | 'server' // 5xx
  | 'unknown'

export type FailureContext = {
  baseUrl: string
  pageProtocol?: string
}

export type Guidance = {
  kind: FailureKind
  title: string
  hints: string[]
  command?: string
}

const BOOTSTRAP_CMD = 'sudo bash scripts/bootstrap.sh --addr 0.0.0.0:7777'

export function classifyFailure(err: unknown): FailureKind {
  // 有状态码就先按状态码判断（daemon 的中文错误文案里不一定带数字）
  if (err instanceof ApiError && err.status > 0) {
    if (err.status === 401) return 'auth'
    if (err.status === 403) return 'forbidden'
    if (err.status === 404) return 'not-api'
    if (err.status >= 500) return 'server'
  }
  const raw = err instanceof Error ? err.message : String(err)
  const msg = raw.toLowerCase()

  if (msg.includes('安装版还没填工作站地址')) return 'same-origin-in-app'
  if (msg.includes('混合内容') || msg.includes('mixed content')) return 'mixed-content'
  if (msg.includes('超时') || msg.includes('timeout') || msg.includes('timed out')) return 'timeout'
  if (
    msg.includes('certificate') ||
    msg.includes('cert') ||
    msg.includes('tls') ||
    msg.includes('ssl') ||
    msg.includes('self-signed') ||
    msg.includes('handshake')
  ) {
    return 'tls'
  }
  if (msg.includes('401') || msg.includes('bearer') || msg.includes('unauthorized')) return 'auth'
  if (msg.includes('403') || msg.includes('forbidden')) return 'forbidden'
  if (msg.includes('没有返回可读的 api 响应')) return 'not-api'
  if (
    msg.includes('404') ||
    msg.includes('不是合法 json') ||
    msg.includes('unexpected token') ||
    msg.includes('json parse') ||
    msg.includes('not found')
  ) {
    return 'not-api'
  }
  if (/^5\d\d/.test(msg) || msg.includes('internal server error') || msg.includes('502') || msg.includes('503')) {
    return 'server'
  }
  // 浏览器 fetch 的网络失败文案各不相同；Tauri 侧是 Rust 的 "error sending request"
  if (
    msg.includes('failed to fetch') ||
    msg.includes('networkerror') ||
    msg.includes('load failed') ||
    msg.includes('err_connection') ||
    msg.includes('connection refused') ||
    msg.includes('econnrefused') ||
    msg.includes('dns') ||
    msg.includes('name or service not known') ||
    msg.includes('sending request') ||
    msg.includes('接失败') ||
    msg.includes('连接')
  ) {
    return 'network'
  }
  return 'unknown'
}

export function guidanceFor(kind: FailureKind, ctx: FailureContext): Guidance {
  const target = ctx.baseUrl || '同源 /api'
  switch (kind) {
    case 'same-origin-in-app':
      return {
        kind,
        title: '安装版必须先填工作站地址',
        hints: [
          '安装版的页面 origin 是 tauri://localhost，没有同源 /api，请求会打到它自己',
          '填 https://你的域名（反代把 /api 转给 daemon），或 http://内网IP:7777',
        ],
      }
    case 'mixed-content':
      return {
        kind,
        title: '浏览器拦下了 http 请求',
        hints: [
          `当前页面是 ${ctx.pageProtocol ?? 'https'}，但接口是 http（${target}）`,
          '两种解法：把该地址改成 https，或在 daemon 前面加反代后用域名',
        ],
      }
    case 'network':
      return {
        kind,
        title: '连不上这台工作站',
        hints: [
          `目标：${target}`,
          '① 端口对不对（默认 7777，不是 80）② daemon 是否在跑：systemctl status ai-stationd',
          '③ 防火墙是否放行：ufw allow from <你的网段> to any port 7777 proto tcp',
          '④ 还没装工作站？在 Linux 上跑下面这条命令（令牌自动生成并只打印一次，复制到上面的 Bearer Token 框）',
          '⑤ 这条命令把 7777 端口开到内网（跨机连必须这样）；那串令牌就是唯一一道门，别贴到公开的地方；只在本机用就去掉 --addr 0.0.0.0:7777',
        ],
        command: BOOTSTRAP_CMD,
      }
    case 'timeout':
      return {
        kind,
        title: '请求超时',
        hints: [
          `目标：${target}`,
          '局域网内超时通常是：IP 不可达、被代理/VPN 劫持（如 Clash TUN 把内网域名或私网 IP 吞进代理）',
          '试试用 IP 直连，或给代理加内网直连规则后再测',
        ],
      }
    case 'tls':
      return {
        kind,
        title: '证书不被信任',
        hints: [
          '自签证书或域名与证书不匹配时浏览器/系统都会拒绝',
          '局域网可用自建 CA 或改用 http（仅内网）；对外请用可信泛域名证书',
        ],
      }
    case 'auth':
      return {
        kind,
        title: '需要 Bearer Token',
        hints: [
          'daemon 配了 token：把 token 填进上面的输入框（存在本机，不下发）',
          'token 在哪：工作站上的 config.json 里 "token" 字段',
        ],
      }
    case 'forbidden':
      return {
        kind,
        title: 'daemon 只允许本机访问',
        hints: [
          '没设 token 时 daemon 拒绝非回环请求（这是刻意的安全默认）',
          '两种解法：在 config.json 里设 token（局域网可用），或走反代让请求从 127.0.0.1 进来',
        ],
      }
    case 'not-api':
      return {
        kind,
        title: '这个地址不是 daemon 的接口',
        hints: [
          `请求 /api/health 没有拿到 JSON（目标：${target}）`,
          '常见原因：填的是前端静态站地址、反代只转了 / 没转 /api、或路径多了/少了 /api',
          '也可能是目标站点没给 CORS 头（浏览器读不到响应，等同于「连上了但不是接口」）',
          '反代要写成：location /api/ { proxy_pass http://127.0.0.1:7777; }',
        ],
      }
    case 'server':
      return {
        kind,
        title: 'daemon 返回 5xx',
        hints: ['看工作站日志：journalctl -u ai-stationd -n 50 --no-pager', '多半是配置问题，修完会自动恢复'],
      }
    default:
      return {
        kind,
        title: '连接失败',
        hints: [`目标：${target}`, '检查地址与端口；工作站上的 daemon 是否在跑'],
      }
  }
}

/** 一站式：错误 → 分类 → 引导（向导与设置页共用）。 */
export function explainFailure(err: unknown, ctx: FailureContext): Guidance {
  const kind = classifyFailure(err)
  // https 页面配 http 地址时，浏览器会在发请求前就拦下；顺手把它归到混合内容
  if (
    kind === 'network' &&
    ctx.pageProtocol === 'https:' &&
    ctx.baseUrl.startsWith('http://') &&
    !isTauri
  ) {
    return guidanceFor('mixed-content', ctx)
  }
  return guidanceFor(kind, ctx)
}
