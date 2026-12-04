import { describe, expect, it } from 'vitest'
import { formatScaled } from '../pricing'

describe('formatScaled', () => {
  it.each([
    [1e-10, 1, '1e-10coin'],
    [1.25e-10, 1, '1.25e-10coin'],
    [1e-20, 1, '1e-20coin'],
    [1e-16, 1_000_000, '1e-10coin'],
    [1e10, 1, '10000000000coin'],
  ])('preserves the magnitude of %s scaled by %s', (value, scale, expected) => {
    expect(formatScaled(value, scale)).toBe(expected)
  })

  it.each([
    [0.000003, 1_000_000, 0, '3coin'],
    [0.000003, 1_000_000, 2, '3.00coin'],
    [1.25e-8, 1_000_000, 2, '0.0125coin'],
    [5e-8, 1_000_000, 0, '0.05coin'],
    [0, 1, 2, '0.00coin'],
    [null, 1_000_000, 0, '-'],
  ])('retains ordinary pricing and padding for %s', (value, scale, digits, expected) => {
    expect(formatScaled(value, scale, digits)).toBe(expected)
  })
})
