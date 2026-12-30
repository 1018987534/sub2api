import { apiClient } from './client'
import type { BasePaginationResponse } from '@/types'

export interface LotteryConfig {
  enabled: boolean
  participant_threshold: number
  prize_count: number
  prize_amount: number
  draw_mode: 'auto' | 'manual'
  next_round_mode: 'auto' | 'manual'
  require_recharge: boolean
  min_recharge_amount: number
  min_account_age_days: number
  recent_recharge_days: number
  updated_at?: string
}

export interface LotteryRound {
  id: number
  round_no: number
  status: 'open' | 'paused' | 'drawn' | 'cancelled' | string
  participant_threshold: number
  prize_count: number
  prize_amount: number
  draw_mode?: 'auto' | 'manual' | string
  next_round_mode?: 'auto' | 'manual' | string
  require_recharge: boolean
  min_recharge_amount: number
  min_account_age_days: number
  participant_count: number
  manual_progress_count?: number
  real_participant_count?: number
  winner_count: number
  unique_ip_count?: number
  started_at: string
  drawn_at?: string | null
  updated_at?: string
}

export interface LotteryWinner {
  reward_type?: 'lottery' | 'good_student'
  id: number
  round_id: number
  round_no: number
  email: string
  prize_amount: number
  awarded_at: string
  participated_at: string
}

export interface LotteryEligibility {
  eligible: boolean
  reason?: string
  total_recharge: number
}

export interface LotteryCurrent {
  pending_rewards?: PendingGoodStudentReward[]
  enabled: boolean
  current_round?: LotteryRound | null
  joined: boolean
  eligibility: LotteryEligibility
  recent_winners: LotteryWinner[]
  my_recent_winners: LotteryWinner[]
  unread_winner_id: number
  current_round_unread: boolean
}

export interface LotteryAnnouncement {
  enabled: boolean
  current_round?: LotteryRound | null
  recent_winners: LotteryWinner[]
}

export interface LotteryDrawResult {
  round: LotteryRound
  winners: LotteryWinner[]
  next_round?: LotteryRound
}

export interface LotteryJoinResult {
  round_id: number
  round_no: number
  participant_count: number
  joined_at: string
}

export interface LotteryParticipant {
  id: number
  round_id: number
  user_id: number
  username: string
  email: string
  client_ip: string
  joined_at: string
}

// Lottery entry uses the same proof fields and provider as login.
export interface LotteryCaptchaProof {
  turnstile_token?: string
  tencent_captcha_ticket?: string
  tencent_captcha_randstr?: string
}

export interface GoodStudentRewardResult {
  request_id: string
  awarded_count: number
  total_amount: number
  replayed: boolean
}

export interface PendingGoodStudentReward {
  id: number
  amount: number
  created_at: string
}

export interface GoodStudentRewardUser {
  id: number
  email: string
  username: string
  recharge_amount: number
  recharge_count: number
  last_recharge_at: string
}

export type GoodStudentRewardStatus = 'pending' | 'claimed' | 'credited'

export interface GoodStudentRewardRecord {
  request_id: string
  user_id: number
  email: string
  username: string
  amount: number
  status: GoodStudentRewardStatus
  created_at: string
  claimed_at: string | null
  credited_at: string | null
  created_by: number
  creator_email: string
}

export const lotteryAPI = {
  async getRewardRecords(params: { status?: GoodStudentRewardStatus | ''; search?: string; page?: number; page_size?: number }) {
    const { data } = await apiClient.get<BasePaginationResponse<GoodStudentRewardRecord>>('/admin/lottery/rewards', { params })
    return data
  },
  async getRewardUsers(params: { start_at: string; end_at: string; search?: string; page?: number; page_size?: number }) {
    const { data } = await apiClient.get<BasePaginationResponse<GoodStudentRewardUser>>('/admin/lottery/reward-users', { params })
    return data
  },
  async claimReward(id: number) {
    const { data } = await apiClient.post<{ id: number; amount: number; replayed: boolean }>(`/lottery/rewards/${id}/claim`)
    return data
  },
  async awardGoodStudents(payload: { request_id: string; user_ids: number[]; amount: number }) {
    const { data } = await apiClient.post<GoodStudentRewardResult>('/admin/lottery/rewards', payload)
    return data
  },
  async getAnnouncement() {
    const { data } = await apiClient.get<LotteryAnnouncement>('/lottery/announcement')
    return data
  },
  async getCurrent() {
    const { data } = await apiClient.get<LotteryCurrent>('/lottery/current')
    return data
  },
  async markRead(roundID: number, throughWinnerID: number): Promise<void> {
    await apiClient.post('/lottery/read', { round_id: roundID, through_winner_id: throughWinnerID })
  },
  async join(proof: LotteryCaptchaProof) {
    const { data } = await apiClient.post<LotteryJoinResult>('/lottery/join', proof)
    return data
  },
  async getRounds(page = 1, pageSize = 8) {
    const { data } = await apiClient.get<BasePaginationResponse<LotteryRound>>('/lottery/rounds', { params: { page, page_size: pageSize } })
    return data
  },
  async getAdminConfig() {
    const { data } = await apiClient.get<LotteryConfig>('/admin/lottery/config')
    return data
  },
  async updateAdminConfig(payload: LotteryConfig) {
    const { data } = await apiClient.put<LotteryConfig>('/admin/lottery/config', payload)
    return data
  },
  async startRound() {
    const { data } = await apiClient.post<LotteryRound>('/admin/lottery/rounds')
    return data
  },
  async getAdminRounds(page = 1, pageSize = 20) {
    const { data } = await apiClient.get<BasePaginationResponse<LotteryRound>>('/admin/lottery/rounds', { params: { page, page_size: pageSize } })
    return data
  },
  async getAdminParticipants(roundId: number, page = 1, pageSize = 20) {
    const { data } = await apiClient.get<BasePaginationResponse<LotteryParticipant>>(`/admin/lottery/rounds/${roundId}/participants`, { params: { page, page_size: pageSize } })
    return data
  },
  async updateRoundProgress(roundId: number, participantCount: number) {
    const { data } = await apiClient.put<LotteryRound>(`/admin/lottery/rounds/${roundId}/progress`, { participant_count: participantCount })
    return data
  },
  async drawRound(roundId: number) {
    const { data } = await apiClient.post<LotteryDrawResult>(`/admin/lottery/rounds/${roundId}/draw`)
    return data
  },
  async updateRoundPrizeCount(roundId: number, prizeCount: number) {
    const { data } = await apiClient.put<LotteryRound>(`/admin/lottery/rounds/${roundId}/prize-count`, { prize_count: prizeCount })
    return data
  },
  async updateRoundStatus(roundId: number, status: 'open' | 'paused' | 'cancelled') {
    const { data } = await apiClient.put<LotteryRound>(`/admin/lottery/rounds/${roundId}/status`, { status })
    return data
  }
}

export default lotteryAPI
