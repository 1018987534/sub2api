<template>
  <section class="space-y-2" data-test="account-blacklist">
    <label for="blocked-account-search" class="input-label">{{ t('admin.users.accountBlacklist.title') }}</label>
    <p class="input-hint">{{ t('admin.users.accountBlacklist.hint') }}</p>
    <div v-if="modelValue.length" class="space-y-1">
      <div v-for="id in modelValue" :key="id" class="flex min-w-0 items-center justify-between gap-2 text-sm">
        <span class="truncate">#{{ id }} {{ names.get(id) || '' }}</span>
        <button type="button" class="btn btn-ghost shrink-0 px-2 py-1" :disabled="disabled" :data-test="'unblock-' + id" :aria-label="t('admin.users.accountBlacklist.remove', { id })" @click="remove(id)">
          <Icon name="x" size="sm" />
        </button>
      </div>
      <button type="button" class="text-sm text-primary-600 dark:text-primary-400" :disabled="disabled" data-test="clear-blacklist" @click="emit('update:modelValue', [])">{{ t('admin.users.accountBlacklist.clear') }}</button>
    </div>
    <input id="blocked-account-search" v-model="query" type="search" class="input" autocomplete="off" :disabled="disabled" :placeholder="t('admin.users.accountBlacklist.search')" @focus="loadAccounts" @input="scheduleSearch" @keydown.esc="results = []" />
    <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
    <div v-if="results.length" class="max-h-48 overflow-y-auto divide-y divide-gray-100 rounded border border-gray-200 dark:divide-dark-700 dark:border-dark-600">
      <button v-for="account in results" :key="account.id" type="button" class="flex w-full min-w-0 items-center justify-between gap-2 px-3 py-2 text-left text-sm hover:bg-gray-50 disabled:opacity-50 dark:hover:bg-dark-700" :disabled="disabled || modelValue.includes(account.id) || modelValue.length >= 1000" :data-test="'block-' + account.id" @click="add(account.id)">
        <span class="min-w-0 truncate">#{{ account.id }} {{ account.name }}</span>
        <span class="shrink-0 text-xs text-gray-500">{{ account.platform }}</span>
        <Icon v-if="modelValue.includes(account.id)" name="check" size="sm" />
        <Icon v-else name="plus" size="sm" />
      </button>
    </div>
    <p v-else-if="searched && !error" class="text-sm text-gray-500">{{ t('admin.users.accountBlacklist.empty') }}</p>
  </section>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import type { AccountListItem } from '@/types'
import Icon from '@/components/icons/Icon.vue'

const props = defineProps<{ modelValue: number[], accounts?: { id: number, name: string }[], disabled?: boolean }>()
const emit = defineEmits<{ (event: 'update:modelValue', value: number[]): void }>()
const { t } = useI18n()
const query = ref('')
const results = ref<AccountListItem[]>([])
const names = ref(new Map<number, string>())
watch(() => props.accounts, items => {
  for (const item of items || []) names.value.set(item.id, item.name)
}, { immediate: true })
const error = ref('')
const searched = ref(false)
let timer: ReturnType<typeof setTimeout> | undefined
let controller: AbortController | undefined
let requestID = 0

function add(id: number) {
  if (!props.modelValue.includes(id)) emit('update:modelValue', [...props.modelValue, id])
}
function remove(id: number) {
  emit('update:modelValue', props.modelValue.filter(value => value !== id))
}
function scheduleSearch() {
  clearTimeout(timer)
  controller?.abort()
  requestID += 1
  timer = setTimeout(loadAccounts, 250)
}
async function loadAccounts() {
  clearTimeout(timer)
  controller?.abort()
  controller = new AbortController()
  const current = ++requestID
  error.value = ''
  try {
    const data = await adminAPI.accounts.list(1, 30, { search: query.value.trim() || undefined, lite: 'true', include_scheduler_score: 'false' }, { signal: controller.signal })
    if (current !== requestID) return
    results.value = data.items
    for (const item of data.items) names.value.set(item.id, item.name)
    searched.value = true
  } catch {
    if (current !== requestID) return
    results.value = []
    error.value = t('admin.users.accountBlacklist.loadFailed')
  }
}
onBeforeUnmount(() => { clearTimeout(timer); requestID += 1; controller?.abort() })
</script>
