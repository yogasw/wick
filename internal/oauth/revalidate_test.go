package oauth

import (
	"github.com/yogasw/wick/internal/entity"
	"testing"
	"time"
)

func TestRevalidateAccessToken(t *testing.T) {
	ctx := t.Context()
	repo := newGrantTestRepo(t)
	s := NewService(repo, "")
	if err := repo.db.Create(&entity.User{ID: "u", Name: "Test", Email: "rt@example.test"}).Error; err != nil {
		t.Fatal(err)
	}
	pair, err := s.mintTokenPair(ctx, "wick_app_test", "u", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	token, err := s.AuthenticateToken(ctx, pair.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	check := func(ok bool) {
		t.Helper()
		if (s.Revalidate(ctx, token.ID, "u") == nil) != ok {
			t.Fatalf("want active=%t", ok)
		}
	}
	check(true)
	if s.Revalidate(ctx, token.ID, "other") == nil {
		t.Fatal("owner mismatch")
	}
	if err := s.SetGrantPaused(ctx, "u", "wick_app_test", true); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := s.SetGrantPaused(ctx, "u", "wick_app_test", false); err != nil {
		t.Fatal(err)
	}
	check(true)
	if err := repo.db.Model(token).Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	check(false)
}
