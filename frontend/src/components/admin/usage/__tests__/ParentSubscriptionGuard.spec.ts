import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import UsageMonitorParents from '../UsageMonitorParents.vue'
import type { UsageMonitorParent } from '@/api/admin/usageMonitor'

const api = vi.hoisted(() => ({
  resync: vi.fn(),
  previewAudit: vi.fn(),
  applyAudit: vi.fn(),
  listWeights: vi.fn(),
  setWeight: vi.fn(),
}))

vi.mock('@/api/admin/usageMonitor', async () => {
  const actual = await vi.importActual<typeof import('@/api/admin/usageMonitor')>('@/api/admin/usageMonitor')
  return {
    ...actual,
    resyncParentSubscription: api.resync,
    previewParentQuotaAudit: api.previewAudit,
    applyParentQuotaAudit: api.applyAudit,
    listParentPointWeights: api.listWeights,
    setParentPointWeight: api.setWeight,
  }
})

vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({ t: (key: string) => key }),
}))

function makeParent(overrides: Partial<UsageMonitorParent> = {}): UsageMonitorParent {
  return {
    account_id: 14,
    name: 'Grok Build milelab',
    platform: 'grok',
    purpose: 'grok',
    subscription_tier: 'free',
    subscription_alert: {
      last_paid_tier: 'supergrok_heavy',
      current_tier: 'free',
      downgraded_at: '2026-11-29T10:41:25Z',
      downgrade_reason: 'tier_downgraded: supergrok_heavy -> free',
    },
    meter_anomaly: {
      kind: 'subscription_spike_guard',
      reason: 'rate_explosion',
      account_id: 14,
      purpose: 'grok',
      before_used: '4.0000',
      after_used: '100.0000',
      delta: '96.0000',
      pending_count: 24,
      observed_at: '2026-11-29T10:41:25Z',
      window_end: '2026-12-04T08:00:00Z',
    },
    official_used_percent: '100',
    official_remaining_percent: '0',
    official_reset_at: '2026-12-04T08:00:00Z',
    official_observed_at: '2026-11-29T10:41:25Z',
    official_source: 'grok_billing',
    percent_from: 'snapshot',
    window_start: '2026-11-27T08:00:00Z',
    gateway_actual_cost: '12.50',
    snapshot_note: null,
    slope: null,
    users: [],
    hidden_user_actual_cost: '0',
    wallet_remaining_yuan: '0',
    oversubscribe: { numeric: false, wallet_points: null, remaining_official_percent: null },
    ...overrides,
  }
}

beforeEach(() => {
  api.resync.mockReset()
  api.previewAudit.mockReset()
  api.applyAudit.mockReset()
  api.listWeights.mockReset()
  api.setWeight.mockReset()
})

function mountParents(parents: UsageMonitorParent[]) {
  return mount(UsageMonitorParents, {
    props: { parents },
    global: {
      stubs: {
        teleport: true,
        Icon: true,
      },
    },
  })
}

