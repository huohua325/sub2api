package service

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/big"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
	"golang.org/x/sync/errgroup"
)

// OfficialPointStore loads parent snapshots and one window aggregate.
type OfficialPointStore interface {
	ListOfficialParents(ctx context.Context) ([]UsageMonitorParentRow, error)
	SumOfficialWindowCost(ctx context.Context, userID int64, windows []UsageMonitorWindowQuery, resetGap time.Duration) ([]OfficialWindowCost, error)
}

// OfficialPointService reads personal point ledgers and meters upstream changes
// in the background. Authentication and dashboard reads perform no upstream I/O.
type OfficialPointService struct {
	settings   *SettingService
	store      OfficialPointStore
	grok       *GrokQuotaService
	codexQuota *OpenAIQuotaService
	notifier   SubscriptionAlertNotifier
	now        func() time.Time

	mu               sync.Mutex
	probed           map[int64]time.Time
	alertedAnomalies map[int64]time.Time
	isolatedGroups   map[int64]string
	isolatedGroupsAt time.Time

	// Used only by the background metering loop.
	healthCheckedAt   time.Time
	healthAlertedAt   map[string]time.Time
	healthFailedTasks int

	workerMu     sync.Mutex
	workerCancel context.CancelFunc
	workerDone   chan struct{}
}

func (s *OfficialPointService) SetAlertNotifier(notifier SubscriptionAlertNotifier) {
	if s != nil {
		s.notifier = notifier
	}
}

func (s *OfficialPointService) NotifyGrok429(account *Account) {
	if s != nil && s.grok != nil {
		s.grok.Notify429ForTokenRefresh(account)
	}
}

// CodingQuotaPoolReader reads the single wallet a gateway request would charge.
// A nil reading without an error means the wallet does not exist.
type CodingQuotaPoolReader interface {
	ReadCodingQuotaPool(ctx context.Context, userID int64, purpose string, groupID int64, now time.Time) (*CodingQuotaReading, error)
}

type codingMeterAnomalyReader interface {
	ListCodingMeterAnomalies(ctx context.Context) (map[int64]CodingMeterAnomaly, error)
}

func NewOfficialPointService(settings *SettingService, store OfficialPointStore, grok *GrokQuotaService) *OfficialPointService {
	return &OfficialPointService{
		settings: settings,
		store:    store,
		grok:     grok,
		now:      time.Now,
		probed:   map[int64]time.Time{},
	}
}

func (s *OfficialPointService) Enabled(ctx context.Context) bool {
	// Coding groups always use personal point ledgers. The retired switch no
	// longer enables a non-accumulating yuan-wallet fallback.
	return s != nil
}

func (s *OfficialPointService) Budget(ctx context.Context) OfficialPointBudget {
	if s == nil || s.settings == nil {
		return DefaultOfficialPointBudget()
	}
	return s.settings.GetOfficialPointBudget(ctx)
}

