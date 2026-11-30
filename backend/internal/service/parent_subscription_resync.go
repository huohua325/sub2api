package service

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/quotaudit"
	"github.com/shopspring/decimal"
)

const (
	resyncNoteMaxLen    = 500
	auditDefaultDays    = 7
	auditMaxWindowDays  = 31
	auditApplyNoteMax   = 2000
)

// ParentResyncDeps holds optional runtime collaborators for admin-confirmed
// parent subscription resync (OAuth refresh, rate-limit reset, live quota probe).
type ParentResyncDeps struct {
	AccountRepo      AccountRepository
	RateLimitService *RateLimitService
	GrokOAuth        GrokOAuthTokenService
	OpenAIOAuth      *OpenAIOAuthService
	GrokQuota        *GrokQuotaService
	CodexQuota       *OpenAIQuotaService
}

func (s *UsageMonitorService) SetParentResyncDeps(deps ParentResyncDeps) {
	if s == nil {
		return
	}
	copied := deps
	s.parentResync = &copied
}

type codingMeterBaselineResetter interface {
	ResetCodingMeterBaseline(ctx context.Context, in CodingMeterBaselineResetInput) (CodingMeterBaselineResetResult, error)
}

type codingQuotaAuditStore interface {
	PreviewCodingQuotaAudit(ctx context.Context, account int64, from, to time.Time, mode string) (quotaudit.Plan, string, error)
	ApplyCodingQuotaAuditMode(ctx context.Context, plan quotaudit.Plan, digest, actor, note, mode string) (int, error)
}

type codingQuotaCorrectionLookup interface {
	ListCorrectedCodingRequestIDs(ctx context.Context, requestIDs []int64) (map[int64]bool, error)
}

// CodingQuotaAuditPreviewInput scopes a bounded read-only reconciliation preview.
type CodingQuotaAuditPreviewInput struct {
	AccountID int64
	From      *time.Time
	To        *time.Time
	Mode      string
}

// CodingQuotaAuditPreviewResult returns the deterministic plan and SHA-256 digest.
type CodingQuotaAuditPreviewResult struct {
	Mode                  string         `json:"mode"`
	Digest                string         `json:"digest"`
	Plan                  quotaudit.Plan `json:"plan"`
	EpisodeCount          int            `json:"episode_count"`
	EntryCount            int            `json:"entry_count"`
	AlreadyCorrectedCount int            `json:"already_corrected_count"`
	PendingEntryCount     int            `json:"pending_entry_count"`
	FindingCount          int            `json:"finding_count"`
	TotalCredit           string         `json:"total_credit"`
	PendingCredit         string         `json:"pending_credit"`
}

// CodingQuotaAuditApplyInput executes an explicitly confirmed, digest-pinned reconciliation.
type CodingQuotaAuditApplyInput struct {
	ActorUserID int64
	AccountID   int64
	From        time.Time
	To          time.Time
	Mode        string
	Digest      string
	Note        string
	Confirm     bool
}

// CodingQuotaAuditApplyResult reports how many append-only correction rows were inserted.
type CodingQuotaAuditApplyResult struct {
	Mode          string `json:"mode"`
	Digest        string `json:"digest"`
	InsertedCount int    `json:"inserted_count"`
	EpisodeCount  int    `json:"episode_count"`
}

