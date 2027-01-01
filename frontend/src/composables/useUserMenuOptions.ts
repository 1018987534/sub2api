import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAppStore, useAuthStore } from '@/stores'
import { FeatureFlags, makeSidebarFlag } from '@/utils/featureFlags'
import { resolveSiteBillingMode } from '@/utils/siteBillingMode'
import { resolveUserMenuOptions } from '@/utils/userMenuVisibility'
import { useBatchImageAccess } from '@/composables/useBatchImageAccess'

// Do not apply hidden_user_menu_items here: the settings must retain hidden
// entries so they can be restored. Only the sidebar applies that final filter.
export function useUserMenuOptions() {
  const app = useAppStore()
  const auth = useAuthStore()
  const { t } = useI18n()
  const { canUseBatchImage } = useBatchImageAccess()
  const availableChannels = makeSidebarFlag(FeatureFlags.availableChannels)
  const monitor = makeSidebarFlag(FeatureFlags.channelMonitor)
  const subscription = makeSidebarFlag(FeatureFlags.subscription)
  const payment = makeSidebarFlag(FeatureFlags.payment)
  const affiliate = makeSidebarFlag(FeatureFlags.affiliate)
  const balanceNotifications = makeSidebarFlag(FeatureFlags.balanceNotifications)
  const mcp = makeSidebarFlag(FeatureFlags.mcp)

  return computed(() => {
    const settings = app.cachedPublicSettings
    const mode = resolveSiteBillingMode(settings)
    return resolveUserMenuOptions({
      availability: {
        batchImage: canUseBatchImage.value,
        availableChannels: availableChannels(), monitor: monitor(),
        subscriptions: subscription() && settings?.hide_user_subscriptions_menu !== true,
        payment: payment(), affiliate: affiliate(), lottery: auth.isAuthenticated,
        balanceNotifications: balanceNotifications(), mcp: mcp(),
      },
      simpleMode: auth.isSimpleMode,
      customMenuItems: settings?.custom_menu_items ?? [],
      translate: key => t(key),
      purchaseLabel: t(mode === 'recharge_only' ? 'nav.recharge' : mode === 'subscription_only' ? 'nav.subscribe' : 'nav.buySubscription'),
    })
  })
}
