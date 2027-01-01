<template>
  <section class="card p-6">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div><h2 class="text-lg font-semibold text-gray-900 dark:text-white">{{ t('userMenu.title') }}</h2><p class="mt-1 text-sm text-gray-500">{{ t('userMenu.hint') }}</p></div>
      <button type="button" class="btn btn-secondary" :aria-expanded="expanded" @click="expanded = !expanded">{{ t('userMenu.configure') }}</button>
    </div>
    <div v-if="expanded" class="mt-5 space-y-4">
      <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
        <label v-for="item in userMenuOptions" :key="item.id" class="flex items-center gap-3 rounded-lg border border-gray-200 p-3 dark:border-dark-700">
          <input type="checkbox" :checked="item.fixed || !modelValue.includes(item.id)" :disabled="item.fixed" :data-menu-id="item.id" :data-menu-path="item.path" @change="toggle(item.id, ($event.target as HTMLInputElement).checked)" />
          <span class="text-sm">{{ item.label }}</span>
          <span v-if="item.fixed" class="ml-auto text-xs text-gray-500">{{ t('userMenu.required') }}</span>
        </label>
      </div>
      <div class="flex flex-wrap items-center justify-between gap-3"><p class="text-xs text-gray-500">{{ t('userMenu.saveHint') }}</p><button type="button" class="btn btn-secondary btn-sm" @click="$emit('update:modelValue', [])">{{ t('userMenu.restore') }}</button></div>
    </div>
  </section>
</template>
<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useUserMenuOptions } from '@/composables/useUserMenuOptions'
const props = defineProps<{ modelValue: string[] }>()
const emit = defineEmits<{ 'update:modelValue': [value: string[]] }>()
const { t } = useI18n()
const userMenuOptions = useUserMenuOptions()
const expanded = ref(false)
function toggle(id: string, visible: boolean) {
  const hidden = new Set(props.modelValue)
  if (visible) hidden.delete(id)
  else hidden.add(id)
  emit('update:modelValue', [...hidden].sort())
}
</script>
