import { beforeEach, describe, expect, it, vi } from 'vitest'
import { completeWelfareRequest, pendingWelfarePayload, welfareBudget, welfareRequestID, formatWelfareAmount } from '../welfare'
import { isUserMenuHidden, userMenuOptions } from '../userMenuVisibility'
describe('welfare fixed point and request retries', () => {
  beforeEach(() => { sessionStorage.clear(); vi.restoreAllMocks(); completeWelfareRequest('fixture') })
  it('previews exact budget with the same limits as the server', () => {
    expect(welfareBudget('0.00000009', 3)).toBe('0.00000027')
    expect(formatWelfareAmount(0.00000009)).toBe('0.00000009')
    expect(formatWelfareAmount(2)).toBe('2.00')
    expect(welfareBudget('100', 10000)).toBe('1000000.00000000')
    for (const [amount, count] of [['1e2', 1], ['0', 10], ['1.000000001', 1], ['1000000', 2], ['1', 10001], ['1', 1.5]] as const) expect(welfareBudget(amount, count)).toBeNull()
  })
  it('reuses an uncertain write ID and creates a new one only on parameter changes or success', () => {
    const first = welfareRequestID('fixture', { count: 10 })
    expect(welfareRequestID('fixture', { count: 10 })).toBe(first)
    expect(pendingWelfarePayload('fixture')).toEqual({ count: 10 })
    const changed = welfareRequestID('fixture', { count: 20 })
    expect(changed).not.toBe(first)
    completeWelfareRequest('fixture')
    expect(pendingWelfarePayload('fixture')).toBeNull()
    expect(welfareRequestID('fixture', { count: 20 })).not.toBe(changed)
  })
})
describe('user-only menu IDs', () => {
  it('preserves defaults and never hides operational admin navigation', () => {
    expect(isUserMenuHidden('/lottery')).toBe(false)
    expect(isUserMenuHidden('/lottery', ['lottery'])).toBe(true)
    expect(isUserMenuHidden('/feedback', ['feedback'])).toBe(true)
    expect(isUserMenuHidden('/admin/lottery', ['lottery'])).toBe(false)
    expect(isUserMenuHidden('/admin/welfare', ['welfare'])).toBe(false)
    expect(isUserMenuHidden('/profile', ['profile'])).toBe(false)
    expect(new Set(userMenuOptions.map(item => item.id)).size).toBe(userMenuOptions.length)
    expect(isUserMenuHidden('/custom/recharge', ['custom:recharge'])).toBe(true)
    expect(isUserMenuHidden('/custom/recharge', ['recharge'])).toBe(false)
  })
})
