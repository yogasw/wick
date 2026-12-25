//go:build linux && !android

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/chunkwire"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/nodeclient"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/sqlitepages"
	"golang.org/x/sys/unix"
)

type physicalRecoveryProof struct {
	PolicySHA256      string `json:"policy_sha256"`
	RootReceiptSHA256 string `json:"root_receipt_sha256"`
	Generation        uint64 `json:"generation"`
	ReceiptSHA256     string `json:"receipt_sha256"`
	VerifiedAt        int64  `json:"verified_at"`
}

func physicalRecoveryName(c loadedPhysical) string { return "physical-recovery-" + c.digest + ".json" }
func physicalRecoveryVerified(dir *os.File, c loadedPhysical) bool {
	raw, err := nodeRead(filepath.Join(dir.Name(), physicalRecoveryName(c)), 8192)
	if err != nil {
		return false
	}
	var p physicalRecoveryProof
	return decodeCanonicalBaseline(raw, &p) && p.PolicySHA256 == c.digest && p.RootReceiptSHA256 == c.policy.Remote.Chain.RootReceiptSHA256 && p.Generation >= 1 && recoveryFingerprint.MatchString(p.ReceiptSHA256) && p.VerifiedAt > 0 && p.VerifiedAt <= time.Now().Unix()
}
func recordPhysicalRecovery(dir *os.File, c loadedPhysical, h nodeclient.PhysicalHead) error {
	proof := physicalRecoveryProof{PolicySHA256: c.digest, RootReceiptSHA256: c.policy.Remote.Chain.RootReceiptSHA256, Generation: h.Generation, ReceiptSHA256: h.ReceiptSHA256, VerifiedAt: time.Now().Unix()}
	raw, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	// Immutable receipt-specific history plus an initial same-policy recovery
	// proof. Status never mistakes a write receipt for a successful restore.
	name := "physical-recovery-head-" + c.digest + "-" + h.ReceiptSHA256 + ".json"
	if _, err = os.Lstat(filepath.Join(dir.Name(), name)); os.IsNotExist(err) {
		if err = nodePublish(dir, name, raw); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if physicalRecoveryVerified(dir, c) {
		return nil
	}
	return nodePublish(dir, physicalRecoveryName(c), raw)
}

// verifyPhysicalRecovery restores the entire original baseline directly
// from private R2, then verifies the exact ordered delta chain into detached
// owner-private tmpfs. No local baseline spool or locally wrapped delta key
// is used. Nothing is installed and plaintext is always removed.
func verifyPhysicalRecovery(ctx context.Context, c loadedPhysical, dir *os.File, session *nodeclient.Session, transport *nodeclient.PhysicalDeltaTransport, localCurrent func(context.Context) error, out io.Writer) (head nodeclient.PhysicalHead, retErr error) {
	p := c.policy
	scope := physicalScope(p.Remote.Chain)
	max := p.Source.Capture.MaxPlainBytes
	if physicalScratchEmpty(p.Source) != nil || localCurrent(ctx) != nil {
		return head, errPhysicalProvision
	}
	head, err := transport.Status(ctx, scope)
	if err != nil || head.Generation > sqlitepages.PhysicalGenerationLimit {
		return head, errPhysicalProvision
	}
	// Keep the current dedicated mount pinned across detached reconstruction.
	// Per-step budgeting uses an authenticated exact target instead of
	// reserving twice the signed limit for every valid-geometry replay.
	var scratch unix.Stat_t
	if unix.Lstat(p.Source.Capture.Scratch, &scratch) != nil || scratch.Mode&unix.S_IFMT != unix.S_IFDIR {
		return head, errPhysicalProvision
	}
	checkTarget := func(base, target *os.File, targetBytes int64) error {
		return checkPhysicalReplayScratch(p.Source, scratch, base, target, targetBytes)
	}
	cacheDir := filepath.Join(p.JournalDir, "recovery-cipher-"+c.baseline.ManifestSHA256)
	if err = os.Mkdir(cacheDir, 0700); err != nil && !os.IsExist(err) {
		return head, errPhysicalProvision
	}
	cache, err := snapshotstream.NewJoinChunkCache(cacheDir, c.baseline.Intent, c.baseline.Manifest, c.baseline.ManifestSHA256)
	if err != nil {
		return head, errPhysicalProvision
	}
	_, cached, err := cache.Progress(ctx)
	if err != nil || cached < 0 || cached > c.baseline.Manifest.CipherBytes {
		return head, errPhysicalProvision
	}
	var disk unix.Statfs_t
	// One exact ciphertext cache plus one temporary verified stream. No
	// unbounded spool or plaintext on persistent storage.
	required := 2*c.baseline.Manifest.CipherBytes - cached + p.Remote.MaxCipherBytes
	if unix.Statfs(p.JournalDir, &disk) != nil || disk.Bsize <= 0 || uint64(disk.Bavail) < (uint64(required)+uint64(disk.Bsize)-1)/uint64(disk.Bsize) {
		return head, errPhysicalProvision
	}
	original, err := readPreparedBaselineEnvelope(dir.Name(), scope.Workspace, scope.Sender)
	if err != nil || original.Intent.EnvelopeSHA256 != p.Remote.BaselineEnvelopeSHA256 {
		return head, errPhysicalProvision
	}
	defer clear(original.Ciphertext)
	recovery, err := readPinnedRecoveryKey(filepath.Join(c.root.LocalCustodyDir, localRecoveryPrivate), p.Remote.RecoveryFingerprint)
	if err != nil {
		return head, errPhysicalProvision
	}
	handle, err := snapshotstream.OpenSnapshotRecoveryEnvelope(original.scope(), original.Ciphertext, recovery)
	if err != nil {
		return head, errPhysicalProvision
	}
	delta, err := snapshotstream.OpenDeltaRecoveryEnvelope(c.prepared.Envelope.scope(), c.prepared.Envelope.Ciphertext, recovery)
	if err != nil {
		return head, errPhysicalProvision
	}
	defer clear(delta)
	codec, err := snapshotstream.New(handle, max)
	if err != nil {
		return head, errPhysicalProvision
	}
	client, err := session.SessionBaselineHTTPClient(p.Source.TransportEndpoint)
	if err != nil {
		return head, errPhysicalProvision
	}
	proof := nodeclient.SessionChunkAuthorizer(session)
	authorizeChunk := func(c context.Context, w, n string, i chunkwire.Intent, submit func(context.Context, []byte) error) error {
		if err := localCurrent(c); err != nil {
			return err
		}
		if transport.BeforeRequest != nil {
			if err := transport.BeforeRequest(c); err != nil {
				return err
			}
		}
		return proof(c, w, n, i, submit)
	}
	renewed, open, err := snapshotstream.RenewHTTPChunkRestore(ctx, p.Source.TransportEndpoint, client, c.baseline.Intent, c.baseline.Manifest, c.receipt, time.Now, authorizeChunk)
	if err != nil {
		return head, errPhysicalProvision
	}
	total := len(c.baseline.Manifest.ChunkSHA256s)
	// Each fetched chunk is independently verified by the provider reader
	// and the cache. A lost response or expired receipt leaves only the
	// exact encrypted chunks; the next run obtains a fresh proof, rechecks
	// cached digests and resumes at the first missing chunk.
	for index := 0; index < total; index++ {
		if _, err = cache.Step(ctx, index, localCurrent, open); err != nil {
			return head, err
		}
		count := index + 1
		if out != nil && (count == 1 || count == total || count%progressStep(total) == 0) {
			_, _ = fmt.Fprintf(out, "Recovery baseline %d/%d chunks verified\n", count, total)
		}
	}
	// Fresh receipt for final reconstruction, not an implicit renewal of
	// the exact historical chain root. Cached bytes remain ciphertext.
	renewed, _, err = snapshotstream.RenewHTTPChunkRestore(ctx, p.Source.TransportEndpoint, client, c.baseline.Intent, c.baseline.Manifest, c.receipt, time.Now, authorizeChunk)
	if err != nil {
		return head, errPhysicalProvision
	}
	req := snapshotstream.ChunkRestoreRequest{Intent: c.baseline.Intent, CipherDir: p.JournalDir, PlainScratch: p.Source.Capture.Scratch}
	err = codec.WithVerifiedChunkedRestore(ctx, req, c.baseline.Manifest, renewed, c.receipt, time.Now, func(cctx context.Context, actual snapshotstream.ChunkRestoreRequest, digest string) error {
		if actual != req || digest != c.baseline.ManifestSHA256 {
			return errPhysicalProvision
		}
		return localCurrent(cctx)
	}, cache.Open, func(cctx context.Context, path string) error {
		return snapshot.VerifyDetachedSQLiteImage(cctx, path, c.baseline.Intent.Scope.PlainBytes, p.Source.Capture.ExpectedSchema)
	}, func(cctx context.Context, path, digest string, reauthorize func() error) error {
		if digest != c.baseline.ManifestSHA256 || reauthorize() != nil {
			return errPhysicalProvision
		}
		return replayPhysicalChain(cctx, path, p, scope, head, delta, transport, reauthorize, checkTarget)
	})
	if err != nil {
		return head, err
	}
	if physicalScratchEmpty(p.Source) != nil {
		return head, errPhysicalProvision
	}
	actual, err := transport.Status(ctx, scope)
	if err != nil || actual != head || localCurrent(ctx) != nil {
		return head, errPhysicalProvision
	}
	// Remove only the exact manifest's dedicated ciphertext cache after
	// successful independent recovery and current head verification.
	if err = os.RemoveAll(cacheDir); err != nil {
		return head, err
	}
	return head, nil
}

// A capacity check for a verified replay step must use the same protected
// mount as both open images and must stay within the original signed quota.
func checkPhysicalReplayScratch(source nodeBaselinePolicy, pinned unix.Stat_t, base, target *os.File, targetBytes int64) error {
	path := source.Capture.Scratch
	if productionScratch(source, false) != nil {
		return errPhysicalProvision
	}
	var mount, src, dst unix.Stat_t
	var fs unix.Statfs_t
	if unix.Lstat(path, &mount) != nil || mount.Dev != pinned.Dev || mount.Ino != pinned.Ino ||
		unix.Fstat(int(base.Fd()), &src) != nil ||
		unix.Fstat(int(target.Fd()), &dst) != nil || mount.Dev != src.Dev || mount.Dev != dst.Dev || src.Ino == dst.Ino ||
		dst.Size != 0 || unix.Fstatfs(int(target.Fd()), &fs) != nil ||
		fs.Type != unix.TMPFS_MAGIC || fs.Flags&(unix.ST_NOSUID|unix.ST_NODEV|unix.ST_NOEXEC) != (unix.ST_NOSUID|unix.ST_NODEV|unix.ST_NOEXEC) {
		return errPhysicalProvision
	}
	return physicalReplayScratchBudget(source.Capture, fs, src.Size, targetBytes)
}

func physicalReplayScratchBudget(capture snapshot.FullBaselineRequest, fs unix.Statfs_t, base, target int64) error {
	if productionScratchBudget(capture, fs, false) != nil || base <= 0 || target <= 0 ||
		base > capture.MaxPlainBytes || target > capture.MaxPlainBytes {
		return errPhysicalProvision
	}
	block := uint64(fs.Bsize)
	rounded := func(n uint64) uint64 { return (n + block - 1) / block }
	// Leave metadata headroom while keeping both images inside signed quota.
	targetBlocks := rounded(uint64(target)) + rounded(1<<20)
	if uint64(fs.Bavail) < targetBlocks || uint64(fs.Blocks) < rounded(uint64(base))+targetBlocks {
		return errPhysicalProvision
	}
	return nil
}

type physicalReplayTransport interface {
	Next(context.Context, sqlitepages.DeltaScope, uint64) (*nodeclient.PhysicalDelivery, error)
	Read(context.Context, nodeclient.PhysicalDelivery) ([]byte, error)
}

func replayPhysicalChain(ctx context.Context, path string, p physicalLocalPolicy, root sqlitepages.DeltaScope, head nodeclient.PhysicalHead, key []byte, t physicalReplayTransport, reauthorize func() error, checkTarget func(base, target *os.File, targetBytes int64) error) (retErr error) {
	if checkTarget == nil {
		return errPhysicalProvision
	}
	base, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() {
		if base != nil {
			if e := base.Close(); retErr == nil {
				retErr = e
			}
		}
	}()
	max := p.Source.Capture.MaxPlainBytes
	st, err := base.Stat()
	if err != nil {
		return err
	}
	im, err := sqlitepages.Index(ctx, base, st.Size(), max, 1)
	if err != nil {
		return err
	}
	previous := root.RootReceiptSHA256
	policy := sqlitepages.PhysicalWirePolicy{GraphID: p.Remote.Chain.GraphID, Epoch: p.Remote.Chain.PolicyEpoch}
	currentPath := path
	tempPath := ""
	defer func() {
		if tempPath != "" {
			if e := os.Remove(tempPath); retErr == nil {
				retErr = e
			}
		}
	}()
	for generation := uint64(2); generation <= head.Generation; generation++ {
		if ctx.Err() != nil || reauthorize() != nil {
			return errPhysicalProvision
		}
		delivery, e := t.Next(ctx, root, generation)
		if e != nil || delivery == nil {
			return errPhysicalProvision
		}
		scope, identity, e := sqlitepages.DecodePhysicalWireManifest([]byte(delivery.Manifest), policy)
		if e != nil || scope.Generation != generation || scope.PreviousReceiptSHA256 != previous {
			return errPhysicalProvision
		}
		bytes, e := t.Read(ctx, *delivery)
		if e != nil {
			return e
		}
		encFile, e := os.CreateTemp(p.JournalDir, ".physical-replay-cipher-")
		if e != nil {
			return e
		}
		output, e := os.CreateTemp(p.Source.Capture.Scratch, ".physical-replay-plain-")
		if e != nil {
			encFile.Close()
			os.Remove(encFile.Name())
			return e
		}
		nextImage, e := func() (sqlitepages.Image, error) {
			defer encFile.Close()
			defer os.Remove(encFile.Name())
			if _, e := encFile.Write(bytes); e != nil {
				return sqlitepages.Image{}, e
			}
			if e := sqlitepages.ReplaySealedDeltaWithTargetBudget(ctx, encFile, identity, func(context.Context, sqlitepages.DeltaScope, sqlitepages.CipherIdentity) error {
				return reauthorize()
			}, key, scope, base, im.Image, output, max, p.MaxChangedBytes, func(targetBytes int64) error {
				return checkTarget(base, output, targetBytes)
			}); e != nil {
				return sqlitepages.Image{}, e
			}
			st, e := output.Stat()
			if e != nil {
				return sqlitepages.Image{}, e
			}
			return sqlitepages.VerifyPhysicalTarget(ctx, output, st.Size(), max, generation, p.Source.Capture.ExpectedSchema)
		}()
		clear(bytes)
		if e != nil {
			output.Close()
			os.Remove(output.Name())
			return e
		}
		if e = base.Close(); e != nil {
			output.Close()
			os.Remove(output.Name())
			return e
		}
		base = nil
		// Both paths are temporary owner-private restore files. Remove the
		// previous image before delivering another; at most two images exist.
		if e = os.Remove(currentPath); e != nil {
			output.Close()
			os.Remove(output.Name())
			return e
		}
		base = output
		currentPath = output.Name()
		tempPath = currentPath
		im.Image = nextImage
		previous = provisioningHash(delivery.Receipt)
	}
	if previous != head.ReceiptSHA256 || reauthorize() != nil {
		return errPhysicalProvision
	}
	return nil
}
func reportPhysicalRecovery(out io.Writer, h nodeclient.PhysicalHead) error {
	_, err := fmt.Fprintf(out, "Detached R2 recovery verified through generation %d. Live database unchanged.\n", h.Generation)
	return err
}

func progressStep(total int) int {
	if total < 10 {
		return 1
	}
	return total / 10
}
