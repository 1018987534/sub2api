import { beforeEach, afterEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import DashboardOutputQuality from '../DashboardOutputQuality.vue'
import type { OutputQualitySnapshot } from '@/api/admin/dashboard'

const { getOutputQuality } = vi.hoisted(() => ({ getOutputQuality: vi.fn() }))
vi.mock('@/api/admin/dashboard', () => ({ getOutputQuality }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string, values?: object) => key + (values ? JSON.stringify(values) : '') }) }))
const snapshot = (): OutputQualitySnapshot => ({
  version: 1, scope: 'gpt_groups', group_platform: 'openai', status: 'partial', totals_available: true,
  date: '2026-12-30', timezone: 'Asia/Shanghai', updated_at: '2026-12-30T12:00:00Z',
  window_start: '2026-12-29T16:00:00Z', window_end: '2026-12-30T12:00:00Z', enabled_since: '',
  total_calls: 100, blank_calls: 2, observed_calls: 80, blank_messages: 3,
  unmatched_blank_calls: 0, telemetry_dropped: 0, telemetry_write_errors: 0,
  accounts: [
    { account_id: 1, account: 'gpt-account', total_calls: 90, blank_calls: 2, observed_calls: 75, blank_messages: 3, last_blank_at: '2026-12-30T11:00:00Z', unmatched_blank_calls: 0 },
    { account_id: 2, account: 'zero-blank', total_calls: 10, blank_calls: 0, observed_calls: 5, blank_messages: 0, last_blank_at: null, unmatched_blank_calls: 0 }
  ]
})
describe('DashboardOutputQuality', () => {
  beforeEach(() => { vi.useFakeTimers(); vi.clearAllMocks(); vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible'); getOutputQuality.mockResolvedValue(snapshot()) })
  afterEach(() => { vi.useRealTimers(); vi.restoreAllMocks() })
  it('shows scoped counts, zero-blank accounts and no account action', async () => {
    const wrapper = mount(DashboardOutputQuality); await flushPromises()
    expect(wrapper.get('[data-testid="quality-blank"]').text()).toBe('2')
    expect(wrapper.get('[data-testid="quality-total"]').text()).toBe('100')
    expect(wrapper.get('[data-testid="quality-observed"]').text()).toBe('80')
    expect(wrapper.findAll('[data-testid="quality-account"]')).toHaveLength(2)
    expect(wrapper.text()).toContain('zero-blank')
    expect(wrapper.findAll('button')).toHaveLength(1)
    expect(wrapper.text()).toContain('outputQuality.scope')
    wrapper.unmount()
  })
  it('separates new coverage, tool-only calls and legacy gaps', async () => {
    const s=snapshot()
    s.non_text_calls=20
    s.current_detector={since:'2026-12-30T10:00:00Z',total_calls:60,observed_calls:59}
    s.coverage_gaps={legacy_partial:18,missing_terminal:1,no_telemetry:1}
    getOutputQuality.mockResolvedValue(s)
    const wrapper=mount(DashboardOutputQuality);await flushPromises()
    expect(wrapper.get('[data-testid="quality-current"]').text()).toContain('"observed":59,"total":60')
    expect(wrapper.get('[data-testid="quality-gaps"]').text()).toContain('outputQuality.gaps.legacy：18')
    expect(wrapper.text()).toContain('outputQuality.nonText{"count":20}')
    expect(wrapper.get('[data-testid="quality-observed"]').text()).toBe('80')
    wrapper.unmount()
  })
  it('shows text gaps per account without mixing them into blank or observed calls', async () => {
    const s = snapshot()
    s.text_gap_calls = 7
    s.accounts[0]!.text_gap_calls = 7
    s.accounts[1]!.text_gap_calls = 0
    s.coverage_gaps = { missing_text_terminal: 7, no_telemetry: 13 }
    getOutputQuality.mockResolvedValue(s)
    const wrapper = mount(DashboardOutputQuality); await flushPromises()
    expect(wrapper.get('[data-testid="quality-text-gap"]').text()).toBe('7')
    expect(wrapper.findAll('[data-testid="quality-account-text-gap"]').map(row => row.text())).toEqual(['7', '0'])
    expect(wrapper.get('[data-testid="quality-blank"]').text()).toBe('2')
    expect(wrapper.get('[data-testid="quality-observed"]').text()).toBe('80')
    expect(wrapper.get('[role="status"]').text()).toContain('outputQuality.textGapNote')
    expect(wrapper.get('[data-testid="quality-gaps"]').text()).toContain('outputQuality.gaps.incomplete：7')
    wrapper.unmount()
  })
  it('does not invent a zero text-gap count for a legacy snapshot', async () => {
    const wrapper = mount(DashboardOutputQuality); await flushPromises()
    expect(wrapper.get('[data-testid="quality-text-gap"]').text()).toBe('—')
    wrapper.unmount()
  })
  it('does not turn missing coverage into zero blanks', async () => {
    const s = snapshot(); s.observed_calls = 0; s.blank_calls = 0; s.accounts[0]!.observed_calls = 0
    getOutputQuality.mockResolvedValue(s)
    const wrapper = mount(DashboardOutputQuality); await flushPromises()
    expect(wrapper.get('[data-testid="quality-blank"]').text()).toBe('—')
    expect(wrapper.get('[data-testid="quality-total"]').text()).toBe('100')
    wrapper.unmount()
  })
  it('keeps previous numbers when refresh fails', async () => {
    const wrapper = mount(DashboardOutputQuality); await flushPromises()
    getOutputQuality.mockRejectedValueOnce(new Error('offline'))
    await wrapper.get('[data-testid="quality-refresh"]').trigger('click'); await flushPromises()
    expect(wrapper.get('[data-testid="quality-blank"]').text()).toBe('2')
    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    wrapper.unmount()
  })
  it('rejects a non-GPT snapshot', async () => {
    getOutputQuality.mockResolvedValue({ ...snapshot(), scope: 'all_groups' })
    const wrapper = mount(DashboardOutputQuality); await flushPromises()
    expect(wrapper.get('[data-testid="quality-blank"]').text()).toBe('—')
    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    wrapper.unmount()
  })
  it('does not stack requests and pauses polling while hidden', async () => {
    const wrapper = mount(DashboardOutputQuality); await flushPromises()
    const visible = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    await vi.advanceTimersByTimeAsync(120_000)
    expect(getOutputQuality).toHaveBeenCalledTimes(1)
    visible.mockReturnValue('visible')
    await vi.advanceTimersByTimeAsync(60_000)
    expect(getOutputQuality).toHaveBeenCalledTimes(2)
    wrapper.unmount()
    await vi.advanceTimersByTimeAsync(120_000)
    expect(getOutputQuality).toHaveBeenCalledTimes(2)
  })
  it('aborts a pending request on unmount', async () => {
    getOutputQuality.mockImplementation(() => new Promise(() => {}))
    const wrapper = mount(DashboardOutputQuality)
    const signal = getOutputQuality.mock.calls[0]![0] as AbortSignal
    wrapper.unmount()
    expect(signal.aborted).toBe(true)
  })
  it('shows unmatched blanks separately from the principal count', async () => {
    getOutputQuality.mockResolvedValue({ ...snapshot(), unmatched_blank_calls: 9 })
    const wrapper = mount(DashboardOutputQuality); await flushPromises()
    expect(wrapper.get('[data-testid="quality-blank"]').text()).toBe('2')
    expect(wrapper.text()).toContain('"count":9')
    wrapper.unmount()
  })
})