// ResyncParentSubscription refreshes OAuth credentials, clears transient rate
// limits, probes live official quota, and (when reset_meter=true) recalibrates
// coding_quota_meters without modifying historical requests or personal cycles.
func (s *UsageMonitorService) ResyncParentSubscription(
	ctx context.Context,
	in ResyncParentSubscriptionInput,
) (*ResyncParentSubscriptionResult, error) {
	if s == nil || s.store == nil || s.parentResync == nil || s.parentResync.AccountRepo == nil {
		return nil, infraerrors.ServiceUnavailable("SUBSCRIPTION_RESYNC_UNAVAILABLE", "订阅同步服务尚未就绪")
	}
	if !in.Confirm {
		return nil, infraerrors.BadRequest("CONFIRMATION_REQUIRED", "请明确勾选确认后再执行订阅同步")
	}
	if in.ActorUserID <= 0 {
		return nil, infraerrors.Unauthorized("ACTOR_REQUIRED", "authentication required")
	}
	if in.AccountID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_ACCOUNT_ID", "invalid parent account id")
	}
	note := strings.TrimSpace(in.Note)
	if note == "" || utf8.RuneCountInString(note) > resyncNoteMaxLen {
		return nil, infraerrors.BadRequest("INVALID_RESYNC_NOTE", "请填写 1~500 字的套餐变更或续费说明")
	}

	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	account, err := s.parentResync.AccountRepo.GetByID(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}
	if account == nil || account.ParentAccountID != nil {
		return nil, infraerrors.BadRequest("INVALID_PARENT_ACCOUNT", "仅支持对非影子订阅母账号执行同步")
	}
	purpose := monitorPurpose(account.Platform)
	if purpose != PurposeOpenAI && purpose != PurposeGrok {
		return nil, infraerrors.BadRequest("UNSUPPORTED_PLATFORM", "仅支持 OpenAI (Codex) 或 Grok 订阅母账号")
	}

	prevTier := NormalizeSubscriptionTier(account.GetCredential("subscription_tier"))
	if prevTier == "" && account.Extra != nil {
		if raw, ok := account.Extra["subscription_tier"].(string); ok {
			prevTier = NormalizeSubscriptionTier(raw)
		}
	}

	result := &ResyncParentSubscriptionResult{
		AccountID:    account.ID,
		AccountName:  account.Name,
		Platform:     account.Platform,
		Purpose:      purpose,
		PreviousTier: prevTier,
		ResyncedAt:   now,
	}

	// 1. Force OAuth token refresh so newly purchased plans mint fresh JWT tier claims.
	switch account.Platform {
	case PlatformGrok:
		if account.IsOAuth() && s.parentResync.GrokOAuth != nil && strings.TrimSpace(account.GetGrokRefreshToken()) != "" {
			tokenInfo, refreshErr := s.parentResync.GrokOAuth.RefreshAccountToken(ctx, account)
			if refreshErr != nil {
				return nil, infraerrors.New(http.StatusBadGateway, "OAUTH_REFRESH_FAILED", fmt.Sprintf("Grok OAuth 令牌刷新失败：%v", refreshErr))
			}
			newCreds := s.parentResync.GrokOAuth.BuildAccountCredentials(tokenInfo)
			newCreds = MergeCredentials(account.Credentials, newCreds)
			if baseURL := strings.TrimSpace(account.GetCredential("base_url")); baseURL != "" {
				newCreds["base_url"] = baseURL
			}
			if err := persistAccountCredentials(ctx, s.parentResync.AccountRepo, account, newCreds); err != nil {
				return nil, err
			}
			result.TokenRefreshed = true
		}
	case PlatformOpenAI:
		if account.IsOAuth() && s.parentResync.OpenAIOAuth != nil && strings.TrimSpace(account.GetOpenAIRefreshToken()) != "" {
			tokenInfo, refreshErr := s.parentResync.OpenAIOAuth.RefreshAccountToken(ctx, account)
			if refreshErr != nil {
				return nil, infraerrors.New(http.StatusBadGateway, "OAUTH_REFRESH_FAILED", fmt.Sprintf("OpenAI OAuth 令牌刷新失败：%v", refreshErr))
			}
			newCreds := s.parentResync.OpenAIOAuth.BuildAccountCredentials(tokenInfo)
			newCreds = MergeCredentials(account.Credentials, newCreds)
			if err := persistAccountCredentials(ctx, s.parentResync.AccountRepo, account, newCreds); err != nil {
				return nil, err
			}
			result.TokenRefreshed = true
		}
	}

	currentTier := NormalizeSubscriptionTier(account.GetCredential("subscription_tier"))
	if currentTier == "" && account.Platform == PlatformOpenAI {
		currentTier = NormalizeSubscriptionTier(account.GetCredential("plan_type"))
	}
	if currentTier == "" {
		currentTier = prevTier
	}
	result.CurrentTier = currentTier

	// 2. Align extra metadata and clear downgrade alert state.
	guard := ParseSubscriptionGuardState(account.Extra)
	if currentTier != "" {
		guard.CurrentTier = currentTier
		if account.Platform == PlatformGrok && GrokSubscriptionTierRank(currentTier) >= 2 {
			guard.LastPaidTier = currentTier
		}
	}
	guard.DowngradedAt = ""
	guard.DowngradeReason = ""
	guard.LastResyncedAt = now.Format(time.RFC3339)
	guard.LastResyncedBy = in.ActorUserID
	guard.LastResyncedNote = note

	extraUpdates := map[string]any{
		SubscriptionGuardExtraKey: guard,
	}
	if currentTier != "" {
		extraUpdates["subscription_tier"] = currentTier
	}
	if account.Platform == PlatformGrok {
		extraUpdates["grok_sched_utilization"] = nil
		extraUpdates["grok_sched_usage_updated_at"] = nil
	}
	if err := s.parentResync.AccountRepo.UpdateExtra(ctx, account.ID, extraUpdates); err != nil {
		return nil, err
	}

	// 3. Clear transient rate limit and sync scheduler cache.
	if s.parentResync.RateLimitService != nil {
		if err := s.parentResync.RateLimitService.ClearRateLimit(ctx, account.ID); err == nil {
			result.RateLimitClear = true
		}
	} else if err := s.parentResync.AccountRepo.ClearRateLimit(ctx, account.ID); err == nil {
		result.RateLimitClear = true
	}

	// 4. Probe live official quota to read the new subscription's baseline.
	baselineUsed := "0"
	var baselineWindowEnd *time.Time
	switch account.Platform {
	case PlatformGrok:
		if s.parentResync.GrokQuota != nil {
			probe, probeErr := s.parentResync.GrokQuota.QueryQuota(ctx, account.ID)
			if probeErr != nil {
				result.ProbeError = probeErr.Error()
			} else if probe != nil {
				result.ProbeStatusCode = probe.StatusCode
				result.ProbeSource = probe.Source
				if probe.Billing != nil {
					if probe.Billing.UsagePercent != nil && *probe.Billing.UsagePercent >= 0 && *probe.Billing.UsagePercent <= 100 {
						baselineUsed = strconv.FormatFloat(*probe.Billing.UsagePercent, 'f', 4, 64)
					}
					if endStr := strings.TrimSpace(probe.Billing.PeriodEnd); endStr != "" {
						if parsed, pErr := parseTime(endStr); pErr == nil && parsed.After(now) {
							utcEnd := parsed.UTC()
							baselineWindowEnd = &utcEnd
						}
					}
				}
			}
		}
	case PlatformOpenAI:
		if s.parentResync.CodexQuota != nil {
			usage, probeErr := s.parentResync.CodexQuota.QueryUsage(ctx, account.ID)
			if probeErr != nil {
				result.ProbeError = probeErr.Error()
			} else if obs := codexUsageObservation(account.ID, usage, now); obs != nil {
				result.ProbeStatusCode = 200
				result.ProbeSource = obs.Source
				baselineUsed = obs.Used
				utcEnd := obs.WindowEnd.UTC()
				baselineWindowEnd = &utcEnd
			}
		}
	}

	// 5. Rebuild coding_quota_meters baseline if requested.
	if in.ResetMeter {
		resetter, ok := s.store.(codingMeterBaselineResetter)
		if !ok {
			return nil, infraerrors.ServiceUnavailable("QUOTA_LEDGER_UNAVAILABLE", "quota ledger unavailable")
		}
		meterRes, resetErr := resetter.ResetCodingMeterBaseline(ctx, CodingMeterBaselineResetInput{
			AccountID:   account.ID,
			Purpose:     purpose,
			UsedPercent: baselineUsed,
			WindowEnd:   baselineWindowEnd,
			Now:         now,
		})
		if resetErr != nil {
			return nil, resetErr
		}
		result.MeterReset = &meterRes
	}

	slog.Info("parent_subscription_resynced",
		"actor_user_id", in.ActorUserID,
		"account_id", account.ID,
		"platform", account.Platform,
		"previous_tier", result.PreviousTier,
		"current_tier", result.CurrentTier,
		"token_refreshed", result.TokenRefreshed,
		"reset_meter", in.ResetMeter,
		"probe_status", result.ProbeStatusCode,
		"note", note,
	)
	return result, nil
}

