package snapshotstream

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type baselineZeros struct{}

func (baselineZeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func prepareBaselineTest(t *testing.T, n int64) (string, BaselineIntent) {
	t.Helper()
	k, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(k, n)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "initial.spool")
	i := BaselineIntent{Scope: Scope{Workspace: "lab", Sender: "node", Receiver: "restore", SnapshotID: "initial",
		Dataset: "notes", KeyID: "dataset-key", PlainBytes: n}, Generation: 1, KeyEpoch: 1}
	if err := c.PrepareBaseline(context.Background(), path, io.LimitReader(baselineZeros{}, n), i); err != nil {
		t.Fatal(err)
	}
	if err := c.PrepareBaseline(context.Background(), path, io.LimitReader(baselineZeros{}, n), i); err == nil {
		t.Fatal("must never replace a finished spool")
	}
	return path, i
}

func baselineTestAuthority(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func testGrant(m ObjectManifest, i BaselineIntent, now time.Time) StreamGrant {
	g := StreamGrant{Format: m.Format, Scope: i.Scope, Generation: i.Generation, ExpectedGeneration: i.Generation - 1,
		KeyEpoch: i.KeyEpoch, CipherBytes: m.CipherBytes, CipherSHA256: m.Digest,
		IssuedAt: now.Unix(), ExpiresAt: now.Add(time.Minute).Unix()}
	g.StorageRef = ImmutableStorageRef(g)
	return g
}

func TestBaselineDurableSpoolLostReceipt(t *testing.T) {
	if testing.Short() {
		t.Skip("large synthetic baseline")
	}
	p, intent := prepareBaselineTest(t, 174*1024*1024)
	key := baselineTestAuthority(t)
	timestamp := time.Now()
	clock := func() time.Time { return timestamp }
	var original ObjectManifest
	writes := 0
	lost := errors.New("lost provider acknowledgement")
	transport := func(_ context.Context, submitted BaselineIntent, m ObjectManifest, r io.Reader) (StreamGrant, []byte, error) {
		if submitted != intent || m.CipherBytes <= 174*1024*1024 {
			t.Fatal("unexpected submitted envelope")
		}
		h := sha256.New()
		n, err := io.Copy(h, r)
		if err != nil || n != m.CipherBytes || hex.EncodeToString(h.Sum(nil)) != m.Digest {
			t.Fatalf("transport ciphertext differs: %v", err)
		}
		writes++
		if writes == 1 {
			original = m
			return StreamGrant{}, nil, lost
		}
		if m != original {
			t.Fatal("retry did not reuse exact ciphertext")
		}
		g := testGrant(m, intent, timestamp)
		sig, err := SignGrant(key, g)
		return g, sig, err
	}
	authorize := func(context.Context, BaselineIntent) error { return nil }
	if _, err := SendBaseline(context.Background(), p, intent, authorize, transport, &key.PublicKey, clock); !errors.Is(err, lost) {
		t.Fatalf("expected lost receipt, got %v", err)
	}
	if _, err := SendBaseline(context.Background(), p, intent, authorize, transport, &key.PublicKey, clock); err != nil {
		t.Fatalf("expected retry to reopen same spool: %v", err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("spool must be retained until caller checkpoints: %v", err)
	}
}

func TestBaselineRejectsWrongReceiptAndLateRevocation(t *testing.T) {
	p, i := prepareBaselineTest(t, 8192)
	key := baselineTestAuthority(t)
	now := time.Now()
	calls := 0
	revoke := errors.New("revoked")
	authorize := func(context.Context, BaselineIntent) error {
		calls++
		if calls == 3 {
			return revoke
		}
		return nil
	}
	transport := func(_ context.Context, i BaselineIntent, m ObjectManifest, r io.Reader) (StreamGrant, []byte, error) {
		if _, err := io.Copy(io.Discard, r); err != nil {
			return StreamGrant{}, nil, err
		}
		g := testGrant(m, i, now)
		sig, err := SignGrant(key, g)
		return g, sig, err
	}
	if _, err := SendBaseline(context.Background(), p, i, authorize, transport, &key.PublicKey, func() time.Time { return now }); !errors.Is(err, revoke) {
		t.Fatalf("expected late revocation, got %v", err)
	}
	badReceipt := func(ctx context.Context, i BaselineIntent, m ObjectManifest, r io.Reader) (StreamGrant, []byte, error) {
		i.Scope.Receiver = "different-receiver"
		return transport(ctx, i, m, r)
	}
	if _, err := SendBaseline(context.Background(), p, i, authorize, badReceipt, &key.PublicKey, func() time.Time { return now }); err == nil {
		t.Fatal("wrong recipient acknowledgement accepted")
	}
	if _, err := SendBaseline(context.Background(), p, i, authorize, transport, &key.PublicKey, func() time.Time { return now.Add(2 * time.Minute) }); err == nil {
		t.Fatal("expired receipt accepted")
	}
}

func TestBaselineRejectsChangedSpoolBeforeTransport(t *testing.T) {
	p, i := prepareBaselineTest(t, 8192)
	key := baselineTestAuthority(t)
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	if _, err := f.ReadAt(b[:], baselineHeaderBytes); err != nil {
		t.Fatal(err)
	}
	b[0] ^= 1
	if _, err := f.WriteAt(b[:], baselineHeaderBytes); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	authorize := func(context.Context, BaselineIntent) error { return nil }
	transport := func(context.Context, BaselineIntent, ObjectManifest, io.Reader) (StreamGrant, []byte, error) {
		t.Fatal("tampered spool reached transport")
		return StreamGrant{}, nil, nil
	}
	if _, err := SendBaseline(context.Background(), p, i, authorize, transport, &key.PublicKey, time.Now); err == nil {
		t.Fatal("tampered spool accepted")
	}
}
