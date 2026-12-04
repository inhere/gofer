// 统一送达口径（设计 2026-12-04-handoff-reliability-design.md §R2）。服务端在读取层把各通道
// 自己的状态词映射成 queued / sent / consumed / unknown / failed 后放在 delivery_state 上；这里
// 只做展示：文案走 i18n（util.deliveryState.*），未知值原样返回（新值不会变成空白）。
//
// 铁律：「已送达对方」只用于 consumed。sent 只证明传输层收下了，不代表对方开始处理（HR-03）。
import type { DeliveryState } from '../api/types'
import { t, te } from '../i18n'

const DELIVERY_STATES: readonly DeliveryState[] = ['queued', 'sent', 'consumed', 'unknown', 'failed']

export function isDeliveryState(value: string | undefined | null): value is DeliveryState {
  return !!value && (DELIVERY_STATES as readonly string[]).includes(value)
}

/** 五值口径的显示名；空值返回空串，认不出的值原样返回。 */
export function deliveryStateLabel(state: string | undefined | null): string {
  const value = (state ?? '').trim()
  if (!value) return ''
  const key = `util.deliveryState.${value}`
  return te(key) ? t(key) : value
}

/**
 * 一条消息气泡上的送达文字：有统一口径就按它显示（附带通道 / 原因），没有就交回各通道自己的
 * 状态文案（老 server）。
 */
export function deliveryStateText(
  state: string | undefined | null,
  detail: { channel?: string; error?: string } = {},
): string {
  if (!isDeliveryState(state)) return ''
  const suffix = state === 'failed' ? detail.error || t('util.deliveryState.unknownReason') : detail.channel || ''
  const label = deliveryStateLabel(state)
  if (!suffix) return label
  return state === 'failed' ? t('util.deliveryState.withReason', { label, reason: suffix }) : `${label} · ${suffix}`
}
