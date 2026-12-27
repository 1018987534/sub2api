<template>
  <section class="degraded-panel" aria-labelledby="degraded-heading">
    <header class="degraded-heading">
      <div>
        <h2 id="degraded-heading">进入降智记录</h2>
        <span class="muted">{{ serverTime ? '更新于 ' + formatTime(serverTime) : '' }}</span>
      </div>
      <button type="button" class="btn-secondary inline-flex items-center gap-2" :disabled="loading" @click="load()"><Icon name="refresh" size="sm" />刷新</button>
    </header>
      <p class="muted">每条记录代表一次进入降智备用的触发事件；同一保护周期内的重复检测会合并。上线前只能补录仍保留的记录，之后会永久保存。点击查看触发原因、实际检测方式、样本和配置。</p>
    <p v-if="error" role="alert" class="degraded-error">{{ error }}</p>
    <div class="degraded-table-scroll">
      <table aria-label="进入降智记录">
        <thead><tr><th>被测账号</th><th>进入时间</th><th>触发原因</th><th>配置</th><th>处理</th><th></th></tr></thead>
        <tbody>
          <tr v-for="record in records" :key="record.id" class="degraded-row" @click="detail = record">
            <td class="account-cell">{{ accountLabel(record) }}</td>
            <td>{{ formatTime(record.entered_at || record.checked_at) }}<small v-if="record.backfilled">上线前历史补录 · 检测 #{{ record.id }}</small><small v-else>检测 #{{ record.id }}</small></td>
            <td class="reason-cell">{{ intelligenceReason(record) }}</td>
            <td class="model-cell">{{ record.config?.model || '历史配置' }}<small>{{ record.config?.reasoning_effort || '-' }} · {{ record.config?.protocol || '-' }} · {{ record.group_name || ('分组 #' + record.group_id) }}</small></td>
            <td><span class="status-badge status-degraded">{{ record.paused ? '已转备用' : '降智' }}</span></td>
            <td><button type="button" class="detail-button" @click.stop="detail = record">查看详情</button></td>
          </tr>
          <tr v-if="!records.length"><td colspan="6" class="empty-state">{{ loading ? '读取中' : '暂无进入降智状态记录' }}</td></tr>
        </tbody>
      </table>
    </div>
    <button v-if="hasMore" type="button" class="btn-secondary" :disabled="loading" @click="load(records.at(-1)?.id)">加载更早记录</button>

    <BaseDialog :show="!!detail" title="进入降智详情" width="wide" @close="detail = null">
      <div v-if="detail" class="space-y-4 text-sm">
        <p>进入备用 {{ formatTime(detail.entered_at || detail.checked_at) }} · 检测 {{ formatTime(detail.checked_at) }} · {{ (detail.duration_ms / 1000).toFixed(1) }}s · 记录 #{{ detail.id }}</p>
        <p class="break-all">{{ accountLabel(detail, '固定被测账号') }}{{ detail.paused ? ' · 已转备用' : '' }} · {{ detail.group_name || ('分组 #' + detail.group_id) }}</p>
        <section class="cause-box"><h3>进入原因</h3><p class="mt-2">{{ intelligenceReason(detail) }}</p></section>
        <p v-if="detail.fingerprint?.selection">选号依据 · {{ intelligenceSelection(detail.fingerprint.selection) }}</p>
        <section v-if="detail.candy"><h3>糖果测试</h3><p>{{ intelligenceReason(detail) }}</p><p>最终答案：{{ detail.candy.answer || '未取得完整回答' }} · 要求：21</p></section><section v-if="detail.fingerprint">
          <h3>Dubias 指纹评分</h3>
          <p class="mt-2">{{ intelligenceReason(detail) }} · 参考库 {{ detail.fingerprint.built_at }}</p>
          <p class="mt-1">闭集概率 {{ detail.fingerprint.analysis?.probability == null ? '不可用' : (detail.fingerprint.analysis.probability * 100).toFixed(1) + '%' }}（不是身份认证概率）</p>
          <DubiasPredictions class="my-3" :candidates="detail.fingerprint.analysis?.results" />
          <details v-for="(sample, index) in detail.fingerprint.samples" :key="index">
            <summary>采样 {{ index + 1 }}（要求 {{ sample.expected_count }} 个数字） · <span class="break-all">{{ accountLabel(sample) }}</span></summary>
            <p class="sample-diagnostic mt-2">{{ sampleDiagnostic(detail.fingerprint, index) }}</p>
            <ol v-if="sample.retries?.length" class="mt-2 text-xs text-gray-500">
              <li v-for="(retry, i) in sample.retries" :key="i" class="break-all">第 {{ i + 1 }} 次请求{{ retryDiagnostic(retry) }}，等待 {{ (retry.delay_ms / 1000).toFixed(1) }} 秒后重试<span v-if="retry.request_id"> · 请求号 {{ retry.request_id }}</span></li>
            </ol>
            <p v-if="sample.request_id" class="break-all text-xs text-gray-500">{{ sample.retries?.length ? '末次请求号' : '请求号' }} {{ sample.request_id }}</p>
            <pre class="whitespace-pre-wrap break-words">{{ sample.answer_omitted ? '回答超过保存上限，已提交完整内容检测，未保存原文。' : sample.answer }}</pre>
          </details>
          <details class="mt-3"><summary>原始检测数据</summary><p class="text-xs text-gray-500">账号编号以名称代替，不修改保存的原文。</p><p>SDK {{ detail.fingerprint.sdk_revision }} · SHA256 {{ detail.fingerprint.data_sha256 }}</p><pre class="whitespace-pre-wrap break-words">{{ adminEvidence(detail) }}</pre></details>
        </section>
        <section v-else-if="!detail.candy"><h3>检测错误</h3><pre class="mt-2 whitespace-pre-wrap break-words rounded-lg bg-red-50 p-3 text-red-700 dark:bg-dark-800 dark:text-red-400">{{ detail.error || '未保存检测明细' }}</pre></section>
        <section v-if="detail.config"><h3>实际配置快照</h3><p class="my-2 text-gray-500">{{ detail.config.detector === 'candy-v1' ? '糖果测试检测' : detail.config.detector === 'dubias-v1' ? '指纹检测' : '历史旧方案' }} · {{ detail.config.model }} · {{ detail.config.reasoning_effort }} · {{ detail.config.protocol }} · 每 {{ detail.config.interval_minutes }} 分钟 · 超时 {{ detail.config.timeout_seconds }} 秒</p></section>
      </div>
    </BaseDialog>
  </section>
