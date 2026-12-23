package logicalmerge

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/rand"
	"path/filepath"
	"reflect"
	"testing"
)

func recipient(t *testing.T, node string) (RecipientPublic, hpke.PrivateKey) {
	t.Helper()
	key, err := hpke.MLKEM768X25519().GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub := key.PublicKey().Bytes()
	return RecipientPublic{Grant: Recipient{Node: node, RecoveryFingerprint: fingerprint(pub), GrantEpoch: 1}, Public: pub}, key
}
func TestCommonLogicalCiphertextIsReadableOnlyByExactRecipients(t *testing.T) {
	ctx := context.Background()
	k, kkey := recipient(t, "kilo")
	u, ukey := recipient(t, "termux")
	_, other := recipient(t, "stranger")
	draft := Revision{Workspace: "test-workspace", Key: Key{Dataset: "connector", ID: "fixture-connector"}, Actor: "kilo", Seq: 1, Epoch: 1}
	m := Metadata{Kind: "fixture", Label: "Portable fixture connector"}
	permit := func(_ context.Context, e Event, r Recipient) error {
		if e.Revision.Workspace != draft.Workspace || e.Revision.Key != draft.Key || (r != k.Grant && r != u.Grant) {
			return ErrEnvelope
		}
		return nil
	}
	sealed, err := SealMetadataRevision(ctx, draft, m, []RecipientPublic{k, u}, permit)
	if err != nil {
		t.Fatal(err)
	}
	if len(sealed.Envelopes) != 2 || fingerprint(sealed.Ciphertext) != sealed.Event.Revision.BlobSHA || bytes.Contains(sealed.Ciphertext, []byte(m.Label)) || bytes.Equal(sealed.Envelopes[0].Wrapped, sealed.Envelopes[1].Wrapped) {
		t.Fatal("invalid shared encrypted content")
	}
	for i, fixture := range []struct {
		p   RecipientPublic
		key hpke.PrivateKey
	}{{k, kkey}, {u, ukey}} {
		got, e := OpenMetadataRevision(ctx, sealed.Event, sealed.Ciphertext, sealed.Envelopes[i], fixture.p.Grant, fixture.key, permit)
		if e != nil || !reflect.DeepEqual(got, m) {
			t.Fatalf("recipient failed: %v", e)
		}
	}
	if _, err = OpenMetadataRevision(ctx, sealed.Event, sealed.Ciphertext, sealed.Envelopes[0], k.Grant, other, permit); err == nil {
		t.Fatal("wrong private key accepted")
	}
	if _, err = OpenMetadataRevision(ctx, sealed.Event, sealed.Ciphertext, sealed.Envelopes[0], u.Grant, ukey, permit); err == nil {
		t.Fatal("cross recipient accepted")
	}
	bad := bytes.Clone(sealed.Ciphertext)
	bad[0] ^= 1
	if _, err = OpenMetadataRevision(ctx, sealed.Event, bad, sealed.Envelopes[0], k.Grant, kkey, permit); err == nil {
		t.Fatal("tamper accepted")
	}
	wrong := sealed.Event
	wrong.Revision.Seq = 2
	if _, err = OpenMetadataRevision(ctx, wrong, sealed.Ciphertext, sealed.Envelopes[0], k.Grant, kkey, permit); err == nil {
		t.Fatal("wrong event accepted")
	}
	revoked := func(context.Context, Event, Recipient) error { return ErrEnvelope }
	if _, err = OpenMetadataRevision(ctx, sealed.Event, sealed.Ciphertext, sealed.Envelopes[0], k.Grant, kkey, revoked); err == nil {
		t.Fatal("revoked grant accepted")
	}
	if _, err = SealMetadataRevision(ctx, draft, m, []RecipientPublic{k, k}, permit); err == nil {
		t.Fatal("duplicate recipient accepted")
	}
	if _, err = SealMetadataRevision(ctx, draft, m, []RecipientPublic{k, u}, revoked); err == nil {
		t.Fatal("unauthorized seal accepted")
	}
}

