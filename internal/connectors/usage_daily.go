package connectors

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/yogasw/wick/internal/entity"
)

// Connector usage rollup: connector_runs is purged after a few days, so
// every finished run also bumps one connector_usage_daily row (see
// entity.ConnectorUsageDaily). The usage_connectors report reads only
// the rollup, so it reaches back as far as the rollup does.

// UsageDay is the rollup's day key for t: the server-local date.
func UsageDay(t time.Time) string { return t.Local().Format("2006-01-02") }

// usageConflict adds the incoming counts to an existing row and widens
// its first/last bounds. CASE rather than LEAST/GREATEST, which SQLite
// lacks.
var usageConflict = clause.OnConflict{
	Columns: []clause.Column{{Name: "day"}, {Name: "connector_id"}, {Name: "operation_key"}, {Name: "agent_id"}, {Name: "user_id"}, {Name: "source"}},
	DoUpdates: clause.Assignments(map[string]any{
		"calls":    gorm.Expr("connector_usage_daily.calls + excluded.calls"),
		"errors":   gorm.Expr("connector_usage_daily.errors + excluded.errors"),
		"first_at": gorm.Expr("CASE WHEN excluded.first_at < connector_usage_daily.first_at THEN excluded.first_at ELSE connector_usage_daily.first_at END"),
		"last_at":  gorm.Expr("CASE WHEN excluded.last_at > connector_usage_daily.last_at THEN excluded.last_at ELSE connector_usage_daily.last_at END"),
	}),
}

// usageRowOf is the one-call rollup row for a finished run.
func usageRowOf(run *entity.ConnectorRun, userID string, status entity.ConnectorRunStatus, at time.Time) entity.ConnectorUsageDaily {
	row := entity.ConnectorUsageDaily{
		Day: UsageDay(at), ConnectorID: run.ConnectorID, OperationKey: run.OperationKey,
		AgentID: run.AgentID, UserID: userID, Source: run.Source,
		Calls: 1, FirstAt: at, LastAt: at,
	}
	if status == entity.ConnectorRunStatusError {
		row.Errors = 1
	}
	return row
}

// RecordUsage counts one finished run in the daily rollup: a single
// upsert. userID is who asked (the requester of a lent run).
func (r *Repo) RecordUsage(ctx context.Context, run *entity.ConnectorRun, userID string, status entity.ConnectorRunStatus, at time.Time) error {
	row := usageRowOf(run, userID, status, at)
	return r.db.WithContext(ctx).Clauses(usageConflict).Create(&row).Error
}

// ListUsageDaily returns the rollup rows for days in [sinceDay, untilDay]
// (YYYY-MM-DD, "" = open end).
func (r *Repo) ListUsageDaily(ctx context.Context, sinceDay, untilDay string) ([]entity.ConnectorUsageDaily, error) {
	q := r.db.WithContext(ctx).Model(&entity.ConnectorUsageDaily{})
	if sinceDay != "" {
		q = q.Where("day >= ?", sinceDay)
	}
	if untilDay != "" {
		q = q.Where("day <= ?", untilDay)
	}
	var out []entity.ConnectorUsageDaily
	return out, q.Find(&out).Error
}

// usageBackfillRun is the slice of a run (and its lend) the backfill reads.
type usageBackfillRun struct {
	ConnectorID  string
	OperationKey string
	AgentID      string
	UserID       string
	CallerUserID string
	Source       entity.ConnectorRunSource
	Status       entity.ConnectorRunStatus
	StartedAt    time.Time
	EndedAt      *time.Time
}

// BackfillUsageDaily folds the connector_runs rows the rollup has not
// counted yet into it: every finished run that ended before the
// rollup's earliest first_at (all of them on an empty rollup). Live
// writes only ever add later runs, so a second call finds nothing new —
// safe to run on every boot. Returns the number of runs folded in.
func (r *Repo) BackfillUsageDaily(ctx context.Context) (int, error) {
	db := r.db.WithContext(ctx)
	// The earliest row, read as a row rather than MIN(): an aggregate
	// loses the column type on some drivers.
	var first []entity.ConnectorUsageDaily
	if err := db.Order("first_at").Limit(1).Find(&first).Error; err != nil {
		return 0, err
	}
	q := db.Table("connector_runs AS r").
		Select("r.connector_id, r.operation_key, r.agent_id, r.user_id, l.caller_user_id, r.source, r.status, r.started_at, r.ended_at").
		Joins("LEFT JOIN connector_run_lends AS l ON l.run_id = r.id").
		Where("r.status <> ?", entity.ConnectorRunStatusRunning)
	if len(first) > 0 {
		q = q.Where("COALESCE(r.ended_at, r.started_at) < ?", first[0].FirstAt)
	}
	var runs []usageBackfillRun
	if err := q.Find(&runs).Error; err != nil {
		return 0, err
	}
	rows := foldUsage(runs)
	if len(rows) == 0 {
		return 0, nil
	}
	if err := db.Clauses(usageConflict).CreateInBatches(rows, 200).Error; err != nil {
		return 0, err
	}
	return len(runs), nil
}

// foldUsage aggregates runs into rollup rows, keyed like the table.
func foldUsage(runs []usageBackfillRun) []entity.ConnectorUsageDaily {
	idx := map[[6]string]int{}
	var out []entity.ConnectorUsageDaily
	for _, x := range runs {
		at := x.StartedAt
		if x.EndedAt != nil {
			at = *x.EndedAt
		}
		user := x.UserID
		if x.CallerUserID != "" {
			user = x.CallerUserID
		}
		run := &entity.ConnectorRun{ConnectorID: x.ConnectorID, OperationKey: x.OperationKey, AgentID: x.AgentID, Source: x.Source}
		row := usageRowOf(run, user, x.Status, at)
		k := [6]string{row.Day, row.ConnectorID, row.OperationKey, row.AgentID, row.UserID, string(row.Source)}
		i, ok := idx[k]
		if !ok {
			idx[k] = len(out)
			out = append(out, row)
			continue
		}
		o := &out[i]
		o.Calls += row.Calls
		o.Errors += row.Errors
		if at.Before(o.FirstAt) {
			o.FirstAt = at
		}
		if at.After(o.LastAt) {
			o.LastAt = at
		}
	}
	return out
}

// RecordUsage counts a finished run in the daily rollup. Best effort:
// a failed write is logged by the caller and never fails the call.
func (s *Service) RecordUsage(ctx context.Context, run *entity.ConnectorRun, userID string, status entity.ConnectorRunStatus, at time.Time) error {
	return s.repo.RecordUsage(ctx, run, userID, status, at)
}

// UsageDaily reads the rollup for a day range (see Repo.ListUsageDaily).
func (s *Service) UsageDaily(ctx context.Context, sinceDay, untilDay string) ([]entity.ConnectorUsageDaily, error) {
	return s.repo.ListUsageDaily(ctx, sinceDay, untilDay)
}

// BackfillUsageDaily folds runs that predate the rollup into it (see
// Repo.BackfillUsageDaily).
func (s *Service) BackfillUsageDaily(ctx context.Context) (int, error) {
	return s.repo.BackfillUsageDaily(ctx)
}
