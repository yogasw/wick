package portability

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/glebarez/go-sqlite"
	"github.com/yogasw/wick/internal/enc"
	"github.com/yogasw/wick/internal/pqwrap"
)

func TestConfigTransferRewrapsForSeparateWickVault(t *testing.T) {
	now := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
	source := configFixtureVault(t, "a1")
	target := configFixtureVault(t, "b2")
	const fixture = "synthetic-connector-value"
	token, err := source.EncryptMaster(fixture)
	if err != nil {
		t.Fatal(err)
	}
	tx := configTransferFixture(t, token)
	r := configFixtureRequest()
	authorize := fixtureConfigGrant(now, r)
	p, err := ProjectAndRewrapConfig(configTestContext("approved"), tx, now, r, authorize, source, target)
	if err != nil {
		t.Fatal(err)
	}
	if p.Binding != r.Binding || p.Epoch != r.Epoch || len(p.Fields) != 1 || p.Fields[0].Key != "token" ||
		p.Fields[0].Ciphertext == token || strings.Contains(p.Fields[0].Ciphertext, fixture) {
		t.Fatal("incorrect binding or insecure rewrap")
	}
	if value, err := target.DecryptMaster(p.Fields[0].Ciphertext); err != nil || value != fixture {
		t.Fatal("destination could not open the exact scoped test record")
	}
	if _, err := target.DecryptMaster(token); err == nil {
		t.Fatal("original source token opened in target vault")
	}
	if _, err := source.DecryptMaster(p.Fields[0].Ciphertext); err == nil {
		t.Fatal("source opened destination vault ciphertext")
	}
}

func TestConfigTransferRejectsBeforePartialResults(t *testing.T) {
	now := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
	source := configFixtureVault(t, "a1")
	target := configFixtureVault(t, "b2")
	token, err := source.EncryptMaster("synthetic-connector-value")
	if err != nil {
		t.Fatal(err)
	}
	tx := configTransferFixture(t, token)
	baseline := configFixtureRequest()
	tests := []struct {
		name    string
		request func(*ConfigTransferRequest)
		grant   func(*ConfigTransferGrant)
		want    error
	}{
		{name: "missing ACL", grant: func(g *ConfigTransferGrant) { g.Binding.Target.OwnerID = "another-owner" }, want: ErrConfigTransferDenied},
		{name: "revoked", grant: func(g *ConfigTransferGrant) { g.Revoked = true }, want: ErrConfigTransferDenied},
		{name: "expired", grant: func(g *ConfigTransferGrant) { g.ExpiresAt = now }, want: ErrConfigTransferDenied},
		{name: "rotated grant", grant: func(g *ConfigTransferGrant) { g.Epoch++ }, want: ErrConfigTransferDenied},
		{name: "field outside grant", request: func(r *ConfigTransferRequest) { r.Fields = []string{"token", "second"} }, grant: func(g *ConfigTransferGrant) { g.Fields = baseline.Fields }, want: ErrConfigTransferDenied},
		{name: "missing owner", request: func(r *ConfigTransferRequest) { r.Binding.Source.OwnerID = "other-owner" }, want: ErrConfigTransferRead},
		{name: "custom connector", request: func(r *ConfigTransferRequest) {
			r.Binding.Source.ConnectorID = "B"
			r.Binding.ConnectorKind = "custom-kind"
		}, want: ErrConfigTransferRead},
		{name: "plaintext masquerading as secret", request: func(r *ConfigTransferRequest) { r.Fields = []string{"token", "second"} }, want: ErrConfigTransferRead},
		{name: "nonsecret flag", request: func(r *ConfigTransferRequest) { r.Fields = []string{"public"} }, want: ErrConfigTransferRead},
		{name: "global or wrong instance fallback", request: func(r *ConfigTransferRequest) { r.Fields = []string{"other"} }, want: ErrConfigTransferRead},
		{name: "case variant", request: func(r *ConfigTransferRequest) { r.Fields = []string{"TOKEN"} }, want: ErrConfigTransferRead},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := baseline
			if tt.request != nil {
				tt.request(&r)
			}
			authorize := fixtureConfigGrant(now, r)
			got, err := ProjectAndRewrapConfig(configTestContext("approved"), tx, now, r, func(ctx context.Context, req ConfigTransferRequest) (ConfigTransferGrant, error) {
				grant, err := authorize(ctx, req)
				if tt.grant != nil {
					tt.grant(&grant)
				}
				return grant, err
			}, source, target)
			if !errors.Is(err, tt.want) || len(got.Fields) != 0 {
				t.Fatalf("expected %v without a partial plan; got %v", tt.want, err)
			}
		})
	}
}

