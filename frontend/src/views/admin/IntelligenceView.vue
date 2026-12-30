<template>
  <AppLayout>
    <div class="intelligence-page mx-auto max-w-[1500px] space-y-5">
      <header class="flex flex-wrap items-start justify-between gap-4">
        <div><h1 class="text-2xl font-semibold text-gray-900 dark:text-white">降智检测</h1><p class="mt-1 text-sm text-gray-500 dark:text-gray-400">仅检测名称包含“不降智”且已启用的分组；其他分组不展示，并自动关闭检测。</p></div>

      </header>
      <div class="flex flex-wrap gap-x-5 gap-y-2 border-b border-gray-200 pb-3 dark:border-dark-700" role="tablist" aria-label="检测类型">
        <button type="button" role="tab" :aria-selected="view === 'groups'" :class="view === 'groups' ? 'font-semibold text-emerald-600' : 'text-gray-500'" @click="view = 'groups'">分组检测</button>
        <button type="button" role="tab" :aria-selected="view === 'recovery'" :class="view === 'recovery' ? 'font-semibold text-emerald-600' : 'text-gray-500'" @click="view = 'recovery'">账号恢复检测</button>
        <button type="button" role="tab" :aria-selected="view === 'degraded'" :class="view === 'degraded' ? 'font-semibold text-emerald-600' : 'text-gray-500'" @click="view = 'degraded'">进入降智记录</button>
        <button type="button" role="tab" :aria-selected="view === 'schedule'" :class="view === 'schedule' ? 'font-semibold text-emerald-600' : 'text-gray-500'" @click="view = 'schedule'">检测调度</button>
      </div>
      <IntelligenceSchedulePanel v-if="view === 'schedule'" :groups="groups" :configs="configs" :initial-group="selected?.id" :initial-probe="draft?.probe_id" />
      <IntelligenceRecoveryPanel v-if="view === 'recovery'" />
      <IntelligenceDegradedPanel v-if="view === 'degraded'" />
      <form class="panel px-5 py-4" aria-label="全局检测模式" @submit.prevent="saveDetectorMode">
        <h2 class="text-sm font-semibold">检测方式（全局二选一）</h2>
        <div class="mt-3 flex flex-wrap items-center gap-4">
          <label class="flex items-center gap-2"><input v-model="detectorDraft" type="radio" value="candy-v1" :disabled="savingMode">糖果测试检测</label>
          <label class="flex items-center gap-2"><input v-model="detectorDraft" type="radio" value="dubias-v1" :disabled="savingMode">指纹检测</label>
          <button type="submit" class="btn-secondary" :disabled="savingMode || detectorDraft === detectorMode.detector || busy || dirty">{{ savingMode ? '切换中…' : '保存检测方式' }}</button>
        </div>
        <p class="preview-note mt-2">所有分组、模型、立即检测和下一轮恢复统一使用所选方式；保留热门与活跃账号优先、固定账号、重试、保护门槛和费用记账。切换不清空现有保护。</p>
        <p v-if="modeError" role="alert" class="mt-2 text-xs text-red-600">{{ modeError }}</p>
      </form>
      <form v-if="pauseThreshold !== null" v-show="view === 'groups'" class="panel px-5 py-4" aria-labelledby="pause-threshold-heading" @submit.prevent="savePauseThreshold">
        <div class="flex flex-wrap items-end justify-between gap-4">
          <div class="min-w-0 flex-1 basis-72">
            <h2 id="pause-threshold-heading" class="text-sm font-semibold">账号自动保护</h2>
            <p id="pause-threshold-hint" class="preview-note mt-1">每轮只选一个账号并固定检测。连续未通过达到门槛后转备用；门槛为 1 时一次未通过即转备用。等待到期后使用当前检测方式复测，通过才恢复。</p>
          </div>
          <div class="flex flex-wrap items-end gap-2">
            <label class="field w-48">
              <span>连续降智几次后转备用</span>
              <input v-model.number="pauseThresholdDraft" data-testid="intelligence-pause-threshold" type="number" min="1" :max="maxPauseThreshold" step="1" required :disabled="savingPauseThreshold" :aria-invalid="pauseThresholdDirty && validPauseThreshold === null" aria-describedby="pause-threshold-hint">
            </label>
            <button type="submit" class="btn-secondary min-h-10" :disabled="savingPauseThreshold || !pauseThresholdDirty || validPauseThreshold === null">{{ savingPauseThreshold ? '保存中…' : '保存备用门槛' }}</button>
          </div>
        </div>
        <p v-if="pauseThresholdDirty && validPauseThreshold === null" class="mt-2 text-xs text-red-600" role="alert">请输入 1 到 {{ maxPauseThreshold }} 之间的整数。</p>
        <p v-if="pauseThresholdError" class="mt-2 text-xs text-red-600" role="alert">{{ pauseThresholdError }}</p>
      </form>
      <div v-show="view === 'groups'" class="public-preview">
        <span class="preview-label">公共监控文案</span>
        <p class="preview-caption" data-testid="public-caption">{{ intelligenceCaption(detectorMode.detector) }}</p>
        <p class="preview-note" data-testid="public-model-label">{{ publicModelLabel }}</p>
        <p class="preview-note">渠道状态按模型展示检测结果。每行最多显示最近 60 条实际检测记录。</p>
      </div>
      <div v-if="error" class="rounded-xl border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-700 dark:border-red-900/50 dark:bg-red-950/20 dark:text-red-300">{{ error }}</div>
      <p v-if="notice" role="status" class="text-sm text-emerald-600">{{ notice }}</p>
      <div v-show="view === 'groups'" class="grid items-start gap-5 lg:grid-cols-[240px_minmax(0,1fr)]">
        <aside class="group-sidebar panel">
          <div class="mb-3 flex items-center justify-between"><h2 class="font-medium text-gray-900 dark:text-white">分组</h2><span class="text-xs text-gray-400">{{ groups.length }}</span></div>
          <input v-model="search" class="control mb-3" aria-label="搜索分组" placeholder="搜索分组">
          <div class="group-list space-y-1 overflow-auto">
            <button v-for="group in filteredGroups" :key="group.id" class="group-option" :aria-pressed="selected?.id === group.id" :class="selected?.id === group.id ? 'bg-indigo-50 text-indigo-700 dark:bg-indigo-950/40 dark:text-indigo-300' : 'text-gray-700 hover:bg-gray-50 dark:text-gray-300 dark:hover:bg-dark-800'" @click="selectGroup(group)"><span class="min-w-0 truncate">{{ group.name }}</span><span class="ml-2 text-[11px] text-gray-400">#{{ group.id }}</span></button>
            <p v-if="!filteredGroups.length" class="px-3 py-5 text-center text-xs text-gray-400">暂无分组</p>
          </div>
        </aside>
        <section v-if="selected && draft" class="min-w-0 space-y-5">
          <div class="panel config-panel">
            <div class="config-heading flex flex-wrap items-center justify-between gap-3"><div><h2 class="text-lg font-semibold text-gray-900 dark:text-white">{{ selected.name }}</h2><p class="mt-1 text-xs text-gray-500">{{ selected.platform }} · #{{ selected.id }}</p></div><button type="button" class="save-button" :disabled="saving || running || deleting || !dirty || keySelectionBlocked || !!modelError" @click="save">{{ saving ? '保存中…' : dirty ? '保存配置' : '已保存' }}</button></div>
            <section class="form-section space-y-3" aria-label="检测模型">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <h3 class="text-sm font-semibold">检测模型 <span class="ml-1 text-xs font-normal text-gray-500">{{ groupConfigs.length }} / {{ maxModels }}</span></h3>
                <button type="button" class="btn-secondary" :disabled="busy || adding || groupConfigs.length >= maxModels" @click="startModel">添加检测模型</button>
              </div>
              <div class="flex flex-wrap gap-2" role="group" aria-label="切换检测模型">
                <button v-for="model in modelOptions" :key="model.probe_id ?? 0" type="button" class="model-option" :aria-pressed="!adding && (draft.probe_id ?? 0) === (model.probe_id ?? 0)" :disabled="busy" @click="selectModel(model)">
                  <span class="break-all">{{ model.model }}</span>
                </button>
                <span v-if="adding" class="model-option model-option-active">新增模型</span>
              </div>
              <div class="flex flex-wrap items-center justify-between gap-2 text-xs text-gray-500">
                <span>每个模型独立检测；每轮固定一个账号，结果用于账号保护和渠道状态展示。</span>
                <button v-if="adding" type="button" class="btn-secondary" :disabled="busy" @click="cancelModel">取消添加</button>
                <button v-else-if="draft.version" type="button" class="text-xs font-medium text-red-600 dark:text-red-400" :disabled="busy" @click="removeModel">{{ deleting ? '移除中…' : '移除模型' }}</button>
              </div>
            </section>
            <section class="form-section" aria-labelledby="schedule-heading">
              <h3 id="schedule-heading" class="section-heading"><span>01</span>检测配置</h3>
              <label class="auto-detection"><input v-model="draft.enabled" type="checkbox"><span><b>启用自动检测</b><span class="block text-xs text-gray-500 dark:text-gray-400">仅在控制面、V2 监控和被动聚合均允许时运行</span></span></label>
              <div class="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
                <label class="field"><span>检测间隔（分钟）</span><input v-model.number="draft.interval_minutes" type="number" min="1" max="1440"></label>
                <label class="field"><span>整轮超时（秒）</span><input v-model.number="draft.timeout_seconds" type="number" min="5" max="900"></label>
                <label class="field"><span>模型</span><input v-model="draft.model" maxlength="128" :aria-invalid="!!modelError"><span v-if="modelError" role="alert" class="!text-red-600">{{ modelError }}</span></label>
                <label class="field"><span>协议</span><select v-model="draft.protocol"><option value="responses">OpenAI Responses</option><option value="chat_completions">OpenAI Chat Completions</option><option value="messages">Anthropic Messages</option></select></label>
                <label class="field"><span>reasoning effort</span><select v-model="draft.reasoning_effort"><option v-for="v in efforts" :key="v" :value="v">{{ v }}</option></select></label>
              </div>
            </section>
            <section class="form-section" aria-labelledby="key-heading">
              <h3 id="key-heading" class="section-heading"><span>02</span>调用凭证</h3>
              <div class="space-y-2">
                <label class="field">
                  <span>管理员 API Key</span>
                  <select v-model.number="draft.api_key_id" data-testid="intelligence-key-picker" :disabled="keysLoading || saving || running">
                    <option :value="0">请选择当前管理员的 API Key</option>
                    <option v-if="draft.api_key_id && !keyOptions.some(key => key.id === draft!.api_key_id)" :value="draft.api_key_id" disabled>已保存 Key #{{ draft.api_key_id }}（未在当前列表中，请刷新或搜索）</option>
                    <option v-for="key in keyOptions" :key="key.id" :value="key.id" :disabled="!key.available">{{ keyLabel(key) }}</option>
                  </select>
                </label>
                <div class="flex flex-wrap gap-2">
                  <input v-model="keySearch" aria-label="搜索管理员 API Key" maxlength="100" placeholder="按名称搜索" class="control min-w-0 flex-1" @keydown.enter.prevent="loadKeys()">
                  <button type="button" class="btn-secondary" :disabled="keysLoading" @click="loadKeys()">刷新 Key</button>
                  <button v-if="keysHasMore" type="button" class="btn-secondary" :disabled="keysLoading" @click="loadKeys(true)">更多</button>
                </div>
                <p v-if="keysLoading" class="text-xs text-gray-500">正在读取 Key…</p>
                <p v-else-if="keysError" role="alert" class="text-xs text-red-600">{{ keysError }}，请刷新重试。</p>
                <p v-else-if="!keyOptions.length" class="text-xs text-amber-600">未找到绑定本分组的 API Key；请先在「API 密钥」创建，再回来刷新。</p>
                <p class="text-xs text-gray-500">仅列出当前登录管理员名下、绑定本分组的站内 API Key，用于验证检测配置归属；内部检测锁定账号，不经过普通请求换号。停用、过期或额度耗尽的 Key 不可选。不显示或复制密钥明文，不是系统管理接口的 Admin API Key。</p>
              </div>
            </section>
            <section class="form-section" aria-labelledby="answer-heading">
              <h3 id="answer-heading" class="section-heading"><span>03</span>{{ detectorName(detectorMode.detector) }}</h3>
              <p class="text-sm">沿用当前热门、活跃账号优先和覆盖轮换；普通用户流量优先，管理员实际调用补充。忙碌时顺延，每轮固定同一账号，不拼接其他账号的回答。</p>
              <template v-if="detectorMode.detector === 'candy-v1'">
                <p class="mt-2 text-sm">每轮只问一道内置糖果题。要求只返回最终整数，经字符规范化和去首尾空白后，完整答案为 21 才通过。答错立即记为未通过，不重抽、不重试答案。</p>
                <p class="mt-2 text-xs text-gray-500">只反映当前档位该题是否答对，不是模型身份认证或整体能力证明。门槛为 1 时一次答错即转备用。一次正常检测只需一次模型请求。</p>
              </template>
              <template v-else>
                <p class="mt-2 text-sm">同一账号每轮只完成 1 道动态多语言数字题，收到一条回答后立即评分。按候选第一名与配置型号比较；单样本无校准置信概率，不使用原三样本概率门槛。</p>
                <p class="mt-2 text-xs text-gray-500">候选第一名不符合预期型号计为未通过。回答无法评分或固定账号最终采样失败，按原保护规则计数，客户监控显示无法判定；参考库未覆盖或评分异常不计入降智。</p>
              </template>
              <p class="mt-2 text-xs text-amber-600">临时网络故障、短期限流和中断仅重试原题，整轮最多额外重试 10 次，保留原账号和并发名额。明确拒绝、参数错误或失去资格即停止。备用至少等待 20 分钟后，沿用原模型、档位、协议和 Key，以当前检测方式复测；未通过按 30 / 40 / 50 分钟退避。</p>
            </section>
            <p class="config-footnote">检测仍经所配置管理员 API Key 正常调用并计入自用成本。时间和重试预算充足时，180 秒未收到正文或未完成正文中断 240 秒可重试原题。已完整回答不重抽，切换方式不重判历史、不解除已有保护。</p>
          </div>
          <div v-if="!adding && draft.version" class="panel history-panel">
            <div class="mb-4 flex flex-wrap items-center justify-between gap-3"><div><h2 class="font-semibold text-gray-900 dark:text-white">最近 7 天记录</h2><p class="text-xs text-gray-500">{{ draft.model }} · 点击记录查看检测回答</p></div><div class="flex gap-2"><button class="btn-secondary" :disabled="busy || dirty || !draft.version || !draft.api_key_id || keySelectionBlocked" @click="run">{{ running ? '已排队…' : '立即检测' }}</button><button class="btn-secondary" :disabled="historyLoading" @click="loadHistory()">刷新</button></div></div>
            <div v-if="!history.length" class="rounded-lg bg-gray-50 px-4 py-8 text-center text-sm text-gray-400 dark:bg-dark-800">暂无已检测记录</div>
            <div v-else class="space-y-2">
              <button v-for="record in history" :key="record.id" class="history-row" @click="detail = record">
                <span class="min-w-0 flex-1">
                  <span><b class="status-badge" :class="statusClass(record.status)">{{ record.config?.detector === 'candy-v1' ? (record.status === 'normal' ? '糖果通过' : record.status === 'degraded' ? '糖果未通过' : '无法判定 / 错误') : record.config?.detector === 'dubias-v1' ? statusLabels[record.status] : '历史旧方案' }}</b><span class="ml-3 text-xs text-gray-500">{{ formatTime(record.checked_at) }}</span><span class="ml-3 break-all text-xs">{{ accountLabel(record) }}</span><span v-if="record.config?.detector === 'dubias-v1' && record.config.reasoning_effort" class="ml-3 text-xs text-gray-500">检测档位 {{ record.config.reasoning_effort }}</span></span>
                  <span v-if="record.status === 'degraded' && record.fingerprint?.reason" class="mt-1 block break-words text-xs text-amber-700 dark:text-amber-300">{{ intelligenceReason(record) }}</span>
                  <span v-if="record.status === 'error'" class="mt-1 block break-words text-xs text-red-600 dark:text-red-400">{{ intelligenceReason(record) }}</span>
                </span>
                <span class="text-xs text-gray-500">{{ (record.duration_ms / 1000).toFixed(1) }}s <span class="ml-2 text-gray-400">记录 #{{ record.id }}</span></span>
              </button>
            </div>
            <button v-if="hasMore" class="btn-secondary mt-3" :disabled="historyLoading" @click="loadMore">加载更早记录</button>
          </div>
        </section>
        <div v-else class="rounded-2xl border border-dashed border-gray-300 p-12 text-center text-sm text-gray-400 dark:border-dark-700 lg:col-start-2">请选择一个分组</div>
      </div>
    </div>
    <BaseDialog :show="!!detail" title="检测详情" width="wide" @close="detail = null">
      <div v-if="detail" class="space-y-4 text-sm">
        <p>{{ statusLabels[detail.status] }} · {{ formatTime(detail.checked_at) }} · {{ detail.duration_ms }}ms · 记录 #{{ detail.id }}</p>
        <p class="break-all">{{ accountLabel(detail, '固定被测账号') }}{{ detail.paused ? ' · 已转备用' : '' }}</p>
        <p v-if="detail.candy?.selection">选号依据 · {{ intelligenceSelection(detail.candy.selection) }}</p>
        <section v-if="detail.candy"><h3>糖果测试</h3><p>{{ intelligenceReason(detail) }}</p><p>最终答案：{{ detail.candy.answer || '未取得完整回答' }} · 要求：21</p><pre class="mt-2 whitespace-pre-wrap break-words">{{ detail.candy.sample.prompt }}</pre><p v-if="detail.candy.sample.request_id" class="break-all">请求号 {{ detail.candy.sample.request_id }}</p><p v-if="detail.candy.sample.retries?.length">本题已重试 {{ detail.candy.sample.retries.length }} 次</p></section>
        <p v-if="detail.fingerprint?.selection">选号依据 · {{ intelligenceSelection(detail.fingerprint.selection) }}</p>
        <section v-if="detail.status === 'error'"><h3>{{ detail.fingerprint ? '无法判定原因' : '检测错误' }}</h3><pre class="mt-2 whitespace-pre-wrap break-words rounded-lg bg-red-50 p-3 text-red-700 dark:bg-dark-800 dark:text-red-400">{{ intelligenceReason(detail) }}</pre></section>
        <section v-if="!detail.fingerprint && !detail.candy && (detail.answer || detail.status !== 'error')"><h3>模型答案（原文）</h3><pre class="mt-2 whitespace-pre-wrap break-words rounded-lg bg-gray-50 p-3 dark:bg-dark-800">{{ detail.answer || '无' }}</pre></section>
        <section v-if="detail.fingerprint">
          <h3>指纹评分</h3>
          <p>{{ intelligenceReason(detail) }} · 参考库 {{ detail.fingerprint.built_at }}</p>
          <p v-if="detail.fingerprint.sample_count === 1">单样本 · 按候选第一名判定 · 无校准置信概率</p>
          <p v-else>闭集概率 {{ detail.fingerprint.analysis?.probability == null ? '不可用' : (detail.fingerprint.analysis.probability * 100).toFixed(1) + '%' }}（不是身份认证概率）</p>
          <p class="mt-2 text-xs text-gray-500">合并指纹类别只能判定类别一致，不能区分其中的具体型号。</p>
          <DubiasPredictions class="my-3" :candidates="detail.fingerprint.analysis?.results" :ranking-only="detail.fingerprint.sample_count === 1" />
          <details v-for="(sample, index) in detail.fingerprint.samples" :key="index"><summary>采样 {{ index + 1 }}（要求 {{ sample.expected_count }} 个数字） · <span class="break-all">{{ accountLabel(sample) }}</span></summary><p class="sample-diagnostic mt-2">{{ sampleDiagnostic(detail.fingerprint, index) }}</p>
          <ol v-if="sample.retries?.length" class="mt-2 text-xs text-gray-500">
            <li v-for="(retry, i) in sample.retries" :key="i" class="break-all">第 {{ i + 1 }} 次请求{{ retryDiagnostic(retry) }}，等待 {{ (retry.delay_ms / 1000).toFixed(1) }} 秒后重试<span v-if="retry.request_id"> · {{ retry.request_id.startsWith('probe:') ? '本地追踪号' : '请求号' }} {{ retry.request_id }}</span></li>
          </ol>
          <p v-if="sample.request_id" class="break-all text-xs text-gray-500">{{ sample.request_id.startsWith('probe:') ? '本地追踪号' : sample.retries?.length ? '末次请求号' : '请求号' }} {{ sample.request_id }}</p><pre class="whitespace-pre-wrap break-words">{{ sample.prompt }}

