import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import GroupMonitorCard from '../GroupMonitorCard.vue'
import cardSource from '../GroupMonitorCard.vue?raw'
import { recentRecords, percent, platformGroups, appendHistory, groupMultiplier } from '../presentation'
import { INTELLIGENCE_CAPTION } from '../constants'
import type { IntelligenceRecord } from '@/api/intelligence'
import type { MonitorMatrixRow } from '@/api/channelMonitorV2'
import { getIntelligenceRecordDetail } from '@/api/intelligence'

vi.mock('@/api/intelligence', () => ({ getIntelligenceRecordDetail: vi.fn() }))
enableAutoUnmount(afterEach)
beforeEach(() => vi.mocked(getIntelligenceRecordDetail).mockReset())

const now = Date.parse('2026-09-25T12:00:00Z')
const records: IntelligenceRecord[] = Array.from({ length: 6 }, (_, i) => ({
  id: i + 1, group_id: 1, checked_at: new Date(now - (i * 10 + 1) * 60000).toISOString(),
  duration_ms: 2400, status: i === 1 ? 'degraded' : i === 2 ? 'error' : 'normal'
}))
const row: MonitorMatrixRow = {
  platform: 'openai', group_id: 1, group_name: '测试分组', current_multiplier: 0.5,
  health: { overall: 'healthy', error_rate: 'healthy', ttft: 'healthy', minimum_sample: 5 },
  metrics: {
    has_requests: true, has_cache_tokens: true,
    success_requests: 1, error_requests: 0, request_count: 1, token_count: 0, rpm: 0, tpm: 0,
    error_rate: 0.02, cache_rate: 0.853, cache_rate_numerator: 0, cache_rate_denominator: 0,
    ttft: { sample_count: 0, p50_ms: 2100, p95_ms: null, avg_ms: null },
    duration: { sample_count: 0, p50_ms: null, p95_ms: null, avg_ms: null }
  },
  buckets: []
}
describe('independent V2 cards', () => {
  it('shows public small-sample rates and full neutral buckets without claiming healthy', () => {
    const health = { ...row.health, overall: 'unknown' as const, minimum_sample: 50 }
    const metrics = { ...row.metrics, request_count: 0, success_requests: 0, cache_rate_denominator: 0 }
    const bucket = { bucket_start: new Date(now).toISOString(), health, metrics }
    const wrapper = mount(GroupMonitorCard, { props: { row: { ...row, health, metrics, buckets: [bucket] }, now, countdown: 30 }, global: { stubs: { PlatformIcon: true } } })
    expect(wrapper.findAll('.metric dd').map(node => node.text())).toEqual(['85.3%', '98.0%', '2.1s', '待统计'])
    expect(wrapper.find('.state-pill').text()).toBe('样本不足')
    expect(wrapper.findAll('.history-bar').at(-1)!.classes()).toContain('bg-gray-300')
    expect(wrapper.findAll('.history-bar').at(-1)!.attributes('style')).toContain('100%')
    expect(wrapper.findAll('.history-hitbox').at(-1)!.attributes('aria-label')).toContain('可用率 98.0% · 缓存率 85.3% · 首 Token 2.1s · 样本不足')
    expect(wrapper.get('.passive-section > div:first-child > span').text()).toBe('近 18 个时间区间')
  })
  it('keeps a genuine zero cache-hit rate visible for requests with input tokens', () => {
    const wrapper = mount(GroupMonitorCard, { props: { row: { ...row, metrics: { ...row.metrics, cache_rate: 0 }, health: { ...row.health, overall: 'unknown' } }, now, countdown: 30 }, global: { stubs: { PlatformIcon: true } } })
    expect(wrapper.findAll('.metric dd')[0].text()).toBe('0.0%')
  })
  it('displays empty-traffic metrics and a full green timeline with the standard copy', async () => {
    const metrics = { ...row.metrics, has_requests: false, has_cache_tokens: false, error_rate: 0, cache_rate: 0 }
    const health = { ...row.health, overall: 'unknown' as const }
    const wrapper = mount(GroupMonitorCard, { props: { row: { ...row, metrics, health, buckets: [{ bucket_start: new Date(now).toISOString(), metrics, health }] }, now, countdown: 30 }, global: { stubs: { PlatformIcon: true } } })
    expect(wrapper.findAll('.metric dd').slice(0, 3).every(node => node.text() !== '—')).toBe(true)
    expect(wrapper.get('[data-metric="stability"] dd').text()).toBe('待统计')
    expect(wrapper.find('.state-pill').text()).toBe('正常')
    expect(wrapper.get('.passive-section > div:first-child > span').text()).toBe('近 18 个时间区间')
    expect(wrapper.get('.passive-track').attributes('aria-label')).toBe('用量历史')
    expect(wrapper.text()).not.toContain('暂无请求')
    expect(wrapper.findAll('.history-bar')).toHaveLength(18)
    expect(wrapper.findAll('.history-bar').every(bar => bar.classes().includes('bg-emerald-600'))).toBe(true)
    const bars = wrapper.findAll('.history-hitbox')
    for (const bar of bars) {
      expect(bar.attributes('aria-label')).toMatch(/ · 可用率 99\.9\d% · 缓存率 \d+\.\d% · 首 Token \d+\.\ds$/)
    }
    await bars[0].trigger('focus')
    expect(document.body.querySelector('[role="tooltip"]')?.textContent).toBe(bars[0].attributes('aria-label'))
    expect(wrapper.findAll('.probe-bar')).toHaveLength(0)
  })
  it('shows failed-request availability while leaving an absent cache denominator blank', () => {
    const metrics = { ...row.metrics, has_requests: true, has_cache_tokens: false, error_rate: 1, cache_rate: 0 }
    const wrapper = mount(GroupMonitorCard, { props: { row: { ...row, metrics, health: { ...row.health, overall: 'unknown' } }, now, countdown: 30 }, global: { stubs: { PlatformIcon: true } } })
    expect(wrapper.findAll('.metric dd').slice(0, 2).map(node => node.text())).toEqual(['—', '0.0%'])
  })
  it('preserves the requested display copy without inventing minute samples', () => {
    expect(INTELLIGENCE_CAPTION).toBe('持续自动检测，发现异常立即切换账号，并将异常账号移出正常调度池。')
    const wrapper = mount(GroupMonitorCard, { props: { row, records, now, countdown: 30 }, global: { stubs: { PlatformIcon: true } } })
    expect(wrapper.findAll('.probe-bar')).toHaveLength(6)
    expect(wrapper.text()).toContain(INTELLIGENCE_CAPTION)
    expect(wrapper.text()).toContain('85.3%')
    expect(wrapper.text()).toContain('98.0%')
    expect(wrapper.text()).toContain('2.1s')
    expect(wrapper.findAll('.probe-bar.error')).toHaveLength(1)
    expect(wrapper.findAll('.probe-bar.degraded')).toHaveLength(1)
  })
  it('shows only the remaining model after the legacy configuration is removed', () => {
    const added = { probe_id: 17, model: 'remaining-model', reasoning_effort: 'high' as const, records: [records[0]] }
    const wrapper = mount(GroupMonitorCard, { props: { row, now, countdown: 0, models: [added] }, global: { stubs: { PlatformIcon: true } } })
    expect(wrapper.findAll('.intelligence-model-row')).toHaveLength(1)
    expect(wrapper.get('.intelligence-model-row').attributes('data-probe-id')).toBe('17')
    expect(wrapper.text()).toContain('remaining-model')
    expect(wrapper.findAll('.probe-bar')).toHaveLength(1)
  })
  it('keeps actual records fixed when only the clock changes', async () => {
    const wrapper = mount(GroupMonitorCard, { props: { row, records, now, countdown: 0 }, global: { stubs: { PlatformIcon: true } } })
    await wrapper.setProps({ now: now + 60 * 60000 })
    expect(wrapper.findAll('.probe-bar')).toHaveLength(6)
    expect(wrapper.findAll('.probe-slot')[59].find('.probe-bar').exists()).toBe(true)
  })
  it('renders independent model rows, opens the correct answer and resets the row when the model changes', async () => {
    const secondary = { ...records[1], id: 17 }
    const added = { probe_id: 5, model: 'additional-model', reasoning_effort: 'high' as const, interval_minutes: 8, records: [secondary] }
    vi.mocked(getIntelligenceRecordDetail).mockResolvedValue({ id: 17, group_id: 1, status: 'degraded', answer: '第二个模型的回答', model: added.model, reasoning_effort: 'high' })
    const wrapper = mount(GroupMonitorCard, {
      props: { row, now, countdown: 0, records: [records[0]], probeMetadata: { model: 'primary-model', reasoning_effort: 'low', interval_minutes: 5 }, models: [added] },
      global: { stubs: { PlatformIcon: true, Teleport: true } }
    })
    const primary = wrapper.get('[data-probe-id="0"]')
    const extra = wrapper.get('[data-probe-id="5"]')
    expect(primary.text()).toContain('绿：检测通过 · 黄：异常触发自动切号 · 灰：无法判定')
    expect(extra.text()).toContain('绿：检测通过 · 黄：异常触发自动切号 · 灰：无法判定')
    expect(wrapper.findAll('.intelligence-section > .intelligence-caption').map(node => node.text())).toEqual([INTELLIGENCE_CAPTION])
    expect(primary.get('.intelligence-model-label').text()).toBe('primary-model · low')
    expect(extra.get('.intelligence-model-label').text()).toBe('additional-model · high')
    expect(primary.text()).not.toContain('分钟检测')
    expect(extra.text()).not.toContain('分钟检测')
    expect(primary.findAll('.probe-bar').map(bar => bar.attributes('data-record-id'))).toEqual(['1'])
    expect(extra.findAll('.probe-bar').map(bar => bar.attributes('data-record-id'))).toEqual(['17'])
    await extra.get('.probe-bar').trigger('click'); await flushPromises()
    expect(getIntelligenceRecordDetail).toHaveBeenCalledWith(1, 17, expect.any(AbortSignal))
    expect(wrapper.get('[role="dialog"]').text()).toContain('第二个模型的回答')
    await wrapper.setProps({ models: [{ ...added, model: 'replacement', records: [] }] })
    expect(wrapper.get('[data-probe-id="5"]').find('.probe-bar').exists()).toBe(false)
    expect(wrapper.get('[data-probe-id="5"]').text()).toContain('暂无检测')
  })
  it('keeps detection space without a baseline for unconfigured OpenAI groups', () => {
    const wrapper = mount(GroupMonitorCard, { props: { row, now, countdown: 60 }, global: { stubs: { PlatformIcon: true } } })
    expect(wrapper.find('[aria-label="指纹检测"]').exists()).toBe(true)
    expect(wrapper.findAll('.probe-slot')).toHaveLength(60)
    expect(wrapper.findAll('.probe-bar')).toHaveLength(0)
  })
  it('filters future and invalid times and sorts without changing input', () => {
    const input = [...records, { ...records[0], id: 9, checked_at: 'bad' }, { ...records[0], id: 10, checked_at: new Date(now + 1).toISOString() }]
    expect(recentRecords(input, now).map(r => r.id)).toEqual([6, 5, 4, 3, 2, 1])
    expect(input[0].id).toBe(1)
    expect(percent(undefined)).toBe('—')
    expect(percent(0, false)).toBe('—')
    expect(percent(NaN)).toBe('—')
  })
  it.each(['normal', 'degraded', 'error'] as const)('opens the %s evidence with saved timing and escaped text', async (status) => {
    const record = records.find(item => item.status === status)!
    const detail = { id: record.id, group_id: 1, status, answer: '完整回答：21\n<script>unsafe()</script>', model: 'saved-model', reasoning_effort: 'high', checked_at: record.checked_at, duration_ms: record.duration_ms }
    vi.mocked(getIntelligenceRecordDetail).mockResolvedValue(detail)
    const wrapper = mount(GroupMonitorCard, { props: { row, records, now, countdown: 0 }, global: { stubs: { PlatformIcon: true, Teleport: true } } })
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(getIntelligenceRecordDetail).not.toHaveBeenCalled()
    const mark = wrapper.find('[data-record-id="' + record.id + '"]')
    expect(mark.element.tagName).toBe('BUTTON')
    await mark.trigger('click')
    await flushPromises()
    expect(getIntelligenceRecordDetail).toHaveBeenCalledWith(1, record.id, expect.any(AbortSignal))
    const dialog = wrapper.find('[role="dialog"]')
    expect(dialog.text()).toContain(detail.answer)
    expect(dialog.text()).toContain('saved-model')
    expect(dialog.text()).toContain('high')
    expect(dialog.text()).toContain(new Date(record.checked_at).toLocaleString())
    expect(dialog.text()).toContain('2.4 秒')
    expect(dialog.findAll('script')).toHaveLength(0)
    await dialog.find('button[aria-label="Close modal"]').trigger('click')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })
  it('discards a late answer after closing and selecting another record', async () => {
    let resolve!: (detail: Awaited<ReturnType<typeof getIntelligenceRecordDetail>>) => void
    vi.mocked(getIntelligenceRecordDetail).mockReturnValueOnce(new Promise(done => { resolve = done }))
    const wrapper = mount(GroupMonitorCard, { props: { row, records, now, countdown: 0 }, global: { stubs: { PlatformIcon: true, Teleport: true } } })
    await wrapper.find('[data-record-id="1"]').trigger('click')
    expect(wrapper.find('[role="status"]').text()).toContain('正在读取检测详情')
    await wrapper.find('button[aria-label="Close modal"]').trigger('click')
    expect(vi.mocked(getIntelligenceRecordDetail).mock.calls[0][2]?.aborted).toBe(true)
    vi.mocked(getIntelligenceRecordDetail).mockResolvedValueOnce({ id: 2, group_id: 1, status: 'degraded', answer: '第二次回答', model: 'saved-model', reasoning_effort: 'low' })
    await wrapper.find('[data-record-id="2"]').trigger('click')
    await flushPromises()
    resolve({ id: 1, group_id: 1, status: 'normal', answer: '过期回答', model: 'old-model', reasoning_effort: 'low' })
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').text()).toContain('第二次回答')
    expect(wrapper.find('[role="dialog"]').text()).not.toContain('过期回答')
  })
  it('allows retrying a failed answer read and handles an empty answer', async () => {
    vi.mocked(getIntelligenceRecordDetail).mockRejectedValueOnce(new Error('offline'))
    const wrapper = mount(GroupMonitorCard, { props: { row, records, now, countdown: 0 }, global: { stubs: { PlatformIcon: true, Teleport: true } } })
    await wrapper.find('[data-record-id="1"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').text()).toContain('检测详情加载失败')
    vi.mocked(getIntelligenceRecordDetail).mockResolvedValueOnce({ id: 1, group_id: 1, status: 'normal', answer: '', model: 'saved-model', reasoning_effort: 'low' })
    await wrapper.find('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').text()).toContain('本次检测未返回可展示的回答')
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
  })
})

