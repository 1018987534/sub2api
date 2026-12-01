<template>
  <section class="mt-4 space-y-3 border-t border-gray-200 pt-3 dark:border-dark-600" data-testid="image-cost-pricing">
    <div class="flex items-center justify-between gap-3">
      <h4 class="text-sm font-medium text-gray-700 dark:text-gray-200">{{ t('admin.accounts.imageCost.title') }}</h4>
      <button type="button" class="text-xs text-primary-600 dark:text-primary-400" :disabled="modelValue.length >= 32" @click="add">
        {{ t('admin.accounts.imageCost.add') }}
      </button>
    </div>
    <p class="input-hint">{{ t('admin.accounts.imageCost.hint') }}</p>
    <div v-for="(rule, index) in modelValue" :key="index" class="space-y-2 rounded-lg border border-gray-200 p-3 dark:border-dark-600">
      <div class="flex items-end gap-2">
        <label class="min-w-0 flex-1 text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.imageCost.model') }}
          <input :value="rule.model" type="text" class="input mt-1" :aria-label="t('admin.accounts.imageCost.model')" @input="setModel(index, $event)" />
        </label>
        <button type="button" class="btn btn-secondary btn-sm" @click="remove(index)">{{ t('common.remove') }}</button>
      </div>
      <div class="grid grid-cols-3 gap-2">
        <label v-for="tier in tiers" :key="tier.key" class="text-xs text-gray-500 dark:text-gray-400">
          {{ t('admin.accounts.imageCost.price', { tier: tier.label }) }}
          <input :value="rule[tier.key]" type="number" min="0" step="any" class="input mt-1" :aria-label="t('admin.accounts.imageCost.price', { tier: tier.label })" @input="setNumber(index, tier.key, $event)" />
        </label>
      </div>
      <label class="block text-xs text-gray-500 dark:text-gray-400">
        {{ t('admin.accounts.imageCost.multiplier') }}
        <input :value="rule.rate_multiplier" type="number" min="0" step="any" class="input mt-1" :aria-label="t('admin.accounts.imageCost.multiplier')" @input="setNumber(index, 'rate_multiplier', $event)" />
      </label>
      <p v-if="preview(rule) !== null" class="input-hint">{{ t('admin.accounts.imageCost.preview', { cost: preview(rule) }) }}</p>
    </div>
    <p v-if="!isValidImageCostPricing(modelValue)" class="text-xs text-red-500" role="alert">{{ t('admin.accounts.imageCost.invalid') }}</p>
  </section>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { applyPaymentFee } from '@/utils/accountPaymentFee'
import { isValidImageCostPricing, newImageCostRule, type ImageCostField, type ImageCostFormRule } from '@/utils/accountImageCost'

const props = defineProps<{ modelValue: ImageCostFormRule[]; paymentFeePercent: number }>()
const emit = defineEmits<{ 'update:modelValue': [value: ImageCostFormRule[]] }>()
const { t } = useI18n()
const tiers = [{ key: 'price_1k', label: '1K' }, { key: 'price_2k', label: '2K' }, { key: 'price_4k', label: '4K' }] as const
const add = () => emit('update:modelValue', [...props.modelValue, newImageCostRule()])
const remove = (index: number) => emit('update:modelValue', props.modelValue.filter((_, i) => i !== index))
const update = (index: number, patch: Partial<ImageCostFormRule>) =>
  emit('update:modelValue', props.modelValue.map((rule, i) => i === index ? { ...rule, ...patch } : rule))
const setModel = (index: number, event: Event) => update(index, { model: (event.target as HTMLInputElement).value })
const setNumber = (index: number, key: ImageCostField, event: Event) => {
  const value = (event.target as HTMLInputElement).value
  update(index, { [key]: value === '' ? '' : Number(value) })
}
const preview = (rule: ImageCostFormRule): string | null => {
  if (!isValidImageCostPricing([rule]) || !Number.isFinite(props.paymentFeePercent) || props.paymentFeePercent < 0 || props.paymentFeePercent > 100) return null
  return (Number(rule.price_1k) * applyPaymentFee(Number(rule.rate_multiplier), props.paymentFeePercent)).toFixed(8)
}
</script>