{{ sample.answer_omitted ? '回答超过保存上限，已提交完整内容检测，未保存原文。' : sample.answer }}</pre></details><details class="mt-3"><summary>原始检测数据</summary><p class="text-xs text-gray-500">账号编号以名称代替，不修改保存的原文。</p><p>SDK {{ detail.fingerprint.sdk_revision }} · SHA256 {{ detail.fingerprint.data_sha256 }}</p><pre class="whitespace-pre-wrap break-words">{{ adminEvidence(detail) }}</pre></details></section>
        <section v-if="detail.config"><h3>实际配置快照</h3><p class="my-2 text-gray-500">{{ detectorName(detail.config.detector) }} · {{ detail.config.model }} · {{ detail.config.reasoning_effort }} · {{ detail.config.protocol }} · 每 {{ detail.config.interval_minutes }} 分钟 · 超时 {{ detail.config.timeout_seconds }} 秒</p></section>
      </div>
    </BaseDialog>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { onBeforeRouteLeave } from 'vue-router'
import AppLayout from '@/components/layout/AppLayout.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import IntelligenceSchedulePanel from './IntelligenceSchedulePanel.vue'
import IntelligenceRecoveryPanel from './IntelligenceRecoveryPanel.vue'
import IntelligenceDegradedPanel from './IntelligenceDegradedPanel.vue'
import { statusLabels } from '@/features/channel-monitor-v2-cards/presentation'
import DubiasPredictions from '@/features/channel-monitor-v2-cards/DubiasPredictions.vue'
import { accountLabel, adminEvidence, intelligenceReason, intelligenceSelection, retryDiagnostic, sampleDiagnostic } from './intelligenceDiagnostics'
import { addIntelligenceModel, deleteIntelligenceModel, getIntelligenceConfigs, getIntelligenceHistory, runIntelligenceCheck, saveIntelligenceConfig, saveIntelligencePauseThreshold, saveIntelligenceDetectorMode, type IntelligenceDetector, type IntelligenceDetectorMode, type IntelligenceConfig, type IntelligenceRecord, getIntelligenceKeyOptions, type IntelligenceKeyOption } from '@/api/intelligence'
import { getAll } from '@/api/admin/groups'
import type { AdminGroup } from '@/types'
import { formatIntelligenceModelLabel, intelligenceCaption, detectorName } from '@/features/channel-monitor-v2-cards/constants'

