package portability

import (
	"bytes"
	"context"
	"crypto/hpke"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRemoteConfigSeparatelyCustodiedWickVaults(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	source := configFixtureVault(t, "a1")
	target := configFixtureVault(t, "b2")
	fixture := "synthetic-not-real-credential"
	token, err := source.EncryptMaster(fixture)
	if err != nil {
		t.Fatal(err)
	}
	tx := configTransferFixture(t, token)
	key, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	wrong, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	req := configFixtureRequest()
	scope := RemoteConfigScope{ConfigEnvelopeScope: ConfigEnvelopeScope{ActorID: "approved", Binding: req.Binding, Epoch: req.Epoch, Fields: req.Fields}, RevisionID: strings.Repeat("a", 64), RecoveryFingerprint: remoteFingerprint(key.PublicKey().Bytes())}
	approve := func(ctx context.Context, s RemoteConfigScope) (ConfigTransferGrant, error) {
		if !reflect.DeepEqual(s, scope) {
			return ConfigTransferGrant{}, ErrConfigTransferDenied
		}
		return fixtureConfigGrant(now, req)(ctx, req)
	}
	ctx := configTestContext("approved")
	sealed, err := SealRemoteConfig(ctx, tx, now, scope, approve, source, key.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if len(sealed.Fields) != 1 || bytes.Contains(sealed.Fields[0].Ciphertext, []byte(fixture)) || bytes.Contains(sealed.Fields[0].Ciphertext, []byte(token)) {
		t.Fatal("credential not sealed")
	}
	plan, err := OpenRemoteConfig(ctx, now, scope, approve, key, target, sealed)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Fields) != 1 || plan.Fields[0].Ciphertext == token || plan.Binding != scope.Binding {
		t.Fatal("unexpected destination plan")
	}
	if v, err := target.DecryptMaster(plan.Fields[0].Ciphertext); err != nil || v != fixture {
		t.Fatal("target rewrap failed")
	}
	if _, err := source.DecryptMaster(plan.Fields[0].Ciphertext); err == nil {
		t.Fatal("source could read target vault ciphertext")
	}
	if _, err = OpenRemoteConfig(ctx, now, scope, approve, wrong, target, sealed); err == nil {
		t.Fatal("wrong recovery key accepted")
	}
	if _, err = SealRemoteConfig(ctx, tx, now, scope, approve, source, wrong.PublicKey().Bytes()); err == nil {
		t.Fatal("wrong recipient accepted")
	}
	bad := sealed
	bad.Fields = append([]RemoteSecretField(nil), sealed.Fields...)
	bad.Fields[0].Ciphertext = bytes.Clone(sealed.Fields[0].Ciphertext)
	bad.Fields[0].Ciphertext[0] ^= 1
	if _, err = OpenRemoteConfig(ctx, now, scope, approve, key, target, bad); err == nil {
		t.Fatal("tamper accepted")
	}
	wrongScope := scope
	wrongScope.RevisionID = strings.Repeat("b", 64)
	if _, err = OpenRemoteConfig(ctx, now, wrongScope, approve, key, target, sealed); err == nil {
		t.Fatal("revision substitution accepted")
	}
	revoked := func(context.Context, RemoteConfigScope) (ConfigTransferGrant, error) {
		return ConfigTransferGrant{Binding: req.Binding, Epoch: req.Epoch, ExpiresAt: now.Add(time.Minute), Fields: req.Fields, Revoked: true}, nil
	}
	if _, err = OpenRemoteConfig(ctx, now, scope, revoked, key, target, sealed); err == nil {
		t.Fatal("revoked grant accepted")
	}
	if _, err = SealRemoteConfig(configTestContext("target-only"), tx, now, scope, approve, source, key.PublicKey().Bytes()); err == nil {
		t.Fatal("missing source permission accepted")
	}
	// No writes to source settings and source token remains readable only there.
	var original string
	if err = tx.QueryRow("SELECT value FROM configs WHERE owner='connector:A' AND key='token'").Scan(&original); err != nil || original != token {
		t.Fatal("source modified")
	}
}
