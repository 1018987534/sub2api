import { apiClient } from './client'

export interface WelfareBatch {
  id: number; name: string; amount: string; status: 'open' | 'paused' | 'closed'
  starts_at: string; expires_at: string; issued_count: number; claimed_count: number
  min_account_age_hours: number; require_verified_email: boolean; require_captcha: boolean
  device_limit: boolean; created_at: string
}
export interface WelfareCreate {
  name: string; amount: string; count: number; starts_at?: string; expires_at: string
  min_account_age_hours: number; require_verified_email: boolean; require_captcha: boolean; device_limit: boolean
}
export interface WelfareCode { id: number; code: string; used_by?: number; used_by_username?: string; used_by_email?: string; used_at?: string }
export interface WelfareClaim { id: number; user_id: number; username: string; email: string; code: string; amount: string; created_at: string }
export interface WelfarePage<T> { items: T[]; total: number; page: number; page_size: number }
export interface WelfareGenerated { batch: WelfareBatch; codes: WelfareCode[] }
export interface WelfareCapabilities { captcha_available: boolean; phone_verification_available: boolean }
const base = '/admin/welfare-batches'
export const welfareAPI = {
  async capabilities() { return (await apiClient.get<WelfareCapabilities>(base + '/capabilities')).data },
  async list(page = 1, search = '') { return (await apiClient.get<WelfarePage<WelfareBatch>>(base, { params: { page, page_size: 20, search } })).data },
  async create(input: WelfareCreate & { request_id: string }) { return (await apiClient.post<WelfareGenerated>(base, input)).data },
  async generate(id: number, count: number, request_id: string) { return (await apiClient.post<WelfareGenerated>(base + '/' + id + '/generate', { count, request_id })).data },
  async status(id: number, status: WelfareBatch['status']) { return (await apiClient.put<WelfareBatch>(base + '/' + id + '/status', { status })).data },
  async codes(id: number, page = 1) { return (await apiClient.get<WelfarePage<WelfareCode>>(base + '/' + id + '/codes', { params: { page, page_size: 20 } })).data },
  async claims(id: number, page = 1) { return (await apiClient.get<WelfarePage<WelfareClaim>>(base + '/' + id + '/claims', { params: { page, page_size: 20 } })).data },
  async export(id: number): Promise<string> { return (await apiClient.get<string>(base + '/' + id + '/export', { responseType: 'text' })).data },
}
