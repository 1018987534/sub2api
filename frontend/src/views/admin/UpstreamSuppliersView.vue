<template>
  <AppLayout>
    <div class="space-y-4">
      <div class="flex items-center justify-between gap-3">
        <p class="text-sm text-gray-500 dark:text-dark-400">{{ t('upstreamSuppliers.description') }}</p>
        <button class="btn btn-primary shrink-0" @click="openSupplierForm(null)"><Icon name="plus" size="sm" />{{ t('upstreamSuppliers.addSupplier') }}</button>
      </div>
      <p v-if="error" role="alert" class="rounded-lg bg-red-50 px-4 py-3 text-sm text-red-600 dark:bg-red-900/20 dark:text-red-400">{{ error }} <button class="ml-2 underline" @click="reload">{{ t('common.refresh') }}</button></p>
      <div class="supplier-workspace overflow-hidden rounded-xl border border-gray-200 bg-white dark:border-dark-700 dark:bg-dark-800">
        <aside class="supplier-sidebar border-b border-gray-200 bg-gray-50/60 dark:border-dark-700 dark:bg-dark-900/30 2xl:border-b-0 2xl:border-r" :aria-label="t('upstreamSuppliers.title')">
          <div class="flex gap-1 overflow-x-auto p-2 2xl:block 2xl:space-y-1">
            <button v-for="supplier in suppliers" :key="supplier.id"
              :aria-current="selectedID === supplier.id ? 'true' : undefined"
              :class="['min-w-44 rounded-lg px-3 py-3 text-left transition-colors focus-visible:ring-2 focus-visible:ring-primary-500 2xl:w-full 2xl:min-w-0', selectedID === supplier.id ? 'bg-primary-50 text-primary-800 dark:bg-primary-900/20 dark:text-primary-200' : 'text-gray-700 hover:bg-gray-100 dark:text-dark-200 dark:hover:bg-dark-700']"
              @click="selectedID = supplier.id">
              <span class="flex items-center justify-between gap-2"><span class="truncate text-sm font-medium">{{ supplier.name }}</span><span class="shrink-0 rounded bg-white/70 px-1.5 py-0.5 text-xs tabular-nums dark:bg-dark-700">{{ supplier.account_count }}</span></span>
              <span class="mt-1 block truncate text-xs opacity-70">{{ supplier.base_url }}</span><span v-if="supplier.gateway_urls?.length" class="mt-1 block text-xs opacity-70">{{ t('upstreamSuppliers.extraGatewayCount', { count: supplier.gateway_urls.length }) }}</span>
              <span class="mt-2 block text-xs tabular-nums">{{ t('upstreamSuppliers.balance') }} <span class="font-medium">{{ formatBalance(supplier.balance) }}</span></span>
            </button>
            <p v-if="!suppliers.length" class="p-4 text-sm text-gray-500 dark:text-dark-400">{{ loading ? t('common.loading') : t('upstreamSuppliers.emptySuppliers') }}</p>
          </div>
        </aside>
        <main class="min-w-0">
          <template v-if="selected">
            <header class="space-y-3 border-b border-gray-200 p-4 dark:border-dark-700">
              <div class="flex flex-wrap items-start justify-between gap-3">
                <div class="min-w-0">
                  <h2 class="flex flex-wrap items-center gap-2 font-semibold text-gray-900 dark:text-white">{{ selected.name }}<span class="text-xs font-normal text-gray-400">{{ t('upstreamSuppliers.keyCount', { count: selected.account_count }) }}</span></h2>
                  <p v-for="url in supplierGateways(selected)" :key="url" class="mt-1 break-all font-mono text-xs text-gray-500 dark:text-dark-400">{{ url }}</p>
                </div>
                <div class="flex flex-wrap items-center gap-2">
                  <a v-if="selected.recharge_url" :href="selected.recharge_url" target="_blank" rel="noopener noreferrer" class="btn btn-secondary text-xs">{{ t('upstreamSuppliers.recharge') }}<Icon name="externalLink" size="xs" /></a>
                  <button class="btn btn-secondary text-xs" @click="openSupplierForm(selected)">{{ t('upstreamSuppliers.editSupplier') }}</button>
                  <button class="btn btn-secondary text-xs" :disabled="suppliers.length < 2" @click="openMerge">{{ t('upstreamSuppliers.mergeSupplier') }}</button>
                  <button class="rounded-md p-2 text-gray-400 hover:bg-red-50 hover:text-red-600 dark:hover:bg-red-900/20" :title="t('upstreamSuppliers.deleteSupplier')" :aria-label="t('upstreamSuppliers.deleteSupplier')" @click="confirmSupplierDelete(selected)"><Icon name="trash" size="sm" /></button>
                </div>
              </div>
              <p v-if="selected.notes" class="whitespace-pre-wrap break-words text-xs text-gray-500 dark:text-dark-400">{{ selected.notes }}</p>
              <div class="flex flex-wrap items-center gap-2">
                <select v-model="platformFilter" :aria-label="t('upstreamSuppliers.filterModelType')" class="input w-auto min-w-40 text-sm"><option value="">{{ t('upstreamSuppliers.allModelTypes') }}</option><option v-for="option in supplierPlatforms" :key="option.id" :value="option.id">{{ option.label }} ({{ accounts.filter(a => a.platform === option.id).length }})</option></select>
                <input v-model="search" :placeholder="t('upstreamSuppliers.searchKeys')" :aria-label="t('upstreamSuppliers.searchKeys')" class="input min-w-40 flex-1 text-sm" />
                <button class="btn btn-secondary" :disabled="loading" :aria-label="t('common.refresh')" @click="reload"><Icon name="refresh" size="sm" /></button>
                <button class="btn btn-secondary" @click="openAssociations">{{ t('upstreamSuppliers.associate') }}</button>
                <button class="btn btn-primary" :disabled="!optionsReady" @click="showKeyForm = true"><Icon name="plus" size="sm" />{{ t('upstreamSuppliers.addKey') }}</button>
              </div>
            </header>
            <p v-if="platformFilter || search" class="px-4 pt-3 text-xs text-gray-500">{{ t('upstreamSuppliers.filteredKeys', { count: filteredAccounts.length, total: accounts.length }) }}</p>
            <div class="overflow-x-auto" :aria-busy="accountsLoading">
              <table class="supplier-table w-full whitespace-nowrap text-left text-sm">
                <thead class="border-b border-gray-200 bg-gray-50 text-xs font-medium text-gray-500 dark:border-dark-700 dark:bg-dark-900/30 dark:text-dark-400">
                  <tr><th>{{ t('upstreamSuppliers.localAccount') }}</th><th>{{ t('upstreamSuppliers.modelType') }}</th><th>{{ t('upstreamSuppliers.localGroups') }}</th><th>{{ t('upstreamSuppliers.rate') }}</th><th>{{ t('upstreamSuppliers.models') }}</th><th>{{ t('common.status') }}</th><th>{{ t('upstreamSuppliers.scheduling') }}</th><th>{{ t('common.actions') }}</th></tr>
                </thead>
                <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
                  <tr v-for="account in pageAccounts" :key="account.id" :data-account-id="account.id" class="hover:bg-gray-50/70 dark:hover:bg-dark-700/40">
                    <td><span class="block max-w-56 truncate font-medium text-gray-900 dark:text-white" :title="account.name">{{ account.name }}</span><span class="text-xs text-gray-400">#{{ account.id }} · Key {{ t('upstreamSuppliers.configured') }}</span><span v-if="account.credentials?.base_url && !supplierGatewayMatches(selected, String(account.credentials.base_url))" class="block text-xs text-amber-600" :title="String(account.credentials?.base_url)">{{ t('upstreamSuppliers.differentURL') }}</span></td>
                    <td><span class="inline-flex h-8 w-8 items-center justify-center rounded-lg bg-gray-100 text-gray-700 dark:bg-dark-700 dark:text-dark-200" :title="platformLabel(account.platform)" role="img" :aria-label="platformLabel(account.platform)"><PlatformIcon :platform="account.platform" size="md" /></span></td>
                    <td><div class="flex max-w-64 flex-wrap gap-1"><GroupBadge v-for="group in account.groups" :key="group.id" :name="group.name" :platform="group.platform" /><span v-if="!account.group_ids?.length" class="text-gray-400">—</span></div></td>
                    <td class="tabular-nums text-gray-700 dark:text-dark-200">{{ account.rate_multiplier }}x</td>
                    <td><AccountModelSyncControls :account="account" compact @updated="modelSyncUpdated" /></td>
                    <td><StatusBadge :status="account.status" :label="t(`common.${account.status}`)" /></td>
                    <td><button role="switch" :aria-checked="account.schedulable" :aria-label="`${account.name} · ${t('upstreamSuppliers.scheduling')}`" :disabled="busyAccounts.has(account.id)" :class="['inline-flex items-center gap-2 rounded-md px-2 py-1 text-xs focus-visible:ring-2 focus-visible:ring-primary-500 disabled:opacity-50', account.schedulable ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/20 dark:text-emerald-300' : 'bg-gray-100 text-gray-500 dark:bg-dark-700 dark:text-dark-300']" :title="t(account.schedulable ? 'upstreamSuppliers.disable' : 'upstreamSuppliers.enable')" @click="toggleScheduling(account)"><span :class="['h-1.5 w-1.5 rounded-full', account.schedulable ? 'bg-emerald-500' : 'bg-gray-400']" />{{ t(account.schedulable ? 'upstreamSuppliers.enabled' : 'upstreamSuppliers.disabled') }}</button></td>
                    <td><div class="flex items-center gap-3">
                      <button class="text-green-600 hover:underline disabled:opacity-50" :disabled="busyAccounts.has(account.id)" @click="openTest(account)">{{ t('upstreamSuppliers.test') }}</button>
                      <button class="text-orange-600 hover:underline disabled:opacity-50" :disabled="busyAccounts.has(account.id)" @click="openSchedule(account)">{{ t('admin.scheduledTests.schedule') }}</button>
                      <button class="text-primary-600 hover:underline disabled:opacity-50 dark:text-primary-400" :disabled="busyAccounts.has(account.id) || !optionsReady" @click="editAccount(account)">{{ t('common.edit') }}</button>
                      <button class="text-gray-500 hover:underline dark:text-dark-300" :disabled="busyAccounts.has(account.id)" :aria-label="`${account.name} · ${t('common.more')}`" aria-haspopup="menu" @click="openAccountMenu($event, account)">{{ t('common.more') }}</button>
                      <button class="text-gray-500 hover:underline dark:text-dark-300" :disabled="busyAccounts.has(account.id)" @click="confirmUnlink(account)">{{ t('upstreamSuppliers.unlink') }}</button>
                      <button class="text-red-500 hover:underline disabled:opacity-50" :disabled="busyAccounts.has(account.id)" @click="confirmAccountDelete(account)">{{ t('common.delete') }}</button>
                    </div></td>
                  </tr>
                  <tr v-if="!pageAccounts.length"><td colspan="8" class="!py-16 text-center"><p class="font-medium text-gray-700 dark:text-dark-200">{{ accountsLoading ? t('common.loading') : t(search || platformFilter ? 'upstreamSuppliers.noMatches' : 'upstreamSuppliers.noKeys') }}</p><p v-if="!search && !platformFilter && !accountsLoading" class="mt-2 text-xs text-gray-500 dark:text-dark-400">{{ t('upstreamSuppliers.noKeysHint') }}</p></td></tr>
                </tbody>
              </table>
            </div>
            <Pagination v-if="filteredAccounts.length > 20" :total="filteredAccounts.length" :page="page" :page-size="20" :show-page-size-selector="false" @update:page="page = $event" />
          </template>
          <div v-else class="flex min-h-96 flex-col items-center justify-center p-8 text-center"><Icon name="globe" size="lg" class="mb-4 text-gray-300 dark:text-dark-500" /><p class="font-medium text-gray-700 dark:text-dark-200">{{ t('upstreamSuppliers.emptySuppliers') }}</p><p class="mt-2 max-w-sm text-sm text-gray-500 dark:text-dark-400">{{ t('upstreamSuppliers.emptySuppliersHint') }}</p><button class="btn btn-primary mt-5" @click="openSupplierForm(null)">{{ t('upstreamSuppliers.addSupplier') }}</button></div>
        </main>
      </div>
    </div>
    <SupplierFormDialog :show="showSupplierForm" :supplier="editingSupplier" @close="showSupplierForm = false" @saved="supplierSaved" />
    <SupplierKeyDialog v-if="selected" :show="showKeyForm" :supplier="selected" :groups="groups" @close="showKeyForm = false" @created="accountCreated" />
    <EditAccountModal :show="!!editingAccount" :account="editingAccount" :proxies="proxies" :groups="groups" @close="editingAccount = null" @updated="accountUpdated" />
    <AccountTestModal :show="!!testingAccount" :account="testingAccount" @close="closeTest" />
    <AccountStatsModal :show="!!statsAccount" :account="statsAccount" @close="statsAccount = null" />
    <ScheduledTestsPanel :show="!!scheduleAccount" :account-id="scheduleAccount?.id ?? null" :model-options="scheduleModels" @close="closeSchedule" />
    <AccountActionMenu :show="accountMenu.show" :account="accountMenu.account" :anchor-rect="accountMenu.anchorRect" @close="accountMenu.show = false" @test="openTest" @stats="openStats" @schedule="openSchedule" @duplicate="duplicateAccount" @recover-state="recoverAccount" @reset-quota="resetAccountQuota" />
    <BaseDialog :show="showMerge" :title="t('upstreamSuppliers.mergeSupplier')" width="normal" @close="!merging && (showMerge = false)">
      <p class="mb-4 text-sm text-gray-500 dark:text-dark-400">{{ t('upstreamSuppliers.mergeHint', { name: selected?.name }) }}</p>
      <label for="supplier-merge-target" class="input-label">{{ t('upstreamSuppliers.mergeTarget') }}</label>
      <select id="supplier-merge-target" v-model="mergeTargetID" class="input" :disabled="merging">
        <option value="">{{ t('upstreamSuppliers.chooseMergeTarget') }}</option>
        <option v-for="supplier in suppliers.filter(s => s.id !== selectedID)" :key="supplier.id" :value="String(supplier.id)">{{ supplier.name }} · {{ supplier.base_url }}</option>
      </select>
      <p v-if="mergeError" role="alert" class="mt-3 text-sm text-red-600">{{ mergeError }}</p>
      <template #footer><button class="btn btn-secondary" :disabled="merging" @click="showMerge = false">{{ t('common.cancel') }}</button><button class="btn btn-primary" :disabled="merging || !mergeTargetID" @click="mergeSupplier">{{ t('upstreamSuppliers.confirmMerge') }}</button></template>
    </BaseDialog>
    <BaseDialog :show="showAssociations" :title="t('upstreamSuppliers.associate')" width="normal" @close="showAssociations = false">
      <p class="mb-4 text-sm text-gray-500 dark:text-dark-400">{{ t('upstreamSuppliers.associateHint') }}</p>
      <p v-if="associationError" role="alert" class="mb-3 text-sm text-red-600">{{ associationError }}</p>
      <div v-for="account in candidates" :key="account.id" class="flex items-center justify-between gap-3 border-b border-gray-100 py-3 dark:border-dark-700">
        <div class="flex min-w-0 items-center gap-3"><PlatformIcon :platform="account.platform" size="md" /><span class="truncate text-sm text-gray-800 dark:text-dark-100">{{ account.name }} <span class="text-xs text-gray-400">#{{ account.id }}</span></span></div>
        <button class="btn btn-secondary shrink-0 text-xs" :disabled="busyAccounts.has(account.id)" @click="associateAccount(account)">{{ t('common.add') }}</button>
      </div>
      <p v-if="!candidates.length" class="py-8 text-center text-sm text-gray-500">{{ candidatesLoading ? t('common.loading') : t('upstreamSuppliers.noCandidates') }}</p>
    </BaseDialog>
    <BaseDialog :show="!!confirmation" :title="confirmation?.title ?? ''" width="narrow" @close="!confirmBusy && (confirmation = null)">
      <p class="text-sm text-gray-600 dark:text-dark-300">{{ confirmation?.message }}</p>
      <p v-if="confirmError" role="alert" class="mt-3 text-sm text-red-600">{{ confirmError }}</p>
      <template #footer><button class="btn btn-secondary" :disabled="confirmBusy" @click="confirmation = null">{{ t('common.cancel') }}</button><button class="btn btn-danger" :disabled="confirmBusy" @click="runConfirmation">{{ t('common.confirm') }}</button></template>
    </BaseDialog>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import GroupBadge from '@/components/common/GroupBadge.vue'
