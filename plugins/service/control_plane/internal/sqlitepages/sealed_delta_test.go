package sqlitepages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/glebarez/go-sqlite"
)

func TestSealedPhysicalDeltaAndEncryptedCheckpoint(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "fixture.sqlite")
	db, e := sql.Open("sqlite", src)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = db.Exec("PRAGMA page_size=4096; CREATE TABLE t(id INTEGER PRIMARY KEY,v BLOB)"); e != nil {
		t.Fatal(e)
	}
	for n := 1; n <= 100; n++ {
		if _, e = db.Exec("INSERT INTO t VALUES(?,zeroblob(3900))", n); e != nil {
			t.Fatal(e)
		}
	}
	db.Close()
	b, e := os.ReadFile(src)
	if e != nil {
		t.Fatal(e)
	}
	const max = 8 << 20
	base, e := Index(t.Context(), bytes.NewReader(b), int64(len(b)), max, 1)
	if e != nil {
		t.Fatal(e)
	}
	db, e = sql.Open("sqlite", src)
	if e != nil {
		t.Fatal(e)
	}
	secret := bytes.Repeat([]byte("fixture-private-blob"), 150)
	if _, e = db.Exec("UPDATE t SET v=? WHERE id=5", secret); e != nil {
		t.Fatal(e)
	}
	db.Close()
	target, e := os.ReadFile(src)
	if e != nil {
		t.Fatal(e)
	}
	key := bytes.Repeat([]byte{0x29}, 32)
	scope := DeltaScope{Workspace: "fixture", Sender: "kilo", Receiver: "kilo", Dataset: "all", KeyID: "physical-delta", KeyEpoch: 1, RootReceiptSHA256: strings.Repeat("a", 64), PreviousReceiptSHA256: strings.Repeat("a", 64), Generation: 2}
	f, e := os.OpenFile(filepath.Join(dir, "delta.enc"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	identity, m, next, e := SealIndexedDelta(t.Context(), f, key, scope, base, base.Image, bytes.NewReader(target), int64(len(target)), max, 64<<10)
	if e != nil {
		t.Fatal(e)
	}
	raw, e := os.ReadFile(f.Name())
	if e != nil {
		t.Fatal(e)
	}
	if bytes.Contains(raw, secret) || identity.SHA != sha256.Sum256(raw) || identity.Bytes >= int64(len(target))/10 {
		t.Fatal("noncompact or plaintext delta")
	}
	checkpointScope := scope
	checkpointScope.PreviousReceiptSHA256 = strings.Repeat("b", 64)
	sealedIndex, e := SealCheckpointIndex(key, checkpointScope, next, max)
	if e != nil {
		t.Fatal(e)
	}
	restoredIndex, e := OpenCheckpointIndex(key, checkpointScope, sealedIndex, m.Target, max)
	if e != nil || restoredIndex.Generation != 2 || restoredIndex.Image != next.Image || len(restoredIndex.Hashes) != len(next.Hashes) {
		t.Fatal("encrypted checkpoint mismatch")
	}
	wrongScope := checkpointScope
	wrongScope.Receiver = "other"
	if _, e = OpenCheckpointIndex(key, wrongScope, sealedIndex, m.Target, max); e == nil {
		t.Fatal("cross-recipient index accepted")
	}
	if _, e = OpenCheckpointIndex(key, checkpointScope, sealedIndex, m.Base, max); e == nil {
		t.Fatal("wrong receipt image index accepted")
	}
	authorized := func(_ context.Context, s DeltaScope, id CipherIdentity) error {
		if s != scope || id != identity {
			return errors.New("receipt mismatch")
		}
		return nil
	}
	out, e := os.OpenFile(filepath.Join(dir, "restored.sqlite"), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if e != nil {
		t.Fatal(e)
	}
	e = ReplaySealedDeltaWithTargetBudget(t.Context(), f, identity, authorized, key, scope, bytes.NewReader(b), base.Image, out, max, 64<<10, func(targetBytes int64) error {
		st, err := out.Stat()
		if err != nil || st.Size() != 0 || targetBytes != int64(len(target)) {
			t.Fatal("budget must see the exact authenticated length before output writes")
		}
		return nil
	})
	out.Close()
	if e != nil {
		t.Fatal(e)
	}
	restored, e := os.ReadFile(out.Name())
	if e != nil || !bytes.Equal(restored, target) {
		t.Fatal("encrypted replay mismatch")
	}
	checkDenied := func(name string, claimed CipherIdentity, actualKey []byte, expectedCall bool) {
		t.Helper()
		out, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer out.Close()
		called := false
		err = ReplaySealedDeltaWithTargetBudget(t.Context(), f, claimed, authorized, actualKey, scope, bytes.NewReader(b), base.Image, out, max, 64<<10, func(int64) error {
			called = true
			return errors.New("protected scratch budget insufficient")
		})
		st, statErr := out.Stat()
		if err == nil || statErr != nil || st.Size() != 0 || called != expectedCall {
			t.Fatal("unauthenticated/over-budget replay wrote data or reached incorrect stage")
		}
	}
	checkDenied("oversize-zero-output", identity, key, true)
	checkDenied("wrong-key-no-budget", identity, bytes.Repeat([]byte{0x33}, 32), false)
	reject := func(name string, id CipherIdentity, s DeltaScope, k []byte, auth func(context.Context, DeltaScope, CipherIdentity) error) {
		t.Helper()
		out, e := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if e != nil {
			t.Fatal(e)
		}
		defer out.Close()
		if e = ReplaySealedDelta(t.Context(), f, id, auth, k, s, bytes.NewReader(b), base.Image, out, max, 64<<10); e == nil {
			t.Fatal("invalid encrypted delta accepted")
		}
	}
	reject("unauthorized", identity, scope, key, func(context.Context, DeltaScope, CipherIdentity) error { return errors.New("revocation") })
	reject("wrongkey", identity, scope, bytes.Repeat([]byte{0x33}, 32), authorized)
	reject("wronggeneration", identity, DeltaScope{Generation: 3}, key, authorized)
	mutated := bytes.Clone(raw)
	mutated[len(mutated)-1] ^= 1
	if _, e = f.WriteAt(mutated, 0); e != nil {
		t.Fatal(e)
	}
	reject("tampered", identity, scope, key, authorized)
	checkDenied("tampered-no-budget", identity, key, false)
	if err := f.Truncate(identity.Bytes - 1); err != nil {
		t.Fatal(err)
	}
	checkDenied("incomplete-no-budget", identity, key, false)
	if _, err := f.WriteAt(mutated, 0); err != nil {
		t.Fatal(err)
	}
	// Even a fake receipt signing the corrupted digest cannot bypass AEAD.
	changed := CipherIdentity{int64(len(mutated)), sha256.Sum256(mutated)}
	reject("corrupt-aead", changed, scope, key, func(context.Context, DeltaScope, CipherIdentity) error { return nil })
	t.Logf("encrypted delta %d bytes from %d-byte database; exact detached replay", identity.Bytes, len(target))
}
