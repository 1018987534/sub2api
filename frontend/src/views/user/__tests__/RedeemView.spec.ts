import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import RedeemView from '../RedeemView.vue'

const { redeem, prepareWelfare, getPublicSettings, getHistory, refreshUser, fetchActiveSubscriptions, showError, showWarning, showSuccess } = vi.hoisted(() => ({
  redeem: vi.fn(),
  prepareWelfare: vi.fn(),
  getPublicSettings: vi.fn(),
  getHistory: vi.fn(),
  refreshUser: vi.fn(),
  fetchActiveSubscriptions: vi.fn(),
  showError: vi.fn(),
  showWarning: vi.fn(),
  showSuccess: vi.fn(),
}))

vi.mock('@/api', () => ({
  redeemAPI: { redeem, prepareWelfare, getHistory },
  authAPI: { getPublicSettings },
}))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ user: { balance: 10, concurrency: 2 }, refreshUser }),
}))
vi.mock('@/stores/subscriptions', () => ({
  useSubscriptionStore: () => ({ fetchActiveSubscriptions }),
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError, showWarning, showSuccess }),
}))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

async function submitCode() {
  const wrapper = mount(RedeemView, {
    global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
  })
  await flushPromises()
  await wrapper.get('input#code').setValue(' REDEEM-CODE ')
  await wrapper.get('form').trigger('submit')
  await flushPromises()
  return wrapper
}

