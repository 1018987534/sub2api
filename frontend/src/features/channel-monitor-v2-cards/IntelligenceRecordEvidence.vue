<template>
  <div class="intelligence-evidence space-y-5 text-sm">
    <dl class="grid grid-cols-2 gap-4 rounded-xl bg-gray-50 p-4 dark:bg-dark-900">
      <div><dt>检测结果</dt><dd :class="statusClass">{{ publicStatusLabel(detail) }}</dd></div>
      <div><dt>模型与档位</dt><dd>{{ detail.model || '—' }} · {{ detail.reasoning_effort || '—' }}</dd></div>
      <div v-if="detail.checked_at"><dt>检测时间</dt><dd><time :datetime="detail.checked_at">{{ timeLabel(detail.checked_at) }}</time></dd></div>
      <div v-if="detail.duration_ms != null"><dt>检测耗时</dt><dd>{{ (detail.duration_ms / 1000).toFixed(1) }} 秒</dd></div>
      <div v-if="detail.protocol"><dt>调用协议</dt><dd>{{ protocolLabel }}</dd></div>
    </dl>

    <section v-if="detail.candy" class="space-y-3" aria-label="糖果测试详情">
      <h4 class="font-semibold">糖果测试</h4><p>{{ detail.candy.message }}</p>
      <p>最终答案：<strong>{{ detail.candy.answer || '未取得可公开的数字答案' }}</strong> · 要求：{{ detail.candy.expected }}</p>
      <p v-if="detail.candy.retry_count">请求重试 {{ detail.candy.retry_count }} 次；答错不会重抽。</p>
      <details><summary>本轮题目</summary><pre class="mt-2 whitespace-pre-wrap break-words">{{ detail.candy.question }}</pre></details>
      <p class="text-xs text-gray-500">只反映本次检测档位是否答对该题，不是模型身份认证或整体能力证明。</p>
    </section>
    <template v-if="fingerprint">
      <section aria-label="指纹评分" class="space-y-3">
        <h4 class="font-semibold text-gray-900 dark:text-gray-100">指纹评分</h4>
        <p>{{ fingerprint.message }}</p>
        <p class="break-words text-xs text-gray-500 dark:text-gray-400">参考库版本：{{ fingerprint.reference_version || '未保存' }}</p>
        <DubiasPredictions :candidates="fingerprint.candidates" :ranking-only="singleSample" />
        <dl class="grid grid-cols-2 gap-4 rounded-xl border border-gray-200 p-4 dark:border-dark-700">
          <template v-if="!singleSample && !fingerprint.candidates?.length">
            <div><dt>最高闭集概率</dt><dd>{{ percent(fingerprint.probability) }}</dd></div>
            <div><dt>第二名概率</dt><dd>{{ percent(fingerprint.second_probability) }}</dd></div>
          </template>
          <div v-if="!singleSample"><dt>领先第二名</dt><dd>{{ marginLabel }}</dd></div>
          <div><dt>有效样本</dt><dd>{{ fingerprint.used_outputs == null ? '未评分' : fingerprint.used_outputs + ' / ' + sampleCount }}</dd></div>
        </dl>
        <p v-if="singleSample" class="text-xs leading-relaxed text-gray-600 dark:text-gray-400">单样本：一条动态题目收到回答后立即评分，按候选第一名与配置型号比较；无校准置信概率。</p>
        <p v-else class="text-xs leading-relaxed text-gray-600 dark:text-gray-400">
          指纹比对需要三份有效且可评分的样本<span v-if="fingerprint.threshold != null">、最高概率 ≥{{ percent(fingerprint.threshold) }}</span><span v-if="fingerprint.minimum_margin != null">、领先第二名 ≥{{ (fingerprint.minimum_margin * 100).toFixed(1) }} 个百分点</span>，并且参考库覆盖检测型号。
        </p>
        <div class="rounded-xl bg-amber-50 p-3 text-xs leading-relaxed text-amber-900 dark:bg-amber-950/30 dark:text-amber-200">
          <p v-if="singleSample">单样本只给参考库内的候选排名，没有校准置信概率，不是模型身份认证或智力结论。</p>
          <p v-else>概率只适用于参考库内的候选类别，不是模型身份认证或智力结论。</p>
          <p class="mt-1">指纹一致表示参考类别一致；部分类别包含多个型号，无法区分其中的具体型号。</p>
        </div>
      </section>

      <section aria-label="采样详情" class="space-y-3">
        <div class="flex items-center justify-between gap-2">
          <h4 class="font-semibold text-gray-900 dark:text-gray-100">采样详情</h4>
          <span class="text-xs text-gray-500">已尝试 {{ fingerprint.samples.length }} / {{ sampleCount }} 题 · 收到 {{ answerCount }} 份回答</span>
        </div>
        <p class="text-xs leading-relaxed text-gray-500 dark:text-gray-400">题目为多语言整数选择任务，以下提供中文说明。数字回答统一分隔符，保留数字顺序及重复值。</p>
        <details v-for="(sample, index) in fingerprint.samples" :key="index" open class="rounded-xl border border-gray-200 p-3 dark:border-dark-700">
          <summary class="cursor-pointer font-medium">采样 {{ index + 1 }}<span v-if="sample.expected_count"> · 要求 {{ sample.expected_count }} 个数字</span><span v-if="sample.retry_count"> · 已重试 {{ sample.retry_count }} 次</span></summary>
          <div class="mt-3 space-y-3">
            <p class="text-xs leading-relaxed text-gray-600 dark:text-gray-400">逐项凭第一反应选择<span v-if="sample.expected_count"> {{ sample.expected_count }} 个</span> 1 到 355 的整数，允许重复。不使用工具，不排序，不采用规律序列。</p>
            <p v-if="sample.message" class="text-amber-700 dark:text-amber-300">{{ sample.message }}</p>
            <p v-if="sample.parsed_numbers != null && sample.minimum_numbers != null" class="text-xs">
              已检测，解析到 {{ sample.parsed_numbers }} 个有效数字，最低要求 {{ sample.minimum_numbers }} 个。{{ sample.accepted === false ? '本题未达到评分要求。' : '' }}
            </p>
            <p v-else-if="!sample.message" class="text-xs text-gray-500">{{ fingerprint.samples.length < sampleCount && fingerprint.used_outputs == null && sample.answer_state !== 'empty' ? '本轮采样中断，未进行评分。' : '本次未保存解析详情。' }}</p>
            <pre v-if="sample.answer_state === 'numeric' && sample.answer" class="max-h-44 overflow-auto whitespace-pre-wrap break-words rounded-lg bg-gray-50 p-3 font-mono text-xs leading-relaxed text-gray-800 dark:bg-dark-900 dark:text-gray-200">{{ sample.answer }}</pre>
            <p v-else-if="sample.answer_state === 'withheld' || !sample.message" class="rounded-lg bg-gray-50 p-3 text-xs text-gray-500 dark:bg-dark-900">{{ sample.answer_state === 'withheld' ? '已收到回答，本页不展示原文。' : '本题未收到回答。' }}</p>
          </div>
        </details>
        <p v-if="!fingerprint.samples.length" class="text-gray-500">本轮尚未取得采样数据。</p>
      </section>
    </template>
    <section v-else aria-label="检测说明">
      <h4 class="mb-2 font-semibold">检测说明</h4>
      <p class="whitespace-pre-wrap break-words rounded-xl bg-gray-50 p-4 leading-relaxed dark:bg-dark-900">{{ detail.answer || '本次检测未返回可展示的回答。' }}</p>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { IntelligenceRecordDetail } from '@/api/intelligence'
