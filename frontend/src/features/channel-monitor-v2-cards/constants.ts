import type { IntelligenceMetadata } from '@/api/intelligence'

export const INTELLIGENCE_CAPTION = 'Dubias 三样本指纹检测 · 近 60 次 · 按配置间隔运行'
export const INTELLIGENCE_LEGEND = '绿色指纹一致 · 黄色不一致 · 灰色无法判定'
export const INTELLIGENCE_WINDOW_MS = 60 * 60 * 1000

export function formatIntelligenceModelLabel(metadata?: IntelligenceMetadata): string {
 const name = metadata?.model.trim() || '—'
 const effort = metadata?.protocol === 'messages' ? '' : ` · ${metadata?.reasoning_effort || '—'}`
 return `${name}${effort}`
}

export const detectorName = (detector?: string) => detector === 'candy-v1' ? '糖果测试检测' : '指纹检测'
export const intelligenceCaption = (detector?: string) => detector === 'candy-v1' ? '糖果单题测试 · 近 60 次 · 按配置间隔运行' : INTELLIGENCE_CAPTION
export const intelligenceLegend = (detector?: string) => detector === 'candy-v1' ? '绿色测试通过 · 黄色未通过 · 灰色无法判定' : INTELLIGENCE_LEGEND