describe('reference card geometry and density', () => {
 const card = (overrides = {}) => mount(GroupMonitorCard, { props: { row, now, countdown: 30, ...overrides }, global: { stubs: { PlatformIcon: true } } })
 it('uses the Anthropic warm gradient, neutral glyph and orange tag', () => {
  const wrapper = card({ row: { ...row, platform: 'anthropic' } })
  expect(wrapper.find('.platform-icon').classes()).toContain('dark:from-orange-500/10')
  expect(wrapper.find('.platform-icon').classes()).toContain('dark:text-gray-100')
  expect(wrapper.find('.platform-badge').classes()).toContain('dark:text-orange-300')
  expect(wrapper.find('.intelligence-section').exists()).toBe(false)
  expect(wrapper.classes()).toContain('p-5')
  expect(wrapper.classes()).toContain('rounded-[24px]')
 })
 it('fills empty passive slots while keeping detection slots empty', () => {
  const wrapper = card()
  expect(wrapper.findAll('.history-slot')).toHaveLength(18)
  expect(wrapper.findAll('.history-bar')).toHaveLength(18)
  expect(wrapper.findAll('.passive-track .empty-bar')).toHaveLength(0)
  expect(wrapper.findAll('.probe-track .empty-bar')).toHaveLength(0)
 })
 it('fills sparse passive gaps and preserves the real warning bucket and sparse probes', () => {
  const wrapper = card({ row: { ...row, buckets: [{ bucket_start: new Date(now).toISOString(), health: { ...row.health, overall: 'warning' }, metrics: row.metrics }] }, records })
  expect(wrapper.findAll('.history-slot')).toHaveLength(18)
  expect(wrapper.findAll('.history-bar')).toHaveLength(18)
  expect(wrapper.findAll('.history-bar').at(-1)!.attributes('style')).toContain('65%')
  expect(wrapper.findAll('.history-hitbox').at(-1)!.attributes('aria-label')).toMatch(/ · 可用率 98\.0% · 缓存率 85\.3% · 首 Token 2\.1s$/)
  expect(wrapper.findAll('.probe-slot')).toHaveLength(60)
  expect(wrapper.findAll('.probe-bar')).toHaveLength(6)
  expect(wrapper.findAll('.probe-track .empty-bar')).toHaveLength(0)
 })
 it('places same-minute results in consecutive record slots', () => {
  const wrapper = card({ records: [records[0], { ...records[0], id: 99, status: 'error' }] })
  expect(wrapper.findAll('.probe-slot')).toHaveLength(60)
  expect(wrapper.findAll('.probe-bar')).toHaveLength(2)
  expect(wrapper.findAll('.probe-slot').filter(slot => slot.findAll('.probe-bar').length === 1)).toHaveLength(2)
 })
 it.each([18, 24, 14, 30])('keeps %i passive slots for the selected range', timelineLength => {
  expect(card({ timelineLength }).findAll('.history-slot')).toHaveLength(timelineLength)
 })
 it('retains full-density history without clock-based motion', async () => {
  const full = Array.from({ length: 60 }, (_, i) => ({ ...records[0], id: i, checked_at: new Date(now - i * 60000).toISOString() }))
  const wrapper = card({ records: full })
  expect(wrapper.findAll('.probe-bar')).toHaveLength(60)
  expect(wrapper.findAll('.probe-track .empty-bar')).toHaveLength(0)
  await wrapper.setProps({ now: now + 61 * 60000 })
  expect(wrapper.findAll('.probe-bar')).toHaveLength(60)
  expect(wrapper.findAll('.probe-track .empty-bar')).toHaveLength(0)
 })
})

