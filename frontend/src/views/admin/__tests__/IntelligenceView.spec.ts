import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import IntelligenceView from '../IntelligenceView.vue'
import { addIntelligenceModel, deleteIntelligenceModel, getIntelligenceConfigs, getIntelligenceHistory, getIntelligenceRecoveryHistory, getIntelligenceSchedule, getIntelligenceKeyOptions, saveIntelligenceConfig, saveIntelligencePauseThreshold, saveIntelligenceDetectorMode, runIntelligenceCheck, type IntelligenceConfig, type IntelligenceRecord } from '@/api/intelligence'
import { getAll } from '@/api/admin/groups'
import type { AdminGroup } from '@/types'

vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('vue-router', () => ({ onBeforeRouteLeave: vi.fn() }))
vi.mock('@/api/admin/groups', () => ({ getAll: vi.fn() }))
vi.mock('@/api/intelligence', () => ({
  addIntelligenceModel: vi.fn(), deleteIntelligenceModel: vi.fn(), getIntelligenceConfigs: vi.fn(), getIntelligenceHistory: vi.fn(), getIntelligenceRecoveryHistory: vi.fn(), getIntelligenceSchedule: vi.fn(), getIntelligenceKeyOptions: vi.fn(), saveIntelligenceConfig: vi.fn(), saveIntelligencePauseThreshold: vi.fn(), saveIntelligenceDetectorMode: vi.fn(), runIntelligenceCheck: vi.fn()
}))
const config: IntelligenceConfig = {
  group_id: 1, version: 2, enabled: false, interval_minutes: 10, timeout_seconds: 30,
  model: 'actual-model', reasoning_effort: 'low', protocol: 'responses', prompt: '',
  api_key_id: 12, detector: 'dubias-v1', expected: [], match_mode: 'exact', updated_by: 9
}
const mountView = () => mount(IntelligenceView, { global: { stubs: { BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /></div>' } } } })
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(getAll).mockResolvedValue([
    { id: 1, name: '不降智 Group One', platform: 'openai', status: 'active' },
    { id: 2, name: '不降智 Group Two', platform: 'openai', status: 'active' }
  ] as AdminGroup[])
  vi.mocked(getIntelligenceConfigs).mockResolvedValue({
    items: [{ ...config, expected: [...config.expected] }],
    defaults: { ...config, group_id: 0, version: 0, api_key_id: 0 },
    pause_threshold: 1,
    max_pause_threshold: 100,
  })
  vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [], has_more: false })
  vi.mocked(getIntelligenceRecoveryHistory).mockResolvedValue({ items: [], queue: [], has_more: false, server_time: '2026-10-08T01:00:00Z' })
  vi.mocked(getIntelligenceKeyOptions).mockResolvedValue({ items: [
    { id: 12, name: 'Admin probe', group_id: 1, available: true, quota_remaining: -1, expires_at: null },
    { id: 13, name: 'Admin backup', group_id: 1, available: true, quota_remaining: 5, expires_at: '2027-01-01T00:00:00Z' },
    { id: 14, name: 'Expired probe', group_id: 1, available: false, unavailable_reason: 'Key 已过期', quota_remaining: 5, expires_at: '2020-01-01T00:00:00Z' }
  ], page: 1, has_more: false })
})
describe('intelligence admin', () => {
  it.each([
    ['low_confidence', '置信度不足：最高概率 83.2%（要求 ≥90.0%）', '领先第二名 68.0 个百分点'],
    ['insufficient_evidence', '有效样本不足：仅 2/3 份通过解析', '已检测，解析到 18 个有效数字，最低要求 176 个。本题未达到评分要求。'],
    ['sample_failed', '第 2 次采样失败，调用返回 HTTP 429', '调用返回 HTTP 429'],
  ])('explains %s using stored evidence in history and detail', async (reason, summary, detailText) => {
    const record: IntelligenceRecord = {
      id: 321, group_id: 1, status: 'error', error: reason, duration_ms: 1000, checked_at: '2026-12-21T01:46:18Z',
      answer: '{"detector":"dubias-v1","reason":"' + reason + '"}',
      fingerprint: {
        detector: 'dubias-v1', sdk_revision: 'fixture', data_sha256: 'fixture', built_at: 'fixture', expected_model: 'gpt-6.3-astra', reason,
        threshold: 0.9, minimum_margin: 0.2,
        samples: [1, 2, 3].slice(0, reason === 'sample_failed' ? 2 : 3).map(index => ({
          prompt: 'sample ' + index, answer: index === 2 ? '' : '1,2,3', expected_count: 319, account_id: 77,
          ...(reason === 'insufficient_evidence' && index === 2 ? { answer: '7, '.repeat(18) + 'abc', observed_numbers: 18 } : {}),
          ...(reason === 'sample_failed' && index === 2 ? { error_code: 'http_error', http_status: 429, request_id: 'fixture-request', retries: [{ http_status: 503, delay_ms: 2200, request_id: 'fixture-attempt' }] } : {}),
        })),
        ...(reason !== 'sample_failed' ? { analysis: {
          probability: reason === 'low_confidence' ? 0.831650421 : null, used_outputs: reason === 'low_confidence' ? 3 : 2,
          results: [{ model: 'gpt-6.3-astra', display_name: 'gpt-6.3-astra', probability: 0.831650421 }, { model: 'gpt-6.2-astra', display_name: 'gpt-6.2-astra', probability: 0.151822255 }],
          diagnostics: [{ index: 1, accepted: false, parsed_numbers: 0, minimum_numbers: 176 }],
        } } : {}),
      },
    }
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [record], has_more: false })
    const wrapper = mountView(); await flushPromises()
    try {
      expect(wrapper.get('.history-row').text()).toContain(summary)
      expect(wrapper.get('.history-row').text()).not.toContain(reason)
      await wrapper.get('.history-row').trigger('click')
      expect(wrapper.findAll('h3').map(heading => heading.text())).toContain('无法判定原因')
      expect(wrapper.findAll('h3').map(heading => heading.text())).not.toContain('模型答案（原文）')
      expect(wrapper.text()).toContain(detailText)
      if (reason === 'low_confidence') {
        const rows = wrapper.get('table[aria-label="模型预测概率"]').findAll('tbody tr')
        expect(rows.map(row => [row.get('th').text(), row.get('td').text()])).toEqual([
          ['gpt-6.3-astra', '83.2%'], ['gpt-6.2-astra', '15.2%'],
        ])
      }
      if (reason === 'sample_failed') {
        expect(wrapper.text()).toContain('已在同一账号重试 1 次')
        expect(wrapper.text()).toContain('第 1 次请求返回 HTTP 503，等待 2.2 秒后重试')
        expect(wrapper.text()).toContain('请求号 fixture-attempt')
        expect(wrapper.text()).toContain('末次请求号 fixture-request')
      }
      const raw = wrapper.findAll('details').find(element => element.get('summary').text() === '原始检测数据')!
      expect(raw.attributes('open')).toBeUndefined()
      expect(raw.get('pre').text()).toBe(record.answer)
    } finally { wrapper.unmount() }
  })
  it.each([
    ['unscorable_answers', '回答未达到评分要求'],
    ['unscorable_sequence', '数字序列不符合指纹评分条件'],
    ['fingerprint_mismatch', '指纹类别不一致'],
  ])('distinguishes the degradation reason %s in history and details', async (reason, summary) => {
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [{
      id: 321, group_id: 1, status: 'degraded', duration_ms: 1000, checked_at: '2026-12-21T01:46:18Z', config,
      fingerprint: {
        detector: 'dubias-v1', sdk_revision: 'fixture', data_sha256: 'fixture', built_at: 'fixture', expected_model: config.model, reason,
        samples: [1, 2, 3].map(i => ({ prompt: 'sample ' + i, answer: 'answer', expected_count: 300 })),
      },
    }], has_more: false })
    const wrapper = mountView(); await flushPromises()
    try {
      const row = wrapper.get('.history-row')
      expect(row.get('.status-badge').text()).toBe('降智')
      expect(row.text()).toContain(summary)
      await row.trigger('click')
      expect(wrapper.text().split(summary)).toHaveLength(3)
      expect(wrapper.text()).not.toContain('无法判定原因')
    } finally { wrapper.unmount() }
  })
  it('distinguishes stream failures from HTTP statuses and preserves retry details', async () => {
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [{
      id: 401, group_id: 1, status: 'degraded', error: 'sample_failed', duration_ms: 14779, checked_at: '2026-12-25T05:14:11Z', config,
      fingerprint: { detector: 'dubias-v1', sdk_revision: 'fixture', data_sha256: 'fixture', built_at: 'fixture', expected_model: config.model, reason: 'sample_failed',
        samples: [{ prompt: 'fixture', answer: '', expected_count: 330, error_code: 'stream_invalid_request', retries: [
          { error_code: 'stream_temporary', delay_ms: 1100 }, { error_code: 'stream_interrupted', delay_ms: 2100 },
          { error_code: 'stream_limited', limit_reason: 'concurrency', delay_ms: 12500 },
        ] }] },
    }], has_more: false })
    const wrapper = mountView(); await flushPromises()
    try {
      const row = wrapper.get('.history-row')
      expect(row.text()).toContain('流式请求参数无效，已在同一账号重试 3 次')
      expect(row.text()).toContain('按降智计数')
      await row.trigger('click')
      expect(wrapper.text()).toContain('流式响应遇到临时服务异常，等待 1.1 秒')
      expect(wrapper.text()).toContain('回答未完成，连接已中断，等待 2.1 秒')
      expect(wrapper.text()).toContain('流式响应被限流（并发受限），等待 12.5 秒')
      expect(wrapper.text()).not.toContain('HTTP 502')
    } finally { wrapper.unmount() }
  })
  it('explains why retrying stopped and labels local network traces separately', async () => {
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [{
      id: 410, group_id: 1, status: 'degraded', error: 'sample_failed', duration_ms: 118078, checked_at: '2026-12-25T06:33:06Z', config,
      fingerprint: { detector: 'dubias-v1', sdk_revision: 'fixture', data_sha256: 'fixture', built_at: 'fixture', expected_model: config.model, reason: 'sample_failed',
        samples: [{ prompt: 'fixture', answer: '', expected_count: 324, error_code: 'network_error', stop_reason: 'account_changed',
          request_id: 'probe:final', retries: [{ error_code: 'network_error', delay_ms: 2200, request_id: 'probe:local' }] }] },
    }], has_more: false })
    const wrapper = mountView(); await flushPromises()
    try {
      const row = wrapper.get('.history-row')
      expect(row.text()).toContain('网络连接失败，已在同一账号重试 1 次。账号已不符合本轮检测条件')
      await row.trigger('click')
      expect(wrapper.text()).toContain('临时网络故障，未收到有效响应，等待 2.2 秒')
      expect(wrapper.text()).toContain('本地追踪号 probe:local')
      expect(wrapper.text()).toContain('本地追踪号 probe:final')
      expect(wrapper.text()).not.toContain('HTTP 502')
    } finally { wrapper.unmount() }
  })
  it('shows the actual failure, selection and protection action without claiming a fingerprint mismatch', async () => {
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [{
      id: 400, group_id: 1, status: 'degraded', error: 'sample_failed', paused: true, account_id: 77, duration_ms: 55000, checked_at: '2026-12-24T05:36:56Z', config,
      fingerprint: { detector: 'dubias-v1', sdk_revision: 'fixture', data_sha256: 'fixture', built_at: 'fixture', expected_model: config.model, reason: 'sample_failed',
        selection: { source: 'admin_traffic', sessions: 4, successes: 161 },
        samples: [{ prompt: 'fixture', answer: '', expected_count: 300, http_status: 429, error_code: 'http_error', limit_reason: 'pending_requests',
          retries: [{ http_status: 429, delay_ms: 12500, limit_reason: 'concurrency' }, { error_code: 'first_output_timeout', delay_ms: 1000 }, { error_code: 'partial_output_timeout', delay_ms: 1000 }] }] },
    }], has_more: false })
    const wrapper = mountView(); await flushPromises()
    try {
      const row = wrapper.get('.history-row')
      expect(row.get('.status-badge').text()).toBe('降智')
      expect(row.text()).toContain('HTTP 429（待处理请求过多）')
      expect(row.text()).toContain('未取得完整指纹，按降智计数，已转备用')
      expect(row.text()).not.toContain('指纹不一致')
      await row.trigger('click')
      expect(wrapper.text()).toContain('管理员实际请求 · 4 个会话 · 161 次成功')
      expect(wrapper.text()).toContain('HTTP 429（并发受限），等待 12.5 秒')
      expect(wrapper.text()).toContain('第 2 次请求等待 180 秒仍未收到输出')
      expect(wrapper.text()).toContain('第 3 次请求正文中断 240 秒仍未完成')
      expect(wrapper.text()).not.toContain('HTTP undefined')
    } finally { wrapper.unmount() }
  })
  it('labels old failed samples without inventing a specific HTTP failure', async () => {
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [{
      id: 321, group_id: 1, status: 'error', error: 'sample_failed', duration_ms: 1000, checked_at: '2026-12-21T01:46:18Z',
      fingerprint: { detector: 'dubias-v1', sdk_revision: 'fixture', data_sha256: 'fixture', built_at: 'fixture', expected_model: 'gpt-6.3-astra', reason: 'sample_failed', samples: [{ prompt: 'fixture', answer: '', expected_count: 300 }] },
    }], has_more: false })
    const wrapper = mountView(); await flushPromises()
    try {
      expect(wrapper.get('.history-row').text()).toContain('历史记录未保存具体调用错误')
      expect(wrapper.get('.history-row').text()).not.toContain('HTTP')
    } finally { wrapper.unmount() }
  })
  it('explains fixed-account standby and independent recovery, and shows sample ownership', async () => {
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [{
      id: 321, group_id: 1, account_id: 45321, account_name: 'sample-primary', paused: true, status: 'degraded', duration_ms: 3000,
      checked_at: '2026-12-20T16:00:00Z', config, fingerprint: {
        detector: 'dubias-v1', sdk_revision: 'fixture', data_sha256: 'fixture', built_at: 'fixture', expected_model: config.model, reason: 'fingerprint_mismatch',
        samples: [1, 2, 3].map(i => ({ prompt: 'sample ' + i, answer: 'answer', expected_count: 300, account_id: 45321, account_name: 'sample-primary' }))
      }
    }], has_more: false })
    const wrapper = mountView(); await flushPromises()
    expect(wrapper.text()).toContain('每轮只选一个账号并固定检测')
    expect(wrapper.text()).toContain('不拼接其他账号的回答')
    expect(wrapper.text()).toContain('整轮最多额外重试 10 次')
    expect(wrapper.text()).not.toContain('每次采样不自动重试')
    expect(wrapper.text()).not.toContain('不会据此自动转备用')
    expect(wrapper.text()).toContain('按原保护规则计数')
    expect(wrapper.get('.history-row').text()).toContain('账号 sample-primary')
    expect(wrapper.get('.history-row').text()).toContain('检测档位 low')
    expect(wrapper.get('.history-row').text()).toContain('记录 #321')
    await wrapper.get('.history-row').trigger('click')
    expect(wrapper.text()).toContain('固定被测账号 sample-primary · 已转备用')
    expect(wrapper.findAll('details summary').filter(e => e.text().includes('账号 sample-primary'))).toHaveLength(3)
    expect(wrapper.text()).not.toContain('45321')
    wrapper.unmount()
  })
  it('uses each historical sample’s own name and never renders account numbers in expanded evidence', async () => {
    const samples = [45321, 45322, 45323].map(account_id => ({
      account_id, prompt: 'sample', answer: '7, 8, 9', expected_count: 312, request_id: 'saved-request',
    }))
    const answer = JSON.stringify({ detector: 'dubias-v1', samples })
    const record: IntelligenceRecord = {
      id: 321, group_id: 1, checked_at: '2026-12-20T16:00:00Z', status: 'degraded', duration_ms: 3000, config, answer,
      fingerprint: {
        detector: 'dubias-v1', sdk_revision: 'fixture', data_sha256: 'fixture', built_at: 'fixture',
        expected_model: config.model, reason: 'unscorable_answers',
        samples: samples.map((sample, i) => ({ ...sample, account_name: ['first', 'second', '  '][i] })),
      },
    }
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [record], has_more: false })
    const wrapper = mountView(); await flushPromises()
    try {
      const row = wrapper.get('.history-row')
      expect(row.text()).toContain('未记录被测账号')
      await row.trigger('click')
      const entries = wrapper.findAll('details')
      expect(entries.slice(0, 3).map(e => e.get('summary span').text())).toEqual(['账号 first', '账号 second', '账号名称不可用'])
      const data = JSON.parse(entries[3].get('pre').text())
      expect(data.samples.map((v: {account_name: string}) => v.account_name)).toEqual(['first', 'second', '账号名称不可用'])
      expect(data.samples[1].request_id).toBe('saved-request')
      expect(data.samples[1].answer).toBe('7, 8, 9')
      expect(wrapper.text()).not.toMatch(/account_id|4532[123]/)
      expect(record.answer).toBe(answer)
    } finally { wrapper.unmount() }
  })
  it('loads and saves the global pause threshold independently of group configuration', async () => {
    let threshold = 1
    const configs = await getIntelligenceConfigs()
    vi.mocked(getIntelligenceConfigs).mockImplementation(async () => ({ ...configs, pause_threshold: threshold }))
    vi.mocked(saveIntelligencePauseThreshold).mockImplementation(async count => {
      threshold = count
      return { pause_threshold: count }
    })
    const wrapper = mountView(); await flushPromises()
    const input = wrapper.get<HTMLInputElement>('[data-testid="intelligence-pause-threshold"]')
    const form = wrapper.get('form[aria-labelledby="pause-threshold-heading"]')
    const save = form.get('button[type="submit"]')
    expect(input.element.value).toBe('1')
    expect(save.attributes('disabled')).toBeDefined()
    for (const invalid of ['', '0', '2.5', '101']) {
      await input.setValue(invalid)
      expect(save.attributes('disabled')).toBeDefined()
      await form.trigger('submit')
    }
    expect(saveIntelligencePauseThreshold).not.toHaveBeenCalled()

    await input.setValue('3')
    expect(save.attributes('disabled')).toBeUndefined()
    await form.trigger('submit'); await flushPromises()
    expect(saveIntelligencePauseThreshold).toHaveBeenCalledTimes(1)
    expect(saveIntelligencePauseThreshold).toHaveBeenCalledWith(3)
    expect(saveIntelligenceConfig).not.toHaveBeenCalled()
    expect(save.attributes('disabled')).toBeDefined()
    expect(wrapper.text()).toContain('备用门槛已保存为连续 3 次降智')
    wrapper.unmount()

    const reloaded = mountView(); await flushPromises()
    expect(reloaded.get<HTMLInputElement>('[data-testid="intelligence-pause-threshold"]').element.value).toBe('3')
    reloaded.unmount()
  })

  it('only lists active groups containing 不降智 and selects the first eligible group', async () => {
    vi.mocked(getAll).mockResolvedValue([
      { id: 111, name: '013不降智', platform: 'openai', status: 'inactive' },
      { id: 114, name: 'DeepSeek', platform: 'deepseek', status: 'active' },
      { id: 5, name: '不降智-稳定', platform: 'openai', status: 'active' },
      { id: 99, name: '018不降智(超高缓存)', platform: 'openai', status: 'inactive' },
      { id: 79, name: '不降智-VIP', platform: 'openai', status: 'active' }
    ] as AdminGroup[])
    const wrapper = mountView(); await flushPromises()
    expect(wrapper.findAll('.group-option').map(button => button.text())).toEqual(['不降智-稳定#5', '不降智-VIP#79'])
    expect(wrapper.get('[aria-pressed="true"]').text()).toContain('不降智-稳定')
    expect(wrapper.find('.group-sidebar').text()).not.toContain('013不降智')
    expect(wrapper.find('.group-sidebar').text()).not.toContain('018不降智')
    expect(getIntelligenceHistory).not.toHaveBeenCalled()
    expect(getIntelligenceKeyOptions).toHaveBeenCalledWith(5, 1, '', expect.any(AbortSignal))
    wrapper.unmount()
  })
  it('leaves configuration empty when no groups are eligible', async () => {
    vi.mocked(getAll).mockResolvedValue([
      { id: 111, name: '013不降智', platform: 'openai', status: 'inactive' },
      { id: 114, name: 'DeepSeek', platform: 'deepseek', status: 'active' }
    ] as AdminGroup[])
    const wrapper = mountView(); await flushPromises()
    expect(wrapper.findAll('.group-option')).toHaveLength(0)
    expect(wrapper.text()).toContain('暂无分组')
    expect(wrapper.find('.config-panel').exists()).toBe(false)
    expect(getIntelligenceHistory).not.toHaveBeenCalled()
    expect(getIntelligenceKeyOptions).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  it('previews the saved schedule without touching edits, credentials or probe admission', async () => {
    vi.mocked(getIntelligenceSchedule).mockResolvedValue({
      model: config.model, protocol: config.protocol, enabled: true, interval_minutes: 10, coverage_minutes: 40,
      server_time: '2026-12-25T10:00:00Z', items: [{ account_name: 'fixture-A', source: 'traffic', audience: 'traffic',
        active_users: 3, active_conversations: 7, recent_successful_requests: 12, successes: 33,
        rotation_position: 1, rotation_size: 1, activity_rank: 1, reason: 'deferred', last_checked_at: null }],
    })
    const wrapper = mountView(); await flushPromises()
    try {
      await wrapper.get('input[maxlength="128"]').setValue('unsaved')
      const tab = (name: string) => wrapper.findAll('[role="tab"]').find(t => t.text() === name)!
      await tab('检测调度').trigger('click'); await flushPromises()
      expect(getIntelligenceSchedule).toHaveBeenCalledWith(1, 0, expect.any(AbortSignal))
      const row = wrapper.get('table[aria-label="下轮检测优先级"] tbody tr')
      expect(row.get('th').text()).toContain('fixture-A')
      expect(row.findAll('td').map(c => c.text())).toEqual(['1', '1', '3', '7', '12 / 33', '暂无记录', '上轮未获准入，优先补测'])
      expect(runIntelligenceCheck).not.toHaveBeenCalled()
      expect(saveIntelligenceConfig).not.toHaveBeenCalled()
      await tab('分组检测').trigger('click')
      expect((wrapper.get('input[maxlength="128"]').element as HTMLInputElement).value).toBe('unsaved')
    } finally { wrapper.unmount() }
  })

  it('opens global recovery records independently of the selected group and preserves unsaved config', async () => {
    const wrapper = mountView(); await flushPromises()
    await wrapper.get('input[maxlength="128"]').setValue('unsaved-model')
    await wrapper.get('[role="tab"][aria-selected="false"]').trigger('click'); await flushPromises()
    expect(getIntelligenceRecoveryHistory).toHaveBeenCalledWith(0, expect.any(AbortSignal))
    expect(wrapper.get('[aria-label="恢复检测调度"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('整轮最多额外重试 10 次')
    expect(wrapper.text()).toContain('正文中断 240 秒且回答未完成，会重试原题')
    expect(wrapper.text()).toContain('按当前全局检测方式复测通过才恢复')
    await wrapper.findAll('[role="tab"]').find(b => b.text() === '分组检测')!.trigger('click')
    expect((wrapper.get('input[maxlength="128"]').element as HTMLInputElement).value).toBe('unsaved-model')
    wrapper.unmount()
  })
  it('saves the configured interval and answers', async () => {
    const wrapper = mountView(); await flushPromises()
    expect(wrapper.get('[data-testid="public-caption"]').text()).toBe('持续自动检测，发现异常立即切换账号，并将异常账号移出正常调度池。')
    expect(wrapper.get('[data-testid="public-model-label"]').text()).toBe('actual-model · low')
    expect(wrapper.findAll('textarea')).toHaveLength(0)
    expect(wrapper.text()).toContain('指纹检测')
    await wrapper.findAll('.config-panel input[type="number"]')[0].setValue(15)
    expect(wrapper.get('[data-testid="public-caption"]').text()).toBe('持续自动检测，发现异常立即切换账号，并将异常账号移出正常调度池。')
    vi.mocked(saveIntelligenceConfig).mockImplementation(async c => ({ ...c, version: 3 }))
    await wrapper.findAll('button').find(b => b.text() === '保存配置')!.trigger('click')
    await flushPromises()
    expect(saveIntelligenceConfig).toHaveBeenCalledWith(expect.objectContaining({ interval_minutes: 15, expected: [], detector: 'dubias-v1', version: 2, model: 'actual-model' }))
    expect(wrapper.text()).toContain('实际运行间隔为 15 分钟')
    wrapper.unmount()
  })
  it('previews the model and effort separately from the fixed public caption', async () => {
    const wrapper = mountView(); await flushPromises()
    expect(wrapper.findAll('.form-section')).toHaveLength(4)
    expect(wrapper.get('.group-option[aria-pressed="true"]').text()).toContain('Group One')
    await wrapper.get('input[maxlength="128"]').setValue('configured-model')
    const effort = wrapper.findAll('select').find(s => s.find('option[value="xhigh"]').exists())!
    await effort.setValue('high')
    expect(wrapper.get('[data-testid="public-caption"]').text()).toBe('持续自动检测，发现异常立即切换账号，并将异常账号移出正常调度池。')
    expect(wrapper.get('[data-testid="public-model-label"]').text()).toBe('configured-model · high')
    expect((wrapper.findAll('.config-panel input[type="number"]')[0].element as HTMLInputElement).value).toBe('10')
    expect(saveIntelligenceConfig).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it('creates, runs, edits and removes each selected model independently', async () => {
    vi.mocked(addIntelligenceModel).mockImplementation(async c => ({ ...c, version: 1, probe_id: 21 }))
    vi.mocked(saveIntelligenceConfig).mockImplementation(async c => ({ ...c, version: 2 }))
    vi.mocked(runIntelligenceCheck).mockResolvedValue({ started: true })
    vi.mocked(deleteIntelligenceModel).mockResolvedValue({ deleted: true })
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountView(); await flushPromises()
    const button = (text: string) => wrapper.findAll('button').find(b => b.text() === text)!
    const model = wrapper.get('input[maxlength="128"]')
    try {
      await button('添加检测模型').trigger('click')
      await model.setValue(config.model)
      expect(button('保存配置').attributes('disabled')).toBeDefined()
      await model.setValue('second-model')
      await button('保存配置').trigger('click'); await flushPromises()
      expect(addIntelligenceModel).toHaveBeenCalledWith(expect.objectContaining({ group_id: 1, enabled: false, version: 0, model: 'second-model' }))
      expect(wrapper.findAll('button.model-option')).toHaveLength(2)
      expect(getIntelligenceHistory).toHaveBeenLastCalledWith(1, 0, 21)
      await button('立即检测').trigger('click'); await flushPromises()
      expect(runIntelligenceCheck).toHaveBeenCalledWith(1, 21)
      await model.setValue('updated-second-model')
      await button('保存配置').trigger('click'); await flushPromises()
      expect(saveIntelligenceConfig).toHaveBeenCalledWith(expect.objectContaining({ probe_id: 21, version: 1, model: 'updated-second-model' }))
      await button('移除模型').trigger('click'); await flushPromises()
      expect(deleteIntelligenceModel).toHaveBeenCalledWith(1, 21, 2)
      expect(wrapper.findAll('button.model-option')).toHaveLength(1)
      expect((model.element as HTMLInputElement).value).toBe(config.model)
      expect(getIntelligenceHistory).toHaveBeenLastCalledWith(1, 0)
    } finally {
      confirm.mockRestore()
      wrapper.unmount()
    }
  })
  it('removes the original model and the last model, then creates a fresh model', async () => {
    const extra = { ...config, probe_id: 21, model: 'second-model' }
    const result = await getIntelligenceConfigs()
    vi.mocked(getIntelligenceConfigs).mockResolvedValue({ ...result, items: [config, extra] })
    vi.mocked(deleteIntelligenceModel).mockResolvedValue({ deleted: true })
    vi.mocked(addIntelligenceModel).mockImplementation(async c => ({ ...c, probe_id: 22, version: 1 }))
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountView(); await flushPromises()
    const button = (text: string) => wrapper.findAll('button').find(b => b.text() === text)!
    try {
      expect(wrapper.text()).not.toContain('主检测')
      await button('移除模型').trigger('click'); await flushPromises()
      expect(deleteIntelligenceModel).toHaveBeenLastCalledWith(1, 0, 2)
      expect(wrapper.findAll('button.model-option').map(b => b.text())).toEqual(['second-model'])
      expect(wrapper.get<HTMLInputElement>('input[maxlength="128"]').element.value).toBe('second-model')
      await button('添加检测模型').trigger('click')
      await wrapper.get('input[maxlength="128"]').setValue('third-model')
      await button('保存配置').trigger('click'); await flushPromises()
      expect(addIntelligenceModel).toHaveBeenLastCalledWith(expect.objectContaining({ probe_id: undefined, version: 0, model: 'third-model' }))
      await button('移除模型').trigger('click'); await flushPromises()
      await button('移除模型').trigger('click'); await flushPromises()
      expect(deleteIntelligenceModel).toHaveBeenLastCalledWith(1, 21, 2)
      expect(wrapper.findAll('button.model-option')).toHaveLength(0)
      expect(wrapper.find('.history-panel').exists()).toBe(false)
      expect(button('添加检测模型').attributes('disabled')).toBeUndefined()
      await button('添加检测模型').trigger('click')
      await wrapper.get('input[maxlength="128"]').setValue('fresh-model')
      await button('保存配置').trigger('click'); await flushPromises()
      expect(wrapper.findAll('button.model-option').map(b => b.text())).toEqual(['fresh-model'])
      expect(addIntelligenceModel).toHaveBeenCalledTimes(2)
    } finally { confirm.mockRestore(); wrapper.unmount() }
  })
  it('keeps a model selected when its deletion conflicts with an active check', async () => {
    vi.mocked(deleteIntelligenceModel).mockRejectedValue({ response: { data: { message: '检测正在运行或配置已变更' } } })
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = mountView(); await flushPromises()
    try {
      await wrapper.findAll('button').find(b => b.text() === '移除模型')!.trigger('click'); await flushPromises()
      expect(wrapper.text()).toContain('检测正在运行或配置已变更')
      expect(wrapper.findAll('button.model-option')).toHaveLength(1)
      expect(wrapper.get<HTMLInputElement>('input[maxlength="128"]').element.value).toBe(config.model)
    } finally { confirm.mockRestore(); wrapper.unmount() }
  })
  it('shows the actual check error in history and separates it from the model answer', async () => {
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [{
      id: 97839, group_id: 1, checked_at: '2026-12-10T05:58:33Z',
      duration_ms: 191, status: 'error', error: '检测 HTTP 502'
    }], has_more: false })
    const wrapper = mountView(); await flushPromises()
    try {
      const row = wrapper.get('.history-row')
      expect(row.text()).toContain('检测 HTTP 502')
      expect(row.text()).toContain('未记录被测账号')
      expect(row.text()).not.toContain('账号未归属')
      await row.trigger('click')
      expect(wrapper.findAll('h3').map(heading => heading.text())).toContain('检测错误')
      expect(wrapper.findAll('h3').map(heading => heading.text())).not.toContain('模型答案（原文）')
      expect(wrapper.get('pre').text()).toBe('检测 HTTP 502')
    } finally { wrapper.unmount() }
  })
  it('preserves answers and account attribution independently from error details', async () => {
    vi.mocked(getIntelligenceHistory).mockResolvedValue({ items: [
      { id: 1, group_id: 1, checked_at: '2026-12-10T05:58:33Z', duration_ms: 100, status: 'normal', answer: '21' },
      { id: 2, group_id: 1, checked_at: '2026-12-10T05:48:33Z', duration_ms: 200, status: 'error', account_id: 42, error: '检测响应不完整、为空或格式无效', answer: 'partial answer' }
    ], has_more: false })
    const wrapper = mountView(); await flushPromises()
    try {
      const rows = wrapper.findAll('.history-row')
      expect(rows[0].text()).toContain('未记录被测账号')
      await rows[0].trigger('click')
      expect(wrapper.get('pre').text()).toBe('21')
      expect(wrapper.findAll('h3').map(heading => heading.text())).not.toContain('检测错误')
      expect(rows[1].text()).toContain('账号名称不可用')
      await rows[1].trigger('click')
      expect(wrapper.findAll('pre').map(pre => pre.text())).toEqual(['检测响应不完整、为空或格式无效', 'partial answer'])
      expect(wrapper.text()).not.toContain('#42')
    } finally { wrapper.unmount() }
  })
  it('reports manual enqueue failure and does not synthesize a successful result', async () => {
    const wrapper = mountView(); await flushPromises()
    vi.mocked(runIntelligenceCheck).mockRejectedValue({ response: { data: { message: '检测正在运行' } } })
    await wrapper.findAll('button').find(b => b.text() === '立即检测')!.trigger('click'); await flushPromises()
    expect(runIntelligenceCheck).toHaveBeenCalledWith(1)
    expect(wrapper.text()).toContain('检测正在运行')
    expect(wrapper.text()).toContain('暂无已检测记录')
    wrapper.unmount()
  })
  it('ignores a late history response from a previously selected group', async () => {
    let resolveOld!: (result: Awaited<ReturnType<typeof getIntelligenceHistory>>) => void
    vi.mocked(getIntelligenceHistory).mockImplementationOnce(() => new Promise(resolve => { resolveOld = resolve }))
    const wrapper = mountView(); await flushPromises()
    await wrapper.findAll('button').find(b => b.text().includes('Group Two'))!.trigger('click')
    await flushPromises()
    resolveOld({ items: [{ id: 99, group_id: 1, checked_at: '2026-09-25T12:00:00Z', duration_ms: 100, status: 'normal', answer: 'old group secret' }], has_more: false })
    await flushPromises()
    expect(wrapper.text()).not.toContain('#99')
    expect(wrapper.find('.history-panel').exists()).toBe(false)
    wrapper.unmount()
  })
  it('shows conflicts without overwriting the unsaved draft', async () => {
    const wrapper = mountView(); await flushPromises()
    await wrapper.get('input[maxlength="128"]').setValue('unsaved-model')
    vi.mocked(saveIntelligenceConfig).mockRejectedValue({ response: { data: { message: 'configuration changed' } } })
    await wrapper.findAll('button').find(b => b.text() === '保存配置')!.trigger('click'); await flushPromises()
    expect(wrapper.text()).toContain('configuration changed')
    expect((wrapper.get('input[maxlength="128"]').element as HTMLInputElement).value).toBe('unsaved-model')
    wrapper.unmount()
  })
  it('selects an owned group key and saves its numeric ID without credentials', async () => {
    const wrapper = mountView(); await flushPromises()
    expect(getIntelligenceKeyOptions).toHaveBeenCalledWith(1, 1, '', expect.any(AbortSignal))
    const picker = wrapper.get('[data-testid="intelligence-key-picker"]')
    expect(picker.element.tagName).toBe('SELECT')
    expect(wrapper.findAll('.config-panel input[type="number"]')).toHaveLength(2)
    expect(picker.text()).toContain('Admin probe · #12 · 不限额 · 不过期')
    expect(picker.find('option[value="14"]').attributes('disabled')).toBeDefined()
    expect(picker.text()).toContain('Key 已过期')
    await picker.setValue('13')
    vi.mocked(saveIntelligenceConfig).mockImplementation(async c => ({ ...c, version: 3 }))
    await wrapper.findAll('button').find(b => b.text() === '保存配置')!.trigger('click')
    await flushPromises()
    expect(saveIntelligenceConfig).toHaveBeenCalledWith(expect.objectContaining({ api_key_id: 13, group_id: 1 }))
    expect(saveIntelligenceConfig).toHaveBeenCalledTimes(1)
    expect(vi.mocked(saveIntelligenceConfig).mock.calls[0][0]).not.toHaveProperty('key')
    expect(wrapper.text()).toContain('配置已保存')
    wrapper.unmount()
  })
  it('blocks automatic enablement without a key and explains the empty list', async () => {
    vi.mocked(getIntelligenceKeyOptions).mockResolvedValue({ items: [], page: 1, has_more: false })
    const wrapper = mountView(); await flushPromises()
    expect(wrapper.text()).toContain('未找到绑定本分组的 API Key')
    await wrapper.get('[data-testid="intelligence-key-picker"]').setValue('0')
    await wrapper.get('input[type="checkbox"]').setValue(true)
    expect(wrapper.findAll('button').find(b => b.text() === '保存配置')!.attributes('disabled')).toBeDefined()
    expect(saveIntelligenceConfig).not.toHaveBeenCalled()
    wrapper.unmount()
  })
  it('disables a saved unavailable key rather than silently replacing it', async () => {
    vi.mocked(getIntelligenceKeyOptions).mockResolvedValue({ items: [
      { id: 12, name: 'Quota exhausted', group_id: 1, available: false, quota_remaining: 0, expires_at: null, unavailable_reason: 'Key 额度已用完' }
    ], page: 1, has_more: false })
    const wrapper = mountView(); await flushPromises()
    expect((wrapper.get('[data-testid="intelligence-key-picker"]').element as HTMLSelectElement).value).toBe('12')
    expect(wrapper.findAll('button').find(b => b.text() === '立即检测')!.attributes('disabled')).toBeDefined()
    await wrapper.get('input[maxlength="128"]').setValue('updated-model')
    expect(wrapper.findAll('button').find(b => b.text() === '保存配置')!.attributes('disabled')).toBeDefined()
    wrapper.unmount()
  })
  it('preserves the saved ID and blocks actions on a key loading failure until retry', async () => {
    vi.mocked(getIntelligenceKeyOptions).mockRejectedValueOnce(new Error('Key endpoint unavailable'))
    const wrapper = mountView(); await flushPromises()
    expect(wrapper.text()).toContain('Key endpoint unavailable')
    expect(wrapper.text()).toContain('已保存 Key #12')
    expect(wrapper.findAll('button').find(b => b.text() === '立即检测')!.attributes('disabled')).toBeDefined()
    await wrapper.findAll('button').find(b => b.text() === '刷新 Key')!.trigger('click'); await flushPromises()
    expect(wrapper.text()).not.toContain('Key endpoint unavailable')
    expect((wrapper.get('[data-testid="intelligence-key-picker"]').element as HTMLSelectElement).value).toBe('12')
    expect(wrapper.findAll('button').find(b => b.text() === '立即检测')!.attributes('disabled')).toBeUndefined()
    wrapper.unmount()
  })
  it('aborts and ignores a late key response after switching groups', async () => {
    let resolveOld!: (result: Awaited<ReturnType<typeof getIntelligenceKeyOptions>>) => void
    vi.mocked(getIntelligenceKeyOptions).mockImplementationOnce(() => new Promise(resolve => { resolveOld = resolve }))
    const wrapper = mountView(); await flushPromises()
    const signal = vi.mocked(getIntelligenceKeyOptions).mock.calls[0][3]!
    expect(wrapper.get('[data-testid="intelligence-key-picker"]').attributes('disabled')).toBeDefined()
    await wrapper.findAll('button').find(b => b.text().includes('Group Two'))!.trigger('click'); await flushPromises()
    expect(signal.aborted).toBe(true)
    resolveOld({ items: [{ id: 77, name: 'Stale key', group_id: 1, available: true, quota_remaining: -1, expires_at: null }], page: 1, has_more: false })
    await flushPromises()
    expect(wrapper.text()).not.toContain('Stale key')
    expect(wrapper.text()).not.toContain('Admin probe')
    expect((wrapper.get('[data-testid="intelligence-key-picker"]').element as HTMLSelectElement).value).toBe('0')
    wrapper.unmount()
  })
  it('searches and pages keys without clearing the saved selection', async () => {
    const wrapper = mountView(); await flushPromises()
    vi.mocked(getIntelligenceKeyOptions).mockResolvedValueOnce({ items: [
      { id: 20, name: 'Search result', group_id: 1, available: true, quota_remaining: -1, expires_at: null }
    ], page: 1, has_more: true })
    await wrapper.get('[aria-label="搜索管理员 API Key"]').setValue('  search  ')
    await wrapper.get('[aria-label="搜索管理员 API Key"]').trigger('keydown', { key: 'Enter' }); await flushPromises()
    expect(getIntelligenceKeyOptions).toHaveBeenLastCalledWith(1, 1, 'search', expect.any(AbortSignal))
    expect((wrapper.get('[data-testid="intelligence-key-picker"]').element as HTMLSelectElement).value).toBe('12')
    vi.mocked(getIntelligenceKeyOptions).mockResolvedValueOnce({ items: [
      { id: 20, name: 'Search result', group_id: 1, available: true, quota_remaining: -1, expires_at: null },
      { id: 21, name: 'Next page', group_id: 1, available: true, quota_remaining: -1, expires_at: null }
    ], page: 2, has_more: false })
    await wrapper.get('[aria-label="搜索管理员 API Key"]').setValue('unsubmitted')
    await wrapper.findAll('button').find(b => b.text() === '更多')!.trigger('click'); await flushPromises()
    expect(getIntelligenceKeyOptions).toHaveBeenLastCalledWith(1, 2, 'search', expect.any(AbortSignal))
    expect(wrapper.findAll('option[value="20"]')).toHaveLength(1)
    expect(wrapper.text()).toContain('Next page')
    expect(wrapper.text()).toContain('已保存 Key #12')
    wrapper.unmount()
  })
})

it('switches the global mode in both directions and keeps every model setting', async () => {
 let detector: 'dubias-v1' | 'candy-v1' = 'dubias-v1', version = 0
 vi.mocked(getIntelligenceConfigs).mockImplementation(async () => ({
  items: [{ ...config, detector, detector_version: version || undefined }],
  defaults: { ...config, detector, detector_version: version || undefined, group_id: 0, version: 0 },
  detector_mode: { detector, version }, pause_threshold: 1, max_pause_threshold: 100,
 }))
 vi.mocked(saveIntelligenceDetectorMode).mockImplementation(async mode => {
  expect(mode.version).toBe(version); detector = mode.detector; version++; return { detector, version }
 })
 const wrapper = mountView(); await flushPromises()
 const form = wrapper.get('form[aria-label="全局检测模式"]')
 await form.get('input[value="candy-v1"]').setValue(true)
 await form.trigger('submit'); await flushPromises()
 expect(saveIntelligenceDetectorMode).toHaveBeenLastCalledWith({ detector: 'candy-v1', version: 0 })
 expect(wrapper.get('[data-testid="public-caption"]').text()).toBe('持续自动检测，发现异常立即切换账号，并将异常账号移出正常调度池。')
 expect(wrapper.text()).toContain('答错立即记为未通过，不重抽、不重试答案')
 expect((wrapper.get('input[maxlength="128"]').element as HTMLInputElement).value).toBe(config.model)
 expect((wrapper.get('[data-testid="intelligence-key-picker"]').element as HTMLSelectElement).value).toBe('12')
 await form.get('input[value="dubias-v1"]').setValue(true)
 await form.trigger('submit'); await flushPromises()
 expect(saveIntelligenceDetectorMode).toHaveBeenLastCalledWith({ detector: 'dubias-v1', version: 1 })
 expect(wrapper.get('[data-testid="public-caption"]').text()).toBe('持续自动检测，发现异常立即切换账号，并将异常账号移出正常调度池。')
 expect(wrapper.text()).toContain('单样本无校准置信概率')
 wrapper.unmount()
})
