<template>
  <section class="schedule space-y-4" aria-labelledby="schedule-heading" :aria-busy="loading">
    <header class="flex flex-wrap items-center justify-between gap-3">
      <div>
        <h2 id="schedule-heading" class="font-semibold">检测调度</h2>
        <p class="muted mt-1">仅读取已保存的配置。查看和刷新不会触发检测，也不会改变顺序。</p>
      </div>
      <button type="button" class="inline-flex items-center gap-2" :disabled="loading || !current" @click="load()">
        <Icon name="refresh" size="sm" />{{ loading ? '读取中…' : '刷新' }}
      </button>
    </header>
    <div v-if="available.length" class="flex flex-wrap gap-4">
      <label>分组
        <select v-model="groupId" aria-label="调度分组">
          <option v-for="group in available" :key="group.id" :value="group.id">{{ group.name }}</option>
        </select>
      </label>
      <label>检测模型与协议
        <select v-model="probeId" aria-label="调度模型">
          <option v-for="item in models" :key="item.probe_id ?? 0" :value="item.probe_id ?? 0">{{ item.model }} · {{ item.protocol }}</option>
        </select>
      </label>
    </div>
    <p v-else class="muted">暂无已保存的分组检测配置。</p>
    <p v-if="error" role="alert" class="text-sm text-red-600">{{ error }}</p>
    <p v-else-if="loading" role="status" class="muted">正在读取本组调度…</p>
    <template v-else-if="snapshot">
      <div class="summary flex flex-wrap items-center justify-between gap-3">
        <div>
          <p v-if="!snapshot.enabled" class="font-medium text-amber-600">自动检测未启用，仅预览候选顺序</p>
          <p v-else-if="snapshot.items.length" class="font-medium">下轮首选：{{ snapshot.items[0].account_name?.trim() || '账号名称不可用' }}</p>
          <p v-else>当前无候选账号</p>
          <p class="muted mt-1">{{ snapshot.items.length }} 个候选 · 每 {{ snapshot.interval_minutes }} 分钟一轮 · 覆盖目标 {{ snapshot.coverage_minutes }} 分钟<span v-if="snapshot.items.length * snapshot.interval_minutes > snapshot.coverage_minutes"> · 按当前间隔轮完至少 {{ snapshot.items.length * snapshot.interval_minutes }} 分钟</span></p>
        </div>
        <span class="muted">更新于 {{ formatTime(snapshot.server_time) }}</span>
      </div>
      <p class="muted">只统计本分组、模型、协议的成功请求，不区分档位。先看近 5 分钟的活跃人数、会话数和成功次数，再看近 45 分钟的记录。普通用户优先，管理员数据不与用户数据相加。</p>
      <div class="overflow-x-auto">
        <table aria-label="下轮检测优先级">
          <thead><tr><th>下轮优先级</th><th>账号名</th><th>活跃排名</th><th>活跃人数</th><th>活跃对话</th><th>成功请求<br>5 / 45 分钟</th><th>上次检测</th><th>排序依据</th></tr></thead>
          <tbody>
            <tr v-for="row in snapshot.items" :key="row.rotation_position" :class="{ first: row.rotation_position === 1 }">
              <td>{{ row.rotation_position }}</td>
              <th scope="row" class="name">{{ row.account_name?.trim() || '账号名称不可用' }}<small>{{ rotationAudience(row.audience) }}</small></th>
              <td>{{ row.activity_rank || '—' }}</td><td>{{ row.active_users ?? 0 }}</td><td>{{ row.active_conversations ?? 0 }}</td>
              <td>{{ row.recent_successful_requests ?? 0 }} / {{ row.successes ?? 0 }}</td>
              <td>{{ row.last_checked_at ? formatTime(row.last_checked_at) : '暂无记录' }}</td><td>{{ rotationReason(row.reason) }}</td>
            </tr>
            <tr v-if="!snapshot.items.length"><td class="muted text-center" colspan="8">该分组和模型暂无符合检测条件的账号。</td></tr>
          </tbody>
        </table>
      </div>
      <p class="muted">优先让所有账号轮到，名额有余才加测热门账号。候选多于名额时，轮完一遍会超过 {{ snapshot.coverage_minutes }} 分钟。实际执行还要检查并发和账号状态，忙碌时先测下一个，保留被跳过账号的优先级。</p>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import Icon from '@/components/icons/Icon.vue'
import { getIntelligenceSchedule, type IntelligenceConfig, type IntelligenceSchedule } from '@/api/intelligence'
import { rotationAudience, rotationReason } from './intelligenceDiagnostics'

const props = defineProps<{
  groups: Array<{ id: number; name: string }>
  configs: IntelligenceConfig[]
  initialGroup?: number
  initialProbe?: number
}>()
const available = computed(() => props.groups.filter(g => props.configs.some(c => c.group_id === g.id && c.version > 0)))
const groupId = ref(props.initialGroup)
const probeId = ref(props.initialProbe ?? 0)
const models = computed(() => props.configs.filter(c => c.group_id === groupId.value && c.version > 0))
const current = computed(() => models.value.find(c => (c.probe_id ?? 0) === probeId.value))
const snapshot = ref<IntelligenceSchedule | null>(null)
const loading = ref(false)
const error = ref('')
let controller: AbortController | undefined
const formatTime = (value: string) => new Date(value).toLocaleString('zh-CN', { hour12: false })
watch(available, list => {
  if (list.length && !list.some(g => g.id === groupId.value)) groupId.value = list[0].id
}, { immediate: true })
watch(models, list => {
  if (!list.some(c => (c.probe_id ?? 0) === probeId.value)) probeId.value = list[0]?.probe_id ?? 0
}, { immediate: true })
async function load() {
  controller?.abort()
  snapshot.value = null
  error.value = ''
  const config = current.value
  if (!config) { loading.value = false; return }
  const request = new AbortController()
  controller = request
  loading.value = true
  try {
    const result = await getIntelligenceSchedule(config.group_id, config.probe_id ?? 0, request.signal)
    if (request.signal.aborted) return
    if (result.model !== config.model || result.protocol !== config.protocol) {
      error.value = '检测配置已变更，请重新加载页面。'
      return
    }
    snapshot.value = result
  } catch {
    if (!request.signal.aborted) error.value = '无法读取检测调度，请稍后刷新。'
  } finally {
    if (!request.signal.aborted) loading.value = false
  }
}
watch(current, () => { void load() }, { immediate: true })
onUnmounted(() => controller?.abort())
</script>

<style scoped>
.schedule { border: 1px solid var(--ic-line); border-radius: 1rem; padding: 1.25rem; color: var(--ic-text); background: var(--ic-panel); font-size: .875rem; }
.muted, small { color: var(--ic-muted); font-size: .8rem; line-height: 1.7; }
small { display: block; font-weight: 400; }
label { display: grid; gap: .4rem; min-width: 0; }
select, button { border: 1px solid var(--ic-line); border-radius: .625rem; background: var(--ic-control); padding: .55rem .85rem; max-width: 100%; }
button:disabled { opacity: .55; }
.summary { padding: .9rem 1rem; border-radius: .65rem; background: var(--ic-control); }
table { width: 100%; text-align: left; white-space: nowrap; font-variant-numeric: tabular-nums; }
th, td { padding: .8rem .7rem; border-bottom: 1px solid var(--ic-line); }
thead th { color: var(--ic-muted); font-size: .8rem; font-weight: 500; }
.name { min-width: 8rem; max-width: 16rem; white-space: normal; overflow-wrap: anywhere; }
.first { background: #10b9810e; }
.first td:first-child { font-weight: 700; color: #059669; }
</style>
