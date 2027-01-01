<template>
  <AppLayout>
    <div class="mx-auto max-w-7xl space-y-5">
      <header class="flex flex-wrap items-center justify-between gap-3">
        <div><h1 class="text-2xl font-semibold">{{ t('welfare.title') }}</h1><p class="mt-1 text-sm text-gray-500">{{ t('welfare.description') }}</p></div>
        <div class="flex gap-2"><button class="btn btn-secondary" :disabled="busy || loading" @click="load()">{{ t('common.refresh') }}</button><button class="btn btn-primary" @click="showCreate = !showCreate">{{ t('welfare.create') }}</button></div>
      </header>
      <p class="rounded-lg bg-amber-50 p-4 text-sm text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">{{ t('welfare.safety') }}</p>
      <form v-if="showCreate" class="card space-y-5 p-5" @submit.prevent="create">
        <h2 class="text-lg font-semibold">{{ t('welfare.create') }}</h2>
        <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          <label class="space-y-1"><span>{{ t('welfare.name') }}</span><input v-model="form.name" class="input" required maxlength="100" :disabled="busy" /></label>
          <label class="space-y-1"><span>{{ t('welfare.amount') }}</span><input v-model="form.amount" class="input" inputmode="decimal" required :disabled="busy" /></label>
          <label class="space-y-1"><span>{{ t('welfare.count') }}</span><input v-model.number="form.count" class="input" type="number" min="1" max="1000" required :disabled="busy" /></label>
          <label class="space-y-1"><span>{{ t('welfare.startsAt') }}</span><input v-model="startDraft" class="input" type="datetime-local" :disabled="busy" /></label>
          <label class="space-y-1"><span>{{ t('welfare.expiresAt') }}</span><input v-model="expiryDraft" class="input" type="datetime-local" required :disabled="busy" /></label>
          <label class="space-y-1"><span>{{ t('welfare.minAge') }}</span><input v-model.number="form.min_account_age_hours" class="input" type="number" min="0" max="8760" required :disabled="busy" /></label>
        </div>
        <p class="text-xs text-gray-500">{{ t('welfare.ageHint') }}</p>
        <div class="flex flex-wrap gap-5 text-sm">
          <label><input v-model="form.require_verified_email" type="checkbox" :disabled="busy" /> {{ t('welfare.verifiedEmail') }}</label>
          <label><input v-model="form.device_limit" type="checkbox" :disabled="busy" /> {{ t('welfare.deviceLimit') }}</label>
          <label><input v-model="form.require_captcha" type="checkbox" :disabled="busy" /> {{ t('welfare.captcha') }}</label>
        </div>
        <p class="text-xs text-gray-500">{{ t('welfare.emailHint') }}</p>
        <p v-if="!capabilities?.captcha_available" class="text-sm text-amber-700 dark:text-amber-300">{{ t('welfare.captchaUnavailable') }}</p>
        <p v-if="!form.require_captcha || !form.device_limit" class="text-sm text-amber-700 dark:text-amber-300">{{ t('welfare.relaxed') }}</p>
        <div class="flex flex-wrap items-center justify-between gap-3"><p>{{ t('welfare.budget') }}: <strong>{{ budget ?? '—' }} coins</strong></p><button class="btn btn-primary" type="submit" :disabled="busy || !budget || !capabilities || (form.require_captcha && !capabilities.captcha_available)">{{ busy ? t('common.saving') : t('welfare.generate') }}</button></div>
      </form>
      <section v-if="generated.length" class="card space-y-3 p-5">
        <div class="flex flex-wrap justify-between gap-3"><h2 class="font-semibold">{{ t('welfare.generated', { count: generated.length }) }}</h2><button class="btn btn-secondary btn-sm" @click="copy(generated.map(c => c.code).join('\n'))">{{ t('welfare.copyGenerated') }}</button></div>
        <textarea readonly class="input h-32 font-mono text-xs" :aria-label="t('welfare.generatedCodes')" :value="generated.map(c => c.code).join('\n')" />
        <p class="text-xs text-gray-500">{{ t('welfare.copyHint') }}</p>
      </section>
      <section class="card overflow-hidden">
        <form class="flex gap-3 p-4" @submit.prevent="load(1)"><input v-model="search" class="input max-w-xs" :placeholder="t('welfare.search')" /><button class="btn btn-secondary" :disabled="loading">{{ t('common.search') }}</button></form>
        <p v-if="listError" role="alert" class="px-5 pb-4 text-red-600">{{ listError }}</p>
        <div class="overflow-x-auto"><table class="w-full min-w-[800px] text-left text-sm"><thead class="bg-gray-50 dark:bg-dark-800"><tr><th v-for="key in ['name', 'amount', 'progress', 'status', 'expiresAt', 'actions']" :key="key" class="p-4">{{ t('welfare.' + key) }}</th></tr></thead><tbody>
          <tr v-for="batch in batches" :key="batch.id" class="border-t border-gray-100 dark:border-dark-700"><td class="p-4">#{{ batch.id }} {{ batch.name }}</td><td class="p-4">{{ batch.amount }} coins</td><td class="p-4">{{ batch.claimed_count }} / {{ batch.issued_count }}</td><td class="p-4">{{ batchStatus(batch) }}</td><td class="p-4">{{ formatDateTime(batch.expires_at) }}</td><td class="p-4"><button class="btn btn-secondary btn-sm" :disabled="busy" @click="select(batch)">{{ t('welfare.manage') }}</button></td></tr>
          <tr v-if="!batches.length"><td colspan="6" class="p-8 text-center text-gray-500">{{ loading ? t('common.loading') : t('common.noData') }}</td></tr>
        </tbody></table></div>
        <div class="flex items-center justify-end gap-3 p-4"><button class="btn btn-secondary btn-sm" :disabled="loading || page <= 1" @click="load(page - 1)">{{ t('common.previousPage') }}</button><span>{{ page }} / {{ Math.max(1, Math.ceil(total / 20)) }}</span><button class="btn btn-secondary btn-sm" :disabled="loading || page * 20 >= total" @click="load(page + 1)">{{ t('common.next') }}</button></div>
      </section>
      <section v-if="selected" class="card space-y-4 p-5">
        <div class="flex flex-wrap items-center justify-between gap-3"><h2 class="text-lg font-semibold">#{{ selected.id }} {{ selected.name }}</h2><div class="flex flex-wrap gap-2"><button class="btn btn-secondary btn-sm" :disabled="busy" @click="exportUnused(false)">{{ t('welfare.copyUnused') }}</button><button class="btn btn-secondary btn-sm" :disabled="busy" @click="exportUnused(true)">{{ t('welfare.export') }}</button><button v-if="selected.status !== 'closed'" class="btn btn-secondary btn-sm" :disabled="busy" @click="changeStatus(selected.status === 'open' ? 'paused' : 'open')">{{ t(selected.status === 'open' ? 'welfare.pause' : 'welfare.resume') }}</button><button v-if="selected.status !== 'closed'" class="btn btn-danger btn-sm" :disabled="busy" @click="confirmClose = true">{{ t('welfare.close') }}</button></div></div>
        <p class="text-sm text-gray-500" data-testid="batch-rules">{{ selected.min_account_age_hours > 0 ? t('welfare.rules', { hours: selected.min_account_age_hours }) : t('welfare.rulesNoAge') }} · {{ t(selected.require_verified_email ? 'welfare.verifiedEmail' : 'welfare.emailNotRequired') }}<span v-if="selected.require_captcha"> · {{ t('welfare.captcha') }}</span><span v-if="selected.device_limit"> · {{ t('welfare.deviceLimit') }}</span> · {{ t('welfare.startsAt') }} {{ formatDateTime(selected.starts_at) }} · {{ batchStatus(selected) }}</p>
        <form v-if="selected.status !== 'closed'" class="flex flex-wrap items-end gap-3" @submit.prevent="append"><label><span class="mb-1 block text-sm">{{ t('welfare.appendCount') }}</span><input v-model.number="appendCount" class="input w-28" type="number" min="1" max="1000" required :disabled="busy" /></label><button class="btn btn-primary" :disabled="busy || !appendBudget">{{ t('welfare.append') }}</button><p class="py-2 text-sm">{{ t('welfare.totalBudget') }}: {{ appendBudget ?? '—' }} coins</p></form>
        <div class="flex gap-3"><button class="btn btn-secondary btn-sm" :aria-pressed="tab === 'codes'" @click="tab = 'codes'; loadDetail(1)">{{ t('welfare.codes') }}</button><button class="btn btn-secondary btn-sm" :aria-pressed="tab === 'claims'" @click="tab = 'claims'; loadDetail(1)">{{ t('welfare.claims') }}</button></div>
        <p v-if="detailError" role="alert" class="text-sm text-red-600">{{ detailError }}</p>
        <div class="overflow-x-auto">
          <table v-if="tab === 'codes'" class="w-full min-w-[960px] text-left text-sm">
            <thead><tr><th class="py-2">{{ t('welfare.code') }}</th><th>{{ t('welfare.usedBy') }}</th><th>{{ t('welfare.username') }}</th><th>{{ t('welfare.email') }}</th><th>{{ t('welfare.usedAt') }}</th></tr></thead>
            <tbody><tr v-for="code in codes" :key="code.id" data-testid="code-row" class="border-t dark:border-dark-700">
              <td class="py-3 pr-4 font-mono text-xs">{{ code.code }}</td><td class="pr-4">{{ code.used_by ?? '—' }}</td><td class="max-w-48 break-words pr-4">{{ code.used_by_username || '—' }}</td><td class="max-w-64 break-all pr-4">{{ code.used_by_email || '—' }}</td><td class="whitespace-nowrap">{{ code.used_at ? formatDateTime(code.used_at) : t('welfare.unused') }}</td>
            </tr></tbody>
          </table>
          <table v-else class="w-full min-w-[1040px] text-left text-sm">
            <thead><tr><th class="py-2">{{ t('welfare.usedBy') }}</th><th>{{ t('welfare.username') }}</th><th>{{ t('welfare.email') }}</th><th>{{ t('welfare.code') }}</th><th>{{ t('welfare.amount') }}</th><th>{{ t('welfare.usedAt') }}</th></tr></thead>
            <tbody><tr v-for="claim in claims" :key="claim.id" data-testid="claim-row" class="border-t dark:border-dark-700">
              <td class="py-3 pr-4">{{ claim.user_id }}</td><td class="max-w-48 break-words pr-4">{{ claim.username || '—' }}</td><td class="max-w-64 break-all pr-4">{{ claim.email || '—' }}</td><td class="pr-4 font-mono text-xs">{{ claim.code }}</td><td class="pr-4">{{ claim.amount }}</td><td class="whitespace-nowrap">{{ formatDateTime(claim.created_at) }}</td>
            </tr></tbody>
          </table>
        </div>
        <p v-if="!detailLoading && !(tab === 'codes' ? codes.length : claims.length)" class="text-sm text-gray-500">{{ t('common.noData') }}</p>
        <div class="flex items-center justify-end gap-3"><button class="btn btn-secondary btn-sm" :disabled="detailLoading || detailPage <= 1" @click="loadDetail(detailPage - 1)">{{ t('common.previousPage') }}</button><span>{{ detailPage }} / {{ Math.max(1, Math.ceil(detailTotal / 20)) }}</span><button class="btn btn-secondary btn-sm" :disabled="detailLoading || detailPage * 20 >= detailTotal" @click="loadDetail(detailPage + 1)">{{ t('common.next') }}</button></div>
      </section>
    </div>
    <ConfirmDialog :show="confirmClose" :title="t('welfare.close')" :message="t('welfare.closeConfirm')" danger @confirm="changeStatus('closed')" @cancel="confirmClose = false" />
  </AppLayout>
