import type { UsageMonitorParent, UsageMonitorUser, UsageMonitorWallet } from '@/api/admin/usageMonitor'

// The monitor aggregates several durable ledgers. Refreshing every few seconds
// only repeats the same expensive read and makes a busy admin page compete with
// gateway traffic. Thirty seconds keeps the board live while leaving manual
// reload available for an immediate check.
export const USAGE_MONITOR_LIVE_MS = 30_000
const NEAR_RATIO = 0.8
const ACCOUNT_HIGH = 80

export type PurposeStatus = 'over' | 'near' | 'missing' | 'ok'

export type AttentionItem =
  | {
      id: string
      tone: 'over' | 'near' | 'missing'
      kind: 'person'
      userId: number
      purpose: string
      label?: string
      used: string
      cap: string
    }
  | {
      id: string
      tone: 'over' | 'near' | 'missing'
      kind: 'account'
      accountId: number
      name: string
      percent: string | null
      reason: 'missing' | 'high' | 'downgrade' | 'spike'
      fromTier?: string
      toTier?: string
      beforeUsed?: string
      afterUsed?: string
      pendingCount?: number
    }

export function readDecimal(value: string | null | undefined): number | null {
  if (value == null) return null
  const text = value.trim()
  if (!/^-?\d+(\.\d+)?$/.test(text)) return null
  const number = Number(text)
  return Number.isFinite(number) ? number : null
}

export function parsePointCap(raw: string): string | null {
  const text = raw.trim()
  if (!/^\d+(\.\d{1,4})?$/.test(text)) return null
  const number = Number(text)
  if (!Number.isFinite(number) || number <= 0 || number > 10000) return null
  return text
}

export function purposeStatus(wallet: UsageMonitorWallet | undefined): PurposeStatus {
  if (!wallet) return 'ok'
  if (wallet.blocked) return 'over'
  if (wallet.data_status === 'error' || wallet.data_status === 'partial' || wallet.data_status === 'pending') return 'missing'
  if (wallet.purpose === 'experiment') {
    const used = readDecimal(wallet.effective_used_amount)
    const limit = readDecimal(wallet.limit_amount)
    if (used != null && limit != null && limit >= 0 && used >= limit) return 'over'
    if (wallet.student_percent != null && wallet.student_percent >= 80) return 'near'
    return 'ok'
  }
  const points = readDecimal(wallet.official_points)
  const cap = readDecimal(wallet.point_budget)
  if (points != null && cap != null && cap > 0) {
    if (points >= cap) return 'over'
    if (points / cap >= NEAR_RATIO) return 'near'
    return 'ok'
  }
  if (wallet.student_percent == null) return 'missing'
  if (wallet.student_percent >= 80) return 'near'
  return 'ok'
}

export function worstStatus(user: UsageMonitorUser): PurposeStatus {
  const rank: Record<PurposeStatus, number> = { over: 0, near: 1, missing: 2, ok: 3 }
  let best: PurposeStatus = 'ok'
  for (const wallet of user.wallets) {
    const status = purposeStatus(wallet)
    if (rank[status] < rank[best]) best = status
  }
  return best
}

export function sortMonitorUsers(users: UsageMonitorUser[]): UsageMonitorUser[] {
  const rank: Record<PurposeStatus, number> = { over: 0, near: 1, missing: 2, ok: 3 }
  return [...users].sort((a, b) => {
    const status = rank[worstStatus(a)] - rank[worstStatus(b)]
    if (status !== 0) return status
    return a.email.localeCompare(b.email)
  })
}

export function accountShares(parents: UsageMonitorParent[], userId: number, purpose: string) {
  return parents
    .filter((parent) => parent.purpose === purpose)
    .flatMap((parent) => {
      const row = parent.users.find((item) => item.user_id === userId)
      if (!row) return []
      return [{
        accountId: parent.account_id,
        name: parent.name,
        share: row.ledger_status ? row.ledger_points ?? null : row.observed_share,
        cost: row.gateway_actual_cost,
      }]
    })
}

