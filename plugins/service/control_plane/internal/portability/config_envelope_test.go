package portability

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"testing"
	"time"
)

func TestConfigEnvelopeScopeAndRevocation(t *testing.T) {
	now := time.Date(2026, 12, 17, 13, 0, 0, 0, time.UTC)
	r := configFixtureRequest()
	scope := ConfigEnvelopeScope{ActorID: "actor", Binding: r.Binding, Epoch: r.Epoch, Fields: []string{"token", "peer"}}
	token := configMasterPrefix + base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	plan := ConfigTransferPlan{Binding: scope.Binding, Epoch: scope.Epoch, Fields: []RewrappedConfigField{{Key: "peer", Ciphertext: token}, {Key: "token", Ciphertext: token}}}
	key := bytes.Repeat([]byte{1}, 32)
	blob, err := SealConfigEnvelope(key, scope, plan)
	if err != nil {
		t.Fatal(err)
	}
	allow := func(_ context.Context, _ string, req ConfigTransferRequest) (ConfigTransferGrant, error) {
		return ConfigTransferGrant{Binding: req.Binding, Epoch: req.Epoch, Fields: req.Fields, ExpiresAt: now.Add(time.Minute)}, nil
	}
	changed := scope
	changed.Fields = []string{"peer", "token"}
	if p, err := OpenConfigEnvelope(context.Background(), key, now, changed, blob, allow); err != nil || len(p.Fields) != 2 {
		t.Fatalf("round trip: %v", err)
	}
	for _, alter := range []func(*ConfigEnvelopeScope){
		func(s *ConfigEnvelopeScope) { s.ActorID = "other" },
		func(s *ConfigEnvelopeScope) { s.Binding.WorkspaceID = "other" },
		func(s *ConfigEnvelopeScope) { s.Binding.Source.NodeID = "other" },
		func(s *ConfigEnvelopeScope) { s.Binding.Source.OwnerID = "other" },
		func(s *ConfigEnvelopeScope) { s.Binding.Target.NodeID = "other" },
		func(s *ConfigEnvelopeScope) { s.Binding.Target.OwnerID = "other" },
		func(s *ConfigEnvelopeScope) { s.Binding.Target.ConnectorID = "other" },
		func(s *ConfigEnvelopeScope) { s.Epoch++ },
		func(s *ConfigEnvelopeScope) { s.Fields = []string{"token"} },
	} {
		changed = scope
		alter(&changed)
		if p, err := OpenConfigEnvelope(context.Background(), key, now, changed, blob, allow); !errors.Is(err, ErrConfigEnvelope) || len(p.Fields) != 0 {
			t.Fatalf("scope substitution: %v", err)
		}
	}
	if _, err := OpenConfigEnvelope(context.Background(), key, now, scope, blob, func(ctx context.Context, actor string, r ConfigTransferRequest) (ConfigTransferGrant, error) {
		grant, _ := allow(ctx, actor, r)
		grant.Revoked = true
		return grant, nil
	}); !errors.Is(err, ErrConfigTransferDenied) {
		t.Fatalf("revocation: %v", err)
	}
	blob[len(blob)-1] ^= 1
	if _, err := OpenConfigEnvelope(context.Background(), key, now, scope, blob, allow); !errors.Is(err, ErrConfigEnvelope) {
		t.Fatalf("tampering: %v", err)
	}
}

func TestConfigEnvelopeRejectsNonCanonicalScope(t *testing.T) {
	r := configFixtureRequest()
	scope := ConfigEnvelopeScope{ActorID: "actor", Binding: r.Binding, Epoch: r.Epoch, Fields: r.Fields}
	for _, alter := range []func(*ConfigEnvelopeScope){
		func(s *ConfigEnvelopeScope) { s.ActorID = string([]byte{0xff}) },
		func(s *ConfigEnvelopeScope) { s.Binding.Target.OwnerID = string([]byte{0xff}) },
		func(s *ConfigEnvelopeScope) { s.Fields = []string{string([]byte{0xff})} },
		func(s *ConfigEnvelopeScope) { s.Binding.WorkspaceID = string(bytes.Repeat([]byte{'x'}, 256)) },
	} {
		changed := scope
		alter(&changed)
		if _, err := configEnvelopeAAD(changed); !errors.Is(err, ErrConfigEnvelope) {
			t.Fatalf("invalid claim accepted: %v", err)
		}
	}
}