// PrepareParents refreshes a stale Grok billing snapshot in memory. A failed
// probe leaves the row that was loaded before the call.
func (s *OfficialPointService) PrepareParents(ctx context.Context, rows []UsageMonitorParentRow) []UsageMonitorParentRow {
	if s == nil {
		return rows
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	out := append([]UsageMonitorParentRow(nil), rows...)
	for i := range out {
		if out[i].Platform != PlatformGrok {
			continue
		}
		if !s.grokNeedsProbe(out[i], now) || !s.allowProbe(out[i].ID, now) || s.grok == nil {
			continue
		}
		result, err := s.grok.ProbeBilling(ctx, out[i].ID)
		if err != nil || result == nil || result.Billing == nil {
			continue
		}
		applyGrokBilling(&out[i], result.Billing)
	}
	return out
}

func (s *OfficialPointService) grokNeedsProbe(row UsageMonitorParentRow, now time.Time) bool {
	_, _, observed, source, _ := grokOfficial(grokSnapshotExtra(row), now)
	if source == "grok_billing_no_weekly_percent" || source == "none" || observed == nil {
		return true
	}
	return now.Sub(*observed) >= openAIProbeCacheTTL
}

func (s *OfficialPointService) allowProbe(accountID int64, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.probed == nil {
		s.probed = map[int64]time.Time{}
	}
	if last, ok := s.probed[accountID]; ok && now.Sub(last) < openAIProbeCacheTTL {
		return false
	}
	s.probed[accountID] = now
	return true
}

func applyGrokBilling(row *UsageMonitorParentRow, billing *xai.BillingSummary) {
	raw, err := json.Marshal(billing)
	if err != nil {
		return
	}
	var snap map[string]any
	if err := json.Unmarshal(raw, &snap); err != nil {
		return
	}
	row.GrokUsagePercent = snapshotString(snap["usage_percent"])
	row.GrokPeriodStart = snapshotString(snap["period_start"])
	row.GrokPeriodEnd = snapshotString(snap["period_end"])
	row.GrokPeriodType = snapshotString(snap["period_type"])
	row.GrokPlan = snapshotString(snap["plan"])
	row.GrokWeeklyUpdatedAt = snapshotString(snap["weekly_updated_at"])
	row.GrokUpdatedAt = snapshotString(snap["updated_at"])
	row.GrokFetchedAt = snapshotString(snap["fetched_at"])
}

func snapshotString(value any) *string {
	if value == nil {
		return nil
	}
	switch typed := value.(type) {
	case string:
		if typed == "" {
			return nil
		}
		return &typed
	case float64:
		text := strconv.FormatFloat(typed, 'f', -1, 64)
		return &text
	default:
		return nil
	}
}

// CardsForUser returns one Codex result and one Grok result. Several parent
// accounts of the same platform are added into that one person total. A parent
// that is no longer scheduled still counts while its official window is open.
// It may refresh a stale Grok billing snapshot. Student page reads use
// CardsForUserStored so a dashboard refresh does not probe upstream.
func (s *OfficialPointService) CardsForUser(ctx context.Context, userID int64) map[string]OfficialPointResult {
	return s.pointsForUser(ctx, userID, true)
}

// CardsForUserStored reads the durable personal ledger in production.
func (s *OfficialPointService) CardsForUserStored(ctx context.Context, userID int64) map[string]OfficialPointResult {
	if s != nil {
		if ledger, ok := s.store.(CodingQuotaLedger); ok {
			now := time.Now().UTC()
			if s.now != nil {
				now = s.now()
			}
			cards := map[string]OfficialPointResult{
				PurposeOpenAI: {Blocked: true, DataStatus: "error"}, PurposeGrok: {Blocked: true, DataStatus: "error"},
			}
			readings, err := ledger.ReadCodingQuotas(ctx, []int64{userID}, now)
			if err != nil {
				return cards
			}
			budget := s.Budget(ctx)
			for _, reading := range readings {
				key := CodingQuotaPoolKey(reading.Purpose, reading.GroupID)
				cards[key] = codingQuotaResult(reading, budget.ForPool(reading.Purpose, reading.GroupID))
			}
			s.applyCodingActivitiesForReadings(ctx, userID, now, cards, readings)
			return cards
		}
	}
	cards := s.pointsForUser(ctx, userID, false)
	if s != nil {
		s.applyCodingActivities(ctx, userID, time.Now().UTC(), cards)
	}
	return cards
}

// Blocks reports whether this person's summed Codex or Grok points have reached
// the per-person cap. A ledger failure blocks instead of granting free usage.
func (s *OfficialPointService) Blocks(ctx context.Context, userID int64, purpose string) (blocked bool, checked bool) {
	return s.BlocksForGroup(ctx, userID, purpose, 0)
}

// BlocksForGroup checks either the shared platform pool (groupID <= 0) or one
// isolated coding group pool (groupID > 0).
func (s *OfficialPointService) BlocksForGroup(ctx context.Context, userID int64, purpose string, groupID int64) (blocked bool, checked bool) {
	checked, err := s.CheckPool(ctx, userID, purpose, groupID)
	return err != nil, checked
}

// CheckPool is BlocksForGroup with the reason: ErrCodingQuotaExhausted for a used
// up wallet, ErrCodingQuotaUnavailable when the ledger cannot be read. Both block.
func (s *OfficialPointService) CheckPool(ctx context.Context, userID int64, purpose string, groupID int64) (checked bool, err error) {
	if s == nil || s.store == nil {
		return false, nil
	}
	if purpose != PurposeOpenAI && purpose != PurposeGrok {
		return false, nil
	}
	card := s.poolCard(ctx, userID, purpose, groupID)
	if card.DataStatus == "error" {
		if CodingControlMode(purpose) == "enforce" {
			return true, nil
		} // Selected-parent admission returns the authoritative 503.
		return true, ErrCodingQuotaUnavailable
	}
	if card.Blocked {
		return true, ErrCodingQuotaExhausted
	}
	return true, nil
}

func (s *OfficialPointService) poolCard(ctx context.Context, userID int64, purpose string, groupID int64) OfficialPointResult {
	failed := OfficialPointResult{Blocked: true, DataStatus: "error"}
	if reader, ok := s.store.(CodingQuotaPoolReader); ok {
		now := time.Now()
		if s.now != nil {
			now = s.now()
		}
		reading, err := reader.ReadCodingQuotaPool(ctx, userID, purpose, groupID, now)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("coding_quota_read_failed", "purpose", purpose, "error", err)
			}
			return failed
		}
		if reading == nil {
			return failed
		}
		return codingQuotaResult(*reading, s.Budget(ctx).ForPool(purpose, groupID))
	}
	card, ok := s.pointsForUser(ctx, userID, false)[CodingQuotaPoolKey(purpose, groupID)]
	if !ok && groupID > 0 {
		// Fall back to fail-closed error when an enabled isolated pool reading is missing.
		return failed
	}
	return card
}

