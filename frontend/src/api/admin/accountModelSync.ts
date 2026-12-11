import { apiClient } from '../client'
import type { Account } from '@/types'

export const automaticModelSyncPlatforms = ['openai', 'anthropic', 'gemini', 'grok', 'kimi', 'zhipu', 'deepseek', 'minimax']
export function supportsAutomaticModelSync(account: Account): boolean {
  return account.type === 'apikey' && automaticModelSyncPlatforms.includes(account.platform)
}
export function automaticModelSyncEnabled(account: Account): boolean {
  if (!supportsAutomaticModelSync(account)) return false
  const flag = account.extra?.upstream_model_sync_enabled
  return flag === undefined ? Boolean(account.extra?.manual_supplier_id) : flag === true
}
export async function setAutomaticModelSync(id: number, enabled: boolean): Promise<Account> {
  return (await apiClient.put<Account>(`/admin/accounts/${id}/models/auto-sync`, { enabled })).data
}
export async function applyUpstreamModels(id: number): Promise<Account> {
  return (await apiClient.post<Account>(`/admin/accounts/${id}/models/sync`)).data
}
