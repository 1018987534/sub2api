/** Site credits retain their stored value; coins is a display unit, not an FX conversion. */
export const COIN_UNIT = 'coins'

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
  }).format(value) + ' ' + COIN_UNIT
}