func (s *OfficialPointService) pointsForUser(ctx context.Context, userID int64, probe bool) map[string]OfficialPointResult {
	out := map[string]OfficialPointResult{}
	if s == nil || s.store == nil {
		return out
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}
	if ledger, ok := s.store.(CodingQuotaLedger); ok {
		for _, purpose := range []string{PurposeOpenAI, PurposeGrok} {
			out[purpose] = OfficialPointResult{Blocked: true, DataStatus: "error"}
		}
		readings, err := ledger.ReadCodingQuotas(ctx, []int64{userID}, now)
		if err != nil {
			return out
		}
		budget := s.Budget(ctx)
		for _, reading := range readings {
			key := CodingQuotaPoolKey(reading.Purpose, reading.GroupID)
			out[key] = codingQuotaResult(reading, budget.ForPool(reading.Purpose, reading.GroupID))
		}
		return out
	}
	rows, err := s.store.ListOfficialParents(ctx)
	if err != nil {
		return out
	}
	if probe {
		rows = s.PrepareParents(ctx, rows)
	}
	budget := s.Budget(ctx)
	windows := make([]UsageMonitorWindowQuery, 0, len(rows))
	meta := make([]snapshotParent, 0, len(rows))
	for _, row := range rows {
		decision, start, ok := snapshotWindow(row, now)
		if !ok {
			meta = append(meta, snapshotParent{row: row})
			continue
		}
		windows = append(windows, UsageMonitorWindowQuery{ParentID: row.ID, Reset: decision.Point.Reset, Start: start})
		meta = append(meta, snapshotParent{row: row, decision: decision, start: start, ok: true})
	}
	costs, err := s.store.SumOfficialWindowCost(ctx, userID, windows, officialWindowResetGap)
	if err != nil {
		return out
	}
	byParent := map[int64]OfficialWindowCost{}
	for _, cost := range costs {
		byParent[cost.ParentID] = cost
	}
	grouped := map[string][]OfficialPointInput{}
	resets := map[string]*time.Time{}
	allResets := map[string][]time.Time{}
	for _, item := range meta {
		if !item.ok {
			continue
		}
		purpose := monitorPurpose(item.row.Platform)
		if purpose == "" {
			continue
		}
		cost := byParent[item.row.ID]
		percent := item.decision.Point.PercentText
		grouped[purpose] = append(grouped[purpose], OfficialPointInput{
			Platform: item.row.Platform,
			U:        cost.UserCost,
			S:        cost.TotalCost,
			P:        &percent,
		})
		if item.decision.Point.Reset.IsZero() {
			continue
		}
		reset := item.decision.Point.Reset
		allResets[purpose] = append(allResets[purpose], reset)
		if current, ok := resets[purpose]; !ok || current == nil || reset.Before(*current) {
			resets[purpose] = &reset
		}
	}
	for _, purpose := range []string{PurposeOpenAI, PurposeGrok} {
		card := OfficialPointsForPurpose(grouped[purpose], budget.ForPurpose(purpose), resets[purpose])
		card.OfficialResets = allResets[purpose]
		out[purpose] = card
	}
	return out
}

type snapshotParent struct {
	row      UsageMonitorParentRow
	decision windowDecision
	start    time.Time
	ok       bool
}