</template>
<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import { welfareAPI, type WelfareBatch, type WelfareCapabilities, type WelfareClaim, type WelfareCode, type WelfareCreate } from '@/api/welfare'
import { useAppStore } from '@/stores/app'
import { extractApiErrorMessage } from '@/utils/apiError'
import { formatDateTime } from '@/utils/format'
import { completeWelfareRequest, pendingWelfarePayload, welfareBudget, welfareRequestID } from '@/utils/welfare'
const { t } = useI18n()
const app = useAppStore()
const loading = ref(false), busy = ref(false), showCreate = ref(false), confirmClose = ref(false)
const listError = ref(''), detailError = ref(''), search = ref('')
const capabilities = ref<WelfareCapabilities | null>(null)
const batches = ref<WelfareBatch[]>([]), selected = ref<WelfareBatch | null>(null)
const generated = ref<WelfareCode[]>([]), codes = ref<WelfareCode[]>([]), claims = ref<WelfareClaim[]>([])
const page = ref(1), total = ref(0), appendCount = ref(100)
const detailPage = ref(1), detailTotal = ref(0), detailLoading = ref(false), tab = ref<'codes' | 'claims'>('codes')
let listVersion = 0, detailVersion = 0
const form = reactive<WelfareCreate>({ name: '', amount: '1', count: 100, expires_at: '', min_account_age_hours: 0, require_verified_email: false, require_captcha: true, device_limit: true })
function localInput(date: Date) { return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16) }
const startDraft = ref(''), expiryDraft = ref(localInput(new Date(Date.now() + 7 * 86400000)))
const budget = computed(() => welfareBudget(form.amount, form.count))
const appendBudget = computed(() => selected.value ? welfareBudget(selected.value.amount, selected.value.issued_count + appendCount.value) : null)
function fail(error: unknown) { return extractApiErrorMessage(error, t('welfare.failed')) }
function batchStatus(batch: WelfareBatch) { return t('welfare.statuses.' + (batch.status === 'closed' ? 'closed' : Date.parse(batch.expires_at) <= Date.now() ? 'expired' : batch.status === 'paused' ? 'paused' : Date.parse(batch.starts_at) > Date.now() ? 'scheduled' : 'open')) }
async function load(nextPage = page.value) {
  const version = ++listVersion
  loading.value = true; listError.value = ''
  try { const result = await welfareAPI.list(nextPage, search.value); if (version !== listVersion) return; batches.value = result.items; page.value = result.page; total.value = result.total } catch (error) { if (version === listVersion) listError.value = fail(error) } finally { if (version === listVersion) loading.value = false }
}
async function loadDetail(nextPage = 1) {
  if (!selected.value) return
  const id = selected.value.id, mode = tab.value, version = ++detailVersion
  detailLoading.value = true; detailError.value = ''
  try {
    const result = mode === 'codes' ? await welfareAPI.codes(id, nextPage) : await welfareAPI.claims(id, nextPage)
    if (version !== detailVersion || selected.value?.id !== id || mode !== tab.value) return
    if (mode === 'codes') codes.value = result.items as WelfareCode[]
    else claims.value = result.items as WelfareClaim[]
    detailPage.value = result.page; detailTotal.value = result.total
  } catch (error) { if (version === detailVersion) { codes.value = []; claims.value = []; detailTotal.value = 0; detailError.value = fail(error) } } finally { if (version === detailVersion) detailLoading.value = false }
}
function select(batch: WelfareBatch) { const prior = pendingWelfarePayload<{ count: number }>('append-' + batch.id); appendCount.value = prior?.count ?? 100; selected.value = batch; codes.value = []; claims.value = []; detailTotal.value = 0; tab.value = 'codes'; void loadDetail() }
async function create() {
  if (busy.value || !budget.value) return
  busy.value = true
  try {
    const payload: WelfareCreate = { ...form, expires_at: new Date(expiryDraft.value).toISOString(), ...(startDraft.value ? { starts_at: new Date(startDraft.value).toISOString() } : {}) }
    const result = await welfareAPI.create({ ...payload, request_id: welfareRequestID('create', payload) })
    completeWelfareRequest('create'); generated.value = result.codes.filter(code => !code.used_by); showCreate.value = false; select(result.batch); await load(1); app.showSuccess(t('welfare.created'))
  } catch (error) { app.showError(fail(error)) } finally { busy.value = false }
}
async function append() {
  if (!selected.value || busy.value || !appendBudget.value) return
  const id = selected.value.id, scope = 'append-' + id
  busy.value = true
  try { const result = await welfareAPI.generate(id, appendCount.value, welfareRequestID(scope, { count: appendCount.value })); completeWelfareRequest(scope); generated.value = result.codes.filter(code => !code.used_by); selected.value = result.batch; await Promise.all([load(), loadDetail()]); app.showSuccess(t('welfare.created')) } catch (error) { app.showError(fail(error)) } finally { busy.value = false }
}
async function changeStatus(status: WelfareBatch['status']) {
  if (!selected.value || busy.value) return
  busy.value = true; confirmClose.value = false
  try { selected.value = await welfareAPI.status(selected.value.id, status); await load() } catch (error) { app.showError(fail(error)) } finally { busy.value = false }
}
async function copy(text: string) { try { await navigator.clipboard.writeText(text); app.showSuccess(t('welfare.copied')) } catch { app.showError(t('welfare.copyFailed')) } }
async function exportUnused(download: boolean) {
  if (!selected.value || busy.value) return
  busy.value = true
  try {
    const text = await welfareAPI.export(selected.value.id)
    if (!download) { await copy(text); return }
    const url = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }))
    const link = document.createElement('a'); link.href = url; link.download = 'welfare-batch-' + selected.value.id + '.txt'; link.click(); URL.revokeObjectURL(url)
  } catch (error) { app.showError(fail(error)) } finally { busy.value = false }
}
onMounted(async () => {
  const prior = pendingWelfarePayload<WelfareCreate>('create')
  if (prior) { Object.assign(form, prior); startDraft.value = prior.starts_at ? localInput(new Date(prior.starts_at)) : ''; expiryDraft.value = localInput(new Date(prior.expires_at)); showCreate.value = true }
  await Promise.all([load(), welfareAPI.capabilities().then(value => { capabilities.value = value }).catch(error => app.showError(fail(error)))])
})
</script>
