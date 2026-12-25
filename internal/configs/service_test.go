package configs

import (
	"context"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"

	"github.com/yogasw/wick/internal/entity"
	"github.com/yogasw/wick/internal/pkg/postgres"
)

func newTestSvc(t *testing.T) *Service {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		Logger: postgres.NewLogLevel("silent"),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, _ := db.DB()
	sqlDB.SetMaxOpenConns(1)
	postgres.Migrate(db)
	return NewService(db)
}

func TestEnsureOwnedSeedsRowsAndStampsOwner(t *testing.T) {
	svc := newTestSvc(t)
	ctx := context.Background()

	rows := []entity.Config{
		{Key: "url", Type: "url", Value: "http://abc.com", Required: true},
		{Key: "token", Type: "text", IsSecret: true, Required: true},
	}
	if err := svc.EnsureOwned(ctx, "connector:abc", rows...); err != nil {
		t.Fatalf("ensure: %v", err)
	}

	got := svc.ListOwned("connector:abc")
	if len(got) != 2 {
		t.Fatalf("want 2 rows, got %d", len(got))
	}
	if got[0].Key != "url" || got[1].Key != "token" {
		t.Fatalf("declaration order broken: %+v", got)
	}
	if got[0].Owner != "connector:abc" {
		t.Fatalf("owner not stamped: %q", got[0].Owner)
	}
	if got[0].Value != "http://abc.com" {
		t.Fatalf("seeded value missing: %q", got[0].Value)
	}

	missing := svc.Missing("connector:abc")
	if len(missing) != 1 || missing[0] != "token" {
		t.Fatalf("missing should be [token], got %v", missing)
	}
}

func TestEnsureOwnedRefreshesMetaPreservesValue(t *testing.T) {
	svc := newTestSvc(t)
	ctx := context.Background()

	if err := svc.EnsureOwned(ctx, "connector:abc",
		entity.Config{Key: "token", Type: "text", Description: "v1"},
	); err != nil {
		t.Fatalf("ensure 1: %v", err)
	}
	if err := svc.SetOwned(ctx, "connector:abc", "token", "real-value-123"); err != nil {
		t.Fatalf("set: %v", err)
	}

	if err := svc.EnsureOwned(ctx, "connector:abc",
		entity.Config{Key: "token", Type: "text", Description: "v2-renamed", IsSecret: true},
	); err != nil {
		t.Fatalf("ensure 2: %v", err)
	}

	got := svc.ListOwned("connector:abc")
	if len(got) != 1 {
		t.Fatalf("want 1 row, got %d", len(got))
	}
	if got[0].Value != "real-value-123" {
		t.Fatalf("value clobbered on re-ensure: %q", got[0].Value)
	}
	if got[0].Description != "v2-renamed" || !got[0].IsSecret {
		t.Fatalf("meta not refreshed: %+v", got[0])
	}
}

func TestDeleteOwnedRemovesRowsAndCache(t *testing.T) {
	svc := newTestSvc(t)
	ctx := context.Background()

	if err := svc.EnsureOwned(ctx, "connector:abc",
		entity.Config{Key: "url", Value: "http://abc.com"},
		entity.Config{Key: "token", Value: "t"},
	); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if err := svc.EnsureOwned(ctx, "connector:def",
		entity.Config{Key: "url", Value: "http://def.com"},
	); err != nil {
		t.Fatalf("ensure other: %v", err)
	}

	if err := svc.DeleteOwned(ctx, "connector:abc"); err != nil {
		t.Fatalf("delete: %v", err)
	}

	if got := svc.ListOwned("connector:abc"); len(got) != 0 {
		t.Fatalf("rows survived in cache: %+v", got)
	}
	rows, err := svc.repo.ListAll(ctx)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	for _, r := range rows {
		if r.Owner == "connector:abc" {
			t.Fatalf("row survived in DB: %+v", r)
		}
	}
	if got := svc.ListOwned("connector:def"); len(got) != 1 {
		t.Fatalf("unrelated owner clobbered: %+v", got)
	}
}

func TestDeleteOwnedNoopWhenEmpty(t *testing.T) {
	svc := newTestSvc(t)
	if err := svc.DeleteOwned(context.Background(), "connector:nope"); err != nil {
		t.Fatalf("delete empty: %v", err)
	}
}

