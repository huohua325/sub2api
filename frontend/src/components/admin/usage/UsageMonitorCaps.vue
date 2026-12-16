<template>
  <section class="card px-5 py-4">
    <div class="flex flex-wrap items-end justify-between gap-4">
      <div>
        <h2 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.usageMonitor.capsTitle') }}</h2>
        <p class="mt-1 max-w-2xl text-sm text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.capsHint') }}</p>
        <p class="mt-1 text-sm text-gray-500 dark:text-gray-400" data-testid="manual-topup-reserved">{{ t('admin.usageMonitor.capsManual') }}</p>
      </div>
      <button type="button" class="btn btn-primary" data-testid="cap-save" :disabled="saving" @click="ask">
        {{ saving ? t('admin.usageMonitor.capsSaving') : t('admin.usageMonitor.capsSave') }}
      </button>
    </div>
    <div class="mt-4 flex flex-wrap gap-6">
      <label class="block">
        <span class="text-sm text-gray-700 dark:text-gray-200">Codex</span>
        <span class="mt-1 flex items-center gap-2">
          <input v-model="openaiInput" type="text" inputmode="decimal" autocomplete="off" class="input h-9 w-28" data-testid="cap-openai" />
          <span class="text-sm text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.pointUnit') }}</span>
        </span>
      </label>
      <label class="block">
        <span class="text-sm text-gray-700 dark:text-gray-200">Grok</span>
        <span class="mt-1 flex items-center gap-2">
          <input v-model="grokInput" type="text" inputmode="decimal" autocomplete="off" class="input h-9 w-28" data-testid="cap-grok" />
          <span class="text-sm text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.pointUnit') }}</span>
        </span>
      </label>
      <label v-for="group in enabledIsolatedGroups" :key="group.group_id" class="block">
        <span class="text-sm text-gray-700 dark:text-gray-200">{{ group.name }}</span>
        <span class="mt-1 flex items-center gap-2">
          <input
            v-model="groupInputs[String(group.group_id)]"
            type="text"
            inputmode="decimal"
            autocomplete="off"
            class="input h-9 w-28"
            :data-testid="`cap-group-${group.group_id}`"
          />
          <span class="text-sm text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.pointUnit') }}</span>
        </span>
      </label>
    </div>
    <p v-if="localError" class="mt-3 text-sm text-red-600 dark:text-red-400" data-testid="cap-error">{{ localError }}</p>
    <p v-else-if="error" class="mt-3 text-sm text-red-600 dark:text-red-400" data-testid="cap-error">{{ error }}</p>
    <p v-else-if="status" class="mt-3 text-sm text-gray-700 dark:text-gray-300" data-testid="cap-status">{{ status }}</p>

    <div
      v-if="isolatedGroups && isolatedGroups.length > 0"
      class="mt-5 border-t border-gray-100 pt-4 dark:border-dark-700"
      data-testid="isolated-groups-section"
    >
      <h3 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.usageMonitor.isolatedGroupsTitle') }}</h3>
      <p class="mt-1 max-w-3xl text-xs text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.isolatedGroupsHint') }}</p>
      <div class="mt-3 flex flex-wrap gap-2">
        <div
          v-for="group in isolatedGroups"
          :key="group.group_id"
          class="flex items-center gap-2 rounded-lg border border-gray-200 bg-gray-50 px-3 py-2 text-xs dark:border-dark-600 dark:bg-dark-800"
          :data-testid="`isolated-group-${group.group_id}`"
        >
          <span class="font-medium text-gray-900 dark:text-white">{{ group.name }}</span>
          <span class="rounded bg-gray-200 px-1.5 py-0.5 text-[11px] text-gray-600 dark:bg-dark-700 dark:text-gray-300">
            {{ group.purpose === 'grok' ? 'Grok' : 'Codex' }}
          </span>
          <span
            class="rounded-full px-2 py-0.5 text-[11px] font-medium"
            :class="group.enabled
              ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-950/40 dark:text-emerald-300'
              : 'bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-gray-400'"
          >
            {{ group.enabled ? t('admin.usageMonitor.isolatedGroupsEnabled') : t('admin.usageMonitor.isolatedGroupsShared') }}
          </span>
          <button
            type="button"
            class="btn btn-secondary btn-sm"
            :data-testid="`isolated-group-toggle-${group.group_id}`"
            :disabled="togglingGroupId === group.group_id"
            @click="askToggle(group)"
          >
            {{ group.enabled ? t('admin.usageMonitor.isolatedGroupsDisable') : t('admin.usageMonitor.isolatedGroupsEnable') }}
          </button>
        </div>
      </div>
      <p v-if="isolatedError" class="mt-2 text-xs text-red-600 dark:text-red-400" data-testid="isolated-group-error">{{ isolatedError }}</p>
      <p v-else-if="isolatedStatus" class="mt-2 text-xs text-gray-700 dark:text-gray-300" data-testid="isolated-group-status">{{ isolatedStatus }}</p>
    </div>
  </section>

  <ConfirmDialog
    :show="confirmText !== ''"
    :title="t('admin.usageMonitor.confirmTitle')"
    :message="confirmText"
    @confirm="confirm"
    @cancel="confirmText = ''"
  />

  <ConfirmDialog
    :show="toggleConfirmText !== ''"
    :title="t('admin.usageMonitor.confirmTitle')"
    :message="toggleConfirmText"
    @confirm="confirmToggle"
    @cancel="cancelToggle"
  />
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import type { IsolatedCodingGroup } from '@/api/admin/usageMonitor'
import { parsePointCap } from './usageMonitorBoard'

