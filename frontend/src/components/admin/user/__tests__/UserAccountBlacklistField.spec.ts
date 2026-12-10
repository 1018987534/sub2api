import { describe, it, expect, vi, beforeEach } from 'vitest'
import { mount, flushPromises } from '@vue/test-utils'
import UserAccountBlacklistField from '../UserAccountBlacklistField.vue'
const { list } = vi.hoisted(() => ({ list: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { list } } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
const fixture = [{ id: 11, name: 'Alpha', platform: 'openai' }, { id: 22, name: 'Beta', platform: 'gemini' }]
const mountField = (ids: number[] = []) => mount(UserAccountBlacklistField, { props: { modelValue: ids, accounts: fixture }, global: { stubs: { Icon: true } } })
describe('UserAccountBlacklistField', () => {
  beforeEach(() => { list.mockReset(); list.mockResolvedValue({ items: fixture }) })
  it('searches without credentials, binds multiple accounts and avoids duplicates', async () => {
    const wrapper = mountField([11])
    expect(wrapper.text()).toContain('Alpha')
    await wrapper.get('input').trigger('focus'); await flushPromises()
    expect(list).toHaveBeenCalledWith(1, 30, expect.objectContaining({ lite: 'true', include_scheduler_score: 'false' }), expect.objectContaining({ signal: expect.any(AbortSignal) }))
    expect(wrapper.get('[data-test=block-11]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-test=block-22]').trigger('click')
    expect(wrapper.emitted('update:modelValue')?.[0]).toEqual([[11, 22]])
    wrapper.unmount()
  })
  it('removes a missing account by its stored ID and clears all', async () => {
    const wrapper = mountField([11, 999])
    await wrapper.get('[data-test=unblock-999]').trigger('click')
    expect(wrapper.emitted('update:modelValue')?.[0]).toEqual([[11]])
    await wrapper.get('[data-test=clear-blacklist]').trigger('click')
    expect(wrapper.emitted('update:modelValue')?.[1]).toEqual([[]])
    wrapper.unmount()
  })
  it('keeps the selected bindings when search fails', async () => {
    list.mockRejectedValueOnce(new Error('offline'))
    const wrapper = mountField([11])
    await wrapper.get('input').trigger('focus'); await flushPromises()
    expect(wrapper.get('[role=alert]').text()).toContain('loadFailed')
    expect(wrapper.text()).toContain('Alpha')
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    wrapper.unmount()
  })
  it('ignores an outdated response after a newer search', async () => {
    let resolveOld!: (data: unknown) => void
    list.mockImplementationOnce(() => new Promise(resolve => { resolveOld = resolve }))
    const wrapper = mountField()
    await wrapper.get('input').trigger('focus')
    await wrapper.get('input').trigger('focus'); await flushPromises()
    resolveOld({ items: [{ id: 999, name: 'stale', platform: 'openai' }] }); await flushPromises()
    expect(wrapper.find('[data-test=block-999]').exists()).toBe(false)
    expect(wrapper.find('[data-test=block-22]').exists()).toBe(true)
    wrapper.unmount()
  })
})
