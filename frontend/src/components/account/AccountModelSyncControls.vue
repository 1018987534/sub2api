<template>
  <div v-if="supportsAutomaticModelSync(current)" :class="compact ? 'space-y-1' : 'rounded-lg border border-gray-200 p-3 dark:border-dark-600'">
    <div class="flex flex-wrap items-center gap-2">
      <button type="button" role="switch" :aria-checked="enabled" :aria-label="current.name + ' · ' + syncLabel" :disabled="busy"
        class="inline-flex items-center gap-1.5 rounded-md px-2 py-1 text-xs disabled:opacity-50"
        :class="enabled ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/20 dark:text-emerald-300' : 'bg-gray-100 text-gray-500 dark:bg-dark-700 dark:text-dark-300'"
        @click="toggle">
        <span :class="['h-1.5 w-1.5 rounded-full', enabled ? 'bg-emerald-500' : 'bg-gray-400']" />
        {{ syncLabel }} · {{ t(enabled ? 'upstreamSuppliers.enabled' : 'upstreamSuppliers.disabled') }}
      </button>
      <button v-if="!enabled || scheduled" type="button" :disabled="busy" class="rounded-md border border-gray-200 px-2 py-1 text-xs text-primary-600 hover:bg-gray-50 disabled:opacity-50 dark:border-dark-600 dark:text-primary-400 dark:hover:bg-dark-700" @click="sync">
        {{ t(busy ? 'upstreamSuppliers.syncingModels' : 'upstreamSuppliers.syncModelsNow') }}
      </button>
      <span v-if="!enabled || scheduled" class="text-xs text-gray-400">{{ t('upstreamSuppliers.modelCount', { count: scheduled ? snapshot?.model_count ?? 0 : Object.keys(current.credentials?.model_mapping ?? {}).length }) }}</span>
    </div>
    <p v-if="!compact" class="mt-2 text-xs text-gray-500 dark:text-dark-400">{{ t(current.platform === 'openai' ? 'upstreamSuppliers.scheduledModelsHint' : 'upstreamSuppliers.autoModelsHint') }}</p>
    <p v-if="(!enabled || scheduled) && snapshot?.status === 'failed'" role="status" class="text-xs text-amber-600 dark:text-amber-400" :title="snapshot.error">{{ t('upstreamSuppliers.modelSyncFailed') }}</p>
    <p v-else-if="(!enabled || scheduled) && snapshot?.last_success_at" class="text-xs text-gray-400">{{ t('upstreamSuppliers.modelsSyncedAt', { time: formatTime(snapshot.last_success_at) }) }}</p>
    <p v-else-if="scheduled" class="text-xs text-gray-400">{{ t('upstreamSuppliers.modelsAwaitingSync') }}</p>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import type { Account } from '@/types'
import { useAppStore } from '@/stores/app'
import { automaticModelSyncEnabled, supportsAutomaticModelSync, setAutomaticModelSync, applyUpstreamModels } from '@/api/admin/accountModelSync'
import { extractApiErrorMessage } from '@/utils/apiError'

const props = defineProps<{ account: Account; compact?: boolean }>()
const emit = defineEmits<{ updated: [account: Account]; synced: [account: Account] }>()
const { t } = useI18n()
const app = useAppStore()
const current = ref(props.account)
const busy = ref(false)
let version = 0
watch(() => props.account, account => { current.value = account; version++; busy.value = false })
const enabled = computed(() => automaticModelSyncEnabled(current.value))
const scheduled = computed(() => current.value.platform === 'openai' && enabled.value)
const syncLabel = computed(() => t(current.value.platform === 'openai' ? 'upstreamSuppliers.scheduledModels' : 'upstreamSuppliers.autoModels'))
const snapshot = computed(() => current.value.extra?.upstream_model_sync as { status?: string; error?: string; last_success_at?: string; model_count?: number } | undefined)
const formatTime = (time: string) => new Date(time).toLocaleString()

async function action(run: (id: number) => Promise<Account>, synced = false) {
  if (busy.value) return
  const request = version
  const id = current.value.id
  busy.value = true
  try {
    const result = await run(id)
    if (version !== request || current.value.id !== id) return
    current.value = result
    emit('updated', result)
    if (synced) {
      emit('synced', result)
      app.showSuccess(t('upstreamSuppliers.modelsSynced'))
    }
  } catch (error) {
    if (version === request) app.showError(extractApiErrorMessage(error, t('upstreamSuppliers.failed')))
  } finally { if (version === request) busy.value = false }
}
function toggle() { const next = !enabled.value; return action(id => setAutomaticModelSync(id, next)) }
function sync() { return action(applyUpstreamModels, true) }
</script>
