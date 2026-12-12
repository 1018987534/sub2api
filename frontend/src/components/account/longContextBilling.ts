import type { AdminGroup } from '@/types'

export function allSelectedGroupsEnableLongContextPricing(
  groupIds: number[],
  groups: AdminGroup[]
): boolean {
  if (groupIds.length === 0) return false
  const selectedGroups = groups.filter(group => groupIds.includes(group.id))
  return selectedGroups.length === groupIds.length &&
    selectedGroups.every(group => group.long_context_pricing_enabled === true)
}

// Legacy fields are statistics-only read aliases. A new explicit choice wins.
export function readAccountStatsLongContextExempt(extra: Record<string, unknown> | undefined, accountType: string): boolean {
  if (typeof extra?.openai_account_stats_long_context_exempt === 'boolean') return extra.openai_account_stats_long_context_exempt
  if (typeof extra?.openai_upstream_long_context_billing_enabled === 'boolean') return !extra.openai_upstream_long_context_billing_enabled
  return accountType === 'apikey' && extra?.openai_gpt61_sol_long_context_exempt === true
}
