import type { IntelligenceMetadata } from '@/api/intelligence'

export const INTELLIGENCE_CAPTION = '持续自动检测，发现异常立即切换账号，并将异常账号移出正常调度池。'
export const INTELLIGENCE_LEGEND = '绿：检测通过 · 黄：异常触发自动切号 · 灰：无法判定'
export const INTELLIGENCE_WINDOW_MS = 60 * 60 * 1000

export function formatIntelligenceModelLabel(metadata?: IntelligenceMetadata): string {
 const name = metadata?.model.trim() || '—'
 const effort = metadata?.protocol === 'messages' ? '' : ` · ${metadata?.reasoning_effort || '—'}`
 return `${name}${effort}`
}

export const detectorName = (detector?: string) => detector === 'candy-v1' ? '糖果测试检测' : '指纹检测'
export const intelligenceCaption = (_detector?: string) => INTELLIGENCE_CAPTION
export const intelligenceLegend = (_detector?: string) => INTELLIGENCE_LEGEND
