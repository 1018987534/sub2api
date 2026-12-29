import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import { compileStyle, parse } from 'vue/compiler-sfc'
import IntelligenceTimelineRow from '../IntelligenceTimelineRow.vue'
import timelineSource from '../IntelligenceTimelineRow.vue?raw'
import type { IntelligenceRecord } from '@/api/intelligence'

const now = Date.parse('2026-12-10T01:50:00+08:00')
const records: IntelligenceRecord[] = ['normal', 'degraded', 'error'].map((status, index) => ({
  id: index + 1, group_id: 1, status: status as IntelligenceRecord['status'],
  checked_at: new Date(now - (3 - index) * 60000).toISOString(), duration_ms: 2400
}))
const props = { records, now, probeId: 0 }

describe('intelligence timeline legend and colors', () => {
  it.each([
    ['light', 'rgb(16, 185, 129)', 'rgb(156, 163, 175)'],
    ['dark', 'rgb(52, 211, 153)', 'rgb(75, 85, 99)']
  ])('uses gray for no-result errors in the %s theme without changing detection status', async (theme, green, gray) => {
    const style = document.createElement('style')
    const host = document.createElement('div')
    host.className = theme === 'dark' ? 'dark' : ''
    const { descriptor } = parse(timelineSource)
    const compiled = compileStyle({ source: descriptor.styles[0].content, filename: 'IntelligenceTimelineRow.vue', id: 'probe', scoped: false })
    expect(compiled.errors).toEqual([])
    style.textContent = compiled.code
    document.head.append(style)
    document.body.append(host)
    const wrapper = mount(IntelligenceTimelineRow, { props, attachTo: host })
    try {
      expect(wrapper.text()).toContain('绿：检测通过 · 黄：异常触发自动切号 · 灰：无法判定')
      expect(wrapper.text()).not.toContain('错误红')
      expect(getComputedStyle(wrapper.get('.probe-bar.normal').element).backgroundColor).toBe(green)
      expect(getComputedStyle(wrapper.get('.probe-bar.degraded').element).backgroundColor).toBe('rgb(251, 191, 36)')
      expect(getComputedStyle(wrapper.get('.probe-bar.error').element).backgroundColor).toBe(gray)
      expect(getComputedStyle(wrapper.get('.probe-dot.error').element).backgroundColor).toBe(gray)
      expect(wrapper.findAll('.probe-slot')).toHaveLength(60)
      expect(wrapper.findAll('.probe-bar')).toHaveLength(3)
      expect(wrapper.get('.probe-bar.error').attributes('aria-label')).toContain('无法判定 / 错误')
      await wrapper.get('.probe-bar.error').trigger('click')
      expect(wrapper.emitted('open')).toEqual([[records[2]]])
      const unscorable: IntelligenceRecord = { ...records[2], id: 4, checked_at: new Date(now).toISOString(), unscorable: true }
      await wrapper.setProps({ records: [...records, unscorable] })
      const bar = wrapper.get('[data-record-id="4"]')
      expect(getComputedStyle(bar.element).backgroundColor).toBe(gray)
      expect(getComputedStyle(wrapper.get('.probe-dot').element).backgroundColor).toBe(gray)
      expect(wrapper.get('.probe-dot').element.parentElement?.textContent?.trim()).toBe('无法判定')
      expect(bar.attributes('aria-label')).toContain(' · 无法判定 · ')
      expect(bar.attributes('title')).not.toMatch(/降智|错误|指纹不一致/)
      expect(wrapper.get('[data-record-id="2"]').attributes('title')).toContain('指纹不一致')
      expect(wrapper.get('[data-record-id="3"]').attributes('title')).toContain('无法判定 / 错误')
    } finally {
      wrapper.unmount()
      host.remove()
      style.remove()
    }
  })

  it('keeps missing history empty instead of inventing no-result records', () => {
    const wrapper = mount(IntelligenceTimelineRow, { props: { ...props, records: [] } })
    expect(wrapper.text()).toContain('绿：检测通过 · 黄：异常触发自动切号 · 灰：无法判定')
    expect(wrapper.text()).toContain('暂无检测')
    expect(wrapper.findAll('.probe-slot')).toHaveLength(60)
    expect(wrapper.findAll('.probe-bar')).toHaveLength(0)
    wrapper.unmount()
  })
})
