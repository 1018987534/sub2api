import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AppSidebar from '../AppSidebar.vue'
import UserMenuVisibilitySettings from '@/components/admin/UserMenuVisibilitySettings.vue'
import type { PublicSettings } from '@/types'

const state = vi.hoisted(() => ({
  auth: { isAdmin: true, isAuthenticated: true, isSimpleMode: false, user: { id: 1 } },
  app: { sidebarCollapsed: false, mobileOpen: false, sidebarScrollTop: 0, siteName: 'Test', siteLogo: '', siteVersion: '', publicSettingsLoaded: true, cachedPublicSettings: {} as Partial<PublicSettings>, fetchPublicSettings: vi.fn() },
  batch: { value: false },
}))
vi.mock('@/stores', async () => {
  const { reactive } = await import('vue')
  state.auth = reactive(state.auth); state.app = reactive(state.app); state.batch = reactive(state.batch)
  return { useAuthStore: () => state.auth, useAppStore: () => state.app, useAdminSettingsStore: () => ({ customMenuItems: [], fetch: vi.fn(), opsMonitoringEnabled: true, paymentEnabled: false }), useOnboardingStore: () => ({}) }
})
vi.mock('@/stores/app', () => ({ useAppStore: () => state.app }))
vi.mock('@/composables/useBatchImageAccess', () => ({ useBatchImageAccess: () => ({ canUseBatchImage: state.batch, refreshBatchImageAccess: vi.fn() }) }))
vi.mock('@/api/supportChat', () => ({ default: { unreadCount: async () => 0, adminUnreadCount: async () => 0 } }))
vi.mock('@/api/lottery', () => ({ default: { getCurrent: async () => ({ enabled: false }) } }))
vi.mock('@/components/common/VersionBadge.vue', () => ({ default: { template: '<span />' } }))
vi.mock('vue-router', () => ({ useRoute: () => ({ path: '/admin/settings' }), useRouter: () => ({ push: vi.fn() }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

let sidebar: VueWrapper | undefined
let panel: VueWrapper | undefined
beforeEach(() => {
  state.auth.isAdmin = true; state.auth.isSimpleMode = false; state.batch.value = false
  state.app.cachedPublicSettings = {
    channel_monitor_enabled: true, available_channels_enabled: false, payment_enabled: false,
    subscription_enabled: false, hide_user_subscriptions_menu: true, affiliate_enabled: true,
    balance_low_notify_enabled: true, mcp_enabled: false, hidden_user_menu_items: [],
    custom_menu_items: [
      { id: 'backup', label: '备用充值（微信）', visibility: 'user', sort_order: 2, url: 'https://example.com', icon_svg: '' },
      { id: 'internal', label: 'Internal', visibility: 'admin', sort_order: 0, url: 'https://example.com', icon_svg: '' },
      { id: 'recharge', label: '充值【0手续费】', visibility: 'user', sort_order: 1, url: 'https://example.com', icon_svg: '' },
    ],
  }
})
afterEach(() => { sidebar?.unmount(); panel?.unmount(); sidebar = undefined; panel = undefined })
async function render() {
  const global = { stubs: { RouterLink: { props: ['to'], template: '<a :href="to"><slot /></a>' } } }
  sidebar = mount(AppSidebar, { global })
  panel = mount(UserMenuVisibilitySettings, { props: { modelValue: [] }, global })
  await panel.get('button').trigger('click'); await flushPromises()
}
function personalLinks() { return sidebar!.findAll('nav a').filter(link => !String(link.attributes('href')).startsWith('/admin')) }
function options() { return panel!.findAll<HTMLInputElement>('input[data-menu-path]') }

describe('settings and sidebar use the same available user menu source', () => {
  it('matches the reported sidebar names and order without disabled built-in entries', async () => {
    await render()
    expect(options().map(item => item.attributes('data-menu-path'))).toEqual(personalLinks().map(link => link.attributes('href')))
    expect(options().map(item => item.element.parentElement?.textContent?.trim().replace('userMenu.required', '').trim())).toEqual(personalLinks().map(link => link.text()))
    for (const id of ['batch-image', 'mcp', 'available-channels', 'subscriptions', 'purchase', 'orders']) expect(panel!.find('input[data-menu-id="' + id + '"]').exists()).toBe(false)
    expect(panel!.get<HTMLInputElement>('input[data-menu-id=profile]').element.disabled).toBe(true)
    expect(options().slice(-2).map(item => item.attributes('data-menu-id'))).toEqual(['custom:recharge', 'custom:backup'])
  })
  it('updates both surfaces for feature access and billing labels', async () => {
    await render()
    state.batch.value = true
    Object.assign(state.app.cachedPublicSettings, { mcp_enabled: true, payment_enabled: true, subscription_enabled: false })
    await flushPromises()
    expect(options().map(item => item.attributes('data-menu-path'))).toEqual(personalLinks().map(link => link.attributes('href')))
    expect(panel!.get('input[data-menu-id=purchase]').element.parentElement?.textContent).toContain('nav.recharge')
    expect(sidebar!.get('a[href="/purchase"]').text()).toBe('nav.recharge')
    expect(panel!.find('input[data-menu-id=mcp]').exists()).toBe(true)
    expect(panel!.find('input[data-menu-id=batch-image]').exists()).toBe(true)
  })
  it('keeps hidden built-in and custom entries recoverable without removing their pages', async () => {
    await render()
    await panel!.get('input[data-menu-id="custom:recharge"]').setValue(false)
    expect(panel!.emitted('update:modelValue')?.[0]).toEqual([['custom:recharge']])
    const hidden = ['lottery', 'custom:recharge']
    state.app.cachedPublicSettings.hidden_user_menu_items = hidden
    await panel!.setProps({ modelValue: hidden }); await flushPromises()
    expect(sidebar!.find('a[href="/custom/recharge"]').exists()).toBe(false)
    expect(sidebar!.find('a[href="/lottery"]').exists()).toBe(false)
    expect(panel!.get<HTMLInputElement>('input[data-menu-id="custom:recharge"]').element.checked).toBe(false)
    expect(panel!.get<HTMLInputElement>('input[data-menu-id=lottery]').element.checked).toBe(false)
    expect(state.app.cachedPublicSettings.custom_menu_items).toHaveLength(3)
  })
  it('updates the shared candidates for simple mode', async () => {
    await render()
    state.auth.isSimpleMode = true; await flushPromises()
    for (const id of ['usage', 'redeem', 'affiliate', 'lottery']) expect(panel!.find('input[data-menu-id="' + id + '"]').exists()).toBe(false)
    expect(panel!.find('input[data-menu-id=profile]').exists()).toBe(true)
  })
})
