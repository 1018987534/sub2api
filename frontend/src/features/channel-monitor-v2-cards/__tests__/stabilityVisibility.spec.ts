import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import GroupMonitorCard from '../GroupMonitorCard.vue'
import ChannelStatusCardsView from '../ChannelStatusCardsView.vue'
import MonitorSettingsPanel from '../../channel-monitor-v2/MonitorSettingsPanel.vue'
import type { MonitorConfig, MonitorMatrixResponse, MonitorMatrixRow, MonitorSnapshot } from '@/api/channelMonitorV2'

const api = vi.hoisted(() => ({
  getConfig: vi.fn(), updateConfig: vi.fn(), getMatrix: vi.fn(), getSnapshot: vi.fn(),
  groups: vi.fn(), showError: vi.fn(), showSuccess: vi.fn(),
}))
vi.mock('@/api/channelMonitorV2', async importOriginal => ({
  ...await importOriginal<typeof import('@/api/channelMonitorV2')>(),
  getConfig: api.getConfig, updateConfig: api.updateConfig,
  getMatrix: api.getMatrix, getSnapshot: api.getSnapshot,
}))
vi.mock('@/api/admin', () => ({ adminAPI: { groups: { getAllIncludingInactive: api.groups } } }))
vi.mock('@/api/intelligence', () => ({ getIntelligenceStatus: vi.fn(async () => ({
  groups: {}, metadata: {}, models: {}, server_time: new Date().toISOString(),
})) }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({
  cachedPublicSettings: { channel_monitor_enabled: true },
  showError: api.showError, showSuccess: api.showSuccess,
}) }))
vi.mock('@/utils/featureFlags', () => ({ getChannelMonitorMode: () => 'v2', isChannelMonitorV2Mode: () => true }))
vi.mock('vue-i18n', async importOriginal => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key, te: () => false }),
}))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
enableAutoUnmount(afterEach)

const row = {
  platform: 'openai', group_id: 98, group_name: '显隐验收',
  metrics: { has_requests: true, has_cache_tokens: true, error_rate: 0, cache_rate: 0.8,
    ttft: { sample_count: 20, p50_ms: 2000 }, duration: { sample_count: 20, p50_ms: 5000 } },
  health: { overall: 'healthy', minimum_sample: 20 }, buckets: [],
  stability: { rate: 0.9, has_samples: true, reliable: true, window_hours: 6, mixed_windows: false },
} as unknown as MonitorMatrixRow
const config = (show?: boolean) => ({
  version: 2, enabled: true, refresh_interval_seconds: 60, platforms: [], group_ids: [],
  health_thresholds: {}, ignored_error_categories: [],
  ...(show === undefined ? {} : { show_stability: show }),
} as MonitorConfig)
const snapshot = (show?: boolean) => ({
  config: config(show), coverage: { coverage_complete: true, data_through: '2026-12-12T01:00:00Z' },
  metrics: row.metrics, health: row.health,
} as MonitorSnapshot)
const global = { stubs: { PlatformIcon: true, RouterLink: true, teleport: true } }
const renderView = () => mount(ChannelStatusCardsView, { global })
const saveButton = (wrapper: ReturnType<typeof mount>) => wrapper.findAll('button')
  .find(button => button.text() === 'channelMonitorV2.settings.save')!
async function panel(show?: boolean) {
  api.getConfig.mockResolvedValue(config(show))
  const wrapper = mount(MonitorSettingsPanel, { global })
  await flushPromises()
  return wrapper
}
beforeEach(() => {
  vi.clearAllMocks()
  api.groups.mockResolvedValue([])
  api.updateConfig.mockImplementation(async value => JSON.parse(JSON.stringify(value)))
  api.getMatrix.mockResolvedValue({ items: [row] } as MonitorMatrixResponse)
  api.getSnapshot.mockResolvedValue(snapshot())
})

