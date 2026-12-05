import type { WireguardStatus } from '../api/types'
import { PageHead, Panel } from '../components/Panel'
import { StatusDot } from '../components/StatusDot'
import { formatAgo, formatBytes } from '../lib/format'

export function NetworkPage({ wireguard }: { wireguard: WireguardStatus }) {
  const online = wireguard.peers.filter((p) => p.online).length

  return (
    <div className="space-y-4">
      <PageHead
        index="02"
        kicker="NETWORK"
        title="私有网络与设备"
        lead="路由器只转发一个 UDP 端口；设备按需握手回连内网，公网不暴露任何 Web 入口。"
        aside={
          <div className="crop relative flex items-center gap-6 border border-line-2 bg-panel/70 px-3.5 py-2.5">
            <KV k="接口" v={wireguard.interface || '—'} />
            <KV k="监听" v={wireguard.listenPort ? String(wireguard.listenPort) : '—'} />
            <KV k="在线" v={`${online}/${wireguard.peers.length}`} />
          </div>
        }
      />

      {wireguard.available === false && wireguard.reason ? (
        <p className="border border-warn/40 bg-warn-dim px-3.5 py-2.5 text-[12px] text-warn">
          <span className="mono mr-2 text-[10.5px] tracking-[0.12em]">降级</span>
          {wireguard.reason}
          <span className="ml-2 text-faint">
            （daemon 需要 root 或 CAP_NET_ADMIN 才能读 wg 状态；其余接口不受影响）
          </span>
        </p>
      ) : null}

      <Panel
        index="01"
        title="已配对设备"
        unit="PEERS"
        actions={<span className="meta">握手窗口 180 秒</span>}
        bodyClassName="p-0"
      >
        <table className="w-full">
          <thead>
            <tr className="border-b border-line">
              <Th className="w-8 pl-4" />
              <Th>设备</Th>
              <Th>内网地址</Th>
              <Th className="hidden md:table-cell">端点</Th>
              <Th className="text-right">最近握手</Th>
              <Th className="hidden text-right sm:table-cell">收 / 发</Th>
            </tr>
          </thead>
          <tbody>
            {wireguard.peers.map((peer) => (
              <tr key={peer.name + peer.allowedIp} className="border-b border-line/60 last:border-0 hover:bg-panel-2/50">
                <td className="py-2.5 pl-4">
                  <StatusDot state={peer.online ? 'ok' : 'skip'} pulse={peer.online} />
                </td>
                <td className="py-2.5">
                  <span className="mono text-[12px] text-ink">{peer.name}</span>
                </td>
                <td className="py-2.5">
                  <span className="mono text-[11.5px] text-muted">{peer.allowedIp}</span>
                </td>
                <td className="hidden py-2.5 md:table-cell">
                  <span className="mono text-[11px] text-faint">{peer.endpoint || '—'}</span>
                </td>
                <td className="py-2.5 text-right">
                  <span className={`mono text-[11px] ${peer.online ? 'text-ok' : 'text-faint'}`}>
                    {formatAgo(peer.latestHandshakeSec)}
                  </span>
                </td>
                <td className="hidden py-2.5 pr-4 text-right sm:table-cell">
                  <span className="mono text-[11px] text-muted">
                    {formatBytes(peer.rxBytes)} / {formatBytes(peer.txBytes)}
                  </span>
                </td>
              </tr>
            ))}
            {wireguard.peers.length === 0 ? (
              <tr>
                <td colSpan={6} className="hatch px-4 py-10 text-center text-[12px] text-faint">
                  {wireguard.available === false && wireguard.reason ? '读不到设备列表（见上方降级提示）' : '还没有已配对的设备'}
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </Panel>

      <Panel index="02" title="零暴露口径" unit="RULES">
        <ul className="grid gap-3 sm:grid-cols-2">
          {[
            ['入站端口', '只开 1 个 UDP（WireGuard），不映射 80 / 443 / 22'],
            ['HTTPS', 'DNS-01 签发泛域名证书，不依赖公网 80 端口验证'],
            ['域名分流', '私有后台走 *.home，公开站点走公网域名，互不混用'],
            ['密钥边界', 'daemon 只读 wg 状态，接口永不返回私钥字段'],
          ].map(([k, v]) => (
            <li key={k} className="border border-line bg-panel-2/40 px-3 py-2.5">
              <p className="mono text-[11px] tracking-[0.08em] text-accent">{k}</p>
              <p className="mt-1 text-[12px] leading-relaxed text-muted">{v}</p>
            </li>
          ))}
        </ul>
      </Panel>
    </div>
  )
}

function KV({ k, v }: { k: string; v: string }) {
  return (
    <div>
      <p className="meta text-[9.5px]">{k}</p>
      <p className="mono text-[12px] text-ink">{v}</p>
    </div>
  )
}

function Th({ children, className = '' }: { children?: React.ReactNode; className?: string }) {
  return <th className={`meta px-2 py-2 text-left text-[9.5px] font-normal ${className}`}>{children}</th>
}
