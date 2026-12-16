package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/shopspring/decimal"
)

// AppendCodingAccountWeight inserts one immutable baseline point weight row for
// a coding parent account under the parent meter advisory lock.
func (r *UsageMonitorRepository) AppendCodingAccountWeight(
	ctx context.Context,
	in service.CodingAccountPointWeight,
) (out service.CodingAccountPointWeight, err error) {
	if err := r.ready(); err != nil {
		return out, err
	}
	if in.AccountID <= 0 || (in.Purpose != service.PurposeOpenAI && in.Purpose != service.PurposeGrok) {
		return out, fmt.Errorf("valid parent account_id and coding purpose are required")
	}
	val, _, parseErr := service.ParseCodingPointWeight(in.PointWeight)
	if parseErr != nil {
		return out, parseErr
	}
	actor := strings.TrimSpace(in.Actor)
	note := strings.TrimSpace(in.Note)
	if actor == "" || utf8.RuneCountInString(actor) > 128 || note == "" || utf8.RuneCountInString(note) > 2000 {
		return out, fmt.Errorf("operator actor and note are required")
	}
	effectiveAt := in.EffectiveAt.UTC()
	if effectiveAt.IsZero() {
		effectiveAt = time.Now().UTC()
	}

	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer func() {
		if rollbackErr := tx.Rollback(); rollbackErr != nil && !errors.Is(rollbackErr, sql.ErrTxDone) && err == nil {
			err = rollbackErr
		}
	}()
	if err = lockCodingMeter(ctx, tx, in.AccountID); err != nil {
		return out, err
	}

	var weightText string
	err = tx.QueryRowContext(ctx, `INSERT INTO coding_quota_account_weights(
 account_id, purpose, effective_at, point_weight, actor, note)
 VALUES($1, $2, $3, $4::numeric, $5, $6)
 RETURNING id, account_id, purpose, effective_at, point_weight::text, actor, note, created_at`,
		in.AccountID, in.Purpose, effectiveAt, val.StringFixed(8), actor, note,
	).Scan(&out.ID, &out.AccountID, &out.Purpose, &out.EffectiveAt, &weightText, &out.Actor, &out.Note, &out.CreatedAt)
	if err != nil {
		return out, err
	}
	out.PointWeight = weightText
	return out, tx.Commit()
}

// ListCodingAccountWeights returns append-only weight history for one parent account.
func (r *UsageMonitorRepository) ListCodingAccountWeights(
	ctx context.Context,
	accountID int64,
	purpose string,
	limit int,
) ([]service.CodingAccountPointWeight, error) {
	if err := r.ready(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := r.db.QueryContext(ctx, `SELECT id, account_id, purpose, effective_at, point_weight::text, actor, note, created_at
 FROM coding_quota_account_weights
 WHERE account_id=$1 AND purpose=$2
 ORDER BY effective_at DESC, id DESC
 LIMIT $3`, accountID, purpose, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]service.CodingAccountPointWeight, 0)
	for rows.Next() {
		var item service.CodingAccountPointWeight
		if err := rows.Scan(&item.ID, &item.AccountID, &item.Purpose, &item.EffectiveAt, &item.PointWeight, &item.Actor, &item.Note, &item.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// ListCurrentCodingAccountWeights returns the latest active point weight row per
// parent account as of asOf.
func (r *UsageMonitorRepository) ListCurrentCodingAccountWeights(
	ctx context.Context,
	asOf time.Time,
) (map[int64]service.CodingAccountPointWeight, error) {
	if err := r.ready(); err != nil {
		return nil, err
	}
	if asOf.IsZero() {
		asOf = time.Now().UTC()
	}
	rows, err := r.db.QueryContext(ctx, `SELECT DISTINCT ON (account_id)
 id, account_id, purpose, effective_at, point_weight::text, actor, note, created_at
 FROM coding_quota_account_weights
 WHERE effective_at<=$1
 ORDER BY account_id, effective_at DESC, id DESC`, asOf.UTC())
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make(map[int64]service.CodingAccountPointWeight)
	for rows.Next() {
		var item service.CodingAccountPointWeight
		if err := rows.Scan(&item.ID, &item.AccountID, &item.Purpose, &item.EffectiveAt, &item.PointWeight, &item.Actor, &item.Note, &item.CreatedAt); err != nil {
			return nil, err
		}
		out[item.AccountID] = item
	}
	return out, rows.Err()
}

func readCodingAccountWeightTx(ctx context.Context, tx *sql.Tx, accountID int64, purpose string, asOf time.Time) (decimal.Decimal, error) {
	var text string
	err := tx.QueryRowContext(ctx,
		`SELECT `+codingAccountWeightSQL("$1", "$2", "$3::timestamptz", "$3::timestamptz")+`::text`,
		accountID, purpose, asOf.UTC(),
	).Scan(&text)
	if err != nil {
		return decimal.Zero, err
	}
	weight, parseErr := decimal.NewFromString(text)
	if parseErr != nil || !weight.IsPositive() {
		return decimal.NewFromInt(1), nil
	}
	return weight, nil
}
