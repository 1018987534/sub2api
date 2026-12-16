<template>
  <div v-for="group in groups" :key="group.id" class="overflow-hidden rounded-2xl border border-primary-200 bg-white shadow-card dark:border-primary-500/30 dark:bg-dark-800/60">
    <div class="space-y-2 px-4 py-4 sm:px-5">
      <h3 class="text-base font-semibold text-gray-900 dark:text-gray-100">{{ group.name }}</h3>
      <p class="text-sm text-gray-500 dark:text-dark-400">{{ tr('groupPriceNote') }}</p>
      <div v-for="(rule, index) in group.rules" :key="index" class="space-y-1 text-sm text-gray-600 dark:text-dark-300">
        <p>{{ tr('timezone') }}: {{ rule.timezone }} · {{ rule.weekdays_only ? tr('weekdaysOnly') : tr('dailyPeriods') }}</p>
        <details v-if="rule.excluded_dates?.length">
          <summary class="cursor-pointer text-primary-700 dark:text-primary-300">{{ t('customModelPlaza.excludedDates', { count: rule.excluded_dates.length }) }}</summary>
          <p class="mt-1 break-words text-xs leading-relaxed">{{ rule.excluded_dates.join('、') }}</p>
        </details>
      </div>
    </div>
    <div v-if="group.tokens.length" class="overflow-x-auto">
      <table class="w-full min-w-[820px] border-collapse text-left text-sm">
        <thead class="border-y border-gray-200 bg-primary-50/60 text-xs text-gray-600 dark:border-dark-700 dark:bg-primary-500/5 dark:text-dark-300">
          <tr><th class="price-cell">{{ tr('model') }}</th><th class="price-cell">{{ tr('period') }}</th><th class="price-cell">{{ tr('fields.input') }}</th><th class="price-cell">{{ tr('fields.output') }}</th><th class="price-cell">{{ tr('cache') }}</th></tr>
        </thead>
        <tbody v-for="entry in group.tokens" :key="entry.id" class="border-b border-gray-100 last:border-0 dark:border-dark-700/60">
          <tr v-for="(row, index) in tokenRows(entry.offer)" :key="index" class="align-top">
            <th v-if="index === 0" :rowspan="tokenRows(entry.offer).length" scope="rowgroup" class="price-cell max-w-[240px] break-words font-medium text-gray-900 dark:text-gray-100">
              {{ entry.id }}<p v-if="entry.offer.note" class="mt-1 text-xs font-normal text-gray-500 dark:text-dark-400">{{ entry.offer.note }}</p>
            </th>
            <td class="price-cell text-xs"><span class="block">{{ row.label }}</span><span v-if="tierLabel(row.tier)" class="text-gray-500">{{ tierLabel(row.tier) }}</span><span class="mt-1 block text-gray-500">{{ tr('unit') }}</span></td>
            <td class="price-cell whitespace-nowrap font-mono text-xs">{{ displayPrice(row.tier.input) }}</td>
            <td class="price-cell whitespace-nowrap font-mono text-xs">{{ displayPrice(row.tier.output) }}</td>
            <td class="price-cell font-mono text-xs"><div class="flex flex-wrap gap-x-2 gap-y-1">
              <span class="whitespace-nowrap">{{ tr('write') }} {{ displayPrice(row.tier.cache_write) }}</span>
              <span v-if="row.tier.cache_write_1h != null" class="whitespace-nowrap">(1h {{ displayPrice(row.tier.cache_write_1h) }})</span>
              <span v-if="row.tier.cache_write_12h != null" class="whitespace-nowrap">(12h {{ displayPrice(row.tier.cache_write_12h) }})</span>
              <span class="whitespace-nowrap">{{ tr('read') }} {{ displayPrice(row.tier.cache_read) }}</span>
            </div></td>
          </tr>
        </tbody>
      </table>
    </div>
    <div v-if="group.units.length" class="overflow-x-auto">
      <table class="w-full min-w-[560px] border-collapse text-left text-sm">
        <thead class="border-y border-gray-200 bg-primary-50/60 text-xs text-gray-600 dark:border-dark-700 dark:bg-primary-500/5 dark:text-dark-300"><tr><th class="price-cell">{{ tr('model') }}</th><th class="price-cell">{{ tr('unitPrice') }}</th><th class="price-cell">{{ tr('billingUnit') }}</th></tr></thead>
        <tbody><tr v-for="entry in group.units" :key="entry.id" class="border-b border-gray-100 last:border-0 dark:border-dark-700/60">
          <th scope="row" class="price-cell font-medium text-gray-900 dark:text-gray-100">{{ entry.id }}</th>
          <td class="price-cell whitespace-nowrap font-mono text-xs">{{ displayPrice(entry.offer.unit_price) }}</td>
          <td class="price-cell text-xs">{{ tr('units.' + entry.offer.unit) }}<span v-if="entry.offer.rounding === 'ceil'"> · {{ tr('roundUp') }}</span><p v-if="entry.offer.note" class="mt-1 text-gray-500">{{ entry.offer.note }}</p></td>
        </tr></tbody>
      </table>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { plazaRateKeys, type CustomPlazaGroupOffer, type CustomPlazaModel, type CustomPlazaTier } from '@/api/customModelPlaza'
import { displayPrice, tierLabel } from './format'

const props = defineProps<{ models: CustomPlazaModel[] }>()
const { t } = useI18n()
const tr = (key: string) => t('customModelPlaza.' + key)
type Entry = { id: string; offer: CustomPlazaGroupOffer }
const groups = computed(() => {
  const result = new Map<number, { id: number; name: string; tokens: Entry[]; units: Entry[]; rules: NonNullable<CustomPlazaGroupOffer['time_pricing']>[] }>()
  for (const model of props.models) for (const offer of model.group_offers ?? []) {
    const group = result.get(offer.group_id) ?? { id: offer.group_id, name: offer.group_name, tokens: [], units: [], rules: [] }
    ;(offer.unit === 'tokens' ? group.tokens : group.units).push({ id: model.id, offer })
    if (offer.time_pricing && !group.rules.some(rule => JSON.stringify(rule) === JSON.stringify(offer.time_pricing))) group.rules.push(offer.time_pricing)
    result.set(offer.group_id, group)
  }
  return [...result.values()]
})

function tokenRows(offer: CustomPlazaGroupOffer) {
  const periods = offer.time_pricing?.periods ?? []
  const rates = [{ label: periods.length ? tr('offPeak') : tr('standard'), multiplier: 1 }, ...periods.map(period => ({
    label: (offer.time_pricing?.weekdays_only ? tr('weekdays') : tr('daily')) + ' ' + period.start_time + '–' + period.end_time,
    multiplier: period.multiplier,
  }))]
  return (offer.tiers ?? []).flatMap(tier => rates.map(rate => {
    const adjusted: CustomPlazaTier = { ...tier }
    for (const key of plazaRateKeys) if (tier[key] != null) adjusted[key] = tier[key]! * rate.multiplier
    return { label: rate.label, tier: adjusted }
  }))
}
</script>

<style scoped>
.price-cell { @apply px-4 py-3 sm:px-5; }
</style>
