<template>
  <section class="card p-4" data-testid="output-quality-panel" :aria-label="t('outputQuality.title')">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h2 class="text-sm font-semibold text-gray-900 dark:text-gray-100">{{ t('outputQuality.title') }}</h2>
        <p class="mt-1 text-xs text-gray-500">{{ t('outputQuality.scope') }}</p>
      </div>
      <button type="button" class="btn btn-secondary text-xs" :disabled="loading" data-testid="quality-refresh" @click="load">
        {{ t('outputQuality.refresh') }}
      </button>
    </div>
    <p v-if="failed" class="mt-2 text-xs text-amber-700 dark:text-amber-400" role="alert">{{ t('outputQuality.failed') }}</p>
    <p class="mt-2 text-xs text-gray-500" data-testid="quality-state">{{ stateLabel }}</p>
    <div class="mt-3 grid grid-cols-2 gap-3 sm:grid-cols-4">
      <div><p class="text-xs text-gray-500">{{ t('outputQuality.blankCalls') }}</p><p class="text-xl font-semibold" data-testid="quality-blank">{{ observed ? data?.blank_calls : '—' }}</p></div>
      <div><p class="text-xs text-gray-500">{{ t('outputQuality.textGapCalls') }}</p><p class="text-xl font-semibold text-amber-700 dark:text-amber-400" data-testid="quality-text-gap">{{ data?.totals_available ? (data.text_gap_calls ?? '—') : '—' }}</p></div>
      <div><p class="text-xs text-gray-500">{{ t('outputQuality.totalCalls') }}</p><p class="text-xl font-semibold" data-testid="quality-total">{{ data?.totals_available ? data.total_calls : '—' }}</p></div>
      <div><p class="text-xs text-gray-500">{{ t('outputQuality.observedCalls') }}</p><p class="text-xl font-semibold" data-testid="quality-observed">{{ data?.totals_available ? data.observed_calls : '—' }}</p></div>
    </div>
    <p v-if="data?.totals_available" class="mt-2 text-xs text-gray-500">{{ t('outputQuality.coverage', { observed: data.observed_calls, total: data.total_calls }) }}</p>
    <p v-if="data?.current_detector" class="mt-1 text-xs text-gray-500" data-testid="quality-current">{{ t('outputQuality.currentDetector', { time: formatTime(data.current_detector.since), observed: data.current_detector.observed_calls, total: data.current_detector.total_calls }) }}</p>
    <p v-if="data?.non_text_calls" class="mt-1 text-xs text-gray-500">{{ t('outputQuality.nonText', { count: data.non_text_calls }) }}</p>
    <p v-if="data?.text_gap_calls" class="mt-2 text-xs text-amber-700 dark:text-amber-400" role="status">{{ t('outputQuality.textGapNote') }}</p>
    <details v-if="gaps.length" class="mt-2 text-xs text-gray-500" data-testid="quality-gaps">
      <summary class="cursor-pointer">{{ t('outputQuality.gapsTitle') }}</summary>
      <ul class="mt-1 space-y-1"><li v-for="gap in gaps" :key="gap.reason">{{ t('outputQuality.gaps.' + gap.label) }}：{{ gap.count }}</li></ul>
    </details>
    <p v-if="observed" class="mt-1 text-xs text-gray-500">{{ t('outputQuality.messages', { count: data?.blank_messages ?? 0 }) }}</p>
    <p v-if="data && data.unmatched_blank_calls > 0" class="mt-2 text-xs text-amber-700 dark:text-amber-400">{{ t('outputQuality.pendingNote', { count: data.unmatched_blank_calls }) }}</p>
    <div v-if="data?.accounts.length" class="mt-4 overflow-x-auto">
      <table class="w-full text-left text-xs">
        <thead><tr class="border-b border-gray-200 text-gray-500 dark:border-gray-700">
          <th class="py-2 pr-3">{{ t('outputQuality.account') }}</th>
          <th class="px-2">{{ t('outputQuality.blankCalls') }}</th><th class="px-2">{{ t('outputQuality.textGapCalls') }}</th><th class="px-2">{{ t('outputQuality.totalCalls') }}</th>
          <th class="px-2">{{ t('outputQuality.observedCalls') }}</th><th class="px-2">{{ t('outputQuality.lastBlank') }}</th>
          <th class="px-2">{{ t('outputQuality.pending') }}</th>
        </tr></thead>
        <tbody><tr v-for="row in rows" :key="row.account_id" class="border-b border-gray-100 dark:border-gray-800" data-testid="quality-account">
          <td class="max-w-56 truncate py-2 pr-3" :title="row.account">{{ row.account }}</td>
          <td class="px-2">{{ row.observed_calls > 0 ? row.blank_calls : '—' }}</td><td class="px-2 text-amber-700 dark:text-amber-400" data-testid="quality-account-text-gap">{{ row.text_gap_calls ?? '—' }}</td><td class="px-2">{{ row.total_calls }}</td>
          <td class="px-2">{{ row.observed_calls }}</td><td class="whitespace-nowrap px-2">{{ formatTime(row.last_blank_at) }}</td>
          <td class="px-2">{{ row.unmatched_blank_calls }}</td>
        </tr></tbody>
      </table>
      <button v-if="!showAll && data.accounts.length > 20" type="button" class="mt-2 text-xs text-primary-600" @click="showAll = true">{{ t('outputQuality.showAll', { count: data.accounts.length }) }}</button>
    </div>
    <p v-else-if="!loading" class="mt-3 text-xs text-gray-500">{{ t('outputQuality.noData') }}</p>
    <p class="mt-3 text-xs text-gray-500">{{ t('outputQuality.definition') }}</p>
    <p v-if="data?.updated_at" class="mt-1 text-xs text-gray-400">{{ t('outputQuality.updated', { time: formatTime(data.updated_at), timezone: data.timezone }) }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getOutputQuality, type OutputQualitySnapshot } from '@/api/admin/dashboard'

