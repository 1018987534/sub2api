import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, shallowMount } from '@vue/test-utils'
import OpsSettingsDialog from '../OpsSettingsDialog.vue'

const { opsAPI, showError } = vi.hoisted(() => ({
  opsAPI: {
    getAlertRuntimeSettings: vi.fn(), getEmailNotificationConfig: vi.fn(),
    getAdvancedSettings: vi.fn(), getMetricThresholds: vi.fn(),
    updateAlertRuntimeSettings: vi.fn(), updateEmailNotificationConfig: vi.fn(),
    updateAdvancedSettings: vi.fn(), updateMetricThresholds: vi.fn(),
  }, showError: vi.fn(),
}))
vi.mock('@/api/admin/ops', () => ({ opsAPI }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess: vi.fn() }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
const initialConfig = () => ({
  account_error: { enabled: true, recipients: ['owner@example.com'] },
  alert: { enabled: false, recipients: [] }, report: { enabled: false, recipients: [] },
})
async function open() {
  const wrapper = shallowMount(OpsSettingsDialog, { props: { show: false }, global: { stubs: {
    BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
    Toggle: { props: ['modelValue'], emits: ['update:modelValue'], template: '<input type="checkbox" :checked="modelValue" @change="$emit(\'update:modelValue\', $event.target.checked)" />' },
  } } })
  await wrapper.setProps({ show: true }); await flushPromises()
  return wrapper
}
describe('account error email in actual ops settings', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    opsAPI.getAlertRuntimeSettings.mockResolvedValue({ evaluation_interval_seconds: 30 })
    opsAPI.getEmailNotificationConfig.mockResolvedValue(initialConfig())
    opsAPI.getAdvancedSettings.mockResolvedValue({ aggregation: { aggregation_enabled: true }, data_retention: { error_log_retention_days: 7, minute_metrics_retention_days: 7, hourly_metrics_retention_days: 7 } })
    opsAPI.getMetricThresholds.mockResolvedValue({ sla_percent_min: 98 })
  })
  it('loads and saves recipients and switch while preserving other email settings', async () => {
    const wrapper = await open()
    const editor = wrapper.get('[data-testid="account-error-config"]')
    expect(editor.text()).toContain('owner@example.com')
    await editor.get('input[type="email"]').setValue('New@Example.com')
    await editor.get('input[type="email"]').trigger('keydown.enter')
    await editor.get('input[type="checkbox"]').setValue(false)
    await wrapper.get('button.btn-primary').trigger('click'); await flushPromises()
    expect(opsAPI.updateEmailNotificationConfig).toHaveBeenCalledWith({
      ...initialConfig(), account_error: { enabled: false, recipients: ['owner@example.com', 'new@example.com'] },
    })
    expect(wrapper.emitted('saved')).toHaveLength(1)
  })
  it('rejects invalid input and blocks enabled reminders without recipients', async () => {
    const wrapper = await open()
    const editor = wrapper.get('[data-testid="account-error-config"]')
    await editor.get('input[type="email"]').setValue('invalid')
    await editor.get('input[type="email"]').trigger('keydown.enter')
    expect(showError).toHaveBeenCalledWith('common.invalidEmail')
    await editor.get('button[aria-label="common.delete owner@example.com"]').trigger('click')
    expect(wrapper.text()).toContain('admin.ops.email.validation.accountErrorRecipientsRequired')
    expect(wrapper.get('button.btn-primary').attributes('disabled')).toBeDefined()
    expect(opsAPI.updateEmailNotificationConfig).not.toHaveBeenCalled()
  })
})