const groups = ref<AdminGroup[]>([])
const view = ref<'groups' | 'recovery' | 'degraded' | 'schedule'>('groups')
const selected = ref<AdminGroup | null>(null)
const configs = ref<IntelligenceConfig[]>([])
const defaults = ref<IntelligenceConfig | null>(null)
const draft = ref<IntelligenceConfig | null>(null)
const adding = ref(false)
const deleting = ref(false)
const detectorMode = ref<IntelligenceDetectorMode>({ detector: 'dubias-v1', version: 0 })
const detectorDraft = ref<IntelligenceDetector>('dubias-v1')
const savingMode = ref(false), modeError = ref('')
const maxModels = ref(8)
const pauseThreshold = ref<number | null>(null)
const pauseThresholdDraft = ref<number | string>('')
const maxPauseThreshold = ref(0)
const savingPauseThreshold = ref(false)
const pauseThresholdError = ref('')
const pauseThresholdDirty = computed(() => pauseThreshold.value !== null && pauseThresholdDraft.value !== pauseThreshold.value)
const validPauseThreshold = computed(() => {
  const count = pauseThresholdDraft.value
  return typeof count === 'number' && Number.isInteger(count) && count >= 1 && count <= maxPauseThreshold.value ? count : null
})
const publicModelLabel = computed(() => formatIntelligenceModelLabel(draft.value ?? undefined))
const history = ref<IntelligenceRecord[]>([])
const hasMore = ref(false)
const search = ref('')
const error = ref('')
const notice = ref('')
const saving = ref(false)
const running = ref(false)
const busy = computed(() => saving.value || running.value || deleting.value)
const historyLoading = ref(false)
const detail = ref<IntelligenceRecord | null>(null)
const keyOptions = ref<IntelligenceKeyOption[]>([])
const keySearch = ref('')
const keysLoading = ref(false)
const keysError = ref('')
const keysHasMore = ref(false)
let keysPage = 0
let keysAppliedSearch = ''
let keysGeneration = 0
let keysAbort: AbortController | undefined
const keySelectionBlocked = computed(() => {
  const id = draft.value?.api_key_id
  if (!id) return !!draft.value?.enabled
  return keysLoading.value || !!keysError.value || keyOptions.value.some(key => key.id === id && !key.available)
})
const efforts = ['none', 'low', 'medium', 'high', 'xhigh'] as const
let disposed = false
let historyGeneration = 0
let expanded = false
let timer: ReturnType<typeof setInterval> | undefined
const filteredGroups = computed(() => groups.value.filter(g => !search.value.trim() || g.name.toLowerCase().includes(search.value.trim().toLowerCase()) || String(g.id).includes(search.value.trim())))
const groupConfigs = computed(() => configs.value.filter(c => c.group_id === selected.value?.id))
const modelOptions = computed(() => groupConfigs.value)
const input = computed(() => draft.value ? { ...draft.value, detector: detectorMode.value.detector, detector_version: detectorMode.value.version || undefined } : null)
const dirty = computed(() => {
  if (!input.value) return false
  if (adding.value) return true
  const saved = groupConfigs.value.find(c => c.probe_id === input.value?.probe_id)
  return !saved || JSON.stringify(input.value) !== JSON.stringify(saved)
})
const modelError = computed(() => {
  const name = draft.value?.model.trim()
  if (!name) return '请输入模型名称'
  if (groupConfigs.value.some(c => (adding.value || c.probe_id !== draft.value?.probe_id) && c.model.trim() === name)) {
    return '同一分组不能重复配置相同模型'
  }
  return ''
})
function keyLabel(key: IntelligenceKeyOption) {
  const quota = key.quota_remaining < 0 ? '不限额' : '剩余 $' + key.quota_remaining.toFixed(2)
  const expiry = key.expires_at ? '到期 ' + new Date(key.expires_at).toLocaleDateString() : '不过期'
  return key.name + ' · #' + key.id + ' · ' + (key.available ? quota + ' · ' + expiry : key.unavailable_reason || '不可用')
}
async function loadKeys(more = false) {
  if (!selected.value) return
  const groupID = selected.value.id
  const generation = ++keysGeneration
  keysAbort?.abort()
  keysAbort = new AbortController()
  const page = more ? keysPage + 1 : 1
  const search = more ? keysAppliedSearch : keySearch.value.trim()
  keysLoading.value = true; keysError.value = ''
  if (!more) { keyOptions.value = []; keysHasMore.value = false }
  try {
    const result = await getIntelligenceKeyOptions(groupID, page, search, keysAbort.signal)
    if (disposed || generation !== keysGeneration) return
    const items = (result.items || []).filter(key => key.group_id === groupID)
    const merged = more ? [...keyOptions.value, ...items] : items
    keyOptions.value = [...new Map(merged.map(key => [key.id, key])).values()]
    keysPage = result.page; keysHasMore.value = result.has_more; keysAppliedSearch = search
  } catch (e) {
    if (!disposed && generation === keysGeneration) keysError.value = message(e)
  } finally {
    if (generation === keysGeneration) keysLoading.value = false
  }
}
function clone(c: IntelligenceConfig, id: number): IntelligenceConfig {
  return { ...c, group_id: id, expected: [...c.expected] }
}
function message(e: unknown) {
  const x = e as { response?: { data?: { message?: string } }; message?: string }
  return x.response?.data?.message || x.message || '请求失败'
}
async function reload() {
  error.value = ''
  try {
    const [allGroups, cs] = await Promise.all([getAll(), getIntelligenceConfigs()])
    if (disposed) return
    const gs = allGroups.filter(group => group.status === 'active' && group.name.includes('不降智'))
    groups.value = gs; configs.value = cs.items || []; detectorMode.value = cs.detector_mode || { detector: cs.defaults.detector || 'dubias-v1', version: 0 }; detectorDraft.value = detectorMode.value.detector; defaults.value = cs.defaults
    maxModels.value = cs.max_models_per_group ?? 8
    pauseThreshold.value = cs.pause_threshold ?? null
    pauseThresholdDraft.value = cs.pause_threshold ?? ''
    maxPauseThreshold.value = cs.max_pause_threshold ?? 0
    if (gs[0]) selectGroup(gs[0])
  } catch (e) { if (!disposed) error.value = message(e) }
}
async function saveDetectorMode() {
 if (savingMode.value || detectorDraft.value === detectorMode.value.detector || busy.value || dirty.value) return
 savingMode.value = true; modeError.value = ''
 const groupID = selected.value?.id, probeID = draft.value?.probe_id
 try {
  const saved = await saveIntelligenceDetectorMode({ detector: detectorDraft.value, version: detectorMode.value.version })
  const result = await getIntelligenceConfigs()
  if (disposed) return
  detectorMode.value = saved; detectorDraft.value = saved.detector
  configs.value = result.items; defaults.value = result.defaults
  const existing = configs.value.find(c => c.group_id === groupID && (c.probe_id ?? 0) === (probeID ?? 0))
  if (existing) { editModel(existing); await loadHistory() }
  notice.value = '全部检测已切换为' + detectorName(saved.detector) + '；现有账号保护保持。'
 } catch (e) { if (!disposed) modeError.value = message(e) }
 finally { savingMode.value = false }
}
async function savePauseThreshold() {
  const count = validPauseThreshold.value
  if (!pauseThresholdDirty.value || count === null || savingPauseThreshold.value) return
  savingPauseThreshold.value = true
  pauseThresholdError.value = ''
  notice.value = ''
  try {
    const saved = await saveIntelligencePauseThreshold(count)
    if (disposed) return
    pauseThreshold.value = saved.pause_threshold
    pauseThresholdDraft.value = saved.pause_threshold
    notice.value = `备用门槛已保存为连续 ${saved.pause_threshold} 次降智。`
  } catch (e) {
    if (!disposed) pauseThresholdError.value = message(e)
  } finally {
    savingPauseThreshold.value = false
  }
}
function selectGroup(g: AdminGroup) {
  if (busy.value || !defaults.value) return
  if (selected.value?.id === g.id) return
  if (dirty.value && !window.confirm('当前配置未保存，确定切换分组吗？')) return
  selected.value = g
  editModel(groupConfigs.value[0] || defaults.value)
  keyOptions.value = []; keySearch.value = ''; keysPage = 0; keysHasMore.value = false
  void loadKeys()
  void loadHistory()
}
function editModel(model: IntelligenceConfig, isNew = false) {
  if (!selected.value) return
  adding.value = isNew
  draft.value = clone(model, selected.value.id)
  historyGeneration++
  history.value = []
  hasMore.value = false
  historyLoading.value = false
  detail.value = null
  notice.value = ''
  error.value = ''
}
function selectModel(model: IntelligenceConfig) {
  if (busy.value || (!adding.value && draft.value?.probe_id === model.probe_id)) return
  if (dirty.value && !window.confirm('当前配置未保存，确定切换模型吗？')) return
  editModel(model)
  void loadHistory()
}
function startModel() {
  const template = draft.value || groupConfigs.value[0] || defaults.value
  if (busy.value || adding.value || !template || groupConfigs.value.length >= maxModels.value) return
  if (dirty.value && !window.confirm('当前配置未保存，确定切换模型吗？')) return
  editModel({ ...template, probe_id: undefined, model: '', enabled: false, version: 0 }, true)
}
function cancelModel() {
  const saved = groupConfigs.value[0] || defaults.value
  if (saved) selectModel(saved)
}
async function save() {
  if (!input.value || busy.value || keySelectionBlocked.value || modelError.value) return
  saving.value = true; error.value = ''
  try {
    const saveConfig = adding.value || !input.value.version ? addIntelligenceModel : saveIntelligenceConfig
    const saved = await saveConfig(clone(input.value, input.value.group_id))
    if (disposed) return
    configs.value = [...configs.value.filter(v => v.group_id !== saved.group_id || v.probe_id !== saved.probe_id), saved]
      .sort((a, b) => a.group_id - b.group_id || (a.probe_id ?? 0) - (b.probe_id ?? 0))
    const added = adding.value
    adding.value = false
    draft.value = clone(saved, saved.group_id)
    notice.value = '配置已保存；实际运行间隔为 ' + saved.interval_minutes + ' 分钟。'
    if (added) void loadHistory()
  } catch (e) { if (!disposed) error.value = message(e) }
  finally { saving.value = false }
}
async function removeModel() {
  const current = draft.value
  if (busy.value || !current?.version || !window.confirm('确定移除此模型的检测配置？')) return
  deleting.value = true
  error.value = ''
  try {
    await deleteIntelligenceModel(current.group_id, current.probe_id ?? 0, current.version)
    if (disposed) return
    configs.value = configs.value.filter(c => c.group_id !== current.group_id || c.probe_id !== current.probe_id)
    const next = groupConfigs.value[0] || defaults.value
    if (next) editModel(next)
    notice.value = '检测模型已移除。'
    void loadHistory()
  } catch (e) { if (!disposed) error.value = message(e) }
  finally { deleting.value = false }
}
async function run() {
  if (!selected.value || dirty.value || busy.value || !draft.value?.version || !draft.value.api_key_id || keySelectionBlocked.value) return
  running.value = true; error.value = ''
  try {
    const probeId = draft.value.probe_id
    await (probeId ? runIntelligenceCheck(selected.value.id, probeId) : runIntelligenceCheck(selected.value.id))
    if (disposed) return
    notice.value = '检测已提交，完成后显示真实结果；页面每 15 秒刷新首页记录。请勿重复提交。'
    await loadHistory()
  } catch (e) { if (!disposed) error.value = message(e) }
  finally { running.value = false }
}
async function loadHistory(before = 0) {
  if (!selected.value || adding.value || !draft.value?.version) return
  const generation = ++historyGeneration
  const groupID = selected.value.id
  historyLoading.value = true
  if (!before) expanded = false
  try {
    const probeId = draft.value?.probe_id
    const result = await (probeId ? getIntelligenceHistory(groupID, before, probeId) : getIntelligenceHistory(groupID, before))
    if (disposed || generation !== historyGeneration) return
    history.value = before ? [...history.value, ...(result.items || [])] : result.items || []
    hasMore.value = result.has_more
    expanded = !!before
  } catch (e) { if (!disposed && generation === historyGeneration) error.value = message(e) }
  finally { if (generation === historyGeneration) historyLoading.value = false }
}
function loadMore() {
  const last = history.value.at(-1)
  if (last && !historyLoading.value) void loadHistory(last.id)
}
function statusClass(s: IntelligenceRecord['status']) { return s === 'normal' ? 'status-normal' : s === 'degraded' ? 'status-degraded' : 'status-error' }
function formatTime(s: string) { return new Date(s).toLocaleString() }
const hasUnsavedChanges = computed(() => dirty.value || saving.value || deleting.value || pauseThresholdDirty.value || savingPauseThreshold.value || savingMode.value || detectorDraft.value !== detectorMode.value.detector)
function beforeUnload(e: BeforeUnloadEvent) {
  if (hasUnsavedChanges.value) { e.preventDefault(); e.returnValue = '' }
}
onBeforeRouteLeave(() => !hasUnsavedChanges.value || window.confirm('配置尚未保存，确定离开吗？'))
onMounted(() => {
  void reload()
  window.addEventListener('beforeunload', beforeUnload)
  timer = setInterval(() => { if (!historyLoading.value && !expanded) void loadHistory() }, 15000)
})
onUnmounted(() => {
  disposed = true; historyGeneration++; keysGeneration++; keysAbort?.abort()
  if (timer) clearInterval(timer)
  window.removeEventListener('beforeunload', beforeUnload)
})
</script>