import PlatformIcon from '@/components/common/PlatformIcon.vue'
import StatusBadge from '@/components/common/StatusBadge.vue'
import Pagination from '@/components/common/Pagination.vue'
import EditAccountModal from '@/components/account/EditAccountModal.vue'
import AccountModelSyncControls from '@/components/account/AccountModelSyncControls.vue'
import AccountActionMenu from '@/components/admin/account/AccountActionMenu.vue'
import AccountTestModal from '@/components/admin/account/AccountTestModal.vue'
import AccountStatsModal from '@/components/admin/account/AccountStatsModal.vue'
import ScheduledTestsPanel from '@/components/admin/account/ScheduledTestsPanel.vue'
import SupplierFormDialog from '@/components/account/SupplierFormDialog.vue'
import SupplierKeyDialog from '@/components/account/SupplierKeyDialog.vue'
import suppliersAPI, { supplierGateways, supplierGatewayMatches, supplierPlatforms, type UpstreamSupplier } from '@/api/admin/upstreamSuppliers'
import { adminAPI } from '@/api/admin'
import { useAppStore } from '@/stores'
import { extractApiErrorMessage } from '@/utils/apiError'
import { getPlatformSpec } from '@/constants/platformCatalog'
import type { Account, AdminGroup, Proxy } from '@/types'

