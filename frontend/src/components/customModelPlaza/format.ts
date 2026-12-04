import type { CustomPlazaTier } from '@/api/customModelPlaza'
import { formatCoin } from '@/utils/coin'

export function tierLabel({ min_tokens: min, max_tokens: max }: CustomPlazaTier): string {
  const compact = (n: number) => n >= 1000 && n % 1000 === 0 ? `${n / 1000}K` : String(n)
  if (max > 0 && min > 0) return `>${compact(min)} – ≤${compact(max)}`
  if (max > 0) return `≤${compact(max)}`
  return min > 0 ? `>${compact(min)}` : ''
}

export function displayPrice(price?: number | null): string {
  return price == null ? '—' : formatCoin(price, { maximumFractionDigits: 10 }, 'en-US')
}