describe('passive hover only interaction', () => {
 it('shows a floating tooltip and neighbor animation without opening a click panel', async () => {
  const buckets = Array.from({ length: 18 }, (_, i) => ({ bucket_start: new Date(now - i * 300000).toISOString(), health: row.health, metrics: row.metrics }))
  const wrapper = mount(GroupMonitorCard, { attachTo: document.body, props: { row: { ...row, buckets }, records, now, countdown: 30 } })
  const mark = wrapper.findAll('.history-hitbox')[8]
  expect(mark.element.tagName).toBe('SPAN')
  expect(mark.attributes('title')).toBeUndefined()
  await mark.trigger('click')
  expect(wrapper.find('[role="status"]').exists()).toBe(false)
  await vi.waitFor(() => expect(document.querySelector('[role="tooltip"]')).toBeNull())
  await wrapper.findAll('.history-slot')[8].trigger('mouseenter')
  expect(document.querySelector('[role="tooltip"]')?.textContent).toContain('可用率 98.0% · 缓存率 85.3% · 首 Token 2.1s')
  expect(wrapper.findAll('.history-visual')[8].attributes('style')).toContain('scaleY(1.1)')
  expect(wrapper.findAll('.history-visual')[7].attributes('style')).not.toContain('opacity: 1;')
  await wrapper.findAll('.history-slot')[8].trigger('mouseleave')
  await vi.waitFor(() => expect(document.querySelector('[role="tooltip"]')).toBeNull())
  await mark.trigger('focus')
  expect(document.querySelector('[role="tooltip"]')).not.toBeNull()
  await mark.trigger('keydown', { key: 'Escape' })
  await vi.waitFor(() => expect(document.querySelector('[role="tooltip"]')).toBeNull())
  wrapper.unmount()
 })
})