func snapshotWindow(row UsageMonitorParentRow, now time.Time) (windowDecision, time.Time, bool) {
	snap, periodStart, periodEnd := readParentSnapshot(row, now)
	if snap == nil {
		return windowDecision{}, time.Time{}, false
	}
	start := officialWindowStart(row.Platform, snap.Reset, periodStart, periodEnd)
	return windowDecision{HasWindow: true, From: usageMonitorPercentSnapshot, Point: *snap}, start, true
}

// ApplyMonitor overlays snapshot points onto an assembled admin view.
func (s *OfficialPointService) ApplyMonitor(ctx context.Context, view *UsageMonitorView) {
	if s == nil || view == nil {
		return
	}
	budget := DefaultOfficialPointBudget()
	if s.settings != nil {
		budget = s.settings.GetOfficialPointBudget(ctx)
	}
	if isoStore, ok := s.store.(IsolatedCodingGroupStore); ok {
		if groups, gErr := isoStore.ListIsolatedCodingGroups(ctx); gErr == nil {
			for i := range groups {
				if groups[i].Enabled {
					groups[i].PointBudget = budget.ForPool(groups[i].Purpose, groups[i].GroupID)
				} else {
					groups[i].PointBudget = budget.ForPurpose(groups[i].Purpose)
				}
			}
			view.IsolatedGroups = groups
		}
	}
	if ledger, ok := s.store.(CodingQuotaLedger); ok {
		ids := make([]int64, 0, len(view.Users))
		for _, user := range view.Users {
			ids = append(ids, user.ID)
		}
		var (
			readings       []CodingQuotaReading
			readingsErr    error
			meterAnomalies map[int64]CodingMeterAnomaly
			accountWeights map[int64]CodingAccountPointWeight
		)
		g, gctx := errgroup.WithContext(ctx)
		g.Go(func() error {
			readings, readingsErr = ledger.ReadCodingQuotas(gctx, ids, view.GeneratedAt)
			return nil
		})
		g.Go(func() error {
			if reader, ok := s.store.(codingMeterAnomalyReader); ok {
				meterAnomalies, _ = reader.ListCodingMeterAnomalies(gctx)
			}
			return nil
		})
		g.Go(func() error {
			if reader, ok := s.store.(codingAccountWeightReader); ok {
				accountWeights, _ = reader.ListCurrentCodingAccountWeights(gctx, view.GeneratedAt)
			}
			return nil
		})
		_ = g.Wait()
		err := readingsErr
		byUser := map[int64]map[string]OfficialPointResult{}
		isolatedReadingsByUser := map[int64][]CodingQuotaReading{}
		for _, reading := range readings {
			if byUser[reading.UserID] == nil {
				byUser[reading.UserID] = map[string]OfficialPointResult{}
			}
			key := CodingQuotaPoolKey(reading.Purpose, reading.GroupID)
			byUser[reading.UserID][key] = codingQuotaResult(reading, budget.ForPool(reading.Purpose, reading.GroupID))
			if reading.GroupID > 0 {
				isolatedReadingsByUser[reading.UserID] = append(isolatedReadingsByUser[reading.UserID], reading)
			}
		}
		applyMonitorCapacityAccounts(view, readings, err)
		for i := range view.Parents {
			text := budget.ForPurpose(view.Parents[i].Purpose)
			if text != "" {
				view.Parents[i].PointBudget = &text
			}
			if anomaly, ok := meterAnomalies[view.Parents[i].AccountID]; ok {
				copied := anomaly
				view.Parents[i].MeterAnomaly = &copied
			}
			if accountWeights != nil {
				if weight, ok := accountWeights[view.Parents[i].AccountID]; ok {
					effective := weight.EffectiveAt.UTC()
					view.Parents[i].PointWeight = FormatCodingPointWeightText(weight.PointWeight)
					view.Parents[i].PointWeightConfigured = true
					view.Parents[i].PointWeightEffectiveAt = &effective
					view.Parents[i].PointWeightNote = weight.Note
				} else {
					view.Parents[i].PointWeight = defaultCodingAccountPointWeight
				}
			}
		}
		summaries := map[int64]map[string]CodingReservationSummary{}
		if store, ok := s.store.(CodingSummaryStore); ok {
			var rows []CodingReservationSummary
			var summaryErr error
			if batch, ok := s.store.(CodingSummaryReadingStore); ok && err == nil {
				rows, summaryErr = batch.ReadCodingReservationSummariesForReadings(ctx, readings, view.GeneratedAt)
			} else {
				rows, summaryErr = store.ReadCodingReservationSummaries(ctx, ids, view.GeneratedAt)
			}
			if summaryErr == nil {
				for _, v := range rows {
					if summaries[v.UserID] == nil {
						summaries[v.UserID] = map[string]CodingReservationSummary{}
					}
					summaries[v.UserID][CodingQuotaPoolKey(v.Purpose, v.GroupID)] = v
				}
			}
		}
		for i := range view.Users {
			for j := range view.Users[i].Wallets {
				wallet := &view.Users[i].Wallets[j]
				if wallet.Purpose != PurposeOpenAI && wallet.Purpose != PurposeGrok {
					continue
				}
				card := byUser[view.Users[i].ID][wallet.Purpose]
				if summary, ok := summaries[view.Users[i].ID][wallet.Purpose]; ok {
					wallet.CodingControl = &summary
				}
				wallet.StudentPercent, wallet.OfficialPoints = card.Percent, card.Points
				wallet.PointBudget = stringPtr(budget.ForPurpose(wallet.Purpose))
				wallet.Blocked, wallet.PendingPoints, wallet.DataStatus = card.Blocked, card.Pending, card.DataStatus
				if err != nil {
					wallet.DataStatus = "error"
					wallet.Blocked = true
				}
				wallet.ManualPoints = "0"
				wallet.Period = "week"
				if card.PeriodStart != nil {
					wallet.WindowStart = *card.PeriodStart
				}
				if card.Reset != nil {
					wallet.ResetsAt = *card.Reset
				}
				wallet.PointsObservedAt = card.UpdatedAt
			}
			for _, reading := range isolatedReadingsByUser[view.Users[i].ID] {
				key := CodingQuotaPoolKey(reading.Purpose, reading.GroupID)
				card := byUser[view.Users[i].ID][key]
				gid := reading.GroupID
				wallet := UsageMonitorWallet{
					Purpose:          key,
					BasePurpose:      reading.Purpose,
					GroupID:          &gid,
					GroupName:        reading.GroupName,
					LimitAmount:      "0",
					StoredUsedAmount: "0",
					EffectiveUsedAmount: "0",
					StudentPercent:   card.Percent,
					OfficialPoints:   card.Points,
					PointBudget:      stringPtr(budget.ForPool(reading.Purpose, reading.GroupID)),
					ManualPoints:     "0",
					Period:           "week",
					Blocked:          card.Blocked,
					PendingPoints:    card.Pending,
					DataStatus:       card.DataStatus,
					PointsObservedAt: card.UpdatedAt,
				}
				if summary, ok := summaries[view.Users[i].ID][key]; ok {
					copied := summary
					wallet.CodingControl = &copied
				}
				if err != nil {
					wallet.DataStatus = "error"
					wallet.Blocked = true
				}
				if card.PeriodStart != nil {
					wallet.WindowStart = *card.PeriodStart
				}
				if card.Reset != nil {
					wallet.ResetsAt = *card.Reset
				}
				view.Users[i].Wallets = append(view.Users[i].Wallets, wallet)
			}
		}
		return
	}
	for i := range view.Parents {
		text := budget.ForPurpose(view.Parents[i].Purpose)
		if text == "" {
			continue
		}
		view.Parents[i].PointBudget = &text
	}
	for i := range view.Users {
		for j := range view.Users[i].Wallets {
			wallet := &view.Users[i].Wallets[j]
			if wallet.Purpose != PurposeOpenAI && wallet.Purpose != PurposeGrok {
				continue
			}
			result := pointsFromParents(view.Parents, view.Users[i].ID, wallet.Purpose, budget.ForPurpose(wallet.Purpose))
			wallet.StudentPercent = result.Percent
			wallet.OfficialPoints = result.Points
			wallet.PointBudget = stringPtr(budget.ForPurpose(wallet.Purpose))
			wallet.ManualPoints = "0"
		}
	}
}

