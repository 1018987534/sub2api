import { apiClient } from '../client'
import type { Account, CreateAccountRequest } from '@/types'

export interface UpstreamSupplier {
  id: number
  name: string
  base_url: string
  recharge_url: string
  balance: number | null
  notes: string
  account_count: number
  created_at: string
  updated_at: string
}
export type SupplierInput = Pick<UpstreamSupplier, 'name' | 'base_url' | 'recharge_url' | 'balance' | 'notes'>
const root = '/admin/upstream-suppliers'

export default {
  async list() { return (await apiClient.get<UpstreamSupplier[]>(root)).data },
  async save(input: SupplierInput, id?: number) {
    return (id
      ? await apiClient.put<{ id: number }>(`${root}/${id}`, input)
      : await apiClient.post<{ id: number }>(root, input)).data
  },
  async remove(id: number) { await apiClient.delete(`${root}/${id}`) },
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
