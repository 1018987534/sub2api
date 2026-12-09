<template>
  <section class="card space-y-5 p-5 sm:p-6" data-testid="good-student-rewards">
    <div class="flex items-start gap-3">
      <Icon name="gift" size="md" class="mt-0.5 text-amber-500" />
      <div><h2 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('lottery.goodStudentReward') }}</h2><p class="mt-1 text-sm text-gray-500 dark:text-dark-400">{{ t('admin.lottery.directRewardHint') }}</p></div>
    </div>
    <form class="flex gap-2" @submit.prevent="search">
      <input v-model="query" type="search" class="input min-w-0 flex-1" :aria-label="t('admin.lottery.rewardUsers')" :placeholder="t('admin.lottery.rewardSearchPlaceholder')" :disabled="sending" />
      <button type="submit" class="btn btn-secondary" :disabled="searching || sending || !query.trim()">{{ searching ? t('common.loading') : t('common.search') }}</button>
    </form>
    <div v-if="searched" class="max-h-56 overflow-y-auto rounded-lg border border-gray-200 dark:border-dark-700">
      <p v-if="!results.length" class="p-4 text-sm text-gray-500">{{ t('common.noData') }}</p>
      <label v-for="user in results" :key="user.id" class="flex cursor-pointer items-center gap-3 border-b border-gray-100 p-3 last:border-0 dark:border-dark-700">
        <input type="checkbox" :checked="selected.some(item => item.id === user.id)" :disabled="sending || (selected.length >= 100 && !selected.some(item => item.id === user.id))" :aria-label="user.email" @change="toggle(user)" />
        <span class="min-w-0 break-all text-sm text-gray-800 dark:text-gray-200">#{{ user.id }} · {{ user.username || user.email }}<span v-if="user.username" class="ml-2 text-gray-500">{{ user.email }}</span></span>
      </label>
    </div>
    <div v-if="selected.length" class="flex flex-wrap gap-2">
      <button v-for="user in selected" :key="user.id" type="button" class="max-w-full break-all rounded-lg bg-primary-50 px-3 py-1.5 text-sm text-primary-700 dark:bg-primary-500/10 dark:text-primary-300" :disabled="sending" :aria-label="t('admin.lottery.removeRewardUser', { email: user.email })" @click="toggle(user)">{{ user.email }} ×</button>
    </div>
    <div class="flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
      <label class="space-y-1.5"><span class="block text-sm font-medium text-gray-700 dark:text-gray-200">{{ t('admin.lottery.rewardPerUser') }} (coins)</span><input v-model.number="amount" type="number" min="0.01" max="1000000" step="0.01" class="input sm:w-56" :disabled="sending" :aria-label="t('admin.lottery.rewardPerUser')" /></label>
      <div class="space-y-2 sm:text-right"><p class="text-sm text-gray-500 dark:text-dark-400">{{ t('admin.lottery.rewardSummary', { count: selected.length, total: total.toFixed(2) }) }}</p><button type="button" class="btn btn-primary" :disabled="sending || !valid" @click="confirming = true"><Icon name="gift" size="sm" />{{ sending ? t('admin.lottery.rewardSending') : t('admin.lottery.sendReward') }}</button></div>
    </div>
    <p v-if="lastResult" role="status" class="rounded-lg bg-emerald-50 p-3 text-sm text-emerald-700 dark:bg-emerald-500/10 dark:text-emerald-300">{{ t('admin.lottery.rewardSent', { count: lastResult.awarded_count, total: lastResult.total_amount.toFixed(2) }) }}</p>
    <ConfirmDialog :show="confirming" :title="t('admin.lottery.sendReward')" :message="t('admin.lottery.rewardConfirm', { count: selected.length, amount: Number(amount).toFixed(2), total: total.toFixed(2), users: selected.map(user => user.email).join(', ') })" @confirm="send" @cancel="confirming = false" />
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import * as usersAPI from '@/api/admin/users'
import lotteryAPI, { type GoodStudentRewardResult } from '@/api/lottery'
import type { AdminUser } from '@/types'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'

const { t } = useI18n()
const appStore = useAppStore()
const query = ref('')
const results = ref<AdminUser[]>([])
const selected = ref<AdminUser[]>([])
const amount = ref<number | string>('')
const searching = ref(false)
const searched = ref(false)
const sending = ref(false)
const confirming = ref(false)
const lastResult = ref<GoodStudentRewardResult | null>(null)
let request: { signature: string; id: string } | null = null
let generation = 0
const total = computed(() => Math.round((Number(amount.value) || 0) * selected.value.length * 100) / 100)
const valid = computed(() => selected.value.length > 0 && selected.value.length <= 100 && Number.isFinite(Number(amount.value)) && Number(amount.value) >= 0.01 && Number(amount.value) <= 1000000 && Math.abs(Number(amount.value) * 100 - Math.round(Number(amount.value) * 100)) < 1e-7)

function toggle(user: AdminUser): void {
  if (sending.value) return
  const index = selected.value.findIndex(item => item.id === user.id)
  if (index >= 0) selected.value.splice(index, 1)
  else if (selected.value.length < 100) selected.value.push(user)
}
async function search(): Promise<void> {
  const value = query.value.trim()
  if (!value || searching.value) return
  const current = ++generation
  searching.value = true
  searched.value = false
  try {
    const found = /^[0-9]+$/.test(value)
      ? [await usersAPI.getById(Number(value))]
      : (await usersAPI.list(1, 20, { search: value, status: 'active' })).items
    if (generation !== current || query.value.trim() !== value) return
    results.value = found.filter(user => user.status === 'active')
    searched.value = true
  } catch (error) { appStore.showError(extractApiErrorMessage(error, t('admin.lottery.rewardSearchFailed'))) }
  finally { if (generation === current) searching.value = false }
}
async function send(): Promise<void> {
  confirming.value = false
  if (sending.value || !valid.value) return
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
    window.dispatchEvent(new Event('lottery-availability-changed'))
    appStore.showSuccess(t('admin.lottery.rewardSent', { count: lastResult.value.awarded_count, total: lastResult.value.total_amount.toFixed(2) }))
  } catch (error) { appStore.showError(extractApiErrorMessage(error, t('admin.lottery.rewardFailed'))) }
  finally { sending.value = false }
}
onBeforeUnmount(() => { generation++ })
</script>
