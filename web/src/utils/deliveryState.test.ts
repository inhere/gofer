import { describe, expect, it } from 'vitest'
import { deliveryStateLabel, deliveryStateText, isDeliveryState } from './deliveryState'
import { translate } from '../i18n'

describe('deliveryStateLabel', () => {
  it('renders the five shared values in zh', () => {
    expect(translate('util.deliveryState.queued', undefined, 'zh-CN')).toBe('排队中，未发出')
    expect(deliveryStateLabel('queued')).toBe('排队中，未发出')
    expect(deliveryStateLabel('sent')).toContain('已送达')
    expect(deliveryStateLabel('consumed')).toBe('已送达对方')
    expect(deliveryStateLabel('unknown')).toContain('未知')
    expect(deliveryStateLabel('failed')).toBe('未送达')
  })

  it('renders them in en too', () => {
    expect(translate('util.deliveryState.queued', undefined, 'en-US')).toBe('Queued, not sent yet')
    expect(translate('util.deliveryState.consumed', undefined, 'en-US')).toBe('Delivered to the recipient')
  })

  it('keeps an unknown value instead of blanking it', () => {
    expect(deliveryStateLabel('something-new')).toBe('something-new')
    expect(deliveryStateLabel('')).toBe('')
    expect(deliveryStateLabel(undefined)).toBe('')
  })
})

// HR-03：queued 绝不能读成「已送达对方」。文案层是最容易回归的一处，单独立一条。
describe('queued never reads as delivered to the recipient', () => {
  it('uses different wording for queued and consumed', () => {
    expect(deliveryStateLabel('queued')).not.toBe(deliveryStateLabel('consumed'))
    expect(deliveryStateLabel('sent')).not.toBe(deliveryStateLabel('consumed'))
    expect(deliveryStateLabel('queued')).not.toContain('已送达对方')
    expect(deliveryStateLabel('sent')).not.toContain('已送达对方')
  })
})

describe('deliveryStateText', () => {
  it('appends the channel to a sent state', () => {
    expect(deliveryStateText('sent', { channel: 'tmux' })).toBe(`${deliveryStateLabel('sent')} · tmux`)
  })

  it('names the reason of a failure', () => {
    expect(deliveryStateText('failed', { error: 'no runner' })).toContain('no runner')
    expect(deliveryStateText('failed', {})).toContain('未知原因')
  })

  it('falls back to nothing when the server sent no state (old server)', () => {
    expect(deliveryStateText('', { channel: 'tmux' })).toBe('')
    expect(deliveryStateText(undefined)).toBe('')
  })
})

describe('isDeliveryState', () => {
  it('accepts exactly the five values', () => {
    for (const s of ['queued', 'sent', 'consumed', 'unknown', 'failed']) expect(isDeliveryState(s)).toBe(true)
    for (const s of ['', 'delivered', 'pending', 'QUEUED']) expect(isDeliveryState(s)).toBe(false)
  })
})