// PreviewParentQuotaAudit runs a read-only RepeatableRead audit scan for one
// parent account and returns a SHA-256-pinned reconciliation plan.
func (s *UsageMonitorService) PreviewParentQuotaAudit(
	ctx context.Context,
	in CodingQuotaAuditPreviewInput,
) (*CodingQuotaAuditPreviewResult, error) {
	if s == nil || s.store == nil {
		return nil, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪")
	}
	auditor, ok := s.store.(codingQuotaAuditStore)
	if !ok {
		return nil, infraerrors.ServiceUnavailable("QUOTA_AUDIT_UNAVAILABLE", "账本对账模块尚未就绪")
	}
	if in.AccountID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_ACCOUNT_ID", "invalid parent account id")
	}
	mode := in.Mode
	if strings.TrimSpace(mode) == "" {
		mode = quotaudit.ModeAll
	}
	normalizedMode, err := quotaudit.NormalizeMode(mode)
	if err != nil {
		return nil, infraerrors.BadRequest("INVALID_AUDIT_MODE", err.Error())
	}

	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	to := nowFn().UTC()
	if in.To != nil && !in.To.IsZero() {
		to = in.To.UTC()
	}
	from := to.Add(-auditDefaultDays * 24 * time.Hour)
	if in.From != nil && !in.From.IsZero() {
		from = in.From.UTC()
	}
	if !to.After(from) || to.Sub(from) > auditMaxWindowDays*24*time.Hour {
		return nil, infraerrors.BadRequest("INVALID_AUDIT_INTERVAL", "对账区间必须在 0 至 31 天之内")
	}

	plan, digest, err := auditor.PreviewCodingQuotaAudit(ctx, in.AccountID, from, to, normalizedMode)
	if err != nil {
		return nil, err
	}
	entryCount := 0
	var requestIDs []int64
	sumCredit := decimal.Zero
	for _, ep := range plan.Episodes {
		entryCount += len(ep.Entries)
		for _, entry := range ep.Entries {
			requestIDs = append(requestIDs, entry.RequestID)
		}
		if val, parseErr := decimal.NewFromString(ep.Credit); parseErr == nil {
			sumCredit = sumCredit.Add(val)
		}
	}
	correctedMap := map[int64]bool{}
	if len(requestIDs) > 0 {
		if lookup, ok := s.store.(codingQuotaCorrectionLookup); ok {
			if found, lErr := lookup.ListCorrectedCodingRequestIDs(ctx, requestIDs); lErr == nil {
				correctedMap = found
			}
		}
	}
	alreadyCorrected := 0
	pendingEntries := 0
	pendingSum := decimal.Zero
	for _, ep := range plan.Episodes {
		for _, entry := range ep.Entries {
			if correctedMap[entry.RequestID] {
				alreadyCorrected++
				continue
			}
			pendingEntries++
			if val, parseErr := decimal.NewFromString(entry.Before); parseErr == nil {
				pendingSum = pendingSum.Add(val)
			}
		}
	}
	totalCredit := "0"
	if sumCredit.IsPositive() {
		totalCredit = sumCredit.StringFixed(4)
	}
	pendingCredit := "0"
	if pendingSum.IsPositive() {
		pendingCredit = pendingSum.StringFixed(4)
	}

	return &CodingQuotaAuditPreviewResult{
		Mode:                  normalizedMode,
		Digest:                digest,
		Plan:                  plan,
		EpisodeCount:          len(plan.Episodes),
		EntryCount:            entryCount,
		AlreadyCorrectedCount: alreadyCorrected,
		PendingEntryCount:     pendingEntries,
		FindingCount:          len(plan.Review),
		TotalCredit:           totalCredit,
		PendingCredit:         pendingCredit,
	}, nil
}

