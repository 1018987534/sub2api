import { flushPromises, mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import IntelligenceSchedulePanel from '../IntelligenceSchedulePanel.vue'
import { getIntelligenceSchedule, type IntelligenceConfig, type IntelligenceSchedule } from '@/api/intelligence'
import { intelligenceSelection } from '../intelligenceDiagnostics'
vi.mock('@/api/intelligence', () => ({ getIntelligenceSchedule: vi.fn() }))
const api = vi.mocked(getIntelligenceSchedule)
const groups = [{ id: 1, name: '第一组' }, { id: 2, name: '第二组' }]
const config = { group_id: 1, model: 'A', protocol: 'responses', version: 1 } as IntelligenceConfig
const configs = [config, { ...config, model: 'B', probe_id: 9 }, { ...config, group_id: 2 }]
const snapshot: IntelligenceSchedule = {
  model: 'A', protocol: 'responses', server_time: '2026-12-25T10:00:00Z', enabled: false,
  interval_minutes: 10, coverage_minutes: 40, items: [],
}
beforeEach(() => api.mockReset())
describe('intelligence rotation preview', () => {
  it('rejects late model responses, handles failures, refreshes the selected group and aborts on leave', async () => {
    let resolve!: (value: IntelligenceSchedule) => void
    api.mockResolvedValueOnce(snapshot).mockImplementationOnce(() => new Promise(r => { resolve = r }))
      .mockRejectedValueOnce(new Error('private data')).mockResolvedValueOnce(snapshot)
    const w = mount(IntelligenceSchedulePanel, { props: { groups, configs } })
    await flushPromises()
    expect(w.text()).toContain('自动检测未启用')
    expect(w.text()).toContain('暂无符合检测条件的账号')
    await w.get('[aria-label="调度模型"]').setValue(9); await flushPromises()
    expect(api).toHaveBeenLastCalledWith(1, 9, expect.any(AbortSignal))
    await w.get('[aria-label="调度分组"]').setValue(2); await flushPromises()
    expect(api.mock.calls[1][2]?.aborted).toBe(true)
    expect(api).toHaveBeenLastCalledWith(2, 0, expect.any(AbortSignal))
    resolve({ ...snapshot, model: 'B', items: [{ account_name: 'stale', source: 'scheduler', last_checked_at: null }] })
    await flushPromises()
    expect(w.text()).not.toContain('stale')
    expect(w.text()).not.toContain('private data')
    expect(w.get('[role="alert"]').text()).toContain('无法读取')
    await w.get('button').trigger('click'); await flushPromises()
    expect(w.find('[role="alert"]').exists()).toBe(false)
    expect(api).toHaveBeenCalledTimes(4)
    w.unmount()
    expect(api.mock.calls[3][2]?.aborted).toBe(true)
  })
  it('never queries a draft and explains both new and older evidence', async () => {
    const w = mount(IntelligenceSchedulePanel, { props: { groups, configs: [{ ...config, version: 0 }] } })
    await flushPromises()
    expect(w.text()).toContain('暂无已保存')
    expect(api).not.toHaveBeenCalled()
    w.unmount()
    expect(intelligenceSelection({ source: 'traffic', sessions: 3, successes: 9 })).toBe('普通用户请求 · 3 个会话 · 9 次成功')
    const label = intelligenceSelection({ source: 'traffic', audience: 'traffic', reason: 'popular', skipped: 1, rotation_position: 2, rotation_size: 3, active_users: 4 })
    expect(label).toContain('热门加测')
    expect(label).toContain('优先级 2/3')
    expect(label).toContain('前方 1 个账号未获准入')
    expect(label).toContain('4 人')
  })
})
