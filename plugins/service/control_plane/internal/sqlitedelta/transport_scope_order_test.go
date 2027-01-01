package sqlitedelta

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// A scope whose columns are not in ID order must round-trip through the
// publisher and the detached receiver: the receipt is bound to the canonical
// (sorted) scope on both sides.
func TestEncryptedPublisherAcceptsUnsortedScopeColumns(t *testing.T) {
	ctx := context.Background()
	scope := Scope{Stream: "unsorted", Workspace: "workspace", Source: "source", Receiver: "receiver", Slug: "table",
		Owner: "owner", SchemaDigest: strings.Repeat("a", 64), BaselineDigest: strings.Repeat("b", 64),
		BaselineGeneration: 3, KeyEpoch: 7, Columns: []Column{{ID: "c2", Kind: "int"}, {ID: "c1", Kind: "bool"}}}

	receiverDB, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "receiver.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	receiverDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = receiverDB.Close() })
	if err := RegisterDetachedBaseline(ctx, receiverDB, scope,
		[]Change{{RowID: 1, Values: map[string]int64{"c1": 1, "c2": 5}}}, func(context.Context, Scope, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}

	src, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "source.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	src.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = src.Close() })
	tx, err := src.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Install(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := Register(ctx, tx, scope); err != nil {
		t.Fatal(err)
	}
	if err := Append(ctx, tx, scope, []Change{{RowID: 1, Values: map[string]int64{"c1": 0, "c2": 6}}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	codec, err := NewDeltaCodec(bytes.Repeat([]byte{11}, 32))
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var sealed *EncryptedDelta
	prepare := func(_ context.Context, _ Scope, _ int64, _ string, seal func() (EncryptedDelta, error)) (EncryptedDelta, error) {
		if sealed == nil {
			d, err := seal()
			if err != nil {
				return d, err
			}
			sealed = &d
		}
		return *sealed, nil
	}
	send := func(ctx context.Context, d EncryptedDelta) (DeltaAcknowledgement, error) {
		exact := DeltaSenderIntent{Manifest: d.Manifest, CipherDigest: fmt.Sprintf("%x", sha256.Sum256(d.Ciphertext))}
		exact.Manifest.Scope = canonicalDeltaScope(exact.Manifest.Scope)
		return codec.ApplyEncryptedDetached(ctx, receiverDB, scope, d, syntheticDeltaVerifier(exact), receiver)
	}
	auth := func(context.Context, Scope) error { return nil }
	done, err := RunNext(ctx, src, scope, auth, codec.EncryptedPublisher(&receiver.PublicKey, prepare, send))
	if err != nil || !done {
		t.Fatalf("unsorted scope columns must publish and acknowledge: done=%v err=%v", done, err)
	}
	if next, err := Next(ctx, src, scope); err != nil || next != nil {
		t.Fatalf("acknowledged batch must be pruned: %v %v", next, err)
	}
}
