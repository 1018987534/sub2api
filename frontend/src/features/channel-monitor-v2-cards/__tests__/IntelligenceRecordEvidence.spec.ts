import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import IntelligenceRecordEvidence from '../IntelligenceRecordEvidence.vue'
import type { IntelligenceRecordDetail, PublicFingerprintDetail } from '@/api/intelligence'

const fingerprint: PublicFingerprintDetail = {
  message: '与配置型号的参考指纹类别一致。',
  reference_version: '2026-12-18T17:45:14.81Z',
  probability: .999, second_probability: .0005, threshold: .9, minimum_margin: .2, used_outputs: 3,
  samples: [
    { expected_count: 315, parsed_numbers: 315, minimum_numbers: 174, accepted: true, answer: '355, 1, 23, 23', answer_state: 'numeric' },
    { expected_count: 316, parsed_numbers: 316, minimum_numbers: 174, accepted: true, answer: '17, 44, 8', answer_state: 'numeric' },
    { expected_count: 307, parsed_numbers: 307, minimum_numbers: 169, accepted: true, answer: '99, 2, 35', answer_state: 'numeric' },
  ]
}
const detail: IntelligenceRecordDetail = {
  id: 42, group_id: 103, status: 'normal', answer: 'summary', model: 'gpt-6.1-sol', reasoning_effort: 'low',
  checked_at: '2026-12-21T09:16:43Z', duration_ms: 96987, protocol: 'responses', fingerprint
}

