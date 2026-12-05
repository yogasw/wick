package skinstate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/yogasw/wick/internal/entity"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1) // every ":memory:" connection is its own database
	if err := db.AutoMigrate(&entity.SkinState{}); err != nil {
		t.Fatal(err)
	}
	return NewStore(db)
}

func i64(v int64) *int64 { return &v }

func TestGetEmpty(t *testing.T) {
	s := newStore(t)
	st, err := s.Get(context.Background(), "u1", "office")
	if err != nil || st.Rev != 0 || st.Data != "{}" {
		t.Fatalf("got %+v, %v", st, err)
	}
}

func TestPutCompareAndSet(t *testing.T) {
	s, ctx := newStore(t), context.Background()

	st, err := s.Put(ctx, "u1", "office", i64(0), `{"a":1}`, "tab1")
	if err != nil || st.Rev != 1 {
		t.Fatalf("first write: %+v, %v", st, err)
	}
	// Creating again with baseRev 0 conflicts: the row exists now.
	if cur, err := s.Put(ctx, "u1", "office", i64(0), `{"a":9}`, ""); !errors.Is(err, ErrConflict) || cur.Rev != 1 || cur.Data != `{"a":1}` {
		t.Fatalf("stale create: %+v, %v", cur, err)
	}
	st, err = s.Put(ctx, "u1", "office", i64(1), `{"a":2}`, "")
	if err != nil || st.Rev != 2 {
		t.Fatalf("matching base: %+v, %v", st, err)
	}
	// A stale base returns the stored state and changes nothing.
	cur, err := s.Put(ctx, "u1", "office", i64(1), `{"a":3}`, "")
	if !errors.Is(err, ErrConflict) || cur.Rev != 2 || cur.Data != `{"a":2}` {
		t.Fatalf("stale write: %+v, %v", cur, err)
	}
	if got, _ := s.Get(ctx, "u1", "office"); got.Rev != 2 || got.Data != `{"a":2}` {
		t.Fatalf("stored changed after conflict: %+v", got)
	}
	// Without a base the write overwrites and still bumps the revision.
	st, err = s.Put(ctx, "u1", "office", nil, `{"a":4}`, "")
	if err != nil || st.Rev != 3 {
		t.Fatalf("unconditional: %+v, %v", st, err)
	}
	// ... including when no row exists yet.
	st, err = s.Put(ctx, "u1", "other", nil, `{"b":1}`, "")
	if err != nil || st.Rev != 1 {
		t.Fatalf("unconditional create: %+v, %v", st, err)
	}
	// A base on a missing row (not 0) is a conflict.
	if cur, err := s.Put(ctx, "u1", "fresh", i64(5), `{}`, ""); !errors.Is(err, ErrConflict) || cur.Rev != 0 {
		t.Fatalf("base on missing row: %+v, %v", cur, err)
	}
}

func TestUserAndSkinIsolation(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	if _, err := s.Put(ctx, "u1", "office", nil, `{"owner":"u1"}`, ""); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(ctx, "u2", "office"); got.Rev != 0 || got.Data != "{}" {
		t.Fatalf("other user reads %+v", got)
	}
	if got, _ := s.Get(ctx, "u1", "space"); got.Rev != 0 {
		t.Fatalf("other skin reads %+v", got)
	}
	if st, err := s.Put(ctx, "u2", "office", i64(0), `{"owner":"u2"}`, ""); err != nil || st.Rev != 1 {
		t.Fatalf("u2 write: %+v, %v", st, err)
	}
	if got, _ := s.Get(ctx, "u1", "office"); got.Data != `{"owner":"u1"}` {
		t.Fatalf("u1 overwritten: %+v", got)
	}
}

func recv(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
		return Event{}
	}
}

func TestSubscribeDeliversToSameUserOnly(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	a1, cancelA1 := s.Subscribe("u1", "office")
	defer cancelA1()
	a2, cancelA2 := s.Subscribe("u1", "office")
	defer cancelA2()
	other, cancelO := s.Subscribe("u2", "office")
	defer cancelO()
	otherSkin, cancelS := s.Subscribe("u1", "space")
	defer cancelS()

	if _, err := s.Put(ctx, "u1", "office", nil, `{"x":1}`, "dev-1"); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []<-chan Event{a1, a2} {
		if ev := recv(t, ch); ev.Rev != 1 || ev.Data != `{"x":1}` || ev.Client != "dev-1" {
			t.Fatalf("event %+v", ev)
		}
	}
	for name, ch := range map[string]<-chan Event{"other user": other, "other skin": otherSkin} {
		select {
		case ev := <-ch:
			t.Fatalf("%s got %+v", name, ev)
		case <-time.After(50 * time.Millisecond):
		}
	}
	// A rejected write publishes nothing.
	_, _ = s.Put(ctx, "u1", "office", i64(0), `{"x":2}`, "")
	select {
	case ev := <-a1:
		t.Fatalf("conflict published %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSlowSubscriberKeepsLatest(t *testing.T) {
	s, ctx := newStore(t), context.Background()
	ch, cancel := s.Subscribe("u1", "office")
	defer cancel()
	for i := 0; i < 5; i++ {
		if _, err := s.Put(ctx, "u1", "office", nil, `{}`, ""); err != nil {
			t.Fatal(err)
		}
	}
	if ev := recv(t, ch); ev.Rev != 5 {
		t.Fatalf("got rev %d, want the latest (5)", ev.Rev)
	}
}

func TestCancelUnsubscribes(t *testing.T) {
	s := newStore(t)
	_, cancel := s.Subscribe("u1", "office")
	cancel()
	cancel() // idempotent
	s.mu.Lock()
	n := len(s.subs)
	s.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d subscriber sets left", n)
	}
}
