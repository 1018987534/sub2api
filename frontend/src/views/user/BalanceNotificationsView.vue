<template>
  <AppLayout>
    <div data-testid="balance-notifications-shell" class="mx-auto max-w-[950px] space-y-6">
      <div v-if="loading" class="flex justify-center py-12">
        <LoadingSpinner />
      </div>
      <div v-else-if="loadError" role="alert" class="card space-y-4 p-6">
        <p class="text-sm text-red-600 dark:text-red-400">{{ loadError }}</p>
        <button class="btn btn-secondary" @click="loadSettings">{{ t('common.tryAgain') }}</button>
      </div>
      <ProfileBalanceNotifyCard
        v-else-if="user && notificationsEnabled"
        :enabled="user.balance_notify_enabled ?? true"
        :threshold="user.balance_notify_threshold"
        :extra-emails="user.balance_notify_extra_emails ?? []"
        :system-default-threshold="systemDefaultThreshold"
      />
      <div v-else role="status" class="card p-6 text-sm text-gray-500 dark:text-gray-400">
        {{ t('profile.balanceNotify.unavailable') }}
      </div>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import LoadingSpinner from '@/components/common/LoadingSpinner.vue'
import ProfileBalanceNotifyCard from '@/components/user/profile/ProfileBalanceNotifyCard.vue'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorMessage } from '@/utils/apiError'
import { FeatureFlags, resolveFeatureFlag } from '@/utils/featureFlags'

const { t } = useI18n()
const appStore = useAppStore()
const authStore = useAuthStore()
const user = computed(() => authStore.user)
const loading = ref(true)
const loadError = ref('')
const notificationsEnabled = ref(false)
const systemDefaultThreshold = ref(0)

async function loadSettings() {
  loading.value = true
  loadError.value = ''
  try {
    const [, settings] = await Promise.all([
      authStore.refreshUser(),
      appStore.fetchPublicSettings()
    ])
    if (!settings || !authStore.user) {
      throw new Error(t('profile.balanceNotify.loadFailed'))
    }
    notificationsEnabled.value = resolveFeatureFlag(settings, FeatureFlags.balanceNotifications)
    systemDefaultThreshold.value = settings.balance_low_notify_threshold ?? 0
  } catch (error: unknown) {
    loadError.value = extractApiErrorMessage(error, t('profile.balanceNotify.loadFailed'))
  } finally {
    loading.value = false
  }
}

onMounted(loadSettings)
</script>