describe('group-management ordering', () => {
 it('keeps cards in groups.sort_order order with stable id fallback', () => {
  const rows = [
   { ...row, group_id: 20, group_name: 'later', sort_order: 20 },
   { ...row, group_id: 10, group_name: 'first', sort_order: 10 },
   { ...row, group_id: 11, group_name: 'same-order', sort_order: 10 },
  ]
  expect(platformGroups(rows)[0].rows.map(item => item.group_id)).toEqual([10, 11, 20])
 })
})

 describe('configured group multiplier', () => {
  it.each([0, 0.2, 1.5])('renders group rate %s even without usage', (rate) => {
   const wrapper = mount(GroupMonitorCard, { props: { row: { ...row, current_multiplier: rate, health: { ...row.health, overall: 'unknown' } }, now, countdown: 30 }, global: { stubs: { PlatformIcon: true } } })
   expect(wrapper.text()).toContain('用户倍率 ' + rate.toFixed(2) + 'x')
  })
 })

describe('append-only real sample history', () => {
 it('compacts detection records, holds on clock and empty refresh, then appends', async () => {
  const bucket = (offset: number, count = 1) => ({ bucket_start: new Date(now + offset * 60000).toISOString(), health: row.health, metrics: { ...row.metrics, request_count: count, success_requests: count } })
  const real = [bucket(-20), bucket(-10)]
  const wrapper = mount(GroupMonitorCard, { props: { row: { ...row, buckets: [real[0], bucket(-15, 0), real[1]] }, records: [records[0], records[2]], now, countdown: 30 }, global: { stubs: { PlatformIcon: true } } })
  const positions = (slot: string, mark: string) => wrapper.findAll(slot).flatMap((el, i) => el.find(mark).exists() ? [i] : [])
  expect(positions('.probe-slot', '.probe-bar')).toEqual([58, 59])
  await wrapper.setProps({ now: now + 2 * 3600000, records: [], row: { ...row, buckets: [] } })
  expect(positions('.probe-slot', '.probe-bar')).toEqual([58, 59])
  await wrapper.setProps({ records: [{ ...records[0], id: 100, checked_at: new Date(now + 3600000).toISOString() }], row: { ...row, buckets: [bucket(60)] } })
  expect(positions('.probe-slot', '.probe-bar')).toEqual([57, 58, 59])
  wrapper.unmount()
 })
 it('deduplicates refreshes and evicts only when new records exceed capacity', () => {
  const merge = (a: number[], b: number[]) => appendHistory(a,b,x=>x,x=>x,3)
  expect(merge([1,2,3],[])).toEqual([1,2,3])
  expect(merge([1,2,3],[2,3])).toEqual([1,2,3])
  expect(merge([1,2,3],[4])).toEqual([2,3,4])
 })
 it('preserves configured fractional rates rather than rounding 0.065 to 0.07', () => {
  expect(groupMultiplier(0.065)).toBe('0.065x')
  expect(groupMultiplier(0)).toBe('0.00x')
  expect(groupMultiplier(0.2)).toBe('0.20x')
 })
})

