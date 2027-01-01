import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppSidebar from '../AppSidebar.vue'
const state = vi.hoisted(() => ({
  auth: { isAdmin: false, isAuthenticated: true, isSimpleMode: false, user: { id: 7 } },
  app: { sidebarCollapsed: false, mobileOpen: false, sidebarScrollTop: 0, siteName: 'Test', siteLogo: '', siteVersion: '', publicSettingsLoaded: true, cachedPublicSettings: { lottery_enabled: true, hidden_user_menu_items: [] as string[], custom_menu_items: [] }, fetchPublicSettings: vi.fn() },
  unread: vi.fn(), lottery: vi.fn(), adminUnread: vi.fn(),
}))
vi.mock('@/api/supportChat', () => ({ default: { unreadCount: state.unread, adminUnreadCount: state.adminUnread } }))
vi.mock('@/api/lottery', () => ({ default: { getCurrent: state.lottery } }))
vi.mock('@/components/common/VersionBadge.vue', () => ({ default: { template: '<span />' } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('vue-router', () => ({ useRoute: () => ({ path: '/dashboard' }), useRouter: () => ({ push: vi.fn() }) }))
vi.mock('@/composables/useBatchImageAccess', () => ({ useBatchImageAccess: () => ({ canUseBatchImage: { value: false }, refreshBatchImageAccess: vi.fn() }) }))
vi.mock('@/utils/featureFlags', () => ({ FeatureFlags: {}, makeSidebarFlag: () => () => true }))
vi.mock('@/utils/siteBillingMode', () => ({ resolveSiteBillingMode: () => 'recharge_only' }))
vi.mock('@/stores', async () => {
  const { reactive } = await import('vue')
  state.auth = reactive(state.auth); state.app = reactive(state.app)
  return { useAuthStore: () => state.auth, useAppStore: () => state.app, useAdminSettingsStore: () => ({ customMenuItems: [], fetch: vi.fn(), opsMonitoringEnabled: true, paymentEnabled: true }), useOnboardingStore: () => ({ isCurrentStep: () => false }) }
})
let wrapper: VueWrapper | undefined
const current = { enabled: true, joined: true, eligibility: { eligible: true }, unread_winner_id: 1 }
function render() { wrapper = mount(AppSidebar, { global: { stubs: { RouterLink: { props: ['to'], template: '<a :href="to"><slot /></a>' }, VersionBadge: true } } }); return wrapper }
beforeEach(() => { vi.useFakeTimers(); vi.clearAllMocks(); state.auth.isAdmin = false; state.app.cachedPublicSettings.hidden_user_menu_items = []; state.unread.mockResolvedValue(2); state.adminUnread.mockResolvedValue(3); state.lottery.mockResolvedValue(current); Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' }) })
afterEach(() => { wrapper?.unmount(); wrapper = undefined; vi.clearAllTimers(); vi.useRealTimers() })
describe('configured user navigation and polling', () => {
  it('preserves defaults, stops hidden polls and resumes when visible', async () => {
    const view = render(); await flushPromises()
    expect(view.find('a[href="/lottery"]').exists()).toBe(true)
    expect(view.find('a[href="/feedback"]').exists()).toBe(true)
    state.app.cachedPublicSettings.hidden_user_menu_items = ['lottery', 'feedback', 'support']; await flushPromises()
    for (const path of ['/lottery', '/feedback', '/support']) expect(view.find('a[href="' + path + '"]').exists()).toBe(false)
    expect(view.find('a[href="/keys"]').exists()).toBe(true)
    expect(vi.getTimerCount()).toBe(0)
    state.unread.mockClear(); state.lottery.mockClear(); await vi.advanceTimersByTimeAsync(45000)
    expect(state.unread).not.toHaveBeenCalled(); expect(state.lottery).not.toHaveBeenCalled()
    state.app.cachedPublicSettings.hidden_user_menu_items = []; await flushPromises()
    expect(view.find('a[href="/lottery"]').exists()).toBe(true)
    expect(vi.getTimerCount()).toBe(2)
    expect(state.unread).toHaveBeenCalledOnce(); expect(state.lottery).toHaveBeenCalledOnce()
  })
  it('keeps administrator operational menus and support polling', async () => {
    state.auth.isAdmin = true; state.app.cachedPublicSettings.hidden_user_menu_items = ['lottery', 'feedback', 'support', 'redeem']
    const view = render(); await flushPromises()
    for (const path of ['/admin/welfare', '/admin/lottery', '/admin/feedback', '/admin/support', '/admin/redeem', '/admin/settings']) expect(view.find('a[href="' + path + '"]').exists()).toBe(true)
    expect(view.find('a[href="/lottery"]').exists()).toBe(false)
    expect(state.adminUnread).toHaveBeenCalledOnce(); expect(state.lottery).not.toHaveBeenCalled()
    expect(vi.getTimerCount()).toBe(1)
  })
  it('rejects late hidden responses and clears stale badges', async () => {
    let resolveLottery!: (value: typeof current) => void
    let resolveSupport!: (value: number) => void
    state.lottery.mockImplementationOnce(() => new Promise(resolve => { resolveLottery = resolve }))
    state.unread.mockImplementationOnce(() => new Promise(resolve => { resolveSupport = resolve }))
    const view = render(); await flushPromises()
    state.app.cachedPublicSettings.hidden_user_menu_items = ['lottery', 'support']; await flushPromises()
    resolveLottery({ ...current, enabled: false }); resolveSupport(99); await flushPromises()
    expect(state.app.fetchPublicSettings).not.toHaveBeenCalled()
    state.lottery.mockResolvedValue({ ...current, unread_winner_id: 0 }); state.unread.mockResolvedValue(0)
    state.app.cachedPublicSettings.hidden_user_menu_items = []; await flushPromises()
    expect(view.find('a[href="/lottery"] [role=status]').exists()).toBe(false)
    expect(view.get('a[href="/support"]').text()).not.toContain('99')
  })
})
