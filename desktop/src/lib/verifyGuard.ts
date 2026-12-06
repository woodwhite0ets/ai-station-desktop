import type { ActionVerify, DoctorCheck, DoctorResponse, DoctorStatus } from '../api/types'

/* 动作跑完之后，daemon 会顺手把那一项体检重跑一遍并回填结论（契约 §11 的 verify）。
   界面拿这条结论直接改体检行，省掉用户再点一次体检——但 daemon 的体检缓存有 10 秒，
   这期间重新拉体检拿到的是「动之前」的结论，所以 verify 必须能在缓存期内压过它。

   压过是有代价的：verify 是**某一台工作站、某一个动作、某一刻**的事实。
   这层判断写在这里（而不是散在 hook 里），因为它必须能被测试直接钉住：
   把 A 站的绿勾糊到 B 站的体检行上，比「勾翻回黄色」严重得多。 */

/** 动作跑完之后的 verify 记录：绑到「哪台站、哪个动作、什么时候」三样一起才作数 */
export type RecentVerify = {
  /** 动作跑在哪台工作站上（activeStationId 的快照） */
  stationKey: string
  /** 产出这条 verify 的动作 id：不知道从哪来的一律不信 */
  actionId: string
  /** 客户端时钟：动作结束、verify 到手的时刻 */
  at: number
  verify: ActionVerify
}

/** daemon 的体检缓存 10 秒，留一点余量：超过这个窗口的 verify 不再覆盖新结论 */
export const VERIFY_OVERRIDE_MS = 12_000

/** 站点键的统一写法：没选站 = 同源 daemon。与 primeDoctor 里的口径保持一致。 */
export function verifyStationKey(stationId: string | null): string {
  return stationId ?? 'same-origin'
}

/**
 * 这条 verify 能不能套到刚拉回来的那份体检报告上。四样必须同时成立：
 *
 * 1. 记录里带着产出它的动作 id —— 来源不明的一律不套用；
 * 2. 同一台站 —— A 站的结论绝不糊到 B 站的体检行上（换站必须重新探测）；
 * 3. 在 12 秒窗口内（且时钟没有倒拨）—— 过期的旧结论不许压新结论；
 * 4. 报告本身不比 verify 新 —— 真拿到更新的报告时，以报告为准。
 *
 * 第 4 条用 daemon 的 `generatedAt` 与客户端时间比：跨机时钟哪怕有偏差，
 * 偏差的方向也只会让「新报告不被覆盖」，不会让旧 verify 假绿。
 */
export function freshVerify(
  rv: RecentVerify | null,
  ctx: { stationKey: string; reportGeneratedAt?: string; now: number },
): ActionVerify | null {
  if (!rv || !rv.actionId) return null
  if (rv.stationKey !== ctx.stationKey) return null
  const age = ctx.now - rv.at
  if (!(age >= 0 && age < VERIFY_OVERRIDE_MS)) return null
  const generated = ctx.reportGeneratedAt ? Date.parse(ctx.reportGeneratedAt) : NaN
  if (Number.isFinite(generated) && generated > rv.at) return null
  return rv.verify
}

const DOCTOR_STATUSES: DoctorStatus[] = ['ok', 'warn', 'fail', 'skip']

/**
 * 把一条 verify 写进体检报告：那一行换成新结论，四态计数一起重算
 * （否则会出现「行是绿的、计数还是红的」）。
 *
 * 报告里没有这个 checkId、或 status 不是四态之一时返回 null —— 宁可那张勾不动，
 * 也不凭一个 id 在报告里造出一行来。
 */
export function applyVerify(report: DoctorResponse, verify: ActionVerify): DoctorResponse | null {
  const status = DOCTOR_STATUSES.find((s) => s === verify.status)
  if (!status) return null
  if (!report.checks.some((c) => c.id === verify.checkId)) return null
  const checks: DoctorCheck[] = report.checks.map((c) =>
    c.id === verify.checkId ? { ...c, status, detail: verify.detail } : c,
  )
  const count = (s: DoctorStatus) => checks.filter((c) => c.status === s).length
  const ok = count('ok')
  const warn = count('warn')
  const fail = count('fail')
  const skip = count('skip')
  return { ...report, checks, summary: { ok, warn, fail, skip, ready: fail === 0 && warn === 0 } }
}