const { t } = useI18n()
const data = ref<OutputQualitySnapshot | null>(null)
const loading = ref(false)
const failed = ref(false)
const showAll = ref(false)
let alive = true
let timer: ReturnType<typeof setInterval> | undefined
let controller: AbortController | undefined
const observed = computed(() => (data.value?.observed_calls ?? 0) > 0)
const gaps = computed(() => Object.entries(data.value?.coverage_gaps ?? {}).filter(([, count]) => count > 0).map(([reason, count]) => ({
  reason, count,
  label: reason === 'no_telemetry' ? 'notCollected' : reason === 'legacy_partial' ? 'legacy' : ['stream_failed', 'missing_terminal', 'response_incomplete', 'incomplete_message', 'missing_text_terminal'].includes(reason) ? 'incomplete' : ['observer_busy', 'item_limit', 'blank_item_limit', 'choice_limit'].includes(reason) ? 'budget' : reason === 'empty_text' || reason === 'no_output' ? 'empty' : 'unknown'
})))
const rows = computed(() => showAll.value ? (data.value?.accounts ?? []) : (data.value?.accounts ?? []).slice(0, 20))
const stateLabel = computed(() => {
  switch (data.value?.status) {
    case 'ready': return t('outputQuality.ready')
    case 'partial': return t('outputQuality.partial')
    case 'stale': return t('outputQuality.stale')
    case 'catching_up': return t('outputQuality.catchingUp')
    default: return t('outputQuality.unavailable')
  }
})
function formatTime(value: string | null): string {
  if (!value) return '—'
  const date = new Date(value)
  if (!Number.isFinite(date.getTime())) return '—'
  try { return date.toLocaleString(undefined, { timeZone: data.value?.timezone || undefined }) }
  catch { return date.toLocaleString() }
}
async function load() {
  if (!alive || loading.value || document.visibilityState === 'hidden') return
  loading.value = true
  controller = new AbortController()
  try {
    const next = await getOutputQuality(controller.signal)
    if (!alive) return
    if (next.scope !== 'gpt_groups' || next.group_platform !== 'openai') throw new Error('Unexpected statistics scope')
    data.value = next
    failed.value = false
  } catch {
    if (alive) failed.value = true
  } finally { if (alive) loading.value = false }
}
onMounted(() => { void load(); timer = setInterval(() => { void load() }, 60_000) })
onBeforeUnmount(() => { alive = false; if (timer) clearInterval(timer); controller?.abort() })
</script>
