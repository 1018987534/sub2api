import { afterEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import GroupMonitorCard from '../GroupMonitorCard.vue'
import type { MonitorMatrixRow } from '@/api/channelMonitorV2'

enableAutoUnmount(afterEach)
const row = {
  platform: 'openai', group_id: 98, group_name: '稳定性验收',
  metrics: { has_requests: false, has_cache_tokens: false, error_rate: 0, cache_rate: 0,
    ttft: { sample_count: 0, p50_ms: null }, duration: { sample_count: 0, p50_ms: null } },
  health: { overall: 'unknown', minimum_sample: 50 }, buckets: [],
} as unknown as MonitorMatrixRow
const stability = { rate: 100 / 110, has_samples: true, reliable: true, window_hours: 24, mixed_windows: true }
const render = (value?: typeof stability, platform = 'openai') => mount(GroupMonitorCard, {
  props: { row: { ...row, platform, stability: value } as MonitorMatrixRow, now: Date.parse('2026-12-11T11:00:00Z'), countdown: 30 },
  global: { stubs: { PlatformIcon: true } },
})

describe('channel stability acceptance', () => {
  it('adds an independent fourth metric using account stability, not passive availability', () => {
    const wrapper = render(stability)
    expect(wrapper.findAll('.metric')).toHaveLength(4)
    expect(wrapper.get('[data-metric="stability"] dt').text()).toBe('稳定性')
    expect(wrapper.get('[data-metric="stability"] dd').text()).toBe('90.9%')
    expect(wrapper.get('[data-metric="stability"]').attributes('title')).toContain('首页账号稳定率')
    expect(wrapper.get('[data-metric="stability"]').attributes('title')).toContain('6/24 小时')
    console.log('ACCOUNT_STABILITY=90.9%; SOURCE=HOME_ACCOUNT_STATS; METRIC_COUNT=4')
  })

  it('does not simulate a rate when there are no account samples', () => {
    const wrapper = render()
    expect(wrapper.get('[data-metric="stability"] dd').text()).toBe('待统计')
    expect(wrapper.get('[data-metric="stability"]').attributes('title')).toContain('与用量时间范围独立')
  })

  it('preserves real zero and marks insufficient samples', () => {
    const wrapper = render({ ...stability, rate: 0, reliable: false, window_hours: 6, mixed_windows: false })
    expect(wrapper.get('[data-metric="stability"] dd').text()).toBe('0.0%')
    expect(wrapper.get('[data-metric="stability"]').text()).toContain('样本不足')
  })

  it('does not claim other platforms have account statistics', () => {
    const wrapper = render(undefined, 'anthropic')
    expect(wrapper.get('[data-metric="stability"] dd').text()).toBe('待统计')
    expect(wrapper.get('[data-metric="stability"]').attributes('title')).toContain('暂无账号稳定率统计')
  })

  it.each([NaN, Infinity, -0.1, 1.1])('rejects invalid account rate %s', rate => {
    expect(render({ ...stability, rate }).get('[data-metric="stability"] dd').text()).toBe('待统计')
  })
})