<style scoped>
.intelligence-page { --ic-panel: #fff; --ic-control: #f8fafc; --ic-line: #e2e8f0; --ic-text: #1e293b; --ic-muted: #64748b; --ic-accent: #4f46e5; --ic-tint: #eef2ff; color: var(--ic-text); }
.dark .intelligence-page { --ic-panel: #141b2a; --ic-control: #0f1726; --ic-line: #2b3548; --ic-text: #e2e8f0; --ic-muted: #94a3b8; --ic-accent: #a5b4fc; --ic-tint: #202940; color-scheme: dark; }
.panel { min-width: 0; border: 1px solid var(--ic-line); border-radius: 1rem; background: var(--ic-panel); box-shadow: 0 2px 6px #00000004; }
.public-preview { display: grid; gap: .4rem; border: 1px solid var(--ic-line); border-left: 3px solid var(--ic-accent); border-radius: .75rem; padding: 1rem 1.25rem; background: var(--ic-panel); }
.preview-label { color: var(--ic-muted); font-size: .75rem; }
.preview-caption { color: var(--ic-accent); font-size: .875rem; font-weight: 600; overflow-wrap: anywhere; }
.preview-note, .config-footnote { color: var(--ic-muted); font-size: .75rem; line-height: 1.7; }
.group-sidebar { padding: 1rem; }
.group-list { max-height: 620px; }
.group-option { display: flex; width: 100%; align-items: center; justify-content: space-between; border: 1px solid transparent; border-radius: .625rem; padding: .75rem; text-align: left; font-size: .875rem; transition: background .15s; }
.group-option[aria-pressed="true"] { border-color: var(--ic-line); background: var(--ic-tint); color: var(--ic-accent); font-weight: 600; }
.config-heading { padding: 1.25rem 1.5rem; border-bottom: 1px solid var(--ic-line); }
.model-option { display: inline-flex; align-items: center; gap: .5rem; min-width: 0; max-width: 100%; border: 1px solid var(--ic-line); border-radius: .625rem; padding: .45rem .65rem; font-size: .75rem; text-align: left; }
.model-option[aria-pressed="true"], .model-option-active { background: var(--ic-tint); color: var(--ic-accent); font-weight: 600; }
.save-button { min-height: 2.5rem; border-radius: .625rem; background: #4f46e5; padding: .625rem 1.25rem; font-size: .875rem; font-weight: 600; color: #fff; }
.save-button:hover:not(:disabled) { background: #4338ca; }
.form-section { padding: 1.25rem 1.5rem; border-bottom: 1px solid var(--ic-line); }
.section-heading { display: flex; gap: .625rem; align-items: center; margin-bottom: 1rem; font-size: .875rem; font-weight: 600; }
.section-heading > span { display: inline-flex; align-items: center; justify-content: center; width: 1.5rem; height: 1.5rem; border-radius: .4rem; background: var(--ic-tint); color: var(--ic-accent); font-size: .65rem; font-variant-numeric: tabular-nums; }
.auto-detection { display: flex; align-items: center; gap: .75rem; margin-bottom: 1.25rem; border-radius: .625rem; background: var(--ic-control); padding: .875rem 1rem; font-size: .875rem; }
.auto-detection input { width: 1rem; height: 1rem; accent-color: #6366f1; }
.auto-detection b { display: block; margin-bottom: .2rem; font-weight: 500; }
.field { min-width: 0; display: flex; flex-direction: column; gap: .5rem; font-size: .875rem; }
.field > span { font-size: .75rem; font-weight: 500; color: var(--ic-muted); }
.field em { font-style: normal; font-weight: 400; }
.control, .field input, .field select, .field textarea { min-width: 0; width: 100%; border: 1px solid var(--ic-line); border-radius: .625rem; background: var(--ic-control); padding: .65rem .8rem; color: var(--ic-text); outline: none; font-size: .875rem; line-height: 1.5; transition: border-color .15s, box-shadow .15s; }
.control { width: auto; }
.group-sidebar > .control { width: 100%; }
.control:focus, .field input:focus, .field select:focus, .field textarea:focus { border-color: #818cf8; box-shadow: 0 0 0 3px #818cf820; }
.field textarea { resize: vertical; line-height: 1.8; }
.prompt-field textarea { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
.config-footnote { padding: 1rem 1.5rem; }
.history-panel { padding: 1.25rem 1.5rem; }
.history-row { display: flex; flex-wrap: wrap; width: 100%; align-items: center; justify-content: space-between; gap: .5rem; border: 1px solid var(--ic-line); border-radius: .625rem; padding: .75rem; text-align: left; }
.history-row:hover { background: var(--ic-control); }
.status-badge { display: inline-block; border-radius: .375rem; padding: .2rem .5rem; font-size: .75rem; font-weight: 500; }
.status-normal { color: #047857; background: #10b98115; }
.status-degraded { color: #b45309; background: #f59e0b15; }
.status-error { color: #dc2626; background: #ef444415; }
.dark .status-normal { color: #6ee7b7; }
.dark .status-degraded { color: #fcd34d; }
.dark .status-error { color: #fca5a5; }
.btn-secondary { white-space: nowrap; border: 1px solid var(--ic-line); border-radius: .625rem; background: var(--ic-panel); padding: .5rem .875rem; font-size: .75rem; color: var(--ic-text); }
.btn-secondary:hover:not(:disabled) { background: var(--ic-control); border-color: var(--ic-muted); }
button:focus-visible, .auto-detection input:focus-visible { outline: 2px solid #818cf8; outline-offset: 3px; }
button:disabled, .field select:disabled { cursor: not-allowed; opacity: .45; }
@media (min-width: 1024px) { .group-sidebar { position: sticky; top: 1.5rem; } }
@media (max-width: 639px) { .group-list { max-height: 180px; } .config-heading, .form-section, .history-panel { padding: 1rem; } .config-footnote { padding: .875rem 1rem; } }
</style>
