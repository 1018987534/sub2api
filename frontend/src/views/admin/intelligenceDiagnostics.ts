import type { DubiasResult, IntelligenceRecord } from '@/api/intelligence'

type Sample = DubiasResult['samples'][number]
const percent = (value: number) => (value * 100).toFixed(1) + '%'
const finite = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value)

type AccountRef = Pick<IntelligenceRecord, 'account_id' | 'account_name'>

export function accountLabel(account: AccountRef, prefix = '账号'): string {
  if (account.account_name?.trim()) return prefix + ' ' + account.account_name.trim()
  return account.account_id ? '账号名称不可用' : '未记录被测账号'
}

// The archived answer also contains account_id in each sample. Keep it intact
// in storage and project just those fields when expanding administrator evidence.
export function adminEvidence(record: IntelligenceRecord): string {
  if (!record.answer) return '未保存原始数据'
  const names = new Map<number, string>()
  for (const ref of [record, ...(record.fingerprint?.samples ?? [])]) {
    if (ref.account_id && ref.account_name?.trim()) names.set(ref.account_id, ref.account_name.trim())
  }
  try {
    let changed = false
    const data = JSON.parse(record.answer, (_, value) => {
      if (value && typeof value === 'object' && 'account_id' in value) {
        changed = true
        value.account_name = names.get(value.account_id) ?? '账号名称不可用'
        delete value.account_id
      }
      return value
    })
    return changed ? JSON.stringify(data, null, 2) : record.answer
  } catch {
    return '检测数据格式异常，无法展示'
  }
}

const rotationReasons: Record<string, string> = {
  only: '仅一个候选账号', first_active: '有调用，首次覆盖', first: '首次覆盖',
  deferred: '上轮未获准入，优先补测', oldest: '按上次检测时间轮换',
  popular: '覆盖有余量，热门加测', previous: '上轮已测，其他账号优先', fallback: '常规调度兜底',
}
export function rotationReason(reason?: string): string {
  return (reason && rotationReasons[reason]) || '按覆盖顺序轮换'
}
export function rotationAudience(audience?: string): string {
  return audience === 'traffic' ? '普通用户' : audience === 'admin_traffic' ? '管理员' : '暂无流量'
}

export function intelligenceSelection(selection: NonNullable<DubiasResult['selection']>): string {
  if (selection.reason) {
    const parts = [rotationReason(selection.reason)]
    if (selection.rotation_size) parts.push('优先级 ' + selection.rotation_position + '/' + selection.rotation_size)
    if (selection.skipped) parts.push('前方 ' + selection.skipped + ' 个账号未获准入，已顺延')
    if (selection.rotation_size) {
      parts.push(rotationAudience(selection.audience) + ' · 近 5 分钟 ' + (selection.active_users ?? 0) + ' 人 / ' + (selection.active_conversations ?? 0) + ' 个会话 / ' + (selection.recent_successful_requests ?? 0) + ' 次成功')
      parts.push('近 45 分钟 ' + (selection.successes ?? 0) + ' 次成功')
    }
    return parts.join(' · ')
  }
  if (selection.source === 'scheduler') return '常规调度（未命中可用的会话账号）'
  const source = selection.source === 'traffic' ? '普通用户请求' : '管理员实际请求'
  return source + ' · ' + (selection.sessions ?? 0) + ' 个会话 · ' + (selection.successes ?? 0) + ' 次成功'
}

export function limitReason(reason?: string): string {
  switch (reason) {
    case 'pending_requests': return '（待处理请求过多）'
    case 'concurrency': return '（并发受限）'
    case 'quota_window': return '（额度或重置窗口限制）'
    default: return ''
  }
}

const streamErrors = new Map([
  ['stream_limited', '流式响应被限流'],
  ['stream_temporary', '流式响应遇到临时服务异常'],
  ['stream_interrupted', '回答未完成，连接已中断'],
  ['stream_rejected', '流式请求被拒绝'],
  ['stream_invalid_request', '流式请求参数无效'],
  ['stream_failed', '流式响应失败，原因未明确'],
])

export function retryDiagnostic(retry: NonNullable<Sample['retries']>[number]): string {
  if (retry.error_code === 'network_error') return '遇到临时网络故障，未收到有效响应'
  if (retry.error_code === 'first_output_timeout') return '等待 180 秒仍未收到输出'
  if (retry.error_code === 'partial_output_timeout') return '正文中断 240 秒仍未完成'
  const stream = streamErrors.get(retry.error_code ?? '')
  if (stream) return stream + limitReason(retry.limit_reason)
  return retry.http_status ? '返回 HTTP ' + retry.http_status + limitReason(retry.limit_reason) : '调用失败'
}

const stopReasons = new Map([
  ['retry_limit', '本轮已用完 10 次重试'],
  ['cooldown', '所需等待时间超过 60 秒或无法确定冷却结束时间'],
  ['deadline', '剩余时间不足以再试一次'],
  ['account_unavailable', '无法重新核实账号状态'],
  ['account_changed', '账号已不符合本轮检测条件'],
  ['unconfirmed_transport', '无法确认网络故障可重试'],
  ['not_retryable', '不符合临时故障重试条件'],
])

function sampleFailure(sample: Sample): string {
  const stop = stopReasons.get(sample.stop_reason ?? '')
  const reason = sampleFailureDescription(sample)
  return stop ? reason + '。' + stop : reason
}