describe('public fingerprint evidence', () => {
  it('pairs the first five saved candidates with their percentages even for an inconclusive verdict', () => {
    const candidates = [
      { display_name: 'gpt-6.2-astra', probability: .8714 },
      { display_name: 'gpt-6-astra/6.1-sol', probability: .1236 },
      { display_name: 'gpt-6.3-astra', probability: .0034 },
      { display_name: 'gpt-5.5', probability: .001 },
      { display_name: 'gpt-4o', probability: .0004 },
      { display_name: 'gpt-5.4', probability: .0002 },
    ]
    const wrapper = mount(IntelligenceRecordEvidence, { props: { detail: {
      ...detail, status: 'error', model: 'gpt-6.3-astra', fingerprint: {
        ...fingerprint, message: '概率或领先幅度未达到判定门槛。', candidates,
        probability: .8714, second_probability: .1236,
      },
    } } })
    const rows = wrapper.get('table[aria-label="模型预测概率"]').findAll('tbody tr')
    expect(rows.map(row => [row.get('th').text(), row.get('td').text()])).toEqual([
      ['gpt-6.2-astra', '87.1%'], ['gpt-6-astra/6.1-sol', '12.4%'], ['gpt-6.3-astra', '0.3%'],
      ['gpt-5.5', '0.1%'], ['gpt-4o', '0.0%'],
    ])
    expect(wrapper.text()).toContain('无法判定 / 错误')
    expect(wrapper.text()).toContain('74.8 个百分点')
    expect(wrapper.text()).not.toContain('第二名概率')
  })

  it('distinguishes a missing probability from a measured zero', () => {
    const candidates = [{ display_name: 'gpt-4o', probability: 0 }, { display_name: 'gpt-5.5', probability: null }]
    const wrapper = mount(IntelligenceRecordEvidence, { props: { detail: { ...detail, fingerprint: { ...fingerprint, candidates } } } })
    expect(wrapper.findAll('tbody td').map(cell => cell.text())).toEqual(['0.0%', '未校准'])
  })

  it('shows score, thresholds, limitations and all three number samples immediately', () => {
    const wrapper = mount(IntelligenceRecordEvidence, { props: { detail } })
    expect(wrapper.text()).toContain('指纹一致')
    expect(wrapper.text()).toContain('gpt-6.1-sol · low')
    expect(wrapper.text()).toContain('97.0 秒')
    expect(wrapper.find('table').exists()).toBe(false)
    expect(wrapper.text()).toContain('第二名概率')
    expect(wrapper.text()).toContain('99.9%')
    expect(wrapper.text()).toContain('0.1%')
    expect(wrapper.text()).toContain('99.9 个百分点')
    expect(wrapper.text()).toContain('≥90.0%')
    expect(wrapper.text()).toContain('≥20.0 个百分点')
    expect(wrapper.text()).toContain('2026-12-18T17:45:14.81Z')
    expect(wrapper.text()).toContain('不是模型身份认证或智力结论')
    expect(wrapper.text()).toContain('无法区分其中的具体型号')
    expect(wrapper.text()).toContain('中文说明')
    expect(wrapper.findAll('details[open]')).toHaveLength(3)
    expect(wrapper.findAll('pre').map(item => item.text())).toEqual(fingerprint.samples.map(item => item.answer))
    expect(wrapper.text()).toContain('解析到 315 个有效数字，最低要求 174 个')
  })

  it('explains inconclusive samples without showing withheld text or inventing a score', () => {
    const wrapper = mount(IntelligenceRecordEvidence, { props: { detail: { ...detail, status: 'error', fingerprint: {
      ...fingerprint, message: '样本未满足完整评分条件。', probability: null, second_probability: null, used_outputs: 0,
      samples: [
        { expected_count: 315, parsed_numbers: 3, minimum_numbers: 174, accepted: false, answer: 'private text', answer_state: 'withheld' },
        { expected_count: 316, parsed_numbers: null, minimum_numbers: null, accepted: null, answer: '', answer_state: 'empty', message: '本次采样未完成。' },
      ]
    } } } })
    expect(wrapper.text()).toContain('无法判定 / 错误')
    expect(wrapper.text()).toContain('0 / 3')
    expect(wrapper.text()).toContain('已尝试 2 / 3 题 · 收到 1 份回答')
    expect(wrapper.text()).toContain('未评分')
    expect(wrapper.text()).toContain('无效：解析到 3')
    expect(wrapper.text()).toContain('不符合展示格式')
    expect(wrapper.text()).not.toContain('本次采样未返回数字回答')
    expect(wrapper.text()).toContain('本次采样未完成。')
    expect(wrapper.text()).not.toContain('private')
    expect(wrapper.findAll('pre')).toHaveLength(0)
  })

  it('counts completed answers independently of questions and HTTP retries', () => {
    const wrapper = mount(IntelligenceRecordEvidence, { props: { detail: { ...detail, status: 'error', fingerprint: {
      ...fingerprint, message: '采样未完成，本轮无法判定。', probability: null, second_probability: null, used_outputs: null,
      samples: [
        { expected_count: 293, parsed_numbers: null, minimum_numbers: null, accepted: null, answer: '247, 83, 319', answer_state: 'numeric' },
        { expected_count: 319, parsed_numbers: null, minimum_numbers: null, accepted: null, answer: '', answer_state: 'empty', message: '本题请求受到限流，未取得回答。', retry_count: 2 },
      ]
    } } } })
    expect(wrapper.text()).toContain('已尝试 2 / 3 题 · 收到 1 份回答')
    expect(wrapper.text()).toContain('本轮采样中断，未进行评分')
    expect(wrapper.text()).toContain('本题请求受到限流')
    expect(wrapper.text()).toContain('已重试 2 次')
    expect(wrapper.text()).not.toContain('本次采样未返回数字回答')
    expect(wrapper.text()).not.toContain('本次未保存解析详情')
    expect(wrapper.findAll('pre')).toHaveLength(1)
    expect(wrapper.text()).not.toContain('429')
  })

  it('counts a successful retry only once', () => {
    const samples = fingerprint.samples.map((sample, i) => ({ ...sample, retry_count: i === 1 ? 1 : 0 }))
    const wrapper = mount(IntelligenceRecordEvidence, { props: { detail: { ...detail, fingerprint: { ...fingerprint, samples } } } })
    expect(wrapper.text()).toContain('已尝试 3 / 3 题 · 收到 3 份回答')
    expect(wrapper.text()).toContain('已重试 1 次')
    expect(wrapper.text()).not.toContain('已重试 0 次')
    expect(wrapper.findAll('pre')).toHaveLength(3)
  })

  it('supports empty, legacy and rolling upgrade responses as escaped text', () => {
    const wrapper = mount(IntelligenceRecordEvidence, { props: { detail: { ...detail, fingerprint: { ...fingerprint, samples: [], used_outputs: null } } } })
    expect(wrapper.text()).toContain('尚未取得采样数据')
    const legacy = mount(IntelligenceRecordEvidence, { props: { detail: { id: 1, group_id: 1, status: 'error', answer: '<img src=x onerror=alert(1)>', model: 'saved-model', reasoning_effort: 'low' } } })
    expect(legacy.text()).toContain('<img src=x onerror=alert(1)>')
    expect(legacy.find('img').exists()).toBe(false)
    expect(legacy.text()).not.toContain('Invalid Date')
    expect(legacy.find('[aria-label="指纹评分"]').exists()).toBe(false)
  })
})
