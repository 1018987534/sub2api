import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import CustomModelPriceTable from '../CustomModelPriceTable.vue'
import zh from '@/i18n/locales/zh/customModelPlaza'
import type { CustomPlazaModel, CustomPlazaGroupOffer } from '@/api/customModelPlaza'

const offer = (unit: CustomPlazaGroupOffer['unit'], rest = {}): CustomPlazaGroupOffer => ({ group_id: 128, group_name: 'DeepSeek 官key（峰谷）', unit, ...rest })
const models: CustomPlazaModel[] = [
  { id: 'deepseek-v4-pro', family: 'deepseek', tiers: [{ min_tokens: 0, max_tokens: 0, input: 9, output: 27 }], group_offers: [offer('tokens', {
    tiers: [{ min_tokens: 0, max_tokens: 0, input: 4.5, output: 13.5, cache_read: 0.15, cache_write: 0 }],
    time_pricing: { timezone: 'Asia/Shanghai', weekdays_only: true, excluded_dates: ['10-01', '10-02'], periods: [{ start_time: '09:00', end_time: '12:00', multiplier: 2 }, { start_time: '14:00', end_time: '18:00', multiplier: 2 }] },
  })] },
  { id: 'deepseek-search', family: 'deepseek', group_only: true, tiers: [{ min_tokens: 0, max_tokens: 0 }], group_offers: [offer('requests', { unit_price: 0.005 })] },
  { id: 'deepseek-asr', family: 'deepseek', group_only: true, tiers: [{ min_tokens: 0, max_tokens: 0 }], group_offers: [offer('seconds', { unit_price: 0.0001083333, rounding: 'ceil' })] },
]
const render = () => mount(CustomModelPriceTable, { props: { family: 'DeepSeek', models }, global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { customModelPlaza: zh } } })] } })

describe('group-specific reference prices', () => {
  it('shows base and both peak prices, explicit holidays and weekend scope', () => {
    const wrapper = render()
    const text = wrapper.text()
    expect(text).toContain('DeepSeek 官key（峰谷）')
    expect(text).toContain('4.50 coins')
    expect(text).toContain('13.50 coins')
    expect(text).toContain('0.15 coins')
    expect(text).toContain('9.00 coins')
    expect(text).toContain('27.00 coins')
    expect(text).toContain('0.30 coins')
    expect(text).toContain('工作日 09:00–12:00')
    expect(text).toContain('工作日 14:00–18:00')
    expect(text).toContain('Asia/Shanghai')
    expect(text).toContain('周末及以下日期全天低谷')
    expect(text).toContain('10-01、10-02')
    expect(text).toContain('查看 2 个全天低谷日期')
    expect(text).not.toMatch(/上游|upstream|账单型号|供应商/i)
  })
  it('keeps tools out of the token table and preserves exact unit precision', () => {
    const wrapper = render()
    const tables = wrapper.findAll('table')
    expect(tables).toHaveLength(3)
    expect(tables[0].text()).not.toContain('deepseek-search')
    expect(tables[1].text()).toContain('0.005 coins')
    expect(tables[1].text()).toContain('0.0001083333 coins')
    expect(tables[1].text()).toContain('每秒 · 向上取整')
    expect(tables[2].text()).toContain('deepseek-v4-pro')
    expect(tables[2].text()).not.toContain('deepseek-asr')
  })
})
