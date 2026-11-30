package service

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	// SubscriptionGuardExtraKey stores non-secret subscription tier continuity
	// and downgrade alert metadata in accounts.extra.
	SubscriptionGuardExtraKey = "subscription_guard"

	// SubscriptionSpikeGuardKind tags coding_quota_meters.anomaly_evidence rows
	// produced by the non-consumption jump circuit breaker (distinct from Codex
	// global reset detection).
	SubscriptionSpikeGuardKind = "subscription_spike_guard"

	subscriptionDowngradeAlertCooldown = 6 * time.Hour
	grok429TokenRefreshCooldown        = 15 * time.Minute
)

// CodingMeterAnomaly is a surfaced non-consumption spike circuit-breaker record
// from coding_quota_meters.anomaly_evidence.
type CodingMeterAnomaly struct {
	Kind           string    `json:"kind"`
	Reason         string    `json:"reason"`
	AccountID      int64     `json:"account_id"`
	Purpose        string    `json:"purpose"`
	BeforeUsed     string    `json:"before_used"`
	AfterUsed      string    `json:"after_used"`
	Delta          string    `json:"delta"`
	PendingCount   int       `json:"pending_count"`
	PendingWeight  string    `json:"pending_weight,omitempty"`
	BaselineRate   string    `json:"baseline_rate,omitempty"`
	ImpliedRate    string    `json:"implied_rate,omitempty"`
	FlatObsCount   int       `json:"flat_observations_after_last_request,omitempty"`
	IdleSeconds    int64     `json:"idle_seconds,omitempty"`
	ObservedAt     time.Time `json:"observed_at"`
	WindowEnd      time.Time `json:"window_end"`
}

// SubscriptionGuardState tracks known paid subscription tier continuity on one
// parent OAuth account so silent downgrades (e.g. Ultra $200 -> Free) surface
// immediately without relying on a student hitting 503.
type SubscriptionGuardState struct {
	LastPaidTier             string  `json:"last_paid_tier,omitempty"`
	CurrentTier              string  `json:"current_tier,omitempty"`
	PreviousMonthlyLimitCent float64 `json:"previous_monthly_limit_cents,omitempty"`
	DowngradedAt             string  `json:"downgraded_at,omitempty"`
	DowngradeReason          string  `json:"downgrade_reason,omitempty"`
	AlertedAt                string  `json:"alerted_at,omitempty"`
	LastResyncedAt           string  `json:"last_resynced_at,omitempty"`
	LastResyncedBy           int64   `json:"last_resynced_by,omitempty"`
	LastResyncedNote         string  `json:"last_resynced_note,omitempty"`
}

// SubscriptionAlert is the read-only alert surfaced on UsageMonitorParent.
type SubscriptionAlert struct {
	LastPaidTier    string `json:"last_paid_tier,omitempty"`
	CurrentTier     string `json:"current_tier,omitempty"`
	DowngradedAt    string `json:"downgraded_at,omitempty"`
	DowngradeReason string `json:"downgrade_reason,omitempty"`
	LastResyncedAt  string `json:"last_resynced_at,omitempty"`
}

// CodingMeterBaselineResetInput explicitly recalibrates one parent's meter
// cursor after an operator confirms a subscription renewal or plan change.
type CodingMeterBaselineResetInput struct {
	AccountID   int64
	Purpose     string
	UsedPercent string
	WindowEnd   *time.Time
	Now         time.Time
}

// CodingMeterBaselineResetResult describes the before/after meter state.
type CodingMeterBaselineResetResult struct {
	AccountID          int64      `json:"account_id"`
	Purpose            string     `json:"purpose"`
	MeterExisted       bool       `json:"meter_existed"`
	PreviousUsed       string     `json:"previous_used,omitempty"`
	PreviousRate       string     `json:"previous_rate,omitempty"`
	NewUsed            string     `json:"new_used"`
	WindowEnd          *time.Time `json:"window_end,omitempty"`
	CalibrationStarted time.Time  `json:"calibration_started_at"`
	UnmeteredPending   int64      `json:"unmetered_pending"`
}

// ResyncParentSubscriptionInput is the admin-confirmed action to refresh OAuth
// credentials, clear transient rate limits, probe live quota, and optionally
// rebuild the parent coding_quota_meters baseline without touching historical
// requests or personal 7-day periods.
type ResyncParentSubscriptionInput struct {
	ActorUserID int64
	AccountID   int64
	Note        string
	Confirm     bool
	ResetMeter  bool
}

// ResyncParentSubscriptionResult is returned by POST /admin/usage-monitor/parents/:id/resync-subscription.
type ResyncParentSubscriptionResult struct {
	AccountID       int64                           `json:"account_id"`
	AccountName     string                          `json:"account_name"`
	Platform        string                          `json:"platform"`
	Purpose         string                          `json:"purpose"`
	PreviousTier    string                          `json:"previous_tier,omitempty"`
	CurrentTier     string                          `json:"current_tier,omitempty"`
	TokenRefreshed  bool                            `json:"token_refreshed"`
	RateLimitClear  bool                            `json:"rate_limit_cleared"`
	ProbeStatusCode int                             `json:"probe_status_code,omitempty"`
	ProbeSource     string                          `json:"probe_source,omitempty"`
	ProbeError      string                          `json:"probe_error,omitempty"`
	MeterReset      *CodingMeterBaselineResetResult `json:"meter_reset,omitempty"`
	ResyncedAt      time.Time                       `json:"resynced_at"`
}

