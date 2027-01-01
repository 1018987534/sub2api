vi.mock('@/components/admin/DashboardOutputQuality.vue', () => ({ default: { template: '<div />' } }))
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'

import type { AccountFirstTokenLatencyMetric, DashboardStats } from '@/types'
import DashboardView from '../DashboardView.vue'
import type { DashboardProfitSettingsUpdate } from '@/api/admin/settings'

const { translate } = vi.hoisted(() => ({ translate: vi.fn((key: string) => key) }))
const { getCapabilityScores } = vi.hoisted(() => ({ getCapabilityScores: vi.fn() }))

const { getSnapshotV2, getUserUsageTrend, getUserSpendingRanking, getFirstTokenLatencies, requestFirstTokenManualProbe, getTotalDurationCircuitBreakerSettings, getFastPoolPrioritySettings, updateFastPoolPrioritySettings, updateGroupCostEffectiveness, getDashboardProfitSettings, updateDashboardProfitSettings, showSuccess, showError } = vi.hoisted(() => ({
  getSnapshotV2: vi.fn(),
  getUserUsageTrend: vi.fn(),
  getUserSpendingRanking: vi.fn(),
  getFirstTokenLatencies: vi.fn(),
  requestFirstTokenManualProbe: vi.fn(),
  getTotalDurationCircuitBreakerSettings: vi.fn(),
  getFastPoolPrioritySettings: vi.fn(),
  updateFastPoolPrioritySettings: vi.fn(),
  updateGroupCostEffectiveness: vi.fn(),
  getDashboardProfitSettings: vi.fn(),
  updateDashboardProfitSettings: vi.fn(),
  showSuccess: vi.fn(),
  showError: vi.fn()
}))

vi.mock('vue-chartjs', () => ({
  Line: { name: 'Line', props: ['data', 'options'], template: '<div class="line-chart" />' }
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    dashboard: {
      getSnapshotV2,
      getUserUsageTrend,
      getUserSpendingRanking
    },
    accounts: { getFirstTokenLatencies, requestFirstTokenManualProbe, getCapabilityScores },
    settings: { getTotalDurationCircuitBreakerSettings, getFastPoolPrioritySettings, updateFastPoolPrioritySettings, updateGroupCostEffectiveness, getDashboardProfitSettings, updateDashboardProfitSettings }
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showSuccess,
    showError
  })
}))

vi.mock('vue-router', () => ({
  useRouter: () => ({
    push: vi.fn()
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: translate
    })
  }
})

const formatLocalDate = (date: Date): string => {
  const year = date.getFullYear()
  const month = String(date.getMonth() + 1).padStart(2, '0')
  const day = String(date.getDate()).padStart(2, '0')
  return `${year}-${month}-${day}`
}

const createDashboardStats = (): DashboardStats => ({
  total_users: 0,
  today_new_users: 0,
  active_users: 0,
  hourly_active_users: 0,
  stats_updated_at: '',
  stats_stale: false,
  total_api_keys: 0,
  active_api_keys: 0,
  total_accounts: 0,
  normal_accounts: 0,
  error_accounts: 0,
  ratelimit_accounts: 0,
  overload_accounts: 0,
  total_requests: 0,
  total_input_tokens: 0,
  total_output_tokens: 0,
  total_cache_creation_tokens: 0,
  total_cache_read_tokens: 0,
  total_tokens: 0,
  total_cost: 0,
  total_actual_cost: 0,
  total_account_cost: 0,
  today_requests: 0,
  today_input_tokens: 0,
  today_output_tokens: 0,
  today_cache_creation_tokens: 0,
  today_cache_read_tokens: 0,
  today_tokens: 0,
  today_cost: 0,
  today_actual_cost: 0,
  today_account_cost: 0,
  today_qq_reward_cost: 0,
  today_affiliate_rebate_cost: 0,
  month_affiliate_rebate_cost: 0,
  today_server_cost_usd: 0,
  average_duration_ms: 0,
  uptime: 0,
  rpm: 0,
  tpm: 0
})

const createFirstTokenMetric = (
  overrides: Partial<AccountFirstTokenLatencyMetric> = {}
): AccountFirstTokenLatencyMetric => ({
  account_id: 42,
  account_name: 'relay-fast',
  predicted_ms: 4321,
  normal_total_ms: 4321,
  p50_ms: 3900,
  p90_ms: 8100,
  has_prediction: true,
  is_fast_pool: true,
  scheduling_rate_multiplier: 0.045,
  groups: [{ group_id: 10, group_name: 'Alpha' }],
  sample_count: 8,
  window_hours: 6,
  updated_at: '2026-08-12T01:00:00Z',
  slow_streak: 0,
  recovery_fast_streak: 0,
  probe_interval_seconds: 120,
  cache_rate: 0.25,
  cache_read_tokens: 75,
  cache_rate_denominator: 300,
  ...overrides
})