func applyMonitorCapacityAccounts(view *UsageMonitorView, readings []CodingQuotaReading, readErr error) {
	if readErr != nil {
		for i := range view.Parents {
			for j := range view.Parents[i].Users {
				view.Parents[i].Users[j].LedgerStatus = "error"
			}
		}
		return
	}
	parents := make(map[int64]*UsageMonitorParent, len(view.Parents))
	known := make(map[int64]map[string]bool, len(readings))
	for _, reading := range readings {
		if known[reading.UserID] == nil {
			known[reading.UserID] = make(map[string]bool)
		}
		known[reading.UserID][reading.Purpose] = true
	}
	for i := range view.Parents {
		parent := &view.Parents[i]
		parents[parent.AccountID] = parent
		for j := range parent.Users {
			row := &parent.Users[j]
			row.LedgerStatus = "error"
			if known[row.UserID][parent.Purpose] {
				// A personal rollover can leave official-window costs but no
				// current personal requests. Its attribution is zero, not a fee share.
				row.LedgerPoints = stringPtr("0.00000000")
				row.LedgerSettled = stringPtr("0.00000000")
				row.LedgerPending = stringPtr("0.00000000")
				row.LedgerStatus = "current"
			}
		}
	}
	type parentUserKey struct {
		accountID int64
		userID    int64
	}
	type parentUserAgg struct {
		used           *big.Rat
		pending        *big.Rat
		pendingCount   int
		unmeteredCount int
		invalid        bool
	}
	aggregated := make(map[parentUserKey]*parentUserAgg)
	for _, reading := range readings {
		for _, account := range reading.Accounts {
			parent := parents[account.AccountID]
			if parent == nil || parent.Purpose != reading.Purpose {
				continue
			}
			key := parentUserKey{accountID: account.AccountID, userID: reading.UserID}
			agg := aggregated[key]
			if agg == nil {
				agg = &parentUserAgg{used: new(big.Rat), pending: new(big.Rat)}
				aggregated[key] = agg
			}
			used, usedOK := parseDecimal(account.Used)
			pending, pendingOK := parseDecimal(account.Pending)
			if !usedOK || !pendingOK {
				agg.invalid = true
				continue
			}
			agg.used.Add(agg.used, used)
			agg.pending.Add(agg.pending, pending)
			agg.pendingCount += account.PendingCount
			agg.unmeteredCount += account.UnmeteredCount
		}
	}
	for key, agg := range aggregated {
		parent := parents[key.accountID]
		idx := -1
		for j := range parent.Users {
			if parent.Users[j].UserID == key.userID {
				idx = j
				break
			}
		}
		if idx < 0 {
			idx = len(parent.Users)
			parent.Users = append(parent.Users, UsageMonitorParentUser{UserID: key.userID, GatewayActualCost: "0"})
		}
		row := &parent.Users[idx]
		if agg.invalid {
			row.LedgerStatus = "error"
			continue
		}
		row.LedgerSettled = stringPtr(formatFixedHalfAway(agg.used, 8))
		row.LedgerPending = stringPtr(formatFixedHalfAway(agg.pending, 8))
		row.LedgerPoints = stringPtr(formatFixedHalfAway(new(big.Rat).Add(agg.used, agg.pending), 8))
		row.LedgerStatus = "current"
		if agg.pendingCount > 0 {
			row.LedgerStatus = "pending"
		}
		if agg.unmeteredCount > 0 {
			row.LedgerStatus = "partial"
		}
	}
	for i := range view.Parents {
		sort.Slice(view.Parents[i].Users, func(a, b int) bool { return view.Parents[i].Users[a].UserID < view.Parents[i].Users[b].UserID })
	}
}

