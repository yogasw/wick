//go:build linux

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
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

func TestInstallDetachedChunkedSQLite(t *testing.T) {
	ctx := context.Background()
	image, schema := offlineFixture(t, false)
	handle, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := snapshotstream.New(handle, 4*snapshotstream.ChunkBytes)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(2000000000, 0)
	clock := func() time.Time { return now }
	scope := snapshotstream.Scope{Workspace: "lab", Sender: "sender", Receiver: "receiver", SnapshotID: "snap", Dataset: "all", KeyID: "key", PlainBytes: int64(len(image))}
	intent := snapshotstream.BaselineIntent{Scope: scope, Generation: 1, KeyEpoch: 1}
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
	sig, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	receipt := &snapshotstream.ChunkReceipt{Signature: sig}
	if err := json.Unmarshal(claims, &receipt.Claims); err != nil {
		t.Fatal(err)
	}
	var scratch string
	for _, base := range []string{os.TempDir(), "/dev/shm"} {
		if verifyMemoryScratch(base) == nil {
			dir, err := os.MkdirTemp(base, "wick-recovery-tmpfs-")
			if err == nil {
				scratch = dir
				break
			}
		}
	}
	if scratch == "" {
		t.Skip("verified writable tmpfs unavailable")
	}
	defer os.RemoveAll(scratch)
	cipherDir := t.TempDir()
	if err := os.Chmod(cipherDir, 0700); err != nil {
		t.Fatal(err)
	}
	plainSum := sha256.Sum256(image)
	for _, mode := range []string{"success", "existing", "revoked before", "revoked after", "race", "wrong schema", "corrupt chunk", "tampered receipt"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(root, "recovery")
			req := DetachedChunkRecoveryRequest{Restore: snapshotstream.ChunkRestoreRequest{Intent: intent, CipherDir: cipherDir, PlainScratch: scratch}, TargetDirectory: target, ExpectedSchema: schema}
			if mode == "wrong schema" {
				req.ExpectedSchema = strings.Repeat("0", 64)
			}
			r := receipt
			if mode == "tampered receipt" {
				cp := *receipt
				cp.Signature = append([]byte(nil), sig...)
				cp.Signature[0] ^= 1
				r = &cp
			}
			createExisting := func() {
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(target, "existing-marker"), []byte("untouched"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "existing" {
				createExisting()
			}
			reads := 0
			authorize := func(_ context.Context, got DetachedChunkRecoveryRequest, d string) error {
				if got != req || d != digest {
					t.Fatal("restore authority context changed")
				}
				if mode == "revoked before" && reads > 0 {
					return ErrOfflineRestoreDenied
				}
				if mode == "revoked after" {
					if _, err := os.Stat(target); err == nil {
						return ErrOfflineRestoreDenied
					}
				}
				if mode == "race" {
					// Create a foreign empty/nonempty target exactly
					// when our staged checkpoint is ready to publish.
					entries, err := os.ReadDir(root)
					if err != nil {
						t.Fatal(err)
					}
					for _, e := range entries {
						if strings.HasPrefix(e.Name(), ".wick-detached-recovery-") {
							if _, err := os.Stat(filepath.Join(root, e.Name(), "checkpoint.json")); err == nil {
								if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
									createExisting()
								}
							}
						}
					}
				}
				return nil
			}
			open := func(_ context.Context, e snapshotstream.ImmutableChunkRequest) (io.ReadCloser, error) {
				reads++
				start := e.Index * snapshotstream.ChunkBytes
				body := append([]byte(nil), cipher[start:start+int(e.Bytes)]...)
				if mode == "corrupt chunk" {
					body[0] ^= 1
				}
				return io.NopCloser(bytes.NewReader(body)), nil
			}
			cp, err := InstallDetachedChunkedSQLite(ctx, codec, req, m, r, &key.PublicKey, clock, authorize, open)
			if mode == "success" {
				if err != nil {
					t.Fatal(err)
				}
				want := DetachedChunkCheckpoint{Format: "wick-detached-chunk-checkpoint-v1", ManifestSHA256: digest, Intent: intent, ExpectedSchema: schema, PlainSHA256: hex.EncodeToString(plainSum[:]), CipherSHA256: m.CipherSHA256}
				if cp != want {
					t.Fatalf("checkpoint mismatch: %#v", cp)
				}
				actual, err := os.ReadFile(filepath.Join(target, "snapshot.sqlite"))
				if err != nil || !bytes.Equal(actual, image) {
					t.Fatal("detached DB differs")
				}
				raw, err := os.ReadFile(filepath.Join(target, "checkpoint.json"))
				var saved DetachedChunkCheckpoint
				if err != nil || json.Unmarshal(raw, &saved) != nil || saved != want {
					t.Fatal("durable checkpoint mismatch")
				}
				for _, file := range []string{"snapshot.sqlite", "checkpoint.json"} {
					st, err := os.Stat(filepath.Join(target, file))
					if err != nil || st.Mode().Perm() != 0600 {
						t.Fatal("non-private recovery artifact")
					}
				}
				if _, err := InstallDetachedChunkedSQLite(ctx, codec, req, m, r, &key.PublicKey, clock, authorize, open); !errors.Is(err, ErrOfflineRestoreDestination) {
					t.Fatal("unexpected overwrite")
				}
				if err := VerifyDetachedChunkRecovery(ctx, target, want); err != nil {
					t.Fatal(err)
				}
				dbFile := filepath.Join(target, "snapshot.sqlite")
				if err := os.WriteFile(dbFile, append(append([]byte(nil), image[:len(image)-1]...), image[len(image)-1]^1), 0600); err != nil {
					t.Fatal(err)
				}
				if err := VerifyDetachedChunkRecovery(ctx, target, want); err == nil {
					t.Fatal("tampered detached DB accepted")
				}
				if err := os.WriteFile(dbFile, image, 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(target, "checkpoint.json"), append(raw, ' '), 0600); err != nil {
					t.Fatal(err)
				}
				if err := VerifyDetachedChunkRecovery(ctx, target, want); err == nil {
					t.Fatal("tampered checkpoint accepted")
				}

			} else {
				if err == nil || cp != (DetachedChunkCheckpoint{}) {
					t.Fatal("invalid recovery accepted")
				}
				if mode == "existing" || mode == "race" {
					b, err := os.ReadFile(filepath.Join(target, "existing-marker"))
					if err != nil || string(b) != "untouched" {
						t.Fatal("existing target changed")
					}
				} else if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("failed restore published artifact")
				}
				if (mode == "existing" || mode == "tampered receipt") && reads != 0 {
					t.Fatal("invalid restore read storage")
				}
			}
			for _, dir := range []string{root, cipherDir, scratch} {
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if dir != root || entry.Name() != "recovery" {
						t.Fatalf("staging leaked in %s: %s", dir, entry.Name())
					}
				}
			}
		})
	}
}
