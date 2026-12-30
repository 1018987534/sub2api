<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { getDataRetention, updateDataRetention } from '@/api/admin/dataRetention'
import { useAppStore } from '@/stores'

const { t } = useI18n()
const app = useAppStore()
const days = ref(30)
const savedDays = ref(30)
const loading = ref(true)
const saving = ref(false)
const loadFailed = ref(false)

async function load() {
  loading.value = true
  loadFailed.value = false
  try {
    const value = await getDataRetention()
    days.value = savedDays.value = value.retention_days
  } catch {
    loadFailed.value = true
    app.showError(t('admin.settings.dataRetention.loadFailed'))
  } finally {
    loading.value = false
  }
}

async function save() {
  if (loading.value || saving.value || loadFailed.value) return
  if (!Number.isInteger(days.value) || days.value < 1 || days.value > 3650) {
    app.showError(t('admin.settings.dataRetention.invalid'))
    return
  }
  if (days.value < savedDays.value && !window.confirm(t('admin.settings.dataRetention.shortenWarning', { days: days.value }))) return
  saving.value = true
  try {
    const value = await updateDataRetention({ retention_days: days.value })
    days.value = savedDays.value = value.retention_days
    app.showSuccess(t('admin.settings.dataRetention.saved'))
  } catch {
    app.showError(t('admin.settings.dataRetention.saveFailed'))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <section class="card" data-testid="data-retention-settings" :aria-busy="loading || saving">
    <header class="border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <h2 class="text-lg font-semibold text-gray-900 dark:text-white">{{ t('admin.settings.dataRetention.title') }}</h2>
      <p class="mt-1 text-sm text-gray-500">{{ t('admin.settings.dataRetention.description') }}</p>
    </header>
    <div class="space-y-4 p-6">
      <p class="text-sm text-gray-500">{{ t('admin.settings.dataRetention.protected') }}</p>
      <div v-if="loadFailed" role="alert">
        <p>{{ t('admin.settings.dataRetention.loadFailed') }}</p>
        <button type="button" class="btn btn-secondary" @click="load">{{ t('common.tryAgain') }}</button>
      </div>
      <fieldset :disabled="loading || saving || loadFailed" class="flex flex-wrap items-center gap-3">
        <label for="operational-retention-days">{{ t('admin.settings.dataRetention.days') }}</label>
        <input id="operational-retention-days" v-model.number="days" type="number" min="1" max="3650" step="1" class="input w-28" />
        <button type="button" class="btn btn-secondary" @click="days = 7">{{ t('admin.settings.dataRetention.preset7') }}</button>
        <button type="button" class="btn btn-secondary" @click="days = 30">{{ t('admin.settings.dataRetention.preset30') }}</button>
        <button type="button" class="btn btn-primary" @click="save">{{ saving ? t('common.saving') : t('common.save') }}</button>
      </fieldset>
      <p class="text-sm text-gray-500">{{ t('admin.settings.dataRetention.warning') }}</p>
    </div>
  </section>
</template>
