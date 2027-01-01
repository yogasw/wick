package portability

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
)

func TestOAuthReauthorizationReceiptBoundAndTransactionallyConsumed(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := InitOAuthReauthorizationReceipts(ctx, db, false); !errors.Is(err, ErrOAuthReauthorizationReceipt) {
		t.Fatal("disabled state allowed")
	}
	if err := InitOAuthReauthorizationReceipts(ctx, db, true); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1234, 0)
	ref := [32]byte{1}
	rr := RefreshReauthorizationRequest{PreviousLineage: "old", PreviousNode: "source", PreviousFence: 2, NextLineage: "new", NextNode: "target"}
	expected := OAuthReauthorizationBinding{Principal: "owner", Connector: "connector", Issuer: "https://issuer.example", ClientID: "client", ProviderSubject: "subject", Refresh: rr}
	proof := VerifiedOAuthReauthorizationReceipt{ID: ref, Binding: expected, IssuedAt: now.Add(-time.Second), ExpiresAt: now.Add(time.Minute)}
	verify := func(_ context.Context, _ *sql.Tx, _ [32]byte) (VerifiedOAuthReauthorizationReceipt, error) {
		return proof, nil
	}
	attempt := func(scope OAuthReauthorizationBinding, commit bool) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		err = ConsumeOAuthReauthorizationReceipt(ctx, tx, true, now, scope, ref, verify)
		if err == nil && commit {
			return tx.Commit()
		}
		return err
	}
	for _, alter := range []func(*OAuthReauthorizationBinding){
		func(o *OAuthReauthorizationBinding) { o.Principal = "someone-else" },
		func(o *OAuthReauthorizationBinding) { o.Connector = "someone-else" },
		func(o *OAuthReauthorizationBinding) { o.ProviderSubject = "other-subject" },
		func(o *OAuthReauthorizationBinding) { o.Issuer = "https://other.example" },
		func(o *OAuthReauthorizationBinding) { o.ClientID = "other-client" },
		func(o *OAuthReauthorizationBinding) { o.Refresh.PreviousFence++ },
		func(o *OAuthReauthorizationBinding) { o.Refresh.NextLineage = "other" },
	} {
		wrong := expected
		alter(&wrong)
		if err := attempt(wrong, true); !errors.Is(err, ErrOAuthReauthorizationReceipt) {
			t.Fatalf("mismatched binding accepted: %v", err)
		}
	}
	proof.ExpiresAt = now
	if err := attempt(expected, true); !errors.Is(err, ErrOAuthReauthorizationReceipt) {
		t.Fatal("expired receipt accepted")
	}
	proof.ExpiresAt = now.Add(time.Minute)
	if err := attempt(expected, false); err != nil {
		t.Fatalf("eventual rollback attempt: %v", err)
	}
	if err := attempt(expected, true); err != nil {
		t.Fatalf("consumption did not roll back atomically: %v", err)
	}
	if err := attempt(expected, true); !errors.Is(err, ErrOAuthReauthorizationReceipt) {
		t.Fatal("receipt replay accepted")
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM controlplane_oauth_receipts").Scan(&n); err != nil || n != 1 {
		t.Fatal("unexpected consumption count")
	}
}
