package outbox

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func TestSourceAndReceiverTransactions(t *testing.T) {
	ctx := context.Background()
	source := fixture(t, "a.db")
	receiver := fixture(t, "b.db")
	e := Event{Stream: "lab/all/node-a", Generation: 1, KeyVersion: 1, Digest: strings.Repeat("a", 64)}
	next := Event{Stream: e.Stream, Generation: 2, KeyVersion: 2, Digest: strings.Repeat("b", 64)}
	tx, err := source.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Enqueue(ctx, tx, e); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := Next(ctx, source, e.Stream); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("rolled-back event became visible")
	}
	tx, err = source.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range []Event{e, e, next} {
		if err := Enqueue(ctx, tx, event); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := Published(ctx, source, next); err == nil {
		t.Fatal("out-of-order publication accepted")
	}
	if got, err := Next(ctx, source, e.Stream); err != nil || got != e {
		t.Fatalf("unexpected pending event: %+v %v", got, err)
	}
	for i := 0; i < 2; i++ {
		if err := Published(ctx, source, e); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := Next(ctx, source, e.Stream); err != nil || got != next {
		t.Fatalf("unexpected pending event: %+v %v", got, err)
	}
	fail := errors.New("fixture application error")
	insert := func(tx ReplayWriter) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO counter DEFAULT VALUES")
		return err
	}
	if err := Apply(ctx, receiver, next, 1, insert); !errors.Is(err, ErrGap) {
		t.Fatal("untrusted bootstrap generation accepted")
	}
	if err := Apply(ctx, receiver, e, 1, func(tx ReplayWriter) error {
		if err := insert(tx); err != nil {
			return err
		}
		return fail
	}); !errors.Is(err, fail) {
		t.Fatalf("application error lost: %v", err)
	}
	for _, event := range []Event{e, e, next, next} {
		if err := Apply(ctx, receiver, event, 1, insert); err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := receiver.QueryRowContext(ctx, "SELECT count(*) FROM counter").Scan(&count); err != nil || count != 2 {
		t.Fatalf("replay or failed import wrote rows: %d %v", count, err)
	}
	var seq int
	var schema, filename string
	if err := receiver.QueryRowContext(ctx, "PRAGMA database_list").Scan(&seq, &schema, &filename); err != nil {
		t.Fatal(err)
	}
	if err := receiver.Close(); err != nil {
		t.Fatal(err)
	}
	receiver, err = sql.Open("sqlite", filename)
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	if err := Apply(ctx, receiver, Event{Stream: next.Stream, Generation: 3, KeyVersion: 1, Digest: next.Digest}, 1, insert); !errors.Is(err, ErrKeyRollback) {
		t.Fatal("next generation downgraded the durable key version")
	}
	altered := next
	altered.Digest = strings.Repeat("c", 64)
	if err := Apply(ctx, receiver, altered, 1, insert); !errors.Is(err, ErrConflict) {
		t.Fatal("same generation with changed digest accepted")
	}
}

func fixture(t *testing.T, name string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE counter (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	return db
}
