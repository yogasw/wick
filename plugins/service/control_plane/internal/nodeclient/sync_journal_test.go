package nodeclient

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestSyncJournalReplayAfterRestart(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "sync.db")
	open := func() (*sql.DB, *SyncJournal) {
		db, e := sql.Open("sqlite", path)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec("PRAGMA synchronous=FULL"); e != nil {
			t.Fatal(e)
		}
		j, e := NewSyncJournal(ctx, db, "workspace", "node")
		if e != nil {
			t.Fatal(e)
		}
		return db, j
	}
	db, j := open()
	req := SyncRequest{ID: "request-1", Kind: "delta", ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}
	count := 0
	run := func(context.Context) (SyncResult, error) { count++; return SyncPublished, nil }
	receipt, e := j.Handle(ctx, req, run)
	if e != nil || receipt.Result != SyncPublished || count != 1 {
		t.Fatalf("first run: %v", e)
	}
	db.Close()
	db, j = open()
	defer db.Close()
	repeat, e := j.Handle(ctx, req, run)
	if e != nil || repeat != receipt || count != 1 {
		t.Fatalf("duplicate: %v", e)
	}
	bad := req
	bad.ExpiresAt++
	if _, e = j.Handle(ctx, bad, run); e == nil || count != 1 {
		t.Fatal("accepted conflicting expiration")
	}
	req.ID = "request-2"
	if _, e = db.Exec("INSERT INTO wick_cp_sync_jobs VALUES(?,?,?,?,?)", "workspace", "node", req.ID, req.ExpiresAt, "running"); e != nil {
		t.Fatal(e)
	}
	receipt, e = j.Handle(ctx, req, run)
	if e != nil || receipt.Result != SyncFailed || count != 1 {
		t.Fatal("uncertain request reran")
	}
	req.ID = "request-3"
	receipt, e = j.Handle(ctx, req, func(context.Context) (SyncResult, error) { return SyncPublished, errors.New("publication uncertain") })
	if e != nil || receipt.Result != SyncFailed {
		t.Fatal("ambiguous publication reported success")
	}
	req.ID = "request-4"
	req.ExpiresAt = time.Now().UnixMilli() - 1
	if _, e = j.Handle(ctx, req, run); e == nil || count != 1 {
		t.Fatal("expired request ran")
	}
}

func TestSyncJournalReleasesClaimConnectionBeforeCallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.ExecContext(ctx, "PRAGMA synchronous=FULL"); err != nil {
		t.Fatal(err)
	}
	j, err := NewSyncJournal(ctx, db, "workspace", "node")
	if err != nil {
		t.Fatal(err)
	}
	req := SyncRequest{ID: "one-connection", Kind: "delta", ExpiresAt: time.Now().Add(time.Minute).UnixMilli()}
	runs := 0
	run := func(ctx context.Context) (SyncResult, error) {
		runs++
		var state string
		if err := db.QueryRowContext(ctx, "SELECT result FROM wick_cp_sync_jobs WHERE id=?", req.ID).Scan(&state); err != nil {
			return SyncFailed, err
		}
		if state != "running" {
			return SyncFailed, errors.New("running fence was not committed before callback")
		}
		return SyncPublished, nil
	}
	first, err := j.Handle(ctx, req, run)
	if err != nil || first.Result != SyncPublished || runs != 1 {
		t.Fatalf("first run: receipt=%+v runs=%d err=%v", first, runs, err)
	}
	second, err := j.Handle(ctx, req, run)
	if err != nil || second != first || runs != 1 {
		t.Fatalf("replay: receipt=%+v runs=%d err=%v", second, runs, err)
	}
}
