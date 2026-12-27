//go:build linux && !android

package sqlitepages

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/hpke"
	"encoding/hex"
	"encoding/json"
	"os"

	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshot"
	"github.com/yogasw/wick/plugins/service/control_plane/internal/snapshotstream"
)

// HistoricalBootstrap is supplied only by a trusted current owner policy.
// It binds the original acknowledged snapshot and a distinct wrapped delta
// key to one per-device physical chain. No remote read or upload occurs.
type HistoricalBootstrap struct {
	Journal                             Journal
	Spool, Scratch, ExpectedSchema      string
	Intent                              snapshotstream.BaselineIntent
	Manifest                            snapshotstream.ChunkManifest
	ManifestSHA, ReceiptSHA             string
	Receipt                             *snapshotstream.ChunkReceipt
	Authority                           *ecdsa.PublicKey
	Scope                               DeltaScope
	SnapshotEnvelope, DeltaEnvelope     snapshotstream.KeyEnvelopeScope
	SnapshotCiphertext, DeltaCiphertext []byte
	Recovery                            hpke.PrivateKey
	MaxImageBytes                       int64
	Authorize                           func(context.Context) error
}

func scopeMatches(k snapshotstream.ChunkKeyScope, workspace, dataset, sender, receiver, id string, epoch uint32) bool {
	return k.Workspace == workspace && k.Dataset == dataset && k.Sender == sender && k.Receiver == receiver && k.KeyID == id && k.KeyEpoch == epoch
}

// BootstrapHistorical initializes a new encrypted page index only from
// exact locally retained signed baseline bytes. Existing journal is never
// overwritten. Distinct snapshot and delta envelopes enforce purpose binding.
func BootstrapHistorical(ctx context.Context, b HistoricalBootstrap) error {
	i, s := b.Intent, b.Scope
	k := i.Scope
	if b.Authorize == nil || b.Recovery == nil || b.Receipt == nil || b.Authority == nil || i.Generation != 1 || k.Dataset != "all" || k.Sender != k.Receiver || s.Generation != 1 || s.Dataset != "sqlite-db" || s.Workspace != k.Workspace || s.Sender != k.Sender || s.Receiver != k.Receiver || s.KeyID == k.KeyID || s.RootReceiptSHA256 != b.ReceiptSHA || s.PreviousReceiptSHA256 != b.ReceiptSHA || k.PlainBytes > b.MaxImageBytes || b.MaxImageBytes > 512<<20 || b.MaxImageBytes < 512 {
		return snapshotstream.AtRecoveryStage("bootstrap-scope", ErrJournal)
	}
	if _, err := scopeBytes(s); err != nil {
		return snapshotstream.AtRecoveryStage("bootstrap-scope", ErrJournal)
	}
	if !scopeMatches(b.SnapshotEnvelope.KeyScope, k.Workspace, k.Dataset, k.Sender, k.Receiver, k.KeyID, i.KeyEpoch) || !scopeMatches(b.DeltaEnvelope.KeyScope, s.Workspace, s.Dataset, s.Sender, s.Receiver, s.KeyID, s.KeyEpoch) || b.SnapshotEnvelope.KeyScope.RecoveryFingerprint != b.DeltaEnvelope.KeyScope.RecoveryFingerprint {
		return snapshotstream.AtRecoveryStage("bootstrap-scope", ErrJournal)
	}
	if b.Authorize(ctx) != nil {
		return snapshotstream.AtRecoveryStage("authorization", ErrJournal)
	}
	if snapshotstream.VerifyHistoricalChunkReceipt(b.Authority, i, b.Manifest, b.ManifestSHA, b.Receipt) != nil {
		return snapshotstream.AtRecoveryStage("historical-receipt", ErrJournal)
	}
	receipt, err := json.Marshal(b.Receipt)
	if err != nil || receiptHash(receipt) != b.ReceiptSHA {
		return snapshotstream.AtRecoveryStage("historical-receipt", ErrJournal)
	}
	h, err := snapshotstream.OpenSnapshotRecoveryEnvelope(b.SnapshotEnvelope, b.SnapshotCiphertext, b.Recovery)
	if err != nil {
		return snapshotstream.AtRecoveryStage("snapshot-envelope", ErrJournal)
	}
	key, err := snapshotstream.OpenDeltaRecoveryEnvelope(b.DeltaEnvelope, b.DeltaCiphertext, b.Recovery)
	defer clear(key)
	if err != nil || len(key) != 32 {
		return snapshotstream.AtRecoveryStage("delta-key", ErrJournal)
	}
	codec, err := snapshotstream.New(h, b.MaxImageBytes)
	if err != nil {
		return snapshotstream.AtRecoveryStage("snapshot-codec", ErrJournal)
	}
	var idx PageIndex
	err = codec.WithVerifiedHistoricalChunkSpool(ctx, b.Spool, b.Scratch, i, b.Manifest, b.ManifestSHA, b.ReceiptSHA, b.Receipt, b.Authority, b.Authorize, func(ctx context.Context, path string) error {
		if err := snapshot.VerifyDetachedSQLiteImage(ctx, path, k.PlainBytes, b.ExpectedSchema); err != nil {
			return snapshotstream.AtRecoveryStage("detached-schema", err)
		}
		f, err := os.Open(path)
		if err != nil {
			return snapshotstream.AtRecoveryStage("page-index", err)
		}
		index, scanErr := Index(ctx, f, k.PlainBytes, b.MaxImageBytes, 1)
		closeErr := f.Close()
		if scanErr != nil || closeErr != nil {
			return snapshotstream.AtRecoveryStage("page-index", ErrJournal)
		}
		idx = index
		return nil
	})
	if err != nil {
		return err
	}
	cipherHash, err := hex.DecodeString(b.Manifest.CipherSHA256)
	if err != nil || len(cipherHash) != 32 {
		return snapshotstream.AtRecoveryStage("spool-integrity", ErrJournal)
	}
	identity := CipherIdentity{Bytes: b.Manifest.CipherBytes}
	copy(identity.SHA[:], cipherHash)
	verify := func(ctx context.Context, scope DeltaScope, image Image, id CipherIdentity, raw []byte) error {
		if scope != s || image != idx.Image || id != identity || !bytes.Equal(raw, receipt) || b.Authorize(ctx) != nil || snapshotstream.VerifyHistoricalChunkReceipt(b.Authority, i, b.Manifest, b.ManifestSHA, b.Receipt) != nil {
			return ErrJournal
		}
		return nil
	}
	return snapshotstream.AtRecoveryStage("journal-initialize", b.Journal.Initialize(ctx, key, s, idx, identity, receipt, b.MaxImageBytes, verify))
}

// VerifyPhysicalTarget validates detached replay output and approved schema;
// it never writes or installs the SQLite image.
func VerifyPhysicalTarget(ctx context.Context, f *os.File, size, max int64, generation uint64, expectedSchema string) (Image, error) {
	index, err := Index(ctx, f, size, max, generation)
	if err != nil {
		return Image{}, err
	}
	if err = snapshot.VerifyDetachedSQLiteImage(ctx, f.Name(), size, expectedSchema); err != nil {
		return Image{}, err
	}
	return index.Image, nil
}
