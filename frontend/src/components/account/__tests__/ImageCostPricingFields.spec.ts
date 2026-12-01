import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { defineComponent, ref } from 'vue'
import ImageCostPricingFields from '../ImageCostPricingFields.vue'
import { isValidImageCostPricing, newImageCostRule, readImageCostPricing, serializeImageCostPricing, type ImageCostFormRule } from '@/utils/accountImageCost'
import { formatMultiplier } from '@/utils/formatters'

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string, params?: { cost?: string; tier?: string }) => params?.cost ?? params?.tier ?? key })
}))

describe('upstream image cost configuration', () => {
  it('distinguishes missing prices from explicit zero and rejects duplicates', () => {
    expect(isValidImageCostPricing([])).toBe(true)
    expect(isValidImageCostPricing([newImageCostRule()])).toBe(false)
    const rule = { model: 'gpt-image-2', price_1k: 0, price_2k: 0, price_4k: 0, rate_multiplier: 0 }
    expect(isValidImageCostPricing([rule])).toBe(true)
    expect(isValidImageCostPricing([rule, { ...rule, model: ' GPT-IMAGE-2 ' }])).toBe(false)
    expect(isValidImageCostPricing([{ ...rule, price_1k: NaN }])).toBe(false)
    expect(isValidImageCostPricing([{ ...rule, model: 'gpt-*' }])).toBe(false)
    expect(readImageCostPricing({ image_cost_pricing: [rule] })).toEqual([rule])
    expect(serializeImageCostPricing([rule])).toEqual([rule])
    expect(formatMultiplier(0.004072, 12)).toBe('0.004072')
    expect(formatMultiplier(0.004072)).toBe('0.0041')
  })

  it('edits independent prices, previews the fee once, and can clear the rules', async () => {
    const Host = defineComponent({
      components: { ImageCostPricingFields },
      setup: () => ({ rules: ref<ImageCostFormRule[]>([]) }),
      template: '<ImageCostPricingFields v-model="rules" :payment-fee-percent="1.8" />'
    })
    const wrapper = mount(Host)
    await wrapper.get('button').trigger('click')
    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    const inputs = wrapper.findAll('input')
    await inputs[0].setValue('gpt-image-2')
    await inputs[1].setValue('1')
    await inputs[2].setValue('2')
    await inputs[3].setValue('4')
    await inputs[4].setValue('0.004')
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('0.00407200')
    await inputs[1].setValue('')
    expect(wrapper.find('[role="alert"]').exists()).toBe(true)
    await wrapper.findAll('button')[1].trigger('click')
    expect(wrapper.findAll('input')).toHaveLength(0)
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
  })
})
