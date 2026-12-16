<script setup lang="ts">
import { computed, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { getExperimentConcurrency, type ExperimentConcurrencyConfig } from '@/api/admin/users'
import Toggle from '@/components/common/Toggle.vue'

const props = defineProps<{ userId: number }>()
const { t } = useI18n()
const initial = shallowRef<ExperimentConcurrencyConfig>()
const enabled = shallowRef(false)
const maxActive = shallowRef(1)
const loading = shallowRef(true)
const failed = shallowRef(false)
let revision = 0

watch(() => props.userId, async (id, _, cleanup) => {
  const current = ++revision
  const controller = new AbortController()
  cleanup(() => { controller.abort(); revision++ })
  loading.value = true
  initial.value = undefined
  failed.value = false
  try {
    const config = await getExperimentConcurrency(id, controller.signal)
    if (current !== revision) return
    initial.value = config
    enabled.value = config.enabled
    maxActive.value = config.max_active
  } catch {
    if (!controller.signal.aborted) failed.value = true
  } finally {
    if (current === revision) loading.value = false
  }
}, { immediate: true })

const change = computed(() => {
  const saved = initial.value
  if (!saved) return
  // Revoking still requires a valid limit, even if the draft input was cleared.
  const limit = enabled.value ? maxActive.value : saved.max_active
  if (enabled.value === saved.enabled && limit === saved.max_active) return
  return { enabled: enabled.value, max_active: limit }
})
defineExpose({ change })
</script>

<template>
  <div data-testid="experiment-concurrency-control" :aria-busy="loading">
    <div>
      <div class="flex flex-wrap items-center gap-2">
        <label class="text-sm font-medium text-gray-700 dark:text-dark-200" for="experiment-limit">
          {{ t('admin.users.form.experimentConcurrency') }}
        </label>
        <Toggle v-if="initial" v-model="enabled" data-testid="experiment-async-enabled"
          :aria-label="t('admin.users.form.experimentConcurrencyEnabled')" />
      </div>
      <p v-if="failed" class="input-hint" role="alert">{{ t('admin.users.form.experimentConcurrencyFailed') }}</p>
      <p v-else-if="loading" class="input-hint">{{ t('common.loading') }}</p>
      <p v-else id="experiment-limit-hint" class="input-hint">
        {{ enabled ? t('admin.users.form.experimentConcurrencyHint') : t('admin.users.form.experimentConcurrencyOff') }}
      </p>
    </div>
    <input v-if="initial && enabled" id="experiment-limit" v-model.number="maxActive" type="number"
      min="1" max="1000" step="1" required class="input" aria-describedby="experiment-limit-hint"
      data-testid="experiment-concurrency-input" />
  </div>
</template>
