// Preview uses the same 8-decimal fixed-point scale as the backend, never floats.
export function welfareBudget(amount: string, count: number): string | null {
  if (!/^(0|[1-9][0-9]{0,6})(\.[0-9]{1,8})?$/.test(amount) || !Number.isInteger(count) || count < 1 || count > 10000) return null
  const [whole, fraction = ''] = amount.split('.')
  const minor = BigInt(whole) * 100000000n + BigInt(fraction.padEnd(8, '0'))
  const total = minor * BigInt(count)
  if (minor <= 0n || total > 1000000n * 100000000n) return null
  return (total / 100000000n).toString() + '.' + (total % 100000000n).toString().padStart(8, '0')
}

interface PendingMutation { request_id: string; fingerprint: string }
const pending = new Map<string, PendingMutation>()
function storageKey(scope: string) { return 'welfare-pending-' + scope }
export function welfareRequestID(scope: string, payload: unknown): string {
  const fingerprint = JSON.stringify(payload)
  let prior = pending.get(scope)
  try { prior = JSON.parse(sessionStorage.getItem(storageKey(scope)) || 'null') ?? prior } catch { /* private mode */ }
  if (prior?.fingerprint === fingerprint) return prior.request_id
  const next = { request_id: crypto.randomUUID(), fingerprint }
  pending.set(scope, next)
  try { sessionStorage.setItem(storageKey(scope), JSON.stringify(next)) } catch { /* memory fallback */ }
  return next.request_id
}
export function completeWelfareRequest(scope: string) {
  pending.delete(scope)
  try { sessionStorage.removeItem(storageKey(scope)) } catch { /* private mode */ }
}
export function pendingWelfarePayload<T>(scope: string): T | null {
  try { const saved = JSON.parse(sessionStorage.getItem(storageKey(scope)) || 'null'); return saved ? JSON.parse(saved.fingerprint) as T : null } catch { return null }
}

export function formatWelfareAmount(value: number): string {
  return value.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 8, useGrouping: false })
}
