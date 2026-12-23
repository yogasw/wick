package snapshotstream

import (
	"bytes"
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
	"strings"
	"testing"
	"time"
)

func chunkRestoreScratch(t *testing.T) string {
	t.Helper()
	for _, base := range []string{os.TempDir(), "/dev/shm"} {
		if checkTransferScratch(base) != nil {
			continue
		}
		dir, err := os.MkdirTemp(base, ".wick-restore-test-")
		if err == nil {
			t.Cleanup(func() { os.RemoveAll(dir) })
			return dir
		}
	}
	t.Skip("writable verified tmpfs unavailable")
	return ""
}

func TestCheckChunkedRestore(t *testing.T) {
	ctx := context.Background()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := New(handle, 4*ChunkBytes)
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	wrongCodec, err := New(other, 4*ChunkBytes)
	if err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 2*ChunkBytes+12345)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	scope := Scope{Workspace: "test", Sender: "source", Receiver: "receiver", SnapshotID: "snap", Dataset: "all", KeyID: "key", PlainBytes: int64(len(data))}
	intent := BaselineIntent{Scope: scope, Generation: 1, KeyEpoch: 1}
	cipherDir, plainDir := t.TempDir(), chunkRestoreScratch(t)
	if err := os.Chmod(cipherDir, 0700); err != nil {
		t.Fatal(err)
	}
	req := ChunkRestoreRequest{Intent: intent, CipherDir: cipherDir, PlainScratch: plainDir}
	var sealed bytes.Buffer
	if err := codec.Seal(ctx, &sealed, bytes.NewReader(data), scope); err != nil {
		t.Fatal(err)
	}
	ciphertext := sealed.Bytes()
	overall := sha256.Sum256(ciphertext)
	manifest, err := buildChunkManifest(ctx, intent, bytes.NewReader(ciphertext), int64(len(ciphertext)), hex.EncodeToString(overall[:]))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(2000000000, 0)
	clock := func() time.Time { return now }
	makeReceipt := func(m ChunkManifest) *ChunkReceipt {
		t.Helper()
		d, err := chunkManifestDigest(m)
		if err != nil {
			t.Fatal(err)
		}
		f := &chunkFixture{key: key, now: now, done: map[int]string{}}
		for i, s := range m.ChunkSHA256s {
			f.done[i] = s
		}
		r, err := f.Commit(ctx, m, d)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	rec := makeReceipt(manifest)
	allow := func(context.Context, ChunkRestoreRequest, string) error { return nil }
	checkEmpty := func() {
		t.Helper()
		for _, dir := range []string{cipherDir, plainDir} {
			items, err := os.ReadDir(dir)
			if err != nil || len(items) != 0 {
				t.Fatalf("staging not empty: %v %v", items, err)
			}
		}
	}
	type mode string
	const (
		good              mode = ""
		missing           mode = "missing"
		reorder           mode = "reorder"
		short             mode = "short"
		extra             mode = "extra"
		corrupt           mode = "corrupt"
		revoked           mode = "revoked"
		badDigest         mode = "badDigest"
		badSignature      mode = "badSignature"
		expired           mode = "expired"
		statementMismatch mode = "statementMismatch"
		badKey            mode = "badKey"
		wrongScope        mode = "wrongScope"
		validatorFail     mode = "validatorFail"
		malformed         mode = "malformed"
	)
	for _, caseMode := range []mode{good, missing, reorder, short, extra, corrupt, revoked, badDigest, badSignature, expired, statementMismatch, badKey, wrongScope, validatorFail, malformed} {
		t.Run(string(caseMode), func(t *testing.T) {
			m := manifest
			r := rec
			localReq := req
			localCodec := codec
			localClock := clock
			auth := allow
			reads, checks := 0, 0
			if caseMode == badDigest {
				m.CipherSHA256 = strings.Repeat("0", 64)
				r = makeReceipt(m) // Valid signature over wrong concatenation digest.
			}
			if caseMode == badSignature {
				copyRec := *r
				copyRec.Signature = append([]byte(nil), r.Signature...)
				copyRec.Signature[0] ^= 1
				r = &copyRec
			}
			if caseMode == expired {
				localClock = func() time.Time { return now.Add(2 * time.Minute) }
			}
			if caseMode == statementMismatch {
				m = manifest
				m.ChunkSHA256s = append([]string(nil), manifest.ChunkSHA256s...)
				m.ChunkSHA256s[0] = strings.Repeat("0", 64)
			}
			if caseMode == wrongScope {
				localReq.Intent.Generation++
			}
			if caseMode == malformed {
				m.ChunkSHA256s = []string{"invalid"}
			}
			if caseMode == badKey {
				localCodec = wrongCodec
			}
			if caseMode == revoked {
				auth = func(context.Context, ChunkRestoreRequest, string) error {
					if reads > 0 {
						return errors.New("revoked")
					}
					return nil
				}
			}
			open := func(_ context.Context, entry ImmutableChunkRequest) (io.ReadCloser, error) {
				expectedRef := strings.Join([]string{"wick-chunk-immutable", "v1", scope.Workspace, scope.Dataset, scope.Sender, scope.Receiver, scope.SnapshotID, scope.KeyID, "1", "1", m.CipherSHA256, entry.ManifestSHA256}, "/") + "/"
				if entry.Index != reads || !strings.HasPrefix(entry.Reference, expectedRef) || !strings.HasSuffix(entry.Reference, "/"+entry.SHA256) {
					t.Fatal("unexpected index or path")
				}
				reads++
				if caseMode == missing && entry.Index == 1 {
					return nil, errors.New("missing")
				}
				index := entry.Index
				if caseMode == reorder && index == 0 {
					index = 1
				}
				start := index * ChunkBytes
				body := append([]byte(nil), ciphertext[start:min(start+ChunkBytes, len(ciphertext))]...)
				switch caseMode {
				case short:
					body = body[:len(body)-1]
				case extra:
					body = append(body, 0)
				case corrupt:
					body[0] ^= 1
				}
				return io.NopCloser(bytes.NewReader(body)), nil
			}
			err := localCodec.CheckChunkedRestore(ctx, localReq, m, r, &key.PublicKey, localClock, auth, open, func(_ context.Context, path string) error {
				checks++
				if !strings.HasPrefix(path, plainDir+string(filepath.Separator)) {
					t.Fatal("plaintext escaped approved tmpfs")
				}
				got, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(got, data) {
					t.Fatal("plaintext mismatch")
				}
				if caseMode == validatorFail {
					return errors.New("validator denied")
				}
				return nil
			})
			if caseMode == good {
				if err != nil || checks != 1 || reads != len(m.ChunkSHA256s) {
					t.Fatalf("restore: %v checks=%d reads=%d", err, checks, reads)
				}
			} else {
				if err == nil {
					t.Fatal("invalid restore accepted")
				}
				if caseMode != validatorFail && checks != 0 {
					t.Fatal("invalid input reached schema validation")
				}
				switch caseMode {
				case badSignature, expired, statementMismatch, wrongScope, malformed:
					if reads != 0 {
						t.Fatal("invalid authorization read storage")
					}
				case revoked:
					if reads != 1 {
						t.Fatalf("read after revocation: %d", reads)
					}
				}
			}
			checkEmpty()
		})
	}
}
