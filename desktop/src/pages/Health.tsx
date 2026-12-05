import { CheckCircle2, CircleDashed, XCircle } from 'lucide-react'
import type { SelftestResult } from '../api/types'
import { PageHead, Panel } from '../components/Panel'
import { formatRanAt } from '../lib/format'

const BACKUP_RX = /备份|恢复|restic|drill/i

export function HealthPage({
  selftest,
  onRun,
  running,
}: {
  selftest: SelftestResult
  onRun: () => void
  running: boolean
}) {
  const total = selftest.cases.length
  const isBackup = (name: string) => BACKUP_RX.test(name)
  const backupCases = selftest.cases.filter((c) => isBackup(c.name))
  const generalCases = selftest.cases.filter((c) => !isBackup(c.name))

  return (
    <div className="space-y-4">
      <PageHead
        index="04"
        kicker="SELFTEST"
        title="自检与备份"
        lead="自检不是探端口，而是把「这条链路真的能用」写成断言；失败必须点名到具体用例。"
        aside={
          <div className="crop relative flex items-center gap-6 border border-line-2 bg-panel/70 px-3.5 py-2.5">
            <KV k="通过" v={String(selftest.passed)} tone="text-ok" />
            <KV k="失败" v={String(selftest.failed)} tone={selftest.failed ? 'text-err' : 'text-faint'} />
            <KV k="跳过" v={String(selftest.skipped)} tone="text-faint" />
            <button
              onClick={onRun}
              disabled={running}
              className="cut border border-line-2 px-2.5 py-1 text-[12px] text-muted transition-colors hover:border-line-3 hover:text-ink disabled:opacity-50"
            >
              {running ? '执行中…' : '立即自检'}
            </button>
          </div>
        }
      />

      {selftest.available === false && selftest.reason ? (
        <p className="border border-err/40 bg-err-dim px-3.5 py-2.5 text-[12px] text-err">
          <span className="mono mr-2 text-[10.5px] tracking-[0.12em]">ERROR</span>
          {selftest.reason}
        </p>
      ) : null}

      <div className="grid grid-cols-1 gap-4 xl:grid-cols-[1.35fr_1fr]">
        <Panel
          index="01"
          title="巡检用例"
          unit="CASES"
          actions={<span className="meta">最近 {formatRanAt(selftest.ranAt)}</span>}
          bodyClassName="p-0"
        >
          <div className="max-h-[420px] overflow-y-auto">
            {generalCases.map((c) => (
              <div
                key={c.name}
                className="flex gap-2.5 border-b border-line/60 px-4 py-2.5 last:border-0 hover:bg-panel-2/40"
              >
                <span className="mt-0.5 shrink-0">
                  {c.detail.startsWith('跳过') ? (
                    <CircleDashed size={13} className="text-line-3" strokeWidth={1.6} />
                  ) : c.ok ? (
                    <CheckCircle2 size={13} className="text-ok" strokeWidth={1.6} />
                  ) : (
                    <XCircle size={13} className="text-err" strokeWidth={1.6} />
                  )}
                </span>
                <div className="min-w-0">
                  <p className="text-[12.5px] text-ink">{c.name}</p>
                  <p className="mono mt-0.5 break-words text-[10.5px] leading-relaxed text-faint">
                    {c.detail}
                  </p>
                </div>
              </div>
            ))}
            {total === 0 ? (
              <p className="hatch px-4 py-10 text-center text-[12px] text-faint">
                还没有自检结果 —— 点右上「立即自检」，或检查 daemon 的 SELFTEST_BIN
              </p>
            ) : null}
          </div>
        </Panel>

        <Panel index="02" title="备份与恢复" unit="BACKUP" bodyClassName="py-3">
          {backupCases.length === 0 ? (
            <div className="flex flex-col items-center gap-2 py-8 text-center">
              <CircleDashed size={18} className="text-line-3" strokeWidth={1.4} />
              <p className="text-[12px] text-faint">
                本次自检没有备份相关用例
                <br />
                <span className="mono text-[10.5px] text-line-3">
                  在自检脚本里加一条「备份产物新鲜 / 恢复演练」即可自动出现在这里
                </span>
              </p>
            </div>
          ) : (
            <ul className="space-y-2">
              {backupCases.map((c) => (
                <li key={c.name} className="border border-line bg-panel-2/40 px-3 py-2">
                  <div className="flex items-baseline justify-between gap-2">
                    <span className="text-[12.5px] text-ink">{c.name}</span>
                    <span className={`mono text-[10.5px] ${c.ok ? 'text-ok' : 'text-err'}`}>
                      {c.ok ? 'PASS' : 'FAIL'}
                    </span>
                  </div>
                  <p className="mono mt-1 text-[10.5px] leading-relaxed text-faint">{c.detail}</p>
                </li>
              ))}
            </ul>
          )}
          <p className="meta mt-4 border-t border-line pt-3 leading-relaxed">
            3-2-1 口径：每日增备 + 每周归档 + 异地加密副本，每周做一次恢复演练，演练失败等同备份失败。
          </p>
        </Panel>
      </div>
    </div>
  )
}

function KV({ k, v, tone }: { k: string; v: string; tone: string }) {
  return (
    <div>
      <p className="meta text-[9.5px]">{k}</p>
      <p className={`mono text-[13px] ${tone}`}>{v}</p>
    </div>
  )
}