describe('UsageMonitorParents subscription guard & audit flows', () => {
  it('renders tier badge, downgrade banner, and spike banner, and runs confirmed resync', async () => {
    api.resync.mockResolvedValueOnce({
      account_id: 14,
      account_name: 'Grok Build milelab',
      platform: 'grok',
      purpose: 'grok',
      previous_tier: 'free',
      current_tier: 'supergrok_plus',
      token_refreshed: true,
      rate_limit_cleared: true,
      meter_reset: {
        account_id: 14,
        purpose: 'grok',
        meter_existed: true,
        previous_used: '100.00000000',
        new_used: '0.00000000',
        calibration_started_at: '2026-11-30T04:00:00Z',
        unmetered_pending: 0,
      },
      resynced_at: '2026-11-30T04:00:00Z',
    })

    const w = mountParents([makeParent()])
    expect(w.get('[data-testid="parent-tier-14"]').text()).toContain('free')
    expect(w.find('[data-testid="parent-downgrade-alert-14"]').exists()).toBe(true)
    expect(w.find('[data-testid="parent-spike-alert-14"]').exists()).toBe(true)

    await w.get('[data-testid="resync-subscription-14"]').trigger('click')
    await w.get('[data-testid="resync-confirm-btn"]').trigger('click')
    expect(w.get('[data-testid="resync-error"]').text()).toBe('admin.usageMonitor.resyncNoteRequired')
    expect(api.resync).not.toHaveBeenCalled()

    await w.get('[data-testid="resync-note"]').setValue('Renewed to Super $100')
    await w.get('[data-testid="resync-confirm-btn"]').trigger('click')
    await flushPromises()

    expect(api.resync).toHaveBeenCalledWith(14, {
      note: 'Renewed to Super $100',
      confirm: true,
      reset_meter: true,
    })
    expect(w.find('[data-testid="resync-status"]').exists()).toBe(true)
    expect(w.emitted('changed')).toHaveLength(1)
    w.unmount()
  })

  it('previews anomaly audit, applies pinned digest, and disables apply once already corrected', async () => {
    const digest = 'a'.repeat(64)
    const basePlan = {
      algorithm: 'same-window-recovery-v1',
      account_id: 14,
      from: '2026-11-23T00:00:00Z',
      to: '2026-11-30T00:00:00Z',
      episodes: [
        {
          id: 'spike:abc',
          reason: 'rate_explosion',
          high: { id: 1, account_id: 14, purpose: 'grok', window_end: '2026-12-04T08:00:00Z', observed_at: '2026-11-29T08:00:00Z', used: '4', source: 'grok_billing', processed: true },
          drop: { id: 1, account_id: 14, purpose: 'grok', window_end: '2026-12-04T08:00:00Z', observed_at: '2026-11-29T08:00:00Z', used: '4', source: 'grok_billing', processed: true },
          recovery: { id: 2, account_id: 14, purpose: 'grok', window_end: '2026-12-04T08:00:00Z', observed_at: '2026-11-29T10:41:25Z', used: '100', source: 'grok_billing', processed: true },
          credit: '96.00000000',
          entries: [{ request_row_id: 77029, user_id: 9, purpose: 'grok', before_points: '96.00000000', delta: '-96.00000000' }],
        },
      ],
      review: [],
    }
    api.previewAudit
      .mockResolvedValueOnce({
        mode: 'all',
        digest,
        plan: basePlan,
        episode_count: 1,
        entry_count: 1,
        already_corrected_count: 0,
        pending_entry_count: 1,
        finding_count: 0,
        total_credit: '96.0000',
        pending_credit: '96.0000',
      })
      .mockResolvedValueOnce({
        mode: 'all',
        digest,
        plan: basePlan,
        episode_count: 1,
        entry_count: 1,
        already_corrected_count: 1,
        pending_entry_count: 0,
        finding_count: 0,
        total_credit: '96.0000',
        pending_credit: '0',
      })
    api.applyAudit.mockResolvedValueOnce({
      mode: 'all',
      digest,
      inserted_count: 1,
      episode_count: 1,
    })

    const w = mountParents([makeParent()])
    await w.get('[data-testid="quota-audit-14"]').trigger('click')
    await flushPromises()

    expect(api.previewAudit).toHaveBeenCalledWith(14, { days: 7, mode: 'all' })
    expect(w.find('[data-testid="audit-results"]').exists()).toBe(true)
    expect(w.find('[data-testid="audit-apply-btn"]').exists()).toBe(true)

    await w.get('[data-testid="audit-note"]').setValue('Confirmed downgrade spike')
    await w.get('[data-testid="audit-apply-btn"]').trigger('click')
    await flushPromises()

    expect(api.applyAudit).toHaveBeenCalledWith(14, {
      from: basePlan.from,
      to: basePlan.to,
      mode: 'all',
      digest,
      note: 'Confirmed downgrade spike',
      confirm: true,
    })
    expect(w.emitted('changed')).toHaveLength(1)
    expect(w.find('[data-testid="audit-all-corrected"]').exists()).toBe(true)
    expect(w.find('[data-testid="audit-apply-btn"]').exists()).toBe(false)
    w.unmount()
  })

  it('warns on unweighted OpenAI Plus parent and saves confirmed capacity weight', async () => {
    api.listWeights
      .mockResolvedValueOnce({
        account_id: 18,
        account_name: 'GPT plus 1 #1',
        platform: 'openai',
        purpose: 'openai',
        current_weight: '1',
        configured: false,
        items: [],
      })
      .mockResolvedValueOnce({
        account_id: 18,
        account_name: 'GPT plus 1 #1',
        platform: 'openai',
        purpose: 'openai',
        current_weight: '0.11',
        configured: true,
        effective_at: '2026-12-16T12:00:00Z',
        current_note: 'Recent Plus quota samples',
        items: [
          {
            id: 1,
            account_id: 18,
            purpose: 'openai',
            effective_at: '2026-12-16T12:00:00Z',
            point_weight: '0.11',
            actor: 'admin:2',
            note: 'Recent Plus quota samples',
            created_at: '2026-12-16T12:00:00Z',
          },
        ],
      })
    api.setWeight.mockResolvedValueOnce({
      account_id: 18,
      account_name: 'GPT plus 1 #1',
      platform: 'openai',
      purpose: 'openai',
      previous_weight: '1',
      current_weight: '0.11',
      record: {
        id: 1,
        account_id: 18,
        purpose: 'openai',
        effective_at: '2026-12-16T12:00:00Z',
        point_weight: '0.11',
        actor: 'admin:2',
        note: 'Recent Plus quota samples',
        created_at: '2026-12-16T12:00:00Z',
      },
    })

    const w = mountParents([
      makeParent({
        account_id: 18,
        name: 'GPT plus 1 #1',
        platform: 'openai',
        purpose: 'openai',
        subscription_tier: 'plus',
        subscription_alert: null,
        meter_anomaly: null,
        point_weight: '1',
        point_weight_configured: false,
        official_used_percent: '0',
        official_remaining_percent: '100',
      }),
    ])

    expect(w.find('[data-testid="parent-point-weight-18"]').exists()).toBe(true)
    expect(w.find('[data-testid="parent-unweighted-plus-18"]').exists()).toBe(true)

    await w.get('[data-testid="point-weight-btn-18"]').trigger('click')
    await flushPromises()
    expect(api.listWeights).toHaveBeenCalledWith(18)
    expect(w.find('[data-testid="point-weight-history-empty"]').exists()).toBe(true)
    const input = w.get<HTMLInputElement>('[data-testid="point-weight-input"]')
    expect(input.element.value).toBe('0.11')
    expect(api.setWeight).not.toHaveBeenCalled()

    await input.setValue('0.15')
    await w.get('[data-testid="point-weight-preset-0.11"]').trigger('click')
    await w.get('[data-testid="point-weight-save-btn"]').trigger('click')
    expect(w.get('[data-testid="point-weight-error"]').text()).toBe('admin.usageMonitor.pointWeightNoteRequired')
    expect(api.setWeight).not.toHaveBeenCalled()

    await w.get('[data-testid="point-weight-note"]').setValue('Recent Plus quota samples')
    await w.get('[data-testid="point-weight-save-btn"]').trigger('click')
    expect(w.get('[data-testid="point-weight-error"]').text()).toBe('admin.usageMonitor.pointWeightConfirmRequired')
    expect(api.setWeight).not.toHaveBeenCalled()

    await w.get('[data-testid="point-weight-confirm"]').setValue(true)
    await w.get('[data-testid="point-weight-save-btn"]').trigger('click')
    await flushPromises()

    expect(api.setWeight).toHaveBeenCalledWith(18, {
      point_weight: '0.11',
      note: 'Recent Plus quota samples',
      confirm: true,
    })
    expect(w.find('[data-testid="point-weight-status"]').exists()).toBe(true)
    expect(w.find('[data-testid="point-weight-history"]').exists()).toBe(true)
    expect(w.emitted('changed')).toHaveLength(1)
    w.unmount()
  })
})

