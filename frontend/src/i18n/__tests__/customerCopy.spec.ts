import { describe, expect, it } from 'vitest'
import zh from '../locales/zh'
import en from '../locales/en'

function strings(value: unknown): string[] {
  if (typeof value === 'string') return [value]
  if (value && typeof value === 'object') return Object.values(value).flatMap(strings)
  return []
}

describe('customer copy keeps source diagnostics private', () => {
  for (const [language, locale] of Object.entries({ zh, en })) {
    it(language + ' public product text does not disclose supply sources', () => {
      const content = [locale.customModelPlaza, locale.batchImage, locale.imageStudio, locale.home, locale.mcp,
        locale.usage.errors, locale.usage.imageSizeSourceOutput]
      expect(strings(content).join(' ')).not.toMatch(/上游|供应商|upstream|supplier|reseller|mdkj\.lol|o10\.top/i)
    })
    it(language + ' public monitor categories use product labels', () => {
      const { upstream_forbidden, upstream_5xx, ...publicCategories } = locale.channelMonitorV2.errorCategories
      expect(strings(publicCategories).join(' ')).not.toMatch(/上游|upstream|供应商|supplier/i)
      expect(publicCategories.service_error).toBeTruthy()
      expect(upstream_forbidden).toBeTruthy()
      expect(upstream_5xx).toBeTruthy()
    })
  }
})
