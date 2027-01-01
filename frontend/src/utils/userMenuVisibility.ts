// Stable IDs persisted by the server; operational administrator menus are excluded.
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
  { id: 'balance-notifications', path: '/balance-notifications', label: 'profile.balanceNotify.title' },
  { id: 'feedback', path: '/feedback', label: 'nav.feedback' },
  { id: 'support', path: '/support', label: 'nav.support' },
  { id: 'image-studio', path: '/image-studio', label: 'nav.imageStudio' },
  { id: 'mcp', path: '/settings/mcp', label: 'mcp.title' },
] as const

export function isUserMenuHidden(path: string, hidden: readonly string[] = []): boolean {
  const item = userMenuOptions.find(item => item.path === path)
  return item !== undefined && hidden.includes(item.id)
}
