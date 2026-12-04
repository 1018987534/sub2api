import { describe, expect, it } from 'vitest'
import { formatCoin } from '../coin'
import { formatCurrency } from '../format'
import { displayPrice } from '@/components/customModelPlaza/format'
import { formatTokenPricePerMillion } from '../usagePricing'

describe('coin display', () => {
  it.each([
    [5, '5.00coin'],
    [0, '0.00coin'],
    [49115.42, '49,115.42coin'],
    [-5, '-5.00coin'],
    [null, '0.00coin'],
    [undefined, '0.00coin'],
    [Number.NaN, '0.00coin'],
  ])('preserves the value and adds a trailing unit for %s', (value, expected) => {
    expect(formatCoin(value, {}, 'en-US')).toBe(expected)
  })

  it('keeps small positive and negative account amounts readable', () => {
    expect(formatCurrency(0.000123)).toBe('0.000123coin')
    expect(formatCurrency(-0.000123)).toBe('-0.000123coin')
  })

  it('keeps unset model prices distinct from free prices and preserves cache-price precision', () => {
    expect(displayPrice(null)).toBe('—')
    expect(displayPrice(0)).toBe('0.00coin')
    expect(displayPrice(5)).toBe('5.00coin')
    expect(displayPrice(0.125)).toBe('0.125coin')
    expect(displayPrice(0.0000000001)).toBe('0.0000000001coin')
  })

  it('adds the unit after the per-million value without changing the calculation', () => {
    expect(formatTokenPricePerMillion(0.00001, 2)).toBe('5.0000coin')
    expect(formatTokenPricePerMillion(0.00001, 2, { withCurrencySymbol: false })).toBe('5.0000')
  })
})
