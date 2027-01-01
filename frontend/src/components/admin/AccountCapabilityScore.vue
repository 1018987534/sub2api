<template>
  <div data-testid="account-capability-score" class="text-xs text-gray-600 dark:text-gray-300">
    <span v-if="error" class="text-amber-600">{{ t('admin.dashboard.capabilityReadFailed') }}</span>
    <span v-else-if="!score">{{ t('admin.dashboard.capabilityUnreviewed') }}</span>
    <details v-else>
      <summary class="cursor-pointer" :title="t('admin.dashboard.capabilityHint')">
        <strong class="font-mono text-sm text-violet-600 dark:text-violet-400" data-testid="capability-average">{{ formatScore(score.average_score) }}</strong>
        <span v-if="validScore(score.average_score)"> / 100</span>
        <div class="mt-0.5 text-gray-500">{{ score.latest_date }} · {{ score.scored_days }}{{ t('admin.dashboard.capabilityDays') }}</div>
      </summary>
      <div class="mt-1.5 space-y-1 whitespace-normal" data-testid="capability-details">
        <p>{{ t('admin.dashboard.capabilityDaily') }}：{{ formatScore(score.daily_score) }} · {{ score.latest_samples }}{{ t('admin.dashboard.capabilitySamples') }}</p>
        <p v-if="!score.coverage_complete" class="text-amber-600">{{ t('admin.dashboard.capabilityPartial') }}</p>
        <p>{{ t('admin.dashboard.capabilityWindowEnd') }}：{{ windowEnd }}</p>
        <p>{{ score.assessment }}</p>
        <p class="text-gray-400">{{ t('admin.dashboard.capabilityHint') }}</p>
      </div>
    </details>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AccountCapabilityScoreSummary } from '@/types'

const props = defineProps<{ score?: AccountCapabilityScoreSummary; error?: boolean }>()
const { t } = useI18n()
const validScore = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value) && value >= 0 && value <= 100
const formatScore = (value: unknown): string => validScore(value) ? value.toFixed(1) : t('admin.dashboard.capabilityUnreviewed')
const windowEnd = computed(() => {
  const date = new Date(props.score?.window_end ?? '')
  if (!Number.isFinite(date.getTime())) return '—'
  return new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' }).format(date)
})
</script>
