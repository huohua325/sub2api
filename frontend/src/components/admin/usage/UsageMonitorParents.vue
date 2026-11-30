<template>
  <section class="space-y-4">
    <h2 class="text-base font-semibold text-gray-900 dark:text-white">{{ t('admin.usageMonitor.parentsTitle') }}</h2>
    <p v-if="parents.length === 0" class="card px-5 py-8 text-sm text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.noParents') }}</p>
    <article
      v-for="parent in parents"
      :id="`usage-monitor-parent-${parent.account_id}`"
      :key="parent.account_id"
      class="card overflow-hidden"
      :data-testid="`parent-${parent.account_id}`"
    >
      <div class="flex items-start justify-between gap-4 border-b border-gray-100 px-5 py-4 dark:border-dark-700">
        <div class="min-w-0">
          <div class="flex flex-wrap items-center gap-2">
            <h3 class="text-lg font-semibold text-gray-900 dark:text-white">{{ parent.name }}</h3>
            <span
              v-if="parent.subscription_tier"
              class="inline-flex items-center rounded-full bg-gray-100 px-2.5 py-0.5 text-xs font-medium text-gray-700 dark:bg-dark-700 dark:text-gray-200"
              :data-testid="`parent-tier-${parent.account_id}`"
            >
              {{ t('admin.usageMonitor.subscriptionTierLabel') }}: {{ parent.subscription_tier }}
            </span>
          </div>
          <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
            {{ purposeLabel(parent.purpose) }}
            <template v-if="parent.inactive"> · {{ t('admin.usageMonitor.stoppedScheduling') }}</template>
          </p>
          <p class="mt-3 text-sm text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.rechargeTitle') }}</p>
          <p class="mt-1 text-2xl font-semibold tabular-nums text-gray-900 dark:text-white" :data-testid="`recharge-card-${parent.account_id}`">
            {{ countdownText(parent.official_reset_at) }}
          </p>
          <p v-if="parent.official_reset_at" class="mt-1 text-sm tabular-nums text-gray-500 dark:text-gray-400">
            {{ formatDateTime(parent.official_reset_at) }}
          </p>
          <div class="mt-3 flex flex-wrap items-center gap-2">
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              :data-testid="`resync-subscription-${parent.account_id}`"
              @click="openResync(parent)"
            >
              {{ t('admin.usageMonitor.resyncButton') }}
            </button>
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              :data-testid="`quota-audit-${parent.account_id}`"
              @click="openAudit(parent)"
            >
              {{ t('admin.usageMonitor.auditButton') }}
            </button>
          </div>
        </div>
        <div class="text-right">
          <p class="text-sm text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.officialUsed') }}</p>
          <p class="text-4xl font-semibold tabular-nums leading-none text-gray-900 dark:text-white" :class="isChanged(parent.account_id) ? 'text-amber-700 dark:text-amber-300' : ''">
            <span data-testid="official-used">{{ parent.official_used_percent ?? '' }}</span><span v-if="parent.official_used_percent != null">%</span>
          </p>
          <p v-if="parent.official_remaining_percent != null" class="mt-2 text-sm tabular-nums text-gray-500 dark:text-gray-400">
            {{ t('admin.usageMonitor.officialRemaining') }} {{ parent.official_remaining_percent }}%
          </p>
          <p v-if="parent.official_used_percent == null" class="mt-2 text-sm text-gray-500 dark:text-gray-400" data-testid="no-official-reading">
            {{ t('admin.usageMonitor.noReading') }}
          </p>
        </div>
      </div>

      <div class="space-y-4 px-5 py-4">
        <div
          v-if="parent.subscription_alert"
          class="rounded-lg border border-red-200 bg-red-50 px-4 py-3 text-sm text-red-900 dark:border-red-800/60 dark:bg-red-950/40 dark:text-red-200"
          :data-testid="`parent-downgrade-alert-${parent.account_id}`"
          role="alert"
        >
          <p class="font-semibold">{{ t('admin.usageMonitor.downgradeBannerTitle') }}</p>
          <p class="mt-1">
            {{
              t('admin.usageMonitor.downgradeBannerDetail', {
                from: parent.subscription_alert.last_paid_tier || '-',
                to: parent.subscription_alert.current_tier || '-',
                reason: parent.subscription_alert.downgrade_reason || '-',
              })
            }}
          </p>
        </div>

        <div
          v-if="parent.meter_anomaly"
          class="rounded-lg border border-amber-300 bg-amber-50 px-4 py-3 text-sm text-amber-950 dark:border-amber-700/60 dark:bg-amber-950/40 dark:text-amber-200"
          :data-testid="`parent-spike-alert-${parent.account_id}`"
          role="alert"
        >
          <p class="font-semibold">{{ t('admin.usageMonitor.spikeBannerTitle') }}</p>
          <p class="mt-1">
            {{
              t('admin.usageMonitor.spikeBannerDetail', {
                before: parent.meter_anomaly.before_used,
                after: parent.meter_anomaly.after_used,
                delta: parent.meter_anomaly.delta,
                count: parent.meter_anomaly.pending_count,
              })
            }}
          </p>
        </div>

        <div v-if="parent.official_used_percent != null" class="h-2 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
          <div class="h-full rounded-full bg-primary-500" :style="{ width: barWidth(parent.official_used_percent) }"></div>
        </div>

        <div class="space-y-1 text-sm text-gray-600 dark:text-gray-300">
          <p class="flex flex-wrap gap-x-6 gap-y-1">
            <span><span data-testid="class-gateway-cost">{{ t('admin.usageMonitor.classGatewayYuan') }} {{ parent.gateway_actual_cost }}</span> {{ t('admin.usageMonitor.yuanUnit') }}</span>
            <span v-if="parent.point_budget">{{ t('admin.usageMonitor.personCap') }} {{ parent.point_budget }} {{ t('admin.usageMonitor.pointUnit') }}</span>
          </p>
          <p v-if="parent.official_observed_at" class="text-gray-600 dark:text-gray-300">
            {{ t('admin.usageMonitor.observedAt') }} {{ formatDateTime(parent.official_observed_at) }}
          </p>
        </div>

        <div class="divide-y divide-gray-100 dark:divide-dark-700">
          <div v-for="row in parent.users" :key="row.user_id" class="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-4 py-3">
            <div class="min-w-0">
              <p class="break-all text-sm font-medium text-gray-900 dark:text-white">{{ emailFor(row.user_id) }}</p>
              <p v-if="nameFor(row.user_id)" class="mt-0.5 text-sm text-gray-500 dark:text-gray-400">{{ nameFor(row.user_id) }}</p>
              <div class="mt-2 h-1.5 overflow-hidden rounded-full bg-gray-100 dark:bg-dark-700">
                <div class="h-full rounded-full bg-primary-400" :style="{ width: row.ledger_points != null ? shareWidth(parent.point_budget ?? null, row.ledger_points) : shareWidth(parent.official_used_percent, row.observed_share) }"></div>
              </div>
            </div>
            <div class="text-right">
              <template v-if="row.ledger_points != null">
                <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.personalAttribution') }}</p>
                <p class="text-lg font-semibold tabular-nums text-gray-900 dark:text-white" :data-testid="`parent-ledger-points-${row.user_id}`">{{ row.ledger_points }} {{ t('admin.usageMonitor.pointUnit') }}</p>
                <p v-if="row.ledger_status === 'partial'" class="text-xs text-amber-700 dark:text-amber-300">{{ t('admin.usageMonitor.uncertainEstimate') }}</p>
                <p v-else-if="row.ledger_status === 'pending'" class="text-xs text-gray-500">{{ t('admin.usageMonitor.statusPending') }}</p>
              </template>
              <p v-else-if="row.ledger_status === 'error'" class="text-sm text-red-600">{{ t('admin.usageMonitor.statusUnavailable') }}</p>
              <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.feeShareEstimate') }}</p>
              <p class="text-sm tabular-nums text-gray-500 dark:text-gray-400">
                <span :data-testid="`observed-share-${row.user_id}`">{{ row.observed_share ?? '' }}</span><span v-if="row.observed_share">%</span>
              </p>
              <p class="text-sm tabular-nums text-gray-500 dark:text-gray-400">
                <span v-if="isZeroShare(row.observed_share)" :data-testid="`observed-cost-${row.user_id}`">{{ row.gateway_actual_cost }}</span>
                <span v-else>{{ row.gateway_actual_cost }}</span>
                <span v-if="row.gateway_actual_cost"> {{ t('admin.usageMonitor.yuanUnit') }}</span>
              </p>
            </div>
          </div>
          <div v-if="parent.hidden_user_actual_cost && !/^0+(?:\.0+)?$/.test(parent.hidden_user_actual_cost.trim())" class="flex items-center justify-between gap-4 py-3 text-sm">
            <span class="text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.hiddenUsers') }}</span>
            <span class="tabular-nums text-gray-900 dark:text-white" data-testid="hidden-cost">{{ parent.hidden_user_actual_cost }}</span>
          </div>
        </div>
      </div>
    </article>

    <BaseDialog
      :show="resyncTarget !== null"
      :title="t('admin.usageMonitor.resyncModalTitle')"
      width="normal"
      @close="closeResync"
    >
      <div v-if="resyncTarget" class="space-y-4">
        <p class="text-sm font-medium text-gray-900 dark:text-white">
          {{ resyncTarget.name }} (#{{ resyncTarget.account_id }})
        </p>
        <p class="text-sm text-gray-600 dark:text-gray-300">{{ t('admin.usageMonitor.resyncModalHint') }}</p>
        <label class="flex items-start gap-2.5 text-sm text-gray-700 dark:text-gray-200">
          <input
            v-model="resyncResetMeter"
            type="checkbox"
            class="mt-1 h-4 w-4 rounded border-gray-300 text-primary-600 focus:ring-primary-500"
            data-testid="resync-reset-meter"
            :disabled="resyncSaving"
          />
          <span>{{ t('admin.usageMonitor.resyncResetMeterLabel') }}</span>
        </label>
        <label class="block">
          <span class="text-sm font-medium text-gray-700 dark:text-gray-200">{{ t('admin.usageMonitor.resyncNoteLabel') }}</span>
          <textarea
            v-model="resyncNote"
            class="input mt-1 w-full"
            rows="3"
            maxlength="500"
            :placeholder="t('admin.usageMonitor.resyncNotePlaceholder')"
            data-testid="resync-note"
            :disabled="resyncSaving"
          />
        </label>
        <p v-if="resyncError" class="text-sm text-red-600 dark:text-red-400" role="alert" data-testid="resync-error">{{ resyncError }}</p>
        <p v-if="resyncStatus" class="text-sm text-green-700 dark:text-green-400" data-testid="resync-status">{{ resyncStatus }}</p>
      </div>
      <template #footer>
        <div class="flex justify-end gap-3">
          <button type="button" class="btn btn-secondary" :disabled="resyncSaving" @click="closeResync">
            {{ t('admin.usageMonitor.closeModal') }}
          </button>
          <button
            type="button"
            class="btn btn-primary"
            data-testid="resync-confirm-btn"
            :disabled="resyncSaving"
            @click="submitResync"
          >
            {{ resyncSaving ? t('admin.usageMonitor.resyncRunning') : t('admin.usageMonitor.resyncConfirm') }}
          </button>
        </div>
      </template>
    </BaseDialog>

    <BaseDialog
      :show="auditTarget !== null"
      :title="t('admin.usageMonitor.auditModalTitle')"
      width="wide"
      @close="closeAudit"
    >
      <div v-if="auditTarget" class="space-y-4">
        <div class="flex flex-wrap items-center justify-between gap-3">
          <p class="text-sm font-medium text-gray-900 dark:text-white">
            {{ auditTarget.name }} (#{{ auditTarget.account_id }})
          </p>
          <div class="flex items-center gap-2">
            <label class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.usageMonitor.auditRangeLabel') }}</label>
            <select
              v-model.number="auditDays"
              class="input py-1 text-sm"
              data-testid="audit-days-select"
              :disabled="auditLoading || auditApplying"
              @change="runAuditPreview"
            >
              <option v-for="d in [3, 7, 14, 30]" :key="d" :value="d">
                {{ t('admin.usageMonitor.auditRangeDays', { days: d }) }}
              </option>
            </select>
            <button
              type="button"
              class="btn btn-secondary btn-sm"
              :disabled="auditLoading || auditApplying"
              @click="runAuditPreview"
            >
              {{ t('admin.usageMonitor.auditScan') }}
            </button>
          </div>
        </div>

        <p class="text-sm text-gray-600 dark:text-gray-300">{{ t('admin.usageMonitor.auditModalHint') }}</p>

        <p v-if="auditLoading" class="text-sm text-gray-500 dark:text-gray-400" data-testid="audit-loading">
          {{ t('admin.usageMonitor.auditScanning') }}
        </p>

        <template v-else-if="auditPreview">
          <p
            v-if="auditPreview.episode_count === 0"
            class="rounded-lg bg-gray-50 px-4 py-3 text-sm text-gray-700 dark:bg-dark-800 dark:text-gray-300"
            data-testid="audit-empty"
          >
            {{ t('admin.usageMonitor.auditEmpty', { days: auditDays }) }}
          </p>
          <div v-else class="space-y-3" data-testid="audit-results">
            <p class="rounded-lg border border-amber-200 bg-amber-50 px-4 py-3 text-sm text-amber-950 dark:border-amber-800/60 dark:bg-amber-950/40 dark:text-amber-200">
              {{
                t('admin.usageMonitor.auditSummary', {
                  episodes: auditPreview.episode_count,
                  entries: auditPreview.entry_count,
                  total: auditPreview.total_credit,
                  corrected: auditPreview.already_corrected_count,
                  pending: auditPreview.pending_entry_count,
                  pendingCredit: auditPreview.pending_credit,
                })
              }}
            </p>
            <ul class="divide-y divide-gray-100 rounded-lg border border-gray-200 text-xs dark:divide-dark-700 dark:border-dark-700">
              <li v-for="ep in auditPreview.plan.episodes" :key="ep.id" class="px-3 py-2 text-gray-700 dark:text-gray-200">
                {{
                  t('admin.usageMonitor.auditEpisodeLine', {
                    before: ep.high.used,
                    after: ep.recovery.used,
                    count: ep.entries.length,
                    credit: ep.credit,
                    reason: ep.reason || 'recovery',
                  })
                }}
                <span class="ml-2 text-gray-500">{{ formatDateTime(ep.recovery.observed_at) }}</span>
              </li>
            </ul>
            <p
              v-if="auditPreview.pending_entry_count === 0"
              class="text-sm text-green-700 dark:text-green-400"
              data-testid="audit-all-corrected"
            >
              {{ t('admin.usageMonitor.auditAllCorrected') }}
            </p>
            <label v-else class="block">
              <span class="text-sm font-medium text-gray-700 dark:text-gray-200">{{ t('admin.usageMonitor.auditNoteLabel') }}</span>
              <textarea
                v-model="auditNote"
                class="input mt-1 w-full"
                rows="2"
                maxlength="2000"
                :placeholder="t('admin.usageMonitor.auditNotePlaceholder')"
                data-testid="audit-note"
                :disabled="auditApplying"
              />
            </label>
          </div>
          <p v-if="auditPreview.finding_count > 0" class="text-xs text-amber-700 dark:text-amber-300">
            {{ t('admin.usageMonitor.auditFindings', { count: auditPreview.finding_count }) }}
          </p>
        </template>

        <p v-if="auditError" class="text-sm text-red-600 dark:text-red-400" role="alert" data-testid="audit-error">{{ auditError }}</p>
        <p v-if="auditStatus" class="text-sm text-green-700 dark:text-green-400" data-testid="audit-status">{{ auditStatus }}</p>
      </div>
      <template #footer>
        <div class="flex justify-end gap-3">
          <button type="button" class="btn btn-secondary" :disabled="auditApplying" @click="closeAudit">
            {{ t('admin.usageMonitor.closeModal') }}
          </button>
          <button
            v-if="auditPreview && auditPreview.pending_entry_count > 0"
            type="button"
            class="btn btn-primary"
            data-testid="audit-apply-btn"
            :disabled="auditApplying || auditLoading"
            @click="submitAuditApply"
          >
            {{ auditApplying ? t('admin.usageMonitor.auditApplying') : t('admin.usageMonitor.auditApplyConfirm') }}
          </button>
        </div>
      </template>
    </BaseDialog>
  </section>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { formatDateTime } from '@/utils/format'
import {
  applyParentQuotaAudit,
  previewParentQuotaAudit,
  resyncParentSubscription,
  usageMonitorErrorText,
  type CodingQuotaAuditPreviewResult,
  type UsageMonitorParent,
  type UsageMonitorUser,
} from '@/api/admin/usageMonitor'
import { rechargeCountdownText } from './rechargeCountdownText'

const props = withDefaults(defineProps<{
  parents: UsageMonitorParent[]
  users?: UsageMonitorUser[]
  changedKeys?: string[]
  now?: number
}>(), {
  users: () => [],
  changedKeys: () => [],
  now: undefined,
})

const emit = defineEmits<{ changed: [] }>()

const { t } = useI18n()

const resyncTarget = ref<UsageMonitorParent | null>(null)
const resyncResetMeter = ref(true)
const resyncNote = ref('')
const resyncSaving = ref(false)
const resyncError = ref('')
const resyncStatus = ref('')

const auditTarget = ref<UsageMonitorParent | null>(null)
const auditDays = ref(7)
const auditLoading = ref(false)
const auditApplying = ref(false)
const auditPreview = ref<CodingQuotaAuditPreviewResult | null>(null)
const auditNote = ref('')
const auditError = ref('')
const auditStatus = ref('')

function openResync(parent: UsageMonitorParent) {
  resyncTarget.value = parent
  resyncResetMeter.value = true
  resyncNote.value = ''
  resyncError.value = ''
  resyncStatus.value = ''
}

function closeResync() {
  if (resyncSaving.value) return
  resyncTarget.value = null
}

async function submitResync() {
  if (!resyncTarget.value || resyncSaving.value) return
  const trimmed = resyncNote.value.trim()
  if (!trimmed) {
    resyncError.value = t('admin.usageMonitor.resyncNoteRequired')
    return
  }
  resyncSaving.value = true
  resyncError.value = ''
  resyncStatus.value = ''
  try {
    const res = await resyncParentSubscription(resyncTarget.value.account_id, {
      note: trimmed,
      confirm: true,
      reset_meter: resyncResetMeter.value,
    })
    resyncStatus.value = t('admin.usageMonitor.resyncSuccess', {
      tier: res.current_tier || '-',
      token: res.token_refreshed ? t('admin.usageMonitor.yesLabel') : t('admin.usageMonitor.noLabel'),
      used: res.meter_reset?.new_used ?? '-',
    })
    emit('changed')
  } catch (error) {
    resyncError.value = usageMonitorErrorText(error) || t('admin.usageMonitor.resyncFailed')
  } finally {
    resyncSaving.value = false
  }
}

function openAudit(parent: UsageMonitorParent) {
  auditTarget.value = parent
  auditDays.value = 7
  auditPreview.value = null
  auditNote.value = ''
  auditError.value = ''
  auditStatus.value = ''
  void runAuditPreview()
}

function closeAudit() {
  if (auditApplying.value) return
  auditTarget.value = null
}

async function runAuditPreview() {
  if (!auditTarget.value) return
  auditLoading.value = true
  auditError.value = ''
  auditStatus.value = ''
  try {
    auditPreview.value = await previewParentQuotaAudit(auditTarget.value.account_id, {
      days: auditDays.value,
      mode: 'all',
    })
  } catch (error) {
    auditError.value = usageMonitorErrorText(error) || t('admin.usageMonitor.auditFailed')
  } finally {
    auditLoading.value = false
  }
}

async function submitAuditApply() {
  if (!auditTarget.value || !auditPreview.value || auditApplying.value) return
  const trimmed = auditNote.value.trim()
  if (!trimmed) {
    auditError.value = t('admin.usageMonitor.auditNoteRequired')
    return
  }
  auditApplying.value = true
  auditError.value = ''
  auditStatus.value = ''
  try {
    const res = await applyParentQuotaAudit(auditTarget.value.account_id, {
      from: auditPreview.value.plan.from,
      to: auditPreview.value.plan.to,
      mode: auditPreview.value.mode,
      digest: auditPreview.value.digest,
      note: trimmed,
      confirm: true,
    })
    auditStatus.value = t('admin.usageMonitor.auditApplySuccess', { inserted: res.inserted_count })
    auditNote.value = ''
    emit('changed')
    await runAuditPreview()
  } catch (error) {
    auditError.value = usageMonitorErrorText(error) || t('admin.usageMonitor.auditFailed')
  } finally {
    auditApplying.value = false
  }
}

function purposeLabel(purpose: string): string {
  const key = `admin.usageMonitor.purposes.${purpose}`
  const text = t(key)
  return text === key ? purpose : text
}

function userFor(userId: number): UsageMonitorUser | undefined {
  return props.users.find((item) => item.id === userId)
}

function emailFor(userId: number): string {
  return userFor(userId)?.email || `#${userId}`
}

function nameFor(userId: number): string {
  const user = userFor(userId)
  if (!user?.username || user.username === user.email) return ''
  return user.username
}

function isZeroShare(share: string | null): boolean {
  return share === '0' || share === '0.0000'
}

function isChanged(accountId: number): boolean {
  return props.changedKeys.includes(`parent:${accountId}`)
}

function countdownText(value: string | null): string {
  return rechargeCountdownText(value, props.now ?? Date.now(), t)
}

function barWidth(value: string | null): string {
  if (!value) return '0%'
  const number = Number(value)
  if (!Number.isFinite(number) || number <= 0) return '0%'
  return `${Math.min(100, number)}%`
}

function shareWidth(total: string | null, share: string | null): string {
  if (!total || !share) return '0%'
  const whole = Number(total)
  const part = Number(share)
  if (!Number.isFinite(whole) || whole <= 0 || !Number.isFinite(part) || part <= 0) return '0%'
  return `${Math.min(100, (part / whole) * 100)}%`
}
</script>
