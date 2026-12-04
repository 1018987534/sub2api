/** Site credits retain their stored value; coin is a display unit, not an FX conversion. */
export const COIN_UNIT = 'coin'

export function formatCoin(
  amount: number | null | undefined,
  options: Intl.NumberFormatOptions = {},
  locale?: string,
): string {
  const value = amount != null && Number.isFinite(amount) ? amount : 0
  return new Intl.NumberFormat(locale, {
    minimumFractionDigits: 2,
    maximumFractionDigits: 2,
    ...options,
    style: 'decimal',
  }).format(value) + COIN_UNIT
}