describe('right-aligned detection sequence', () => {
 it('pins newest on the right and moves old records left only for a new detection', async () => {
  const first = { ...records[0], id: 101, checked_at: new Date(now - 600000).toISOString(), status: 'normal' as const }
  const second = { ...first, id: 102, checked_at: new Date(now - 60000).toISOString(), status: 'degraded' as const }
  const third = { ...first, id: 103, checked_at: new Date(now).toISOString(), status: 'error' as const }
  const w = mount(GroupMonitorCard, { props: { row, records: [second, first], now, countdown: 30 }, global: { stubs: { PlatformIcon: true } } })
  const marks = () => w.findAll('.probe-slot').flatMap((slot, index) => slot.find('.probe-bar').exists() ? [{ index, title: slot.find('.probe-bar').attributes('title') }] : [])
  expect(marks().map(x => x.index)).toEqual([58, 59])
  expect(marks()[0].title).toContain('指纹一致')
  expect(marks()[1].title).toContain('指纹不一致')
  const initial = marks()
  await w.setProps({ now: now + 7200000, records: [first, second] })
  expect(marks()).toEqual(initial)
  await w.setProps({ records: [third, second, first] })
  expect(marks().map(x => x.index)).toEqual([57, 58, 59])
  expect(marks()[2].title).toContain('无法判定 / 错误')
  await w.setProps({ records: [] })
  expect(marks().map(x => x.index)).toEqual([57, 58, 59])
  w.unmount()
 })
})

