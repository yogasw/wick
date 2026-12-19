package nodeclient

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func TestSQLiteNodeSequencesPersistAndFenceConcurrentWriters(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "node-state.db")
	open := func() (*sql.DB, *SQLiteSequences) {
		t.Helper()
		db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=synchronous(FULL)")
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(2)
		t.Cleanup(func() { db.Close() })
		s, err := NewSQLiteSequences(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		return db, s
	}
	db, a := open()
	if _, err := a.Next(ctx, "lab", "device"); err == nil {
		t.Fatal("missing enrollment silently initialized")
	}
	if err := a.Initialize(ctx, "lab", "device"); err != nil {
		t.Fatal(err)
	}
	if n, err := a.Next(ctx, "lab", "device"); err != nil || n != 1 {
		t.Fatalf("initial allocation %d: %v", n, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, a = open()
	_, b := open()
	if err := a.Initialize(ctx, "lab", "device"); err == nil {
		t.Fatal("duplicate enrollment reset the sequence")
	}
	if _, err := a.Next(ctx, "other", "device"); err == nil {
		t.Fatal("wrong workspace allocated a sequence")
	}
	results := make(chan uint64, 16)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Go(func() {
			s := a
			if i%2 != 0 {
				s = b
			}
			n, err := s.Next(ctx, "lab", "device")
			if err != nil {
				t.Error(err)
				return
			}
			results <- n
		})
	}
	wg.Wait()
	close(results)
	seen := map[uint64]bool{}
	for n := range results {
		if seen[n] || n < 2 || n > 17 {
			t.Errorf("reused/out-of-range sequence: %d", n)
		}
		seen[n] = true
	}
	if len(seen) != 16 {
		t.Fatalf("got %d writes", len(seen))
	}
	if _, err := db.Exec("UPDATE wick_cp_node_sequence SET sequence=?", maxSequence-1); err != nil {
		t.Fatal(err)
	}
	if n, err := a.Next(ctx, "lab", "device"); err != nil || n != maxSequence {
		t.Fatalf("last sequence: %d, %v", n, err)
	}
	if n, err := b.Next(ctx, "lab", "device"); err == nil || n != 0 {
		t.Fatal("sequence exceeded JS wire limit")
	}
}

func TestSQLiteNodeSequencesRejectNonDurableStorage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "node.db")
	for _, dsn := range []string{":memory:", fmt.Sprintf("file:%s?_pragma=synchronous(OFF)", path), fmt.Sprintf("file:%s?_pragma=journal_mode(OFF)", path)} {
		db, err := sql.Open("sqlite", dsn)
		if err != nil {
			t.Fatal(err)
		}
		_, err = NewSQLiteSequences(context.Background(), db)
		db.Close()
		if err == nil {
			t.Fatalf("accepted unsafe SQLite settings: %s", dsn)
		}
	}
}