// A field marked required only under a visible_when condition must not count
// as missing while that condition is false — otherwise a connector with a
// mode switch (auth_mode = basic|token) is permanently stuck needs_setup no
// matter which mode the operator picks.
func TestMissingHonorsVisibleWhen(t *testing.T) {
	svc := newTestSvc(t)
	ctx := context.Background()

	rows := []entity.Config{
		{Key: "base_url", Value: "http://abc.com", Required: true},
		{Key: "auth_mode", Value: "basic", Required: true},
		{Key: "username", Required: true, VisibleWhen: "auth_mode:basic"},
		{Key: "password", Required: true, VisibleWhen: "auth_mode:basic"},
		{Key: "token", Required: true, VisibleWhen: "auth_mode:token"},
	}
	if err := svc.EnsureOwned(ctx, "connector:loki", rows...); err != nil {
		t.Fatalf("ensure: %v", err)
	}

	// auth_mode = basic: token is hidden, so only the basic creds count.
	missing := svc.Missing("connector:loki")
	if !equalSet(missing, []string{"username", "password"}) {
		t.Fatalf("basic mode: want [username password], got %v", missing)
	}

	// Fill the basic creds → ready, and the hidden token must not resurface.
	mustSet(t, svc, "connector:loki", "username", "admin")
	mustSet(t, svc, "connector:loki", "password", "secret")
	if missing := svc.Missing("connector:loki"); len(missing) != 0 {
		t.Fatalf("basic mode filled: want ready, got missing %v", missing)
	}

	// Switch to token: now token is required, and the (still-filled but hidden)
	// basic creds drop out of the missing set regardless.
	mustSet(t, svc, "connector:loki", "auth_mode", "token")
	if missing := svc.Missing("connector:loki"); !equalSet(missing, []string{"token"}) {
		t.Fatalf("token mode: want [token], got %v", missing)
	}
}

func mustSet(t *testing.T, svc *Service, owner, key, val string) {
	t.Helper()
	if err := svc.SetOwned(context.Background(), owner, key, val); err != nil {
		t.Fatalf("set %s/%s: %v", owner, key, err)
	}
}

func equalSet(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[string]bool{}
	for _, g := range got {
		seen[g] = true
	}
	for _, w := range want {
		if !seen[w] {
			return false
		}
	}
	return true
}

func TestBrowserAuthPoliciesDefaultAndOverride(t *testing.T) {
	t.Setenv("WICK_SSO_REQUIRED", "")
	t.Setenv("WICK_PASSKEY_ENABLED", "")
	t.Setenv("WICK_PASSKEY_REQUIRED", "")
	svc := newTestSvc(t)
	ctx := context.Background()
	if err := svc.Bootstrap(ctx); err != nil {
		t.Fatal(err)
	}
	if svc.SSORequired() || svc.PasskeyEnabled() {
		t.Fatal("authentication policy changed by default")
	}
	if !svc.PasskeyPeriodicReverify() {
		t.Fatal("existing periodic policy default changed")
	}
	if err := svc.Set(ctx, KeyPasskeyPeriodicReverify, "false"); err != nil || svc.PasskeyPeriodicReverify() {
		t.Fatalf("feature-only policy not applied: %v", err)
	}
	if err := svc.Set(ctx, KeyPasskeyPeriodicReverify, "true"); err != nil || !svc.PasskeyPeriodicReverify() {
		t.Fatalf("periodic policy not restored: %v", err)
	}
	if got := svc.PasskeyReverifyHours(); got != 24 {
		t.Fatalf("default passkey re-verification = %d hours, want 24", got)
	}
	if err := svc.Set(ctx, KeyPasskeyReverifyHours, "0"); err == nil {
		t.Fatal("0 hours accepted; use the independent periodic verification setting instead")
	}
	if err := svc.Set(ctx, KeyPasskeyReverifyHours, "12"); err != nil || svc.PasskeyReverifyHours() != 12 {
		t.Fatalf("12 hours not applied: %v", err)
	}
	if err := svc.Set(ctx, KeySSORequired, "true"); err != nil {
		t.Fatal(err)
	}
	if err := svc.Set(ctx, KeyPasskeyEnabled, "true"); err != nil {
		t.Fatal(err)
	}
	if !svc.SSORequired() || !svc.PasskeyEnabled() {
		t.Fatal("auth settings not applied")
	}
	if err := svc.Set(ctx, KeySSORequired, "typo"); err == nil {
		t.Fatal("invalid bool accepted")
	}
	t.Setenv("WICK_SSO_REQUIRED", "false")
	if svc.SSORequired() {
		t.Fatal("host recovery override not applied")
	}
	if svc.PasskeyRequired() {
		t.Fatal("passkey requirement on by default")
	}
	if err := svc.Set(ctx, KeyPasskeyRequired, "true"); err != nil || !svc.PasskeyRequired() {
		t.Fatalf("passkey requirement not applied: %v", err)
	}
	// Host recovery for a lost passkey / broken enrolment.
	t.Setenv("WICK_PASSKEY_REQUIRED", "false")
	if svc.PasskeyRequired() {
		t.Fatal("WICK_PASSKEY_REQUIRED=false not applied")
	}
	t.Setenv("WICK_PASSKEY_ENABLED", "false")
	if svc.PasskeyEnabled() {
		t.Fatal("WICK_PASSKEY_ENABLED=false not applied")
	}
	if !svc.SensitivePasskeyRecoveryOverride() {
		t.Fatal("host recovery did not suspend sensitive gates")
	}
	t.Setenv("WICK_PASSKEY_ENABLED", "")
	if svc.SensitivePasskeyRecoveryOverride() {
		t.Fatal("normal configuration became a host recovery override")
	}
}
