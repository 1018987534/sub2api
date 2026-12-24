import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import IntelligenceDegradedPanel from '../IntelligenceDegradedPanel.vue'
import { getIntelligenceDegradedHistory, type IntelligenceRecord } from '@/api/intelligence'

vi.mock('@/api/intelligence', () => ({ getIntelligenceDegradedHistory: vi.fn() }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))

const config = { group_id: 7, version: 1, enabled: true, interval_minutes: 10, model: 'gpt-6.3-astra', reasoning_effort: 'low' as const, protocol: 'responses' as const, prompt: '', timeout_seconds: 900, api_key_id: 1, match_mode: 'exact' as const, expected: [], updated_by: 1, detector: 'dubias-v1' as const }
const record: IntelligenceRecord = {
  id: 55, group_id: 7, group_name: 'fixture-group', account_id: 88, account_name: 'fixture-account', paused: true,
  checked_at: '2026-12-25T00:00:00Z', duration_ms: 45000, status: 'degraded', config,
  fingerprint: { detector: 'dubias-v1', sdk_revision: 'fixture', data_sha256: 'fixture', built_at: '2026-12-24T00:00:00Z', expected_model: config.model, reason: 'unscorable_answers', samples: [1, 2, 3].map(i => ({ prompt: 'sample ' + i, answer: i === 3 ? '1, 2' : '1, 2, 3', expected_count: 300, account_id: 88, account_name: 'fixture-account', observed_numbers: i === 3 ? 2 : 3 })), analysis: { probability: null, used_outputs: 2, results: [], diagnostics: [{ index: 2, parsed_numbers: 2, minimum_numbers: 165, accepted: false }] } }
}

beforeEach(() => { vi.resetAllMocks(); vi.mocked(getIntelligenceDegradedHistory).mockResolvedValue({ items: [record], has_more: true, server_time: '2026-12-25T00:01:00Z' }) })

describe('degraded transition admin history', () => {
  it('shows a transition, opens its triggering sample evidence, pages all events, and refreshes', async () => {
    const wrapper = mount(IntelligenceDegradedPanel, { global: { stubs: { BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /></div>' } } } })
    await flushPromises()
    expect(wrapper.get('[aria-label="进入降智记录"]').text()).toContain('fixture-account')
    expect(wrapper.get('[aria-label="进入降智记录"]').text()).toContain('三题均成功返回，回答未达到评分要求')
    expect(wrapper.text()).not.toContain('88')
    await wrapper.get('.detail-button').trigger('click')
    expect(wrapper.text()).toContain('采样 3（要求 300 个数字）')
    expect(wrapper.text()).toContain('最低要求 165 个')
    expect(wrapper.text()).toContain('已转备用')
    const earlier = wrapper.findAll('button').find(button => button.text() === '加载更早记录')!
    vi.mocked(getIntelligenceDegradedHistory).mockResolvedValueOnce({ items: [{ ...record, id: 54 }], has_more: false, server_time: '2026-12-25T00:02:00Z' })
    await earlier.trigger('click'); await flushPromises()
    expect(getIntelligenceDegradedHistory).toHaveBeenLastCalledWith(55, expect.any(AbortSignal))
    expect(wrapper.findAll('tbody tr')).toHaveLength(2)
    vi.mocked(getIntelligenceDegradedHistory).mockResolvedValueOnce({ items: [{ ...record, id: 55 }], has_more: false, server_time: '2026-12-25T00:03:00Z' })
    await wrapper.findAll('button').find(button => button.text().includes('刷新'))!.trigger('click'); await flushPromises()
    expect(wrapper.findAll('tbody tr')).toHaveLength(1)
    wrapper.unmount()
  })
  it('shows API errors and aborts pending reads on unmount', async () => {
    vi.mocked(getIntelligenceDegradedHistory).mockRejectedValueOnce(new Error('fixture read failed'))
    const wrapper = mount(IntelligenceDegradedPanel)
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('fixture read failed')
    const signal = vi.mocked(getIntelligenceDegradedHistory).mock.calls[0][1]!
    wrapper.unmount(); expect(signal.aborted).toBe(true)
  })
})