describe('stability visibility acceptance', () => {
  it('keeps stability visible by default and toggles only that metric', async () => {
    const wrapper = mount(GroupMonitorCard, { props: { row, now: Date.now(), countdown: 30 }, global })
    expect(wrapper.findAll('.metric')).toHaveLength(4)
    await wrapper.setProps({ showStability: false })
    expect(wrapper.find('[data-metric="stability"]').exists()).toBe(false)
    expect(wrapper.findAll('.metric')).toHaveLength(3)
    expect(wrapper.get('dl').classes()).toContain('sm:grid-cols-3')
    expect(wrapper.text()).toContain('首 TOKEN')
    expect(wrapper.find('[aria-label="降智状态"]').exists()).toBe(true)
    await wrapper.setProps({ showStability: true })
    expect(wrapper.get('[data-metric="stability"] dd').text()).toBe('90.0%')
    console.log('VISIBILITY=shown(4)->hidden(3)->shown(4); OTHER_METRICS=unchanged')
  })

  it('hides empty stability on other platforms without changing their usage data', () => {
    const wrapper = mount(GroupMonitorCard, {
      props: { row: { ...row, platform: 'anthropic', stability: null }, showStability: false, now: Date.now(), countdown: 30 }, global,
    })
    expect(wrapper.findAll('.metric')).toHaveLength(3)
    expect(wrapper.text()).not.toContain('待统计')
  })

  it('defaults the admin switch on for legacy config and persists both values', async () => {
    const wrapper = await panel()
    const toggle = wrapper.get('[role="switch"][aria-label="channelMonitorV2.settings.showStabilityTitle"]')
    expect(toggle.attributes('aria-checked')).toBe('true')
    expect(saveButton(wrapper).attributes('disabled')).toBeDefined()
    await toggle.trigger('click')
    await saveButton(wrapper).trigger('click'); await flushPromises()
    expect(api.updateConfig.mock.calls[0][0]).toMatchObject({ show_stability: false, version: 2, enabled: true, platforms: [], group_ids: [] })
    expect(saveButton(wrapper).attributes('disabled')).toBeDefined()
    const reloaded = await panel(false)
    const persisted = reloaded.get('[role="switch"][aria-label="channelMonitorV2.settings.showStabilityTitle"]')
    expect(persisted.attributes('aria-checked')).toBe('false')
    await persisted.trigger('click')
    await saveButton(reloaded).trigger('click'); await flushPromises()
    expect(api.updateConfig.mock.calls[1][0].show_stability).toBe(true)
  })

  it('restores the saved switch state after an unsuccessful save', async () => {
    const wrapper = await panel(false)
    api.updateConfig.mockRejectedValueOnce(new Error('conflict'))
    await wrapper.get('[role="switch"][aria-label="channelMonitorV2.settings.showStabilityTitle"]').trigger('click')
    await saveButton(wrapper).trigger('click'); await flushPromises()
    expect(api.showError).toHaveBeenCalledOnce()
    expect(wrapper.get('[role="switch"][aria-label="channelMonitorV2.settings.showStabilityTitle"]').attributes('aria-checked')).toBe('false')
    expect(saveButton(wrapper).attributes('disabled')).toBeDefined()
  })

  it('honors the matrix switch before the independent snapshot finishes', async () => {
    api.getMatrix.mockResolvedValue({ items: [row], show_stability: false })
    let resolve!: (value: MonitorSnapshot) => void
    api.getSnapshot.mockReturnValueOnce(new Promise(done => { resolve = done }))
    const wrapper = renderView(); await flushPromises()
    expect(wrapper.findAll('.metric')).toHaveLength(3)
    expect(wrapper.text()).not.toContain('稳定性采用首页账号统计')
    resolve(snapshot(true)); await flushPromises()
    expect(wrapper.find('[data-metric="stability"]').exists()).toBe(false)
  })

  it('updates cards and the explanation together when configuration changes on refresh', async () => {
    api.getMatrix.mockResolvedValueOnce({ items: [row], show_stability: false })
    const wrapper = renderView(); await flushPromises()
    expect(wrapper.find('[data-metric="stability"]').exists()).toBe(false)
    api.getMatrix.mockResolvedValueOnce({ items: [row], show_stability: true })
    await wrapper.get('[aria-label="刷新渠道状态"]').trigger('click'); await flushPromises()
    expect(wrapper.get('[data-metric="stability"] dd').text()).toBe('90.0%')
    expect(wrapper.text()).toContain('稳定性采用首页账号统计')
  })

  it('uses the snapshot switch for legacy matrices while missing flags remain visible', async () => {
    api.getSnapshot.mockResolvedValueOnce(snapshot(false))
    const wrapper = renderView(); await flushPromises()
    expect(wrapper.find('[data-metric="stability"]').exists()).toBe(false)
    await wrapper.get('[aria-label="刷新渠道状态"]').trigger('click'); await flushPromises()
    expect(wrapper.findAll('.metric')).toHaveLength(4)
  })
})