describe('admin DashboardView', () => {
  it('joins live account rows to their evidence-backed score without scoring unreviewed accounts', async () => {
    getCapabilityScores.mockResolvedValue({ items: [{ account_id: 42, average_score: 83.7, daily_score: 76, scored_days: 3, reviewed_samples: 9, latest_samples: 2, latest_date: '2027-01-01', window_end: '2027-01-01T12:00:00Z', coverage_complete: false, assessment: 'Only reviewed evidence is scored.' }] })
    getFirstTokenLatencies.mockResolvedValue({ items: [createFirstTokenMetric(), createFirstTokenMetric({ account_id: 99 })], total: 2 })
    const wrapper = mount(DashboardView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true } } })
    await flushPromises()
    const rows = wrapper.findAll('[data-testid="first-token-latency-row"]')
    expect(rows[0]?.get('[data-testid="capability-average"]').text()).toBe('83.7')
    expect(rows[1]?.find('[data-testid="capability-average"]').exists()).toBe(false)
    expect(getCapabilityScores).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('keeps latency/account data usable when score telemetry fails', async () => {
    getCapabilityScores.mockRejectedValue(new Error('score API not enabled'))
    getFirstTokenLatencies.mockResolvedValue({ items: [createFirstTokenMetric()], total: 1 })
    const wrapper = mount(DashboardView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true } } })
    await flushPromises()
    expect(wrapper.findAll('[data-testid="first-token-latency-row"]')).toHaveLength(1)
    expect(wrapper.get('[data-testid="first-token-latency-row"]').text()).toContain('admin.dashboard.capabilityReadFailed')
    wrapper.unmount()
  })

  it('saves stability mode, orders reliable fast accounts and displays excluded counts', async () => {
    getFastPoolPrioritySettings.mockResolvedValue({ mode: 'rate', below_threshold_mode: 'intelligence', cache_rate_threshold_percent: null })
    getFirstTokenLatencies.mockResolvedValue({ items: [
      createFirstTokenMetric({ account_id: 1, account_name: 'cheap-unreliable', scheduling_rate_multiplier: 0.01, stability_rate: 0.5, stability_reliable: true, stability_success_count: 10, stability_failure_count: 10, stability_excluded_count: 7 }),
      createFirstTokenMetric({ account_id: 2, account_name: 'stable-fast', scheduling_rate_multiplier: 0.1, stability_rate: 0.99, stability_reliable: true, stability_success_count: 99, stability_failure_count: 1 }),
      createFirstTokenMetric({ account_id: 3, account_name: 'one-success', scheduling_rate_multiplier: 0.02, stability_rate: 1, stability_reliable: false, stability_success_count: 1 }),
      createFirstTokenMetric({ account_id: 4, account_name: 'stable-slow', scheduling_rate_multiplier: 0.001, stability_rate: 1, stability_reliable: true, stability_success_count: 100, is_fast_pool: false })
    ], total: 4 })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true, Line: true
    } } })
    await flushPromises()
    const rows = () => wrapper.findAll('[data-testid="first-token-latency-row"]').map(row => row.text())
    expect(rows()[0]).toContain('cheap-unreliable')
    await wrapper.get('[data-testid="fast-pool-priority-mode"]').setValue('stability')
    expect(rows()[0]).toContain('cheap-unreliable')
    await wrapper.get('[data-testid="fast-pool-priority-control"] form').trigger('submit')
    await flushPromises()
    expect(updateFastPoolPrioritySettings).toHaveBeenCalledWith('stability', null, 'intelligence')
    ;['stable-fast', 'cheap-unreliable', 'one-success', 'stable-slow'].forEach((name, index) => expect(rows()[index]).toContain(name))
    expect(wrapper.findAll('[data-testid="account-stability"]').some(cell => cell.text().includes('99.0%'))).toBe(true)
    wrapper.unmount()
  })

  beforeEach(() => {
    translate.mockClear()
    getCapabilityScores.mockReset()
    getCapabilityScores.mockResolvedValue({ items: [] })
    setActivePinia(createPinia())

    getSnapshotV2.mockReset()
    getUserUsageTrend.mockReset()
    getUserSpendingRanking.mockReset()
    getFirstTokenLatencies.mockReset()
    requestFirstTokenManualProbe.mockReset()
    getTotalDurationCircuitBreakerSettings.mockReset()
    getTotalDurationCircuitBreakerSettings.mockResolvedValue({ max_slow_requests: 15, threshold_seconds: 180, window_seconds: 1800 })
    getFastPoolPrioritySettings.mockReset()
    getFastPoolPrioritySettings.mockResolvedValue({ mode: 'intelligence', cache_rate_threshold_percent: null })
    updateFastPoolPrioritySettings.mockReset()
    updateFastPoolPrioritySettings.mockImplementation(async (mode: string, cache_rate_threshold_percent: number | null, below_threshold_mode: string) => ({ mode, cache_rate_threshold_percent, below_threshold_mode }))
    updateGroupCostEffectiveness.mockReset()
    updateGroupCostEffectiveness.mockImplementation(async (groupId: number, enabled: boolean) => ({ mode: 'intelligence', below_threshold_mode: 'intelligence', cache_rate_threshold_percent: 80, cost_effectiveness_group_ids: enabled ? [groupId] : [] }))
    getDashboardProfitSettings.mockReset()
    getDashboardProfitSettings.mockResolvedValue({ monthly_server_cost_usd: 0, daily_server_cost_usd: 0, month_days: 30, withdrawal_fee_rate_percent: 1.8 })
    updateDashboardProfitSettings.mockReset()
    updateDashboardProfitSettings.mockImplementation(async (update: DashboardProfitSettingsUpdate) => ({
      monthly_server_cost_usd: update.monthly_server_cost_usd ?? 0,
      daily_server_cost_usd: (update.monthly_server_cost_usd ?? 0) / 30,
      month_days: 30,
      withdrawal_fee_rate_percent: update.withdrawal_fee_rate_percent ?? 1.8
    }))
    showSuccess.mockReset()
    showError.mockReset()

    getSnapshotV2.mockResolvedValue({
      stats: createDashboardStats(),
      trend: [],
      models: []
    })
    getUserUsageTrend.mockResolvedValue({
      trend: [],
      start_date: '',
      end_date: '',
      granularity: 'hour'
    })
    getUserSpendingRanking.mockResolvedValue({
      ranking: [],
      total_actual_cost: 0,
      total_requests: 0,
      total_tokens: 0,
      start_date: '',
      end_date: ''
    })
    getFirstTokenLatencies.mockResolvedValue({ items: [], total: 0 })
    requestFirstTokenManualProbe.mockResolvedValue({ account_id: 42, queued: true })
  })

  it.each([
    { actual: 315.88, cost: 202, own: 20, lottery: 0, fee: 5.32584, profit: 88.55416, display: '88.55 coins', color: 'text-emerald-600' },
    { actual: 315.88, cost: 202, own: 20, lottery: 5, fee: 5.32584, profit: 83.55416, display: '83.55 coins', color: 'text-emerald-600' },
    { actual: 315.88, cost: 202, own: 20, lottery: 5, qq: 4, fee: 5.32584, profit: 79.55416, display: '79.55 coins', color: 'text-emerald-600' },
    { actual: 10, cost: 5, own: 2, lottery: 0, qq: 4, fee: 0.144, profit: -1.144, display: '-1.14 coins', color: 'text-red-600' },
    { actual: 10, cost: 5, own: 2, lottery: 10, fee: 0.144, profit: -7.144, display: '-7.14 coins', color: 'text-red-600' },
    { actual: 0, cost: 0, own: 0, lottery: 0, fee: 0, profit: 0, display: '0.00 coins', color: 'text-emerald-600' },
    { actual: 251.93, cost: 136.25, own: 3.61, lottery: 0, fee: 4.46976, profit: 107.60024, display: '107.60 coins', color: 'text-emerald-600' },
    { actual: 251.93, cost: 136.25, own: 3.61, lottery: 0, fee: 4.46976, serverCost: 20, profit: 87.60024, display: '87.60 coins', color: 'text-emerald-600' },
    { actual: 251.93, cost: 136.25, own: 3.61, lottery: 5, qq: 4, fee: 4.46976, serverCost: 20, profit: 78.60024, display: '78.60 coins', color: 'text-emerald-600' }
  ])('shows daily profit including QQ rewards, withdrawal fees and server cost ($display)', async ({ actual, cost, own, lottery, qq = 0, fee, serverCost = 0, profit, display, color }) => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_actual_cost: actual, today_account_cost: cost, today_admin_actual_cost: own, today_lottery_cost: lottery, today_qq_reward_cost: qq, today_withdrawal_fee: fee, today_server_cost_usd: serverCost, today_profit: profit },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, {
      global: { stubs: {
        AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true,
        Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
      } }
    })
    await flushPromises()
    expect(wrapper.get('[data-testid="today-profit"]').text()).toBe(display)
    expect(wrapper.get('[data-testid="today-profit"]').classes()).toContain(color)
    const breakdown = wrapper.get('[data-testid="today-profit-breakdown"]').text()
    expect(breakdown).toContain(`admin.dashboard.actual ${actual.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.accountCost ${cost.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.adminSelfUsage ${own.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.lotteryCost ${lottery.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.qqRewardCost ${qq.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.withdrawalFee ${fee.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.dailyServerCost ${serverCost.toFixed(2)} coins`)
    wrapper.unmount()
  })

  it('hides profit until the backend provides lottery payouts', async () => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_admin_actual_cost: 20, today_withdrawal_fee: 5.32584, today_profit: 88.55416 },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, {
      global: { stubs: {
        AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true,
        Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
      } }
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="today-profit"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it.each([
    { todayExpense: 3.25, monthExpense: 12.5, todayProfit: 76.30416, monthProfit: 241.3, todayDisplay: '76.30 coins', monthDisplay: '241.30 coins' },
    { todayExpense: 0, monthExpense: 0, todayProfit: 79.55416, monthProfit: 253.8, todayDisplay: '79.55 coins', monthDisplay: '253.80 coins' }
  ])('shows affiliate rebates beside the existing cost split ($todayDisplay)', async ({ todayExpense, monthExpense, todayProfit, monthProfit, todayDisplay, monthDisplay }) => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_actual_cost: 315.88, today_account_cost: 202,
        today_admin_actual_cost: 20, today_admin_account_cost: 8, today_lottery_cost: 5, today_qq_reward_cost: 4,
        today_affiliate_rebate_cost: todayExpense, today_withdrawal_fee: 5.32584, today_profit: todayProfit,
        month_actual_cost: 1000, month_account_cost: 600, month_admin_actual_cost: 100, month_admin_account_cost: 30,
        month_lottery_cost: 10, month_qq_reward_cost: 20, month_affiliate_rebate_cost: monthExpense,
        month_withdrawal_fee: 16.2, month_server_cost_usd: 0, month_profit: monthProfit },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
    } } })
    await flushPromises()
    const today = wrapper.get('[data-testid="today-profit-breakdown"]').text()
    expect(today).toContain(`admin.dashboard.affiliateRebateCost ${todayExpense.toFixed(2)} coins`)
    expect(today).toContain('admin.dashboard.salesAccountCost 194.00 coins')
    expect(today).toContain('admin.dashboard.selfAccountCost 8.00 coins')
    expect(today).toContain('admin.dashboard.qqRewardCost 4.00 coins')
    expect(wrapper.get('[data-testid="month-profit-breakdown"]').text()).toContain(`admin.dashboard.affiliateRebateCost ${monthExpense.toFixed(2)} coins`)
    expect(wrapper.get('[data-testid="today-profit"]').text()).toBe(todayDisplay)
    expect(wrapper.get('[data-testid="month-profit"]').text()).toBe(monthDisplay)
    wrapper.unmount()
  })

  it.each(['today', 'month'] as const)('hides the %s profit when affiliate expenses are unavailable', async (period) => {
    const stats = { ...createDashboardStats(), today_lottery_cost: 0, today_withdrawal_fee: 0, today_profit: 0,
      month_actual_cost: 0, month_account_cost: 0, month_admin_actual_cost: 0, month_lottery_cost: 0,
      month_qq_reward_cost: 0, month_withdrawal_fee: 0, month_server_cost_usd: 0, month_profit: 0,
      [`${period}_affiliate_rebate_cost`]: undefined }
    getSnapshotV2.mockResolvedValueOnce({ stats, trend: [], models: [] })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
    } } })
    await flushPromises()
    expect(wrapper.find(`[data-testid="${period}-profit"]`).exists()).toBe(false)
    if (period === 'month') expect(wrapper.find('[data-testid="today-profit"]').exists()).toBe(true)
    wrapper.unmount()
  })

  it.each([
    { own: 8.1256789, sales: '102.49 coins', self: '8.13 coins', monthOwn: 78.987654, monthSales: '2,890.85 coins', monthSelf: '78.99 coins' },
    { own: 0, sales: '110.62 coins', self: '0.00 coins', monthOwn: 0, monthSales: '2,969.84 coins', monthSelf: '0.00 coins' }
  ])('splits only upstream cost into sales and self-use cost ($self)', async ({ own, sales, self, monthOwn, monthSales, monthSelf }) => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_actual_cost: 143.99, today_account_cost: 110.62,
        today_admin_actual_cost: 1.61, today_admin_account_cost: own, today_lottery_cost: 0,
        today_withdrawal_fee: 3.99, today_profit: 12.93,
        month_actual_cost: 5594.47, month_account_cost: 2969.84, month_admin_actual_cost: 435.42,
        month_admin_account_cost: monthOwn, month_lottery_cost: 0, month_qq_reward_cost: 14,
        month_withdrawal_fee: 144.45, month_server_cost_usd: 141.50, month_profit: 1889.27 },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
    } } })
    await flushPromises()
    const today = wrapper.get('[data-testid="today-profit-breakdown"]').text()
    expect(today).toContain(`admin.dashboard.salesAccountCost ${sales}`)
    expect(today).toContain(`admin.dashboard.selfAccountCost ${self}`)
    expect(today).toContain('admin.dashboard.adminSelfUsage 1.61 coins')
    expect(today).not.toContain('admin.dashboard.accountCost')
    const month = wrapper.get('[data-testid="month-profit-breakdown"]').text()
    expect(month).toContain(`admin.dashboard.salesAccountCost ${monthSales}`)
    expect(month).toContain(`admin.dashboard.selfAccountCost ${monthSelf}`)
    expect(month).toContain('admin.dashboard.adminSelfUsage 435.42 coins')
    expect(month).not.toContain('admin.dashboard.accountCost')
    expect(wrapper.get('[data-testid="today-profit"]').text()).toBe('12.93 coins')
    expect(wrapper.get('[data-testid="month-profit"]').text()).toBe('1,889.27 coins')
    wrapper.unmount()
  })

  it.each([
    { actual: 1000, actualDisplay: '1,000.00 coins', cost: 600, own: 100, lottery: 10, qq: 20, fee: 16.2, server: 160, profit: 93.8, display: '93.80 coins', color: 'text-emerald-600' },
    { actual: 10, actualDisplay: '10.00 coins', cost: 12, own: 3, lottery: 0, qq: 4, fee: 0.126, server: 0, profit: -9.126, display: '-9.13 coins', color: 'text-red-600' },
    { actual: 0, actualDisplay: '0.00 coins', cost: 0, own: 0, lottery: 0, qq: 0, fee: 0, server: 0, profit: 0, display: '0.00 coins', color: 'text-emerald-600' }
  ])('shows month-to-date profit with its own cost breakdown ($display)', async ({ actual, actualDisplay, cost, own, lottery, qq, fee, server, profit, display, color }) => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_lottery_cost: 0, today_withdrawal_fee: 0, today_profit: 0,
        month_actual_cost: actual, month_account_cost: cost, month_admin_actual_cost: own, month_lottery_cost: lottery, month_qq_reward_cost: qq,
        month_withdrawal_fee: fee, month_server_cost_usd: server, month_profit: profit },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
    } } })
    await flushPromises()
    expect(wrapper.get('[data-testid="today-profit"]').text()).toBe('0.00 coins')
    expect(wrapper.get('[data-testid="month-profit"]').text()).toBe(display)
    expect(wrapper.get('[data-testid="month-profit"]').classes()).toContain(color)
    const breakdown = wrapper.get('[data-testid="month-profit-breakdown"]').text()
    expect(breakdown).toContain(`admin.dashboard.actual ${actualDisplay}`)
    expect(breakdown).toContain(`admin.dashboard.accountCost ${cost.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.adminSelfUsage ${own.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.lotteryCost ${lottery.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.qqRewardCost ${qq.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.withdrawalFee ${fee.toFixed(2)} coins`)
    expect(breakdown).toContain(`admin.dashboard.monthServerCost ${server.toFixed(2)} coins`)
    wrapper.unmount()
  })

  it('keeps daily profit visible while month totals are unavailable', async () => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_lottery_cost: 0, today_withdrawal_fee: 0, today_profit: 12.34 },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
    } } })
    await flushPromises()
    expect(wrapper.get('[data-testid="today-profit"]').text()).toBe('12.34 coins')
    expect(wrapper.find('[data-testid="month-profit"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('hides profit until the backend provides withdrawal fees', async () => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_admin_actual_cost: 20, today_lottery_cost: 5, today_profit: 88.88 },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, {
      global: { stubs: {
        AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true,
        Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
      } }
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="today-profit"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('hides profit until the backend provides QQ reward payouts', async () => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_admin_actual_cost: 20, today_lottery_cost: 5, today_qq_reward_cost: undefined, today_withdrawal_fee: 5.32584, today_profit: 83.55416 },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, {
      global: { stubs: {
        AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true,
        Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
      } }
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="today-profit"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('refreshes profit immediately after the monthly server expense is saved', async () => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_admin_actual_cost: 3.61, today_lottery_cost: 0, today_withdrawal_fee: 4.46976, today_profit: 107.60024,
        month_actual_cost: 1000, month_account_cost: 600, month_admin_actual_cost: 100, month_lottery_cost: 10, month_qq_reward_cost: 20,
        month_withdrawal_fee: 16.2, month_server_cost_usd: 0, month_profit: 253.8 },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, {
      global: { stubs: {
        AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true,
        Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
      } }
    })
    await flushPromises()
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_admin_actual_cost: 3.61, today_lottery_cost: 0, today_withdrawal_fee: 4.46976, today_server_cost_usd: 20, today_profit: 87.60024,
        month_actual_cost: 1000, month_account_cost: 600, month_admin_actual_cost: 100, month_lottery_cost: 10, month_qq_reward_cost: 20,
        month_withdrawal_fee: 16.2, month_server_cost_usd: 160, month_profit: 93.8 },
      trend: [], models: []
    })
    await wrapper.get('[data-testid="monthly-server-cost"]').setValue('600')
    await wrapper.get('[data-testid="server-cost-form"]').trigger('submit')
    await flushPromises()
    expect(updateDashboardProfitSettings).toHaveBeenCalledWith({ monthly_server_cost_usd: 600 })
    expect(getSnapshotV2).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-testid="today-profit"]').text()).toBe('87.60 coins')
    expect(wrapper.get('[data-testid="today-profit-breakdown"]').text()).toContain('admin.dashboard.dailyServerCost 20.00 coins')
    expect(wrapper.get('[data-testid="month-profit"]').text()).toBe('93.80 coins')
    expect(wrapper.get('[data-testid="month-profit-breakdown"]').text()).toContain('admin.dashboard.monthServerCost 160.00 coins')
    wrapper.unmount()
  })

  it.each([
    { rate: 3.2, fee: 9.46816, monthFee: 28.8, profit: 75.41184, monthProfit: 241.2, todayDisplay: '75.41 coins', monthDisplay: '241.20 coins' },
    { rate: 0, fee: 0, monthFee: 0, profit: 84.88, monthProfit: 270, todayDisplay: '84.88 coins', monthDisplay: '270.00 coins' }
  ])('refreshes daily/monthly profit and labels after saving a $rate percent fee', async ({ rate, fee, monthFee, profit, monthProfit, todayDisplay, monthDisplay }) => {
    const initial = { ...createDashboardStats(), today_actual_cost: 315.88, today_account_cost: 202,
      today_admin_actual_cost: 20, today_lottery_cost: 5, today_qq_reward_cost: 4, today_withdrawal_fee: 5.32584, today_profit: 79.55416,
      month_actual_cost: 1000, month_account_cost: 600, month_admin_actual_cost: 100, month_lottery_cost: 10, month_qq_reward_cost: 20,
      month_withdrawal_fee: 16.2, month_server_cost_usd: 0, month_profit: 253.8, withdrawal_fee_rate_percent: 1.8 }
    getSnapshotV2.mockResolvedValueOnce({ stats: initial, trend: [], models: [] })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true
    } } })
    await flushPromises()
    getSnapshotV2.mockResolvedValueOnce({ stats: { ...initial, withdrawal_fee_rate_percent: rate,
      today_withdrawal_fee: fee, month_withdrawal_fee: monthFee, today_profit: profit, month_profit: monthProfit }, trend: [], models: [] })
    await wrapper.get('[data-testid="withdrawal-fee-rate"]').setValue(String(rate))
    await wrapper.get('[data-testid="server-cost-form"]').trigger('submit')
    await flushPromises()
    expect(updateDashboardProfitSettings).toHaveBeenCalledWith({ withdrawal_fee_rate_percent: rate })
    expect(getSnapshotV2).toHaveBeenCalledTimes(2)
    expect(wrapper.get('[data-testid="today-profit"]').text()).toBe(todayDisplay)
    expect(wrapper.get('[data-testid="month-profit"]').text()).toBe(monthDisplay)
    expect(translate).toHaveBeenCalledWith('admin.dashboard.withdrawalFee', { rate })
    expect(translate).toHaveBeenCalledWith('admin.dashboard.profitFormula', { rate })
    wrapper.unmount()
  })

  it('hides profit until the backend provides daily server cost', async () => {
    getSnapshotV2.mockResolvedValueOnce({
      stats: { ...createDashboardStats(), today_server_cost_usd: undefined, today_lottery_cost: 0, today_withdrawal_fee: 0, today_profit: 0 },
      trend: [], models: []
    })
    const wrapper = mount(DashboardView, {
      global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true } }
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="today-profit"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('switches metrics and ignores a stale tokens response', async () => {
    let resolveTokens!: (value: any) => void
    getUserUsageTrend.mockImplementationOnce(() => new Promise(resolve => { resolveTokens = resolve }))
    getUserUsageTrend.mockResolvedValueOnce({ trend: [{ date: '2026-01-01', user_id: 2, username: 'spender', email: '', requests: 1, tokens: 10, cost: 5, actual_cost: 5 }] })
    const wrapper = mount(DashboardView, {
      global: { stubs: {
        AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true,
        Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true,
        TokenUsageTrend: true
      } }
    })
    await flushPromises()
    expect(wrapper.find('[data-testid="total-duration-circuit-limit"]').exists()).toBe(true)
    expect(getUserUsageTrend).toHaveBeenCalledWith(expect.objectContaining({ metric: 'tokens', limit: 12 }))
    await wrapper.findAll('button').find(button => button.text() === 'admin.dashboard.actualSpending')!.trigger('click')
    expect(getUserUsageTrend).toHaveBeenCalledWith(expect.objectContaining({ metric: 'actual_cost', limit: 12 }))
    await flushPromises()
    const chart = wrapper.findComponent({ name: 'Line' })
    expect(chart.props('data').datasets[0].data).toEqual([5])
    expect(chart.props('options').scales.y.ticks.callback(5)).toBe('5.00 coins')
    resolveTokens({ trend: [{ date: '2026-01-01', user_id: 1, username: 'tokens', email: '', requests: 1, tokens: 100, cost: 1, actual_cost: 1 }] })
    await flushPromises()
    expect(chart.props('data').datasets[0].data).toEqual([5])
  })

  it('switches the displayed fast-pool order only after saving and keeps slow accounts last', async () => {
    getFirstTokenLatencies.mockResolvedValueOnce({ items: [
      createFirstTokenMetric({ account_id: 1, account_name: 'cheap-fast', scheduling_rate_multiplier: 0.05, cache_rate: 0.5 }),
      createFirstTokenMetric({ account_id: 2, account_name: 'cache-fast', scheduling_rate_multiplier: 0.5, cache_rate: 0.95 }),
      createFirstTokenMetric({ account_id: 4, account_name: 'slower-cache-fast', scheduling_rate_multiplier: 0.8, cache_rate: 0.99, predicted_ms: 9000, normal_total_ms: 9000 }),
      createFirstTokenMetric({ account_id: 3, account_name: 'slow-high-cache', scheduling_rate_multiplier: 0.01, cache_rate: 0.99, is_fast_pool: false })
    ], total: 4 })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true, Line: true
    } } })
    await flushPromises()
    const rows = () => wrapper.findAll('[data-testid="first-token-latency-row"]').map(row => row.text())
    expect(rows()[0]).toContain('slower-cache-fast')
    expect(rows()[3]).toContain('slow-high-cache')
    await wrapper.get('[data-testid="fast-pool-priority-mode"]').setValue('latency')
    await wrapper.get('[data-testid="fast-pool-priority-control"] form').trigger('submit')
    await flushPromises()
    expect(updateFastPoolPrioritySettings).toHaveBeenCalledWith('latency', null, 'intelligence')
    expect(rows()[0]).toContain('cheap-fast')
    await wrapper.get('[data-testid="fast-pool-priority-mode"]').setValue('rate')
    expect(rows()[0]).toContain('cheap-fast')
    await wrapper.get('[data-testid="fast-pool-priority-control"] form').trigger('submit')
    await flushPromises()
    expect(updateFastPoolPrioritySettings).toHaveBeenCalledWith('rate', null, 'intelligence')
    expect(rows()[0]).toContain('cheap-fast')
    expect(rows()[3]).toContain('slow-high-cache')
    wrapper.unmount()
  })

  it.each([
    { mode: 'rate', threshold: 80, expected: ['exact', 'higher', 'lower', 'unknown', 'slow'] },
    { mode: 'latency', threshold: 80, expected: ['higher', 'exact', 'lower', 'unknown', 'slow'] },
    { mode: 'rate', threshold: 90, expected: ['higher', 'exact', 'lower', 'unknown', 'slow'] },
    { mode: 'latency', threshold: null, expected: ['unknown', 'lower', 'higher', 'exact', 'slow'] },
    { mode: 'rate', threshold: 90, belowMode: 'rate', expected: ['higher', 'lower', 'exact', 'unknown', 'slow'] },
    { mode: 'rate', threshold: 90, belowMode: 'latency', expected: ['higher', 'unknown', 'lower', 'exact', 'slow'] },
    { mode: 'rate', threshold: 100, expected: ['higher', 'exact', 'lower', 'unknown', 'slow'] }
  ])('uses the saved $mode percentage tier ($threshold) and restores normal order when cleared', async ({ mode, threshold, expected, belowMode = 'intelligence' }) => {
    getFastPoolPrioritySettings.mockResolvedValueOnce({ mode, cache_rate_threshold_percent: threshold, below_threshold_mode: belowMode })
    getFirstTokenLatencies.mockResolvedValueOnce({ items: [
      createFirstTokenMetric({ account_id: 1, account_name: 'lower', scheduling_rate_multiplier: 0.05, cache_rate: 0.79999, predicted_ms: 1000, normal_total_ms: 1000 }),
      createFirstTokenMetric({ account_id: 2, account_name: 'exact', scheduling_rate_multiplier: 0.1, cache_rate: 0.8, predicted_ms: 9000, normal_total_ms: 9000 }),
      createFirstTokenMetric({ account_id: 3, account_name: 'higher', scheduling_rate_multiplier: 0.5, cache_rate: 0.95, predicted_ms: 6000, normal_total_ms: 6000 }),
      createFirstTokenMetric({ account_id: 4, account_name: 'unknown', scheduling_rate_multiplier: 0.6, cache_rate: 1, cache_rate_denominator: 0, predicted_ms: 500, normal_total_ms: 500 }),
      createFirstTokenMetric({ account_id: 5, account_name: 'slow', scheduling_rate_multiplier: 0.01, cache_rate: 1, is_fast_pool: false })
    ], total: 5 })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true,
      DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true, Line: true
    } } })
    await flushPromises()
    const rows = () => wrapper.findAll('[data-testid="first-token-latency-row"]').map(row => row.text())
    expected.forEach((name, index) => expect(rows()[index]).toContain(name))
    if (threshold !== null) {
      await wrapper.get('[data-testid="fast-pool-cache-rate-threshold"]').setValue('')
      expected.forEach((name, index) => expect(rows()[index]).toContain(name))
      await wrapper.get('[data-testid="fast-pool-priority-control"] form').trigger('submit')
      await flushPromises()
      expect(updateFastPoolPrioritySettings).toHaveBeenCalledWith(mode, null, belowMode)
      expect(rows()[0]).toContain(mode === 'rate' ? 'lower' : 'unknown')
      expect(rows()[4]).toContain('slow')
    }
    wrapper.unmount()
  })

  it('shows upstream cost estimates and scopes value ordering to the opted-in group', async () => {
    getFastPoolPrioritySettings.mockResolvedValue({ mode: 'intelligence', below_threshold_mode: 'intelligence', cache_rate_threshold_percent: 80, cost_effectiveness_group_ids: [103] })
    const groups = [{ group_id: 103, group_name: '测试不降智' }, { group_id: 999, group_name: '其他不降智' }]
    const items = [
      createFirstTokenMetric({ account_id: 1, account_name: 'cheap-upstream', scheduling_rate_multiplier: .03, cache_rate: .8, effective_input_rate_multiplier: .0084, groups }),
      createFirstTokenMetric({ account_id: 2, account_name: 'high-cache', scheduling_rate_multiplier: .1, cache_rate: .95, effective_input_rate_multiplier: .0145, groups }),
      createFirstTokenMetric({ account_id: 3, account_name: 'cheap-slow', scheduling_rate_multiplier: .001, cache_rate: .99, effective_input_rate_multiplier: .000109, is_fast_pool: false, groups }),
      createFirstTokenMetric({ account_id: 4, account_name: 'cheap-paused', effective_input_rate_multiplier: .0001, groups: [{ group_id: 103, group_name: '测试不降智', intelligence_blocked: true }] })
    ]
    getFirstTokenLatencies.mockResolvedValue({ items, total: items.length })
    const wrapper = mount(DashboardView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true, Line: true } } })
    await flushPromises()
    const sections = wrapper.findAll('[data-testid="first-token-group-section"]')
    const target = sections.find(s => s.text().includes('测试不降智'))!
    const other = sections.find(s => s.text().includes('其他不降智'))!
    const targetRows = target.findAll('[data-testid="first-token-latency-row"]')
    ;['cheap-upstream', 'high-cache', 'cheap-slow', 'cheap-paused'].forEach((name,index) => expect(targetRows[index].text()).toContain(name))
    ;['high-cache', 'cheap-upstream', 'cheap-slow'].forEach((name,index) => expect(other.findAll('[data-testid="first-token-latency-row"]')[index].text()).toContain(name))
    expect(targetRows[0].get('[data-testid="first-token-effective-input-rate"]').text()).toBe('0.0084x')
    expect(target.get('[data-testid="first-token-mobile-row"] [data-testid="first-token-effective-input-rate"]').text()).toBe('0.0084x')
    expect(target.get('[data-testid="first-token-group-cost-priority"]').attributes('aria-pressed')).toBe('true')
    await target.get('[data-testid="first-token-group-cost-priority"]').trigger('click')
    await flushPromises()
    expect(updateGroupCostEffectiveness).toHaveBeenCalledWith(103, false)
    expect(updateFastPoolPrioritySettings).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('keeps unmeasured costs pending and refreshes the displayed upstream estimate', async () => {
    vi.useFakeTimers()
    const first = createFirstTokenMetric({ effective_input_rate_multiplier: .0084 })
    const unknown = createFirstTokenMetric({ account_id: 43, cache_rate: 1, cache_rate_denominator: 0, effective_input_rate_multiplier: null })
    getFirstTokenLatencies.mockResolvedValueOnce({ items: [first, unknown], total: 2 }).mockResolvedValue({ items: [{ ...first, effective_input_rate_multiplier: .0056 }, unknown], total: 2 })
    const wrapper = mount(DashboardView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true, Line: true } } })
    try {
      await flushPromises()
      const values = () => wrapper.findAll('[data-testid="first-token-latency-row"] [data-testid="first-token-effective-input-rate"]').map(cell => cell.text())
      expect(values()).toEqual(['0.0084x', 'admin.dashboard.firstTokenEffectiveInputRatePending'])
      await vi.advanceTimersByTimeAsync(30_000)
      await flushPromises()
      expect(values()).toEqual(['0.0056x', 'admin.dashboard.firstTokenEffectiveInputRatePending'])
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('uses today as default dashboard range', async () => {
    const wrapper = mount(DashboardView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true
        }
      }
    })

    await flushPromises()

    const now = new Date()
    const today = formatLocalDate(now)

    expect(getSnapshotV2).toHaveBeenCalledTimes(1)
    expect(getSnapshotV2).toHaveBeenCalledWith(expect.objectContaining({
      start_date: today,
      end_date: today,
      granularity: 'hour'
    }))
    expect(getFirstTokenLatencies).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })

  it('renders enabled API-key relay first-token predictions', async () => {
    getFirstTokenLatencies.mockResolvedValueOnce({
      items: [
        {
          account_id: 42,
          account_name: 'relay-fast',
          predicted_ms: 4321,
          normal_total_ms: 7400,
          p50_ms: 6000,
          p90_ms: 14000,
          has_prediction: true,
          is_fast_pool: true,
          scheduling_rate_multiplier: 0.045,
          groups: [{ group_id: 10, group_name: 'Alpha' }],
          sample_count: 8,
          window_hours: 6,
          updated_at: '2026-08-12T01:00:00Z',
          slow_streak: 0,
          recovery_fast_streak: 0,
          probe_interval_seconds: 120,
          cache_rate: 0.25,
          cache_read_tokens: 75,
          cache_rate_denominator: 300
        },
        {
          account_id: 44,
          account_name: 'relay-fast-expensive',
          predicted_ms: 2100,
          has_prediction: true,
          is_fast_pool: true,
          scheduling_rate_multiplier: 0.2,
          groups: [{ group_id: 10, group_name: 'Alpha' }],
          sample_count: 9,
          updated_at: '2026-08-12T01:00:00Z',
          slow_streak: 0,
          recovery_fast_streak: 0,
          probe_interval_seconds: 120,
          cache_rate: null,
          cache_read_tokens: 0,
          cache_rate_denominator: 0
        },
        {
          account_id: 43,
          account_name: 'relay-recovering',
          predicted_ms: 7000,
          has_prediction: true,
          is_fast_pool: false,
          scheduling_rate_multiplier: 0.08,
          groups: [{ group_id: 20, group_name: 'Beta' }],
          sample_count: 10,
          updated_at: '2026-08-12T01:00:00Z',
          slow_streak: 0,
          recovery_fast_streak: 1,
          probe_interval_seconds: 60,
          cache_rate: 0,
          cache_read_tokens: 0,
          cache_rate_denominator: 100
        }
      ],
      total: 3
    })

    const wrapper = mount(DashboardView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true
        }
      }
    })
    await flushPromises()

    expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).toContain('relay-fast')
    expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).toContain('7.40s')
    expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).toContain('P50 6.00s / P90 14.00s')
    expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).toContain('Alpha')
    expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).toContain('Beta')
    expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).toContain('admin.dashboard.firstTokenPoolCounts')
    expect(wrapper.findAll('[data-testid="first-token-group-section"]')).toHaveLength(2)
    expect(wrapper.findAll('[data-testid="first-token-latency-row"]')).toHaveLength(3)
    expect(wrapper.findAll('[data-testid="first-token-mobile-row"]')).toHaveLength(3)
    const rows = wrapper.findAll('[data-testid="first-token-latency-row"]')
    expect(rows[0].text()).toContain('relay-fast')
    expect(rows[1].text()).toContain('relay-fast-expensive')
    expect(rows[2].text()).toContain('relay-recovering')
    const pools = wrapper.findAll('[data-testid="first-token-pool"]')
    expect(pools[0].text()).toContain('admin.dashboard.firstTokenFastPool')
    expect(pools[1].text()).toContain('admin.dashboard.firstTokenFastPool')
    expect(pools[2].text()).toContain('admin.dashboard.firstTokenSlowPoolRecovering')
    const predictions = wrapper.findAll('[data-testid="first-token-prediction"]')
    expect(predictions[0].classes()).toContain('text-emerald-600')
    expect(predictions[1].classes()).toContain('text-emerald-600')
    expect(predictions[2].classes()).toContain('text-amber-600')
    const rates = wrapper.findAll('[data-testid="first-token-scheduling-rate"]')
    expect(rates[0].text()).toBe('0.045x')
    expect(rates[1].text()).toBe('0.20x')
    expect(rates[2].text()).toBe('0.08x')
    const cacheRates = wrapper.findAll('[data-testid="first-token-cache-rate"]')
    expect(cacheRates).toHaveLength(6)
    expect(cacheRates.filter((item) => item.text() === '25.0%')).toHaveLength(2)
    expect(cacheRates.filter((item) => item.text() === '100.0%')).toHaveLength(2)
    expect(cacheRates.filter((item) => item.text() === '0.0%')).toHaveLength(2)

    const manualProbeButtons = wrapper.findAll('[data-testid="first-token-manual-probe"]')
    expect(manualProbeButtons).toHaveLength(6)
    await manualProbeButtons[0].trigger('click')
    await flushPromises()
    expect(requestFirstTokenManualProbe).toHaveBeenCalledWith(42)
    expect(getFirstTokenLatencies).toHaveBeenCalledTimes(2)
    expect(showSuccess).toHaveBeenCalledWith('admin.dashboard.firstTokenManualProbeQueued')
    wrapper.unmount()
  })

  it('shows shared account isolation separately for each group', async () => {
    getFirstTokenLatencies.mockResolvedValueOnce({ items: [{
      account_id: 12463, account_name: 'shared-degraded', predicted_ms: 0,
      has_prediction: false, is_fast_pool: false, circuit_broken: true,
      scheduling_rate_multiplier: 0.08, sample_count: 0, window_hours: 6,
      updated_at: '2026-10-05T00:00:00Z', slow_streak: 0, recovery_fast_streak: 0,
      probe_interval_seconds: 60, cache_rate: null, cache_read_tokens: 0, cache_rate_denominator: 0,
      groups: [
        { group_id: 111, group_name: '010不降智', intelligence_exempt: true },
        { group_id: 5, group_name: '013不降智', intelligence_blocked: true }
      ]
    }], total: 1 })
    const wrapper = mount(DashboardView, { global: { stubs: {
      AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true,
      Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true,
      TokenUsageTrend: true, Line: true
    } } })
    await flushPromises()
    const rows = wrapper.findAll('[data-testid="first-token-latency-row"]')
    expect(rows).toHaveLength(2)
    expect(rows[0].text()).toContain('admin.dashboard.firstTokenIntelligenceBlocked')
    expect(rows[1].text()).toContain('admin.dashboard.firstTokenIntelligenceBlocked')
    expect(rows[0].get('button').attributes('disabled')).toBeUndefined()
    expect(rows[1].get('button').attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })

  it('keeps normal accounts ahead of degraded backups in every scheduling strategy', async () => {
    getFirstTokenLatencies.mockResolvedValueOnce({ items: [
      createFirstTokenMetric({ account_id: 1, account_name: 'backup', is_fast_pool: true, groups: [{ group_id: 98, group_name: '不降智-特价', intelligence_blocked: true }] }),
      createFirstTokenMetric({ account_id: 2, account_name: 'normal', is_fast_pool: false, groups: [{ group_id: 98, group_name: '不降智-特价' }] })
    ], total: 2 })
    const wrapper = mount(DashboardView, { global: { stubs: { AppLayout: { template: '<div><slot /></div>' }, LoadingSpinner: true, Icon: true, DateRangePicker: true, Select: true, ModelDistributionChart: true, TokenUsageTrend: true, Line: true } } })
    await flushPromises()
    const rows = wrapper.findAll('[data-testid="first-token-latency-row"]')
    expect(rows[0].text()).toContain('normal')
    expect(rows[1].text()).toContain('backup')
    expect(rows[1].get('[data-testid="first-token-pool"]').text()).toContain('admin.dashboard.firstTokenIntelligenceBlocked')
    expect(wrapper.find('[data-testid="inference-health-detail"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('refreshes first-token metrics periodically and stops after unmount', async () => {
    vi.useFakeTimers()
    const wrapper = mount(DashboardView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true
        }
      }
    })

    try {
      await flushPromises()
      expect(getFirstTokenLatencies).toHaveBeenCalledTimes(1)

      await vi.advanceTimersByTimeAsync(30_000)
      await flushPromises()
      expect(getFirstTokenLatencies).toHaveBeenCalledTimes(2)

      wrapper.unmount()
      await vi.advanceTimersByTimeAsync(30_000)
      expect(getFirstTokenLatencies).toHaveBeenCalledTimes(2)
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('preserves existing metrics when a background refresh fails', async () => {
    vi.useFakeTimers()
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    getFirstTokenLatencies
      .mockResolvedValueOnce({ items: [createFirstTokenMetric()], total: 1 })
      .mockRejectedValueOnce(new Error('temporary refresh failure'))

    const wrapper = mount(DashboardView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true
        }
      }
    })

    try {
      await flushPromises()
      expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).toContain('relay-fast')

      await vi.advanceTimersByTimeAsync(30_000)
      await flushPromises()
      expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).toContain('relay-fast')
      expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).not.toContain('admin.dashboard.firstTokenLatencyFailed')
    } finally {
      wrapper.unmount()
      consoleError.mockRestore()
      vi.useRealTimers()
    }
  })

  it('does not overlap periodic refresh requests', async () => {
    vi.useFakeTimers()
    let finishRefresh: ((value: { items: AccountFirstTokenLatencyMetric[]; total: number }) => void) | undefined
    const pendingRefresh = new Promise<{ items: AccountFirstTokenLatencyMetric[]; total: number }>((resolve) => {
      finishRefresh = resolve
    })
    getFirstTokenLatencies
      .mockResolvedValueOnce({ items: [createFirstTokenMetric()], total: 1 })
      .mockReturnValueOnce(pendingRefresh)

    const wrapper = mount(DashboardView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true
        }
      }
    })

    try {
      await flushPromises()
      await vi.advanceTimersByTimeAsync(60_000)
      expect(getFirstTokenLatencies).toHaveBeenCalledTimes(2)
      finishRefresh?.({ items: [createFirstTokenMetric()], total: 1 })
      await flushPromises()
    } finally {
      wrapper.unmount()
      vi.useRealTimers()
    }
  })

  it('shows an error when a manual first-token probe cannot be queued', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    getFirstTokenLatencies.mockResolvedValueOnce({ items: [createFirstTokenMetric()], total: 1 })
    requestFirstTokenManualProbe.mockRejectedValueOnce(new Error('probe unavailable'))
    const wrapper = mount(DashboardView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true
        }
      }
    })

    try {
      await flushPromises()
      await wrapper.findAll('[data-testid="first-token-manual-probe"]')[0].trigger('click')
      await flushPromises()
      expect(requestFirstTokenManualProbe).toHaveBeenCalledTimes(1)
      expect(getFirstTokenLatencies).toHaveBeenCalledTimes(1)
      expect(showError).toHaveBeenCalledWith('admin.dashboard.firstTokenManualProbeFailed')
    } finally {
      wrapper.unmount()
      consoleError.mockRestore()
    }
  })

  it('renders the first-token error state when the initial request fails', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    getFirstTokenLatencies.mockRejectedValueOnce(new Error('metrics unavailable'))
    const wrapper = mount(DashboardView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true
        }
      }
    })

    try {
      await flushPromises()
      expect(wrapper.get('[data-testid="first-token-latency-panel"]').text()).toContain('admin.dashboard.firstTokenLatencyFailed')
    } finally {
      wrapper.unmount()
      consoleError.mockRestore()
    }
  })

  it('ignores repeated manual probe clicks while the first request is pending', async () => {
    let finishProbe: ((value: { account_id: number; queued: boolean }) => void) | undefined
    const pendingProbe = new Promise<{ account_id: number; queued: boolean }>((resolve) => {
      finishProbe = resolve
    })
    getFirstTokenLatencies.mockResolvedValue({ items: [createFirstTokenMetric()], total: 1 })
    requestFirstTokenManualProbe.mockReturnValueOnce(pendingProbe)
    const wrapper = mount(DashboardView, {
      global: {
        stubs: {
          AppLayout: { template: '<div><slot /></div>' },
          LoadingSpinner: true,
          Icon: true,
          DateRangePicker: true,
          Select: true,
          ModelDistributionChart: true,
          TokenUsageTrend: true,
          Line: true
        }
      }
    })

    try {
      await flushPromises()
      const probeButton = wrapper.findAll('[data-testid="first-token-manual-probe"]')[0]
      await probeButton.trigger('click')
      await probeButton.trigger('click')
      expect(requestFirstTokenManualProbe).toHaveBeenCalledTimes(1)

      finishProbe?.({ account_id: 42, queued: true })
      await flushPromises()
      expect(showSuccess).toHaveBeenCalledWith('admin.dashboard.firstTokenManualProbeQueued')
    } finally {
      wrapper.unmount()
    }
  })
})
