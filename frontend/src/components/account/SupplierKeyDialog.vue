<template>
  <BaseDialog :show="show" :title="t('upstreamSuppliers.createKey')" width="normal" @close="emit('close')">
    <form id="supplier-key-form" class="space-y-5" @submit.prevent="submit">
      <fieldset>
        <legend class="input-label">{{ t('upstreamSuppliers.selectType') }}</legend>
        <div class="flex flex-wrap gap-2">
          <button v-for="option in platforms" :key="option.id" type="button"
            :aria-label="option.label" :title="option.label" :aria-pressed="form.platform === option.id"
            :class="['flex h-11 w-11 items-center justify-center rounded-lg border transition-colors focus-visible:ring-2 focus-visible:ring-primary-500', form.platform === option.id ? 'border-primary-500 bg-primary-50 text-primary-700 dark:bg-primary-900/20 dark:text-primary-300' : 'border-gray-200 text-gray-500 hover:bg-gray-50 dark:border-dark-600 dark:text-dark-300 dark:hover:bg-dark-700']"
            @click="selectPlatform(option.id)">
            <PlatformIcon :platform="option.id" size="md" />
          </button>
        </div>
        <p v-if="form.platform" class="mt-2 text-xs text-gray-500 dark:text-dark-400">{{ platforms.find(p => p.id === form.platform)?.label }}</p>
      </fieldset>
      <template v-if="form.platform">
        <div>
          <p class="mb-2 text-sm font-medium text-gray-700 dark:text-dark-200">{{ t('upstreamSuppliers.selectGroup') }}</p>
          <GroupSelector v-model="form.group_ids" :groups="groups" :platform="form.platform" />
        </div>
        <div>
          <label for="supplier-key-name" class="input-label">{{ t('upstreamSuppliers.accountName') }}</label>
          <input id="supplier-key-name" v-model="form.name" class="input" required maxlength="100" autocomplete="off" />
        </div>
        <div>
          <label for="supplier-key-value" class="input-label">API Key</label>
          <input id="supplier-key-value" v-model="form.key" type="password" class="input font-mono" required autocomplete="new-password" spellcheck="false" />
        </div>
        <div class="grid grid-cols-2 gap-4">
          <div>
            <label for="supplier-key-rate" class="input-label">{{ t('upstreamSuppliers.rate') }}</label>
            <input id="supplier-key-rate" v-model.number="form.rate" type="number" min="0" step="any" required class="input" />
          </div>
          <div>
            <label for="supplier-key-concurrency" class="input-label">{{ t('upstreamSuppliers.concurrency') }}</label>
            <input id="supplier-key-concurrency" v-model.number="form.concurrency" type="number" min="1" step="1" required class="input" />
          </div>
        </div>
        <p class="text-xs text-gray-500 dark:text-dark-400">{{ t('upstreamSuppliers.defaultsHint') }}</p>
      </template>
      <div class="rounded-lg bg-gray-50 px-3 py-2 text-xs dark:bg-dark-700">
        <p class="text-gray-500 dark:text-dark-400">{{ t('upstreamSuppliers.inheritedURL') }}</p>
        <select v-if="gatewayOptions.length > 1" v-model="form.gateway" :aria-label="t('upstreamSuppliers.gateway')" class="input mt-2 font-mono text-sm">
          <option v-for="url in gatewayOptions" :key="url" :value="url">{{ url }}</option>
        </select>
        <p v-else class="mt-1 break-all font-mono text-gray-700 dark:text-dark-200">{{ supplier.base_url }}</p>
      </div>
      <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
    </form>
    <template #footer>
      <button class="btn btn-secondary" :disabled="saving" @click="emit('close')">{{ t('common.cancel') }}</button>
      <button type="submit" form="supplier-key-form" class="btn btn-primary" :disabled="saving || !form.platform">{{ t('upstreamSuppliers.addKey') }}</button>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import GroupSelector from '@/components/common/GroupSelector.vue'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import suppliersAPI, { supplierGateways, supplierPlatforms, type UpstreamSupplier } from '@/api/admin/upstreamSuppliers'
import { extractApiErrorMessage } from '@/utils/apiError'
import type { Account, AccountPlatform, AdminGroup } from '@/types'

const props = defineProps<{ show: boolean; supplier: UpstreamSupplier; groups: AdminGroup[] }>()
const emit = defineEmits<{ close: []; created: [account: Account] }>()
const { t } = useI18n()
const platforms = supplierPlatforms
const gatewayOptions = computed(() => supplierGateways(props.supplier))
const form = reactive({ name: '', key: '', platform: '' as AccountPlatform | '', group_ids: [] as number[], rate: 1, concurrency: 10, gateway: props.supplier.base_url })
const saving = ref(false)
const error = ref('')
watch(() => props.show, show => {
  if (!show) { form.key = ''; return }
  Object.assign(form, { name: '', key: '', platform: '', group_ids: [], rate: 1, concurrency: 10, gateway: props.supplier.base_url })
  error.value = ''
})
function selectPlatform(platform: AccountPlatform) {
  if (form.platform !== platform) form.group_ids = []
  form.platform = platform
  if (!form.name || platforms.some(p => form.name === `${props.supplier.name} · ${p.label}`)) {
    form.name = `${props.supplier.name} · ${platforms.find(p => p.id === platform)?.label}`
  }
}
async function submit() {
  if (saving.value || !form.platform) return
  saving.value = true
  error.value = ''
  try {
    const account = await suppliersAPI.createAccount(props.supplier.id, {
      name: form.name.trim(), platform: form.platform, type: 'apikey',
      credentials: { api_key: form.key.trim(), base_url: form.gateway }, group_ids: form.group_ids,
      concurrency: form.concurrency, priority: 1, rate_multiplier: form.rate
    })
    form.key = ''
    emit('created', account)
    emit('close')
  } catch (err) { error.value = extractApiErrorMessage(err, t('upstreamSuppliers.failed')) }
  finally { saving.value = false }
}
</script>
