import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import BalanceNotificationsView from '../BalanceNotificationsView.vue'

const { authState, fetchPublicSettings, refreshUser } = vi.hoisted(() => ({
  authState: { user: null as Record<string, unknown> | null },
  fetchPublicSettings: vi.fn(),
  refreshUser: vi.fn()
}))

vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ ...authState, refreshUser }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ fetchPublicSettings }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<div><slot /></div>' } }))
vi.mock('@/components/user/profile/ProfileBalanceNotifyCard.vue', () => ({
  default: {
    name: 'ProfileBalanceNotifyCard',
    props: ['enabled', 'threshold', 'extraEmails', 'systemDefaultThreshold'],
    template: '<div data-testid="balance-notify-card" />'
  }
}))

enableAutoUnmount(afterEach)

describe('BalanceNotificationsView', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    authState.user = {
      email: 'login@example.com', balance_notify_enabled: true, balance_notify_threshold: 12,
      balance_notify_extra_emails: [{ email: 'bound@example.com', verified: true, disabled: false }]
    }
    refreshUser.mockResolvedValue(authState.user)
    fetchPublicSettings.mockResolvedValue({ balance_low_notify_enabled: true, balance_low_notify_threshold: 5 })
  })

  it('loads the existing reminder settings without forwarding the login email', async () => {
    const wrapper = mount(BalanceNotificationsView)
    expect(wrapper.find('[data-testid="balance-notify-card"]').exists()).toBe(false)
    await flushPromises()
    const card = wrapper.getComponent({ name: 'ProfileBalanceNotifyCard' })
    expect(card.props()).toEqual({
      enabled: true, threshold: 12, extraEmails: authState.user!.balance_notify_extra_emails, systemDefaultThreshold: 5
    })
    expect(card.attributes('user-email')).toBeUndefined()
    expect(refreshUser).toHaveBeenCalledOnce()
    expect(fetchPublicSettings).toHaveBeenCalledOnce()
  })

  it.each([false, undefined])('shows no editable card when the system flag is %s', async (enabled) => {
    fetchPublicSettings.mockResolvedValue({ balance_low_notify_enabled: enabled })
    const wrapper = mount(BalanceNotificationsView)
    await flushPromises()
    expect(wrapper.find('[data-testid="balance-notify-card"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('profile.balanceNotify.unavailable')
  })

  it('shows a loading error and retries the same settings request', async () => {
    fetchPublicSettings.mockRejectedValueOnce(new Error('Network unavailable'))
    const wrapper = mount(BalanceNotificationsView)
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('Network unavailable')
    expect(wrapper.find('[data-testid="balance-notify-card"]').exists()).toBe(false)
    await wrapper.get('button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="balance-notify-card"]').exists()).toBe(true)
    expect(fetchPublicSettings).toHaveBeenCalledTimes(2)
  })
})
