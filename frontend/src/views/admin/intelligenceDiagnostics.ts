import type { DubiasResult, IntelligenceRecord } from '@/api/intelligence'

type Sample = DubiasResult['samples'][number]
const percent = (value: number) => (value * 100).toFixed(1) + '%'
const finite = (value: unknown): value is number => typeof value === 'number' && Number.isFinite(value)

export function intelligenceSelection(selection: NonNullable<DubiasResult['selection']>): string {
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

function sampleFailure(sample: Sample): string {
  const retrySuffix = sample.retries?.length ? '，已在同一账号重试 ' + sample.retries.length + ' 次' : ''
  if (sample.error_code === 'http_error' && sample.http_status) return '调用返回 HTTP ' + sample.http_status + limitReason(sample.limit_reason) + retrySuffix
  const description = ({
    network_error: '网络连接失败', response_invalid: '响应不完整、为空或格式无效',
    response_too_large: '响应超过大小限制', timeout: '请求超时', cancelled: '请求已取消',
    credential_unavailable: '检测凭证不可用或归属不匹配', endpoint_unavailable: '检测入口不可用',
    request_invalid: '检测请求配置无效', request_failed: '调用失败，未能取得有效回答',
  } as Record<string, string>)[sample.error_code || ''] || '历史记录未保存具体调用错误'
  return description + retrySuffix
}

export function intelligenceReason(record: IntelligenceRecord): string {
  const fingerprint = record.fingerprint
  const reason = record.error || fingerprint?.reason || ''
  const analysis = fingerprint?.analysis
  if (reason === 'insufficient_evidence') {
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
  return ({
    fingerprint_match: '指纹类别一致', fingerprint_mismatch: '指纹类别不一致',
    unscorable_answers: '三题均成功返回，回答未达到评分要求，渠道状态显示无法判定，账号保护按降智计数',
    unscorable_sequence: '三题均成功返回，数字序列不符合指纹评分条件，渠道状态显示无法判定，账号保护按降智计数',
    model_not_in_reference: '配置型号未匹配到固定参考库的指纹类别',
    uncalibrated: '评分未完成概率校准，无法判定', reference_unavailable: '固定参考库加载失败',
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
