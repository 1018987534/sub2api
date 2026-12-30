<template>
  <section class="card space-y-5 p-5 sm:p-6" data-testid="good-student-rewards">
    <div class="flex items-start gap-3">
      <Icon name="gift" size="md" class="mt-0.5 text-amber-500" />
      <div><h2 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('lottery.goodStudentReward') }}</h2><p class="mt-1 text-sm text-gray-500 dark:text-dark-400">{{ t('admin.lottery.directRewardHint') }}</p></div>
    </div>
    <form class="space-y-3" @submit.prevent="search">
      <div class="flex flex-wrap items-end gap-3">
        <label class="space-y-1.5"><span class="block text-sm font-medium text-gray-700 dark:text-gray-200">{{ t('admin.lottery.rewardTimeRange') }}</span>
          <select v-model="range" class="input" :disabled="sending" :aria-label="t('admin.lottery.rewardTimeRange')">
            <option value="2">{{ t('admin.lottery.rewardLastDays', { days: 2 }) }}</option>
            <option value="7">{{ t('admin.lottery.rewardLastDays', { days: 7 }) }}</option>
            <option value="14">{{ t('admin.lottery.rewardLastDays', { days: 14 }) }}</option>
            <option value="custom">{{ t('admin.lottery.rewardCustomRange') }}</option>
          </select>
        </label>
        <template v-if="range === 'custom'">
          <label class="min-w-0 space-y-1.5"><span class="block text-sm text-gray-700 dark:text-gray-200">{{ t('admin.lottery.rewardStartAt') }}</span><input v-model="customStart" type="datetime-local" class="input max-w-full" :disabled="sending" :aria-label="t('admin.lottery.rewardStartAt')" /></label>
          <label class="min-w-0 space-y-1.5"><span class="block text-sm text-gray-700 dark:text-gray-200">{{ t('admin.lottery.rewardEndAt') }}</span><input v-model="customEnd" type="datetime-local" class="input max-w-full" :disabled="sending" :aria-label="t('admin.lottery.rewardEndAt')" /></label>
        </template>
      </div>
      <div class="flex gap-2">
        <input v-model="query" type="search" class="input min-w-0 flex-1" :aria-label="t('admin.lottery.rewardUsers')" :placeholder="t('admin.lottery.rewardSearchPlaceholder')" :disabled="sending" />
        <button type="submit" class="btn btn-secondary" :disabled="searching || sending">{{ searching ? t('common.loading') : t('common.search') }}</button>
      </div>
    </form>
    <p class="text-xs text-gray-500 dark:text-dark-400">{{ t('admin.lottery.rewardRankingHint') }}</p>
    <div class="overflow-hidden rounded-lg border border-gray-200 dark:border-dark-700">
      <p v-if="searching" role="status" class="p-4 text-sm text-gray-500">{{ t('common.loading') }}</p>
      <div v-else class="overflow-x-auto">
        <table class="w-full text-left text-sm">
          <thead class="bg-gray-50 text-gray-500 dark:bg-dark-800"><tr>
            <th class="w-10 p-3"><input type="checkbox" :checked="allPageSelected" :disabled="sending || !results.length" :aria-label="t('admin.lottery.rewardSelectPage')" @change="togglePage" /></th>
            <th class="p-3 font-medium">{{ t('admin.lottery.rewardUsers') }}</th>
            <th class="whitespace-nowrap p-3 text-right font-medium" aria-sort="descending">{{ t('admin.lottery.rewardRechargeAmount') }} ↓</th>
          </tr></thead>
          <tbody><tr v-for="user in results" :key="user.id" class="border-t border-gray-100 dark:border-dark-700" :data-reward-user="user.id">
            <td class="p-3"><input type="checkbox" :checked="isSelected(user.id)" :disabled="sending || (selected.length >= 100 && !isSelected(user.id))" :aria-label="user.email" @change="toggle(user)" /></td>
            <td class="p-3 text-gray-800 dark:text-gray-200"><p class="break-all">#{{ user.id }} · {{ user.username || user.email }}</p><p v-if="user.username" class="break-all text-xs text-gray-500">{{ user.email }}</p></td>
            <td class="whitespace-nowrap p-3 text-right font-medium tabular-nums text-gray-800 dark:text-gray-200">{{ user.recharge_amount.toFixed(2) }} coins</td>
          </tr><tr v-if="!results.length"><td colspan="3" class="p-4 text-center text-gray-500">{{ t('common.noData') }}</td></tr></tbody>
        </table>
      </div>
      <Pagination v-if="!searching && totalUsers > pageSize" :page="page" :page-size="pageSize" :total="totalUsers" :show-page-size-selector="false" @update:page="loadUsers" />
    </div>
    <div v-if="selected.length" class="flex flex-wrap gap-2">
      <button v-for="user in selected" :key="user.id" type="button" class="max-w-full break-all rounded-lg bg-primary-50 px-3 py-1.5 text-sm text-primary-700 dark:bg-primary-500/10 dark:text-primary-300" :disabled="sending" :aria-label="t('admin.lottery.removeRewardUser', { email: user.email })" @click="toggle(user)">{{ user.email }} ×</button>
    </div>
    <div class="flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
      <label class="space-y-1.5"><span class="block text-sm font-medium text-gray-700 dark:text-gray-200">{{ t('admin.lottery.rewardPerUser') }} (coins)</span><input v-model.number="amount" type="number" min="0.01" max="1000000" step="0.01" class="input sm:w-56" :disabled="sending" :aria-label="t('admin.lottery.rewardPerUser')" /></label>
      <div class="space-y-2 sm:text-right"><p class="text-sm text-gray-500 dark:text-dark-400">{{ t('admin.lottery.rewardSummary', { count: selected.length, total: total.toFixed(2) }) }}</p><button type="button" class="btn btn-primary" :disabled="sending || searching || !valid" @click="confirming = true"><Icon name="gift" size="sm" />{{ sending ? t('admin.lottery.rewardSending') : t('admin.lottery.sendReward') }}</button></div>
    </div>
    <p v-if="lastResult" role="status" class="rounded-lg bg-emerald-50 p-3 text-sm text-emerald-700 dark:bg-emerald-500/10 dark:text-emerald-300">{{ t('admin.lottery.rewardSent', { count: lastResult.awarded_count, total: lastResult.total_amount.toFixed(2) }) }}</p>
    <ConfirmDialog :show="confirming" :title="t('admin.lottery.sendReward')" :message="t('admin.lottery.rewardConfirm', { count: selected.length, amount: Number(amount).toFixed(2), total: total.toFixed(2), users: selected.map(user => user.email).join(', ') })" @confirm="send" @cancel="confirming = false" />
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import Pagination from '@/components/common/Pagination.vue'
import lotteryAPI, { type GoodStudentRewardResult, type GoodStudentRewardUser } from '@/api/lottery'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'