it('does not draw gray underline or empty-sample marks for either timeline', () => {
 const w = mount(GroupMonitorCard, { props: { row, records: [], now, countdown: 30 }, global: { stubs: { PlatformIcon: true } } })
 expect(w.findAll('.empty-bar')).toHaveLength(0)
 expect(w.findAll('.history-slot')).toHaveLength(18)
 expect(w.findAll('.probe-slot')).toHaveLength(60)
 expect(cardSource).not.toMatch(/\.timeline-track:{1,2}before/)
 expect(cardSource).not.toContain('empty-bar')
 w.unmount()
})

 it('renders model and effort separately from the shared caption', async () => {
  const w = mount(GroupMonitorCard, { props: { row, records: [], now, countdown: 30, probeMetadata: { model: 'gpt-6-astra', reasoning_effort: 'low' } }, global: { stubs: { PlatformIcon: true } } })
  expect(w.get('.intelligence-model-label').text()).toBe('gpt-6-astra · low')
  await w.setProps({ probeMetadata: { model: 'configured-model', reasoning_effort: 'high', enabled: false } })
  expect(w.get('.intelligence-model-label').text()).toBe('configured-model · high')
  await w.setProps({ probeMetadata: { model: 'messages-model', reasoning_effort: 'high', protocol: 'messages' } })
  expect(w.get('.intelligence-model-label').text()).toBe('messages-model')
  await w.setProps({ probeMetadata: undefined })
  expect(w.get('.intelligence-model-label').text()).toBe('— · —')
  expect(w.get('.intelligence-caption').text()).toBe(INTELLIGENCE_CAPTION)
  w.unmount()
 })

