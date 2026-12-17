import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import type { Account } from '@/types'
const api = vi.hoisted(() => ({ set: vi.fn(), sync: vi.fn(), error: vi.fn(), success: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { put: vi.fn(), post: vi.fn() } }))
vi.mock('@/api/admin/accountModelSync', async () => ({
  ...await vi.importActual<typeof import('@/api/admin/accountModelSync')>('@/api/admin/accountModelSync'),
  setAutomaticModelSync: api.set, applyUpstreamModels: api.sync
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: api.error, showSuccess: api.success }) }))
import Controls from '../AccountModelSyncControls.vue'
const account = (extra = {}): Account => ({ id: 7, name: 'fixture', type: 'apikey', platform: 'deepseek', credentials: { model_mapping: { old: 'old' } }, extra } as unknown as Account)
beforeEach(() => vi.clearAllMocks())
describe('upstream model following controls', () => {
  it('defaults associated accounts on and saves an explicit off immediately', async () => {
    const original = account({ manual_supplier_id: '2' })
    api.set.mockResolvedValue(account({ manual_supplier_id: '2', upstream_model_sync_enabled: false }))
    const wrapper = mount(Controls, { props: { account: original } })
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('true')
    await wrapper.get('[role="switch"]').trigger('click'); await flushPromises()
    expect(api.set).toHaveBeenCalledWith(7, false)
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('false')
    expect(wrapper.emitted('updated')).toHaveLength(1)
  })
  it('persists a manual sync and publishes the updated model list', async () => {
    const result = { ...account(), credentials: { model_mapping: { new: 'new' } } }
    api.sync.mockResolvedValue(result)
    const wrapper = mount(Controls, { props: { account: account() } })
    await wrapper.get('button:not([role])').trigger('click'); await flushPromises()
    expect(api.sync).toHaveBeenCalledWith(7)
    expect(wrapper.emitted('synced')?.[0]).toEqual([result])
  })
  it('keeps existing state on failure and ignores a response after switching accounts', async () => {
    api.set.mockRejectedValueOnce(new Error('offline'))
    const wrapper = mount(Controls, { props: { account: account({manual_supplier_id: '2'}) } })
    await wrapper.get('[role="switch"]').trigger('click'); await flushPromises()
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('true')
    expect(api.error).toHaveBeenCalled()
    await wrapper.setProps({ account: account() })
    let finish!: (value: Account) => void
    api.sync.mockReturnValue(new Promise<Account>(resolve => { finish = resolve }))
    await wrapper.get('button:not([role])').trigger('click')
    await wrapper.setProps({ account: {...account(), id: 8} })
    finish(account()); await flushPromises()
    expect(wrapper.emitted('synced')).toBeUndefined()
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('false')
  })
  it('does not present a saved model count or stale query result in live mode', () => {
    const original = account({ upstream_model_sync_enabled: true, upstream_model_sync: { status: 'failed', last_success_at: '2026-12-11T11:20:44Z' } })
    const wrapper = mount(Controls, { props: { account: original } })
    expect(wrapper.text()).not.toContain('upstreamSuppliers.modelCount')
    expect(wrapper.text()).not.toContain('upstreamSuppliers.modelSyncFailed')
    expect(wrapper.text()).not.toContain('upstreamSuppliers.modelsSyncedAt')
    expect(wrapper.text()).toContain('upstreamSuppliers.autoModelsHint')
  })
  it('hides controls for OAuth accounts', () => {
    const wrapper = mount(Controls, { props: { account: {...account(), type: 'oauth'} as Account } })
    expect(wrapper.find('[role="switch"]').exists()).toBe(false)
  })
  it.each(['anthropic', 'gemini', 'grok', 'kimi', 'zhipu', 'deepseek', 'minimax'])('uses live following without a sync button for %s', (platform) => {
    const wrapper = mount(Controls, { props: { account: { ...account({ upstream_model_sync_enabled: true }), platform } as Account } })
    expect(wrapper.get('[role="switch"]').attributes('aria-checked')).toBe('true')
    expect(wrapper.find('button:not([role])').exists()).toBe(false)
    expect(wrapper.text()).toContain('upstreamSuppliers.autoModelsHint')
    expect(api.sync).not.toHaveBeenCalled()
  })
  it('shows GPT periodic sync, saved count, failure state and Sync now while enabled', async () => {
    const original = { ...account({ upstream_model_sync_enabled: true, upstream_model_sync: { status: 'failed', model_count: 8, last_success_at: '2026-12-17T07:00:00Z' } }), platform: 'openai' } as Account
    api.sync.mockResolvedValue(original)
    const wrapper = mount(Controls, { props: { account: original } })
    expect(wrapper.text()).toContain('upstreamSuppliers.scheduledModels')
    expect(wrapper.text()).toContain('upstreamSuppliers.scheduledModelsHint')
    expect(wrapper.text()).toContain('upstreamSuppliers.modelCount')
    expect(wrapper.get('[role="status"]').text()).toContain('upstreamSuppliers.modelSyncFailed')
    await wrapper.get('button:not([role])').trigger('click'); await flushPromises()
    expect(api.sync).toHaveBeenCalledWith(7)
  })
})
