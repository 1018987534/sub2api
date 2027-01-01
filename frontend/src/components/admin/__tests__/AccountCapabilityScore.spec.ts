import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import AccountCapabilityScore from '../AccountCapabilityScore.vue'
import type { AccountCapabilityScoreSummary } from '@/types'

const score: AccountCapabilityScoreSummary = {
  account_id: 42, average_score: 83.7, daily_score: 76, scored_days: 3,
  reviewed_samples: 9, latest_samples: 2, latest_date: '2027-01-01',
  window_end: '2027-01-01T12:00:00Z', coverage_complete: false,
  assessment: 'Tool execution checked; long-context evidence remains incomplete.'
}
const render = (value?: AccountCapabilityScoreSummary, error = false) => mount(AccountCapabilityScore, {
  props: { score: value, error }, global: { plugins: [createI18n({ legacy: false, locale: 'zh', missingWarn: false, fallbackWarn: false, messages: {} })] }
})

describe('AccountCapabilityScore', () => {
  it('shows the stored mean, daily evidence and incomplete coverage separately', () => {
    const wrapper = render(score)
    expect(wrapper.get('[data-testid="capability-average"]').text()).toBe('83.7')
    expect(wrapper.text()).toContain('/ 100')
    expect(wrapper.get('[data-testid="capability-details"]').text()).toContain('76.0')
    expect(wrapper.text()).toContain('admin.dashboard.capabilityPartial')
    expect(wrapper.text()).toContain('20:00')
    expect(wrapper.text()).toContain(score.assessment)
  })
  it('keeps unscheduled and insufficient evidence unscored while preserving a real zero', () => {
    expect(render().text()).toBe('admin.dashboard.capabilityUnreviewed')
    expect(render({ ...score, average_score: null, daily_score: null }).text()).not.toContain('/ 100')
    expect(render({ ...score, average_score: 0 }).get('[data-testid="capability-average"]').text()).toBe('0.0')
    expect(render({ ...score, average_score: Number.NaN }).text()).not.toContain('/ 100')
  })
  it('marks failed retrieval instead of presenting old evidence as current', () => {
    const wrapper = render(score, true)
    expect(wrapper.text()).toBe('admin.dashboard.capabilityReadFailed')
    expect(wrapper.find('details').exists()).toBe(false)
  })
})
