<template>
  <section v-if="items.length" class="card overflow-hidden" data-testid="usage-monitor-attention">
    <div class="flex flex-wrap items-start justify-between gap-3 border-b border-gray-100 px-5 py-4 dark:border-dark-700">
      <div>
        <h2 class="text-sm font-semibold text-gray-900 dark:text-white">{{ t('admin.usageMonitor.attentionTitle') }}</h2>
        <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.attentionSummary') }}</p>
      </div>
      <div class="flex flex-wrap items-center gap-1.5 text-xs">
        <span v-if="overCount" class="rounded-full bg-red-50 px-2 py-1 font-medium text-red-700 dark:bg-red-950/40 dark:text-red-200">{{ t('admin.usageMonitor.statusOver') }} {{ overCount }}</span>
        <span v-if="nearCount" class="rounded-full bg-amber-50 px-2 py-1 font-medium text-amber-700 dark:bg-amber-950/40 dark:text-amber-200">{{ t('admin.usageMonitor.statusNear') }} {{ nearCount }}</span>
        <span v-if="missingCount" class="rounded-full bg-gray-100 px-2 py-1 font-medium text-gray-600 dark:bg-dark-700 dark:text-gray-300">{{ t('admin.usageMonitor.statusMissing') }} {{ missingCount }}</span>
      </div>
    </div>
    <ul>
      <li v-for="item in visibleItems" :key="item.id" class="border-t border-gray-100 first:border-t-0 dark:border-dark-700">
        <button
          type="button"
          class="flex w-full items-start gap-3 px-5 py-3 text-left text-sm hover:bg-gray-50 focus:outline-none focus:ring-2 focus:ring-inset focus:ring-primary-500 dark:hover:bg-dark-800"
          :data-testid="`attention-${item.id}`"
          @click="emit('open', targetId(item))"
        >
          <span class="mt-1 h-2.5 w-2.5 shrink-0 rounded-full" :class="dot(item.tone)"></span>
          <span class="min-w-0 break-all text-gray-900 dark:text-white">{{ line(item) }}</span>
        </button>
      </li>
    </ul>
    <button
      v-if="items.length > visibleLimit"
      type="button"
      class="w-full border-t border-gray-100 px-5 py-3 text-left text-xs font-medium text-primary-600 hover:bg-gray-50 dark:border-dark-700 dark:text-primary-300 dark:hover:bg-dark-800"
      @click="showAll = !showAll"
    >
      {{ showAll ? t('admin.usageMonitor.collapse') : t('admin.usageMonitor.expand') }}
    </button>
  </section>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { UsageMonitorUser } from '@/api/admin/usageMonitor'
import type { AttentionItem } from './usageMonitorBoard'

const props = defineProps<{
  items: AttentionItem[]
  users: UsageMonitorUser[]
}>()

const emit = defineEmits<{
  open: [targetId: string]
}>()

const { t } = useI18n()
const showAll = ref(false)
const visibleLimit = 6
const visibleItems = computed(() => showAll.value ? props.items : props.items.slice(0, visibleLimit))
const overCount = computed(() => props.items.filter((item) => item.tone === 'over').length)
const nearCount = computed(() => props.items.filter((item) => item.tone === 'near').length)
const missingCount = computed(() => props.items.filter((item) => item.tone === 'missing').length)

function targetId(item: AttentionItem): string {
  if (item.kind === 'person') return `usage-monitor-user-${item.userId}`
  return `usage-monitor-parent-${item.accountId}`
}

function emailFor(userId: number): string {
  return props.users.find((user) => user.id === userId)?.email || `#${userId}`
}

function purposeLabel(purpose: string): string {
  const key = `admin.usageMonitor.purposes.${purpose}`
  const text = t(key)
  return text === key ? purpose : text
}

function unit(purpose: string): string {
  return purpose === 'experiment' ? t('admin.usageMonitor.yuanUnit') : t('admin.usageMonitor.pointUnit')
}

function line(item: AttentionItem): string {
  if (item.kind === 'account') {
    if (item.reason === 'downgrade') {
      return t('admin.usageMonitor.attentionAccountDowngrade', {
        name: item.name,
        from: item.fromTier || '-',
        to: item.toTier || '-',
      })
    }
    if (item.reason === 'spike') {
      return t('admin.usageMonitor.attentionAccountSpike', {
        name: item.name,
        before: item.beforeUsed || '',
        after: item.afterUsed || '',
        count: item.pendingCount ?? 0,
      })
    }
    if (item.reason === 'missing') return t('admin.usageMonitor.attentionAccountMissing', { name: item.name })
    return t('admin.usageMonitor.attentionAccountHigh', { name: item.name, percent: item.percent || '' })
  }
  const email = emailFor(item.userId)
  const purpose = item.label || purposeLabel(item.purpose)
  if (item.tone === 'missing') return t('admin.usageMonitor.attentionMissing', { email, purpose })
  const key = item.tone === 'over' ? 'admin.usageMonitor.attentionOver' : 'admin.usageMonitor.attentionNear'
  return t(key, { email, purpose, used: item.used, cap: item.cap, unit: unit(item.purpose) })
}

function dot(tone: AttentionItem['tone']): string {
  if (tone === 'over') return 'bg-red-500'
  if (tone === 'near') return 'bg-amber-500'
  return 'bg-gray-400'
}
</script>
