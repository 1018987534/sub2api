import { describe, expect, it } from 'vitest'
import { formatCoin } from '../coin'
import { formatCurrency } from '../format'
import { displayPrice } from '@/components/customModelPlaza/format'
import { formatTokenPricePerMillion } from '../usagePricing'

describe('coins display', () => {
  it.each([
    [5, '5.00 coins'],
    [0, '0.00 coins'],
    [49115.42, '49,115.42 coins'],
    [-5, '-5.00 coins'],
    [null, '0.00 coins'],
    [undefined, '0.00 coins'],
    [Number.NaN, '0.00 coins'],
  ])('preserves the value and adds a trailing unit for %s', (value, expected) => {
    expect(formatCoin(value, {}, 'en-US')).toBe(expected)
  })

  it('keeps small positive and negative account amounts readable', () => {
    expect(formatCurrency(0.000123)).toBe('0.000123 coins')
    expect(formatCurrency(-0.000123)).toBe('-0.000123 coins')
  })

  it('keeps unset model prices distinct from free prices and preserves cache-price precision', () => {
    expect(displayPrice(null)).toBe('—')
    expect(displayPrice(0)).toBe('0.00 coins')
    expect(displayPrice(5)).toBe('5.00 coins')
    expect(displayPrice(0.125)).toBe('0.125 coins')
    expect(displayPrice(0.0000000001)).toBe('0.0000000001 coins')
  })

  it('adds the unit after the per-million value without changing the calculation', () => {
    expect(formatTokenPricePerMillion(0.00001, 2)).toBe('5.0000 coins')
    expect(formatTokenPricePerMillion(0.00001, 2, { withCurrencySymbol: false })).toBe('5.0000')
  })
})
