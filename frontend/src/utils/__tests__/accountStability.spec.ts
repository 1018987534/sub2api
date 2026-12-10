import { describe, expect, it } from 'vitest'
import { compareAccountStability, formatAccountStability } from '../accountStability'

const t = (key: string, values?: Record<string, unknown>) => values ? `${key} ${JSON.stringify(values)}` : key

describe('account stability', () => {
 it('orders measured accounts before insufficient samples, then by descending stability', () => {
  const measured = { stability_rate: 0.9, stability_reliable: true }
  const better = { stability_rate: 0.99, stability_reliable: true }
  const small = { stability_rate: 1, stability_reliable: false }
  expect(compareAccountStability(better, measured)).toBeLessThan(0)
  expect(compareAccountStability(measured, small)).toBeLessThan(0)
  expect(compareAccountStability(small, {})).toBe(0)
 })
 it('shows unknown values without inventing 100% and displays exact counts', () => {
  const empty = formatAccountStability({}, t)
  expect(empty).toContain('accountStabilityPending')
  expect(empty).not.toContain('100.0%')
  const value = formatAccountStability({ stability_rate: 0.9, stability_success_count: 18, stability_failure_count: 2, stability_excluded_count: 7, stability_reliable: true, stability_window_hours: 24 }, t)
  expect(value).toContain('90.0%')
  expect(value).toContain('"excluded":7')
  expect(value).not.toContain('accountStabilityLowSamples')
 })
 it('labels a one-success sample as insufficient for scheduling', () => {
  expect(formatAccountStability({ stability_rate: 1, stability_success_count: 1, stability_reliable: false }, t)).toContain('100.0% · admin.dashboard.accountStabilityLowSamples')
 })
})
