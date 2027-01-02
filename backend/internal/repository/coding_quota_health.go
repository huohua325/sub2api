package repository

import (
	"context"
	"database/sql"

	"github.com/Wei-Shaw/sub2api/internal/service"
)

// ReadCodingQuotaHealth is read-only monitoring over unfinished quota work.
func (r *UsageMonitorRepository) ReadCodingQuotaHealth(ctx context.Context, q service.CodingQuotaHealthQuery) (service.CodingQuotaHealth, error) {
	var out service.CodingQuotaHealth
	if err := r.ready(); err != nil {
		return out, err
	}
	var oldest sql.NullTime
	err := r.db.QueryRowContext(ctx, `SELECT
 COUNT(*) FILTER(WHERE state='pending' AND created_at<=$1),
 MIN(created_at) FILTER(WHERE state='pending' AND created_at<=$1),
 COALESCE(MAX(attempts) FILTER(WHERE state='pending' AND created_at<=$1),0),
 COUNT(*) FILTER(WHERE state='failed'),
 (SELECT COUNT(*) FROM coding_quota_reservations r WHERE r.state IN('reserved','sent','handoff','unresolved')
   AND r.state='unresolved' AND r.started_at>=$2)
 FROM coding_quota_billing_tasks WHERE state IN('pending','failed')`, q.PendingBefore.UTC(), q.UnresolvedSince.UTC()).
		Scan(&out.OverdueTasks, &oldest, &out.MaxAttempts, &out.FailedTasks, &out.Unresolved)
	if err != nil {
		return out, err
	}
	if oldest.Valid {
		out.OldestTask = oldest.Time
	}
	// Paused parents are intentionally not probed, so their age is not a fault.
	rows, err := r.db.QueryContext(ctx, `SELECT m.account_id,COALESCE(a.name,''),m.purpose,m.observed_at
 FROM coding_quota_meters m JOIN accounts a ON a.id=m.account_id
 WHERE a.deleted_at IS NULL AND a.parent_account_id IS NULL AND a.schedulable AND m.observed_at<$1 ORDER BY m.account_id`, q.ObservedBefore.UTC())
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var v service.CodingStaleMeter
		if err := rows.Scan(&v.AccountID, &v.Name, &v.Purpose, &v.ObservedAt); err != nil {
			return out, err
		}
		out.StaleMeters = append(out.StaleMeters, v)
	}
	return out, rows.Err()
}

var _ service.CodingQuotaHealthReader = (*UsageMonitorRepository)(nil)
var _ service.CodingQuotaPoolReader = (*UsageMonitorRepository)(nil)
