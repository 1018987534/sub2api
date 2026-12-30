import { beforeEach, describe, expect, it, vi } from 'vitest'
const { post, get } = vi.hoisted(() => ({ post: vi.fn(), get: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { post, get } }))
import lotteryAPI from '@/api/lottery'

describe('lottery login captcha API', () => {
  beforeEach(() => post.mockReset().mockResolvedValue({ data: { round_id: 3 } }))
  it('loads recipient and claim filters only from the admin rewards endpoint', async () => {
    const params = { status: 'claimed' as const, search: 'student', page: 2, page_size: 20 }
    get.mockResolvedValue({ data: { items: [], total: 0 } })
    expect(await lotteryAPI.getRewardRecords(params)).toEqual({ items: [], total: 0 })
    expect(get).toHaveBeenCalledWith('/admin/lottery/rewards', { params })
  })
  it('sends timezone-qualified ranking filters and pagination to the admin endpoint', async () => {
    const params = { start_at: '2026-12-22T00:00:00+08:00', end_at: '2026-12-29T00:00:00+08:00', search: '2', page: 2, page_size: 20 }
    get.mockResolvedValue({ data: { items: [], total: 0 } })
    expect(await lotteryAPI.getRewardUsers(params)).toEqual({ items: [], total: 0 })
    expect(get).toHaveBeenCalledWith('/admin/lottery/reward-users', { params })
  })
  it('claims the specific reward without supplying a recipient identity', async () => {
    post.mockResolvedValue({ data: { id: 7, amount: 2.5, replayed: false } })
    expect(await lotteryAPI.claimReward(7)).toEqual({ id: 7, amount: 2.5, replayed: false })
    expect(post).toHaveBeenCalledWith('/lottery/rewards/7/claim')
  })

  it.each([
    { turnstile_token: 'fixture-turnstile-or-aliyun-token' },
    { tencent_captcha_ticket: 'fixture-ticket', tencent_captcha_randstr: 'fixture-randstr' },
    {},
  ])('submits login proof without slider coordinates: %j', async proof => {
    expect(await lotteryAPI.join(proof)).toEqual({ round_id: 3 })
    expect(post).toHaveBeenCalledWith('/lottery/join', proof)
  })
})
