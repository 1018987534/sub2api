<template>
  <section class="card space-y-4 p-5 sm:p-6" data-testid="good-student-reward-history" :aria-busy="loading">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div>
        <h2 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('admin.lottery.rewardRecords') }}</h2>
        <p class="mt-1 text-sm text-gray-500 dark:text-dark-400">{{ t('admin.lottery.rewardRecordsHint') }}</p>
      </div>
      <button type="button" class="btn btn-secondary" :disabled="loading" @click="loadRecords(requestedPage)"><Icon name="refresh" size="sm" :class="loading ? 'animate-spin' : ''" />{{ t('common.refresh') }}</button>
    </div>
    <form class="flex flex-col gap-3 sm:flex-row sm:items-end" @submit.prevent="applyFilters">
      <label class="space-y-1.5">
        <span class="block text-sm font-medium text-gray-700 dark:text-gray-200">{{ t('admin.lottery.rewardRecordStatus') }}</span>
        <select v-model="status" class="input" :aria-label="t('admin.lottery.rewardRecordStatus')" @change="applyFilters">
          <option value="">{{ t('admin.lottery.rewardAllStatuses') }}</option>
          <option value="pending">{{ t('admin.lottery.rewardPending') }}</option>
          <option value="claimed">{{ t('admin.lottery.rewardClaimed') }}</option>
          <option value="credited">{{ t('admin.lottery.rewardCredited') }}</option>
        </select>
      </label>
      <div class="flex min-w-0 flex-1 gap-2">
        <input v-model="query" type="search" maxlength="200" class="input min-w-0 flex-1" :aria-label="t('admin.lottery.rewardRecords')" :placeholder="t('admin.lottery.rewardSearchPlaceholder')" />
        <button type="submit" class="btn btn-secondary">{{ t('common.search') }}</button>
      </div>
    </form>
    <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
    <p v-if="loading" role="status" class="text-sm text-gray-500 dark:text-dark-400">{{ t('common.loading') }}</p>
    <p v-else class="text-xs text-gray-500 dark:text-dark-400">{{ t('admin.lottery.rewardRecordsCount', { count: total }) }}</p>
    <div class="overflow-hidden rounded-lg border border-gray-200 dark:border-dark-700">
      <div class="overflow-x-auto">
        <table class="w-full min-w-[900px] text-left text-sm">
          <thead class="bg-gray-50 text-gray-500 dark:bg-dark-800"><tr>
            <th class="p-3 font-medium">{{ t('admin.lottery.rewardUsers') }}</th>
            <th class="p-3 text-right font-medium">{{ t('admin.lottery.prizeAmount') }}</th>
            <th class="p-3 font-medium">{{ t('admin.lottery.rewardRecordStatus') }}</th>
            <th class="p-3 font-medium">{{ t('admin.lottery.rewardSentAt') }}</th>
            <th class="p-3 font-medium">{{ t('admin.lottery.rewardReceivedAt') }}</th>
            <th class="p-3 font-medium">{{ t('admin.lottery.rewardSender') }}</th>
          </tr></thead>
          <tbody>
            <tr v-for="record in records" :key="`${record.request_id}:${record.user_id}`" class="border-t border-gray-100 dark:border-dark-700" :data-reward-record="`${record.request_id}:${record.user_id}`">
              <td class="max-w-64 break-all p-3 text-gray-800 dark:text-gray-200"><p>#{{ record.user_id }} · {{ record.username || record.email }}</p><p v-if="record.username" class="text-xs text-gray-500">{{ record.email }}</p></td>
              <td class="whitespace-nowrap p-3 text-right font-medium tabular-nums text-gray-800 dark:text-gray-200">{{ record.amount.toFixed(2) }} coins</td>
              <td class="whitespace-nowrap p-3"><span class="badge" :class="record.status === 'pending' ? 'badge-warning' : 'badge-success'">{{ statusLabel(record.status) }}</span></td>
              <td class="whitespace-nowrap p-3 text-gray-600 dark:text-dark-300">{{ date(record.created_at) }}</td>
              <td class="whitespace-nowrap p-3 text-gray-600 dark:text-dark-300">{{ date(record.claimed_at || record.credited_at) }}</td>
              <td class="max-w-64 break-all p-3 text-gray-600 dark:text-dark-300">#{{ record.created_by }} · {{ record.creator_email }}</td>
            </tr>
            <tr v-if="!loading && !error && !records.length"><td colspan="6" class="p-5 text-center text-gray-500">{{ t('admin.lottery.rewardRecordsEmpty') }}</td></tr>
          </tbody>
        </table>
      </div>
      <Pagination v-if="total > pageSize" :page="page" :page-size="pageSize" :total="total" :show-page-size-selector="false" @update:page="loadRecords" />
    </div>
  </section>
</template>

<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import Pagination from '@/components/common/Pagination.vue'
import lotteryAPI, { type GoodStudentRewardRecord, type GoodStudentRewardStatus } from '@/api/lottery'
import { extractApiErrorMessage } from '@/utils/apiError'

const props = withDefaults(defineProps<{ refreshKey?: number }>(), { refreshKey: 0 })
const { t } = useI18n()
const query = ref('')
const status = ref<GoodStudentRewardStatus | ''>('')
const records = ref<GoodStudentRewardRecord[]>([])
const page = ref(1)
const total = ref(0)
const pageSize = 20
const loading = ref(false)
const error = ref('')
const requestedPage = ref(1)
let generation = 0
let filters: { status: GoodStudentRewardStatus | ''; search: string } = { status: '', search: '' }

function date(value: string | null): string { return value ? new Date(value).toLocaleString() : '—' }
function statusLabel(value: GoodStudentRewardStatus): string {
  return t({ pending: 'admin.lottery.rewardPending', claimed: 'admin.lottery.rewardClaimed', credited: 'admin.lottery.rewardCredited' }[value])
}
function applyFilters(): void {
  filters = { status: status.value, search: query.value.trim() }
  void loadRecords(1)
}
async function loadRecords(nextPage: number): Promise<void> {
  const current = ++generation
  requestedPage.value = nextPage
  loading.value = true
  error.value = ''
  try {
    const found = await lotteryAPI.getRewardRecords({ ...filters, page: nextPage, page_size: pageSize })
    if (current !== generation) return
    records.value = found.items
    total.value = found.total
    page.value = found.page
  } catch (cause) {
    if (current === generation) error.value = extractApiErrorMessage(cause, t('admin.lottery.rewardRecordsFailed'))
  } finally { if (current === generation) loading.value = false }
}
watch(() => props.refreshKey, () => { void loadRecords(1) })
onMounted(() => { void loadRecords(1) })
onBeforeUnmount(() => { generation++ })
</script>