func TestTwoDetachedWickReplicasWithActualRecipientEnvelopes(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	sa := sqliteFixture(t, filepath.Join(dir, "source-kilo.db"))
	sb := sqliteFixture(t, filepath.Join(dir, "source-termux.db"))
	sourceFixture(t, sa, "k-source", "Kilo shared", "Only Kilo", "true")
	sourceFixture(t, sb, "t-source", "Termux shared", "Only Termux", "false")
	pa := readProjections(t, sa, []ConnectorMapping{{"shared", "k-source", "cloudflare"}, {"only-kilo", "same-local", "github"}})
	pb := readProjections(t, sb, []ConnectorMapping{{"shared", "t-source", "cloudflare"}, {"only-termux", "same-local", "github"}})
	k, kkey := recipient(t, "kilo")
	u, ukey := recipient(t, "termux")
	recipients := []RecipientPublic{k, u}
	objects := map[string]ProtectedMetadata{}
	signers := map[string]ed25519.PrivateKey{}
	public := map[string]ed25519.PublicKey{}
	sigs := map[string][]byte{}
	for _, actor := range []string{"kilo", "termux"} {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		signers[actor] = priv
		public[actor] = pub
	}
	permit := func(_ context.Context, e Event, r Recipient) error {
		if e.Revision.Workspace != "workspace" || !metadataKey(e.Revision.Key) || (r != k.Grant && r != u.Grant) {
			return ErrEnvelope
		}
		return nil
	}
	project := func(rows []MetadataProjection, actor string) []Event {
		var out []Event
		for _, p := range rows {
			draft := Revision{Workspace: "workspace", Key: p.Key, Actor: actor, Seq: 1, Epoch: 1}
			v, err := SealMetadataRevision(ctx, draft, p.Metadata, recipients, permit)
			if err != nil {
				t.Fatal(err)
			}
			objects[v.Event.ID] = v
			sigs[v.Event.ID] = ed25519.Sign(signers[actor], []byte(v.Event.ID))
			out = append(out, v.Event)
		}
		return out
	}
	a, b := project(pa, "kilo"), project(pb, "termux")
	verify := func(e Event) bool { return ed25519.Verify(public[e.Revision.Actor], []byte(e.ID), sigs[e.ID]) }
	resolver := func(idx int, r RecipientPublic, key hpke.PrivateKey) MetadataResolver {
		return func(ctx context.Context, e Event) (ResolvedMetadata, error) {
			p, ok := objects[e.ID]
			if !ok {
				return ResolvedMetadata{}, ErrEnvelope
			}
			m, err := OpenMetadataRevision(ctx, e, p.Ciphertext, p.Envelopes[idx], r.Grant, key, permit)
			if err != nil {
				return ResolvedMetadata{}, err
			}
			return ResolvedMetadata{Ciphertext: p.Ciphertext, Metadata: m}, nil
		}
	}
	la, err := OpenDetachedLedger(ctx, sqliteFixture(t, filepath.Join(dir, "kilo-ledger.db")), "workspace")
	if err != nil {
		t.Fatal(err)
	}
	lb, err := OpenDetachedLedger(ctx, sqliteFixture(t, filepath.Join(dir, "termux-ledger.db")), "workspace")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = la.Apply(ctx, a, verify, resolver(0, k, kkey)); err != nil {
		t.Fatal(err)
	}
	if _, err = lb.Apply(ctx, b, verify, resolver(1, u, ukey)); err != nil {
		t.Fatal(err)
	}
	ha, err := la.Apply(ctx, b, verify, resolver(0, k, kkey))
	if err != nil {
		t.Fatal(err)
	}
	hb, err := lb.Apply(ctx, a, verify, resolver(1, u, ukey))
	if err != nil {
		t.Fatal(err)
	}
	if len(ha) != 6 || !reflect.DeepEqual(ha, hb) {
		t.Fatal("recipient-specific envelopes failed to converge")
	}
	if _, err = la.Apply(ctx, b, verify, resolver(1, k, kkey)); err == nil {
		t.Fatal("wrong-recipient envelope accepted")
	}
	if countRows(t, sa, "connectors") != 2 || countRows(t, sb, "connectors") != 2 {
		t.Fatal("source changed")
	}
}
