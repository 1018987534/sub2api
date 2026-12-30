<template>
  <div v-if="rows.length" class="overflow-hidden rounded-xl border border-gray-200 dark:border-dark-700">
    <table :aria-label="rankingOnly ? '模型候选排名' : '模型预测概率'" class="w-full table-fixed text-sm text-gray-900 dark:text-gray-100">
      <thead class="bg-gray-50 text-xs text-gray-600 dark:bg-dark-900 dark:text-gray-400">
        <tr>
          <th scope="col" class="w-3/5 px-4 py-2 text-left font-medium sm:w-2/5">候选模型</th>
          <th scope="col" class="px-4 py-2 text-right font-medium">{{ rankingOnly ? '排名' : '预测概率' }}</th>
        </tr>
      </thead>
      <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
        <tr v-for="(row, index) in rows" :key="row.name">
          <th scope="row" class="break-words py-2 pl-4 text-left font-medium">{{ row.name }}</th>
          <td class="px-4 py-2">
            <div class="flex items-center justify-end gap-3">
              <div v-if="!rankingOnly && row.percent" aria-hidden="true" class="hidden h-1.5 flex-1 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700 sm:block">
                <div class="h-full rounded-full bg-primary-500" :style="{ width: row.percent }" />
              </div>
              <span class="w-16 shrink-0 text-right font-semibold tabular-nums">{{ rankingOnly ? '第 ' + (index + 1) + ' 名' : row.percent ?? '未校准' }}</span>
            </div>
          </td>
        </tr>
      </tbody>
    </table>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { DubiasCandidate } from '@/api/intelligence'

const props = defineProps<{ candidates?: DubiasCandidate[]; rankingOnly?: boolean }>()
// The reference bank, not just these five rows, is the denominator.
const rows = computed(() => (props.candidates ?? []).slice(0, 5).map(({ display_name, probability }) => ({
  name: display_name,
  percent: probability != null && probability >= 0 && probability <= 1
    ? (probability * 100).toFixed(1) + '%'
    : null,
})))
</script>
