import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import AppSidebar from '../AppSidebar.vue'

const { auth, app } = vi.hoisted(() => ({
  auth: { isAdmin: false, isAuthenticated: true, isSimpleMode: false, user: { id: 1 } },
  app: {
    sidebarCollapsed: false, mobileOpen: false, sidebarScrollTop: 0,
    siteName: 'Test', siteLogo: '', siteVersion: '', publicSettingsLoaded: true,
    cachedPublicSettings: { balance_low_notify_enabled: true as boolean | undefined, lottery_enabled: false, custom_menu_items: [] },
    fetchPublicSettings: vi.fn()
  }
}))

vi.mock('@/api/supportChat', () => ({ default: { adminUnreadCount: async () => 0, unreadCount: async () => 0 } }))
vi.mock('@/api/lottery', () => ({ default: { getCurrent: async () => ({ enabled: false }) } }))
vi.mock('@/components/common/VersionBadge.vue', () => ({ default: { template: '<span />' } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('vue-router', () => ({ useRoute: () => ({ path: '/balance-notifications' }), useRouter: () => ({ push: vi.fn() }) }))
vi.mock('@/composables/useBatchImageAccess', () => ({ useBatchImageAccess: () => ({ canUseBatchImage: { value: false }, refreshBatchImageAccess: vi.fn() }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => app }))
vi.mock('@/stores', () => ({
  useAuthStore: () => auth, useAppStore: () => app,
  useAdminSettingsStore: () => ({ customMenuItems: [], fetch: vi.fn(), opsMonitoringEnabled: false, paymentEnabled: false }),
  useOnboardingStore: () => ({ isCurrentStep: () => false })
}))

enableAutoUnmount(afterEach)

const sidebar = () => mount(AppSidebar, { global: { stubs: {
  RouterLink: { props: ['to'], template: '<a :href="to"><slot /></a>' }, Icon: true
} } })

describe('AppSidebar balance notifications', () => {
  beforeEach(() => {
    auth.isAdmin = false
    auth.isSimpleMode = false
    app.cachedPublicSettings.balance_low_notify_enabled = true
  })

  it.each([[false, false], [true, false], [false, true]])(
    'offers one reminder entry beside profile for admin=%s, simple=%s', (admin, simple) => {
      auth.isAdmin = admin!
      auth.isSimpleMode = simple!
      const wrapper = sidebar()
      const paths = wrapper.findAll('nav a').map(link => link.attributes('href'))
      expect(paths.filter(path => path === '/balance-notifications')).toHaveLength(1)
      expect(paths[paths.indexOf('/profile') + 1]).toBe('/balance-notifications')
      expect(wrapper.get('a[href="/balance-notifications"]').text()).toContain('profile.balanceNotify.title')
    }
  )

  it('preserves the hidden personal section for admins in simple mode', () => {
    auth.isAdmin = true
    auth.isSimpleMode = true
    const wrapper = sidebar()
    expect(wrapper.find('a[href="/profile"]').exists()).toBe(false)
    expect(wrapper.find('a[href="/balance-notifications"]').exists()).toBe(false)
  })

  it.each([false, undefined])('hides the entry when the system setting is %s', (enabled) => {
    app.cachedPublicSettings.balance_low_notify_enabled = enabled
    expect(sidebar().find('a[href="/balance-notifications"]').exists()).toBe(false)
  })
})