const { t } = useI18n()
const app = useAppStore()
const suppliers = ref<UpstreamSupplier[]>([])
const selectedID = ref<number | null>(null)
const selected = computed(() => suppliers.value.find(s => s.id === selectedID.value) ?? null)
const accounts = ref<Account[]>([])
const groups = ref<AdminGroup[]>([])
const proxies = ref<Proxy[]>([])
const optionsReady = ref(false)
const loading = ref(false)
const accountsLoading = ref(false)
const error = ref('')
const search = ref('')
const platformFilter = ref('')
const page = ref(1)
const showSupplierForm = ref(false)
const editingSupplier = ref<UpstreamSupplier | null>(null)
const showKeyForm = ref(false)
const editingAccount = ref<Account | null>(null)
const busyAccounts = ref(new Set<number>())
const showAssociations = ref(false)
const candidates = ref<Account[]>([])
const candidatesLoading = ref(false)
const associationError = ref('')
const confirmation = ref<{ title: string; message: string; run: () => Promise<void> } | null>(null)
const confirmBusy = ref(false)
const confirmError = ref('')
const testingAccount = ref<Account | null>(null)
const statsAccount = ref<Account | null>(null)
const scheduleAccount = ref<Account | null>(null)
const scheduleModels = ref<{ value: string; label: string }[]>([])
let scheduleRequest = 0
const accountMenu = ref<{ show: boolean; account: Account | null; anchorRect: DOMRect | null }>({ show: false, account: null, anchorRect: null })
const showMerge = ref(false)
const mergeTargetID = ref('')
const merging = ref(false)
const mergeError = ref('')
let accountRequest = 0
const filteredAccounts = computed(() => {
  const query = search.value.trim().toLowerCase()
  return accounts.value.filter(a => (!platformFilter.value || a.platform === platformFilter.value) && (!query || `${a.name} ${a.id} ${a.groups?.map(g => g.name).join(' ')}`.toLowerCase().includes(query)))
})
const pageAccounts = computed(() => filteredAccounts.value.slice((page.value - 1) * 20, page.value * 20))
const platformLabel = (platform: string) => getPlatformSpec(platform)?.display_name ?? platform
const formatBalance = (value: number | null) => value === null ? t('upstreamSuppliers.notRecorded') : new Intl.NumberFormat(undefined, { style: 'currency', currency: 'USD', maximumFractionDigits: 2 }).format(value)
const failure = (err: unknown) => extractApiErrorMessage(err, t('upstreamSuppliers.failed'))

