package sqlitedelta

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncryptedDeltaFromOutboxToDetachedReplay(t *testing.T) {
	ctx := context.Background()
	scope := detachedTestScope()
	receiverDB := detachedTestDB(t, "isolated.sqlite")
	if err := RegisterDetachedBaseline(ctx, receiverDB, scope,
		[]Change{{RowID: 1, Values: map[string]int64{"c1": 7}}}, func(context.Context, Scope, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	open := func(n string) *sql.DB {
		db, err := sql.Open("sqlite", filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	src := open("source.sqlite")
	spool := open("spool.sqlite")
	if _, err := spool.Exec("CREATE TABLE prepared (scope BLOB NOT NULL, seq INTEGER NOT NULL, digest TEXT NOT NULL, envelope BLOB NOT NULL, PRIMARY KEY(scope,seq))"); err != nil {
		t.Fatal(err)
	}
	if err := transact(t, src, func(tx *sql.Tx) error {
		if err := Install(ctx, tx); err != nil {
			return err
		}
		if err := Register(ctx, tx, scope); err != nil {
			return err
		}
		if err := Append(ctx, tx, scope, []Change{{RowID: 1, Values: map[string]int64{"c1": 8}}, {RowID: 2, Values: map[string]int64{"c1": 9}}}); err != nil {
			return err
		}
		return Append(ctx, tx, scope, []Change{{RowID: 1, Deleted: true}})
	}); err != nil {
		t.Fatal(err)
	}

	// Test-only durable fixture. The real service must supply its own reviewed
	// local spool and checkpoint/garbage collection integration.
	makePrepare := func(db *sql.DB) PrepareDelta {
		return func(ctx context.Context, s Scope, seq int64, digest string, seal func() (EncryptedDelta, error)) (EncryptedDelta, error) {
			var sealed EncryptedDelta
			exact, err := scopeBytes(s)
			if err != nil {
				return sealed, err
			}
			var raw []byte
			var recorded string
			err = transact(t, db, func(tx *sql.Tx) error {
				err := tx.QueryRowContext(ctx, "SELECT digest,envelope FROM prepared WHERE scope=? AND seq=?", exact, seq).Scan(&recorded, &raw)
				if err == nil {
					if recorded != digest {
						return ErrDeltaWire
					}
					return json.Unmarshal(raw, &sealed)
				}
				if !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				sealed, err = seal()
				if err != nil {
					return err
				}
				raw, err = json.Marshal(sealed)
				if err != nil {
					return err
				}
				_, err = tx.ExecContext(ctx, "INSERT INTO prepared VALUES(?,?,?,?)", exact, seq, digest, raw)
				return err
			})
			return sealed, err
		}
	}
	codec, err := NewDeltaCodec(bytes.Repeat([]byte{37}, 32))
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := func(_ context.Context, s Scope) error {
		if s.BaselineDigest != scope.BaselineDigest || s.Receiver != scope.Receiver || s.KeyEpoch != scope.KeyEpoch {
			return ErrScope
		}
		return nil
	}
	type durable struct {
		receipt    DeltaAcknowledgement
		ciphertext []byte
	}
	objects := map[string]durable{}
	attempts := 0
	lost := errors.New("synthetic response was lost after commit")
	send := func(ctx context.Context, d EncryptedDelta) (DeltaAcknowledgement, error) {
		key, err := DeltaObjectKey(d.Manifest)
		if err != nil {
			return DeltaAcknowledgement{}, err
		}
		if !strings.HasPrefix(key, "wick-sqlite-delta/v1/") || bytes.Contains(d.Ciphertext, []byte("row_id")) {
			t.Fatal("wrong private namespace or plaintext reached transport")
		}
		attempts++
		if old, ok := objects[key]; ok {
			if !bytes.Equal(old.ciphertext, d.Ciphertext) {
				t.Fatal("retry must reuse same exact ciphertext")
			}
			return old.receipt, nil
		}
		exact := DeltaSenderIntent{Manifest: d.Manifest, CipherDigest: fmt.Sprintf("%x", sha256.Sum256(d.Ciphertext))}
		ack, err := codec.ApplyEncryptedDetached(ctx, receiverDB, scope, d, syntheticDeltaVerifier(exact), receiver)
		if err != nil {
			return ack, err
		}
		objects[key] = durable{receipt: ack, ciphertext: bytes.Clone(d.Ciphertext)}
		if attempts == 1 {
			return DeltaAcknowledgement{}, lost
		}
		return ack, nil
	}

	if done, err := RunNext(ctx, src, scope, auth, codec.EncryptedPublisher(&receiver.PublicKey, makePrepare(spool), send)); done || !errors.Is(err, lost) {
		t.Fatalf("lost acknowledgement: done=%t err=%v", done, err)
	}
	if pending, err := Next(ctx, src, scope); err != nil || pending == nil || pending.Sequence != 1 {
		t.Fatalf("unacknowledged delta lost: %v", err)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	if err := spool.Close(); err != nil {
		t.Fatal(err)
	}
	src = open("source.sqlite")
	spool = open("spool.sqlite")
	pub := codec.EncryptedPublisher(&receiver.PublicKey, makePrepare(spool), send)
	for range 2 {
		if done, err := RunNext(ctx, src, scope, auth, pub); !done || err != nil {
			t.Fatalf("retry/next failed: done=%t err=%v", done, err)
		}
	}
	if done, err := RunNext(ctx, src, scope, auth, pub); done || err != nil || len(objects) != 2 || attempts != 3 {
		t.Fatalf("idle sync: done=%t err=%v objects=%d calls=%d", done, err, len(objects), attempts)
	}
	var row int64
	var values []byte
	if err := receiverDB.QueryRow("SELECT row_id,values_json FROM wick_cp_sqlitedelta_restore_row WHERE stream=?", scope.Stream).Scan(&row, &values); err != nil || row != 2 || string(values) != "{\"c1\":9}" {
		t.Fatalf("bad detached projection %d %s %v", row, values, err)
	}
}

func TestEncryptedDeltaRefusesTamperedBindingAndReceipt(t *testing.T) {
	ctx := context.Background()
	scope := detachedTestScope()
	codec, err := NewDeltaCodec(bytes.Repeat([]byte{44}, 32))
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("[{\"row_id\":1,\"values\":{\"c1\":7}}]")
	hash, err := deltaPlain(scope, payload)
	if err != nil {
		t.Fatal(err)
	}
	b := Batch{Sequence: 1, Digest: hash, Payload: payload}
	sealed, err := codec.Seal(scope, b)
	if err != nil {
		t.Fatal(err)
	}
	wrong := scope
	wrong.KeyEpoch++
	if _, err := codec.Open(wrong, sealed); !errors.Is(err, ErrDeltaWire) {
		t.Fatalf("wrong key epoch: %v", err)
	}
	wrong = scope
	wrong.Receiver = "other"
	if _, err := codec.Open(wrong, sealed); !errors.Is(err, ErrDeltaWire) {
		t.Fatalf("wrong receiver: %v", err)
	}
	mutated := sealed
	mutated.Manifest.Sequence++
	if _, err := codec.Open(scope, mutated); !errors.Is(err, ErrDeltaWire) {
		t.Fatalf("wrong sequence: %v", err)
	}
	mutated = sealed
	mutated.Ciphertext = bytes.Clone(sealed.Ciphertext)
	mutated.Ciphertext[0] ^= 1
	if _, err := codec.Open(scope, mutated); !errors.Is(err, ErrDeltaWire) {
		t.Fatalf("tamper: %v", err)
	}
	receiver, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(context.Context, Scope, int64, string, func() (EncryptedDelta, error)) (EncryptedDelta, error) {
		return sealed, nil
	}
	send := func(context.Context, EncryptedDelta) (DeltaAcknowledgement, error) {
		// Matching scope and request id, but not a durable signed receipt.
		return DeltaAcknowledgement{Manifest: sealed.Manifest, CipherDigest: fmt.Sprintf("%x", sha256.Sum256(sealed.Ciphertext)), Signature: []byte("invalid")}, nil
	}
	if _, err := codec.EncryptedPublisher(&receiver.PublicKey, prepare, send)(ctx, scope, b); !errors.Is(err, ErrDeltaWire) {
		t.Fatalf("bad receipt: %v", err)
	}
}

func syntheticDeltaVerifier(proven DeltaSenderIntent) DeltaSenderVerifier {
	check := func(_ context.Context, given DeltaSenderIntent) error {
		want, err := deltaAAD(proven.Manifest.Scope, proven.Manifest)
		actual, otherErr := deltaAAD(given.Manifest.Scope, given.Manifest)
		if err != nil || otherErr != nil || !bytes.Equal(want, actual) || given.CipherDigest != proven.CipherDigest {
			return ErrScope
		}
		return nil
	}
	return func(ctx context.Context, given DeltaSenderIntent) (DeltaSenderLease, error) {
		if err := check(ctx, given); err != nil {
			return nil, err
		}
		return check, nil
	}
}

func TestEncryptedDeltaRequiresExactEnrolledSenderProof(t *testing.T) {
	ctx := context.Background()
	scope := detachedTestScope()
	target := detachedTestDB(t, "isolated.sqlite")
	if err := RegisterDetachedBaseline(ctx, target, scope,
		[]Change{{RowID: 1, Values: map[string]int64{"c1": 7}}}, func(context.Context, Scope, []byte) error { return nil }); err != nil {
		t.Fatal(err)
	}
	codec, err := NewDeltaCodec(bytes.Repeat([]byte{48}, 32))
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("[{\"row_id\":1,\"values\":{\"c1\":8}}]")
	digest, err := deltaPlain(scope, payload)
	if err != nil {
		t.Fatal(err)
	}
	d, err := codec.Seal(scope, Batch{Sequence: 1, Digest: digest, Payload: payload})
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	proven := DeltaSenderIntent{Manifest: d.Manifest, CipherDigest: fmt.Sprintf("%x", sha256.Sum256(d.Ciphertext))}
	wrongSource := proven
	wrongSource.Manifest.Scope.Source = "different-enrolled-node"
	wrongSeq := proven
	wrongSeq.Manifest.Sequence++
	wrongID := proven
	wrongID.Manifest.RequestID = strings.Repeat("a", 48)
	wrongDigest := proven
	wrongDigest.CipherDigest = strings.Repeat("b", 64)
	bad := []DeltaSenderVerifier{nil,
		func(context.Context, DeltaSenderIntent) (DeltaSenderLease, error) { return nil, nil },
		syntheticDeltaVerifier(wrongSource), syntheticDeltaVerifier(wrongSeq), syntheticDeltaVerifier(wrongID), syntheticDeltaVerifier(wrongDigest),
		func(context.Context, DeltaSenderIntent) (DeltaSenderLease, error) {
			return func(context.Context, DeltaSenderIntent) error { return ErrScope }, nil
		},
	}
	for index, proof := range bad {
		if _, err := codec.ApplyEncryptedDetached(ctx, target, scope, d, proof, receiver); err == nil {
			t.Fatalf("valid AEAD accepted without exact fresh sender proof: case %d", index)
		}
	}
	inconsistent := *receiver
	inconsistent.D = new(big.Int).Add(receiver.D, big.NewInt(1))
	if _, err := codec.ApplyEncryptedDetached(ctx, target, scope, d, syntheticDeltaVerifier(proven), &inconsistent); !errors.Is(err, ErrDeltaWire) {
		t.Fatalf("inconsistent P-256 signer: %v", err)
	}
	var cursor int64
	if err := target.QueryRow("SELECT seq FROM wick_cp_sqlitedelta_restore_stream WHERE id=?", scope.Stream).Scan(&cursor); err != nil || cursor != 0 {
		t.Fatalf("unauthenticated sender advanced cursor: %d %v", cursor, err)
	}
	if _, err := codec.ApplyEncryptedDetached(ctx, target, scope, d, syntheticDeltaVerifier(proven), receiver); err != nil {
		t.Fatalf("exact enrolled proof refused: %v", err)
	}
}
