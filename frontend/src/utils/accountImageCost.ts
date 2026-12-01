import type { AccountImageCostPricing } from '@/types'

export type ImageCostField = 'price_1k' | 'price_2k' | 'price_4k' | 'rate_multiplier'
export type ImageCostFormRule = { model: string } & Record<ImageCostField, number | ''>

export const newImageCostRule = (): ImageCostFormRule => ({
  model: '*', price_1k: '', price_2k: '', price_4k: '', rate_multiplier: 1
})

export const readImageCostPricing = (extra: unknown): ImageCostFormRule[] => {
  const raw = (extra as Record<string, unknown> | undefined)?.image_cost_pricing
  if (!Array.isArray(raw)) return []
  return raw.map(rule => ({
    model: typeof rule?.model === 'string' ? rule.model : '',
    price_1k: rule?.price_1k ?? '', price_2k: rule?.price_2k ?? '',
    price_4k: rule?.price_4k ?? '', rate_multiplier: rule?.rate_multiplier ?? ''
  }))
}

export const isValidImageCostPricing = (rules: ImageCostFormRule[]): boolean => {
  if (rules.length > 32) return false
  const seen = new Set<string>()
  return rules.every(rule => {
    const model = rule.model.trim().toLowerCase()
    if (!model || model.length > 200 || (model !== '*' && model.includes('*')) || seen.has(model)) return false
    seen.add(model)
    return [rule.price_1k, rule.price_2k, rule.price_4k, rule.rate_multiplier]
      .every(value => typeof value === 'number' && Number.isFinite(value) && value >= 0)
  })
}

export const serializeImageCostPricing = (rules: ImageCostFormRule[]): AccountImageCostPricing[] =>
  rules.map(rule => ({
    model: rule.model.trim(), price_1k: Number(rule.price_1k), price_2k: Number(rule.price_2k),
    price_4k: Number(rule.price_4k), rate_multiplier: Number(rule.rate_multiplier)
  }))