async function loadSuppliers(preferID = selectedID.value) {
  suppliers.value = await suppliersAPI.list()
  selectedID.value = suppliers.value.some(s => s.id === preferID) ? preferID : suppliers.value[0]?.id ?? null
}
async function loadAccounts() {
  const request = ++accountRequest
  const id = selectedID.value
  if (!id) { accounts.value = []; return }
  accountsLoading.value = true
  try {
    const data = await suppliersAPI.accounts(id)
    if (request === accountRequest) { accounts.value = data; page.value = Math.min(page.value, Math.max(1, Math.ceil(data.length / 20))) }
  } catch (err) { if (request === accountRequest) error.value = failure(err) }
  finally { if (request === accountRequest) accountsLoading.value = false }
}
async function reload() {
  loading.value = true
  error.value = ''
  try {
    await loadSuppliers()
    await Promise.all([loadAccounts(), optionsReady.value ? Promise.resolve() : loadOptions()])
  } catch (err) { error.value = failure(err) }
  finally { loading.value = false }
}
watch(selectedID, () => {
  accounts.value = []; search.value = ''; page.value = 1; showAssociations.value = false
  accountMenu.value.show = false; testingAccount.value = null; statsAccount.value = null; closeSchedule(); showMerge.value = false
  void loadAccounts()
})
watch([search, platformFilter], () => { page.value = 1 })
watch(filteredAccounts, data => { page.value = Math.min(page.value, Math.max(1, Math.ceil(data.length / 20))) })
function openSupplierForm(supplier: UpstreamSupplier | null) { editingSupplier.value = supplier; showSupplierForm.value = true }
async function supplierSaved(id: number) {
  app.showSuccess(t('upstreamSuppliers.saved'))
  try { await loadSuppliers(id) } catch (err) { error.value = failure(err) }
}
async function accountCreated() {
  app.showSuccess(t('upstreamSuppliers.created'))
  await reload()
}
function modelSyncUpdated(account: Account) { accounts.value = accounts.value.map(a => a.id === account.id ? account : a) }
function accountUpdated(account: Account) {
  accounts.value = accounts.value.map(a => a.id === account.id ? account : a)
  editingAccount.value = null
  app.showSuccess(t('upstreamSuppliers.saved'))
}
async function accountAction(account: Account, action: () => Promise<void>) {
  if (busyAccounts.value.has(account.id)) return
  busyAccounts.value.add(account.id)
  try { await action() } catch (err) { app.showError(failure(err)) }
  finally { busyAccounts.value.delete(account.id) }
}
async function editAccount(account: Account) {
  await openDetails(account, result => { editingAccount.value = result })
}
async function openDetails(account: Account, accept: (account: Account) => void) {
  const supplierID = selectedID.value
  await accountAction(account, async () => {
    const result = await adminAPI.accounts.getById(account.id)
    if (selectedID.value === supplierID) accept(result)
  })
}
function openAccountMenu(event: MouseEvent, account: Account) {
  accountMenu.value = { show: true, account, anchorRect: (event.currentTarget as HTMLElement).getBoundingClientRect() }
}
function openTest(account: Account) { return openDetails(account, result => { testingAccount.value = result }) }
function openStats(account: Account) { return openDetails(account, result => { statsAccount.value = result }) }
function closeTest() { testingAccount.value = null; void loadAccounts() }
function closeSchedule() { scheduleRequest++; scheduleAccount.value = null; scheduleModels.value = [] }
async function openSchedule(account: Account) {
  const request = ++scheduleRequest
  scheduleAccount.value = account; scheduleModels.value = []
  try {
    const models = await adminAPI.accounts.getAvailableModels(account.id)
    if (request === scheduleRequest && scheduleAccount.value?.id === account.id) scheduleModels.value = models.map(m => ({ value: m.id, label: m.display_name || m.id }))
  } catch (err) { if (request === scheduleRequest) app.showError(failure(err)) }
}
async function duplicateAccount(account: Account) {
  await accountAction(account, async () => {
    const result = await adminAPI.accounts.duplicate(account.id)
    const supplierID = Number(account.extra?.manual_supplier_id)
    if (supplierID && !result.extra?.manual_supplier_id) await suppliersAPI.associate(supplierID, result.id)
    app.showSuccess(t('admin.accounts.duplicateSuccess', { name: result.name }))
    await reload()
  })
}
async function recoverAccount(account: Account) {
  await accountAction(account, async () => { modelSyncUpdated(await adminAPI.accounts.recoverState(account.id)); app.showSuccess(t('admin.accounts.recoverStateSuccess')) })
}
async function resetAccountQuota(account: Account) {
  await accountAction(account, async () => { modelSyncUpdated(await adminAPI.accounts.resetAccountQuota(account.id)); app.showSuccess(t('common.success')) })
}
function openMerge() { mergeTargetID.value = ''; mergeError.value = ''; showMerge.value = true }
async function mergeSupplier() {
  const id = selectedID.value
  const targetID = Number(mergeTargetID.value)
  if (!id || !targetID || merging.value) return
  merging.value = true; mergeError.value = ''
  try {
    const result = await suppliersAPI.merge(id, targetID)
    await loadSuppliers(result.id)
    await loadAccounts()
    showMerge.value = false
    app.showSuccess(t('upstreamSuppliers.merged'))
  } catch (err) { mergeError.value = failure(err) }
  finally { merging.value = false }
}
async function toggleScheduling(account: Account) {
  await accountAction(account, async () => {
    const result = await adminAPI.accounts.setSchedulable(account.id, !account.schedulable)
    accounts.value = accounts.value.map(a => a.id === result.id ? result : a)
  })
}
async function openAssociations() {
  const id = selectedID.value
  if (!id) return
  showAssociations.value = true; candidatesLoading.value = true; candidates.value = []; associationError.value = ''
  try {
    const data = await suppliersAPI.accounts(id, true)
    if (selectedID.value === id) candidates.value = data
  } catch (err) { associationError.value = failure(err) }
  finally { candidatesLoading.value = false }
}
async function associateAccount(account: Account) {
  const id = selectedID.value
  if (!id) return
  await accountAction(account, async () => {
    await suppliersAPI.associate(id, account.id)
    candidates.value = candidates.value.filter(a => a.id !== account.id)
    app.showSuccess(t('upstreamSuppliers.linked'))
    await reload()
  })
}
function setConfirmation(title: string, message: string, run: () => Promise<void>) { confirmError.value = ''; confirmation.value = { title, message, run } }
function confirmSupplierDelete(supplier: UpstreamSupplier) {
  setConfirmation(t('upstreamSuppliers.deleteSupplier'), t('upstreamSuppliers.deleteSupplierConfirm', { name: supplier.name }), async () => { await suppliersAPI.remove(supplier.id); await reload() })
}
function confirmUnlink(account: Account) {
  const id = selectedID.value
  if (!id) return
  setConfirmation(t('upstreamSuppliers.unlink'), t('upstreamSuppliers.unlinkConfirm', { name: account.name }), async () => { await suppliersAPI.unlink(id, account.id); await reload() })
}
function confirmAccountDelete(account: Account) {
  setConfirmation(t('upstreamSuppliers.deleteKey'), t('upstreamSuppliers.deleteKeyConfirm', { name: account.name }), async () => { await adminAPI.accounts.delete(account.id); await reload() })
}
async function runConfirmation() {
  if (!confirmation.value || confirmBusy.value) return
  confirmBusy.value = true
  try { await confirmation.value.run(); confirmation.value = null } catch (err) { confirmError.value = failure(err) }
  finally { confirmBusy.value = false }
}
async function loadOptions() {
  const [allGroups, allProxies] = await Promise.all([adminAPI.groups.getAll(), adminAPI.proxies.getAll()])
  groups.value = allGroups
  proxies.value = allProxies
  optionsReady.value = true
}
onMounted(() => { void reload() })
</script>

<style scoped>
.supplier-workspace { display: grid; grid-template-columns: minmax(0, 1fr); min-height: 480px; }
.supplier-sidebar { min-width: 0; }
.supplier-table th, .supplier-table td { padding: 12px 14px; vertical-align: middle; }
.supplier-table th { font-weight: 500; }
@media (min-width: 1536px) { .supplier-workspace { grid-template-columns: 220px minmax(0, 1fr); } }
</style>