it('keeps the approved protection copy in both detector modes, including unconfigured cards', async () => {
 const wrapper = mount(GroupMonitorCard, { props: { row, now, countdown: 30, detector: 'candy-v1' }, global: { stubs: { PlatformIcon: true } } })
 expect(wrapper.text()).toContain('糖果测试检测')
 expect(wrapper.get('.intelligence-caption').text()).toBe('持续自动检测，发现异常立即切换账号，并将异常账号移出正常调度池。')
 expect(wrapper.text()).toContain('绿：检测通过 · 黄：异常触发自动切号 · 灰：无法判定')
 expect(wrapper.text()).not.toContain('指纹')
 await wrapper.setProps({ detector: 'dubias-v1' })
 expect(wrapper.text()).toContain('指纹检测')
 expect(wrapper.text()).toContain('绿：检测通过 · 黄：异常触发自动切号 · 灰：无法判定')
 expect(wrapper.get('.intelligence-caption').text()).toBe('持续自动检测，发现异常立即切换账号，并将异常账号移出正常调度池。')
})

it('renders candy evidence and discards old-mode timeline bars after a global switch', async () => {
 const metadata = { model: 'gpt-6.3-astra', reasoning_effort: 'low' as const, detector: 'dubias-v1' as 'dubias-v1' | 'candy-v1', detector_version: 0 }
 const wrapper = mount(GroupMonitorCard, { props: { row, now, countdown: 30, probeMetadata: metadata, records }, global: { stubs: { PlatformIcon: true } } })
 expect(wrapper.findAll('.probe-bar')).toHaveLength(6)
 await wrapper.setProps({ detector: 'candy-v1', probeMetadata: { ...metadata, detector: 'candy-v1', detector_version: 1 }, records: [] })
 expect(wrapper.findAll('.probe-bar')).toHaveLength(0)
 vi.mocked(getIntelligenceRecordDetail).mockResolvedValueOnce({ id: 401, group_id: 1, status: 'degraded', detector: 'candy-v1', model: metadata.model, reasoning_effort: 'low', answer: '糖果测试未通过', candy: { message: '糖果测试未通过', question: '内置糖果题', answer: '29', expected: '21', retry_count: 0 } })
 await wrapper.setProps({ records: [{ id: 401, group_id: 1, checked_at: new Date(now - 1000).toISOString(), status: 'degraded', duration_ms: 5000 }] })
 expect(wrapper.text()).toContain('测试未通过')
 await wrapper.get('.probe-bar').trigger('click'); await flushPromises()
 expect(document.body.textContent).toContain('糖果测试')
 expect(document.body.textContent).toContain('29')
 expect(document.body.textContent).not.toContain('指纹评分')
})