func TestConfigTransferRequiresSourceAndDestinationACLs(t *testing.T) {
	now := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
	r := configFixtureRequest()
	// Crypto is deliberately absent. A denial must occur before any
	// attempt to read a production-like token or call either vault.
	tx := configTransferFixture(t, "synthetic placeholder")
	for _, subject := range []string{"source-only", "target-only", "unrecognized", ""} {
		plan, err := ProjectAndRewrapConfig(configTestContext(subject), tx, now, r, fixtureConfigGrant(now, r), nil, nil)
		if !errors.Is(err, ErrConfigTransferDenied) || len(plan.Fields) != 0 {
			t.Fatalf("missing independent ACLs did not deny access: %v", err)
		}
	}
}

func configFixtureRequest() ConfigTransferRequest {
	return ConfigTransferRequest{
		Binding: ConfigTransferBinding{
			WorkspaceID: "test-workspace", ConnectorKind: "ordinary",
			Source: ConfigInstance{NodeID: "source", OwnerID: "owner-a", ConnectorID: "A"},
			Target: ConfigInstance{NodeID: "target", OwnerID: "owner-b", ConnectorID: "X"},
		},
		Epoch: 2, Fields: []string{"token"},
	}
}

type configTestSubject struct{}

func configTestContext(subject string) context.Context {
	return context.WithValue(context.Background(), configTestSubject{}, subject)
}

func fixtureConfigGrant(now time.Time, req ConfigTransferRequest) ConfigTransferAuthorizer {
	// Exercise two independent ACL decisions derived from a synthetic
	// authenticated identity, not a subject supplied in the transfer request.
	type access struct{ sourceExport, targetImport bool }
	acl := map[string]access{"approved": {true, true}, "source-only": {true, false}, "target-only": {false, true}}
	return func(ctx context.Context, got ConfigTransferRequest) (ConfigTransferGrant, error) {
		identity, _ := ctx.Value(configTestSubject{}).(string)
		granted := acl[identity]
		if !granted.sourceExport || !granted.targetImport || got.Binding != req.Binding || got.Epoch != req.Epoch {
			return ConfigTransferGrant{}, ErrConfigTransferDenied
		}
		return ConfigTransferGrant{Binding: req.Binding, Epoch: req.Epoch, ExpiresAt: now.Add(time.Minute), Fields: req.Fields}, nil
	}
}

func configFixtureVault(t *testing.T, hexByte string) *enc.Service {
	t.Helper()
	dir := t.TempDir()
	private := filepath.Join(dir, "test.private")
	public := filepath.Join(dir, "test.public")
	bundle := filepath.Join(dir, "test.bundle")
	for _, args := range [][]string{{"keygen", private}, {"public", private, public}, {"bundle", public, bundle}} {
		cmd := pqwrap.Command()
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("WICK_ENC_DISABLE", "false")
	t.Setenv("WICK_PQ_PRIVATE_FILE", private)
	t.Setenv("WICK_PQ_BUNDLE_FILE", bundle)
	s, err := enc.New(strings.Repeat(hexByte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func configTransferFixture(t *testing.T, token string) *sql.Tx {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE connectors(id TEXT PRIMARY KEY COLLATE NOCASE, key TEXT COLLATE NOCASE, created_by TEXT COLLATE NOCASE);
		CREATE TABLE custom_connectors(key TEXT);
		CREATE TABLE configs(owner TEXT COLLATE NOCASE, key TEXT COLLATE NOCASE, is_secret INTEGER, value TEXT, PRIMARY KEY (owner, key));
		INSERT INTO connectors VALUES ('A', 'ordinary', 'owner-a'), ('B', 'custom-kind', 'owner-a');
		INSERT INTO custom_connectors VALUES ('custom-kind');
		INSERT INTO configs VALUES ('connector:A', 'token', 1, ?),
			('connector:A', 'second', 1, 'synthetic plaintext'),
			('connector:A', 'public', 0, ?),
			('', 'other', 1, ?), ('connector:B', 'other', 1, ?)
	`, token, token, token, token)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}