func pointsFromParents(parents []UsageMonitorParent, userID int64, purpose, budget string) OfficialPointResult {
	var sum *big.Rat
	var earliest *time.Time
	for _, parent := range parents {
		if parent.Purpose != purpose || parent.OfficialUsedPercent == nil {
			continue
		}
		var share *string
		for _, row := range parent.Users {
			if row.UserID == userID {
				share = row.ObservedShare
			}
		}
		if share == nil {
			share = stringPtr("0")
		}
		part, ok := parseDecimal(*share)
		if !ok {
			continue
		}
		if sum == nil {
			sum = new(big.Rat)
		}
		sum.Add(sum, part)
		if parent.OfficialResetAt != nil && (earliest == nil || parent.OfficialResetAt.Before(*earliest)) {
			reset := *parent.OfficialResetAt
			earliest = &reset
		}
	}
	if sum == nil {
		return OfficialPointResult{}
	}
	text := formatObservedShare(sum, sum)
	limit, err := ParseOfficialPointBudget(budget)
	if err != nil {
		return OfficialPointResult{Points: &text}
	}
	percent := StudentFacingPercent(sum, limit)
	return OfficialPointResult{Points: &text, Percent: &percent, Reset: earliest, Blocked: sum.Cmp(limit) >= 0}
}

func stringPtr(value string) *string {
	return &value
}
