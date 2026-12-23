//go:build linux

package snapshot

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

type localChunkBaselineFixture struct {
	key     *ecdsa.PrivateKey
	now     time.Time
	chunks  map[int][]byte
	receipt *snapshotstream.ChunkReceipt
}

func (f *localChunkBaselineFixture) Lookup(context.Context, snapshotstream.ChunkManifest, string) (*snapshotstream.ChunkReceipt, error) {
	return f.receipt, nil
}
func (f *localChunkBaselineFixture) Begin(context.Context, snapshotstream.ChunkManifest, string) error {
	return nil
}
func (f *localChunkBaselineFixture) Ensure(_ context.Context, m snapshotstream.ChunkManifest, _ string, i int, body []byte) error {
	hash := sha256.Sum256(body)
	if len(body) > snapshotstream.ChunkBytes || hex.EncodeToString(hash[:]) != m.ChunkSHA256s[i] {
		return errors.New("invalid fixture chunk")
	}
	f.chunks[i] = bytes.Clone(body)
	return nil
}
func (f *localChunkBaselineFixture) Commit(_ context.Context, m snapshotstream.ChunkManifest, d string) (*snapshotstream.ChunkReceipt, error) {
	if len(f.chunks) != len(m.ChunkSHA256s) {
		return nil, errors.New("incomplete fixture")
	}
	h := sha256.New()
	for i := range m.ChunkSHA256s {
		h.Write(f.chunks[i])
	}
	if hex.EncodeToString(h.Sum(nil)) != m.CipherSHA256 {
		return nil, errors.New("fixture digest mismatch")
	}
	claims, err := json.Marshal([]any{"wick-chunk-receipt-v1", d, m.Workspace, m.Dataset, m.Sender, m.Receiver, m.SnapshotID, m.KeyID, m.KeyEpoch, m.Generation, m.Generation - 1, m.PlainBytes, m.CipherBytes, m.CipherSHA256, f.now.Unix(), f.now.Add(time.Minute).Unix()})
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256(append([]byte("wick/snapshot-chunk-receipt/v1\x00"), claims...))
	sig, err := ecdsa.SignASN1(rand.Reader, f.key, hash[:])
	if err != nil {
		return nil, err
	}
	f.receipt = &snapshotstream.ChunkReceipt{Signature: sig}
	if err := json.Unmarshal(claims, &f.receipt.Claims); err != nil {
		return nil, err
	}
	return f.receipt, nil
}

func fullBaselineScratch(t *testing.T) string {
	t.Helper()
	for _, base := range []string{os.TempDir(), "/dev/shm"} {
		if verifyMemoryScratch(base) == nil {
			dir, err := os.MkdirTemp(base, "wick-full-baseline-test-")
			if err == nil {
				t.Cleanup(func() { os.RemoveAll(dir) })
				return dir
			}
		}
	}
	t.Skip("writable verified tmpfs unavailable")
	return ""
}

