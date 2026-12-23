package snapshot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestCheckChunkedSQLiteRestore(t *testing.T) {
	ctx := context.Background()
	handle, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := snapshotstream.New(handle, 4*snapshotstream.ChunkBytes)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cipherDir := t.TempDir()
	if err := os.Chmod(cipherDir, 0700); err != nil {
		t.Fatal(err)
	}
	var scratch string
	for _, base := range []string{os.TempDir(), "/dev/shm"} {
		if verifyMemoryScratch(base) == nil {
			scratch, err = os.MkdirTemp(base, "wick-chunk-restore-sqlite-")
			if err == nil {
				break
			}
		}
	}
	if scratch == "" {
		t.Skip("verified tmpfs unavailable")
	}
	defer os.RemoveAll(scratch)
	now := time.Unix(2000000000, 0)
	clock := func() time.Time { return now }
	for _, test := range []struct {
		name                          string
		orphan, trailing, wrongSchema bool
	}{
		{"valid", false, false, false},
		{"wrong schema", false, false, true},
		{"foreign key violation", true, false, false},
		{"trailing sqlite bytes", false, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			image, schema := offlineFixture(t, test.orphan)
			if test.trailing {
				image = append(image, 0)
			}
			if test.wrongSchema {
				schema = strings.Repeat("0", 64)
			}
			scope := snapshotstream.Scope{Workspace: "test", Sender: "source", Receiver: "receiver", SnapshotID: "snap", Dataset: "all", KeyID: "key", PlainBytes: int64(len(image))}
			intent := snapshotstream.BaselineIntent{Scope: scope, Generation: 1, KeyEpoch: 1}
			req := snapshotstream.ChunkRestoreRequest{Intent: intent, CipherDir: cipherDir, PlainScratch: scratch}
			var sealed bytes.Buffer
			if err := codec.Seal(ctx, &sealed, bytes.NewReader(image), scope); err != nil {
				t.Fatal(err)
			}
			cipher := sealed.Bytes()
			sum := sha256.Sum256(cipher)
			m := snapshotstream.ChunkManifest{Format: snapshotstream.Format, Workspace: scope.Workspace, Sender: scope.Sender, Receiver: scope.Receiver, Dataset: scope.Dataset, SnapshotID: scope.SnapshotID, KeyID: scope.KeyID, KeyEpoch: 1, Generation: 1, PlainBytes: scope.PlainBytes, CipherBytes: int64(len(cipher)), CipherSHA256: hex.EncodeToString(sum[:])}
			for start := 0; start < len(cipher); start += snapshotstream.ChunkBytes {
				s := sha256.Sum256(cipher[start:min(start+snapshotstream.ChunkBytes, len(cipher))])
				m.ChunkSHA256s = append(m.ChunkSHA256s, hex.EncodeToString(s[:]))
			}
			raw, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			sum = sha256.Sum256(raw)
			digest := hex.EncodeToString(sum[:])
			claims, err := json.Marshal([]any{"wick-chunk-receipt-v1", digest, m.Workspace, m.Dataset, m.Sender, m.Receiver, m.SnapshotID, m.KeyID, 1, 1, 0, m.PlainBytes, m.CipherBytes, m.CipherSHA256, now.Unix(), now.Add(time.Minute).Unix()})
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
			open := func(_ context.Context, e snapshotstream.ImmutableChunkRequest) (io.ReadCloser, error) {
				if e.ManifestSHA256 != digest {
					t.Fatal("unexpected digest")
				}
				start := e.Index * snapshotstream.ChunkBytes
				return io.NopCloser(bytes.NewReader(cipher[start : start+int(e.Bytes)])), nil
			}
			err = CheckChunkedSQLiteRestore(ctx, codec, req, m, r, &authority.PublicKey, clock, schema, func(context.Context, snapshotstream.ChunkRestoreRequest, string) error { return nil }, open)
			if test.name == "valid" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrOfflineRestoreStructure) {
				t.Fatalf("invalid SQLite acceptance: %v", err)
			}
			for _, dir := range []string{cipherDir, scratch} {
				files, err := os.ReadDir(dir)
				if err != nil || len(files) != 0 {
					t.Fatalf("staging leaked: %v %v", files, err)
				}
			}
		})
	}
}