const { t } = useI18n()
const emit = defineEmits<{ sent: [] }>()
const appStore = useAppStore()
const query = ref('')
const range = ref('7')
function localDate(value: Date): string { return new Date(value.getTime() - value.getTimezoneOffset() * 60000).toISOString().slice(0, 16) }
const customStart = ref(localDate(new Date(Date.now() - 7 * 86400000)))
const customEnd = ref(localDate(new Date()))
const results = ref<GoodStudentRewardUser[]>([])
const selected = ref<GoodStudentRewardUser[]>([])
const amount = ref<number | string>('')
const searching = ref(false)
const page = ref(1)
const totalUsers = ref(0)
const pageSize = 20
const sending = ref(false)
const confirming = ref(false)
const lastResult = ref<GoodStudentRewardResult | null>(null)
let request: { signature: string; id: string } | null = null
let generation = 0
let activeFilter: { start_at: string; end_at: string; search: string } | null = null
const total = computed(() => Math.round((Number(amount.value) || 0) * selected.value.length * 100) / 100)
const valid = computed(() => selected.value.length > 0 && selected.value.length <= 100 && Number.isFinite(Number(amount.value)) && Number(amount.value) >= 0.01 && Number(amount.value) <= 1000000 && Math.abs(Number(amount.value) * 100 - Math.round(Number(amount.value) * 100)) < 1e-7)

function toggle(user: GoodStudentRewardUser): void {
  if (sending.value) return
  const index = selected.value.findIndex(item => item.id === user.id)
  if (index >= 0) selected.value.splice(index, 1)
  else if (selected.value.length < 100) selected.value.push(user)
}
const isSelected = (id: number) => selected.value.some(user => user.id === id)
const allPageSelected = computed(() => results.value.length > 0 && results.value.every(user => isSelected(user.id)))
function togglePage(): void {
  if (sending.value) return
  if (allPageSelected.value) selected.value = selected.value.filter(user => !results.value.some(item => item.id === user.id))
  else for (const user of results.value) if (!isSelected(user.id) && selected.value.length < 100) selected.value.push(user)
}
async function search(): Promise<void> {
  if (sending.value) return
  generation++
  selected.value = []
  confirming.value = false
  lastResult.value = null
  results.value = []
  totalUsers.value = 0
  page.value = 1
  const end = range.value === 'custom' ? new Date(customEnd.value) : new Date()
  const start = range.value === 'custom' ? new Date(customStart.value) : new Date(end.getTime() - Number(range.value) * 86400000)
  if (!Number.isFinite(start.getTime()) || !Number.isFinite(end.getTime()) || start >= end) {
    searching.value = false
    activeFilter = null
    appStore.showError(t('admin.lottery.rewardRangeInvalid'))
    return
  }
  activeFilter = { start_at: start.toISOString(), end_at: end.toISOString(), search: query.value.trim() }
  await loadUsers(1)
}
async function loadUsers(nextPage: number): Promise<void> {
  if (!activeFilter || sending.value) return
  const current = ++generation
  searching.value = true
  results.value = []
  try {
    const found = await lotteryAPI.getRewardUsers({ ...activeFilter, page: nextPage, page_size: pageSize })
    if (generation !== current) return
    results.value = found.items
    totalUsers.value = found.total
    page.value = found.page
  } catch (error) {
    if (generation === current) appStore.showError(extractApiErrorMessage(error, t('admin.lottery.rewardSearchFailed')))
  } finally { if (generation === current) searching.value = false }
}
async function send(): Promise<void> {
  confirming.value = false
  if (sending.value || searching.value || !valid.value) return
  const userIDs = selected.value.map(user => user.id).sort((a, b) => a - b)
  const value = Number(amount.value)
  const signature = JSON.stringify([userIDs, value])
  if (!request || request.signature !== signature) request = { signature, id: crypto.randomUUID() }
  sending.value = true
  try {
    lastResult.value = await lotteryAPI.awardGoodStudents({ request_id: request.id, user_ids: userIDs, amount: value })
    selected.value = []
    amount.value = ''
    request = null
    emit('sent')
    window.dispatchEvent(new Event('lottery-availability-changed'))
    appStore.showSuccess(t('admin.lottery.rewardSent', { count: lastResult.value.awarded_count, total: lastResult.value.total_amount.toFixed(2) }))
  } catch (error) { appStore.showError(extractApiErrorMessage(error, t('admin.lottery.rewardFailed'))) }
  finally { sending.value = false }
}
watch([range, customStart, customEnd], search)
onMounted(search)
onBeforeUnmount(() => { generation++ })
</script>