function sampleFailureDescription(sample: Sample): string {
  const retrySuffix = sample.retries?.length ? '，已在同一账号重试 ' + sample.retries.length + ' 次' : ''
  if (sample.error_code === 'http_error' && sample.http_status) return '调用返回 HTTP ' + sample.http_status + limitReason(sample.limit_reason) + retrySuffix
  const stream = streamErrors.get(sample.error_code ?? '')
  if (stream) return stream + limitReason(sample.limit_reason) + retrySuffix
  const description = ({
    network_error: '网络连接失败', response_invalid: '响应不完整、为空或格式无效',
    response_too_large: '响应超过大小限制', timeout: '请求超时', cancelled: '请求已取消',
    credential_unavailable: '检测凭证不可用或归属不匹配', endpoint_unavailable: '检测入口不可用',
    request_invalid: '检测请求配置无效', request_failed: '调用失败，未能取得有效回答',
  } as Record<string, string>)[sample.error_code || ''] || '历史记录未保存具体调用错误'
  return description + retrySuffix
}

export function intelligenceReason(record: IntelligenceRecord): string {
  if (record.candy) {
    const c = record.candy
    if (c.reason === 'answer_match') return '糖果测试通过：最终答案为 21'
    if (c.reason === 'answer_mismatch') return '糖果测试未通过：最终答案不为 21' + (record.paused ? '，已转备用' : '')
    return '糖果测试请求失败：' + sampleFailure(c.sample) + (record.paused ? '，已转备用' : '')
  }
  const fingerprint = record.fingerprint
  const reason = record.error || fingerprint?.reason || ''
  const analysis = fingerprint?.analysis
  const singleSample = fingerprint?.sample_count === 1
  if (reason === 'insufficient_evidence') {
    if (singleSample) return '未取得一份有效且可评分的回答，单样本指纹无法判定'
    return finite(analysis?.used_outputs)
      ? '有效样本不足：仅 ' + analysis.used_outputs + '/3 份通过解析；需要三份有效样本'
      : '有效样本不足：需要三份有效样本且均可评分'
  }
  if (reason === 'low_confidence') {
    const probability = analysis?.probability
    const runnerUp = analysis?.results[1]?.probability
    const threshold = fingerprint?.threshold ?? 0.9
    const margin = fingerprint?.minimum_margin ?? 0.2
    if (finite(probability) && finite(runnerUp)) {
      return '置信度不足：最高概率 ' + percent(probability) + '（要求 ≥' + percent(threshold) + '）；领先第二名 ' + ((probability - runnerUp) * 100).toFixed(1) + ' 个百分点（要求 ≥' + (margin * 100).toFixed(1) + '）'
    }
    return '置信度不足：未达到概率或领先幅度要求'
  }
  if (reason === 'sample_failed') {
    const samples = fingerprint?.samples || []
    const failed = samples.findIndex(sample => !!sample.error_code)
    const index = failed >= 0 ? failed : samples.length - 1
    const message = index >= 0 ? '第 ' + (index + 1) + ' 次采样失败，' + sampleFailure(samples[index]!) : '采样调用失败，本轮未完成'
    if (record.status !== 'degraded') return message
    return message + '。未取得完整指纹，按降智计数' + (record.paused ? '，已转备用' : '')
  }
  if (reason === 'unscorable_answers' || reason === 'unscorable_sequence') {
    const why = reason === 'unscorable_answers' ? '回答未达到评分要求' : '数字序列不符合指纹评分条件'
    return (singleSample ? '本题已成功返回，' : '三题均成功返回，') + why + '，渠道状态显示无法判定，账号保护按降智计数' + (record.paused ? '，已转备用' : '')
  }
  if (singleSample && (reason === 'fingerprint_match' || reason === 'fingerprint_mismatch')) {
    return '单样本：候选第一名' + (reason === 'fingerprint_match' ? '符合' : '不符合') + '预期型号，无校准置信概率' + (record.paused ? '，已转备用' : '')
  }
  return ({
    fingerprint_match: '指纹类别一致', fingerprint_mismatch: '指纹类别不一致',
    model_not_in_reference: '配置型号未匹配到本轮参考库的指纹类别',
    uncalibrated: '评分未完成概率校准，无法判定', reference_unavailable: '本轮参考库加载失败',
    challenge_failed: '未能生成采样题目', cancelled_or_timeout: '本轮检测已取消或超时',
    analysis_failed: '样本评分失败', fixed_account_configuration_unavailable: '固定账号检测配置不可用',
    fixed_account_selection_unavailable: '没有符合检测配置的账号', fixed_account_busy: '被测账号并发已满',
    fixed_account_admission_rejected: '被测账号未通过当前调度条件', fixed_account_platform_unsupported: '被测账号平台不支持此检测',
  } as Record<string, string>)[reason] || reason || '检测失败，未记录错误详情'
}

export function sampleDiagnostic(fingerprint: DubiasResult, index: number): string {
  const sample = fingerprint.samples[index]
  if (sample?.error_code) return sampleFailure(sample)
  const diagnostic = fingerprint.analysis?.diagnostics?.find(item => item.index === index)
  if (!diagnostic) return fingerprint.reason === 'sample_failed' ? '本轮采样中断，未进行评分' : '历史记录未保存该次解析详情'
  const parsed = sample?.observed_numbers ?? diagnostic.parsed_numbers
  return '已检测，解析到 ' + parsed + ' 个有效数字，最低要求 ' + diagnostic.minimum_numbers + ' 个。' + (diagnostic.accepted ? '' : '本题未达到评分要求。')
}
