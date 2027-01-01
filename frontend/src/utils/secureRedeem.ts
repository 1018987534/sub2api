// Secure welfare cookies cannot persist over plain HTTP. Upgrade only the
// existing redemption route; do not copy credentials between storage origins.
export function secureRedeemURL(href: string, fullPath: string): string | null {
  const current = new URL(href)
  const target = new URL(fullPath, current.origin)
  if (current.protocol !== 'http:' || target.origin !== current.origin || target.pathname !== '/redeem') return null
  if (current.hostname === 'localhost' || current.hostname.endsWith('.localhost') || current.hostname === '[::1]' || /^127\./.test(current.hostname)) return null
  target.protocol = 'https:'
  return target.href
}