// ApplyParentQuotaAudit appends immutable reconciliation/correction records for
// an exact previewed plan pinned by SHA-256 digest.
func (s *UsageMonitorService) ApplyParentQuotaAudit(
	ctx context.Context,
	in CodingQuotaAuditApplyInput,
) (*CodingQuotaAuditApplyResult, error) {
	if s == nil || s.store == nil {
		return nil, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪")
	}
	auditor, ok := s.store.(codingQuotaAuditStore)
	if !ok {
		return nil, infraerrors.ServiceUnavailable("QUOTA_AUDIT_UNAVAILABLE", "账本对账模块尚未就绪")
	}
	if !in.Confirm {
		return nil, infraerrors.BadRequest("CONFIRMATION_REQUIRED", "请明确确认后再写入追加式冲正记录")
	}
	if in.ActorUserID <= 0 {
		return nil, infraerrors.Unauthorized("ACTOR_REQUIRED", "authentication required")
	}
	if in.AccountID <= 0 || len(strings.TrimSpace(in.Digest)) != 64 {
		return nil, infraerrors.BadRequest("INVALID_AUDIT_PLAN", "缺少有效的预览摘要 digest")
	}
	note := strings.TrimSpace(in.Note)
	if note == "" || utf8.RuneCountInString(note) > auditApplyNoteMax {
		return nil, infraerrors.BadRequest("INVALID_AUDIT_NOTE", "请填写冲正原因说明")
	}
	normalizedMode, err := quotaudit.NormalizeMode(in.Mode)
	if err != nil {
		return nil, infraerrors.BadRequest("INVALID_AUDIT_MODE", err.Error())
	}
	if in.From.IsZero() || !in.To.After(in.From) || in.To.Sub(in.From) > auditMaxWindowDays*24*time.Hour {
		return nil, infraerrors.BadRequest("INVALID_AUDIT_INTERVAL", "对账区间必须在 0 至 31 天之内")
	}

	plan, freshDigest, err := auditor.PreviewCodingQuotaAudit(ctx, in.AccountID, in.From.UTC(), in.To.UTC(), normalizedMode)
	if err != nil {
		return nil, err
	}
	if freshDigest != strings.TrimSpace(in.Digest) {
		return nil, infraerrors.Conflict("AUDIT_DIGEST_CHANGED", "账本证据已变化，请重新生成预览后再确认")
	}
	if len(plan.Episodes) == 0 {
		return &CodingQuotaAuditApplyResult{
			Mode:          normalizedMode,
			Digest:        freshDigest,
			InsertedCount: 0,
			EpisodeCount:  0,
		}, nil
	}

	actor := fmt.Sprintf("admin:%d", in.ActorUserID)
	inserted, err := auditor.ApplyCodingQuotaAuditMode(ctx, plan, freshDigest, actor, note, normalizedMode)
	if err != nil {
		return nil, err
	}
	slog.Info("parent_quota_audit_applied",
		"actor", actor,
		"account_id", in.AccountID,
		"mode", normalizedMode,
		"digest", freshDigest,
		"episodes", len(plan.Episodes),
		"inserted_corrections", inserted,
	)
	return &CodingQuotaAuditApplyResult{
		Mode:          normalizedMode,
		Digest:        freshDigest,
		InsertedCount: inserted,
		EpisodeCount:  len(plan.Episodes),
	}, nil
}
