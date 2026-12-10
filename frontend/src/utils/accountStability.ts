import type { AccountFirstTokenLatencyMetric } from '@/types'

type Metric = Pick<AccountFirstTokenLatencyMetric, 'stability_rate' | 'stability_success_count' | 'stability_failure_count' | 'stability_excluded_count' | 'stability_window_hours' | 'stability_reliable'>

const reliable = (m: Metric) => m.stability_reliable === true && m.stability_rate != null && Number.isFinite(m.stability_rate)

export function compareAccountStability(left: Metric, right: Metric): number {
  if (reliable(left) !== reliable(right)) return reliable(left) ? -1 : 1
  if (!reliable(left)) return 0
  return (right.stability_rate ?? 0) - (left.stability_rate ?? 0)
}

type Translate = (key: string, values?: Record<string, unknown>) => string

export function accountStabilityLowSamples(metric: Metric): boolean {
  return (metric.stability_success_count ?? 0) + (metric.stability_failure_count ?? 0) > 0 && !reliable(metric)
}

export function formatAccountStabilityRate(metric: Metric, t: Translate): string {
  const count = (metric.stability_success_count ?? 0) + (metric.stability_failure_count ?? 0)
  const rate = metric.stability_rate
  return count > 0 && rate != null && Number.isFinite(rate) ? (rate * 100).toFixed(1) + '%' : t('admin.dashboard.accountStabilityPending')
}

export function formatAccountStabilitySamples(metric: Metric, t: Translate): string {
  return t('admin.dashboard.accountStabilitySamples', { success: metric.stability_success_count ?? 0, failure: metric.stability_failure_count ?? 0, excluded: metric.stability_excluded_count ?? 0, hours: metric.stability_window_hours || 24 })
}

export function formatAccountStability(metric: Metric, t: Translate): string {
  const label = formatAccountStabilityRate(metric, t)
  const samples = formatAccountStabilitySamples(metric, t)
  return label + (accountStabilityLowSamples(metric) ? ' · ' + t('admin.dashboard.accountStabilityLowSamples') : '') + ' · ' + samples
}
