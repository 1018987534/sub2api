<template>
  <BaseDialog :show="show" :title="t(supplier ? 'upstreamSuppliers.editSupplier' : 'upstreamSuppliers.addSupplier')" width="normal" @close="emit('close')">
    <form id="supplier-form" class="space-y-4" @submit.prevent="submit">
      <div>
        <label for="supplier-name" class="input-label">{{ t('upstreamSuppliers.supplierName') }}</label>
        <input id="supplier-name" v-model="form.name" class="input" required maxlength="100" />
      </div>
      <div>
        <label for="supplier-url" class="input-label">{{ t('upstreamSuppliers.gateway') }}</label>
        <input id="supplier-url" v-model="form.base_url" type="url" class="input font-mono" placeholder="https://api.example.com" required maxlength="2048" />
        <p class="mt-1 text-xs text-gray-500 dark:text-dark-400">{{ t(supplier ? 'upstreamSuppliers.gatewayEditHint' : 'upstreamSuppliers.gatewayHint') }}</p>
      </div>
      <div>
        <label for="supplier-gateways" class="input-label">{{ t('upstreamSuppliers.additionalGateways') }}</label>
        <textarea id="supplier-gateways" v-model="gatewayText" class="input min-h-20 font-mono" :placeholder="t('upstreamSuppliers.additionalGatewaysPlaceholder')" />
        <p class="mt-1 text-xs text-gray-500 dark:text-dark-400">{{ t('upstreamSuppliers.additionalGatewaysHint') }}</p>
      </div>
      <div>
        <label for="supplier-recharge" class="input-label">{{ t('upstreamSuppliers.rechargeURL') }}</label>
        <input id="supplier-recharge" v-model="form.recharge_url" type="url" class="input" placeholder="https://…" maxlength="2048" />
      </div>
      <div>
        <label for="supplier-balance" class="input-label">{{ t('upstreamSuppliers.balance') }} · coins</label>
        <input id="supplier-balance" v-model="balance" type="number" step="any" class="input" />
        <p class="mt-1 text-xs text-gray-500 dark:text-dark-400">{{ t('upstreamSuppliers.balanceHint') }}</p>
      </div>
      <div>
        <label for="supplier-notes" class="input-label">{{ t('upstreamSuppliers.notes') }}</label>
        <textarea id="supplier-notes" v-model="form.notes" class="input min-h-20" maxlength="2000" />
      </div>
      <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
    </form>
    <template #footer>
      <button class="btn btn-secondary" :disabled="saving" @click="emit('close')">{{ t('common.cancel') }}</button>
      <button type="submit" form="supplier-form" class="btn btn-primary" :disabled="saving">{{ t('common.save') }}</button>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import suppliersAPI, { type SupplierInput, type UpstreamSupplier } from '@/api/admin/upstreamSuppliers'
import { extractApiErrorMessage } from '@/utils/apiError'
const props = defineProps<{ show: boolean; supplier: UpstreamSupplier | null }>()
const emit = defineEmits<{ close: []; saved: [id: number] }>()
const { t } = useI18n()
const form = reactive<SupplierInput>({ name: '', base_url: '', recharge_url: '', balance: null, notes: '' })
const balance = ref<number | string>('')
const gatewayText = ref('')
const saving = ref(false)
const error = ref('')
watch(() => props.show, show => {
  if (!show) return
  const supplier = props.supplier
  Object.assign(form, { name: supplier?.name ?? '', base_url: supplier?.base_url ?? '', recharge_url: supplier?.recharge_url ?? '', notes: supplier?.notes ?? '' })
  balance.value = supplier?.balance ?? ''
  gatewayText.value = (supplier?.gateway_urls ?? []).join('\n')
  error.value = ''
})
async function submit() {
  if (saving.value) return
  saving.value = true
  error.value = ''
  try {
    const gateway_urls = gatewayText.value.split('\n').map(url => url.trim()).filter(Boolean)
    const result = await suppliersAPI.save({ ...form, gateway_urls, name: form.name.trim(), balance: balance.value === '' ? null : Number(balance.value) }, props.supplier?.id)
    emit('saved', result.id)
    emit('close')
  } catch (err) { error.value = extractApiErrorMessage(err, t('upstreamSuppliers.failed')) }
  finally { saving.value = false }
}
</script>
