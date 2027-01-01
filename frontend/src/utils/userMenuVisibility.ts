import type { CustomMenuItem } from '@/types'

// Canonical personal navigation order, shared by the sidebar and its settings.
// Profile is deliberately fixed: hiding navigation must not remove account access.
export const userMenuOptions = [
  { id: 'keys', path: '/keys', label: 'nav.apiKeys' },
  { id: 'batch-image', path: '/batch-image', label: 'nav.batchImage' },
  { id: 'usage', path: '/usage', label: 'nav.usage' },
  { id: 'available-channels', path: '/available-channels', label: 'nav.availableChannels' },
  { id: 'monitor', path: '/monitor', label: 'nav.channelStatus' },
  { id: 'subscriptions', path: '/subscriptions', label: 'nav.mySubscriptions' },
  { id: 'purchase', path: '/purchase', label: 'nav.buySubscription' },
  { id: 'orders', path: '/orders', label: 'nav.myOrders' },
  { id: 'redeem', path: '/redeem', label: 'nav.redeem' },
  { id: 'affiliate', path: '/affiliate', label: 'nav.affiliate' },
  { id: 'lottery', path: '/lottery', label: 'nav.lottery' },
  { id: 'profile', path: '/profile', label: 'nav.profile' },
  { id: 'balance-notifications', path: '/balance-notifications', label: 'profile.balanceNotify.title' },
  { id: 'feedback', path: '/feedback', label: 'nav.feedback' },
  { id: 'support', path: '/support', label: 'nav.support' },
  { id: 'image-studio', path: '/image-studio', label: 'nav.imageStudio' },
  { id: 'mcp', path: '/settings/mcp', label: 'mcp.title' },
] as const

export interface UserMenuOption {
  id: string
  path: string
  label: string
  iconSvg?: string
  fixed?: boolean
}

export interface UserMenuAvailability {
  batchImage: boolean
  availableChannels: boolean
  monitor: boolean
  subscriptions: boolean
  payment: boolean
  affiliate: boolean
  lottery: boolean
  balanceNotifications: boolean
  mcp: boolean
}

const featureForMenu: Partial<Record<string, keyof UserMenuAvailability>> = {
  'batch-image': 'batchImage', 'available-channels': 'availableChannels',
  monitor: 'monitor', subscriptions: 'subscriptions', purchase: 'payment',
  orders: 'payment', affiliate: 'affiliate', lottery: 'lottery',
  'balance-notifications': 'balanceNotifications', mcp: 'mcp',
}
const hiddenInSimpleMode = new Set(['batch-image', 'usage', 'subscriptions', 'purchase', 'orders', 'redeem', 'affiliate', 'lottery'])

export function resolveUserMenuOptions(input: {
  availability: UserMenuAvailability
  simpleMode: boolean
  customMenuItems: readonly CustomMenuItem[]
  translate: (key: string) => string
  purchaseLabel: string
}): UserMenuOption[] {
  const items: UserMenuOption[] = userMenuOptions
    .filter(item => {
      const feature = featureForMenu[item.id]
      return (!feature || input.availability[feature]) && !(input.simpleMode && hiddenInSimpleMode.has(item.id))
    })
    .map(item => ({
      id: item.id, path: item.path,
      label: item.id === 'purchase' ? input.purchaseLabel : input.translate(item.label),
      fixed: item.id === 'profile',
    }))
  const custom = input.customMenuItems.filter(item => item.visibility === 'user').slice().sort((a, b) => a.sort_order - b.sort_order)
  items.push(...custom.map(item => ({ id: 'custom:' + item.id, path: '/custom/' + item.id, label: item.label, iconSvg: item.icon_svg })))
  return items
}

export function isUserMenuHidden(path: string, hidden: readonly string[] = []): boolean {
  if (path.startsWith('/custom/')) return hidden.includes('custom:' + path.slice('/custom/'.length))
  const item = userMenuOptions.find(item => item.path === path)
  return item !== undefined && item.id !== 'profile' && hidden.includes(item.id)
}