// NormalizeSubscriptionTier returns a lowercase canonical tier label.
func NormalizeSubscriptionTier(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

// GrokSubscriptionTierRank ranks known xAI / Grok OAuth subscription tiers.
// Returns -1 for unknown/empty tiers, 0 for free, 1 for X-only non-paid-Grok
// fallback (e.g. x_premium_plus after Ultra expires), and >=2 for paid Grok tiers.
func GrokSubscriptionTierRank(tier string) int {
	switch NormalizeSubscriptionTier(tier) {
	case "":
		return -1
	case "supergrok_heavy", "heavy", "ultra", "supergrok_ultra":
		return 4
	case "supergrok_plus", "supergrok", "pro", "plus":
		return 3
	case "basic", "supergrok_basic":
		return 2
	case "x_premium_plus", "x_premium", "x_basic":
		return 1
	case "free":
		return 0
	default:
		return -1
	}
}

// ParseSubscriptionGuardState decodes accounts.extra["subscription_guard"].
func ParseSubscriptionGuardState(extra map[string]any) SubscriptionGuardState {
	if extra == nil {
		return SubscriptionGuardState{}
	}
	raw, ok := extra[SubscriptionGuardExtraKey]
	if !ok || raw == nil {
		return SubscriptionGuardState{}
	}
	var state SubscriptionGuardState
	switch v := raw.(type) {
	case SubscriptionGuardState:
		return v
	case *SubscriptionGuardState:
		if v != nil {
			return *v
		}
		return SubscriptionGuardState{}
	case string:
		_ = json.Unmarshal([]byte(v), &state)
	default:
		if encoded, err := json.Marshal(v); err == nil {
			_ = json.Unmarshal(encoded, &state)
		}
	}
	return state
}

// EvaluateGrokSubscriptionGuard updates continuity metadata from an observed
// JWT tier and/or billing summary. It returns the updated guard state, whether
// a new downgrade/limit-zero transition was detected, and whether an admin
// alert email should be sent (respecting cooldown).
func EvaluateGrokSubscriptionGuard(
	prev SubscriptionGuardState,
	observedTier string,
	monthlyLimitCents *float64,
	usagePercent *float64,
	now time.Time,
) (next SubscriptionGuardState, downgraded bool, shouldAlert bool) {
	next = prev
	nowUTC := now.UTC()
	tier := NormalizeSubscriptionTier(observedTier)
	if tier != "" {
		next.CurrentTier = tier
	}
	effectiveTier := next.CurrentTier
	rank := GrokSubscriptionTierRank(effectiveTier)
	prevPaidRank := GrokSubscriptionTierRank(next.LastPaidTier)

	if rank >= 2 {
		// Healthy paid tier observed: update continuity watermark and clear any
		// prior downgrade alert.
		next.LastPaidTier = effectiveTier
		next.DowngradedAt = ""
		next.DowngradeReason = ""
	} else if prevPaidRank >= 2 && rank >= 0 && rank <= 1 {
		// Previously paid tier dropped to Free or X-only fallback.
		downgraded = true
		reason := fmt.Sprintf("tier_downgraded: %s -> %s", next.LastPaidTier, effectiveTier)
		if next.DowngradedAt == "" {
			next.DowngradedAt = nowUTC.Format(time.RFC3339)
		}
		next.DowngradeReason = reason
	}

	if monthlyLimitCents != nil {
		if *monthlyLimitCents > 0 {
			next.PreviousMonthlyLimitCent = *monthlyLimitCents
			if rank >= 2 || rank < 0 {
				next.DowngradedAt = ""
				next.DowngradeReason = ""
			}
		} else if *monthlyLimitCents == 0 && next.PreviousMonthlyLimitCent > 0 && usagePercent != nil && *usagePercent >= 99.9 {
			// Paid monthly cap dropped to 0 while weekly usage pinned at 100%.
			downgraded = true
			if next.DowngradedAt == "" {
				next.DowngradedAt = nowUTC.Format(time.RFC3339)
			}
			if next.DowngradeReason == "" {
				next.DowngradeReason = "billing_limit_dropped_to_zero"
			}
		}
	}

	if downgraded {
		lastAlerted, err := time.Parse(time.RFC3339, strings.TrimSpace(next.AlertedAt))
		if err != nil || nowUTC.Sub(lastAlerted) >= subscriptionDowngradeAlertCooldown {
			shouldAlert = true
			next.AlertedAt = nowUTC.Format(time.RFC3339)
		}
	}
	return next, downgraded, shouldAlert
}

// ToSubscriptionAlert converts active downgrade metadata into the UI payload.
func (s SubscriptionGuardState) ToSubscriptionAlert() *SubscriptionAlert {
	if strings.TrimSpace(s.DowngradedAt) == "" && strings.TrimSpace(s.DowngradeReason) == "" {
		return nil
	}
	return &SubscriptionAlert{
		LastPaidTier:    s.LastPaidTier,
		CurrentTier:     s.CurrentTier,
		DowngradedAt:    s.DowngradedAt,
		DowngradeReason: s.DowngradeReason,
		LastResyncedAt:  s.LastResyncedAt,
	}
}

// grok429RefreshGate limits automatic 429-triggered OAuth token refreshes to at
// most once per cooldown window per account to prevent upstream refresh storms.
type grok429RefreshGate struct {
	mu   sync.Mutex
	last map[int64]time.Time
}

func (g *grok429RefreshGate) Allow(accountID int64, now time.Time) bool {
	if g == nil || accountID <= 0 {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.last == nil {
		g.last = make(map[int64]time.Time)
	}
	if prev, ok := g.last[accountID]; ok && now.Sub(prev) < grok429TokenRefreshCooldown {
		return false
	}
	g.last[accountID] = now
	return true
}

// SubscriptionAlertNotifier sends best-effort admin alerts when a subscription
// parent downgrades or triggers the non-consumption spike circuit breaker.
type SubscriptionAlertNotifier interface {
	NotifySubscriptionAnomaly(ctx context.Context, accountID int64, accountName, platform, title, detail string)
}

const subscriptionAnomalyEmailTemplate = `<!DOCTYPE html>
<html>
<head>
    <meta charset="UTF-8">
    <style>
        body { font-family: -apple-system, BlinkMacSystemFont, 'Segoe UI', Roboto, sans-serif; background-color: #f5f5f5; margin: 0; padding: 20px; }
        .container { max-width: 600px; margin: 0 auto; background-color: #fff; border-radius: 8px; overflow: hidden; box-shadow: 0 2px 8px rgba(0,0,0,0.1); }
        .header { background: linear-gradient(135deg, #dc2626 0%%, #b91c1c 100%%); color: white; padding: 28px; text-align: center; }
        .header h1 { margin: 0; font-size: 22px; }
        .content { padding: 32px 28px; }
        .metric { display: flex; justify-content: space-between; padding: 10px 0; border-bottom: 1px solid #eee; gap: 16px; }
        .metric-label { color: #666; }
        .metric-value { font-weight: bold; color: #111; text-align: right; word-break: break-word; }
        .detail { margin-top: 20px; padding: 14px; background: #fef2f2; border: 1px solid #fecaca; border-radius: 6px; color: #7f1d1d; font-size: 14px; line-height: 1.6; }
        .footer { background-color: #f8f9fa; padding: 16px; text-align: center; color: #999; font-size: 12px; }
    </style>
</head>
<body>
    <div class="container">
        <div class="header"><h1>%s</h1></div>
        <div class="content">
            <p style="font-size: 18px; color: #111; text-align: center; margin-top: 0;">%s</p>
            <div class="metric"><span class="metric-label">账号 ID / Account ID</span><span class="metric-value">#%d</span></div>
            <div class="metric"><span class="metric-label">账号 / Account</span><span class="metric-value">%s</span></div>
            <div class="metric"><span class="metric-label">平台 / Platform</span><span class="metric-value">%s</span></div>
            <div class="detail">%s</div>
            <p style="color: #555; font-size: 13px; margin-top: 18px;">
                请前往管理后台「用量监控」核查母账号订阅状态；完成续费或切换套餐后，点击「同步新订阅 / 重建基线」即可恢复新套餐计量。
            </p>
        </div>
        <div class="footer"><p>此邮件由系统自动发送，请勿回复。</p></div>
    </div>
</body>
</html>`

// NotifySubscriptionAnomaly reuses the existing account_quota_notify_enabled and
// account_quota_notify_emails settings to alert administrators of parent plan
// downgrades or quota meter spike circuit-breaker events.
func (s *BalanceNotifyService) NotifySubscriptionAnomaly(ctx context.Context, accountID int64, accountName, platform, title, detail string) {
	if s == nil || s.emailService == nil || s.settingRepo == nil || accountID <= 0 {
		return
	}
	if !s.isAccountQuotaNotifyEnabled(ctx) {
		return
	}
	adminEmails := s.getAccountQuotaNotifyEmails(ctx)
	if len(adminEmails) == 0 {
		return
	}
	siteName := s.getSiteName(ctx)
	subject := fmt.Sprintf("[%s] %s - %s (#%d)", siteName, title, accountName, accountID)
	body := fmt.Sprintf(
		subscriptionAnomalyEmailTemplate,
		html.EscapeString(siteName),
		html.EscapeString(title),
		accountID,
		html.EscapeString(accountName),
		html.EscapeString(platform),
		html.EscapeString(detail),
	)
	for _, email := range adminEmails {
		if err := s.emailService.SendEmail(ctx, email, subject, body); err != nil {
			slog.Warn("subscription_anomaly_email_failed",
				"account_id", accountID,
				"platform", platform,
				"email", email,
				"error", err,
			)
		}
	}
}