describe('RedeemView refresh after redemption', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    getPublicSettings.mockResolvedValue({})
    redeem.mockResolvedValue({ type: 'balance', value: 20, message: 'Code applied' })
    getHistory.mockResolvedValue({ items: [], total: 0 })
    refreshUser.mockResolvedValue({ balance: 30, concurrency: 2 })
    fetchActiveSubscriptions.mockResolvedValue([])
    vi.spyOn(console, 'error').mockImplementation(() => {})
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('prepares welfare rules before claiming and renders a separate gift history', async () => {
    prepareWelfare.mockResolvedValue({ claim_token: 'signed-challenge', amount: '2', expires_at: '2027-01-08T00:00:00Z', min_account_age_hours: 24, require_verified_email: true, device_limit: true, require_captcha: false })
    redeem.mockResolvedValue({ type: 'welfare_reward', value: 2, new_balance: 12, message: 'Gift credited' })
    getHistory.mockResolvedValue({ items: [{ id: -9, code: 'WF-CLAIM-9', type: 'welfare_reward', value: 2, used_at: '2027-01-01T00:00:00Z' }], total: 1 })
    const view = mount(RedeemView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } } })
    await flushPromises()
    expect(view.text()).toContain('welfare.reward')
    expect(view.text()).toContain('+2.00 coins')
    expect(view.text()).not.toContain('WF-CLAIM')
    await view.get('input#code').setValue('WF-12345678901234567890123456789012')
    await view.get('form').trigger('submit'); await flushPromises()
    expect(prepareWelfare).toHaveBeenCalledOnce(); expect(redeem).not.toHaveBeenCalled()
    expect(view.text()).toContain('welfare.sharedIP'); expect(view.text()).toContain('welfare.emailRule')
    await view.get('form').trigger('submit'); await flushPromises()
    expect(redeem).toHaveBeenCalledWith('WF-12345678901234567890123456789012', { claim_token: 'signed-challenge' })
    expect(view.text()).toContain('Gift credited')
    view.unmount()
  })

  it('invalidates welfare preparation when the code changes and shows normalized API errors', async () => {
    prepareWelfare.mockResolvedValue({ claim_token: 'challenge', require_captcha: false, expires_at: '2027-01-08T00:00:00Z' })
    const view = mount(RedeemView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } } })
    await flushPromises()
    await view.get('input#code').setValue('WF-12345678901234567890123456789012')
    await view.get('form').trigger('submit'); await flushPromises()
    await view.get('input#code').setValue('WF-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA')
    await view.get('form').trigger('submit'); await flushPromises()
    expect(prepareWelfare).toHaveBeenCalledTimes(2); expect(redeem).not.toHaveBeenCalled()
    redeem.mockRejectedValue({ reason: 'WELFARE_ALREADY_CLAIMED', message: 'Already claimed fixture' })
    await view.get('form').trigger('submit'); await flushPromises()
    expect(view.text()).toContain('Already claimed fixture')
    view.unmount()
  })

  it('does not show an email gate or an account age requirement when both are disabled', async () => {
    prepareWelfare.mockResolvedValue({ claim_token: 'challenge', require_verified_email: false, min_account_age_hours: 0, require_captcha: false, expires_at: '2027-01-08T00:00:00Z' })
    const view = mount(RedeemView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } } })
    await flushPromises(); await view.get('input#code').setValue('WF-12345678901234567890123456789012')
    await view.get('form').trigger('submit'); await flushPromises()
    expect(view.text()).toContain('welfare.rulesNoAge')
    expect(view.text()).not.toContain('welfare.emailRule')
    await view.get('form').trigger('submit'); await flushPromises()
    expect(redeem).toHaveBeenCalledWith('WF-12345678901234567890123456789012', { claim_token: 'challenge' })
    view.unmount()
  })

  it.each(['turnstile', 'tencent', 'aliyun'])('submits the configured %s welfare CAPTCHA proof', async provider => {
    getPublicSettings.mockResolvedValue({ turnstile_enabled: provider === 'turnstile', turnstile_site_key: 'site', tencent_captcha_enabled: provider === 'tencent', tencent_captcha_app_id: 'app', aliyun_captcha_enabled: provider === 'aliyun', aliyun_captcha_scene_id: 'scene', aliyun_captcha_prefix: 'prefix' })
    prepareWelfare.mockResolvedValue({ claim_token: 'challenge', require_captcha: true, expires_at: '2027-01-08T00:00:00Z' })
    const action = vi.fn().mockResolvedValue({ token: 'verified-proof', randstr: 'random' })
    const view = mount(RedeemView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true, CaptchaChallenge: { name: 'CaptchaChallenge', template: '<div />', methods: { verifyAction: action, reset: vi.fn() } } } } })
    await flushPromises()
    await view.get('input#code').setValue('WF-12345678901234567890123456789012')
    await view.get('form').trigger('submit'); await flushPromises()
    const captcha = view.getComponent({ name: 'CaptchaChallenge' })
    if (provider === 'turnstile') {
      expect((view.get('button[type=submit]').element as HTMLButtonElement).disabled).toBe(true)
      captcha.vm.$emit('verify', 'verified-proof'); await flushPromises()
    }
    await view.get('form').trigger('submit'); await flushPromises()
    expect(redeem).toHaveBeenCalledWith('WF-12345678901234567890123456789012', provider === 'tencent' ? { claim_token: 'challenge', tencent_captcha_ticket: 'verified-proof', tencent_captcha_randstr: 'random' } : { claim_token: 'challenge', turnstile_token: 'verified-proof' })
    if (provider !== 'turnstile') expect(action).toHaveBeenCalledOnce()
    view.unmount()
  })

  it('shows lottery awards as credited balance with their round instead of a redeem code', async () => {
    getHistory.mockResolvedValue({ items: [{
      id: -53, code: 'LOT-53', type: 'lottery_reward', value: 5,
      lottery_round_no: 22, used_at: '2026-10-14T20:04:38+08:00',
    }], total: 1 })
    const wrapper = mount(RedeemView, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    await flushPromises()

    expect(wrapper.text()).toContain('redeem.balanceAddedLottery')
    expect(wrapper.text()).toContain('+5.00 coins')
    expect(wrapper.text()).toContain('lottery.roundLabel')
    expect(wrapper.text()).toContain('lottery.rewardCredited')
    expect(wrapper.text()).not.toContain('common.unknown')
    expect(wrapper.text()).not.toContain('LOT-53...')
    expect(wrapper.text()).not.toContain('+5 redeem.requests')
    expect(redeem).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it.each(['balance', 'concurrency', 'subscription'])(
    'keeps a successful %s redemption when profile refresh fails', async (type) => {
      redeem.mockResolvedValue({ type, value: 20, message: 'Code applied' })
      refreshUser.mockRejectedValue({ status: 503, message: 'Service unavailable' })
      getHistory.mockResolvedValueOnce({ items: [], total: 0 }).mockResolvedValueOnce({ total: 1, items: [{
        id: 1, code: 'REDEEM-CODE', type, value: 20, used_at: '2026-03-08T00:00:00Z',
      }] })

      const wrapper = await submitCode()

      expect(redeem).toHaveBeenCalledWith('REDEEM-CODE')
      expect(showError).not.toHaveBeenCalled()
      expect(showWarning).toHaveBeenCalledWith('redeem.userRefreshFailed')
      expect(showSuccess).toHaveBeenCalledWith('redeem.codeRedeemSuccess')
      expect(wrapper.text()).toContain('Code applied')
      expect(wrapper.text()).not.toContain('redeem.failedToRedeem')
      expect((wrapper.get('input#code').element as HTMLInputElement).value).toBe('')
      expect((wrapper.get('input#code').element as HTMLInputElement).disabled).toBe(false)
      expect(getHistory).toHaveBeenCalledTimes(2)
      expect(wrapper.text()).toContain('REDEEM-C...')
      if (type === 'subscription') {
        expect(fetchActiveSubscriptions).toHaveBeenCalledWith(true)
      } else {
        expect(fetchActiveSubscriptions).not.toHaveBeenCalled()
      }
      wrapper.unmount()
    }
  )

  it('pages on the server, changes size, and resets page and total after redeeming', async () => {
    getHistory.mockResolvedValue({ items: [], total: 101 })
    const wrapper = mount(RedeemView, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    await flushPromises()
    const button = (text: string) => wrapper.findAll('button').find(b => b.text() === text)!
    expect(getHistory).toHaveBeenLastCalledWith(1, 20)
    expect(button('pagination.previous').attributes('disabled')).toBeDefined()
    await button('pagination.next').trigger('click')
    await flushPromises()
    expect(getHistory).toHaveBeenLastCalledWith(2, 20)
    await button('pagination.previous').trigger('click')
    await flushPromises()
    expect(getHistory).toHaveBeenLastCalledWith(1, 20)
    expect(wrapper.findAll('select option').map(o => o.text())).toEqual(['20', '50', '100'])
    await wrapper.get('select').setValue('50')
    await flushPromises()
    expect(getHistory).toHaveBeenLastCalledWith(1, 50)
    await wrapper.get('select').setValue('100')
    await flushPromises()
    await button('pagination.next').trigger('click')
    await flushPromises()
    expect(getHistory).toHaveBeenLastCalledWith(2, 100)
    expect(button('pagination.next').attributes('disabled')).toBeDefined()
    getHistory.mockResolvedValue({ items: [], total: 102 })
    await wrapper.get('input#code').setValue('NEW-CODE')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(getHistory).toHaveBeenLastCalledWith(1, 100)
    expect(wrapper.text()).toContain('102')
    expect(button('pagination.previous').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('restores the loaded size and keeps rows and navigation usable after a size request fails', async () => {
    const item = { id: 1, code: 'OLD-ROWS', type: 'balance', value: 20, used_at: '2026-03-08T00:00:00Z' }
    getHistory.mockResolvedValue({ items: [item], total: 61 })
    const wrapper = mount(RedeemView, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    await flushPromises()
    const button = (text: string) => wrapper.findAll('button').find(b => b.text() === text)!
    await button('pagination.next').trigger('click')
    await flushPromises()
    let rejectRequest!: (error: Error) => void
    getHistory.mockImplementationOnce(() => new Promise((_resolve, reject) => { rejectRequest = reject }))
    await wrapper.get('select').setValue('50')
    expect(getHistory).toHaveBeenLastCalledWith(1, 50)
    expect(button('pagination.next').attributes('disabled')).toBeDefined()
    rejectRequest(new Error('Network error'))
    await flushPromises()
    expect(wrapper.get('select').element.value).toBe('20')
    expect(wrapper.text()).toContain('OLD-ROWS')
    expect(wrapper.text()).toContain('61')
    expect(button('pagination.previous').attributes('disabled')).toBeUndefined()
    expect(button('pagination.next').attributes('disabled')).toBeUndefined()
    expect(showError).toHaveBeenCalledWith('redeem.historyLoadFailed')
    await button('pagination.next').trigger('click')
    await flushPromises()
    expect(getHistory).toHaveBeenLastCalledWith(3, 20)
    await wrapper.get('select').setValue('50')
    await flushPromises()
    expect(getHistory).toHaveBeenLastCalledWith(1, 50)
    expect(wrapper.get('select').element.value).toBe('50')
    expect(button('pagination.previous').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it.each(['success', 'failure'])('ignores a stale history %s after a newer size request succeeds', async (outcome) => {
    let resolveOld!: (value: unknown) => void
    let rejectOld!: (error: Error) => void
    getHistory.mockImplementationOnce(() => new Promise((resolve, reject) => {
      resolveOld = resolve
      rejectOld = reject
    }))
    const wrapper = mount(RedeemView, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, Icon: true } },
    })
    getHistory.mockResolvedValue({ items: [{
      id: 2, code: 'NEW-ROWS', type: 'balance', value: 30, used_at: '2026-03-08T00:00:00Z',
    }], total: 61 })
    // Force overlapping requests to exercise responses arriving out of order.
    await wrapper.get('select').setValue('50')
    await flushPromises()
    const button = (text: string) => wrapper.findAll('button').find(b => b.text() === text)!
    await button('pagination.next').trigger('click')
    await flushPromises()
    expect(getHistory).toHaveBeenLastCalledWith(2, 50)
    if (outcome === 'success') {
      resolveOld({ items: [], total: 0 })
    } else {
      rejectOld(new Error('Stale network error'))
    }
    await flushPromises()
    expect(wrapper.get('select').element.value).toBe('50')
    expect(wrapper.text()).toContain('NEW-ROWS')
    expect(wrapper.text()).toContain('61')
    expect(button('pagination.previous').attributes('disabled')).toBeUndefined()
    expect(button('pagination.next').attributes('disabled')).toBeDefined()
    expect(wrapper.get('select').attributes('disabled')).toBeUndefined()
    expect(showError).not.toHaveBeenCalled()
    await button('pagination.previous').trigger('click')
    await flushPromises()
    expect(getHistory).toHaveBeenLastCalledWith(1, 50)
    wrapper.unmount()
  })

  it('disables both paging buttons for empty history', async () => {
    const wrapper = await submitCode()
    for (const button of wrapper.findAll('button').filter(b => b.text().startsWith('pagination.'))) {
      expect(button.attributes('disabled')).toBeDefined()
    }
    wrapper.unmount()
  })

  it('finishes normally without a warning when profile refresh succeeds', async () => {
    const wrapper = await submitCode()

    expect(refreshUser).toHaveBeenCalledOnce()
    expect(showWarning).not.toHaveBeenCalled()
    expect(showError).not.toHaveBeenCalled()
    expect(showSuccess).toHaveBeenCalledWith('redeem.codeRedeemSuccess')
    expect((wrapper.get('input#code').element as HTMLInputElement).value).toBe('')
    wrapper.unmount()
  })

  it('preserves the existing subscription refresh warning after successful redemption', async () => {
    redeem.mockResolvedValue({ type: 'subscription', value: 20, message: 'Code applied' })
    fetchActiveSubscriptions.mockRejectedValue(new Error('Network Error'))
    const wrapper = await submitCode()

    expect(showWarning).toHaveBeenCalledWith('redeem.subscriptionRefreshFailed')
    expect(showError).not.toHaveBeenCalled()
    expect(showSuccess).toHaveBeenCalledWith('redeem.codeRedeemSuccess')
    expect(getHistory).toHaveBeenCalledTimes(2)
    wrapper.unmount()
  })

  it('keeps the code and reports failure when the redemption request itself fails', async () => {
    redeem.mockRejectedValue({ response: { data: { detail: 'Invalid code' } } })
    const wrapper = await submitCode()

    expect(showError).toHaveBeenCalledWith('redeem.redeemFailed')
    expect(wrapper.text()).toContain('Invalid code')
    expect(wrapper.text()).not.toContain('Code applied')
    expect((wrapper.get('input#code').element as HTMLInputElement).value).toBe(' REDEEM-CODE ')
    expect(refreshUser).not.toHaveBeenCalled()
    expect(fetchActiveSubscriptions).not.toHaveBeenCalled()
    expect(getHistory).toHaveBeenCalledOnce()
    expect(showSuccess).not.toHaveBeenCalled()
    expect(showWarning).not.toHaveBeenCalled()
    wrapper.unmount()
  })
})