const props = defineProps<{
  openai: string
  grok: string
  groupCaps?: Record<string, string>
  isolatedGroups?: IsolatedCodingGroup[]
  saving?: boolean
  togglingGroupId?: number | null
  status?: string
  error?: string
  isolatedStatus?: string
  isolatedError?: string
}>()

const emit = defineEmits<{
  save: [value: { openai: string; grok: string; groups?: Record<string, string> }]
  'toggle-isolated': [group: IsolatedCodingGroup, enabled: boolean]
}>()

const { t, locale } = useI18n()
const openaiInput = ref(props.openai)
const grokInput = ref(props.grok)
const groupInputs = ref<Record<string, string>>({})
const localError = ref('')
const confirmText = ref('')
const toggleConfirmText = ref('')
const dirty = ref(false)
let pending: { openai: string; grok: string; groups?: Record<string, string> } | null = null
let pendingToggle: { group: IsolatedCodingGroup; enabled: boolean } | null = null

const enabledIsolatedGroups = computed(() =>
  (props.isolatedGroups || []).filter((group) => group.enabled),
)

function baselineGroupCap(group: IsolatedCodingGroup): string {
  const key = String(group.group_id)
  const configured = props.groupCaps?.[key]?.trim()
  if (configured) return configured
  const fromGroup = group.point_budget?.trim()
  if (fromGroup) return fromGroup
  return group.purpose === 'grok' ? props.grok : props.openai
}

function syncGroupInputs(force = false) {
  const next = { ...groupInputs.value }
  for (const group of enabledIsolatedGroups.value) {
    const key = String(group.group_id)
    if (force || !dirty.value || next[key] === undefined) {
      next[key] = baselineGroupCap(group)
    }
  }
  groupInputs.value = next
}

syncGroupInputs(true)

watch(() => props.openai, (value) => { if (!dirty.value) openaiInput.value = value })
watch(() => props.grok, (value) => { if (!dirty.value) grokInput.value = value })
watch([() => props.groupCaps, enabledIsolatedGroups], () => { syncGroupInputs(false) }, { deep: true })
watch(() => props.saving, (now, prev) => {
  if (prev && !now && !props.error) {
    dirty.value = false
    openaiInput.value = props.openai
    grokInput.value = props.grok
    syncGroupInputs(true)
  }
})
watch([openaiInput, grokInput, groupInputs], () => {
  if (openaiInput.value !== props.openai || grokInput.value !== props.grok) {
    dirty.value = true
    return
  }
  for (const group of enabledIsolatedGroups.value) {
    const key = String(group.group_id)
    if ((groupInputs.value[key] ?? '') !== baselineGroupCap(group)) {
      dirty.value = true
      return
    }
  }
}, { deep: true })

function ask() {
  localError.value = ''
  const openai = parsePointCap(openaiInput.value)
  const grok = parsePointCap(grokInput.value)
  if (!openai || !grok) {
    localError.value = t('admin.usageMonitor.capsInvalid')
    return
  }
  const changes: string[] = []
  if (openai !== props.openai.trim()) {
    changes.push(t('admin.usageMonitor.capsChange', { purpose: 'Codex', old: props.openai, next: openai }))
  }
  if (grok !== props.grok.trim()) {
    changes.push(t('admin.usageMonitor.capsChange', { purpose: 'Grok', old: props.grok, next: grok }))
  }
  const nextGroups: Record<string, string> = { ...(props.groupCaps || {}) }
  for (const group of enabledIsolatedGroups.value) {
    const key = String(group.group_id)
    const parsed = parsePointCap(groupInputs.value[key] ?? '')
    if (!parsed) {
      localError.value = t('admin.usageMonitor.capsInvalid')
      return
    }
    const oldCap = baselineGroupCap(group)
    nextGroups[key] = parsed
    if (parsed !== oldCap.trim()) {
      changes.push(t('admin.usageMonitor.capsChange', { purpose: group.name, old: oldCap, next: parsed }))
    }
  }
  if (changes.length === 0) {
    localError.value = t('admin.usageMonitor.capsUnchanged')
    return
  }
  pending = Object.keys(nextGroups).length > 0
    ? { openai, grok, groups: nextGroups }
    : { openai, grok }
  const separator = String(locale.value || '').startsWith('zh') ? '，' : '; '
  confirmText.value = t('admin.usageMonitor.capsConfirm', { changes: changes.join(separator) })
}

function confirm() {
  const next = pending
  pending = null
  confirmText.value = ''
  if (!next) return
  emit('save', next)
}

function askToggle(group: IsolatedCodingGroup) {
  const nextEnabled = !group.enabled
  pendingToggle = { group, enabled: nextEnabled }
  const key = nextEnabled
    ? 'admin.usageMonitor.isolatedGroupsConfirmEnable'
    : 'admin.usageMonitor.isolatedGroupsConfirmDisable'
  toggleConfirmText.value = t(key, {
    name: group.name,
    purpose: group.purpose === 'grok' ? 'Grok' : 'Codex',
  })
}

function cancelToggle() {
  pendingToggle = null
  toggleConfirmText.value = ''
}

function confirmToggle() {
  const next = pendingToggle
  pendingToggle = null
  toggleConfirmText.value = ''
  if (!next) return
  emit('toggle-isolated', next.group, next.enabled)
}
</script>
