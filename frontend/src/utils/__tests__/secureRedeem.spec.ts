import { describe, expect, it } from 'vitest'
import { secureRedeemURL } from '../secureRedeem'

describe('redemption uses a secure browser origin', () => {
  it('upgrades direct and SPA navigation before any cookie-dependent request', () => {
    expect(secureRedeemURL('http://example.test/redeem?x=1#history', '/redeem?x=1#history')).toBe('https://example.test/redeem?x=1#history')
    expect(secureRedeemURL('http://example.test/dashboard', '/redeem')).toBe('https://example.test/redeem')
  })
  it('keeps HTTPS and unrelated HTTP routes untouched', () => {
    expect(secureRedeemURL('https://example.test/redeem', '/redeem')).toBeNull()
    expect(secureRedeemURL('http://example.test/admin/settings', '/admin/settings')).toBeNull()
    expect(secureRedeemURL('http://example.test/', '//other.example/redeem')).toBeNull()
  })
  it.each(['localhost', '127.0.0.1', '[::1]', 'app.localhost'])('preserves local development at %s', host => {
    expect(secureRedeemURL('http://' + host + ':5173/redeem', '/redeem')).toBeNull()
  })
})
