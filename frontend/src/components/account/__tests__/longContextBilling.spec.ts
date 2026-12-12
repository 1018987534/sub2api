import { describe, expect, it } from 'vitest'

import { allSelectedGroupsEnableLongContextPricing, readAccountStatsLongContextExempt } from '../longContextBilling'

const group = (id: number, enabled: boolean) => ({
  id,
  long_context_pricing_enabled: enabled,
}) as any

describe('allSelectedGroupsEnableLongContextPricing', () => {
  it('hides the account override when every selected group enables tier pricing', () => {
    expect(allSelectedGroupsEnableLongContextPricing(
      [1, 2],
      [group(1, true), group(2, true)]
    )).toBe(true)
  })

  it('keeps the account override when any selected group disables tier pricing', () => {
    expect(allSelectedGroupsEnableLongContextPricing(
      [1, 2],
      [group(1, true), group(2, false)]
    )).toBe(false)
  })

  it('keeps the account override when selection is empty or group data is incomplete', () => {
    expect(allSelectedGroupsEnableLongContextPricing([], [group(1, true)])).toBe(false)
    expect(allSelectedGroupsEnableLongContextPricing([1, 2], [group(1, true)])).toBe(false)
  })
})

describe('readAccountStatsLongContextExempt', () => {
  it('is off by default and uses the positive statistics-only option', () => {
    expect(readAccountStatsLongContextExempt(undefined, 'apikey')).toBe(false)
    expect(readAccountStatsLongContextExempt({openai_account_stats_long_context_exempt: true}, 'oauth')).toBe(true)
    expect(readAccountStatsLongContextExempt({openai_account_stats_long_context_exempt: 'true'}, 'apikey')).toBe(false)
  })
  it('maps old choices without changing customer pricing or quota fields', () => {
    const extra = {openai_upstream_long_context_billing_enabled: false, quota_limit: 20}
    expect(readAccountStatsLongContextExempt(extra, 'apikey')).toBe(true)
    expect(extra).toEqual({openai_upstream_long_context_billing_enabled: false, quota_limit: 20})
    expect(readAccountStatsLongContextExempt({openai_gpt61_sol_long_context_exempt: true}, 'apikey')).toBe(true)
    expect(readAccountStatsLongContextExempt({openai_gpt61_sol_long_context_exempt: true}, 'oauth')).toBe(false)
  })
  it('explicit new values override stale aliases', () => {
    expect(readAccountStatsLongContextExempt({openai_account_stats_long_context_exempt:false, openai_upstream_long_context_billing_enabled:false}, 'apikey')).toBe(false)
  })
})
