package service

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/shopspring/decimal"
)

const (
	defaultCodingAccountPointWeight = "1"
	maxCodingAccountPointWeight     = 100
	pointWeightNoteMaxLen           = 2000
	defaultPointWeightHistoryLimit  = 20
)

var codingAccountPointWeightPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]{1,8})?$`)

// CodingAccountPointWeight is one immutable append-only baseline capacity weight
// record for a coding parent account. One percent of this parent's official
// weekly quota converts to PointWeight standard personal points for requests
// starting at or after EffectiveAt.
type CodingAccountPointWeight struct {
	ID          int64     `json:"id"`
	AccountID   int64     `json:"account_id"`
	Purpose     string    `json:"purpose"`
	EffectiveAt time.Time `json:"effective_at"`
	PointWeight string    `json:"point_weight"`
	Actor       string    `json:"actor"`
	Note        string    `json:"note"`
	CreatedAt   time.Time `json:"created_at"`
}

// ParentPointWeightHistory is returned by GET /admin/usage-monitor/parents/:id/point-weights.
type ParentPointWeightHistory struct {
	AccountID       int64                      `json:"account_id"`
	AccountName     string                     `json:"account_name"`
	Platform        string                     `json:"platform"`
	Purpose         string                     `json:"purpose"`
	CurrentWeight   string                     `json:"current_weight"`
	Configured      bool                       `json:"configured"`
	EffectiveAt     *time.Time                 `json:"effective_at,omitempty"`
	CurrentNote     string                     `json:"current_note,omitempty"`
	Items           []CodingAccountPointWeight `json:"items"`
}

// SetParentPointWeightInput records an admin-confirmed baseline point weight
// for one parent subscription account from EffectiveAt onward.
type SetParentPointWeightInput struct {
	ActorUserID int64
	AccountID   int64
	PointWeight string
	EffectiveAt *time.Time
	Note        string
	Confirm     bool
}

// SetParentPointWeightResult is returned by POST /admin/usage-monitor/parents/:id/point-weight.
type SetParentPointWeightResult struct {
	AccountID      int64                    `json:"account_id"`
	AccountName    string                   `json:"account_name"`
	Platform       string                   `json:"platform"`
	Purpose        string                   `json:"purpose"`
	PreviousWeight string                   `json:"previous_weight"`
	CurrentWeight  string                   `json:"current_weight"`
	Record         CodingAccountPointWeight `json:"record"`
}

type codingAccountWeightStore interface {
	AppendCodingAccountWeight(ctx context.Context, in CodingAccountPointWeight) (CodingAccountPointWeight, error)
	ListCodingAccountWeights(ctx context.Context, accountID int64, purpose string, limit int) ([]CodingAccountPointWeight, error)
	ListCurrentCodingAccountWeights(ctx context.Context, asOf time.Time) (map[int64]CodingAccountPointWeight, error)
}

type codingAccountWeightReader interface {
	ListCurrentCodingAccountWeights(ctx context.Context, asOf time.Time) (map[int64]CodingAccountPointWeight, error)
}

// ParseCodingPointWeight validates and normalizes a parent capacity point weight
// (> 0, <= 100, at most 8 fractional digits).
func ParseCodingPointWeight(raw string) (decimal.Decimal, string, error) {
	text := strings.TrimSpace(raw)
	if !codingAccountPointWeightPattern.MatchString(text) {
		return decimal.Zero, "", infraerrors.New(http.StatusBadRequest, "INVALID_POINT_WEIGHT", "基准容量权重必须为最多 8 位小数的正数")
	}
	val, err := decimal.NewFromString(text)
	if err != nil || !val.IsPositive() || val.GreaterThan(decimal.NewFromInt(maxCodingAccountPointWeight)) {
		return decimal.Zero, "", infraerrors.New(http.StatusBadRequest, "INVALID_POINT_WEIGHT", "基准容量权重必须大于 0 且不超过 100")
	}
	return val, formatCodingPointWeight(val), nil
}

// FormatCodingPointWeightText trims trailing fractional zeros for clean display.
func FormatCodingPointWeightText(raw string) string {
	val, err := decimal.NewFromString(strings.TrimSpace(raw))
	if err != nil || !val.IsPositive() {
		return defaultCodingAccountPointWeight
	}
	return formatCodingPointWeight(val)
}

func formatCodingPointWeight(val decimal.Decimal) string {
	fixed := val.StringFixed(8)
	trimmed := strings.TrimRight(strings.TrimRight(fixed, "0"), ".")
	if trimmed == "" || trimmed == "-0" {
		return defaultCodingAccountPointWeight
	}
	return trimmed
}

func (s *UsageMonitorService) resolveParentMeta(ctx context.Context, accountID int64) (name, platform, purpose string, err error) {
	if s.parentResync != nil && s.parentResync.AccountRepo != nil {
		account, getErr := s.parentResync.AccountRepo.GetByID(ctx, accountID)
		if getErr != nil {
			return "", "", "", getErr
		}
		if account == nil || account.ParentAccountID != nil {
			return "", "", "", infraerrors.BadRequest("INVALID_PARENT_ACCOUNT", "仅支持对非影子订阅母账号配置容量权重")
		}
		purpose = monitorPurpose(account.Platform)
		if purpose != PurposeOpenAI && purpose != PurposeGrok {
			return "", "", "", infraerrors.BadRequest("UNSUPPORTED_PLATFORM", "仅支持 OpenAI (Codex) 或 Grok 订阅母账号")
		}
		return account.Name, account.Platform, purpose, nil
	}
	if s.store == nil {
		return "", "", "", infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪")
	}
	parents, listErr := s.store.ListOfficialParents(ctx)
	if listErr != nil {
		return "", "", "", listErr
	}
	for _, row := range parents {
		if row.ID == accountID {
			purpose = monitorPurpose(row.Platform)
			if purpose != PurposeOpenAI && purpose != PurposeGrok {
				return "", "", "", infraerrors.BadRequest("UNSUPPORTED_PLATFORM", "仅支持 OpenAI (Codex) 或 Grok 订阅母账号")
			}
			return row.Name, row.Platform, purpose, nil
		}
	}
	return "", "", "", infraerrors.NotFound("PARENT_ACCOUNT_NOT_FOUND", "未找到对应的订阅母账号")
}

// ListParentPointWeights returns the active weight and append-only audit history
// for one coding parent account.
func (s *UsageMonitorService) ListParentPointWeights(ctx context.Context, accountID int64) (*ParentPointWeightHistory, error) {
	if s == nil || s.store == nil {
		return nil, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪")
	}
	if accountID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_ACCOUNT_ID", "invalid parent account id")
	}
	weightStore, ok := s.store.(codingAccountWeightStore)
	if !ok {
		return nil, infraerrors.ServiceUnavailable("POINT_WEIGHT_UNAVAILABLE", "母账号容量权重模块尚未就绪")
	}
	name, platform, purpose, err := s.resolveParentMeta(ctx, accountID)
	if err != nil {
		return nil, err
	}
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	items, err := weightStore.ListCodingAccountWeights(ctx, accountID, purpose, defaultPointWeightHistoryLimit)
	if err != nil {
		return nil, err
	}
	if items == nil {
		items = []CodingAccountPointWeight{}
	}
	out := &ParentPointWeightHistory{
		AccountID:     accountID,
		AccountName:   name,
		Platform:      platform,
		Purpose:       purpose,
		CurrentWeight: defaultCodingAccountPointWeight,
		Items:         items,
	}
	for i := range out.Items {
		out.Items[i].PointWeight = FormatCodingPointWeightText(out.Items[i].PointWeight)
	}
	for i := range out.Items {
		if !out.Items[i].EffectiveAt.After(now) {
			effective := out.Items[i].EffectiveAt.UTC()
			out.CurrentWeight = out.Items[i].PointWeight
			out.Configured = true
			out.EffectiveAt = &effective
			out.CurrentNote = out.Items[i].Note
			break
		}
	}
	return out, nil
}

// SetParentPointWeight appends an immutable baseline point weight record for one
// parent subscription account without altering historical requests or personal cycles.
func (s *UsageMonitorService) SetParentPointWeight(
	ctx context.Context,
	in SetParentPointWeightInput,
) (*SetParentPointWeightResult, error) {
	if s == nil || s.store == nil {
		return nil, infraerrors.ServiceUnavailable("USAGE_MONITOR_UNAVAILABLE", "用量监控尚未就绪")
	}
	weightStore, ok := s.store.(codingAccountWeightStore)
	if !ok {
		return nil, infraerrors.ServiceUnavailable("POINT_WEIGHT_UNAVAILABLE", "母账号容量权重模块尚未就绪")
	}
	if !in.Confirm {
		return nil, infraerrors.BadRequest("CONFIRMATION_REQUIRED", "请明确勾选确认后再保存母账号容量权重")
	}
	if in.ActorUserID <= 0 {
		return nil, infraerrors.Unauthorized("ACTOR_REQUIRED", "authentication required")
	}
	if in.AccountID <= 0 {
		return nil, infraerrors.BadRequest("INVALID_ACCOUNT_ID", "invalid parent account id")
	}
	val, normalizedWeight, err := ParseCodingPointWeight(in.PointWeight)
	if err != nil {
		return nil, err
	}
	note := strings.TrimSpace(in.Note)
	if note == "" || utf8.RuneCountInString(note) > pointWeightNoteMaxLen {
		return nil, infraerrors.BadRequest("INVALID_POINT_WEIGHT_NOTE", "请填写 1~2000 字的容量权重依据说明")
	}
	name, platform, purpose, err := s.resolveParentMeta(ctx, in.AccountID)
	if err != nil {
		return nil, err
	}

	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	effectiveAt := now
	if in.EffectiveAt != nil && !in.EffectiveAt.IsZero() {
		effectiveAt = in.EffectiveAt.UTC()
		if effectiveAt.After(now.Add(time.Minute)) {
			return nil, infraerrors.BadRequest("INVALID_EFFECTIVE_AT", "生效时间不能晚于当前时间")
		}
	}

	prevWeight := defaultCodingAccountPointWeight
	if currentMap, listErr := weightStore.ListCurrentCodingAccountWeights(ctx, now); listErr == nil {
		if existing, found := currentMap[in.AccountID]; found {
			prevWeight = FormatCodingPointWeightText(existing.PointWeight)
		}
	}

	actor := fmt.Sprintf("admin:%d", in.ActorUserID)
	record, err := weightStore.AppendCodingAccountWeight(ctx, CodingAccountPointWeight{
		AccountID:   in.AccountID,
		Purpose:     purpose,
		EffectiveAt: effectiveAt,
		PointWeight: val.StringFixed(8),
		Actor:       actor,
		Note:        note,
	})
	if err != nil {
		return nil, err
	}
	record.PointWeight = FormatCodingPointWeightText(record.PointWeight)

	slog.Info("parent_point_weight_updated",
		"actor", actor,
		"account_id", in.AccountID,
		"purpose", purpose,
		"previous_weight", prevWeight,
		"point_weight", normalizedWeight,
		"effective_at", record.EffectiveAt,
	)

	return &SetParentPointWeightResult{
		AccountID:      in.AccountID,
		AccountName:    name,
		Platform:       platform,
		Purpose:        purpose,
		PreviousWeight: prevWeight,
		CurrentWeight:  record.PointWeight,
		Record:         record,
	}, nil
}
