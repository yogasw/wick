package connectors

import (
	"context"
	"testing"
	"time"

	"github.com/yogasw/wick/internal/entity"
)

// Each finished run bumps one rollup row: calls and errors add up, the
// first/last bounds widen, a different agent or person is its own row.
func TestRecordUsageUpserts(t *testing.T) {
	repo := NewRepo(newSQLite(t))
	ctx := context.Background()
	day := time.Date(2026, 3, 4, 10, 0, 0, 0, time.Local)
	run := &entity.ConnectorRun{ConnectorID: "conn-a", OperationKey: "list_items", AgentID: "agent-1", Source: entity.ConnectorRunSourceMCP}
	for i, st := range []entity.ConnectorRunStatus{entity.ConnectorRunStatusSuccess, entity.ConnectorRunStatusError, entity.ConnectorRunStatusSuccess} {
		if err := repo.RecordUsage(ctx, run, "user-a", st, day.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatalf("record: %v", err)
		}
	}
	if err := repo.RecordUsage(ctx, run, "user-b", entity.ConnectorRunStatusSuccess, day); err != nil {
		t.Fatalf("record: %v", err)
	}
	rows, err := repo.ListUsageDaily(ctx, "2026-03-04", "2026-03-04")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want one per person", rows)
	}
	for _, r := range rows {
		if r.UserID != "user-a" {
			continue
		}
		if r.Calls != 3 || r.Errors != 1 || r.Day != "2026-03-04" {
			t.Fatalf("user-a row = %+v", r)
		}
		if !r.FirstAt.Equal(day) || !r.LastAt.Equal(day.Add(2*time.Hour)) {
			t.Fatalf("bounds = %v .. %v", r.FirstAt, r.LastAt)
		}
	}
	if rows, _ := repo.ListUsageDaily(ctx, "2026-03-05", ""); len(rows) != 0 {
		t.Fatalf("day range ignored: %+v", rows)
	}
}

// The backfill folds existing runs in once (a lent run credited to who
// asked, running ones skipped) and a second call adds nothing.
func TestBackfillUsageDaily(t *testing.T) {
	db := newSQLite(t)
	repo := NewRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.Local)
	ended := func(d time.Duration) *time.Time { t := base.Add(d); return &t }
	runs := []entity.ConnectorRun{
		{ID: "r1", ConnectorID: "conn-a", OperationKey: "get_item", AgentID: "agent-1", UserID: "user-a", Source: entity.ConnectorRunSourceMCP, Status: entity.ConnectorRunStatusSuccess, StartedAt: base, EndedAt: ended(time.Minute)},
		{ID: "r2", ConnectorID: "conn-a", OperationKey: "get_item", AgentID: "agent-1", UserID: "user-a", Source: entity.ConnectorRunSourceMCP, Status: entity.ConnectorRunStatusError, StartedAt: base, EndedAt: ended(2 * time.Minute)},
		{ID: "r3", ConnectorID: "conn-b", OperationKey: "send", AgentID: "agent-1", UserID: "lender-1", Source: entity.ConnectorRunSourceMCP, Status: entity.ConnectorRunStatusSuccess, StartedAt: base, EndedAt: ended(24 * time.Hour)},
		{ID: "r4", ConnectorID: "conn-b", OperationKey: "send", UserID: "user-a", Source: entity.ConnectorRunSourceMCP, Status: entity.ConnectorRunStatusRunning, StartedAt: base},
	}
	for i := range runs {
		if err := db.Create(&runs[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Create(&entity.ConnectorRunLend{RunID: "r3", OnBehalfOf: "lender-1", CallerUserID: "user-c", CreatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	n, err := repo.BackfillUsageDaily(ctx)
	if err != nil || n != 3 {
		t.Fatalf("backfill = %d, %v; want 3 finished runs", n, err)
	}
	rows, _ := repo.ListUsageDaily(ctx, "", "")
	got := map[string]entity.ConnectorUsageDaily{}
	for _, r := range rows {
		got[r.Day+"/"+r.ConnectorID+"/"+r.UserID] = r
	}
	if r := got["2026-03-01/conn-a/user-a"]; r.Calls != 2 || r.Errors != 1 {
		t.Fatalf("conn-a row = %+v (all %+v)", r, rows)
	}
	if r := got["2026-03-02/conn-b/user-c"]; r.Calls != 1 {
		t.Fatalf("lent run must credit the requester on its end day: %+v", rows)
	}
	if n, err := repo.BackfillUsageDaily(ctx); err != nil || n != 0 {
		t.Fatalf("second backfill = %d, %v; want nothing", n, err)
	}
	if again, _ := repo.ListUsageDaily(ctx, "", ""); len(again) != len(rows) || again[0].Calls+again[1].Calls != rows[0].Calls+rows[1].Calls {
		t.Fatalf("second backfill changed the rollup: %+v", again)
	}
}

// With a live row already present, only runs that ended before it are
// folded in: the live write already counted the rest.
func TestBackfillSkipsRunsCountedLive(t *testing.T) {
	db := newSQLite(t)
	repo := NewRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 3, 1, 9, 0, 0, 0, time.Local)
	old, live := base, base.Add(time.Hour)
	for _, r := range []entity.ConnectorRun{
		{ID: "old", ConnectorID: "conn-a", OperationKey: "op", Source: entity.ConnectorRunSourceMCP, Status: entity.ConnectorRunStatusSuccess, StartedAt: old, EndedAt: &old},
		{ID: "live", ConnectorID: "conn-a", OperationKey: "op", Source: entity.ConnectorRunSourceMCP, Status: entity.ConnectorRunStatusSuccess, StartedAt: live, EndedAt: &live},
	} {
		r := r
		if err := db.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
	}
	liveRun := &entity.ConnectorRun{ConnectorID: "conn-a", OperationKey: "op", Source: entity.ConnectorRunSourceMCP}
	if err := repo.RecordUsage(ctx, liveRun, "", entity.ConnectorRunStatusSuccess, live); err != nil {
		t.Fatal(err)
	}
	if n, err := repo.BackfillUsageDaily(ctx); err != nil || n != 1 {
		t.Fatalf("backfill = %d, %v; want only the older run", n, err)
	}
	rows, _ := repo.ListUsageDaily(ctx, "", "")
	if len(rows) != 1 || rows[0].Calls != 2 || !rows[0].FirstAt.Equal(old) {
		t.Fatalf("rows = %+v", rows)
	}
}
