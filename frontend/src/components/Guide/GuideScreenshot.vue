<script setup lang="ts">
import { computed } from 'vue'

const props = defineProps<{
  src: string
  alt: string
  caption: string
  capturedAt: string
  width: number
  height: number
}>()
defineEmits<{ preview: [image: { src: string; alt: string }] }>()
const captureTime = computed(() => new Intl.DateTimeFormat('sv-SE', {
  timeZone: 'Asia/Shanghai', year: 'numeric', month: '2-digit', day: '2-digit',
  hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false,
}).format(new Date(props.capturedAt)))
</script>

<template>
  <figure class="screenshot">
    <figcaption><strong>{{ caption }}</strong><time :datetime="capturedAt">北京时间 {{ captureTime }}</time></figcaption>
    <button type="button" class="screenshot-image" :aria-label="'放大查看：' + alt" @click="$emit('preview', { src, alt })">
      <img :src="src" :alt="alt" :width="width" :height="height" loading="lazy" decoding="async">
      <span class="screenshot-zoom" aria-hidden="true">↗ 点击放大</span>
    </button>
    <p class="screenshot-note">真实界面截图 · 红框为操作位置 · 敏感信息已遮挡</p>
  </figure>
</template>

<style scoped>
.screenshot{margin:24px 0 0;min-width:0}.screenshot figcaption{display:flex;align-items:baseline;justify-content:space-between;flex-wrap:wrap;gap:6px 20px;margin-bottom:10px;line-height:1.6}.screenshot figcaption strong{font-size:13px;font-weight:650;color:#db4343}.screenshot time{font-size:10px;color:var(--g-muted);margin-left:auto;font-variant-numeric:tabular-nums}.screenshot-image{position:relative;display:block;width:100%;border:1px solid var(--g-border);border-radius:12px;padding:0;overflow:hidden;background:#172333;cursor:zoom-in}.screenshot-image img{display:block;width:100%;height:auto}.screenshot-zoom{position:absolute;right:10px;bottom:10px;padding:3px 8px;border:1px solid #ffffff20;border-radius:5px;background:#142332df;color:#f0f5ff;font-size:10px;pointer-events:none}.screenshot-note{margin:8px 0 0;font-size:10px;color:var(--g-muted)}.screenshot-image:focus-visible{outline:3px solid var(--g-accent);outline-offset:4px}@media(max-width:640px){.screenshot{margin-top:20px}.screenshot figcaption strong{font-size:12px}.screenshot time{font-size:9px}.screenshot-zoom{font-size:9px;right:7px;bottom:7px}}
</style>
