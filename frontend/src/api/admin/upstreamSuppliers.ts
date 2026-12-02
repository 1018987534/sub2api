import { apiClient } from '../client'
import type { Account, CreateAccountRequest } from '@/types'

export interface UpstreamSupplier {
  id: number
  name: string
  base_url: string
  gateway_urls?: string[]
  recharge_url: string
  balance: number | null
  notes: string
  account_count: number
  created_at: string
  updated_at: string
}
export type SupplierInput = Pick<UpstreamSupplier, 'name' | 'base_url' | 'gateway_urls' | 'recharge_url' | 'balance' | 'notes'>

export function supplierGateways(supplier: UpstreamSupplier): string[] {
  return [...new Set([supplier.base_url, ...(supplier.gateway_urls ?? [])])]
}
export function supplierGatewayMatches(supplier: UpstreamSupplier, value: string): boolean {
  const normalize = (url: string) => {
    let result = url.trim()
    while (result.endsWith('/')) result = result.slice(0, -1)
    return result.endsWith('/v1') ? result.slice(0, -3) : result
  }
  return supplierGateways(supplier).some(url => normalize(url) === normalize(value))
}
const root = '/admin/upstream-suppliers'

export const supplierPlatforms = [
  { id: 'openai', label: 'GPT / OpenAI' }, { id: 'anthropic', label: 'Claude' },
  { id: 'gemini', label: 'Gemini' }, { id: 'grok', label: 'Grok' },
  { id: 'kimi', label: 'Kimi' }, { id: 'zhipu', label: 'GLM' }, { id: 'deepseek', label: 'DeepSeek' }
] as const

export default {
  async list() { return (await apiClient.get<UpstreamSupplier[]>(root)).data },
  async save(input: SupplierInput, id?: number) {
    return (id
      ? await apiClient.put<{ id: number }>(`${root}/${id}`, input)
      : await apiClient.post<{ id: number }>(root, input)).data
  },
  async remove(id: number) { await apiClient.delete(`${root}/${id}`) },
  async merge(id: number, targetID: number) {
    return (await apiClient.post<{ id: number; moved_accounts?: number }>(`${root}/${id}/merge`, { target_supplier_id: targetID })).data
  },
  async accounts(id: number, candidates = false) {
    return (await apiClient.get<Account[]>(`${root}/${id}/accounts`, { params: { candidates } })).data
  },
  async createAccount(id: number, input: CreateAccountRequest) {
    return (await apiClient.post<Account>(`${root}/${id}/accounts`, input)).data
  },
  async associate(id: number, accountID: number) {
    await apiClient.post(`${root}/${id}/associations`, { account_id: accountID })
  },
  async unlink(id: number, accountID: number) {
    await apiClient.delete(`${root}/${id}/associations/${accountID}`)
  }
}
