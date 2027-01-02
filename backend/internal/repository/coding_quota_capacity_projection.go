package repository

import "fmt"

// Capacity conversion is a read projection. The append-only events, original
// charges and corrections remain the audit source; reads never create refunds.
// Descending suffix products keep numeric arithmetic exact for multiple changes.
func codingCapacityCTE(asOf string) string {
	return fmt.Sprintf(`capacity_steps AS (
 SELECT e.*,ROW_NUMBER() OVER(PARTITION BY account_id,purpose ORDER BY effective_at DESC,id DESC) step
 FROM coding_quota_capacity_events e WHERE effective_at<=%s
), capacity_factors AS (
 SELECT account_id,purpose,effective_at,window_end,previous_rate,capacity_factor::numeric AS factor,step
 FROM capacity_steps WHERE step=1
 UNION ALL
 SELECT e.account_id,e.purpose,e.effective_at,e.window_end,e.previous_rate,e.capacity_factor*f.factor,e.step
 FROM capacity_steps e JOIN capacity_factors f ON e.account_id=f.account_id AND e.purpose=f.purpose AND e.step=f.step+1
)`, asOf)
}

// codingProjectionEpochsCTE turns the append-only weight and capacity events into
// non-overlapping validity ranges. A ledger scan can then join each request to
// its epoch once instead of running ordered lookups for every row. It requires
// codingCapacityCTE with the same asOf earlier in the WITH list.
func codingProjectionEpochsCTE(asOf string) string {
	return fmt.Sprintf(`capacity_epochs AS (
 SELECT f.*,LAG(f.effective_at) OVER(PARTITION BY f.account_id,f.purpose ORDER BY f.effective_at) AS previous_at
 FROM capacity_factors f
), weight_epochs AS (
 SELECT account_id,purpose,point_weight,effective_at,
 LEAD(effective_at) OVER(PARTITION BY account_id,purpose ORDER BY effective_at,id) AS next_at
 FROM coding_quota_account_weights WHERE effective_at<=%s
)`, asOf)
}

// codingProjectionEpochsJoinSQL exposes at most one cap and one wt row per request,
// selecting the same events as codingCapacityFactorSQL and codingAccountWeightSQL.
func codingProjectionEpochsJoinSQL(alias string) string {
	return fmt.Sprintf(`
 LEFT JOIN capacity_epochs cap ON cap.account_id=%[1]s.account_id AND cap.purpose=%[1]s.purpose
   AND cap.effective_at>%[1]s.started_at AND (cap.previous_at IS NULL OR cap.previous_at<=%[1]s.started_at)
 LEFT JOIN weight_epochs wt ON wt.account_id=%[1]s.account_id AND wt.purpose=%[1]s.purpose
   AND wt.effective_at<=%[1]s.started_at AND (wt.next_at IS NULL OR wt.next_at>%[1]s.started_at)`, alias)
}

// Joined equivalents of the per-row projection helpers below.
const (
	codingJoinedCapacityFactorSQL = `CASE WHEN q.metering_source='api_fallback' THEN 1 ELSE COALESCE(cap.factor,1) END`
	codingJoinedPointWeightSQL    = `CASE WHEN q.metering_source='api_fallback' THEN 1 ELSE COALESCE(wt.point_weight,1) END`
)

func codingCapacityFactorSQL(account, purpose, basis string) string {
	return fmt.Sprintf(`COALESCE((SELECT f.factor FROM capacity_factors f
 WHERE f.account_id=%s AND f.purpose=%s AND f.effective_at>%s ORDER BY f.effective_at LIMIT 1),1)`, account, purpose, basis)
}

// API fallback points were fixed at their approved price version. A later
// subscription capacity event must never revalue those already settled points.
func codingRequestCapacityFactorSQL(alias string) string {
	return fmt.Sprintf(`CASE WHEN %s.metering_source='api_fallback' THEN 1 ELSE %s END`, alias,
		codingCapacityFactorSQL(alias+".account_id", alias+".purpose", alias+".started_at"))
}

// Account baseline point weights convert each parent's raw 0..100 official
// weekly percent into unified personal points (default 1 when unconfigured).
// Evaluating effective_at <= basis ensures later plan-tier changes never
// retroactively rewrite historical requests or earlier capacity stages.
func codingAccountWeightSQL(account, purpose, basis, asOf string) string {
	return fmt.Sprintf(`COALESCE((SELECT w.point_weight FROM coding_quota_account_weights w
 WHERE w.account_id=%s AND w.purpose=%s AND w.effective_at<=%s AND w.effective_at<=%s
 ORDER BY w.effective_at DESC,w.id DESC LIMIT 1),1)`, account, purpose, basis, asOf)
}

// API fallback charges are already denominated in fixed personal points and
// must never be rescaled by parent subscription baseline weights.
func codingRequestPointWeightSQL(alias, asOf string) string {
	return fmt.Sprintf(`CASE WHEN %s.metering_source='api_fallback' THEN 1 ELSE %s END`, alias,
		codingAccountWeightSQL(alias+".account_id", alias+".purpose", alias+".started_at", asOf))
}

// Re-estimate unresolved history only with evidence from the same official
// window and capacity stage. The unknown state and original estimate stay intact.
// A different/absent window, missing rate or later meter cannot manufacture an
// exact charge or silently turn an unknown request into a free settled request.
// The surrounding query must include codingProjectionEpochsJoinSQL("q").
func codingProjectedEstimateSQL(asOf string) string {
	return fmt.Sprintf(`CASE WHEN q.metering_source='subscription' AND q.state='unmetered' AND q.weight>0 THEN COALESCE(
 CASE WHEN cap.previous_rate>0
  AND q.official_window_end BETWEEN cap.window_end-INTERVAL '5 minutes' AND cap.window_end+INTERVAL '5 minutes'
  THEN q.weight*cap.previous_rate END,
 CASE WHEN m.points_per_weight>0 AND q.started_at>=COALESCE(m.calibration_started_at,'-infinity'::timestamptz)
  AND COALESCE(m.calibration_started_at,'-infinity'::timestamptz)<=%s AND m.observed_at<=%s+INTERVAL '1 minute'
  AND q.official_window_end BETWEEN m.window_end-INTERVAL '5 minutes' AND m.window_end+INTERVAL '5 minutes'
  THEN q.weight*m.points_per_weight END,q.estimated_points) ELSE q.estimated_points END`, asOf, asOf)
}

// Retries/account switches can refresh a reservation estimate after an expansion
// while its original request start still belongs to the old personal period.
// The append-only reserved event records the actual estimate basis in both old
// and new installations, avoiding a schema backfill or a second discount.
func codingReservationBasisSQL(asOf string) string {
	return fmt.Sprintf(`COALESCE((SELECT MAX(e.created_at) FROM coding_quota_reservation_events e
 WHERE e.reservation_id=r.id AND e.state='reserved' AND e.created_at<=%s),r.started_at)`, asOf)
}
