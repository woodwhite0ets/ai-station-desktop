import { FileCode2, GitBranch, ListChecks } from 'lucide-react'
import { PageHead, Panel } from '../components/Panel'

const BASELINE = [
  {
    file: 'AGENTS.md',
    rule: '≤ 40 行，只写入口命令与硬边界',
    why: 'Agent 每次开工都要读，长了等于没读',
  },
  {
    file: 'justfile',
    rule: '必须提供 check / status，按需 up',
    why: '把「怎么验证」写成一条命令，而不是一段说明',
  },
  {
    file: '.gitignore',
    rule: '构建产物、密钥、本地配置一律不入库',
    why: '公开仓库的红线只能靠忽略规则守住',
  },
  {
    file: 'worktree',
    rule: '并行任务各自独立工作树，一个工作树只有一个写手',
    why: '避免两个 Agent 交叉改写同一份文件',
  },
]

export function ProjectsPage() {
  return (
    <div className="space-y-4">
      <PageHead
        index="03"
        kicker="PROJECTS"
        title="项目基线"
        lead="项目不靠口头约定：三件套（AGENTS.md / justfile / 忽略规则）+ 独立工作树，让每个 Agent 都能自己交卷。"
        aside={
          <div className="crop relative border border-line-2 bg-panel/70 px-3.5 py-2.5">
            <p className="meta text-[9.5px]">接入状态</p>
            <p className="mono text-[12px] text-warn">项目接口待接入 · M3</p>
          </div>
        }
      />

      <Panel index="01" title="项目约定（建议基线，不是本机数据）" unit="CONVENTIONS" bodyClassName="p-0">
        <table className="w-full">
          <thead>
            <tr className="border-b border-line">
              <Th className="w-[120px] pl-4">文件</Th>
              <Th>要求</Th>
              <Th className="hidden md:table-cell">理由</Th>
            </tr>
          </thead>
          <tbody>
            {BASELINE.map((row) => (
              <tr key={row.file} className="border-b border-line/60 last:border-0 hover:bg-panel-2/40">
                <td className="py-2.5 pl-4">
                  <span className="mono text-[12px] text-accent">{row.file}</span>
                </td>
                <td className="py-2.5 pr-3 text-[12.5px] text-ink">{row.rule}</td>
                <td className="hidden py-2.5 pr-4 text-[11.5px] text-faint md:table-cell">{row.why}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </Panel>

      <div className="grid grid-cols-1 gap-4 md:grid-cols-3">
        <Card
          icon={<ListChecks size={14} strokeWidth={1.5} />}
          title="确定性验证"
          body="构建、体检、备份全部由脚本 + systemd timer 执行；不把「必须跑」的任务挂在会话里的 LLM 循环上。"
        />
        <Card
          icon={<GitBranch size={14} strokeWidth={1.5} />}
          title="工作树隔离"
          body="每个并行任务一个工作树、一个写手；合并前跑同一套 check，冲突在合并前暴露。"
        />
        <Card
          icon={<FileCode2 size={14} strokeWidth={1.5} />}
          title="契约先行"
          body="接口字段名、端口、目录结构写在契约文档里；实现只能对齐，不能各自发明。"
        />
      </div>

      <p className="meta text-line-3">
        上表是产品约定的**建议基线**，不代表任何真实项目。M3 接入项目接口后，这里会列出本机真实项目与 `just check` 结果；在那之前界面不显示任何编造的项目数据。
      </p>
    </div>
  )
}

function Card({ icon, title, body }: { icon: React.ReactNode; title: string; body: string }) {
  return (
    <div className="crop relative border border-line bg-panel px-4 py-3.5">
      <p className="flex items-center gap-2 font-serif text-[13.5px] font-light text-ink">
        <span className="text-accent">{icon}</span>
        {title}
      </p>
      <p className="mt-1.5 text-[12px] leading-relaxed text-muted">{body}</p>
    </div>
  )
}

function Th({ children, className = '' }: { children?: React.ReactNode; className?: string }) {
  return <th className={`meta px-2 py-2 text-left text-[9.5px] font-normal ${className}`}>{children}</th>
}