func newBaselineFixture(t *testing.T) (FullBaselineRequest, *sql.DB, *snapshotstream.Codec) {
	t.Helper()
	ctx := t.Context()
	source := filepath.Join(t.TempDir(), "synthetic.sqlite")
	db, err := sql.Open("sqlite", source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE meta(generation INTEGER NOT NULL); INSERT INTO meta VALUES(1);
CREATE TABLE fixture(id INTEGER PRIMARY KEY, generation INTEGER NOT NULL);
INSERT INTO fixture VALUES(2,1),(3,1); CREATE TABLE payload(id INTEGER PRIMARY KEY, data BLOB NOT NULL);
INSERT INTO payload VALUES(1,zeroblob(?))`, 16<<20); err != nil {
		t.Fatal(err)
	}
	schema, err := OfflineSchemaDigest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	scratch := fullBaselineScratch(t)
	spool := t.TempDir()
	if err := os.Chmod(spool, 0700); err != nil {
		t.Fatal(err)
	}
	capacity, _, err := fsBaselineBudget(scratch)
	if err != nil {
		t.Fatal(err)
	}
	k, err := snapshotstream.NewKeyset()
	if err != nil {
		t.Fatal(err)
	}
	codec, err := snapshotstream.New(k, 32<<20)
	if err != nil {
		t.Fatal(err)
	}
	req := FullBaselineRequest{Source: source, Scratch: scratch, SpoolPath: filepath.Join(spool, "baseline.spool"),
		Scope:      snapshotstream.Scope{Workspace: "synthetic", Sender: "source", Receiver: "receiver", SnapshotID: "baseline-1", Dataset: "all", KeyID: "fixture-dataset-key"},
		Generation: 1, KeyEpoch: 1, ExpectedSchema: schema, MaxPlainBytes: 32 << 20, SpoolQuotaBytes: 40 << 20, ScratchQuotaBytes: capacity}
	return req, db, codec
}

func TestPrepareAuthorizedFullSQLiteBaselineConcurrentWAL(t *testing.T) {
	req, source, codec := newBaselineFixture(t)
	ctx := t.Context()
	var generation atomic.Int64
	generation.Store(1)
	writerCtx, cancelWriter := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		for g := int64(2); ; g++ {
			if writerCtx.Err() != nil {
				done <- nil
				return
			}
			tx, err := source.BeginTx(writerCtx, nil)
			if err != nil {
				if writerCtx.Err() != nil {
					done <- nil
				} else {
					done <- err
				}
				return
			}
			// Bind each statement separately: the driver does not
			// promise a single parameter list for multi-statement SQL.
			_, err = tx.ExecContext(writerCtx, "DELETE FROM fixture")
			if err == nil {
				_, err = tx.ExecContext(writerCtx, "INSERT INTO fixture VALUES(?,?),(?,?)", 2*g, g, 2*g+1, g)
			}
			if err == nil {
				_, err = tx.ExecContext(writerCtx, "UPDATE meta SET generation=?", g)
			}
			if err == nil {
				err = tx.Commit()
			} else {
				tx.Rollback()
			}
			if err != nil {
				if writerCtx.Err() != nil {
					done <- nil
				} else {
					done <- err
				}
				return
			}
			generation.Store(g)
			time.Sleep(2 * time.Millisecond)
		}
	}()
	defer func() {
		cancelWriter()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	for generation.Load() < 2 {
		time.Sleep(time.Millisecond)
	}
	before := generation.Load()
	durable := t.TempDir()
	record := func(name string, v any) error {
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(durable, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(raw)
		return errors.Join(err, f.Sync(), f.Close())
	}
	deps := FullBaselineDependencies{
		Authorize: func(_ context.Context, r FullBaselineRequest) error {
			if r != req {
				return ErrBaselineDenied
			}
			return nil
		},
		WithSourceFence: func(ctx context.Context, r FullBaselineRequest, run func(context.Context, func(context.Context) error) error) error {
			if r != req {
				return ErrBaselineDenied
			}
			// Local test excludes source replacement; SQLite's WAL
			// snapshot allows a concurrent committed transaction writer.
			return run(ctx, func(context.Context) error { return nil })
		},
		ResolveCodec: func(_ context.Context, r FullBaselineRequest) (*snapshotstream.Codec, error) {
			if r.Scope.KeyID != req.Scope.KeyID || r.KeyEpoch != 1 {
				return nil, ErrBaselineDenied
			}
			return codec, nil
		},
		RecordIntent: func(_ context.Context, _ FullBaselineRequest, i snapshotstream.BaselineIntent) error {
			return record("intent", i)
		},
		RecordPrepared: func(_ context.Context, _ FullBaselineRequest, p PreparedFullBaseline) error {
			return record("prepared", p)
		},
	}
	prepared, err := PrepareAuthorizedFullSQLiteBaseline(ctx, req, deps)
	if err != nil {
		t.Fatal(err)
	}
	after := generation.Load()
	if after <= before {
		t.Fatal("no concurrent committed WAL transaction")
	}
	if prepared.Intent.Scope.PlainBytes < 16<<20 || prepared.ManifestSHA256 == "" || len(prepared.Manifest.ChunkSHA256s) < 16 {
		t.Fatal("incomplete measured prepared baseline")
	}
	var savedIntent snapshotstream.BaselineIntent
	raw, err := os.ReadFile(filepath.Join(durable, "intent"))
	if err != nil || json.Unmarshal(raw, &savedIntent) != nil || savedIntent != prepared.Intent {
		t.Fatal("durable exact intent differs")
	}
	var saved PreparedFullBaseline
	raw, err = os.ReadFile(filepath.Join(durable, "prepared"))
	if err != nil || json.Unmarshal(raw, &saved) != nil || saved.ManifestSHA256 != prepared.ManifestSHA256 {
		t.Fatal("durable manifest differs")
	}
	st, err := os.Stat(req.SpoolPath)
	if err != nil || st.Mode().Perm() != 0600 || st.Size() > req.SpoolQuotaBytes {
		t.Fatal("invalid bounded spool")
	}
	scratchFiles, err := os.ReadDir(req.Scratch)
	if err != nil || len(scratchFiles) != 0 {
		t.Fatal("plaintext scratch leaked")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &localChunkBaselineFixture{key: key, now: time.Now().Truncate(time.Second), chunks: map[int][]byte{}}
	clock := func() time.Time { return fixture.now }
	allow := func(_ context.Context, i snapshotstream.BaselineIntent) error {
		if i != savedIntent {
			return ErrBaselineDenied
		}
		return nil
	}
	r, err := snapshotstream.SendChunkedBaseline(ctx, req.SpoolPath, savedIntent, allow, fixture, &key.PublicKey, clock)
	if err != nil {
		t.Fatal(err)
	}
	// Prove capture readback and delivery independently agree on exact bytes.
	if fixture.receipt == nil || string(fixture.receipt.Claims[1]) != fmt.Sprintf("%q", prepared.ManifestSHA256) {
		t.Fatal("sent manifest differs from prepared record")
	}
	cipherDir := t.TempDir()
	recoveryRoot := t.TempDir()
	if err := os.Chmod(cipherDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(recoveryRoot, 0700); err != nil {
		t.Fatal(err)
	}
	restore := DetachedChunkRecoveryRequest{Restore: snapshotstream.ChunkRestoreRequest{Intent: savedIntent, CipherDir: cipherDir, PlainScratch: req.Scratch},
		TargetDirectory: filepath.Join(recoveryRoot, "detached"), ExpectedSchema: req.ExpectedSchema}
	cp, err := InstallDetachedChunkedSQLite(ctx, codec, restore, prepared.Manifest, r, &key.PublicKey, clock,
		func(_ context.Context, _ DetachedChunkRecoveryRequest, d string) error {
			if d != prepared.ManifestSHA256 {
				return ErrBaselineDenied
			}
			return nil
		},
		func(_ context.Context, e snapshotstream.ImmutableChunkRequest) (io.ReadCloser, error) {
			b := fixture.chunks[e.Index]
			return io.NopCloser(bytes.NewReader(b)), nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyDetachedChunkRecovery(ctx, restore.TargetDirectory, cp); err != nil {
		t.Fatal(err)
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(restore.TargetDirectory, "snapshot.sqlite"), RawQuery: "mode=ro&immutable=1"}
	dst, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	var g, minG, maxG, minID, maxID, count int64
	if err := dst.QueryRow("SELECT generation FROM meta").Scan(&g); err != nil {
		t.Fatal(err)
	}
	if err := dst.QueryRow("SELECT min(generation),max(generation),min(id),max(id),count(*) FROM fixture").Scan(&minG, &maxG, &minID, &maxID, &count); err != nil {
		t.Fatal(err)
	}
	if g < before || g > after || minG != g || maxG != g || minID != 2*g || maxID != 2*g+1 || count != 2 {
		t.Fatalf("torn WAL snapshot: before=%d after=%d captured=%d rows=%d/%d/%d/%d/%d", before, after, g, minG, maxG, minID, maxID, count)
	}
	t.Logf("concurrent WAL transactions advanced %d→%d; detached baseline contains exact committed %d (%d bytes, %d chunks)", before, after, g, prepared.Intent.Scope.PlainBytes, len(prepared.Manifest.ChunkSHA256s))
}

func TestFullBaselineFailClosedQuotaPolicyAndRetry(t *testing.T) {
	req, _, codec := newBaselineFixture(t)
	for _, mode := range []string{"denied", "no fence", "spool quota", "occupied spool quota", "scratch quota", "source symlink", "key denied", "wrong schema", "revoked before seal", "record prepared failed"} {
		t.Run(mode, func(t *testing.T) {
			local := req
			spool := t.TempDir()
			if err := os.Chmod(spool, 0700); err != nil {
				t.Fatal(err)
			}
			local.SpoolPath = filepath.Join(spool, "baseline")
			revoked := false
			codecCalls := 0
			deps := FullBaselineDependencies{
				Authorize: func(context.Context, FullBaselineRequest) error {
					if mode == "denied" || revoked {
						return ErrBaselineDenied
					}
					return nil
				},
				WithSourceFence: func(ctx context.Context, _ FullBaselineRequest, run func(context.Context, func(context.Context) error) error) error {
					if mode == "no fence" {
						return nil
					}
					return run(ctx, func(context.Context) error { return nil })
				},
				ResolveCodec: func(context.Context, FullBaselineRequest) (*snapshotstream.Codec, error) {
					codecCalls++
					if mode == "key denied" {
						return nil, ErrBaselineDenied
					}
					return codec, nil
				},
				RecordIntent: func(context.Context, FullBaselineRequest, snapshotstream.BaselineIntent) error {
					if mode == "revoked before seal" {
						revoked = true
					}
					return nil
				},
				RecordPrepared: func(context.Context, FullBaselineRequest, PreparedFullBaseline) error {
					if mode == "record prepared failed" {
						return ErrBaselineDenied
					}
					return nil
				},
			}
			switch mode {
			case "spool quota":
				local.SpoolQuotaBytes = 1
			case "occupied spool quota":
				path := filepath.Join(spool, "existing.cipher")
				f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
				if err != nil {
					t.Fatal(err)
				}
				if err := f.Truncate(10 << 20); err != nil {
					t.Fatal(err)
				}
				f.Close()
			case "scratch quota":
				local.ScratchQuotaBytes = 1
			case "source symlink":
				link := filepath.Join(t.TempDir(), "link.sqlite")
				if err := os.Symlink(local.Source, link); err != nil {
					t.Fatal(err)
				}
				local.Source = link
			case "wrong schema":
				local.ExpectedSchema = fmt.Sprintf("%064x", 1)
			}
			p, err := PrepareAuthorizedFullSQLiteBaseline(t.Context(), local, deps)
			if err == nil || p.ManifestSHA256 != "" {
				t.Fatal("invalid baseline accepted")
			}
			if mode == "record prepared failed" {
				if _, err := os.Stat(local.SpoolPath); err != nil {
					t.Fatal("uncertain sealed spool discarded")
				}
				if _, err := PrepareAuthorizedFullSQLiteBaseline(t.Context(), local, deps); !errors.Is(err, ErrBaselineExists) {
					t.Fatalf("uncertain spool was resealed: %v", err)
				}
			} else if _, err := os.Stat(local.SpoolPath); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed capture left a candidate")
			}
			switch mode {
			case "denied", "no fence", "spool quota", "occupied spool quota", "scratch quota", "source symlink":
				if codecCalls != 0 {
					t.Fatal("invalid scope selected key")
				}
			}
			entries, err := os.ReadDir(local.Scratch)
			if err != nil || len(entries) != 0 {
				t.Fatal("failed capture leaked plaintext")
			}
		})
	}
}
