import { mount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import UserMenuVisibilitySettings from '../UserMenuVisibilitySettings.vue'
import { resolveUserMenuOptions } from '@/utils/userMenuVisibility'
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/composables/useUserMenuOptions', async () => {
  const { computed } = await import('vue')
  const { resolveUserMenuOptions } = await import('@/utils/userMenuVisibility')
  return { useUserMenuOptions: () => computed(() => resolveUserMenuOptions({
    availability: { batchImage: false, availableChannels: false, monitor: true, subscriptions: false, payment: false, affiliate: true, lottery: true, balanceNotifications: true, mcp: false },
    simpleMode: false, customMenuItems: [], translate: key => key, purchaseLabel: 'nav.recharge',
  })) }
})
describe('UserMenuVisibilitySettings', () => {
  it('edits known user menus and restores default visibility', async () => {
    const view = mount(UserMenuVisibilitySettings, { props: { modelValue: ['lottery'] } })
    expect(view.findAll('input')).toHaveLength(0)
    await view.get('button').trigger('click')
    expect(view.findAll('input')).toHaveLength(11)
    expect(view.find('input[data-menu-id=mcp]').exists()).toBe(false)
    expect(view.find('input[data-menu-id=batch-image]').exists()).toBe(false)
    const profile = view.get<HTMLInputElement>('input[data-menu-id=profile]')
    expect(profile.element.checked).toBe(true)
    expect(profile.element.disabled).toBe(true)
    expect((view.get('input[data-menu-id=lottery]').element as HTMLInputElement).checked).toBe(false)
    await view.get('input[data-menu-id=feedback]').setValue(false)
    expect(view.emitted('update:modelValue')?.[0]).toEqual([['feedback', 'lottery']])
    await view.setProps({ modelValue: ['feedback', 'lottery'] })
    await view.get('input[data-menu-id=lottery]').setValue(true)
    expect(view.emitted('update:modelValue')?.[1]).toEqual([['feedback']])
    await view.findAll('button')[1].trigger('click')
    expect(view.emitted('update:modelValue')?.[2]).toEqual([[]])
    expect(view.text()).toContain('userMenu.saveHint')
  })
})

describe('shared sidebar menu resolution', () => {
  const allFeatures = { batchImage: true, availableChannels: true, monitor: true, subscriptions: true, payment: true, affiliate: true, lottery: true, balanceNotifications: true, mcp: true }
  const base = { availability: allFeatures, simpleMode: false, customMenuItems: [], translate: (key: string) => key, purchaseLabel: '充值' }
  it('uses the sidebar order, billing label, and sorted user-only custom entries', () => {
    const options = resolveUserMenuOptions({ ...base, customMenuItems: [
      { id: 'later', label: '备用充值（微信）', visibility: 'user', sort_order: 2, url: 'https://example.com', icon_svg: '' },
      { id: 'admin', label: 'Internal', visibility: 'admin', sort_order: 0, url: 'https://example.com', icon_svg: '' },
      { id: 'first', label: '充值【0手续费】', visibility: 'user', sort_order: 1, url: 'https://example.com', icon_svg: '' },
    ] })
    expect(options.map(item => item.id)).toEqual(['keys', 'batch-image', 'usage', 'available-channels', 'monitor', 'subscriptions', 'purchase', 'orders', 'redeem', 'affiliate', 'lottery', 'profile', 'balance-notifications', 'feedback', 'support', 'image-studio', 'mcp', 'custom:first', 'custom:later'])
    expect(options.find(item => item.id === 'purchase')?.label).toBe('充值')
    expect(options.find(item => item.id === 'profile')?.fixed).toBe(true)
  })
  it.each(Object.keys(allFeatures))('omits unavailable feature %s rather than offering a misleading show toggle', feature => {
    const options = resolveUserMenuOptions({ ...base, availability: { ...allFeatures, [feature]: false } })
    const ids: Record<string, string[]> = { batchImage: ['batch-image'], availableChannels: ['available-channels'], monitor: ['monitor'], subscriptions: ['subscriptions'], payment: ['purchase', 'orders'], affiliate: ['affiliate'], lottery: ['lottery'], balanceNotifications: ['balance-notifications'], mcp: ['mcp'] }
    for (const id of ids[feature]) expect(options.some(item => item.id === id)).toBe(false)
  })
  it('applies simple mode without dropping fixed account access', () => {
    const ids = resolveUserMenuOptions({ ...base, simpleMode: true }).map(item => item.id)
    expect(ids).toEqual(['keys', 'available-channels', 'monitor', 'profile', 'balance-notifications', 'feedback', 'support', 'image-studio', 'mcp'])
  })
})
