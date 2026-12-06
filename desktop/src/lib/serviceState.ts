import type { ServiceItem } from '../api/types'
import type { DotState } from '../components/StatusDot'

/* 「没有 unit 的东西不参与单元健康判定」。
   daemon 对 kind=cmd 恒回 active:false（命令探针本来就没有 systemd 单元），
   拿 active 当故障会永远显示红点 —— 口径错了，不是故障。
   规则：
   - 有探针 → 只看 probe.ok（通过=绿，未通过=告警色，hover 出 probe.error）
   - 没探针 → 中性灰，既不算健康也不算故障
   - 有单元的条目（system/user/docker）保持原语义：active && probeOk
   这里只做展示层解释，不改 ServiceItem.active / probeOk 的语义。 */

export const hasNoUnit = (item: ServiceItem): boolean => item.kind === 'cmd'

export type ItemHealth = {
  state: DotState
  /** 状态点的 hover 文案 */
  title: string
  /** 详情抽屉里的一句话状态 */
  label: string
  /** 是否参与「单元健康」统计（cmd 不参与） */
  countsAsUnit: boolean
}

export function itemHealth(item: ServiceItem): ItemHealth {
  const probe = item.probe
  const probeText = probe ? `${probe.type} 探针${probe.ok ? '通过' : '未通过'}` : '未配置探针'
  const probeDetail = probe
    ? probe.ok
      ? `${probe.type} 探针通过 · ${probe.ms}ms`
      : probe.error || `${probe.type} 探针未通过`
    : '未配置探针'

  if (hasNoUnit(item)) {
    if (probe)
      return {
        state: probe.ok ? 'ok' : 'warn',
        title: `该条目没有 systemd 单元，状态由探针决定：${probeDetail}`,
        label: `无 systemd 单元 · ${probeText}${probe.ok ? ` ${probe.ms}ms` : ''}`,
        countsAsUnit: false,
      }
    return {
      state: 'skip',
      title: '无单元，未配置探针（既不算健康也不算故障）',
      label: '无 systemd 单元 · 未配置探针',
      countsAsUnit: false,
    }
  }

  return {
    state: item.active && item.probeOk ? 'ok' : item.active ? 'warn' : 'fail',
    title: item.active
      ? `systemd 单元运行中 · 探活${item.probeOk ? '通过' : '未通过'}`
      : 'systemd 单元未运行',
    label: `${item.active ? '单元运行中' : '单元未运行'} · 探活${item.probeOk ? '通过' : '未通过'}`,
    countsAsUnit: true,
  }
}

/** 矩阵「单元」列：cmd 没有单元，显示实际内容（命令本身，或探针类型） */
export function unitColumnText(item: ServiceItem): { text: string; title: string } {
  if (!hasNoUnit(item)) return { text: item.kind, title: item.kind }
  if (item.unit) return { text: item.unit, title: `命令：${item.unit}` }
  if (item.probe) return { text: `${item.probe.type} 探针`, title: '无 systemd 单元，状态由探针决定' }
  return { text: '无单元', title: '无 systemd 单元' }
}