import DubiasPredictions from './DubiasPredictions.vue'
import { publicStatusLabel } from './presentation'

const props = defineProps<{ detail: IntelligenceRecordDetail }>()
const fingerprint = computed(() => props.detail.fingerprint)
const singleSample = computed(() => fingerprint.value?.sample_count === 1)
const sampleCount = computed(() => singleSample.value ? 1 : 3)
const answerCount = computed(() => fingerprint.value?.samples.filter(sample => sample.answer_state === 'numeric' || sample.answer_state === 'withheld').length ?? 0)
const percent = (value: number | null) => value == null ? '未评分' : (value * 100).toFixed(1) + '%'
const timeLabel = (value: string) => new Date(value).toLocaleString()
const protocolLabel = computed(() => ({ responses: 'OpenAI Responses', chat_completions: 'Chat Completions', messages: 'Messages' })[props.detail.protocol!])
const statusClass = computed(() => ({ normal: 'text-emerald-600 dark:text-emerald-400', degraded: 'text-amber-600 dark:text-amber-400', error: 'text-gray-500 dark:text-gray-400' })[props.detail.status])
const marginLabel = computed(() => {
  const first = fingerprint.value?.probability, second = fingerprint.value?.second_probability
  return first == null || second == null ? '未评分' : ((first - second) * 100).toFixed(1) + ' 个百分点'
})
</script>

<style scoped>
dt{font-size:12px;color:#6b7280}dd{margin-top:4px;overflow-wrap:anywhere;font-size:14px;line-height:1.6;font-weight:600}
dt:is(.dark *){color:#9ca3af}
</style>