</template>

<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import DubiasPredictions from '@/features/channel-monitor-v2-cards/DubiasPredictions.vue'
import { getIntelligenceDegradedHistory, type IntelligenceRecord } from '@/api/intelligence'
import { accountLabel, adminEvidence, intelligenceReason, intelligenceSelection, retryDiagnostic, sampleDiagnostic } from './intelligenceDiagnostics'

const records = ref<IntelligenceRecord[]>([])
const loading = ref(false)
const error = ref('')
const hasMore = ref(false)
const serverTime = ref('')
const detail = ref<IntelligenceRecord | null>(null)
let disposed = false
let expanded = false
let generation = 0
let abort: AbortController | undefined
let timer: ReturnType<typeof setInterval> | undefined

async function load(before = 0) {
  const current = ++generation
  abort?.abort(); abort = new AbortController()
  loading.value = true; error.value = ''
  try {
    const data = await getIntelligenceDegradedHistory(before, abort.signal)
    if (disposed || current !== generation) return
    records.value = before ? [...records.value, ...data.items] : data.items
    hasMore.value = data.has_more; serverTime.value = data.server_time; expanded = !!before
  } catch (e) {
    if (!disposed && current === generation) error.value = (e as Error).message || '无法读取进入降智记录'
  } finally { if (current === generation) loading.value = false }
}
function formatTime(value: string) { return new Date(value).toLocaleString() }
onMounted(() => { void load(); timer = setInterval(() => { if (!loading.value && !expanded) void load() }, 15000) })
onUnmounted(() => { disposed = true; generation++; abort?.abort(); if (timer) clearInterval(timer) })
</script>

<style scoped>
.degraded-panel { min-width: 0; }
.degraded-heading { display: flex; align-items: center; justify-content: space-between; gap: 16px; padding: 8px 0 16px; }
h2 { font-size: 18px; font-weight: 600; }
h3 { font-size: 14px; font-weight: 600; }
.muted, small { color: var(--ic-muted); font-size: 12px; }
small { display: block; margin-top: 4px; white-space: normal; overflow-wrap: anywhere; }
.degraded-table-scroll { overflow-x: auto; margin: 16px 0; }
table { width: 100%; border-collapse: collapse; text-align: left; font-size: 13px; }
th { color: var(--ic-muted); font-size: 12px; font-weight: 500; }
th, td { padding: 12px 10px; border-bottom: 1px solid var(--ic-line); vertical-align: top; }
td { white-space: nowrap; }
.degraded-row { cursor: pointer; }
.degraded-row:hover { background: var(--ic-control); }
.account-cell, .reason-cell, .model-cell { white-space: normal; min-width: 150px; max-width: 320px; overflow-wrap: anywhere; }
.reason-cell { min-width: 250px; }
.empty-state { text-align: center; color: var(--ic-muted); padding: 32px; }
.degraded-error { color: #dc2626; font-size: 13px; }
.status-badge { display: inline-block; padding: 3px 7px; border-radius: 4px; font-size: 12px; }
.status-degraded { color: #d97706; background: #f59e0b15; }
.detail-button, .btn-secondary { border: 1px solid var(--ic-line); border-radius: 6px; padding: 8px 14px; background: var(--ic-panel); font-size: 13px; white-space: nowrap; }
.detail-button { padding: 4px 8px; color: var(--ic-muted); }
.btn-secondary:disabled { opacity: .5; }
.cause-box { border: 1px solid #f59e0b40; border-radius: 8px; background: #f59e0b0d; padding: 12px; }
</style>