export function attentionItems(
  parents: UsageMonitorParent[],
  users: UsageMonitorUser[],
): AttentionItem[] {
  const items: AttentionItem[] = []
  for (const user of sortMonitorUsers(users)) {
    const orderedWallets = orderedUserWallets(user.wallets)
    for (const wallet of orderedWallets) {
      const status = purposeStatus(wallet)
      if (status === 'ok') continue
      items.push({
        id: `person-${user.id}-${wallet.purpose}`,
        tone: status,
        kind: 'person',
        userId: user.id,
        purpose: wallet.purpose,
        label: wallet.group_name,
        used: wallet.purpose === 'experiment' ? wallet.effective_used_amount : (wallet.official_points || ''),
        cap: wallet.purpose === 'experiment' ? wallet.limit_amount : (wallet.point_budget || ''),
      })
    }
  }
  for (const parent of parents) {
    if (parent.inactive) continue
    if (parent.subscription_alert) {
      items.push({
        id: `account-${parent.account_id}-downgrade`,
        tone: 'over',
        kind: 'account',
        accountId: parent.account_id,
        name: parent.name,
        percent: parent.official_used_percent,
        reason: 'downgrade',
        fromTier: parent.subscription_alert.last_paid_tier || '-',
        toTier: parent.subscription_alert.current_tier || '-',
      })
    }
    if (parent.meter_anomaly) {
      items.push({
        id: `account-${parent.account_id}-spike`,
        tone: 'over',
        kind: 'account',
        accountId: parent.account_id,
        name: parent.name,
        percent: parent.official_used_percent,
        reason: 'spike',
        beforeUsed: parent.meter_anomaly.before_used,
        afterUsed: parent.meter_anomaly.after_used,
        pendingCount: parent.meter_anomaly.pending_count,
      })
    }
    if (parent.official_used_percent == null) {
      items.push({
        id: `account-${parent.account_id}-missing`,
        tone: 'missing',
        kind: 'account',
        accountId: parent.account_id,
        name: parent.name,
        percent: null,
        reason: 'missing',
      })
      continue
    }
    const percent = readDecimal(parent.official_used_percent)
    if (percent != null && percent >= ACCOUNT_HIGH) {
      items.push({
        id: `account-${parent.account_id}-high`,
        tone: 'over',
        kind: 'account',
        accountId: parent.account_id,
        name: parent.name,
        percent: parent.official_used_percent,
        reason: 'high',
      })
    }
  }
  return items
}

export function changedMonitorKeys(
  previous: { parents: UsageMonitorParent[]; users: UsageMonitorUser[] } | null,
  next: { parents: UsageMonitorParent[]; users: UsageMonitorUser[] },
): string[] {
  if (!previous) return []
  const keys: string[] = []
  const prevParents = new Map(previous.parents.map((parent) => [parent.account_id, parent.official_used_percent]))
  for (const parent of next.parents) {
    if (prevParents.get(parent.account_id) !== parent.official_used_percent) {
      keys.push(`parent:${parent.account_id}`)
    }
  }
  const prevUsers = new Map(previous.users.map((user) => [user.id, user]))
  for (const user of next.users) {
    const before = prevUsers.get(user.id)
    const purposes = new Set<string>(['openai', 'grok', 'experiment'])
    for (const wallet of user.wallets) purposes.add(wallet.purpose)
    for (const wallet of before?.wallets || []) purposes.add(wallet.purpose)
    for (const purpose of purposes) {
      const oldWallet = before?.wallets.find((wallet) => wallet.purpose === purpose)
      const nextWallet = user.wallets.find((wallet) => wallet.purpose === purpose)
      const percentChanged = (oldWallet?.student_percent ?? null) !== (nextWallet?.student_percent ?? null)
      const pointsChanged = (oldWallet?.official_points ?? null) !== (nextWallet?.official_points ?? null)
      if (percentChanged || pointsChanged) keys.push(`${user.id}:${purpose}`)
    }
  }
  return keys
}

function orderedUserWallets(wallets: UsageMonitorWallet[]): UsageMonitorWallet[] {
  const rank = (purpose: string): number => {
    if (purpose === 'openai') return 0
    if (purpose.startsWith('group:')) return 1
    if (purpose === 'grok') return 2
    if (purpose === 'experiment') return 3
    return 4
  }
  return [...wallets].sort((a, b) => {
    const diff = rank(a.purpose) - rank(b.purpose)
    if (diff !== 0) return diff
    return (a.group_id ?? 0) - (b.group_id ?? 0) || a.purpose.localeCompare(b.purpose)
  })
}

export interface RechargeCountdown {
  passed: boolean
  days: number
  hours: number
  minutes: number
  seconds: number
}

export function purposeResetAt(_parents: UsageMonitorParent[], _purpose: string, walletReset: string | null | undefined): string | null {
  // The server already applies confirmed exceptional events to the personal
  // period. Matching parent clocks alone must never replace that decision.
  const personal = (walletReset || '').trim()
  return personal || null
}

export function rechargeCountdown(value: string | null | undefined, now = Date.now()): RechargeCountdown | null {
  if (!value) return null
  const time = Date.parse(value)
  if (Number.isNaN(time)) return null
  const ms = time - now
  if (ms <= 0) return { passed: true, days: 0, hours: 0, minutes: 0, seconds: 0 }
  const totalSeconds = Math.floor(ms / 1000)
  return {
    passed: false,
    days: Math.floor(totalSeconds / 86400),
    hours: Math.floor((totalSeconds % 86400) / 3600),
    minutes: Math.floor((totalSeconds % 3600) / 60),
    seconds: totalSeconds % 60,
  }
}

export function resetRemain(value: string | null | undefined, now = Date.now()): { kind: 'days' | 'hours' | 'soon' | 'passed'; amount: number } | null {
  if (!value) return null
  const time = Date.parse(value)
  if (Number.isNaN(time)) return null
  const ms = time - now
  if (ms <= 0) return { kind: 'passed', amount: 0 }
  const hours = Math.floor(ms / 3_600_000)
  if (hours < 1) return { kind: 'soon', amount: 0 }
  if (hours < 48) return { kind: 'hours', amount: hours }
  return { kind: 'days', amount: Math.floor(hours / 24) }
}
