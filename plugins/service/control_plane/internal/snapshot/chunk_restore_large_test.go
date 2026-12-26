package snapshot

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// Opt-in representative test: file-backed synthetic SQLite, native Tink
// stream, bounded 1 MiB storage reads, real detached SQLite verification and
// tmpfs cleanup. The test consumes roughly 1.6 GiB combined disk/tmpfs and
// never reads application data.
func TestCheckChunkedSQLiteRestoreRepresentative400MiB(t *testing.T) {
	if os.Getenv("WICK_CHUNK_LARGE_RESTORE_TEST") != "1" {
		t.Skip("opt-in representative 400 MiB fixture")
	}
	ctx := context.Background()
	const payload = 400 * snapshotstream.ChunkBytes
	cipherDir := t.TempDir()
	if err := os.Chmod(cipherDir, 0700); err != nil {
		t.Fatal(err)
	}
	var scratch string
	for _, base := range []string{os.TempDir(), "/dev/shm"} {
		if verifyMemoryScratch(base) == nil {
			dir, err := os.MkdirTemp(base, "wick-large-chunk-restore-")
			if err == nil {
				scratch = dir
				break
			}
		}
	}
	if scratch == "" {
		t.Fatal("representative test needs writable verified tmpfs")
	}
	defer os.RemoveAll(scratch)
	sourcePath := filepath.Join(t.TempDir(), "synthetic-source.sqlite")
	db, err := sql.Open("sqlite", sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("CREATE TABLE synthetic(id INTEGER PRIMARY KEY, body BLOB NOT NULL); INSERT INTO synthetic VALUES(1,zeroblob(?))", payload); err != nil {
		t.Fatal(err)
	}
	schema, err := OfflineSchemaDigest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil {
		t.Fatal(err)
	}
	handle, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := snapshotstream.New(handle, 512*snapshotstream.ChunkBytes)
	if err != nil {
		t.Fatal(err)
	}
	scope := snapshotstream.Scope{Workspace: "lab", Sender: "sender", Receiver: "receiver", SnapshotID: "large", Dataset: "all", KeyID: "synthetic-key", PlainBytes: info.Size()}
	intent := snapshotstream.BaselineIntent{Scope: scope, Generation: 1, KeyEpoch: 1}
	req := snapshotstream.ChunkRestoreRequest{Intent: intent, CipherDir: cipherDir, PlainScratch: scratch}
	cipher, err := os.CreateTemp(t.TempDir(), "immutable-fixture-")
	if err != nil {
		t.Fatal(err)
	}
	defer cipher.Close()
	if err := codec.Seal(ctx, cipher, src, scope); err != nil {
		t.Fatal(err)
	}
	cInfo, err := cipher.Stat()
	if err != nil {
		t.Fatal(err)
	}
	m := snapshotstream.ChunkManifest{Format: snapshotstream.Format, Workspace: scope.Workspace, Sender: scope.Sender, Receiver: scope.Receiver, Dataset: scope.Dataset, SnapshotID: scope.SnapshotID, KeyID: scope.KeyID, KeyEpoch: 1, Generation: 1, PlainBytes: scope.PlainBytes, CipherBytes: cInfo.Size()}
	h := sha256.New()
	buf := make([]byte, snapshotstream.ChunkBytes)
	for offset := int64(0); offset < m.CipherBytes; {
		body := buf[:min(int64(len(buf)), m.CipherBytes-offset)]
		if _, err := cipher.ReadAt(body, offset); err != nil {
			t.Fatal(err)
		}
		h.Write(body)
		sum := sha256.Sum256(body)
		m.ChunkSHA256s = append(m.ChunkSHA256s, hex.EncodeToString(sum[:]))
		offset += int64(len(body))
	}
	m.CipherSHA256 = hex.EncodeToString(h.Sum(nil))
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	digest := hex.EncodeToString(sum[:])
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	claims, err := json.Marshal([]any{"wick-chunk-receipt-v1", digest, m.Workspace, m.Dataset, m.Sender, m.Receiver, m.SnapshotID, m.KeyID, 1, 1, 0, m.PlainBytes, m.CipherBytes, m.CipherSHA256, now.Unix(), now.Add(15 * time.Minute).Unix()})
	if err != nil {
		t.Fatal(err)
	}
	sum = sha256.Sum256(append([]byte("wick/snapshot-chunk-receipt/v1\x00"), claims...))
	sig, err := ecdsa.SignASN1(rand.Reader, authority, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	r := &snapshotstream.ChunkReceipt{Signature: sig}
	if err := json.Unmarshal(claims, &r.Claims); err != nil {
		t.Fatal(err)
	}
	reads := 0
	open := func(_ context.Context, e snapshotstream.ImmutableChunkRequest) (io.ReadCloser, error) {
		if e.ManifestSHA256 != digest || e.Index != reads || e.Bytes > snapshotstream.ChunkBytes {
			t.Fatal("invalid bounded read")
		}
		reads++
		return io.NopCloser(io.NewSectionReader(cipher, int64(e.Index)*snapshotstream.ChunkBytes, e.Bytes)), nil
	}
	if err := CheckChunkedSQLiteRestore(ctx, codec, req, m, r, &authority.PublicKey, time.Now, schema, func(context.Context, snapshotstream.ChunkRestoreRequest, string) error { return nil }, open); err != nil {
		t.Fatal(err)
	}
	if reads != len(m.ChunkSHA256s) {
		t.Fatal("incomplete restore")
	}
	for _, dir := range []string{cipherDir, scratch} {
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 0 {
			t.Fatalf("staging leaked: %v %v", files, err)
		}
	}
	t.Logf("validated %d-byte synthetic SQLite via %d exact bounded chunks (%d cipher bytes)", m.PlainBytes, reads, m.CipherBytes)
	if os.Getenv("WICK_CHUNK_LARGE_INSTALL_TEST") == "1" {
		// Extra opt-in cost: a second 400 MiB transfer and a persistent
		// detached 400 MiB artifact inside a synthetic temporary root.
		root := t.TempDir()
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "isolated-recovery")
		reads = 0
		cp, err := InstallDetachedChunkedSQLite(ctx, codec, DetachedChunkRecoveryRequest{
			Restore: req, TargetDirectory: target, ExpectedSchema: schema,
		}, m, r, &authority.PublicKey, time.Now, func(context.Context, DetachedChunkRecoveryRequest, string) error { return nil }, open)
		if err != nil {
			t.Fatal(err)
		}
		if reads != len(m.ChunkSHA256s) {
			t.Fatal("incomplete detached install")
		}
		if err := VerifyDetachedChunkRecovery(ctx, target, cp); err != nil {
			t.Fatal(err)
		}
		t.Logf("atomically published and independently revalidated %d-byte detached recovery with checkpoint", m.PlainBytes)
	}
}
