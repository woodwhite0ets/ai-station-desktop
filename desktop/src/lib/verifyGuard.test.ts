import test from 'node:test'
import assert from 'node:assert/strict'
import {
  applyVerify,
  freshVerify,
  verifyStationKey,
  VERIFY_OVERRIDE_MS,
  type RecentVerify,
} from './verifyGuard.ts'
import type { DoctorCheck, DoctorResponse, DoctorStatus } from '../api/types.ts'

/* 这组用例钉的是 F1：verify 只能在「同一台站、同一次动作、12 秒内、报告不比它新」时套用。
   最要紧的一条在最前面：动作成功后 12 秒内切站，新站的体检行**不得**出现上一台的绿色。 */

const T0 = Date.UTC(2026, 11, 6, 11, 12, 0)

/** 一份最小可用的体检报告：node 一项按参数给，sources 一项恒 ok */
function report(nodeStatus: DoctorStatus, generatedAt: number): DoctorResponse {
  const checks: DoctorCheck[] = [
    { id: 'node', group: 'deps', title: 'Node.js', status: nodeStatus, detail: 'node 不可用' },
    { id: 'sources', group: 'platform', title: '包源', status: 'ok', detail: '源可用' },
  ]
  const count = (s: DoctorStatus) => checks.filter((c) => c.status === s).length
  return {
    generatedAt: new Date(generatedAt).toISOString(),
    platform: {
      os: 'linux',
      distro: 'arch',
      kernel: '6.12',
      arch: 'x86_64',
      systemd: true,
      container: false,
      wsl: false,
      user: 'woodwhite',
      isRoot: false,
    },
    summary: {
      ok: count('ok'),
      warn: count('warn'),
      fail: count('fail'),
      skip: count('skip'),
      ready: count('fail') === 0 && count('warn') === 0,
    },
    checks,
  }
}

const nodeOkVerify = { checkId: 'node', status: 'ok', detail: 'node 可用：/usr/bin/node' }

/** 动作在 A 站跑完、verify 到手的那一刻记下的记录 */
function recordOnA(overrides: Partial<RecentVerify> = {}): RecentVerify {
  return { stationKey: 'st-A', actionId: 'install.node', at: T0, verify: nodeOkVerify, ...overrides }
}

/** 照 useStation 的写法走一遍：先判新鲜度，再决定要不要改报告 */
function merge(rv: RecentVerify | null, rep: DoctorResponse, stationKey: string, now: number): DoctorResponse {
  const fresh = freshVerify(rv, { stationKey, reportGeneratedAt: rep.generatedAt, now })
  if (!fresh) return rep
  return applyVerify(rep, fresh) ?? rep
}

const statusOf = (rep: DoctorResponse, id: string) => rep.checks.find((c) => c.id === id)?.status

test('动作成功 → 立刻切站：新站不得出现上一台的 verify 绿色', () => {
  const rv = recordOnA()
  // B 站根本没装 node：它的报告说 fail（生成的时刻早于 verify，正是 daemon 缓存期那种情况）
  const onB = report('fail', T0 - 3000)
  const merged = merge(rv, onB, 'st-B', T0 + 1000)

  assert.equal(statusOf(merged, 'node'), 'fail', 'B 站的 node 行必须是 fail，不能是 A 站套上来的 ok')
  assert.equal(merged.checks.find((c) => c.id === 'node')?.detail, 'node 不可用', 'detail 也不能是 A 站的原话')
  assert.equal(merged.summary.fail, 1, '计数按 B 站自己的结论算')
})

test('同一台站、缓存期内：verify 压过 daemon 的旧报告', () => {
  const merged = merge(recordOnA(), report('fail', T0 - 3000), 'st-A', T0 + 1000)
  assert.equal(statusOf(merged, 'node'), 'ok')
  assert.equal(merged.summary.ok, 2)
  assert.equal(merged.summary.fail, 0)
  assert.equal(merged.summary.ready, true, '计数与 ready 一起重算')
})

test('报告比 verify 新：以报告为准，旧 verify 不许压回去', () => {
  // 12 秒内又点了一次「重新体检」，daemon 这次真的重新探测了：node 还是没装
  const merged = merge(recordOnA(), report('fail', T0 + 2000), 'st-A', T0 + 2500)
  assert.equal(statusOf(merged, 'node'), 'fail')
})

test('超出 12 秒窗口：不再套用', () => {
  const rv = recordOnA()
  assert.equal(freshVerify(rv, { stationKey: 'st-A', now: T0 + VERIFY_OVERRIDE_MS }), null)
  assert.equal(freshVerify(rv, { stationKey: 'st-A', now: T0 + VERIFY_OVERRIDE_MS - 1 })?.status, 'ok')
})

test('没有动作 id 的记录一律不信', () => {
  assert.equal(freshVerify(recordOnA({ actionId: '' }), { stationKey: 'st-A', now: T0 + 1 }), null)
  assert.equal(freshVerify(null, { stationKey: 'st-A', now: T0 + 1 }), null)
})

test('时钟倒拨：不当作新鲜', () => {
  assert.equal(freshVerify(recordOnA(), { stationKey: 'st-A', now: T0 - 1 }), null)
})

test('报告的 checkId 不存在或 status 非法：不造行、不改报告', () => {
  const rep = report('fail', T0)
  assert.equal(applyVerify(rep, { checkId: '不存在的项', status: 'ok', detail: 'x' }), null)
  assert.equal(applyVerify(rep, { checkId: 'node', status: 'weird', detail: 'x' }), null)
  assert.equal(statusOf(rep, 'node'), 'fail', '原报告没有被就地改动')
})

test('站点键口径：没选站就是同源 daemon', () => {
  assert.equal(verifyStationKey(null), 'same-origin')
  assert.equal(verifyStationKey('st-A'), 'st-A')
})
